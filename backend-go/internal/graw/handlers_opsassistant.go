package graw

// 简单运维助手（Ops Assistant）。
//
// 定位：给管理员一个「只会调终端」的极简 AI 助手——模型只能通过唯一的工具
// run_terminal 在当前管理节点执行 shell 命令，不提供文件、Docker、数据库等其它工具。
//
// 安全边界：
//   - 路由挂 perm("terminal")：与 Web 终端一致，要求管理员且拥有 terminal 模块权限；
//   - 工具白名单只有一个 run_terminal，模型返回其它工具名一律拒绝；
//   - 命令经 HostShell 执行（沿用当前节点作用域：本地/chroot/SSH 远端），
//     每条命令写入审计日志；
//   - 拦截明显破坏宿主机的命令模式（rm -rf /、mkfs、dd 写块设备、关机等）；
//   - 模型凭据保存在 data/opsassistant.json（0600），接口只回 api_key_set。
//
// 执行模式（exec_mode）：
//   - sole：模型返回工具调用后自动执行（受 max_steps 限制，-1 为无限调用）；
//   - approve（默认）：模型返回工具调用后暂停并返回 pending 审批单，用户通过
//     POST /api/opsassistant/approve 批准/拒绝后才继续执行与对话循环；
//     审批单保存在进程内存，15 分钟过期且仅本人可操作。

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

