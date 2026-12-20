package graw

import (
	"archive/tar"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 备份中心 / 面板配置备份 / 配置快照回滚 / 巡检报告。

var backupFileRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+_\d{8}_\d{6}\.tar\.gz$`)

// backupFilePartsRe 解析备份文件名：<safe>_<yyyyMMdd_HHmmss>.tar.gz
var backupFilePartsRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+)_(\d{8}_\d{6})\.tar\.gz$`)

func defaultBackupDir() string {
	if isWindows() {
		return `C:\GrawBackups`
	}
	return "/data/graw-backups"
}

func loadBackupConfig() map[string]any {
	data := map[string]any{"backup_dir": defaultBackupDir(), "tasks": []any{}, "remotes": []any{}}
	_ = ReadJSON(DataPath("backup.json"), &data)
	if data == nil {
		data = map[string]any{"backup_dir": defaultBackupDir(), "tasks": []any{}, "remotes": []any{}}
	}
	if str(data["backup_dir"]) == "" {
		data["backup_dir"] = defaultBackupDir()
	}
	return data
}

func backupItems(data map[string]any, key string) []map[string]any {
	out := []map[string]any{}
	if arr, ok := data[key].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func backupDirOf(data map[string]any) string {
	return defaultString(strings.TrimSpace(str(data["backup_dir"])), defaultBackupDir())
}

func registerBackupRoutes(a *App) {
	a.Get("/api/backup/status", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadBackupConfig()
		dir := backupDirOf(data)
		files, _ := os.ReadDir(HostPath(dir))
		total, size := 0, int64(0)
		for _, f := range files {
			if backupFileRe.MatchString(f.Name()) {
				total++
				if info, err := f.Info(); err == nil {
					size += info.Size()
				}
			}
		}
		return WriteJSON(w, 200, map[string]any{
			"backup_dir": dir, "task_count": len(backupItems(data, "tasks")),
			"file_count": total, "total_size": size,
		})
	})
	a.Get("/api/backup/tasks", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadBackupConfig()
		tasks := backupItems(data, "tasks")
		counts := map[string]int{}
		for _, rec := range scanBackupRecords(data, tasks) {
			if tid := str(rec["task_id"]); tid != "" {
				counts[tid]++
			}
		}
		for _, t := range tasks {
			t["record_count"] = counts[str(t["id"])]
		}
		remotes := []map[string]any{}
		for _, rm := range backupItems(data, "remotes") {
			remotes = append(remotes, maskBackupRemote(rm))
		}
		return WriteJSON(w, 200, map[string]any{
			"tasks": tasks, "backup_dir": backupDirOf(data), "remotes": remotes,
		})
	})
	a.Post("/api/backup/tasks", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		var req backupTaskRequest
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		name := strings.TrimSpace(req.Name)
		if name == "" || len(name) > 64 {
			return NewHTTPError(400, "任务名称必填且不超过 64 字符")
		}
		source, err := validateBackupSource(req.Source)
		if err != nil {
			return err
		}
		target := ""
		if strings.TrimSpace(req.Target) != "" {
			target, err = validateBackupTarget(req.Target)
			if err != nil {
				return err
			}
		}
		taskType := defaultString(req.Type, "dir")
		if taskType != "dir" && taskType != "file" {
			return NewHTTPError(422, "type 仅支持 dir/file")
		}
		if req.KeepCount < 0 || req.KeepCount > 10000 || req.KeepDays < 0 || req.KeepDays > 36500 {
			return NewHTTPError(422, "保留份数/天数超出范围")
		}
		data := loadBackupConfig()
		remoteID := strings.TrimSpace(req.RemoteID)
		if remoteID != "" && findBackupRemote(data, remoteID) == nil {
			return NewHTTPError(400, "绑定的远程备份目标不存在")
		}
		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}
		task := map[string]any{
			"id": "bk_" + randomHex(10), "name": name, "type": taskType,
			"source": source, "target": target, "schedule": strings.TrimSpace(req.Schedule),
			"keep_count": req.KeepCount, "keep_days": req.KeepDays,
			"enabled": enabled, "remote_id": remoteID,
			"safe": sanitizeBackupName(source), "cron_task_id": "",
			"created_at":     time.Now().Format("2006-01-02T15:04:05"),
			"last_backup_at": "", "last_status": "", "last_error": "",
		}
		if err := backupSyncCron(task); err != nil {
			if he, ok := err.(*HTTPError); ok {
				return he
			}
			return NewHTTPError(500, "创建计划任务失败："+err.Error())
		}
		data["tasks"] = append(backupItems(data, "tasks"), task)
		if err := WriteJSONFile(DataPath("backup.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, task)
	})
	a.Put("/api/backup/tasks/{task_id}", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "task_id")
		var req map[string]any
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		data := loadBackupConfig()
		tasks := backupItems(data, "tasks")
		var task map[string]any
		for _, t := range tasks {
			if str(t["id"]) == id {
				task = t
			}
		}
		if task == nil {
			return NewHTTPError(404, "备份任务不存在")
		}
		if v, ok := req["name"]; ok {
			name := strings.TrimSpace(str(v))
			if name == "" || len(name) > 64 {
				return NewHTTPError(400, "任务名称必填且不超过 64 字符")
			}
			task["name"] = name
		}
		if v, ok := req["source"]; ok {
			source, err := validateBackupSource(str(v))
			if err != nil {
				return err
			}
			task["source"] = source
			task["safe"] = sanitizeBackupName(source)
		}
		if v, ok := req["target"]; ok {
			target := strings.TrimSpace(str(v))
			if target != "" {
				validated, err := validateBackupTarget(target)
				if err != nil {
					return err
				}
				task["target"] = validated
			} else {
				task["target"] = ""
			}
		}
		if v, ok := req["schedule"]; ok {
			task["schedule"] = strings.TrimSpace(str(v))
		}
		if v, ok := req["keep_count"]; ok {
			n := intOf(v)
			if n < 0 || n > 10000 {
				return NewHTTPError(422, "保留份数超出范围")
			}
			task["keep_count"] = n
		}
		if v, ok := req["keep_days"]; ok {
			n := intOf(v)
			if n < 0 || n > 36500 {
				return NewHTTPError(422, "保留天数超出范围")
			}
			task["keep_days"] = n
		}
		if v, ok := req["enabled"]; ok {
			task["enabled"] = boolOf(v)
		}
		if v, ok := req["remote_id"]; ok {
			remoteID := strings.TrimSpace(str(v))
			if remoteID != "" && findBackupRemote(data, remoteID) == nil {
				return NewHTTPError(400, "绑定的远程备份目标不存在")
			}
			task["remote_id"] = remoteID
		}
		if err := backupSyncCron(task); err != nil {
			if he, ok := err.(*HTTPError); ok {
				return he
			}
			return NewHTTPError(500, "更新计划任务失败："+err.Error())
		}
		data["tasks"] = tasks
		if err := WriteJSONFile(DataPath("backup.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, task)
	})
	a.Delete("/api/backup/tasks/{task_id}", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "task_id")
		data := loadBackupConfig()
		kept := []map[string]any{}
		found := false
		for _, t := range backupItems(data, "tasks") {
			if str(t["id"]) == id {
				found = true
				if cid := str(t["cron_task_id"]); cid != "" {
					backupDeleteCron(cid)
				}
			} else {
				kept = append(kept, t)
			}
		}
		if !found {
			return NewHTTPError(404, "备份任务不存在")
		}
		data["tasks"] = kept
		if err := WriteJSONFile(DataPath("backup.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/backup/tasks/{task_id}/run", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "task_id")
		data := loadBackupConfig()
		var task map[string]any
		for _, t := range backupItems(data, "tasks") {
			if str(t["id"]) == id {
				task = t
			}
		}
		if task == nil {
			return NewHTTPError(404, "备份任务不存在")
		}
		result, err := executeBackupTask(data, task)
		if err != nil {
			latest := loadBackupConfig()
			for _, t := range backupItems(latest, "tasks") {
				if str(t["id"]) == id {
					t["last_backup_at"] = nowISO()
					t["last_status"] = "error"
					t["last_error"] = err.Error()
				}
			}
			_ = WriteJSONFile(DataPath("backup.json"), latest)
			return err
		}
		latest := loadBackupConfig()
		for _, t := range backupItems(latest, "tasks") {
			if str(t["id"]) == id {
				t["last_backup_at"] = nowISO()
				t["last_status"] = "ok"
				t["last_error"] = ""
			}
		}
		_ = WriteJSONFile(DataPath("backup.json"), latest)
		return WriteJSON(w, 200, result)
	})
	a.Post("/api/backup/tasks/{task_id}/restore", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "task_id")
		var req struct {
			File   string `json:"file"`
			Target string `json:"target"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		data := loadBackupConfig()
		var task map[string]any
		for _, t := range backupItems(data, "tasks") {
			if str(t["id"]) == id {
				task = t
			}
		}
		if task == nil {
			return NewHTTPError(404, "备份任务不存在")
		}
		file := strings.TrimSpace(req.File)
		safe := str(task["safe"])
		if !backupFileRe.MatchString(file) || !strings.HasPrefix(file, safe+"_") {
			return NewHTTPError(400, "备份文件名非法")
		}
		target, err := validateBackupTarget(req.Target)
		if err != nil {
			return err
		}
		start := time.Now()
		archive := ""
		for _, cand := range []string{taskTarget(data, task), backupDirOf(data)} {
			p := HostPath(filepath.Join(cand, file))
			if Exists(p) {
				archive = p
				break
			}
		}
		if archive == "" {
			return NewHTTPError(404, "备份文件不存在")
		}
		if err := extractTar(archive, HostPath(target)); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "file": file, "target": target,
			"elapsed_seconds": math.Round(time.Since(start).Seconds()*100) / 100,
		})
	})
	a.Get("/api/backup/records", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadBackupConfig()
		return WriteJSON(w, 200, map[string]any{"records": scanBackupRecords(data, backupItems(data, "tasks"))})
	})
	a.Delete("/api/backup/records", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		file := strings.TrimSpace(r.URL.Query().Get("file"))
		if !backupFileRe.MatchString(file) {
			return NewHTTPError(400, "备份文件名非法")
		}
		data := loadBackupConfig()
		removed := false
		seen := map[string]bool{}
		dirs := []string{backupDirOf(data)}
		for _, t := range backupItems(data, "tasks") {
			dirs = append(dirs, taskTarget(data, t))
		}
		for _, cand := range dirs {
			if seen[cand] {
				continue
			}
			seen[cand] = true
			p := HostPath(filepath.Join(cand, file))
			if Exists(p) {
				if err := os.Remove(p); err != nil {
					return NewHTTPError(500, "删除备份文件失败："+err.Error())
				}
				removed = true
			}
		}
		if !removed {
			return NewHTTPError(404, "备份文件不存在")
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Get("/api/backup/remotes", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		remotes := []map[string]any{}
		for _, rm := range backupItems(loadBackupConfig(), "remotes") {
			remotes = append(remotes, maskBackupRemote(rm))
		}
		return WriteJSON(w, 200, map[string]any{"remotes": remotes})
	})
	a.Post("/api/backup/remotes", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Name     string `json:"name"`
			Type     string `json:"type"`
			Base     string `json:"base"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		name := strings.TrimSpace(req.Name)
		base := strings.TrimRight(strings.TrimSpace(req.Base), "/")
		if name == "" || len(name) > 64 {
			return NewHTTPError(400, "名称必填且不超过 64 字符")
		}
		if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			return NewHTTPError(400, "WebDAV 地址必须为 http/https URL")
		}
		if err := AssertSafeHTTPURL(base, true); err != nil {
			return NewHTTPError(400, err.Error())
		}
		remote := map[string]any{
			"id": "rmt_" + randomHex(10), "name": name,
			"type": defaultString(req.Type, "webdav"), "base": base,
			"username": strings.TrimSpace(req.Username), "password": req.Password,
			"created_at": nowISO(),
		}
		data := loadBackupConfig()
		data["remotes"] = append(backupItems(data, "remotes"), remote)
		if err := WriteJSONFile(DataPath("backup.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, maskBackupRemote(remote))
	})
	a.Put("/api/backup/remotes/{remote_id}", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "remote_id")
		var req struct {
			Name     string `json:"name"`
			Type     string `json:"type"`
			Base     string `json:"base"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		data := loadBackupConfig()
		remotes := backupItems(data, "remotes")
		var remote map[string]any
		for _, rm := range remotes {
			if str(rm["id"]) == id {
				remote = rm
			}
		}
		if remote == nil {
			return NewHTTPError(404, "远程备份目标不存在")
		}
		base := strings.TrimRight(strings.TrimSpace(req.Base), "/")
		if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			return NewHTTPError(400, "WebDAV 地址必须为 http/https URL")
		}
		if err := AssertSafeHTTPURL(base, true); err != nil {
			return NewHTTPError(400, err.Error())
		}
		if backupURLAuthenticity(base) != backupURLAuthenticity(str(remote["base"])) && req.Password == "" {
			return NewHTTPError(400, "服务器地址已变更，请显式提供新密码（密码留空不再沿用旧密码，避免凭据泄露到新服务器）")
		}
		remote["name"] = strings.TrimSpace(req.Name)
		remote["base"] = base
		remote["username"] = strings.TrimSpace(req.Username)
		if req.Type != "" {
			remote["type"] = req.Type
		}
		if req.Password != "" {
			remote["password"] = req.Password
		}
		if err := WriteJSONFile(DataPath("backup.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, maskBackupRemote(remote))
	})
	a.Delete("/api/backup/remotes/{remote_id}", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "remote_id")
		data := loadBackupConfig()
		kept := []map[string]any{}
		found := false
		for _, rm := range backupItems(data, "remotes") {
			if str(rm["id"]) == id {
				found = true
			} else {
				kept = append(kept, rm)
			}
		}
		if !found {
			return NewHTTPError(404, "远程备份目标不存在")
		}
		data["remotes"] = kept
		for _, t := range backupItems(data, "tasks") {
			if str(t["remote_id"]) == id {
				t["remote_id"] = ""
			}
		}
		if err := WriteJSONFile(DataPath("backup.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/backup/remotes/{remote_id}/test", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "remote_id")
		remote := findBackupRemote(loadBackupConfig(), id)
		if remote == nil {
			return NewHTTPError(404, "远程备份目标不存在")
		}
		base := strings.TrimRight(str(remote["base"]), "/")
		if base == "" {
			return NewHTTPError(400, "远端 URL 为空")
		}
		if err := AssertSafeHTTPURL(base, true); err != nil {
			return NewHTTPError(400, err.Error())
		}
		req, _ := http.NewRequest("PROPFIND", base, strings.NewReader(
			`<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/></d:prop></d:propfind>`))
		req.Header.Set("Depth", "0")
		req.Header.Set("Content-Type", "application/xml")
		if user := str(remote["username"]); user != "" {
			req.SetBasicAuth(user, str(remote["password"]))
		}
		// 内网 WebDAV 允许私网地址，但拒绝回环/链路本地（含云元数据）等受保护地址；
		// 不跟随 3xx，避免重定向绕过初始 URL 校验。
		resp, err := NewSafeHTTPClient(30*time.Second, true, false, false).Do(req)
		if err != nil {
			return NewHTTPError(502, "WebDAV 连接失败："+err.Error())
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			return NewHTTPError(502, "WebDAV 连接失败：HTTP "+itoa(resp.StatusCode))
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "id": id, "name": str(remote["name"])})
	})

	registerPanelBackupRoutes(a)
	registerRollbackRoutes(a)
	registerReportRoutes(a)
}

type backupTaskRequest struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Source    string `json:"source"`
	Target    string `json:"target"`
	Schedule  string `json:"schedule"`
	KeepCount int    `json:"keep_count"`
	KeepDays  int    `json:"keep_days"`
	Enabled   *bool  `json:"enabled"`
	RemoteID  string `json:"remote_id"`
}

func taskTarget(data, task map[string]any) string {
	if t := strings.TrimSpace(str(task["target"])); t != "" {
		return t
	}
	return backupDirOf(data)
}

func backupPathIsData(p string) bool {
	// 与文件管理共用多视角 + 软链解析判定：容器部署下备份路径是宿主机视角，
	// 只比对容器内 data 路径会允许把 secret.key / users.json 打进备份，
	// 经软链目录（/tmp/x -> data）也会漏判。
	return dataDirGuardMatch(p)
}

func validateBackupSource(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", NewHTTPError(400, "备份源路径不能为空")
	}
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return "", NewHTTPError(400, "非法路径（不支持设备命名空间路径）")
	}
	if strings.ContainsRune(p, 0) {
		return "", NewHTTPError(400, "备份源路径不能包含非法字符")
	}
	if windowsTarget() && strings.Contains(p, `"`) {
		return "", NewHTTPError(400, `路径包含非法字符 "（Windows 文件名不允许双引号）`)
	}
	if !validDeployDir(p) {
		return "", NewHTTPError(400, "备份源路径必须为绝对路径")
	}
	base := filepath.Base(strings.TrimRight(p, `/\`))
	if strings.HasPrefix(base, "-") {
		return "", NewHTTPError(400, "备份源路径的文件/目录名不能以 - 开头")
	}
	if backupPathIsData(p) {
		return "", NewHTTPError(403, "无权备份面板数据目录")
	}
	return filepath.Clean(p), nil
}

func validateBackupTarget(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", NewHTTPError(400, "目标目录不能为空")
	}
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return "", NewHTTPError(400, "非法路径（不支持设备命名空间路径）")
	}
	if strings.ContainsRune(p, 0) {
		return "", NewHTTPError(400, "目标目录不能包含非法字符")
	}
	if windowsTarget() && strings.Contains(p, `"`) {
		return "", NewHTTPError(400, `路径包含非法字符 "（Windows 文件名不允许双引号）`)
	}
	if !validDeployDir(p) {
		return "", NewHTTPError(400, "目标目录必须为绝对路径")
	}
	norm := filepath.Clean(p)
	if norm == "/" || norm == `\` || norm == "." {
		return "", NewHTTPError(400, "目标目录不能是根目录")
	}
	if backupPathIsData(norm) {
		return "", NewHTTPError(403, "无权将面板数据目录作为备份目标")
	}
	return norm, nil
}

func backupURLAuthenticity(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else if u.Scheme == "http" {
			port = "80"
		}
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

func findBackupRemote(data map[string]any, id string) map[string]any {
	for _, rm := range backupItems(data, "remotes") {
		if str(rm["id"]) == id {
			return rm
		}
	}
	return nil
}

func maskBackupRemote(remote map[string]any) map[string]any {
	return map[string]any{
		"id": str(remote["id"]), "name": str(remote["name"]),
		"type": defaultString(str(remote["type"]), "webdav"),
		"base": str(remote["base"]), "username": str(remote["username"]),
		"has_password": str(remote["password"]) != "",
	}
}

func scanBackupRecords(data map[string]any, tasks []map[string]any) []map[string]any {
	safeToTask := map[string]map[string]any{}
	for _, t := range tasks {
		if safe := str(t["safe"]); safe != "" {
			safeToTask[safe] = t
		}
	}
	records := []map[string]any{}
	seen := map[string]bool{}
	scanDir := func(target string) {
		if target == "" || seen[target] {
			return
		}
		seen[target] = true
		real := HostPath(target)
		entries, err := os.ReadDir(real)
		if err != nil {
			return
		}
		for _, e := range entries {
			fn := e.Name()
			if !backupFileRe.MatchString(fn) {
				continue
			}
			parts := backupFilePartsRe.FindStringSubmatch(fn)
			if len(parts) != 3 {
				continue
			}
			info, ierr := e.Info()
			if ierr != nil {
				continue
			}
			safe, ts := parts[1], parts[2]
			task := safeToTask[safe]
			created := ""
			if tv, err := time.ParseInLocation("20060102_150405", ts, time.Local); err == nil {
				created = tv.Format("2006-01-02T15:04:05")
			} else {
				created = info.ModTime().Format("2006-01-02T15:04:05")
			}
			taskID, taskName := "", safe
			if task != nil {
				taskID, taskName = str(task["id"]), str(task["name"])
			}
			records = append(records, map[string]any{
				"id": safe + "_" + ts, "task_id": taskID, "task_name": taskName,
				"file": filepath.Join(target, fn), "name": fn, "size": info.Size(),
				"created_at": created, "mtime": float64(info.ModTime().UnixNano()) / 1e9,
			})
		}
	}
	for _, t := range tasks {
		scanDir(taskTarget(data, t))
	}
	scanDir(backupDirOf(data))
	sort.Slice(records, func(i, j int) bool {
		return records[i]["mtime"].(float64) > records[j]["mtime"].(float64)
	})
	return records
}

func rotateBackupFiles(target, safe string, keepCount, keepDays int) []string {
	removed := []string{}
	if keepCount <= 0 && keepDays <= 0 {
		return removed
	}
	real := HostPath(target)
	entries, err := os.ReadDir(real)
	if err != nil {
		return removed
	}
	type item struct {
		path  string
		name  string
		mtime time.Time
	}
	files := []item{}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), safe+"_") || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		files = append(files, item{filepath.Join(real, e.Name()), e.Name(), info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mtime.After(files[j].mtime) })
	now := time.Now()
	for idx, f := range files {
		del := false
		if keepCount > 0 && idx >= keepCount {
			del = true
		}
		if keepDays > 0 && idx > 0 && now.Sub(f.mtime) > time.Duration(keepDays)*24*time.Hour {
			del = true
		}
		if del {
			if os.Remove(f.path) == nil {
				removed = append(removed, f.name)
			}

		}
	}
	return removed
}

// backupCronCommand 生成计划备份命令（与 Python backup._build_cron_command 对齐）。
func backupCronCommand(source, target, safe string, keepDays int) (string, error) {
	source = strings.TrimRight(source, `/\`)
	target = strings.TrimRight(target, `/\`)
	if source == "" || target == "" {
		return "", NewHTTPError(400, "备份源/目标不能为空")
	}
	parent, base := filepath.Split(source)
	base = strings.TrimRight(base, `/\`)
	parent = strings.TrimRight(parent, `/\`)
	if base == "" {
		base = safe
	}
	if parent == "" {
		parent = "/"
	}
	if strings.HasPrefix(base, "-") {
		return "", NewHTTPError(400, "备份路径的文件/目录名不能以 - 开头")
	}
	if windowsTarget() {
		for _, val := range []string{source, target, safe} {
			if strings.Contains(val, `"`) {
				return "", NewHTTPError(400, "计划备份命令构造中止：路径含非法字符")
			}
		}
		// target/safe 会嵌入 PowerShell 双引号字符串：$(...) 与反引号都会被解释，
		// 只检查双引号不够，必须在拼接处按 PowerShell 双引号规则转义。
		cleanup := ""
		if keepDays > 0 {
			cleanup = `; Get-ChildItem ` + protectionPowerShellQuote(target) + ` -Filter ` +
				protectionPowerShellQuote(safe+"_*") + ` | Where-Object { $_.LastWriteTime -lt (Get-Date).AddDays(-` +
				itoa(keepDays) + `) } | Remove-Item -Force`
		}
		return "powershell -NoProfile -Command " +
			`"New-Item -ItemType Directory -Force -Path ` + protectionPowerShellQuote(target) + ` | Out-Null; ` +
			`$d=Get-Date -Format yyyyMMdd_HHmmss; ` +
			`tar -czf \"` + powershellEscapeDouble(target) + `\` + powershellEscapeDouble(safe) + `_$d.tar.gz\" -C ` +
			protectionPowerShellQuote(parent) + ` ` + protectionPowerShellQuote(base) + cleanup + `"`, nil
	}
	quotedTarget := shellQuote(target)
	// $(date ...) 不能放进单引号，否则 shell 不会展开命令替换，每次计划备份都会
	// 覆盖同一个字面量文件名；归档文件名整体放在双引号内，路径前缀按双引号规则
	// 转义，既让 $(date ...) 正常展开，又避免路径里的 $、反引号、双引号被解释。
	archive := `"` + shellEscapeDouble(target+"/"+safe+"_") +
		`$(date +\%Y\%m\%d_\%H\%M\%S).tar.gz"`
	cmd := "mkdir -p " + quotedTarget + " && tar -czf " + archive +
		" -C " + shellQuote(parent) + " -- " + shellQuote(base)
	if keepDays > 0 {
		cmd += " && find " + quotedTarget + " -name " + shellQuote(safe+"_*") +
			" -mtime +" + itoa(keepDays) + " -delete"
	}
	return cmd, nil
}

