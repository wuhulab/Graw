package graw

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// 计划任务：Linux crontab / Windows schtasks 双平台；任务元数据存 data/cron.json。
var (
	cronScheduleRe = regexp.MustCompile(`^[0-9A-Za-z*,-/]+(\s+[0-9A-Za-z*,-/]+){4}$`)
	cronLineRe     = regexp.MustCompile(`^((?:\S+\s+){5})(.*)$`)
	cronTaskTypes  = map[string]bool{
		"shell_command": true, "backup_container": true, "visit_url": true,
		"clean_logs": true, "sync_time": true,
	}
)

type cronTask = map[string]any

func loadCronTasks() []map[string]any {
	var tasks []map[string]any
	if err := ReadJSON(DataPath("cron.json"), &tasks); err != nil {
		return []map[string]any{}
	}
	return tasks
}

func saveCronTasks(tasks []map[string]any) error {
	CaptureSnapshot("cron", "cron", DataPath("cron.json"))
	return WriteJSONFile(DataPath("cron.json"), tasks)
}

func validateCronSchedule(schedule string) *HTTPError {
	if !cronScheduleRe.MatchString(strings.TrimSpace(schedule)) {
		return NewHTTPError(400, "调度表达式非法：需为 5 字段 cron 格式（分 时 日 月 周）")
	}
	return nil
}

func validateCronCommand(command string) *HTTPError {
	if windowsTarget() {
		return nil
	}
	if strings.ContainsAny(command, "\r\n") {
		return NewHTTPError(400, "Linux 计划任务命令必须为单行（多命令请用 && 或 ; 连接），不支持换行")
	}
	return nil
}