type opsAssistantConfig struct {
	BaseURL        string `json:"base_url"`
	APIKey         string `json:"api_key"`
	Model          string `json:"model"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	MaxSteps       int    `json:"max_steps"` // -1 表示无限调用
	ExecMode       string `json:"exec_mode"` // sole=自动执行 / approve=执行前审批
}

const (
	opsAssistantDefaultBaseURL  = "https://fai.shunx.top/v1"
	opsAssistantDefaultTimeout  = 30
	opsAssistantMaxTimeout      = 300
	opsAssistantDefaultSteps    = -1 // 默认无限调用
	opsAssistantMaxSteps        = 100
	opsAssistantDefaultExecMode = "approve"
	opsAssistantModeSole        = "sole"
	opsAssistantModeApprove     = "approve"
	opsAssistantMaxOutput       = 6000
	opsAssistantMaxMessage      = 4000
	opsAssistantPendingTTL      = 15 * time.Minute
	opsAssistantPendingMax      = 64
)

var opsAssistantBlockedPatterns = []struct {
	re     *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`), "禁止格式化文件系统"},
	{regexp.MustCompile(`(?i)\bdd\b[^\n]*\bof=/dev/`), "禁止 dd 直接写入块设备"},
	{regexp.MustCompile(`(?i)>\s*/dev/(sd|nvme|vd|hd)[a-z0-9]*`), "禁止覆盖块设备"},
	{regexp.MustCompile(`(?i)\b(shutdown|reboot|poweroff|halt)\b`), "禁止通过运维助手关机/重启宿主机"},
	{regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`), "禁止 fork 炸弹"},
}

func opsAssistantConfigPath() string { return DataPath("opsassistant.json") }

func loadOpsAssistantConfig() opsAssistantConfig {
	cfg := opsAssistantConfig{
		BaseURL: opsAssistantDefaultBaseURL, TimeoutSeconds: opsAssistantDefaultTimeout,
		MaxSteps: opsAssistantDefaultSteps, ExecMode: opsAssistantDefaultExecMode,
	}
	_ = ReadJSON(opsAssistantConfigPath(), &cfg)
	return opsAssistantNormalizeConfig(cfg)
}

// opsAssistantNormalizeConfig 归一化配置：补齐默认值并约束范围。
func opsAssistantNormalizeConfig(cfg opsAssistantConfig) opsAssistantConfig {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" {
		cfg.BaseURL = opsAssistantDefaultBaseURL
	}
	cfg.Model = strings.TrimSpace(cfg.Model)
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = opsAssistantDefaultTimeout
	}
	if cfg.TimeoutSeconds > opsAssistantMaxTimeout {
		cfg.TimeoutSeconds = opsAssistantMaxTimeout
	}
	if cfg.MaxSteps == 0 {
		cfg.MaxSteps = opsAssistantDefaultSteps
	}
	if cfg.MaxSteps < -1 {
		cfg.MaxSteps = -1
	}
	if cfg.MaxSteps > opsAssistantMaxSteps {
		cfg.MaxSteps = opsAssistantMaxSteps
	}
	if cfg.ExecMode != opsAssistantModeSole && cfg.ExecMode != opsAssistantModeApprove {
		cfg.ExecMode = opsAssistantDefaultExecMode
	}
	return cfg
}

func saveOpsAssistantConfig(cfg opsAssistantConfig) error {
	CaptureSnapshot("opsassistant-config", "opsassistant", opsAssistantConfigPath())
	return WriteJSONFile(opsAssistantConfigPath(), cfg)
}

func opsAssistantConfigPublic(cfg opsAssistantConfig) map[string]any {
	return map[string]any{
		"base_url": cfg.BaseURL, "model": cfg.Model,
		"api_key_set":     strings.TrimSpace(cfg.APIKey) != "",
		"timeout_seconds": cfg.TimeoutSeconds, "max_steps": cfg.MaxSteps,
		"exec_mode":  cfg.ExecMode,
		"configured": strings.TrimSpace(cfg.BaseURL) != "" && strings.TrimSpace(cfg.Model) != "",
	}
}

func opsAssistantTruncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	// 按字节截断时必须回退到 UTF-8 字符边界，否则中文输出末尾会变成替换字符。
	return truncateStr(s, max) + "\n...[输出过长已截断]"
}

func opsAssistantAuditText(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	return truncateStr(s, 500)
}

// opsAssistantDangerousRM 识别递归+强制删除根目录/系统目录的 rm 命令。
// 单一正则很难覆盖 `rm -r -f /`、`rm --recursive --force /`、`rm -rf -- /`、
// `sudo rm -rf "/"` 等写法；这里按 shell 分隔符拆段并解析 rm 的参数与目标。
func opsAssistantDangerousRM(command string) (string, bool) {
	segments := strings.FieldsFunc(command, func(r rune) bool {
		switch r {
		case ';', '|', '&', '\n', '\r':
			return true
		}
		return false
	})
	for _, seg := range segments {
		tokens := strings.Fields(seg)
		for i, raw := range tokens {
			name := strings.Trim(raw, `"'`)
			if name != "rm" && !strings.HasSuffix(name, "/rm") && !strings.HasSuffix(name, `\rm`) {
				continue
			}
			recursive, force, noPreserve := false, false, false
			targets := []string{}
			optionsDone := false
			for _, tok := range tokens[i+1:] {
				tok = strings.Trim(tok, `"'`)
				if tok == "" {
					continue
				}
				if !optionsDone {
					if tok == "--" {
						optionsDone = true
						continue
					}
					if strings.HasPrefix(tok, "--") {
						switch strings.ToLower(tok) {
						case "--recursive":
							recursive = true
						case "--force":
							force = true
						case "--no-preserve-root":
							noPreserve = true
						}
						continue
					}
					if strings.HasPrefix(tok, "-") && len(tok) > 1 {
						for _, ch := range tok[1:] {
							switch ch {
							case 'r', 'R':
								recursive = true
							case 'f':
								force = true
							}
						}
						continue
					}
				}
				targets = append(targets, tok)
			}
			if noPreserve {
				return "禁止对根目录使用 --no-preserve-root", true
			}
			if !recursive || !force {
				continue
			}
			for _, target := range targets {
				if opsAssistantCriticalRMTarget(path.Clean(target)) {
					return "禁止递归强制删除根目录或系统目录", true
				}
			}
		}
	}
	return "", false
}

