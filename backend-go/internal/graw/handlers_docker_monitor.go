package graw

// handlers_docker_monitor.go —— Docker 监视（容器日志抓取）。
//
// 功能：后台每 10 秒扫描一次运行中容器的日志，按两种规则抓取命中记录：
//   - 抓取疑似报错日志：命中 error/exception/fatal/panic/failed 等常见报错特征；
//   - 记录抓取关键字：命中用户在「Docker监视」中配置的关键字（可多个，大小写不敏感）。
//   - 锁定通知关键字（notify_keywords）：从已配置关键字中选择，命中后通过通知模块
//     （设置 → 信息推送里启用的渠道）推送通知并写入通知日志；同容器同关键字 60 秒冷却。
//
// 数据文件（均在 data/ 下，原子写、0600 权限）：
//   - docker_monitor.json          监视配置 {enabled, capture_errors, keywords, notify_keywords}
//   - docker_monitor_state.json    每容器抓取游标（最后时间戳 + 同时间戳行哈希），用于增量抓取去重
//   - docker_monitor_records.json  抓取到的记录（最多保留 500 条，最新在前返回）
//
// 接口（均挂 perm("docker")，随 Docker 模块代理到子节点）：
//   GET    /api/docker/monitor           读取配置与统计
//   PUT    /api/docker/monitor           保存配置（变更后重置抓取游标，避免用新规则回扫历史日志）
//   GET    /api/docker/monitor/records   读取抓取记录（最新在前）
//   DELETE /api/docker/monitor/records   清空抓取记录

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	dockerMonitorInterval       = 10 * time.Second // 后台扫描周期
	dockerMonitorMaxRecords     = 500              // 记录上限（超出丢弃最旧的）
	dockerMonitorMaxKeywords    = 50               // 关键字数量上限
	dockerMonitorKeywordLen     = 100              // 单个关键字最大字符数
	dockerMonitorMaxLineLen     = 2000             // 单条日志截断长度（字节）
	dockerMonitorLogTimeout     = 15 * time.Second // 单容器日志抓取超时
	dockerMonitorNotifyCooldown = 60 * time.Second // 同容器同锁定关键字通知冷却
)

var dockerMonitorMu sync.Mutex

// dockerMonitorScanMu 串行化扫描：定时协程与「保存配置后立即扫描」可能并发触发，
// 不串行会出现同一批日志被重复记录 / 重复通知。
var dockerMonitorScanMu sync.Mutex

// 锁定关键字通知冷却表：key = 容器 ID + 关键字（小写）。
var (
	dockerMonitorNotifyMu   sync.Mutex
	dockerMonitorNotifyLast = map[string]time.Time{}
)

// 疑似报错特征：按词边界匹配常见错误关键字，另补充中文「错误/异常/失败」。
var dockerMonitorErrorRe = regexp.MustCompile(
	`(?i)(\berror\b|\bexception\b|\bfatal\b|\bpanic\b|\btraceback\b|\bcritical\b|\bfailed\b|\bfailure\b|\bsegfault\b|out of memory|stack trace|unhandled|uncaught|错误|异常|失败)`,
)