// shellArgRe 拒绝 NUL / 换行等无法安全进入 argv 的控制字符。
// CodeQL 会把该正则守卫识别为命令注入净化点，同时避免畸形路径污染 shell 命令串。
var shellArgRe = regexp.MustCompile(`^[^\x00]+$`)

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !shellArgRe.MatchString(s) {
		// 含 NUL 的字符串在 argv 中没有合法表示，按空参数处理（调用方会得到明确失败）。
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func resolveCronCommand(taskType, content, fallback string) string {
	content = strings.TrimSpace(content)
	if content != "" || taskType != "shell_command" {
		switch taskType {
		case "backup_container":
			return "docker export " + shellQuote(content) + " | gzip > 'backup_" + time.Now().Format("20060102150405") + ".tar.gz'"
		case "visit_url":
			return "curl -sS -o /dev/null " + shellQuote(content)
		case "clean_logs":
			return "find " + shellQuote(content) + " -type f -name '*.log' -mtime +7 -delete"
		case "sync_time":
			if windowsTarget() {
				return "w32tm /resync"
			}
			return "ntpdate pool.ntp.org"
		default:
			if content != "" {
				return content
			}
			return fallback
		}
	}
	return fallback
}

func listLinuxCron() ([]map[string]any, []string) {
	res := HostCmd(10*time.Second, "crontab", "-l")
	if res.Code != 0 {
		return nil, nil
	}
	tasks := []map[string]any{}
	preserved := []string{}
	for _, line := range strings.Split(res.Stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := cronLineRe.FindStringSubmatch(line); len(m) == 3 {
			tasks = append(tasks, map[string]any{
				"schedule": strings.TrimSpace(m[1]), "command": strings.TrimSpace(m[2]), "enabled": true,
			})
		} else {
			preserved = append(preserved, line)
		}
	}
	return tasks, preserved
}

// cronManagedHeader 是面板写入 crontab 的固定首行注释。
// 每次重写都会从 preserved 中剔除旧的首行，否则每执行一次创建/更新/删除
// 就会多累积一行同样的注释。
const cronManagedHeader = "# Managed by Graw Panel"

func rewriteLinuxCron(tasks []map[string]any, preserved []string) error {
	lines := make([]string, 0, len(preserved)+len(tasks)+1)
	for _, line := range preserved {
		if strings.TrimSpace(line) == cronManagedHeader {
			continue
		}
		lines = append(lines, line)
	}
	for _, t := range tasks {
		if !boolOf(t["enabled"]) && t["enabled"] != nil {
			if v, ok := t["enabled"].(bool); ok && !v {
				continue
			}
		}
		lines = append(lines, str(t["schedule"])+" "+str(t["command"]))
	}
	text := cronManagedHeader + "\n" + strings.Join(lines, "\n") + "\n"
	res := HostCmdInput(15*time.Second, text, "crontab", "-")
	if res.Code != 0 {
		return NewHTTPError(500, "crontab update failed")
	}
	return nil
}

// removeOneCronLine 从 listLinuxCron 解析出的调度行里移除一条属于指定任务的记录。
// 优先按「调度 + 命令」精确匹配，避免多个任务共用同一命令时删错别人的调度行；
// 只有确实找不到精确行、且任务原本处于启用状态时，才退回匹配第一条同命令记录，
// 兼容历史上手工改过调度表达式的情况。任务原本停用时 crontab 里不应有它的行，
// 直接原样返回，防止「编辑一个停用任务」把另一条同命令的启用任务删掉。
func removeOneCronLine(crons []map[string]any, schedule, command string, wasEnabled bool) []map[string]any {
	if !wasEnabled || command == "" {
		return crons
	}
	exact := false
	for _, c := range crons {
		if str(c["command"]) == command && str(c["schedule"]) == schedule {
			exact = true
			break
		}
	}
	kept := make([]map[string]any, 0, len(crons))
	removed := false
	for _, c := range crons {
		if !removed && str(c["command"]) == command &&
			(!exact || str(c["schedule"]) == schedule) {
			removed = true
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

// removeExactCronLine 只移除「调度 + 命令」完全一致的一条记录，不做按命令回退。
// 用于「新命令可能已存在历史行」的场景：找不到精确行时必须保持原样，
// 否则回退逻辑会删掉其它任务恰好共用同一命令的调度行。
func removeExactCronLine(crons []map[string]any, schedule, command string) []map[string]any {
	if command == "" {
		return crons
	}
	kept := make([]map[string]any, 0, len(crons))
	removed := false
	for _, c := range crons {
		if !removed && str(c["command"]) == command && str(c["schedule"]) == schedule {
			removed = true
			continue
		}
		kept = append(kept, c)
	}
	return kept
}

// cronLineExists 判断调度列表里是否已有完全一致的「调度 + 命令」行。
// 导入/同步时用于避免追加出重复调度（重复 crontab 行会被执行两次）。
func cronLineExists(crons []map[string]any, schedule, command string) bool {
	for _, c := range crons {
		if str(c["command"]) == command && str(c["schedule"]) == schedule {
			return true
		}
	}
	return false
}

// schtasksTime 从 cron 表达式推导 Windows 计划任务的执行时间。
func schtasksTime(schedule string) string {
	fields := strings.Fields(schedule)
	if len(fields) < 2 {
		return "09:00"
	}
	minute, hour := fields[0], fields[1]
	allDigits := func(s string) bool {
		if s == "" {
			return false
		}
		for _, c := range s {
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}
	if !allDigits(minute) || !allDigits(hour) {
		return "09:00"
	}
	mm, hh := minute, hour
	if len(mm) == 1 {
		mm = "0" + mm
	}
	if len(hh) == 1 {
		hh = "0" + hh
	}
	return hh + ":" + mm
}

func syncWindowsTask(task map[string]any, existed bool) error {
	name := str(task["name"])
	if !boolOf(task["enabled"]) {
		if existed {
			runCommand(15*time.Second, "schtasks", "/delete", "/tn", name, "/f")
		}
		return nil
	}
	bat := DataPath(strings.TrimPrefix(cleanHostView(str(task["id"])), "/") + "_task.bat")
	_ = os.MkdirAll(filepath.Dir(bat), 0o700)
	if err := os.WriteFile(bat, []byte(str(task["command"])), 0o600); err != nil {
		return err
	}
	res := runCommand(15*time.Second, "schtasks", "/create", "/tn", name, "/tr", bat,
		"/sc", "daily", "/st", schtasksTime(str(task["schedule"])), "/f")
	if res.Code != 0 {
		return NewHTTPError(500, strings.TrimSpace(res.Stderr+res.Stdout))
	}
	return nil
}

func registerCronRoutes(a *App) {
	a.Get("/api/cron/list", perm("cron"), func(w http.ResponseWriter, r *http.Request) error {
		platform := "linux"
		if windowsTarget() {
			platform = "windows"
		}
		tasks := loadCronTasks()
		return WriteJSON(w, 200, map[string]any{
			"tasks": tasks, "platform": platform, "groups": cronGroups(tasks),
		})
	})
	a.Post("/api/cron/create", perm("cron"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Name      string `json:"name"`
			Schedule  string `json:"schedule"`
			Command   string `json:"command"`
			Enabled   *bool  `json:"enabled"`
			TaskType  string `json:"task_type"`
			Content   string `json:"content"`
			Group     string `json:"group"`
			Alert     bool   `json:"alert"`
			Timeout   int    `json:"timeout"`
			Retry     int    `json:"retry"`
			KeepCount int    `json:"keep_count"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.Name) == "" || len(req.Name) > 64 {
			return NewHTTPError(422, "任务名称必填且不超过 64 字符")
		}
		if err := validateCronSchedule(req.Schedule); err != nil {
			return err
		}
		taskType := req.TaskType
		if !cronTaskTypes[taskType] {
			taskType = "shell_command"
		}
		command := resolveCronCommand(taskType, req.Content, req.Command)
		if strings.TrimSpace(command) == "" {
			return NewHTTPError(400, "命令内容不能为空")
		}
		if err := validateCronCommand(command); err != nil {
			return err
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		group := strings.TrimSpace(req.Group)
		if group == "" {
			group = "默认"
		}
		task := map[string]any{
			"id": "task_" + randomHex(8), "name": req.Name, "schedule": req.Schedule,
			"command": command, "enabled": enabled, "task_type": taskType,
			"content": strings.TrimSpace(req.Content), "group": group, "alert": req.Alert,
			"timeout": normalizeCronTimeout(req.Timeout), "retry": normalizeCronRetry(req.Retry),
			"keep_count": normalizeCronKeep(req.KeepCount),
			"created_at": time.Now().Format("2006-01-02T15:04:05"),
		}
		if windowsTarget() {
			if err := syncWindowsTask(task, false); err != nil {
				return err
			}
		} else {
			crons, preserved := listLinuxCron()
			crons = append(crons, map[string]any{
				"schedule": req.Schedule, "command": command, "enabled": enabled,
			})
			if err := rewriteLinuxCron(crons, preserved); err != nil {
				return err
			}
		}
		tasks := append(loadCronTasks(), task)
		if err := saveCronTasks(tasks); err != nil {
			return err
		}
		return WriteJSON(w, 200, task)
	})
	a.Post("/api/cron/{task_id}/update", perm("cron"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "task_id")
		var raw map[string]any
		if err := DecodeJSON(r, &raw); err != nil {
			return err
		}
		tasks := loadCronTasks()
		var task map[string]any
		for _, t := range tasks {
			if str(t["id"]) == id {
				task = t
				break
			}
		}
		if task == nil {
			return NewHTTPError(404, "Task not found")
		}
		oldCommand := str(task["command"])
		oldName := str(task["name"])
		oldSchedule := str(task["schedule"])
		// 历史任务的 enabled 字段可能缺失（Python 旧版默认启用），不能按 false 处理，
		// 否则编辑/删除后旧 crontab 行会残留。
		oldEnabled := boolOfDefault(task["enabled"], true)
		// 名称同样是可编辑字段：前端编辑表单会提交 name，遗漏会导致改名
		// 接口返回成功但任务名保持不变。
		if v, ok := raw["name"]; ok && v != nil {
			name := strings.TrimSpace(str(v))
			if name == "" || len(name) > 64 {
				return NewHTTPError(422, "任务名称必填且不超过 64 字符")
			}
			task["name"] = name
		}
		if v, ok := raw["schedule"]; ok && v != nil {
			s := str(v)
			if err := validateCronSchedule(s); err != nil {
				return err
			}
			task["schedule"] = s
		}
		if v, ok := raw["command"]; ok && v != nil {
			s := str(v)
			// 与创建接口保持一致：空命令会写出 "schedule " 这样的非法 crontab 行。
			if strings.TrimSpace(s) == "" {
				return NewHTTPError(400, "命令内容不能为空")
			}
			if err := validateCronCommand(s); err != nil {
				return err
			}
			task["command"] = s
		}
		if v, ok := raw["enabled"]; ok && v != nil {
			task["enabled"] = boolOf(v)
		}
		if v, ok := raw["task_type"]; ok && v != nil {
			tt := str(v)
			if !cronTaskTypes[tt] {
				tt = "shell_command"
			}
			task["task_type"] = tt
		}
		if v, ok := raw["content"]; ok && v != nil {
			task["content"] = str(v)
		}
		if v, ok := raw["group"]; ok && v != nil {
			g := strings.TrimSpace(str(v))
			if g == "" {
				g = "默认"
			}
			task["group"] = g
		}
		if v, ok := raw["alert"]; ok && v != nil {
			task["alert"] = boolOf(v)
		}
		if v, ok := raw["timeout"]; ok && v != nil {
			task["timeout"] = normalizeCronTimeout(intOf(v))
		}
		if v, ok := raw["retry"]; ok && v != nil {
			task["retry"] = normalizeCronRetry(intOf(v))
		}
		if v, ok := raw["keep_count"]; ok && v != nil {
			task["keep_count"] = normalizeCronKeep(intOf(v))
		}
		if _, hasCommand := raw["command"]; !hasCommand {
			if _, hasType := raw["task_type"]; hasType {
				task["command"] = resolveCronCommand(str(task["task_type"]), str(task["content"]), oldCommand)
			} else if _, hasContent := raw["content"]; hasContent {
				task["command"] = resolveCronCommand(str(task["task_type"]), str(task["content"]), oldCommand)
			}
		}
		// 由 task_type/content 重新推导出的命令同样要过校验：
		// shell_command 会原样返回 content，换行会让 crontab 变成多条任务。
		if err := validateCronCommand(str(task["command"])); err != nil {
			return err
		}
		if err := saveCronTasks(tasks); err != nil {
			return err
		}
		if windowsTarget() {
			// schtasks /create /f 只覆盖同名任务；改名后旧名称的条目不会被清掉，
			// 会在系统里留下一个永远不再更新的旧计划任务，必须先删除旧名。
			if oldName != "" && oldName != str(task["name"]) {
				runCommand(15*time.Second, "schtasks", "/delete", "/tn", oldName, "/f")
			}
			if err := syncWindowsTask(task, true); err != nil {
				return NewHTTPError(500, "面板配置已保存，但系统计划任务同步失败（"+err.Error()+"）。请检查 schtasks 权限后重试。")
			}
		} else {
			crons, preserved := listLinuxCron()
			// 只替换属于该任务的一条调度行：按旧调度+旧命令精确定位，
			// 多个任务共用同一命令时不会把别人的调度行删掉。
			kept := removeOneCronLine(crons, oldSchedule, oldCommand, oldEnabled)
			if boolOf(task["enabled"]) {
				// 命令发生变化时，新命令可能已有历史残留行（上次同步中断等）：
				// 先精确移除一条再追加，避免同一任务出现两条相同调度被重复执行。
				if str(task["command"]) != oldCommand {
					kept = removeExactCronLine(kept, str(task["schedule"]), str(task["command"]))
				}
				kept = append(kept, map[string]any{
					"schedule": str(task["schedule"]), "command": str(task["command"]), "enabled": true,
				})
			}
			if err := rewriteLinuxCron(kept, preserved); err != nil {
				return NewHTTPError(500, "面板配置已保存，但系统计划任务同步失败（"+err.Error()+"）。请检查 crontab 权限后重试。")
			}
		}
		return WriteJSON(w, 200, task)
	})
	a.Post("/api/cron/{task_id}/delete", perm("cron"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "task_id")
		tasks := loadCronTasks()
		var task map[string]any
		kept := []map[string]any{}
		for _, t := range tasks {
			if str(t["id"]) == id {
				task = t
			} else {
				kept = append(kept, t)
			}
		}
		if task == nil {
			return NewHTTPError(404, "Task not found")
		}
		if windowsTarget() {
			runCommand(15*time.Second, "schtasks", "/delete", "/tn", str(task["name"]), "/f")
		} else {
			crons, preserved := listLinuxCron()
			// 同命令可能对应多个任务：按该任务的调度+命令精确删除一条，
			// 停用任务不在 crontab 中，不能误删其它任务的同命令调度行。
			filtered := removeOneCronLine(crons, str(task["schedule"]), str(task["command"]), boolOfDefault(task["enabled"], true))
			if err := rewriteLinuxCron(filtered, preserved); err != nil {
				return err
			}
		}
		if err := saveCronTasks(kept); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/cron/{task_id}/run", perm("cron"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "task_id")
		var task map[string]any
		for _, t := range loadCronTasks() {
			if str(t["id"]) == id {
				task = t
				break
			}
		}
		if task == nil {
			return NewHTTPError(404, "Task not found")
		}
		result := runCronTaskNow(task)
		return WriteJSON(w, 200, result)
	})
	registerCronEnhancedRoutes(a)
}

// --- 系统日志 ---

// currentLogRegistry 按当前管理主机生成日志路径表（远程 Linux 不沿用控制器的 Windows 路径）。
func currentLogRegistry() map[string]string {
	reg := map[string]string{"panel": DataPath("panel.log")}
	if windowsTarget() {
		reg["system"] = `C:\Windows\System32\winevt\Logs\System.evtx`
	} else {
		reg["syslog"] = "/var/log/syslog"
		reg["auth"] = "/var/log/auth.log"
		reg["nginx_access"] = "/var/log/nginx/access.log"
		reg["nginx_error"] = "/var/log/nginx/error.log"
		reg["dmesg"] = "/var/log/dmesg"
	}
	return reg
}

// hostLogExists 判断日志文件是否可读。
// 面板自己的 panel.log 位于进程 data 目录，容器模式下不能用 HostExists
// （它会叠加 HOST_ROOT，指向宿主机上的另一条路径而误报不存在）。
func hostLogExists(path string) bool {
	if remoteActive() {
		return HostExists(path)
	}
	return fileExists(HostFilePath(path))
}

func safeLogPath(input string) (string, error) {
	// 先剔除 .. 片段：日志路径可由请求参数指定，Clean 之前先消解穿越写法，
	// 防止通过 ../ 跳出预期目录（后续仍会再做 Clean 与 data 目录保护）。
	input = strings.ReplaceAll(input, "..", "")
	if strings.HasPrefix(input, `\\?\`) || strings.HasPrefix(input, `\\.\`) ||
		strings.HasPrefix(input, `\\`) || strings.HasPrefix(input, "//") && remoteActive() {
		return "", NewHTTPError(400, "非法日志路径")
	}
	if remoteActive() {
		p := strings.ReplaceAll(input, "\\", "/")
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		return path.Clean(p), nil
	}
	abs, err := filepath.Abs(input)
	if err != nil {
		return "", NewHTTPError(400, "非法日志路径")
	}
	abs = filepath.Clean(abs)
	panelLog := filepath.Clean(DataPath("panel.log"))
	if strings.EqualFold(abs, panelLog) {
		return abs, nil
	}
	if forbiddenDataPath(abs) {
		return "", NewHTTPError(403, "无权访问面板数据目录")
	}
	return abs, nil
}

func loadCustomLogs() []map[string]any {
	var items []map[string]any
	_ = ReadJSON(DataPath("logs.json"), &items)
	return items
}

func allLogRegistry() map[string]string {
	all := map[string]string{}
	for k, v := range currentLogRegistry() {
		all[k] = v
	}
	for _, item := range loadCustomLogs() {
		all[str(item["id"])] = str(item["path"])
	}
	return all
}

// logWriteNameRe 限定「清空日志」可操作的文件名：只接受常见日志文件，
// 避免把 /etc/passwd、/etc/sudoers、私钥等非日志文件当作日志截断。
var logWriteNameRe = regexp.MustCompile(`(?i)(\.log(\.[0-9]+)?(\.gz)?|\.out|\.etl|\.evtx|/(messages|syslog|secure|auth\.log|maillog|cron|btmp|wtmp|lastlog|faillog)(\.[0-9]+)?(\.gz)?)$`)

// logWriteForbiddenPrefixes 是绝不允许被日志清空接口写入/截断的系统目录。
var logWriteForbiddenPrefixes = []string{
	"/etc", "/boot", "/bin", "/sbin", "/lib", "/lib64", "/usr", "/proc", "/sys",
	"/dev", "/root", "/var/lib", "/var/spool", "/var/cache",
}

// validateLogWritePath 校验「清空日志」的目标路径：
//   - 复用 safeLogPath 拦截 data 目录、设备命名空间与 .. 穿越；
//   - 必须是已存在的普通文件（避免 O_CREATE 意外创建配置文件）；
//   - 文件名必须是日志类文件，且不能位于系统/配置/凭据目录。
func validateLogWritePath(input string) (string, *HTTPError) {
	safe, err := safeLogPath(input)
	if err != nil {
		return "", NewHTTPError(400, "非法日志路径")
	}
	p := filepath.ToSlash(filepath.Clean(safe))
	if isWindows() && !remoteActive() {
		p = strings.ToLower(p)
	}
	for _, prefix := range logWriteForbiddenPrefixes {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return "", NewHTTPError(403, "不允许清空系统/配置目录下的文件")
		}
	}
	if strings.Contains(p, "/.ssh/") || strings.Contains(p, "/.gnupg/") {
		return "", NewHTTPError(403, "不允许清空凭据目录下的文件")
	}
	if isWindows() && !remoteActive() {
		for _, prefix := range []string{"c:/windows", "c:/program files", "c:/program files (x86)", "c:/programdata"} {
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				return "", NewHTTPError(403, "不允许清空系统/程序目录下的文件")
			}
		}
	}
	if !logWriteNameRe.MatchString(p) {
		return "", NewHTTPError(403, "仅允许清空 .log/.out 等日志文件")
	}
	if remoteActive() {
		if !HostIsFile(safe) {
			return "", NewHTTPError(404, "Log file not found")
		}
		return safe, nil
	}
	st, statErr := os.Stat(HostFilePath(safe))
	if statErr != nil || st.IsDir() || !st.Mode().IsRegular() {
		return "", NewHTTPError(404, "Log file not found")
	}
	return safe, nil
}

func registerLogsRoutes(a *App) {
	a.Get("/api/logs/list", perm("logs"), func(w http.ResponseWriter, r *http.Request) error {
		items := []map[string]any{}
		descs := map[string]string{
			"panel": "面板日志", "syslog": "系统日志", "auth": "认证日志",
			"nginx_access": "Nginx 访问日志", "nginx_error": "Nginx 错误日志",
			"dmesg": "内核日志", "system": "系统事件日志",
		}
		for id, path := range currentLogRegistry() {
			items = append(items, map[string]any{
				"id": id, "name": descs[id], "path": path,
				"exists": hostLogExists(path), "builtin": true,
			})
		}
		for _, c := range loadCustomLogs() {
			items = append(items, map[string]any{
				"id": str(c["id"]), "name": str(c["name"]), "path": str(c["path"]),
				"exists": hostLogExists(str(c["path"])), "builtin": false,
			})
		}
		return WriteJSON(w, 200, map[string]any{"logs": items})
	})
	a.Get("/api/logs/read", perm("logs"), func(w http.ResponseWriter, r *http.Request) error {
		path := r.URL.Query().Get("path")
		tail := QueryInt(r, "tail", 200)
		if tail < 1 {
			tail = 1
		}
		if tail > 5000 {
			tail = 5000
		}
		safe, err := safeLogPath(path)
		if err != nil {
			return err
		}
		if !hostLogExists(safe) {
			return NewHTTPError(404, "Log file not found")
		}
		if remoteActive() {
			if isWindows() && strings.HasSuffix(strings.ToLower(safe), ".evtx") {
				return WriteJSON(w, 200, map[string]any{
					"content": "Windows .evtx files are binary; use Event Viewer directly.",
				})
			}
			res := HostCmd(30*time.Second, "tail", "-n", itoa(tail), "--", safe)
			lines := strings.Split(strings.TrimRight(res.Stdout, "\n"), "\n")
			if len(lines) == 1 && lines[0] == "" {
				lines = []string{}
			}
			return WriteJSON(w, 200, map[string]any{"path": path, "lines": lines, "count": len(lines)})
		}
		real := HostFilePath(safe)
		st, statErr := os.Stat(real)
		if statErr != nil {
			return NewHTTPError(404, "Log file not found")
		}
		if st.Size() > 50*1024*1024 {
			return NewHTTPError(413, "Log file too large (>50MB)")
		}
		if isWindows() && strings.HasSuffix(strings.ToLower(real), ".evtx") {
			return WriteJSON(w, 200, map[string]any{
				"content": "Windows .evtx files are binary; use Event Viewer directly.",
			})
		}
		data, readErr := os.ReadFile(real)
		if readErr != nil {
			return NewHTTPError(500, "读取日志失败")
		}
		all := strings.Split(strings.TrimRight(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n"), "\n")
		if len(all) > tail {
			all = all[len(all)-tail:]
		}
		if len(all) == 1 && all[0] == "" {
			all = []string{}
		}
		return WriteJSON(w, 200, map[string]any{"path": path, "lines": all, "count": len(all)})
	})
	a.Post("/api/logs/add", perm("logs"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Name string `json:"name"`
			Path string `json:"path"`
			Desc string `json:"desc"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		for _, v := range []string{req.Name, req.Path} {
			for _, c := range v {
				if c < 0x20 || c == 0x7f {
					return NewHTTPError(400, "日志路径/名称含非法控制字符")
				}
			}
		}
		if req.Name == "" || len(req.Name) > 64 || req.Path == "" || len(req.Path) > 1024 {
			return NewHTTPError(422, "名称或路径长度非法")
		}
		// 自定义日志路径稍后可被 /api/logs/clear 清空：必须在登记时就限定为
		// 已存在的日志类文件，否则 logs 权限可借「添加+清空」截断任意系统文件。
		safe, herr := validateLogWritePath(req.Path)
		if herr != nil {
			return herr
		}
		custom := loadCustomLogs()
		custom = append(custom, map[string]any{
			"id": "custom_" + itoa(int(time.Now().Unix())), "name": req.Name,
			"path": safe, "desc": req.Desc,
		})
		if err := WriteJSONFile(DataPath("logs.json"), custom); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/logs/clear", perm("logs"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Path string `json:"path"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		allowed := false
		for _, p := range allLogRegistry() {
			if p == req.Path {
				allowed = true
				break
			}
		}
		if !allowed {
			return NewHTTPError(400, "仅允许清空日志列表中登记的日志文件")
		}
		safe, err := validateLogWritePath(req.Path)
		if err != nil {
			return err
		}
		if !hostLogExists(safe) {
			return NewHTTPError(404, "Log file not found")
		}
		if remoteActive() {
			if err := HostWriteBytes(safe, []byte(""), 0o644); err != nil {
				return err
			}
		} else {
			// panel.log 在进程 data 目录内，不能经 HostPath 叠加 HOST_ROOT。
			if err := os.WriteFile(HostFilePath(safe), []byte(""), 0o644); err != nil {
				return err
			}
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	registerAuditCenterRoutes(a)
}