// opsAssistantCriticalRMTarget 判断 rm 目标是否为根目录或一级系统目录（含其通配符形式）。
func opsAssistantCriticalRMTarget(clean string) bool {
	if clean == "/" || clean == "/*" {
		return true
	}
	if strings.HasSuffix(clean, "/**") {
		clean = strings.TrimSuffix(clean, "/**")
	} else if strings.HasSuffix(clean, "/*") {
		clean = strings.TrimSuffix(clean, "/*")
	}
	switch clean {
	case "/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64",
		"/opt", "/proc", "/root", "/sbin", "/srv", "/sys", "/usr", "/var":
		return true
	}
	return false
}

func opsAssistantCommandBlocked(command string) (string, bool) {
	if reason, blocked := opsAssistantDangerousRM(command); blocked {
		return reason, true
	}
	for _, item := range opsAssistantBlockedPatterns {
		if item.re.MatchString(command) {
			return item.reason, true
		}
	}
	return "", false
}

// opsAssistantCallModel 调用 OpenAI 兼容 /chat/completions（仅带 run_terminal 工具）。
// 返回 choices[0].message（可能包含 content 与 tool_calls）。
func opsAssistantCallModel(cfg opsAssistantConfig, messages []any, tools []any) (map[string]any, string, any, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.Model) == "" {
		return nil, "", nil, NewHTTPError(400, "请先配置运维助手的模型地址与模型名称")
	}
	body := map[string]any{
		"model": cfg.Model, "messages": messages, "tools": tools, "tool_choice": "auto",
		"max_tokens": 1024,
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest("POST", aiChatURL(cfg.BaseURL), bytes.NewReader(raw))
	if err != nil {
		return nil, "", nil, NewHTTPError(400, "构造模型请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(cfg.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))
	}
	// 与 AI 模块一致：允许本机/内网模型（Ollama 等），拒绝云 metadata 等受保护地址。
	client := NewSafeHTTPClient(120*time.Second, true, true, false)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", nil, NewHTTPError(502, "请求模型失败: "+err.Error())
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", nil, NewHTTPError(502, "模型返回 HTTP "+itoa(resp.StatusCode)+": "+tailText(string(data), 1000))
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, "", nil, NewHTTPError(502, "模型响应不是 JSON")
	}
	choices, _ := parsed["choices"].([]any)
	if len(choices) == 0 {
		return nil, "", nil, NewHTTPError(502, "模型响应缺少 choices")
	}
	msg := mapOf(mapOf(choices[0])["message"])
	if msg == nil {
		msg = map[string]any{}
	}
	return msg, defaultString(str(parsed["model"]), cfg.Model), parsed["usage"], nil
}

// opsAssistantRunTerminal 执行唯一工具 run_terminal，返回给模型的结果文本与前端可展示的轨迹。
func opsAssistantRunTerminal(command string, timeoutOverride int, operator string) (string, map[string]any) {
	command = strings.TrimSpace(command)
	trace := map[string]any{"tool": "run_terminal", "command": command}
	if command == "" {
		trace["exit_code"] = -1
		trace["error"] = "命令不能为空"
		return `{"error":"命令不能为空"}`, trace
	}
	if len(command) > opsAssistantMaxMessage {
		trace["exit_code"] = -1
		trace["error"] = "命令过长"
		return `{"error":"命令过长"}`, trace
	}
	if reason, blocked := opsAssistantCommandBlocked(command); blocked {
		trace["exit_code"] = -1
		trace["blocked"] = true
		trace["error"] = reason
		AuditRecord("运维助手拦截命令", operator, "", opsAssistantAuditText(command))
		out, _ := json.Marshal(map[string]any{"error": reason, "blocked": true})
		return string(out), trace
	}
	timeoutSec := timeoutOverride
	if timeoutSec <= 0 {
		timeoutSec = opsAssistantDefaultTimeout
	}
	if timeoutSec > opsAssistantMaxTimeout {
		timeoutSec = opsAssistantMaxTimeout
	}
	start := time.Now()
	res := HostShell(time.Duration(timeoutSec)*time.Second, command)
	stdout := opsAssistantTruncate(res.Stdout, opsAssistantMaxOutput)
	stderr := opsAssistantTruncate(res.Stderr, opsAssistantMaxOutput)
	trace["exit_code"] = res.Code
	trace["stdout"] = stdout
	trace["stderr"] = stderr
	trace["duration_ms"] = time.Since(start).Milliseconds()
	AuditRecord("运维助手执行命令", operator, "", opsAssistantAuditText(command))
	out, _ := json.Marshal(map[string]any{
		"exit_code": res.Code, "stdout": stdout, "stderr": stderr,
	})
	return string(out), trace
}