// 去掉日志里的 ANSI 颜色转义，避免颜色码污染关键字匹配与前端展示。
var dockerMonitorANSIRe = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// docker logs --timestamps 输出行首的 RFC3339Nano 时间戳。
var dockerMonitorTSRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))\s?(.*)$`)

type dockerMonitorConfig struct {
	Enabled        bool     `json:"enabled"`
	CaptureErrors  bool     `json:"capture_errors"`
	Keywords       []string `json:"keywords"`
	NotifyKeywords []string `json:"notify_keywords"` // keywords 的子集：命中时通过信息推送发送通知
}

type dockerMonitorCursor struct {
	LastTS     string   `json:"last_ts"`     // 已处理到的日志时间戳（RFC3339Nano）
	LastHashes []string `json:"last_hashes"` // 与 LastTS 完全相同的日志行哈希，避免重复抓取
}

type dockerMonitorState struct {
	Containers map[string]dockerMonitorCursor `json:"containers"`
	LastScan   string                         `json:"last_scan"`
}

type dockerMonitorRecord struct {
	ID          string `json:"id"`
	TS          int64  `json:"ts"` // 日志时间戳（UnixNano），用于前端排序
	Time        string `json:"time"`
	Container   string `json:"container"`
	ContainerID string `json:"container_id"`
	Kind        string `json:"kind"` // error（疑似报错）/ keyword（关键字）
	Keyword     string `json:"keyword"`
	Line        string `json:"line"`
	Notify      bool   `json:"notify"` // 是否命中「锁定通知关键字」
}

// dockerMonitorLogLine 是解析后的一条容器日志（带时间戳与内容哈希）。
type dockerMonitorLogLine struct {
	TS   time.Time
	Line string
	Hash string
}

func defaultDockerMonitorConfig() dockerMonitorConfig {
	return dockerMonitorConfig{Enabled: false, CaptureErrors: true, Keywords: []string{}, NotifyKeywords: []string{}}
}

func loadDockerMonitorConfig() dockerMonitorConfig {
	cfg := defaultDockerMonitorConfig()
	_ = ReadJSON(DataPath("docker_monitor.json"), &cfg)
	if cfg.Keywords == nil {
		cfg.Keywords = []string{}
	}
	// 锁定通知关键字必须是已配置关键字的子集：配置文件被手工改坏时自动清理。
	cfg.NotifyKeywords = normalizeDockerMonitorNotifyKeywords(cfg.NotifyKeywords, cfg.Keywords)
	return cfg
}

func loadDockerMonitorState() dockerMonitorState {
	st := dockerMonitorState{Containers: map[string]dockerMonitorCursor{}}
	_ = ReadJSON(DataPath("docker_monitor_state.json"), &st)
	if st.Containers == nil {
		st.Containers = map[string]dockerMonitorCursor{}
	}
	return st
}

func loadDockerMonitorRecords() []dockerMonitorRecord {
	recs := []dockerMonitorRecord{}
	_ = ReadJSON(DataPath("docker_monitor_records.json"), &recs)
	if recs == nil {
		recs = []dockerMonitorRecord{}
	}
	return recs
}

// normalizeDockerMonitorKeywords 清洗关键字列表：去空白、去控制字符、去重（忽略大小写），
// 并校验数量与长度上限，避免异常输入撑爆配置或匹配逻辑。
func normalizeDockerMonitorKeywords(raw []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, item := range raw {
		cleaned := strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, item)
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == "" {
			continue
		}
		if len([]rune(cleaned)) > dockerMonitorKeywordLen {
			return nil, NewHTTPError(400, "关键字过长（单个最多 100 个字符）")
		}
		key := strings.ToLower(cleaned)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, cleaned)
		if len(out) > dockerMonitorMaxKeywords {
			return nil, NewHTTPError(400, "关键字数量过多（最多 50 个）")
		}
	}
	return out, nil
}

// normalizeDockerMonitorNotifyKeywords 把「锁定通知关键字」收敛为已配置关键字的子集：
// 忽略大小写与重复，统一保存关键字列表里的原始写法。
func normalizeDockerMonitorNotifyKeywords(raw, keywords []string) []string {
	canon := map[string]string{}
	for _, kw := range keywords {
		key := strings.ToLower(kw)
		if key != "" {
			canon[key] = kw
		}
	}
	out := []string{}
	seen := map[string]bool{}
	for _, item := range raw {
		key := strings.ToLower(strings.TrimSpace(item))
		kw, ok := canon[key]
		if !ok || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, kw)
	}
	return out
}

// dockerMonitorNotifyLocked 判断命中的关键字是否属于「锁定通知」列表。
func dockerMonitorNotifyLocked(keyword string, cfg dockerMonitorConfig) bool {
	for _, kw := range cfg.NotifyKeywords {
		if strings.EqualFold(kw, keyword) {
			return true
		}
	}
	return false
}

// dockerMonitorShouldNotify 判断同一容器同一关键字是否已过通知冷却期。
func dockerMonitorShouldNotify(containerID, keyword string, now time.Time) bool {
	key := containerID + "\x00" + strings.ToLower(keyword)
	dockerMonitorNotifyMu.Lock()
	defer dockerMonitorNotifyMu.Unlock()
	if last, ok := dockerMonitorNotifyLast[key]; ok && now.Sub(last) < dockerMonitorNotifyCooldown {
		return false
	}
	dockerMonitorNotifyLast[key] = now
	// 清理一天前的冷却记录，避免长期运行后 map 无限增长。
	if len(dockerMonitorNotifyLast) > 4096 {
		for k, ts := range dockerMonitorNotifyLast {
			if now.Sub(ts) > 24*time.Hour {
				delete(dockerMonitorNotifyLast, k)
			}
		}
	}
	return true
}

// dockerMonitorMatch 判断一行日志命中的规则：优先返回关键字命中，其次疑似报错。
func dockerMonitorMatch(line string, cfg dockerMonitorConfig) (kind, keyword string) {
	lower := strings.ToLower(line)
	for _, kw := range cfg.Keywords {
		if kw == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(kw)) {
			return "keyword", kw
		}
	}
	if cfg.CaptureErrors && dockerMonitorErrorRe.MatchString(line) {
		return "error", ""
	}
	return "", ""
}

func dockerMonitorLineHash(line string) string {
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:8])
}

func parseDockerMonitorCursorTS(s string) (time.Time, bool) {
	if strings.TrimSpace(s) == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// dockerMonitorParseLogOutput 解析 `docker logs --timestamps` 输出（stdout + stderr 合并），
// 去掉 ANSI 转义并按时间戳升序排列。无时间戳前缀的行按 fallback 时间处理。
func dockerMonitorParseLogOutput(out string, fallback time.Time) []dockerMonitorLogLine {
	lines := []dockerMonitorLogLine{}
	for _, raw := range strings.Split(out, "\n") {
		raw = strings.TrimRight(raw, "\r")
		if strings.TrimSpace(raw) == "" {
			continue
		}
		ts := fallback
		body := raw
		if m := dockerMonitorTSRe.FindStringSubmatch(raw); m != nil {
			body = m[2]
			if t, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
				ts = t
			}
		}
		body = strings.TrimSpace(dockerMonitorANSIRe.ReplaceAllString(body, ""))
		if body == "" {
			continue
		}
		lines = append(lines, dockerMonitorLogLine{
			TS: ts, Line: body, Hash: dockerMonitorLineHash(body),
		})
	}
	sort.SliceStable(lines, func(i, j int) bool {
		return lines[i].TS.Before(lines[j].TS)
	})
	return lines
}

// dockerMonitorFilterLines 按游标增量处理日志行：跳过已处理过的行，命中规则的行转为记录，
// 同时推进游标（同一时间戳的日志用哈希集合去重，避免 --since 边界重叠重复抓取）。
func dockerMonitorFilterLines(lines []dockerMonitorLogLine, cur dockerMonitorCursor, cfg dockerMonitorConfig, containerID, containerName string) ([]dockerMonitorRecord, dockerMonitorCursor) {
	out := []dockerMonitorRecord{}
	lastT, hasLast := parseDockerMonitorCursorTS(cur.LastTS)
	seen := map[string]bool{}
	for _, h := range cur.LastHashes {
		seen[h] = true
	}
	for _, ln := range lines {
		if hasLast {
			if ln.TS.Before(lastT) {
				continue
			}
			if ln.TS.Equal(lastT) && seen[ln.Hash] {
				continue
			}
		}
		if !hasLast || ln.TS.After(lastT) {
			lastT = ln.TS
			hasLast = true
			seen = map[string]bool{ln.Hash: true}
		} else {
			seen[ln.Hash] = true
		}
		kind, kw := dockerMonitorMatch(ln.Line, cfg)
		if kind == "" {
			continue
		}
		notify := kind == "keyword" && dockerMonitorNotifyLocked(kw, cfg)
		out = append(out, dockerMonitorRecord{
			ID:          randomHex(12),
			TS:          ln.TS.UnixNano(),
			Time:        ln.TS.Local().Format("2006-01-02 15:04:05"),
			Container:   containerName,
			ContainerID: containerID,
			Kind:        kind,
			Keyword:     kw,
			Line:        truncateStr(ln.Line, dockerMonitorMaxLineLen),
			Notify:      notify,
		})
	}
	next := cur
	if hasLast {
		next.LastTS = lastT.UTC().Format(time.RFC3339Nano)
		hashes := make([]string, 0, len(seen))
		for h := range seen {
			hashes = append(hashes, h)
		}
		sort.Strings(hashes)
		if len(hashes) > 200 {
			hashes = hashes[:200]
		}
		next.LastHashes = hashes
	}
	return out, next
}

// dockerMonitorScanContainer 抓取单个运行中容器自游标以来的日志并筛选命中记录。
func dockerMonitorScanContainer(cfg dockerMonitorConfig, cur dockerMonitorCursor, id, name string, now time.Time) ([]dockerMonitorRecord, dockerMonitorCursor) {
	// 首次扫描只回看最近一小段时间，避免开启监视后把历史日志全部抓一遍。
	since := now.Add(-dockerMonitorInterval - 5*time.Second)
	if lastT, ok := parseDockerMonitorCursorTS(cur.LastTS); ok {
		// 向前多取 2 秒重叠，由游标哈希去重兜底，防止同一秒内新日志漏抓。
		since = lastT.Add(-2 * time.Second)
	}
	res := dockerRun(dockerMonitorLogTimeout, "logs", "--since", since.UTC().Format(time.RFC3339),
		"--timestamps", "--tail", "500", id)
	if res.Code != 0 {
		return nil, cur
	}
	lines := dockerMonitorParseLogOutput(res.Stdout+"\n"+res.Stderr, now)
	return dockerMonitorFilterLines(lines, cur, cfg, id, name)
}

// dockerMonitorScanOnce 执行一次全量扫描（仅处理运行中的容器）。
func dockerMonitorScanOnce() {
	dockerMonitorScanMu.Lock()
	defer dockerMonitorScanMu.Unlock()

	dockerMonitorMu.Lock()
	cfg := loadDockerMonitorConfig()
	if !cfg.Enabled || (!cfg.CaptureErrors && len(cfg.Keywords) == 0) {
		dockerMonitorMu.Unlock()
		return
	}
	state := loadDockerMonitorState()
	dockerMonitorMu.Unlock()

	cfgBefore, _ := json.Marshal(cfg)
	now := time.Now()
	newRecords := []dockerMonitorRecord{}
	present := map[string]bool{}
	psOK := false

	// 与 Docker 实时采集一致：后台扫描在只读节点作用域内执行，避免与请求级节点覆盖串台。
	readNodeScope(func() {
		items, res := dockerJSONLines("ps", "--format", "{{json .}}")
		if res.Code != 0 {
			return
		}
		psOK = true
		for _, it := range items {
			stateName := str(it["State"])
			status := str(it["Status"])
			if !(strings.EqualFold(stateName, "running") || strings.HasPrefix(status, "Up")) {
				continue
			}
			id := str(it["ID"])
			if id == "" {
				id = str(it["Id"])
			}
			name := str(it["Names"])
			if name == "" {
				name = str(it["Name"])
			}
			if id == "" {
				continue
			}
			if len(id) > 12 {
				id = id[:12]
			}
			present[id] = true
			recs, next := dockerMonitorScanContainer(cfg, state.Containers[id], id, name, now)
			state.Containers[id] = next
			newRecords = append(newRecords, recs...)
		}
	})
	// docker ps 失败（Docker 暂时不可用/超时）时，present 为空并不代表容器都被删除；
	// 此时保留原有游标且不落盘，等恢复后按旧游标增量扫描，避免重复记录和重复通知。
	if !psOK {
		return
	}

	// 清理已不在运行列表中的容器游标，避免状态文件无限增长。
	for id := range state.Containers {
		if !present[id] {
			delete(state.Containers, id)
		}
	}
	state.LastScan = now.Format("2006-01-02 15:04:05")

	dockerMonitorMu.Lock()
	// 扫描期间配置被修改（关闭监视 / 改关键字）：丢弃本次结果，避免按旧规则落盘。
	cfgAfter := loadDockerMonitorConfig()
	cfgAfterJSON, _ := json.Marshal(cfgAfter)
	if string(cfgBefore) != string(cfgAfterJSON) {
		dockerMonitorMu.Unlock()
		return
	}
	if len(newRecords) > 0 {
		recs := loadDockerMonitorRecords()
		recs = append(recs, newRecords...)
		if len(recs) > dockerMonitorMaxRecords {
			recs = recs[len(recs)-dockerMonitorMaxRecords:]
		}
		_ = WriteJSONFile(DataPath("docker_monitor_records.json"), recs)
	}
	_ = WriteJSONFile(DataPath("docker_monitor_state.json"), state)
	dockerMonitorMu.Unlock()

	// 命中「锁定通知关键字」的记录通过通知模块推送（信息推送渠道），并写入通知日志。
	// 放在锁外执行：推送涉及外部 HTTP 请求，不能阻塞配置保存 / 记录查询接口。
	for _, rec := range newRecords {
		if rec.Kind != "keyword" || !rec.Notify {
			continue
		}
		if !dockerMonitorShouldNotify(rec.ContainerID, rec.Keyword, now) {
			continue
		}
		msg := fmt.Sprintf("【Graw Docker监视】容器 %s 命中锁定关键字「%s」：%s",
			defaultString(rec.Container, rec.ContainerID), rec.Keyword, truncateStr(rec.Line, 300))
		sent, failed := pushAll(msg)
		appendNotifyLog(msg, sent, failed)
	}
}

// StartDockerMonitor 启动 Docker 监视后台协程（每 10 秒扫描一次运行中容器日志）。
func StartDockerMonitor() {
	go func() {
		ticker := time.NewTicker(dockerMonitorInterval)
		defer ticker.Stop()
		for range ticker.C {
			func() {
				defer func() { _ = recover() }()
				dockerMonitorScanOnce()
			}()
		}
	}()
}

func registerDockerMonitorRoutes(a *App) {
	a.Get("/api/docker/monitor", perm("docker"), func(w http.ResponseWriter, r *http.Request) error {
		dockerMonitorMu.Lock()
		cfg := loadDockerMonitorConfig()
		state := loadDockerMonitorState()
		count := len(loadDockerMonitorRecords())
		dockerMonitorMu.Unlock()
		return WriteJSON(w, 200, map[string]any{
			"enabled":         cfg.Enabled,
			"capture_errors":  cfg.CaptureErrors,
			"keywords":        cfg.Keywords,
			"notify_keywords": cfg.NotifyKeywords,
			"last_scan":       state.LastScan,
			"record_count":    count,
		})
	})
	a.Put("/api/docker/monitor", perm("docker"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Enabled        bool     `json:"enabled"`
			CaptureErrors  bool     `json:"capture_errors"`
			Keywords       []string `json:"keywords"`
			NotifyKeywords []string `json:"notify_keywords"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		keywords, err := normalizeDockerMonitorKeywords(req.Keywords)
		if err != nil {
			return err
		}
		notifyKeywords := normalizeDockerMonitorNotifyKeywords(req.NotifyKeywords, keywords)
		cfg := dockerMonitorConfig{
			Enabled:        req.Enabled,
			CaptureErrors:  req.CaptureErrors,
			Keywords:       keywords,
			NotifyKeywords: notifyKeywords,
		}
		dockerMonitorMu.Lock()
		defer dockerMonitorMu.Unlock()
		if err := WriteJSONFile(DataPath("docker_monitor.json"), cfg); err != nil {
			return err
		}
		// 配置变更后重置游标：下次扫描只从最近一小段时间开始，避免按新规则回扫历史日志。
		_ = WriteJSONFile(DataPath("docker_monitor_state.json"),
			dockerMonitorState{Containers: map[string]dockerMonitorCursor{}})
		if cfg.Enabled {
			// 开启 / 修改配置后立即异步扫描一次（等本函数解锁后执行），不必等下一个 10 秒周期。
			go func() {
				defer func() { _ = recover() }()
				dockerMonitorScanOnce()
			}()
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "enabled": cfg.Enabled, "capture_errors": cfg.CaptureErrors,
			"keywords": cfg.Keywords, "notify_keywords": cfg.NotifyKeywords,
		})
	})
	a.Get("/api/docker/monitor/records", perm("docker"), func(w http.ResponseWriter, r *http.Request) error {
		dockerMonitorMu.Lock()
		recs := loadDockerMonitorRecords()
		lastScan := loadDockerMonitorState().LastScan
		dockerMonitorMu.Unlock()
		sort.SliceStable(recs, func(i, j int) bool {
			return recs[i].TS > recs[j].TS
		})
		return WriteJSON(w, 200, map[string]any{
			"records": recs, "count": len(recs), "last_scan": lastScan,
		})
	})
	a.Delete("/api/docker/monitor/records", perm("docker"), func(w http.ResponseWriter, r *http.Request) error {
		dockerMonitorMu.Lock()
		err := WriteJSONFile(DataPath("docker_monitor_records.json"), []dockerMonitorRecord{})
		dockerMonitorMu.Unlock()
		if err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
}
