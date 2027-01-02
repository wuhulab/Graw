package graw

// 面板自身版本检查与一键更新（/api/update/*）。
//
// 设计要点（与旧版直接 `sh -c "cd dir && docker compose up -d"` 的本质区别）：
//   - 真正的拉镜像/重建动作在**独立更新容器**（helper）内执行，即使面板容器
//     被 stop/重建，更新进程也不会被连带杀死；日志由 helper 直接追加到
//     data/update.log，面板重建后仍可查看完整结果。
//   - 自身容器定位不再只依赖 hostname：依次尝试 GRAW_CONTAINER_NAME / hostname /
//     /proc 容器 ID / 标准容器名 graw-panel / 特征打分，兼容 host 网络部署。
//   - compose 上下文从容器 labels 读取项目目录、配置文件列表、项目名与服务名；
//     helper 把宿主机目录按**相同绝对路径**挂载，避免相对路径在容器内解析后
//     被宿主机 daemon 指向错误位置；官方镜像部署还会生成 override 文件把镜像
//     tag 固定到 Docker Hub 最新语义版本（修复 compose 里固定 tag 时更新无效）。
//   - docker run 单容器部署支持按原容器 inspect 参数同配置重建（独立 helper
//     容器通过 Docker Engine API 完成创建/启停/回滚），失败自动恢复旧容器。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const updateImageRepo = "shunx/graw"

var (
	// updateVersionTagRe 只接受语义版本 tag（1.2.3 / v1.2.3），过滤 latest、buildcache 等非版本标签。
	updateVersionTagRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)
	updateNonDigitRe   = regexp.MustCompile(`[^0-9].*$`)
	composeServiceRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	procContainerIDRe  = regexp.MustCompile(`[0-9a-f]{64}`)
)

// updateState 记录本进程是否已有更新任务在执行（防并发）。
var updateState struct {
	sync.Mutex
	running bool
}

func updateBegin() bool {
	updateState.Lock()
	defer updateState.Unlock()
	if updateState.running {
		return false
	}
	updateState.running = true
	return true
}

func updateEnd() {
	updateState.Lock()
	updateState.running = false
	updateState.Unlock()
}

func updateIsRunning() bool {
	updateState.Lock()
	defer updateState.Unlock()
	return updateState.running
}