// shellEscapeDouble 转义 POSIX 双引号字符串内仍会被解释的字符（\、"、`、$）。
// 计划备份文件名需要在双引号内拼接 $(date ...)，故只转义路径部分，保留日期表达式。
func shellEscapeDouble(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "`", "\\`")
	s = strings.ReplaceAll(s, `"`, `\"`)
	return strings.ReplaceAll(s, "$", `\$`)
}

// powershellEscapeDouble 转义 PowerShell 双引号字符串里的特殊字符（反引号、$、"）。
// Windows 计划备份命令是单条 PowerShell 字符串，路径中的 $(...) 会被当成子表达式执行。
func powershellEscapeDouble(s string) string {
	s = strings.ReplaceAll(s, "`", "``")
	s = strings.ReplaceAll(s, "$", "`$")
	return strings.ReplaceAll(s, `"`, "`\"")
}

func backupSyncCron(task map[string]any) error {
	cronID := str(task["cron_task_id"])
	schedule := strings.TrimSpace(str(task["schedule"]))
	enabled := boolOfDefault(task["enabled"], true)
	if schedule == "" || !enabled {
		if cronID != "" {
			backupDeleteCron(cronID)
			task["cron_task_id"] = ""
		}
		return nil
	}
	command, err := backupCronCommand(str(task["source"]), taskTarget(loadBackupConfig(), task),
		str(task["safe"]), intOf(task["keep_days"]))
	if err != nil {
		return err
	}
	name := "Graw备份-" + str(task["safe"])
	if cronID != "" {
		crons := loadCronTasks()
		for _, c := range crons {
			if str(c["id"]) != cronID {
				continue
			}
			oldCommand := str(c["command"])
			oldSchedule := str(c["schedule"])
			oldEnabled := boolOfDefault(c["enabled"], true)
			c["schedule"], c["command"], c["name"], c["enabled"] = schedule, command, name, true
			if windowsTarget() {
				if err := syncWindowsTask(c, true); err != nil {
					return err
				}
			} else {
				current, preserved := listLinuxCron()
				// 只按旧调度+旧命令移除本任务的那一行：原来按命令批量过滤会把
				// 共用同一命令的其它面板任务的调度行一起删掉。
				filtered := removeOneCronLine(current, oldSchedule, oldCommand, oldEnabled)
				// 改名/改目标后命令可能变化：若新命令已有历史遗留行，精确移除一条再追加，
				// 避免同一任务出现两条相同调度导致重复执行。
				if command != oldCommand {
					filtered = removeExactCronLine(filtered, schedule, command)
				}
				filtered = append(filtered, map[string]any{"schedule": schedule, "command": command, "enabled": true})
				if err := rewriteLinuxCron(filtered, preserved); err != nil {
					return err
				}
			}
			return saveCronTasks(crons)
		}
	}
	cronTask, err := protectionCreateBackupTask(name, schedule, command)
	if err != nil {
		return err
	}
	task["cron_task_id"] = str(cronTask["id"])
	return nil
}