func opsAssistantTools() []any {
	return []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "run_terminal",
				"description": "在当前管理节点执行一条非交互式 shell 命令，返回退出码、标准输出与标准错误。这是唯一可用的工具。",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{
							"type":        "string",
							"description": "要执行的 shell 命令（非交互式，如 systemctl status nginx、df -h）",
						},
						"timeout_seconds": map[string]any{
							"type":        "integer",
							"description": "命令超时秒数（1-300，默认 30）",
						},
					},
					"required": []any{"command"},
				},
			},
		},
	}
}

type opsAssistantCall struct {
	ID             string
	Name           string
	Command        string
	TimeoutSeconds int
}

type opsAssistantLoopState struct {
	cfg          opsAssistantConfig
	operator     string
	messages     []any
	traces       []map[string]any
	modelName    string
	usage        any
	lastContent  string
	pendingReply string
	stepsUsed    int
	pendingCalls []opsAssistantCall
	pendingList  []map[string]any
}

type opsAssistantPending struct {
	Username    string
	Config      opsAssistantConfig
	Messages    []any
	Calls       []opsAssistantCall
	Model       string
	Usage       any
	LastContent string
	StepsUsed   int
	CreatedAt   time.Time
}

var (
	opsAssistantPendingMu  sync.Mutex
	opsAssistantPendingMap = map[string]*opsAssistantPending{}
)

func opsAssistantParseCalls(calls []any, cfg opsAssistantConfig) ([]opsAssistantCall, []map[string]any) {
	parsed := make([]opsAssistantCall, 0, len(calls))
	public := make([]map[string]any, 0, len(calls))
	for _, rawCall := range calls {
		call := mapOf(rawCall)
		fn := mapOf(call["function"])
		name := str(fn["name"])
		var args map[string]any
		_ = json.Unmarshal([]byte(str(fn["arguments"])), &args)
		command := ""
		timeout := cfg.TimeoutSeconds
		if name == "run_terminal" {
			command = strings.TrimSpace(str(args["command"]))
			if t := intOf(args["timeout_seconds"]); t > 0 {
				timeout = t
			}
		}
		parsed = append(parsed, opsAssistantCall{
			ID: str(call["id"]), Name: name, Command: command, TimeoutSeconds: timeout,
		})
		public = append(public, map[string]any{
			"id": str(call["id"]), "tool": name, "command": command, "timeout_seconds": timeout,
		})
	}
	return parsed, public
}

// handleToolCalls 把一批工具调用结果写回 messages 并记录前端展示轨迹。
// reject=true 表示用户在审批模式中拒绝了本批命令：不执行，只回传拒绝结果给模型。
func (s *opsAssistantLoopState) handleToolCalls(calls []opsAssistantCall, reject bool) {
	for _, call := range calls {
		if call.Name != "run_terminal" {
			// 工具白名单：只允许 run_terminal，其它名称直接拒绝并回传给模型。
			s.messages = append(s.messages, map[string]any{
				"role": "tool", "tool_call_id": call.ID, "name": call.Name,
				"content": `{"error":"仅允许调用 run_terminal 工具"}`,
			})
			s.traces = append(s.traces, map[string]any{
				"tool": call.Name, "blocked": true, "error": "仅允许调用 run_terminal 工具",
			})
			continue
		}
		if reject {
			s.messages = append(s.messages, map[string]any{
				"role": "tool", "tool_call_id": call.ID, "name": "run_terminal",
				"content": `{"error":"用户拒绝执行该命令","rejected":true}`,
			})
			s.traces = append(s.traces, map[string]any{
				"tool": "run_terminal", "command": call.Command, "rejected": true,
				"error": "用户拒绝执行该命令",
			})
			continue
		}
		resultText, trace := opsAssistantRunTerminal(call.Command, call.TimeoutSeconds, s.operator)
		s.traces = append(s.traces, trace)
		s.messages = append(s.messages, map[string]any{
			"role": "tool", "tool_call_id": call.ID, "name": "run_terminal",
			"content": resultText,
		})
	}
}