// appendUpdateLog 向 data/update.log 追加一行带时间戳的日志（失败静默，不影响主流程）。
func appendUpdateLog(format string, args ...any) {
	f, err := os.OpenFile(DataPath("update.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
}

// --- 版本比较与查询 ---

func versionKey(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, _ := strconv.Atoi(updateNonDigitRe.ReplaceAllString(p, ""))
		out = append(out, n)
	}
	return out
}

func compareVersion(a, b string) int {
	ka, kb := versionKey(a), versionKey(b)
	n := len(ka)
	if len(kb) > n {
		n = len(kb)
	}
	for i := 0; i < n; i++ {
		va, vb := 0, 0
		if i < len(ka) {
			va = ka[i]
		}
		if i < len(kb) {
			vb = kb[i]
		}
		if va > vb {
			return 1
		}
		if va < vb {
			return -1
		}
	}
	return 0
}

// latestVersionCache 缓存成功查询到的 Hub 最新版本，避免更新轮询期间反复请求 Docker Hub。
// 只缓存成功结果：查询失败时不缓存，下次检查立即重试。
var latestVersionCache struct {
	sync.Mutex
	value string
	at    time.Time
}

const latestVersionCacheTTL = 60 * time.Second

// fetchLatestVersion 查询 Docker Hub 上最新的语义版本 tag；网络/解析失败返回空串。
// 不能直接取 tags 接口第一条：仓库里可能存在 buildcache / latest 等非版本标签。
func fetchLatestVersion() string {
	latestVersionCache.Lock()
	if latestVersionCache.value != "" && time.Since(latestVersionCache.at) < latestVersionCacheTTL {
		value := latestVersionCache.value
		latestVersionCache.Unlock()
		return value
	}
	latestVersionCache.Unlock()

	client := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequest(http.MethodGet,
		"https://hub.docker.com/v2/repositories/"+updateImageRepo+"/tags?page_size=100&ordering=last_updated", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Graw-Panel")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var payload struct {
		Results []struct {
			Name string `json:"name"`
		} `json:"results"`
	}
	if json.NewDecoder(resp.Body).Decode(&payload) != nil {
		return ""
	}
	latest := ""
	for _, item := range payload.Results {
		name := strings.TrimSpace(item.Name)
		if !updateVersionTagRe.MatchString(name) {
			continue
		}
		if latest == "" || compareVersion(name, latest) > 0 {
			latest = name
		}
	}
	latest = strings.TrimPrefix(latest, "v")
	if latest != "" {
		latestVersionCache.Lock()
		latestVersionCache.value = latest
		latestVersionCache.at = time.Now()
		latestVersionCache.Unlock()
	}
	return latest
}

// --- 自身容器定位 ---

// parseImageRef 拆分镜像引用为仓库名与 tag（去掉 @digest；兼容 registry:port 写法）。
func parseImageRef(image string) (repo, tag string) {
	image = strings.TrimSpace(image)
	if i := strings.Index(image, "@"); i >= 0 {
		image = image[:i]
	}
	lastSlash := strings.LastIndex(image, "/")
	if i := strings.LastIndex(image, ":"); i > lastSlash {
		return image[:i], image[i+1:]
	}
	return image, ""
}

func containerImage(self map[string]any) string {
	return strings.TrimSpace(str(mapOf(self["Config"])["Image"]))
}

func containerLabels(self map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range mapOf(mapOf(self["Config"])["Labels"]) {
		out[k] = str(v)
	}
	return out
}

func containerName(self map[string]any) string {
	return strings.TrimPrefix(strings.TrimSpace(str(self["Name"])), "/")
}

// cleanBindDest 归一化挂载目标路径（去掉首尾斜杠，便于比较）。
func cleanBindDest(p string) string {
	p = strings.TrimSpace(filepath.ToSlash(p))
	return strings.Trim(p, "/")
}

// containerBindMap 汇总容器绑定/卷挂载：归一化目标路径 → 宿主机源路径。
// Mounts 里的 Source 对 bind 和 volume 都是宿主机路径（命名卷为
// /var/lib/docker/volumes/<卷名>/_data），优先采用；HostConfig.Binds 作为兜底，
// 命名卷在 Binds 里只有卷名（如 graw-data），不能当宿主机路径传给 docker -v。
func containerBindMap(self map[string]any) map[string]string {
	out := map[string]string{}
	for _, m := range sliceOf(self["Mounts"]) {
		mm := mapOf(m)
		typ := strings.ToLower(strings.TrimSpace(str(mm["Type"])))
		if typ != "bind" && typ != "volume" {
			continue
		}
		dest := cleanBindDest(str(mm["Destination"]))
		if dest == "" {
			continue
		}
		src := strings.TrimSpace(str(mm["Source"]))
		if src == "" {
			src = strings.TrimSpace(str(mm["Name"]))
		}
		if src != "" {
			out[dest] = src
		}
	}
	hc := mapOf(self["HostConfig"])
	for _, b := range toStringSlice(hc["Binds"]) {
		parts := strings.SplitN(b, ":", 3)
		if len(parts) < 2 {
			continue
		}
		if dest := cleanBindDest(parts[1]); dest != "" && parts[0] != "" {
			if _, exists := out[dest]; !exists {
				out[dest] = parts[0]
			}
		}
	}
	return out
}

// panelContainerScore 给候选容器打「像面板自身」的分（host 网络下用于兜底定位）。
// 阈值 7 高于更新 helper 等兄弟容器（官方镜像 3 + 名称前缀 1 + docker.sock 1 = 5）。
func panelContainerScore(self map[string]any) int {
	// 更新 helper 自带同样的镜像、data 挂载和 docker.sock，不能参与自身容器打分。
	if containerLabels(self)["graw.update.helper"] == "1" {
		return -1
	}
	score := 0
	if repo, _ := parseImageRef(containerImage(self)); repo == updateImageRepo {
		score += 3
	}
	name := containerName(self)
	if name == "graw-panel" {
		score += 3
	} else if strings.HasPrefix(name, "graw") {
		score += 1
	}
	binds := containerBindMap(self)
	hostRootDest := cleanBindDest(GetConfig().HostRoot)
	if _, ok := binds["host"]; ok {
		score += 2
	} else if hostRootDest != "" {
		if _, ok := binds[hostRootDest]; ok {
			score += 2
		}
	}
	dataDest := cleanBindDest(GetConfig().DataDir)
	if _, ok := binds["app/backend/data"]; ok {
		score += 2
	} else if dataDest != "" {
		if _, ok := binds[dataDest]; ok {
			score += 2
		}
	}
	for dest := range binds {
		if strings.HasSuffix(dest, "var/run/docker.sock") {
			score += 1
			break
		}
	}
	if envData := strings.TrimRight(strings.TrimSpace(os.Getenv("GRAW_HOST_DATA")), "/"); envData != "" {
		src := binds["app/backend/data"]
		if dataDest != "" && binds[dataDest] != "" {
			src = binds[dataDest]
		}
		if src != "" && strings.TrimRight(src, "/") == envData {
			score += 6
		}
	}
	return score
}

// containerIDFromProc 从 /proc 解析 64 位容器 ID（cgroup v1 / host cgroupns 时可用）。
func containerIDFromProc() string {
	for _, path := range []string{"/proc/self/cgroup", "/proc/1/cpuset"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if m := procContainerIDRe.FindString(string(data)); m != "" {
			return m
		}
	}
	return ""
}

// selfContainer 定位面板自身容器（不依赖 hostname 一定是容器 ID）。
//
// 顺序：显式 GRAW_CONTAINER_NAME → hostname/HOSTNAME → /proc 容器 ID →
// 标准名 graw-panel（需特征分达标）→ 遍历运行中容器按特征打分取唯一最高分。
func selfContainer() (map[string]any, error) {
	seen := map[string]bool{}
	tryInspect := func(ref string) map[string]any {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			return nil
		}
		seen[ref] = true
		raw, err := dockerInspectRaw(ref)
		if err != nil || len(raw) == 0 {
			return nil
		}
		return raw
	}
	if v := strings.TrimSpace(os.Getenv("GRAW_CONTAINER_NAME")); v != "" {
		if raw := tryInspect(v); raw != nil && isPanelSelfCandidate(raw, true) {
			return raw, nil
		}
	}
	if h, _ := os.Hostname(); strings.TrimSpace(h) != "" {
		if raw := tryInspect(h); raw != nil && isPanelSelfCandidate(raw, false) {
			return raw, nil
		}
	}
	if h := strings.TrimSpace(os.Getenv("HOSTNAME")); h != "" {
		if raw := tryInspect(h); raw != nil && isPanelSelfCandidate(raw, false) {
			return raw, nil
		}
	}
	if cid := containerIDFromProc(); cid != "" {
		if raw := tryInspect(cid); raw != nil && isPanelSelfCandidate(raw, true) {
			return raw, nil
		}
	}
	// host 网络下 hostname 是宿主机名；标准部署（README / compose）容器名均为 graw-panel。
	if raw := tryInspect("graw-panel"); raw != nil && isPanelSelfCandidate(raw, false) {
		return raw, nil
	}
	res := dockerRun(10*time.Second, "ps", "-q", "--no-trunc")
	if res.Code != 0 {
		return nil, fmt.Errorf("%s", cleanDockerReason(res.Err, res.Stderr))
	}
	var best map[string]any
	bestScore := 0
	tie := false
	for _, id := range strings.Fields(res.Stdout) {
		raw, err := dockerInspectRaw(id)
		if err != nil || len(raw) == 0 {
			continue
		}
		s := panelContainerScore(raw)
		if s > bestScore {
			best, bestScore, tie = raw, s, false
		} else if s == bestScore && s > 0 {
			tie = true
		}
	}
	if best != nil && bestScore >= 7 && !tie {
		return best, nil
	}
	return nil, fmt.Errorf("无法唯一确定面板自身容器（host 网络下请设置 GRAW_CONTAINER_NAME 显式指定）")
}