func backupDeleteCron(id string) {
	tasks := loadCronTasks()
	var target map[string]any
	kept := []map[string]any{}
	for _, t := range tasks {
		if str(t["id"]) == id {
			target = t
		} else {
			kept = append(kept, t)
		}
	}
	if target == nil {
		return
	}
	_ = saveCronTasks(kept)
	if windowsTarget() {
		runCommand(15*time.Second, "schtasks", "/delete", "/tn", str(target["name"]), "/f")
		return
	}
	// 按调度+命令精确删除面板写入的那一行：原来的 strings.Contains 会把
	// 命令恰好是其他任务前缀的手工调度行一起删掉（例如 "echo hi" 命中 "echo hi2"）。
	crons, preserved := listLinuxCron()
	kept = removeOneCronLine(crons, str(target["schedule"]), str(target["command"]),
		boolOfDefault(target["enabled"], true))
	_ = rewriteLinuxCron(kept, preserved)
}

func int64of(v any) int64 { return int64Of(v) }

func executeBackupTask(data, task map[string]any) (map[string]any, error) {
	source := str(task["source"])
	target := taskTarget(data, task)
	safe := defaultString(str(task["safe"]), sanitizeBackupName(source))
	start := time.Now()
	realSource := HostPath(source)
	if !Exists(realSource) {
		return nil, NewHTTPError(404, "备份源路径不存在："+source)
	}
	if err := os.MkdirAll(HostPath(target), 0o700); err != nil {
		return nil, NewHTTPError(500, "无法创建备份目录："+err.Error())
	}
	fname := safe + "_" + time.Now().Format("20060102_150405") + ".tar.gz"
	dest := HostPath(filepath.Join(target, fname))
	if err := createArchive(dest, []string{realSource}, "tar.gz"); err != nil {
		return nil, NewHTTPError(500, "备份失败："+err.Error())
	}
	size := int64(0)
	if info, err := os.Stat(dest); err == nil {
		size = info.Size()
	}
	removed := rotateBackupFiles(target, safe, intOf(task["keep_count"]), intOf(task["keep_days"]))
	remoteResult := map[string]any{"uploaded": false, "remote_id": "", "remote_name": "", "error": ""}
	if rid := str(task["remote_id"]); rid != "" {
		if remote := findBackupRemote(data, rid); remote != nil {
			results := uploadBackupRemotes(target, fname, []string{rid}, data)
			if len(results) > 0 && boolOf(results[0]["ok"]) {
				remoteResult = map[string]any{"uploaded": true, "remote_id": rid, "remote_name": str(remote["name"]), "error": ""}
			} else {
				errText := "远程上传失败"
				if len(results) > 0 {
					errText = str(results[0]["error"])
				}
				remoteResult = map[string]any{"uploaded": false, "remote_id": rid, "remote_name": str(remote["name"]), "error": errText}
			}
		}
	}
	removedNames := []any{}
	for _, name := range removed {
		removedNames = append(removedNames, name)
	}
	return map[string]any{
		"ok": true, "task_id": str(task["id"]), "name": str(task["name"]),
		"file": filepath.Join(target, fname), "size": size,
		"elapsed_seconds": math.Round(time.Since(start).Seconds()*100) / 100,
		"removed":         removedNames, "remote": remoteResult,
	}, nil
}