// run 循环调用模型并处理工具调用，直到得到最终回答、达到最大步数上限，
// 或在审批模式下遇到待确认的工具调用（返回 pending=true，等待 /approve 继续）。
func (s *opsAssistantLoopState) run(ctx context.Context) (pending bool, reply string, truncated bool, err error) {
	tools := opsAssistantTools()
	for {
		if ctx != nil && ctx.Err() != nil {
			return false, "", false, ctx.Err()
		}
		if s.cfg.MaxSteps >= 0 && s.stepsUsed >= s.cfg.MaxSteps {
			return false, "", true, nil
		}
		msg, model, used, err := opsAssistantCallModel(s.cfg, s.messages, tools)
		if err != nil {
			return false, "", false, err
		}
		s.modelName = model
		s.usage = used
		content := str(msg["content"])
		if content != "" {
			s.lastContent = content
		}
		calls, _ := msg["tool_calls"].([]any)
		if len(calls) == 0 {
			return false, content, false, nil
		}
		s.messages = append(s.messages, map[string]any{"role": "assistant", "content": content, "tool_calls": calls})
		s.stepsUsed++
		parsed, public := opsAssistantParseCalls(calls, s.cfg)
		if s.cfg.ExecMode == opsAssistantModeApprove {
			s.pendingReply = content
			s.pendingCalls = parsed
			s.pendingList = public
			return true, "", false, nil
		}
		s.handleToolCalls(parsed, false)
	}
}

func opsAssistantPurgePendingLocked(now time.Time) {
	for id, p := range opsAssistantPendingMap {
		if now.Sub(p.CreatedAt) > opsAssistantPendingTTL {
			delete(opsAssistantPendingMap, id)
		}
	}
	for len(opsAssistantPendingMap) >= opsAssistantPendingMax {
		oldestID := ""
		var oldest time.Time
		for id, p := range opsAssistantPendingMap {
			if oldestID == "" || p.CreatedAt.Before(oldest) {
				oldestID, oldest = id, p.CreatedAt
			}
		}
		if oldestID == "" {
			break
		}
		delete(opsAssistantPendingMap, oldestID)
	}
}

func opsAssistantStorePending(p *opsAssistantPending) (string, error) {
	opsAssistantPendingMu.Lock()
	defer opsAssistantPendingMu.Unlock()
	now := time.Now()
	opsAssistantPurgePendingLocked(now)
	id, err := randomHexErr(32)
	if err != nil {
		return "", NewHTTPError(500, "生成审批令牌失败")
	}
	for opsAssistantPendingMap[id] != nil {
		id, err = randomHexErr(32)
		if err != nil {
			return "", NewHTTPError(500, "生成审批令牌失败")
		}
	}
	p.CreatedAt = now
	opsAssistantPendingMap[id] = p
	return id, nil
}

func opsAssistantTakePending(id, username string) *opsAssistantPending {
	opsAssistantPendingMu.Lock()
	defer opsAssistantPendingMu.Unlock()
	opsAssistantPurgePendingLocked(time.Now())
	p := opsAssistantPendingMap[id]
	if p == nil || p.Username != username {
		return nil
	}
	delete(opsAssistantPendingMap, id)
	return p
}