// containerRunning 判断 inspect 结果里的容器当前是否处于运行状态。
func containerRunning(self map[string]any) bool {
	return boolOf(mapOf(self["State"])["Running"])
}

// isPanelSelfCandidate 校验候选容器是否可作为面板自身。
// explicit=true 表示来自 GRAW_CONTAINER_NAME 或 /proc 容器 ID（身份明确，只需在运行）；
// 其余来源（hostname / HOSTNAME / graw-panel）必须运行中且面板特征分达标，
// 避免 host 网络下把同名或已停止的其它容器误认成面板。
func isPanelSelfCandidate(self map[string]any, explicit bool) bool {
	if !containerRunning(self) {
		return false
	}
	if explicit {
		return true
	}
	return panelContainerScore(self) >= 7
}

// toHostFsPath 把容器内路径（可能位于 HOST_ROOT 挂载点下）还原为宿主机绝对路径。
// 非容器或无法识别时原样返回；相对路径返回空串（docker 挂载源必须绝对路径）。
func toHostFsPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	if root := strings.TrimRight(filepath.ToSlash(strings.TrimSpace(GetConfig().HostRoot)), "/"); root != "" {
		if clean == root {
			return "/"
		}
		if strings.HasPrefix(clean, root+"/") {
			clean = "/" + strings.TrimPrefix(clean, root+"/")
		}
	}
	if !strings.HasPrefix(clean, "/") {
		return ""
	}
	return clean
}

// containerPathToHost 优先按自身容器的 bind/volume 挂载反解容器路径对应的宿主机源路径，
// 反解不到时再退回 HOST_ROOT 映射。用于 GRAW_COMPOSE_DIR、docker.sock 等用户填写的
// 容器内路径（自定义挂载点场景）。
func containerPathToHost(self map[string]any, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	if clean == "." || !strings.HasPrefix(clean, "/") {
		return ""
	}
	binds := containerBindMap(self)
	bestDest, bestSrc := "", ""
	for dest, src := range binds {
		if dest == "" || src == "" {
			continue
		}
		d := "/" + strings.Trim(dest, "/")
		if clean == d || strings.HasPrefix(clean, d+"/") {
			if len(d) > len(bestDest) {
				bestDest, bestSrc = d, src
			}
		}
	}
	if bestDest != "" {
		res := strings.TrimRight(bestSrc, "/") + strings.TrimPrefix(clean, bestDest)
		if !strings.HasPrefix(res, "/") {
			res = "/" + res
		}
		return res
	}
	return toHostFsPath(clean)
}