// uploadBackupRemotes 把备份文件推送到任务绑定的远端（WebDAV / S3）。
func uploadBackupRemotes(backupDir, filename string, remoteIDs []string, data map[string]any) []map[string]any {
	if len(remoteIDs) == 0 {
		return []map[string]any{}
	}
	localPath := HostPath(filepath.Join(backupDir, filename))
	results := []map[string]any{}
	for _, rid := range remoteIDs {
		var remote map[string]any
		for _, rm := range backupItems(data, "remotes") {
			if str(rm["id"]) == rid {
				remote = rm
				break
			}
		}
		if remote == nil {
			results = append(results, map[string]any{"remote_id": rid, "ok": false, "error": "远端不存在"})
			continue
		}
		typ := strings.ToLower(str(remote["type"]))
		if typ == "" {
			typ = "webdav"
		}
		var err error
		switch typ {
		case "webdav":
			base := strings.TrimRight(str(remote["base"]), "/")
			if base == "" {
				base = strings.TrimRight(str(remote["url"]), "/")
			}
			if base == "" {
				err = fmt.Errorf("WebDAV URL 为空")
				break
			}
			targetURL := base + "/" + filename
			if verr := AssertSafeHTTPURL(targetURL, true); verr != nil {
				err = verr
				break
			}
			body, rerr := os.Open(localPath)
			if rerr != nil {
				err = rerr
				break
			}
			defer body.Close()
			req, rerr := http.NewRequest(http.MethodPut, base+"/"+filename, body)
			if rerr != nil {
				err = rerr
				break
			}
			if user := str(remote["username"]); user != "" {
				req.SetBasicAuth(user, str(remote["password"]))
			}
			resp, derr := NewSafeHTTPClient(10*time.Minute, true, false, false).Do(req)
			if derr != nil {
				err = derr
				break
			}
			resp.Body.Close()
			if resp.StatusCode >= 300 {
				err = fmt.Errorf("WebDAV 返回 %d", resp.StatusCode)
			}
		case "s3":
			if HostWhich("mc") == "" {
				err = fmt.Errorf("宿主机未安装 mc（MinIO Client）")
				break
			}
			bucket := strings.Trim(str(remote["bucket"]), "/")
			endpoint := str(remote["endpoint"])
			if endpoint == "" {
				endpoint = str(remote["url"])
			}
			if bucket == "" || endpoint == "" {
				err = fmt.Errorf("S3 endpoint/bucket 未配置")
				break
			}
			alias := "graw_backup_" + rid
			scheme := "https"
			if boolOf(remote["insecure"]) {
				scheme = "http"
			}
			aliasURL := scheme + "://" + url.QueryEscape(str(remote["access_key"])) + ":" +
				url.QueryEscape(str(remote["secret_key"])) + "@" + strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://"), "http://")
			out, merr := runCommandEnv(10*time.Minute, []string{"MC_HOST_" + alias + "=" + aliasURL},
				"mc", "cp", localPath, alias+"/"+bucket+"/"+filename)
			if merr != nil || out.Code != 0 {
				if merr != nil {
					err = merr
				} else {
					err = fmt.Errorf("%s", strings.TrimSpace(out.Stderr+out.Stdout))
				}
			}
		default:
			err = fmt.Errorf("不支持的远端类型: %s", typ)
		}
		if err != nil {
			results = append(results, map[string]any{"remote_id": rid, "name": str(remote["name"]), "ok": false, "error": err.Error()})
		} else {
			results = append(results, map[string]any{"remote_id": rid, "name": str(remote["name"]), "ok": true})
		}
	}
	return results
}