func opsAssistantChatResponse(state *opsAssistantLoopState, pendingID string, pendingList []map[string]any, reply string, truncated bool) map[string]any {
	resp := map[string]any{
		"ok": true, "reply": reply, "steps": state.traces,
		"model": state.modelName, "usage": state.usage,
	}
	if pendingID != "" {
		resp["pending"] = map[string]any{"id": pendingID, "calls": pendingList}
	}
	if truncated {
		resp["truncated"] = true
	}
	return resp
}

func opsAssistantTruncatedReply(state *opsAssistantLoopState) string {
	if state.lastContent != "" {
		return state.lastContent
	}
	return "已达到最大工具调用步数，已停止继续执行。请缩小问题范围后重试。"
}

func registerOpsAssistantRoutes(a *App) {
	a.Get("/api/opsassistant/config", perm("terminal"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, opsAssistantConfigPublic(loadOpsAssistantConfig()))
	})
	a.Put("/api/opsassistant/config", perm("terminal"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			BaseURL        string `json:"base_url"`
			APIKey         string `json:"api_key"`
			Model          string `json:"model"`
			TimeoutSeconds int    `json:"timeout_seconds"`
			MaxSteps       int    `json:"max_steps"`
			ExecMode       string `json:"exec_mode"`
			ClearAPIKey    bool   `json:"clear_api_key"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		cfg := loadOpsAssistantConfig()
		// 接口地址留空时回落到默认地址 fai.shunx.top/v1
		base := strings.TrimSpace(req.BaseURL)
		if base == "" {
			base = opsAssistantDefaultBaseURL
		}
		if err := validateAIURL(base); err != nil {
			return err
		}
		cfg.BaseURL = strings.TrimRight(base, "/")
		if model := strings.TrimSpace(req.Model); len(model) > 128 {
			return NewHTTPError(400, "模型名称不超过 128 字")
		} else {
			cfg.Model = model
		}
		if req.ClearAPIKey {
			cfg.APIKey = ""
		} else if key := strings.TrimSpace(req.APIKey); key != "" {
			if len(key) > 512 {
				return NewHTTPError(400, "API Key 过长")
			}
			cfg.APIKey = key
		}
		if req.TimeoutSeconds > 0 {
			if req.TimeoutSeconds > opsAssistantMaxTimeout {
				req.TimeoutSeconds = opsAssistantMaxTimeout
			}
			cfg.TimeoutSeconds = req.TimeoutSeconds
		}
		if req.MaxSteps != 0 {
			if req.MaxSteps < -1 {
				return NewHTTPError(400, "最大工具调用次数不能小于 -1（-1 表示无限调用）")
			}
			if req.MaxSteps > opsAssistantMaxSteps {
				req.MaxSteps = opsAssistantMaxSteps
			}
			cfg.MaxSteps = req.MaxSteps
		}
		if mode := strings.ToLower(strings.TrimSpace(req.ExecMode)); mode != "" {
			if mode != opsAssistantModeSole && mode != opsAssistantModeApprove {
				return NewHTTPError(400, "执行模式仅支持 sole（自动执行）或 approve（审批）")
			}
			cfg.ExecMode = mode
		}
		cfg = opsAssistantNormalizeConfig(cfg)
		if err := saveOpsAssistantConfig(cfg); err != nil {
			return err
		}
		AuditRecord("运维助手配置", CurrentUser(r).Username(), "", "更新模型配置")
		return WriteJSON(w, 200, map[string]any{"ok": true, "config": opsAssistantConfigPublic(cfg)})
	})

	a.Post("/api/opsassistant/chat", perm("terminal"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Message string           `json:"message"`
			History []map[string]any `json:"history"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		message := strings.TrimSpace(req.Message)
		if message == "" {
			return NewHTTPError(400, "请输入要让运维助手执行的内容")
		}
		if len(message) > opsAssistantMaxMessage {
			return NewHTTPError(400, "输入内容过长（上限 4000 字）")
		}
		cfg := loadOpsAssistantConfig()
		if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.Model) == "" {
			return NewHTTPError(400, "请先配置运维助手的模型名称")
		}
		operator := CurrentUser(r).Username()
		systemPrompt := "你是 Graw 面板的「简单运维助手」。你只有一个工具：run_terminal（在当前管理节点执行非交互式 shell 命令）。" +
			"请优先用最少、最安全的命令完成用户的运维诉求；不要编造命令输出；" +
			"不要执行交互式命令（如 vim、top、ssh 登录）；危险操作前先向用户说明。" +
			"若无需执行命令，直接用中文简洁回答。"
		messages := []any{map[string]any{"role": "system", "content": systemPrompt}}
		history := req.History
		if len(history) > 10 {
			history = history[len(history)-10:]
		}
		for _, item := range history {
			role := str(item["role"])
			content := strings.TrimSpace(str(item["content"]))
			if (role != "user" && role != "assistant") || content == "" {
				continue
			}
			messages = append(messages, map[string]any{"role": role, "content": opsAssistantTruncate(content, 4000)})
		}
		messages = append(messages, map[string]any{"role": "user", "content": message})
		state := &opsAssistantLoopState{
			cfg: cfg, operator: operator, messages: messages,
			traces: []map[string]any{}, modelName: cfg.Model,
		}
		pending, reply, truncated, err := state.run(r.Context())
		if err != nil {
			return err
		}
		if pending {
			id, err := opsAssistantStorePending(&opsAssistantPending{
				Username: operator, Config: cfg, Messages: state.messages,
				Calls: state.pendingCalls, Model: state.modelName, Usage: state.usage,
				LastContent: state.lastContent, StepsUsed: state.stepsUsed,
			})
			if err != nil {
				return err
			}
			return WriteJSON(w, 200, opsAssistantChatResponse(state, id, state.pendingList, state.pendingReply, false))
		}
		if truncated {
			reply = opsAssistantTruncatedReply(state)
		}
		return WriteJSON(w, 200, opsAssistantChatResponse(state, "", nil, reply, truncated))
	})

	// 审批模式续跑：批准则执行本批命令，拒绝则把拒绝结果回给模型，随后继续对话循环
	// （可能再次暂停等待下一批命令审批，或直接给出最终回答）。
	a.Post("/api/opsassistant/approve", perm("terminal"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			ID      string `json:"id"`
			Approve bool   `json:"approve"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		id := strings.TrimSpace(req.ID)
		if id == "" {
			return NewHTTPError(400, "缺少审批 ID")
		}
		operator := CurrentUser(r).Username()
		p := opsAssistantTakePending(id, operator)
		if p == nil {
			return NewHTTPError(404, "审批请求已过期或不存在，请重新发送")
		}
		detail := "批准执行 " + itoa(len(p.Calls)) + " 条命令"
		if !req.Approve {
			detail = "拒绝执行 " + itoa(len(p.Calls)) + " 条命令"
		}
		AuditRecord("运维助手审批", operator, "", detail)
		state := &opsAssistantLoopState{
			cfg: p.Config, operator: operator, messages: p.Messages,
			traces: []map[string]any{}, modelName: p.Model, usage: p.Usage,
			lastContent: p.LastContent, stepsUsed: p.StepsUsed,
		}
		state.handleToolCalls(p.Calls, !req.Approve)
		pending, reply, truncated, err := state.run(r.Context())
		if err != nil {
			return err
		}
		if pending {
			newID, err := opsAssistantStorePending(&opsAssistantPending{
				Username: operator, Config: p.Config, Messages: state.messages,
				Calls: state.pendingCalls, Model: state.modelName, Usage: state.usage,
				LastContent: state.lastContent, StepsUsed: state.stepsUsed,
			})
			if err != nil {
				return err
			}
			return WriteJSON(w, 200, opsAssistantChatResponse(state, newID, state.pendingList, state.pendingReply, false))
		}
		if truncated {
			reply = opsAssistantTruncatedReply(state)
		}
		return WriteJSON(w, 200, opsAssistantChatResponse(state, "", nil, reply, truncated))
	})
}