// resolveHostDataDir 求面板 data 目录在宿主机上的路径（helper 挂载 data 目录用）。
// 优先按自身容器实际挂载匹配，其次 GRAW_DATA_DIR 对应默认挂载点，最后 GRAW_HOST_DATA。
func resolveHostDataDir(self map[string]any) string {
	binds := containerBindMap(self)
	dataDest := cleanBindDest(GetConfig().DataDir)
	if src := binds[dataDest]; src != "" {
		return src
	}
	if src := binds["app/backend/data"]; src != "" {
		return src
	}
	return strings.TrimRight(strings.TrimSpace(GetConfig().HostDataDir), "/")
}

// isDockerMountSource 判断字符串能否作为 docker -v 的挂载源：
// 宿主机绝对路径或合法的 Docker 命名卷名（用于 Mounts 缺失时 Binds 兜底）。
func isDockerMountSource(src string) bool {
	src = strings.TrimSpace(src)
	if src == "" {
		return false
	}
	if strings.HasPrefix(src, "/") {
		return true
	}
	for i, r := range src {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			continue
		}
		if i > 0 && (r == '_' || r == '.' || r == '-') {
			continue
		}
		return false
	}
	return true
}

// dockerSocketSpec 计算 helper 容器的 Docker 接入方式：
// unix socket 返回宿主机 socket 路径（helper 内统一挂载到 /var/run/docker.sock），
// 非 unix（如 tcp://）返回原始 DOCKER_HOST 字符串交由 helper 通过环境变量连接。
func dockerSocketSpec(self map[string]any) (mountHostPath, dockerHostEnv string) {
	dh := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	if dh == "" {
		dh = "unix:///var/run/docker.sock"
	}
	if strings.HasPrefix(dh, "unix://") {
		return containerPathToHost(self, strings.TrimPrefix(dh, "unix://")), ""
	}
	return "", dh
}

// helperBinaryFromSelf 推导 helper 容器内要执行的 graw-go 可执行路径。
func helperBinaryFromSelf(self map[string]any) string {
	if v := strings.TrimSpace(os.Getenv("GRAW_UPDATE_HELPER_BIN")); v != "" {
		return v
	}
	cfg := mapOf(self["Config"])
	for _, key := range []string{"Entrypoint", "Cmd"} {
		arr := toStringSlice(cfg[key])
		if len(arr) == 0 {
			continue
		}
		p := strings.TrimSpace(arr[0])
		if strings.HasPrefix(p, "/") && strings.Contains(strings.ToLower(filepath.Base(p)), "graw") {
			return p
		}
	}
	return "/app/backend-go/graw-go"
}

// --- compose 上下文 ---

type composeUpdateInfo struct {
	WorkingDir  string   // 宿主机视角的 compose 项目目录
	ConfigFiles []string // 宿主机视角的 compose 配置文件列表
	Project     string
	Service     string
}

func (c composeUpdateInfo) available() bool {
	return c.WorkingDir != "" || len(c.ConfigFiles) > 0
}

func composeInfoFromLabels(labels map[string]string) composeUpdateInfo {
	info := composeUpdateInfo{
		WorkingDir: strings.TrimSpace(labels["com.docker.compose.project.working_dir"]),
		Project:    strings.TrimSpace(labels["com.docker.compose.project"]),
		Service:    strings.TrimSpace(labels["com.docker.compose.service"]),
	}
	for _, f := range strings.Split(labels["com.docker.compose.project.config_files"], ",") {
		if f = strings.TrimSpace(f); f != "" {
			// 过滤上一次更新临时追加的 override 文件，避免下次更新把它当基础配置重复传入
			if filepath.Base(filepath.ToSlash(f)) == "update-override.yml" {
				continue
			}
			info.ConfigFiles = append(info.ConfigFiles, f)
		}
	}
	if info.WorkingDir == "" && len(info.ConfigFiles) > 0 {
		info.WorkingDir = filepath.Dir(info.ConfigFiles[0])
	}
	return info
}

// composeInfoForSelf 从自身容器 labels 解析 compose 上下文，并处理 GRAW_COMPOSE_DIR 显式覆盖。
// labels 里的路径本身就是宿主机视角；GRAW_COMPOSE_DIR 兼容宿主机路径与容器内可见路径。
// 目录存在性不再依赖面板容器内 os.Stat：宿主机路径会由 docker daemon 挂载进 helper。
func composeInfoForSelf(self map[string]any) composeUpdateInfo {
	info := composeInfoFromLabels(containerLabels(self))
	if envRaw := strings.TrimSpace(os.Getenv("GRAW_COMPOSE_DIR")); envRaw != "" {
		if envHost := containerPathToHost(self, envRaw); envHost != "" {
			labelHost := strings.TrimSpace(info.WorkingDir)
			if labelHost == "" || filepath.Clean(labelHost) != filepath.Clean(envHost) {
				// 显式改到其它目录时，旧的配置文件列表/项目名不再适用，交由 compose 自动发现。
				info.ConfigFiles = nil
				info.Project = ""
			}
			info.WorkingDir = envHost
		}
	}
	// 配置文件路径统一为宿主机绝对路径
	for i, f := range info.ConfigFiles {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.HasPrefix(f, "/") && info.WorkingDir != "" {
			f = filepath.Join(info.WorkingDir, f)
		}
		info.ConfigFiles[i] = filepath.Clean(f)
	}
	return info
}