func sanitizeBackupName(name string) string {
	name = strings.TrimRight(strings.TrimSpace(name), `/\`)
	if idx := strings.LastIndexAny(name, `/\`); idx >= 0 {
		name = name[idx+1:]
	}
	out := []rune{}
	for _, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
			out = append(out, r)
		}
	}
	return string(out)
}

func listBackupRecords(backupDir string) []map[string]any {
	records := []map[string]any{}
	entries, _ := os.ReadDir(HostPath(backupDir))
	for _, e := range entries {
		if !backupFileRe.MatchString(e.Name()) {
			continue
		}
		info, _ := e.Info()
		size := int64(0)
		mod := time.Time{}
		if info != nil {
			size = info.Size()
			mod = info.ModTime()
		}
		records = append(records, map[string]any{
			"file": e.Name(), "path": filepath.Join(backupDir, e.Name()),
			"size": size, "created_at": mod.Format("2006-01-02 15:04:05"),
		})
	}
	sort.Slice(records, func(i, j int) bool {
		return str(records[i]["created_at"]) > str(records[j]["created_at"])
	})
	return records
}

// --- 面板配置备份 ---

func panelBackupDir() string { return DataPath("panelbackups") }

func collectDataFiles() []string {
	root := GetConfig().DataDir
	files := []string{}
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		if strings.HasPrefix(p, panelBackupDir()) {
			return nil
		}
		files = append(files, p)
		return nil
	})
	return files
}

func exportPanelArchive() (map[string]any, error) {
	_ = os.MkdirAll(panelBackupDir(), 0o700)
	name := "panel_" + time.Now().Format("20060102_150405") + ".tar.gz"
	path := filepath.Join(panelBackupDir(), name)
	out, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	root := GetConfig().DataDir
	files := collectDataFiles()
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, f)
		if err != nil {
			continue
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			continue
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			continue
		}
		in, err := os.Open(f)
		if err != nil {
			continue
		}
		_, _ = io.Copy(tw, in)
		in.Close()
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	st, _ := os.Stat(path)
	var size int64
	if st != nil {
		size = st.Size()
	}
	return map[string]any{
		"name": name, "size": size, "file_count": len(files),
		"created_at": time.Now().Format("2006-01-02T15:04:05"),
	}, nil
}

func registerPanelBackupRoutes(a *App) {
	a.Get("/api/panelbackup/list", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		archives := []map[string]any{}
		entries, _ := os.ReadDir(panelBackupDir())
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".tar.gz") {
				continue
			}
			info, _ := e.Info()
			size := int64(0)
			mod := time.Time{}
			if info != nil {
				size = info.Size()
				mod = info.ModTime()
			}
			archives = append(archives, map[string]any{
				"name": e.Name(), "size": size, "created_at": mod.Format("2006-01-02T15:04:05"),
			})
		}
		return WriteJSON(w, 200, map[string]any{"archives": archives})
	})
	a.Post("/api/panelbackup/export", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		info, err := exportPanelArchive()
		if err != nil {
			return err
		}
		return WriteJSON(w, 200, info)
	})
	a.Get("/api/panelbackup/download/{name}", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		name := PathParam(r, "name")
		if !strings.HasSuffix(name, ".tar.gz") || strings.Contains(name, "..") || strings.Contains(name, "/") {
			return NewHTTPError(400, "非法文件名")
		}
		path := filepath.Join(panelBackupDir(), name)
		if !Exists(path) {
			return NewHTTPError(404, "归档不存在")
		}
		http.ServeFile(w, r, path)
		return nil
	})
	a.Delete("/api/panelbackup/{name}", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		name := PathParam(r, "name")
		if !strings.HasSuffix(name, ".tar.gz") || strings.Contains(name, "..") || strings.Contains(name, "/") {
			return NewHTTPError(400, "非法文件名")
		}
		_ = os.Remove(filepath.Join(panelBackupDir(), name))
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/panelbackup/import", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			return NewHTTPError(400, "导入表单解析失败")
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			return NewHTTPError(400, "缺少导入文件")
		}
		defer file.Close()
		tmp, err := os.CreateTemp(panelBackupDir(), ".import-*.tar.gz")
		if err != nil {
			return err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		if _, err := io.Copy(tmp, io.LimitReader(file, 64<<20)); err != nil {
			tmp.Close()
			return NewHTTPError(400, "读取导入文件失败")
		}
		tmp.Close()
		tempDir, err := os.MkdirTemp(panelBackupDir(), ".import-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tempDir)
		if err := extractTar(tmpName, tempDir); err != nil {
			return err
		}
		pre, _ := exportPanelArchive()
		restored := 0
		_ = filepath.Walk(tempDir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(tempDir, p)
			if err != nil {
				return nil
			}
			dst := filepath.Join(GetConfig().DataDir, rel)
			if strings.HasPrefix(dst, panelBackupDir()) {
				return nil
			}
			_ = os.MkdirAll(filepath.Dir(dst), 0o700)
			if CopyFile(p, dst) == nil {
				restored++
			}
			return nil
		})
		preName := ""
		if pre != nil {
			preName = str(pre["name"])
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "restored_files": restored, "pre_backup": preName})
	})
}

// --- 配置快照回滚 ---
// 存储与 Python config_snapshot 一致：
// data/config_snapshots/<kind>/<target_id>/<id>.json（含 content_b64）。

const (
	snapshotKeep     = 20
	snapshotMaxBytes = 256 * 1024
)

var (
	snapshotMu sync.Mutex
	snapIDRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
)

func snapshotRoot() string { return DataPath("config_snapshots") }

func snapshotTargetDir(kind, targetID string) (string, bool) {
	if !snapIDRe.MatchString(kind) || !snapIDRe.MatchString(targetID) {
		return "", false
	}
	return DataPath("config_snapshots", kind, targetID), true
}

// CaptureSnapshot 在写配置前保存一份文件快照（供回滚），失败不阻塞业务写入。
func CaptureSnapshot(kind, targetID, filePath string) {
	if !snapIDRe.MatchString(kind) || !snapIDRe.MatchString(targetID) || strings.TrimSpace(filePath) == "" {
		return
	}
	content := ""
	// 快照目标都是 data 目录内的配置文件；容器部署下直接读容器内路径，
	// 不能再叠加 HOST_ROOT，否则会读到不存在的宿主机路径并把空内容存进快照。
	if b, err := os.ReadFile(HostFilePath(filePath)); err == nil {
		if len(b) > snapshotMaxBytes {
			return
		}
		content = string(b)
	} else if !os.IsNotExist(err) {
		return
	}
	snap := map[string]any{
		"id":        time.Now().Format("20060102T150405") + "_" + randomHex(4),
		"kind":      kind,
		"target_id": targetID,
		"file_path": filePath,
		"when":      time.Now().Format("2006-01-02 15:04:05"),
		"user":      "", "ip": "", "route": "",
		"bytes":       len(content),
		"content_b64": base64.StdEncoding.EncodeToString([]byte(content)),
	}
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	dir, ok := snapshotTargetDir(kind, targetID)
	if !ok {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	if err := WriteJSONFile(filepath.Join(dir, str(snap["id"])+".json"), snap); err != nil {
		return
	}
	entries, _ := os.ReadDir(dir)
	files := []string{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			files = append(files, e.Name())
		}
	}
	if len(files) > snapshotKeep {
		sort.Strings(files)
		for _, name := range files[:len(files)-snapshotKeep] {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func listSnapshots(kind string, limit int) []map[string]any {
	if limit < 1 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	items := []map[string]any{}
	root := snapshotRoot()
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() || !strings.HasSuffix(p, ".json") {
			return nil
		}
		var snap map[string]any
		if ReadJSON(p, &snap) != nil {
			return nil
		}
		if kind != "" && str(snap["kind"]) != kind {
			return nil
		}
		items = append(items, map[string]any{
			"id": str(snap["id"]), "kind": str(snap["kind"]),
			"target_id": str(snap["target_id"]), "file_path": str(snap["file_path"]),
			"when": str(snap["when"]), "user": str(snap["user"]),
			"route": str(snap["route"]), "bytes": int64Of(snap["bytes"]),
		})
		return nil
	})
	sort.SliceStable(items, func(i, j int) bool {
		return str(items[i]["when"]) > str(items[j]["when"])
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

func findSnapshot(id string) (map[string]any, string) {
	if !snapIDRe.MatchString(id) {
		return nil, ""
	}
	var found map[string]any
	foundPath := ""
	_ = filepath.Walk(snapshotRoot(), func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() || filepath.Base(p) != id+".json" {
			return nil
		}
		var snap map[string]any
		if ReadJSON(p, &snap) == nil && str(snap["id"]) == id {
			found, foundPath = snap, p
		}
		return nil
	})
	return found, foundPath
}

func applyAllFirewallRules(data map[string]any) {
	for _, rule := range firewallRules(data, "port_rules") {
		addPortRule(rule)
	}
	for _, rule := range firewallRules(data, "ip_rules") {
		addIPRule(rule)
	}
}

// snapshotKindModule 把配置文件快照的 kind 映射到对应业务模块。
// 快照内容可能含 AI 密钥 / DNS 令牌 / 面板安全设置等敏感信息，
// 只持有 backup 权限的受限管理员不能跨模块读取。
// 返回空串表示「面板自身配置」，仅完整管理员可访问。
func snapshotKindModule(kind string) string {
	switch kind {
	case "ai-config":
		return "ai"
	case "app-compose":
		return "appstore"
	case "cron-scripts", "cron":
		return "cron"
	case "compose-templates":
		return "docker"
	case "files-favorites", "file-notes":
		return "files"
	case "firewall":
		return "firewall"
	case "waf", "sites", "dns-accounts":
		return "sites"
	default:
		return ""
	}
}

// snapshotAllowed 判断当前用户是否可以查看/回滚该 kind 的快照。
func snapshotAllowed(u User, kind string) bool {
	module := snapshotKindModule(kind)
	if module == "" {
		return IsFullAdmin(u)
	}
	return IsFullAdmin(u) || HasPerm(u, module)
}

func registerRollbackRoutes(a *App) {
	a.Get("/api/rollback", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		kind := strings.TrimSpace(r.URL.Query().Get("kind"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit < 1 {
			limit = 100
		}
		if limit > 500 {
			limit = 500
		}
		u := CurrentUser(r)
		// 先按上限全量读取再过滤：否则被隐藏的其它模块快照会占满 limit，
		// 让用户看不到自己有权访问的条目。
		items := []map[string]any{}
		for _, item := range listSnapshots(kind, 500) {
			if !snapshotAllowed(u, str(item["kind"])) {
				continue
			}
			items = append(items, item)
			if len(items) >= limit {
				break
			}
		}
		return WriteJSON(w, 200, map[string]any{"items": items, "total": len(items)})
	})
	a.Get("/api/rollback/{s_id}", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "s_id")
		snap, _ := findSnapshot(id)
		if snap == nil {
			return NewHTTPError(404, "快照不存在")
		}
		if !snapshotAllowed(CurrentUser(r), str(snap["kind"])) {
			return NewHTTPError(403, "无权查看该模块的配置快照")
		}
		return WriteJSON(w, 200, map[string]any{
			"id": str(snap["id"]), "kind": str(snap["kind"]),
			"target_id": str(snap["target_id"]), "file_path": str(snap["file_path"]),
			"when": str(snap["when"]), "user": str(snap["user"]), "route": str(snap["route"]),
			"bytes": int64Of(snap["bytes"]), "content_b64": str(snap["content_b64"]),
		})
	})
	a.Post("/api/rollback/{s_id}/restore", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "s_id")
		snap, _ := findSnapshot(id)
		if snap == nil {
			return NewHTTPError(404, "快照不存在或内容非法")
		}
		kind := str(snap["kind"])
		if !snapshotAllowed(CurrentUser(r), kind) {
			return NewHTTPError(403, "无权回滚该模块的配置快照")
		}
		raw, err := base64.StdEncoding.DecodeString(str(snap["content_b64"]))
		if err != nil {
			return NewHTTPError(404, "快照不存在或内容非法")
		}
		filePath := str(snap["file_path"])
		if filePath == "" || !pathInDataDir(filePath) {
			// 快照只允许写回 data 目录内的配置；file_path 被篡改时直接拒绝，
			// 防止经快照文件把任意内容写到系统路径。
			return NewHTTPError(404, "快照不存在或内容非法")
		}
		// 与 CaptureSnapshot 对应：配置快照写回 data 目录内的文件，
		// 容器部署下必须用容器内路径，避免写到 HOST_ROOT 下的错误位置。
		real := HostFilePath(filePath)
		if werr := os.MkdirAll(filepath.Dir(real), 0o755); werr != nil {
			return NewHTTPError(500, "写回配置失败: "+werr.Error())
		}
		if werr := os.WriteFile(real, raw, 0o644); werr != nil {
			return NewHTTPError(500, "写回配置失败: "+werr.Error())
		}
		switch kind {
		case "site", "sites", "waf":
			reloadIfNginx()
		case "firewall":
			var restored map[string]any
			if json.Unmarshal(raw, &restored) == nil {
				applyAllFirewallRules(restored)
			}
		}
		AuditRecord("回滚配置", CurrentUser(r).Username(), ClientIP(r),
			"kind="+kind+" target="+str(snap["target_id"])+" file="+filePath)
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "kind": kind, "target_id": str(snap["target_id"]), "file_path": filePath,
		})
	})
	a.Delete("/api/rollback/{s_id}", perm("backup"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "s_id")
		snap, path := findSnapshot(id)
		if snap == nil || path == "" {
			return NewHTTPError(404, "快照不存在")
		}
		if !snapshotAllowed(CurrentUser(r), str(snap["kind"])) {
			return NewHTTPError(403, "无权删除该模块的配置快照")
		}
		_ = os.Remove(path)
		AuditRecord("删除配置快照", CurrentUser(r).Username(), ClientIP(r), "id="+id)
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
}

// --- 巡检报告 ---

func reportDir() string { return DataPath("reports") }

// reportSectionResources 24h 资源概览：从指标历史按小时桶聚合平均/峰值。
func reportSectionResources(lines []string) []string {
	lines = append(lines, "【系统资源（过去 24 小时）】")
	end := float64(time.Now().Unix())
	hist := MetricsHistory(end-24*3600, end, 3600)
	points := []map[string]any{}
	if arr, ok := hist["points"].([]map[string]any); ok {
		points = arr
	} else if arr, ok := hist["points"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				points = append(points, m)
			}
		}
	}
	if len(points) == 0 {
		return append(lines, "  无可用指标历史（面板未运行满 24h 或指标已过保留期）", "")
	}
	fields := []struct{ key, label string }{
		{"cpu", "CPU%"}, {"mem", "内存%"}, {"disk", "磁盘%"}, {"load1", "负载"},
	}
	peakAlert := ""
	for _, f := range fields {
		avg, maxV, count := 0.0, 0.0, 0
		for _, p := range points {
			if raw, ok := p[f.key]; ok && raw != nil {
				v := num(raw)
				avg += v
				count++
				if v > maxV {
					maxV = v
				}
			}
		}
		if count == 0 {
			continue
		}
		avg /= float64(count)
		if f.key == "load1" {
			lines = append(lines, fmt.Sprintf("  %s  平均 %.2f / 峰值 %.2f", f.label, avg, maxV))
		} else {
			lines = append(lines, fmt.Sprintf("  %s  平均 %.1f%% / 峰值 %.1f%%", f.label, avg, maxV))
		}
		if f.key == "cpu" && maxV >= 90 && peakAlert == "" {
			for _, p := range points {
				if raw, ok := p["cpu"]; ok && num(raw) >= 90 {
					ts := int64(num(p["ts"]))
					peakAlert = "  ⚠ CPU 曾 ≥90%（约 " + time.Unix(ts, 0).Format("15:04") + " 附近）"
					break
				}
			}
		}
	}
	if peakAlert != "" {
		lines = append(lines, peakAlert)
	}
	return append(lines, "")
}

// reportSectionCerts 证书段：即将到期 / 已过期列表。
func reportSectionCerts(lines []string) []string {
	lines = append(lines, "【证书（30 天内到期 / 已过期）】")
	bad := []map[string]any{}
	for _, c := range certCheckList() {
		if str(c["status"]) == "expiring" || str(c["status"]) == "expired" || str(c["status"]) == "warn" {
			bad = append(bad, c)
		}
	}
	if len(bad) == 0 {
		return append(lines, "  无即将到期证书 ✓", "")
	}
	for _, c := range bad {
		name := str(c["name"])
		if name == "" {
			name = str(c["id"])
		}
		lines = append(lines, fmt.Sprintf("  - %s 剩余 %d 天（%s）", name, int64Of(c["days_left"]), str(c["status"])))
	}
	return append(lines, "")
}

// reportSectionServices 服务监控异常项。
func reportSectionServices(lines []string) []string {
	items := svcItems(loadSvcMonitor())
	lines = append(lines, "【服务监控异常】")
	bad := []map[string]any{}
	for _, it := range items {
		status := str(it["last_status"])
		if status == "" {
			status = str(it["status"])
		}
		if status != "ok" && status != "healthy" && status != "" {
			bad = append(bad, it)
		}
	}
	if len(bad) == 0 {
		return append(lines, fmt.Sprintf("  共监控 %d 项，均正常 ✓", len(items)), "")
	}
	for _, it := range bad {
		status := defaultString(str(it["last_status"]), str(it["status"]))
		lines = append(lines, "  - "+str(it["name"])+"（"+status+"）")
	}
	return append(lines, "")
}

// reportSectionUptime 站点可用性：当前 DOWN 的站点。
func reportSectionUptime(lines []string) []string {
	items := uptimeItems(loadUptime())
	lines = append(lines, "【站点可用性】")
	down := []map[string]any{}
	for _, it := range items {
		if str(it["last_status"]) == "down" {
			down = append(down, it)
		}
	}
	if len(down) == 0 {
		return append(lines, fmt.Sprintf("  共监控 %d 个站点，均可达 ✓", len(items)), "")
	}
	for _, it := range down {
		since := defaultString(str(it["down_since"]), "持续")
		lines = append(lines, "  - "+str(it["name"])+"（"+str(it["url"])+"）已 "+since+" 不可达")
	}
	return append(lines, "")
}

// reportSectionAlerts 近 24h 资源告警统计（来自通知中心记录）。
func reportSectionAlerts(lines []string) []string {
	var logs []map[string]any
	_ = ReadJSON(DataPath("notify_logs.json"), &logs)
	cutoff := time.Now().Add(-24 * time.Hour)
	recent := []map[string]any{}
	for _, entry := range logs {
		ts := str(entry["time"])
		t, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			t, err = time.ParseInLocation("2006-01-02 15:04:05", ts, time.Local)
		}
		if err == nil && t.After(cutoff) {
			recent = append(recent, entry)
		}
	}
	lines = append(lines, "【资源告警（过去 24 小时）】")
	if len(recent) == 0 {
		return append(lines, "  无阈值告警触发 ✓", "")
	}
	byMetric := map[string]int{}
	for _, entry := range recent {
		metric := defaultString(str(entry["metric"]), "?")
		byMetric[metric]++
	}
	parts := []string{}
	for metric, count := range byMetric {
		parts = append(parts, metric+"×"+itoa(count))
	}
	sort.Strings(parts)
	lines = append(lines, fmt.Sprintf("  共触发 %d 次：%s", len(recent), strings.Join(parts, "，")))
	if last := str(recent[0]["message"]); last != "" {
		lines = append(lines, "  （末次："+truncateText(last, 120)+"）")
	}
	return append(lines, "")
}

// reportRetention 报告轮转：只保留最近 30 份 .txt。
func reportRetention() {
	entries, err := os.ReadDir(reportDir())
	if err != nil {
		return
	}
	names := []string{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".txt") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for i := 0; i < len(names)-30; i++ {
		_ = os.Remove(filepath.Join(reportDir(), names[i]))
	}
}

func generateDailyReport() map[string]any {
	_ = os.MkdirAll(reportDir(), 0o700)
	lines := []string{
		"====== Graw 巡检报告 ======",
		"生成时间：" + time.Now().Format("2006-01-02 15:04:05"),
		"",
	}
	lines = reportSectionResources(lines)
	lines = reportSectionCerts(lines)
	lines = reportSectionServices(lines)
	lines = reportSectionUptime(lines)
	lines = reportSectionAlerts(lines)
	lines = append(lines, "（完整报告以文本存储于 data/reports/，可在面板查看）")
	text := strings.Join(lines, "\n")
	fname := time.Now().Format("20060102_150405") + ".txt"
	if err := os.WriteFile(filepath.Join(reportDir(), fname), []byte(text), 0o600); err != nil {
		log.Printf("graw: 写巡检报告失败: %v", err)
		return map[string]any{"file": "", "text": text, "pushed": 0}
	}
	reportRetention()
	// 只推送摘要，避免整篇长文刷屏（与 Python reporting 一致）。
	pushed := 0
	if PushAllFunc != nil {
		end := 6
		if len(lines) < end {
			end = len(lines)
		}
		summary := strings.Join(lines[:end], "\n") + "\n（全文见面板「巡检报告」）"
		pushed, _ = PushAllFunc("【Graw 每日巡检】\n" + summary)
	}
	return map[string]any{"file": fname, "pushed": pushed, "text": text}
}

func registerReportRoutes(a *App) {
	a.Post("/api/report/generate", perm("report"), func(w http.ResponseWriter, r *http.Request) error {
		result := generateDailyReport()
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "file": result["file"], "pushed": result["pushed"], "text": result["text"],
		})
	})
	a.Get("/api/report/list", perm("report"), func(w http.ResponseWriter, r *http.Request) error {
		// 返回文件名数组（与 Python 旧版 / 前端 ReportWindow 的契约一致）：
		// 前端把列表项当作字符串渲染并拼进 /api/report/{fname}，返回对象会导致
		// 列表显示 JSON、点击后请求成 "[object Object]"。
		files := []string{}
		entries, _ := os.ReadDir(reportDir())
		for _, e := range entries {
			name := e.Name()
			// 新版报告为 .txt；保留 .md 以兼容早期 Go 版本生成的文件。
			if e.IsDir() || (!strings.HasSuffix(name, ".txt") && !strings.HasSuffix(name, ".md")) {
				continue
			}
			files = append(files, name)
		}
		sort.Slice(files, func(i, j int) bool { return files[i] > files[j] })
		limit := QueryInt(r, "limit", 30)
		if limit <= 0 {
			limit = 30
		}
		if limit > 100 {
			limit = 100
		}
		if len(files) > limit {
			files = files[:limit]
		}
		return WriteJSON(w, 200, map[string]any{"files": files})
	})
	a.Get("/api/report/{fname}", perm("report"), func(w http.ResponseWriter, r *http.Request) error {
		name := PathParam(r, "fname")
		if strings.Contains(name, "..") || strings.Contains(name, "/") ||
			(!strings.HasSuffix(name, ".txt") && !strings.HasSuffix(name, ".md")) {
			return NewHTTPError(400, "非法文件名")
		}
		data, err := os.ReadFile(filepath.Join(reportDir(), name))
		if err != nil {
			return NewHTTPError(404, "报告不存在")
		}
		return WriteJSON(w, 200, map[string]any{"file": name, "text": string(data)})
	})
}

// StartDailyReport 启动每天 08:00 生成巡检报告的协程。
func StartDailyReport() {
	go func() {
		for {
			now := time.Now()
			next := time.Date(now.Year(), now.Month(), now.Day(), 8, 0, 0, 0, now.Location())
			if !next.After(now) {
				next = next.AddDate(0, 0, 1)
			}
			time.Sleep(time.Until(next))
			func() {
				defer func() { _ = recover() }()
				generateDailyReport()
			}()
		}
	}()
}