// prepareComposeOverride 为官方镜像 compose 部署生成镜像覆盖文件：
// 把服务镜像固定到 Docker Hub 最新语义版本，解决 compose 中 image 固定旧 tag
// 或 latest 滞后导致 pull/up 后版本不变的问题。文件落在 data 目录（已挂入 helper）。
func prepareComposeOverride(self map[string]any, info composeUpdateInfo) (string, error) {
	if len(info.ConfigFiles) == 0 && strings.TrimSpace(info.WorkingDir) == "" {
		return "", nil
	}
	if repo, _ := parseImageRef(containerImage(self)); repo != updateImageRepo {
		return "", nil
	}
	svc := strings.TrimSpace(info.Service)
	if !composeServiceRe.MatchString(svc) {
		return "", nil
	}
	latest := fetchLatestVersion()
	if latest == "" {
		return "", nil
	}
	// 避免 Hub 最新 tag 低于当前运行版本时被降级（例如本地构建的新版镜像）。
	if compareVersion(latest, SelfAppVersion()) < 0 {
		return "", nil
	}
	content := fmt.Sprintf("services:\n  %s:\n    image: %s:%s\n", svc, updateImageRepo, latest)
	path := DataPath("update-override.yml")
	if err := atomicWrite(path, []byte(content), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// --- docker run 重建参数 ---

// buildDockerRunCreateRequest 依据旧容器 inspect 结果构造新容器 create 请求体。
// 只透传重启/挂载/权限等 HostConfig 白名单字段，避免把派生的运行时字段回传引擎。
func buildDockerRunCreateRequest(self map[string]any, targetImage string) (map[string]any, error) {
	cfg := mapOf(self["Config"])
	hc := mapOf(self["HostConfig"])

	networkMode := strings.TrimSpace(str(hc["NetworkMode"]))
	if networkMode == "" || networkMode == "default" {
		networkMode = "bridge"
	}
	if strings.HasPrefix(networkMode, "container:") {
		return nil, fmt.Errorf("面板容器使用 container 网络模式（引用其它容器），无法安全重建，请改用「Docker 管理-容器升级」手动更新")
	}
	if autoRemove, ok := hc["AutoRemove"].(bool); ok && autoRemove {
		return nil, fmt.Errorf("面板容器启用了 --rm（AutoRemove），停止旧容器时会被自动删除而无法回滚，请手动更新")
	}

	create := map[string]any{"Image": targetImage}
	// Config 字段透传：只保留创建容器有效的字段，空值交给镜像默认。
	cfgKeys := []string{
		"User", "Env", "Cmd", "Entrypoint", "WorkingDir", "Labels", "ExposedPorts",
		"Volumes", "Tty", "OpenStdin", "StdinOnce", "StopSignal", "StopTimeout",
		"Healthcheck", "Domainname", "Shell",
	}
	for _, k := range cfgKeys {
		v, ok := cfg[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if strings.TrimSpace(x) == "" {
				continue
			}
		case []any:
			if len(x) == 0 {
				continue
			}
		case map[string]any:
			if len(x) == 0 {
				continue
			}
		case bool:
			if !x {
				continue
			}
		case float64:
			if x == 0 {
				continue
			}
		}
		create[k] = v
	}
	// hostname：仅保留用户显式指定的值；bridge 默认短容器 ID 不传给新容器。
	id := str(self["Id"])
	shortID := id
	if len(shortID) > 12 {
		shortID = shortID[:12]
	}
	if hostname := strings.TrimSpace(str(cfg["Hostname"])); hostname != "" && (shortID == "" || hostname != shortID) {
		create["Hostname"] = hostname
	}

	newHC := map[string]any{}
	binds := toStringSlice(hc["Binds"])
	if len(binds) == 0 {
		binds = bindsFromInspectMounts(self)
	}
	if len(binds) > 0 {
		newHC["Binds"] = binds
	}
	newHC["NetworkMode"] = networkMode

	hcPassthrough := []string{
		"PortBindings", "PidMode", "RestartPolicy", "Devices", "CapAdd", "CapDrop",
		"ExtraHosts", "Dns", "DnsOptions", "DnsSearch", "LogConfig", "ShmSize",
		"SecurityOpt", "IpcMode", "Ulimits", "Sysctls", "Runtime", "Tmpfs",
		"Memory", "MemorySwap", "NanoCpus", "CpuShares", "CpusetCpus", "PidsLimit",
		"CgroupParent", "CgroupnsMode", "GroupAdd", "UsernsMode", "UTSMode",
	}
	for _, k := range hcPassthrough {
		v, ok := hc[k]
		if !ok || isZeroJSONValue(v) {
			continue
		}
		newHC[k] = v
	}
	for _, k := range []string{"Privileged", "AutoRemove", "ReadonlyRootfs", "OomKillDisable"} {
		if v, ok := hc[k]; ok {
			if b, isBool := v.(bool); isBool && b {
				newHC[k] = true
			}
		}
	}
	create["HostConfig"] = newHC
	return create, nil
}

// bindsFromInspectMounts 把 --mount 语法创建的挂载（Binds 为空时）转换为 -v 风格字符串。
func bindsFromInspectMounts(self map[string]any) []string {
	var binds []string
	for _, m := range sliceOf(self["Mounts"]) {
		mm := mapOf(m)
		typ := strings.ToLower(strings.TrimSpace(str(mm["Type"])))
		if typ != "bind" && typ != "volume" {
			continue
		}
		src := strings.TrimSpace(str(mm["Source"]))
		if src == "" {
			src = strings.TrimSpace(str(mm["Name"]))
		}
		dst := strings.TrimSpace(str(mm["Destination"]))
		if src == "" || dst == "" {
			continue
		}
		entry := src + ":" + dst
		if mode := strings.TrimSpace(str(mm["Mode"])); mode != "" {
			entry += ":" + mode
		}
		binds = append(binds, entry)
	}
	return binds
}

func isZeroJSONValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == "" || x == "0"
	case bool:
		return !x
	case float64:
		return x == 0
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// dockerRunTarget 计算 docker run 单容器部署的目标镜像与 pull 参数。
func dockerRunTarget(self map[string]any) (targetImage, repo, tag string, err error) {
	image := containerImage(self)
	repo, tag = parseImageRef(image)
	if repo != updateImageRepo {
		return "", "", "", NewHTTPError(400, fmt.Sprintf(
			"面板容器镜像 %q 非官方镜像 %s，不支持一键更新，请使用「Docker 管理-容器升级」手动更新。", image, updateImageRepo))
	}
	latest := fetchLatestVersion()
	if latest == "" {
		return "", "", "", NewHTTPError(400, "无法连接 Docker Hub 获取最新版本，请稍后重试或手动更新。")
	}
	return dockerRunTargetForLatest(self, latest)
}

// dockerRunTargetForLatest 根据当前容器镜像与已知的 Hub 最新语义版本计算更新目标。
// 空 tag / latest 也必须改用最高语义版本 tag（Hub 的 latest 可能滞后）；
// 目标版本低于当前运行版本时拒绝，避免通过 API 把面板降级。
func dockerRunTargetForLatest(self map[string]any, latest string) (targetImage, repo, tag string, err error) {
	image := containerImage(self)
	repo, _ = parseImageRef(image)
	if repo != updateImageRepo {
		return "", "", "", NewHTTPError(400, fmt.Sprintf(
			"面板容器镜像 %q 非官方镜像 %s，不支持一键更新，请使用「Docker 管理-容器升级」手动更新。", image, updateImageRepo))
	}
	latest = strings.TrimPrefix(strings.TrimSpace(latest), "v")
	if latest == "" {
		return "", "", "", NewHTTPError(400, "无法连接 Docker Hub 获取最新版本，请稍后重试或手动更新。")
	}
	if compareVersion(latest, SelfAppVersion()) < 0 {
		return "", "", "", NewHTTPError(400, fmt.Sprintf(
			"Docker Hub 最新版本 %s 低于当前版本 %s，已拒绝降级更新。", latest, SelfAppVersion()))
	}
	return updateImageRepo + ":" + latest, updateImageRepo, latest, nil
}

// uniqueContainerName 生成带后缀且长度不超限的临时/备份容器名。
func uniqueContainerName(name, suffix string) string {
	const maxLen = 120
	if len(name)+len(suffix) > maxLen {
		keep := maxLen - len(suffix)
		if keep < 1 {
			keep = 1
		}
		name = name[:keep]
	}
	return name + suffix
}

func buildDockerRunHelperConfig(self map[string]any) (*updateHelperConfig, error) {
	containerID := strings.TrimSpace(str(self["Id"]))
	name := containerName(self)
	if containerID == "" || name == "" {
		return nil, NewHTTPError(400, "无法获取面板自身容器信息，请使用「Docker 管理-容器升级」手动更新。")
	}
	targetImage, repo, tag, err := dockerRunTarget(self)
	if err != nil {
		return nil, err
	}
	create, err := buildDockerRunCreateRequest(self, targetImage)
	if err != nil {
		return nil, NewHTTPError(400, "无法构造容器重建参数："+err.Error())
	}
	ts := time.Now().Format("20060102150405")
	return &updateHelperConfig{
		Mode: "docker-run",
		DockerRun: &dockerRunHelperConfig{
			ContainerID: containerID,
			Name:        name,
			BackupName:  uniqueContainerName(name, "-old-"+ts),
			TempName:    uniqueContainerName(name, "-new-"+ts),
			TargetImage: targetImage,
			PullRepo:    repo,
			PullTag:     tag,
			Create:      create,
		},
	}, nil
}

// --- 独立更新容器启动与跟踪 ---

// launchUpdateHelper 写出 helper 配置并启动独立更新容器（挂载 socket、data、compose 目录）。
// 返回 helper 容器 ID 与名称；配置文件中含容器环境变量等敏感信息，data 目录 0700 +
// 文件 0600，且 helper 读取后会立即删除该文件。
func launchUpdateHelper(cfg *updateHelperConfig, self map[string]any, mountDirs []string) (string, string, error) {
	cfgPath := DataPath("update-helper.json")
	cfg.LogPath = DataPath("update.log")
	dataDir := filepath.Clean(GetConfig().DataDir)
	hostDataDir := resolveHostDataDir(self)
	if !isDockerMountSource(hostDataDir) {
		return "", "", NewHTTPError(400, "无法确定面板数据目录的宿主机路径，无法启动独立更新容器。请为 data 目录配置 bind mount 或设置 GRAW_HOST_DATA。")
	}
	image := containerImage(self)
	if image == "" {
		return "", "", NewHTTPError(400, "无法获取面板镜像信息，无法启动独立更新容器。")
	}
	if err := WriteJSONFile(cfgPath, cfg); err != nil {
		return "", "", NewHTTPError(500, "写入更新配置失败："+err.Error())
	}
	helperBin := helperBinaryFromSelf(self)
	helperName := "graw-update-helper-" + time.Now().Format("20060102150405") + "-" + randomHex(4)
	args := []string{
		"run", "-d", "--rm", "--name", helperName,
		"--label", "graw.update.helper=1",
		"--entrypoint", helperBin,
	}
	if sockHost, dockerHostEnv := dockerSocketSpec(self); sockHost != "" {
		args = append(args, "-v", sockHost+":/var/run/docker.sock")
	} else if dockerHostEnv != "" {
		args = append(args, "-e", "DOCKER_HOST="+dockerHostEnv)
	}
	seenDest := map[string]bool{}
	addMount := func(src, dst string) {
		src = strings.TrimSpace(src)
		dst = filepath.Clean(strings.TrimSpace(dst))
		if src == "" || dst == "" || seenDest[dst] {
			return
		}
		seenDest[dst] = true
		args = append(args, "-v", src+":"+dst)
	}
	addMount(hostDataDir, dataDir)
	for _, d := range mountDirs {
		d = strings.TrimSpace(d)
		if !strings.HasPrefix(d, "/") {
			continue
		}
		d = filepath.Clean(d)
		addMount(d, d)
	}
	// helper 使用当前面板镜像（本地已存在，docker run 默认不会重新拉取）
	args = append(args, image, "self-update-helper", cfgPath)
	res := dockerRun(30*time.Second, args...)
	if res.Code != 0 {
		_ = os.Remove(cfgPath)
		return "", "", NewHTTPError(500, "启动独立更新容器失败："+cleanDockerReason(res.Err, res.Stderr))
	}
	helperID := strings.TrimSpace(res.Stdout)
	return helperID, helperName, nil
}

// trackUpdateHelper 异步等待 helper 结束并复位并发标志；面板容器本身被重建时
// 该协程会随旧容器终止，新容器启动后状态自然复位。
func trackUpdateHelper(helperID, helperName string) {
	go func() {
		defer updateEnd()
		// helper 已退出后清理可能残留的配置文件（正常情况下 helper 启动时会先删除）。
		defer func() { _ = os.Remove(DataPath("update-helper.json")) }()
		if helperID == "" {
			return
		}
		res := dockerRun(3600*time.Second, "wait", helperID)
		if res.Code != 0 {
			low := strings.ToLower(res.Stderr + " " + fmt.Sprint(res.Err))
			if strings.Contains(low, "no such container") || strings.Contains(low, "no such object") {
				// helper 使用 --rm，快速结束时可能已被自动清理；结果已由 helper 写入日志
				return
			}
			appendUpdateLog("等待独立更新容器（%s）结束失败：%s", helperName, cleanDockerReason(res.Err, res.Stderr))
			return
		}
		appendUpdateLog("独立更新容器（%s）已退出，退出码=%s", helperName, strings.TrimSpace(res.Stdout))
	}()
}

// --- 更新启动逻辑 ---

func startComposeUpdate(info composeUpdateInfo, self map[string]any) error {
	mountDirs := []string{}
	if info.WorkingDir != "" {
		mountDirs = append(mountDirs, info.WorkingDir)
	}
	var baseFiles []string
	for _, f := range info.ConfigFiles {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if !strings.HasPrefix(f, "/") {
			if info.WorkingDir == "" {
				continue
			}
			f = filepath.Join(info.WorkingDir, f)
		}
		f = filepath.Clean(f)
		baseFiles = append(baseFiles, f)
		mountDirs = append(mountDirs, filepath.Dir(f))
	}
	if info.WorkingDir == "" && len(baseFiles) > 0 {
		info.WorkingDir = filepath.Dir(baseFiles[0])
		mountDirs = append(mountDirs, info.WorkingDir)
	}
	overrideFile, err := prepareComposeOverride(self, info)
	if err != nil {
		return NewHTTPError(500, "生成更新覆盖配置失败："+err.Error())
	}
	cfg := &updateHelperConfig{
		Mode: "compose",
		Compose: &composeHelperConfig{
			WorkDir:      info.WorkingDir,
			Project:      info.Project,
			ConfigFiles:  baseFiles,
			OverrideFile: overrideFile,
		},
	}
	helperID, helperName, err := launchUpdateHelper(cfg, self, mountDirs)
	if err != nil {
		return err
	}
	appendUpdateLog("已启动独立更新容器（%s，compose 目录：%s），等待执行结果…", helperName, info.WorkingDir)
	trackUpdateHelper(helperID, helperName)
	return nil
}

func startDockerRunUpdate(self map[string]any) error {
	cfg, err := buildDockerRunHelperConfig(self)
	if err != nil {
		return err
	}
	helperID, helperName, err := launchUpdateHelper(cfg, self, nil)
	if err != nil {
		return err
	}
	appendUpdateLog("已启动独立更新容器（%s，docker run 重建，目标镜像：%s），等待执行结果…", helperName, cfg.DockerRun.TargetImage)
	trackUpdateHelper(helperID, helperName)
	return nil
}

// detectUpdateDeployMode 返回 (deploy_mode, deploy_detail)。
func detectUpdateDeployMode() (string, string) {
	if !isRunningInContainer() {
		return "local", "local"
	}
	self, err := selfContainer()
	if err != nil || self == nil {
		return "docker", "unsupported"
	}
	if composeInfoForSelf(self).available() {
		return "docker", "compose"
	}
	if repo, _ := parseImageRef(containerImage(self)); repo == updateImageRepo {
		return "docker", "docker-run"
	}
	return "docker", "unsupported"
}

func registerUpdateRoutes(a *App) {
	a.Get("/api/update/status", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		current := SelfAppVersion()
		latest := fetchLatestVersion()
		deployMode, deployDetail := detectUpdateDeployMode()
		return WriteJSON(w, 200, map[string]any{
			"current_version": current, "latest_version": latest,
			"update_available": latest != "" && compareVersion(latest, current) > 0,
			"deploy_mode":      deployMode, "deploy_detail": deployDetail,
			"updating": updateIsRunning(),
			"check_error": func() any {
				if latest == "" {
					return "无法连接 Docker Hub 获取最新版本"
				}
				return nil
			}(),
		})
	})
	a.Get("/api/update/log", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		data, err := os.ReadFile(DataPath("update.log"))
		if err != nil {
			return WriteJSON(w, 200, map[string]any{"log": "(暂无更新记录)"})
		}
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		if len(lines) > 150 {
			lines = lines[len(lines)-150:]
		}
		return WriteJSON(w, 200, map[string]any{"log": strings.Join(lines, "\n")})
	})
	a.Post("/api/update/apply", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		if !isRunningInContainer() {
			return NewHTTPError(400, "面板当前以本机方式运行，不支持一键更新。请使用 git pull 拉取最新代码后重启服务。")
		}
		if !updateBegin() {
			return NewHTTPError(409, "已有更新任务正在进行，请稍后再试")
		}
		ok := false
		defer func() {
			if !ok {
				updateEnd()
			}
		}()
		self, err := selfContainer()
		if err != nil || self == nil {
			detail := "无法定位面板自身容器"
			if err != nil {
				detail += "：" + err.Error()
			}
			return NewHTTPError(400, detail+"。请设置 GRAW_CONTAINER_NAME 后重试，或使用「Docker 管理-容器升级」手动更新。")
		}
		if info := composeInfoForSelf(self); info.available() {
			if err := startComposeUpdate(info, self); err != nil {
				return err
			}
			ok = true
			return WriteJSON(w, 200, map[string]any{
				"ok": true, "started": true,
				"message": "更新已启动：独立更新容器正在拉取镜像并重建面板容器。重建期间页面会短暂不可用，请稍后刷新；更新结果可查看「更新日志」。",
			})
		}
		if err := startDockerRunUpdate(self); err != nil {
			return err
		}
		ok = true
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "started": true,
			"message": "更新已启动：独立更新容器正在拉取新版镜像并按原配置重建面板容器（挂载、端口、环境变量与启动参数保持不变）。重建期间页面会短暂不可用，请稍后刷新；更新结果可查看「更新日志」。",
		})
	})
}
