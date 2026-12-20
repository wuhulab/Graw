package graw

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 保护机制（数据库文件备份）/ 网页防篡改 / 面板自身更新。

// --- 保护机制 ---

func loadProtection() map[string]any {
	data := map[string]any{"ignored": []any{}, "backup_items": []any{}}
	_ = ReadJSON(DataPath("protection.json"), &data)
	if data == nil {
		return map[string]any{"ignored": []any{}, "backup_items": []any{}}
	}
	return data
}

func protectionList(data map[string]any, key string) []map[string]any {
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

var dbFileCandidates = []string{
	"/var/lib/mysql", "/var/lib/mariadb", "/var/lib/postgresql",
	"/data/mysql", "/data/postgres", "/opt/mysql", "/opt/mariadb",
}

func registerProtectionRoutes(a *App) {
	a.Get("/api/protection/status", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadProtection()
		version, _, _ := dockerAvailable()
		return WriteJSON(w, 200, map[string]any{
			"docker_available": version != "",
			"ignored_count":    len(protectionCurrentIgnored()),
			"backup_count":     len(protectionList(data, "backup_items")),
			"backup_dir":       protectionBackupDir(),
		})
	})
	a.Get("/api/protection/docker", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, protectionScanDocker())
	})
	a.Post("/api/protection/docker/{name}/map", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		name := PathParam(r, "name")
		if !containerIDRe.MatchString(name) {
			return NewHTTPError(400, "非法容器名")
		}
		res, err := mapDockerContainerData(name)
		if err != nil {
			return err
		}
		return WriteJSON(w, 200, res)
	})
	a.Get("/api/protection/db-files", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, protectionScanDBFiles())
	})
	a.Post("/api/protection/db-files/backup", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Path     string `json:"path"`
			Schedule string `json:"schedule"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		res, _, err := protectionAddBackup(req.Path, strings.TrimSpace(req.Schedule))
		if err != nil {
			return err
		}
		return WriteJSON(w, 200, res)
	})
	a.Post("/api/protection/db-files/unbackup", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Path string `json:"path"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		data := loadProtection()
		kept := []map[string]any{}
		for _, item := range protectionList(data, "backup_items") {
			if str(item["path"]) != req.Path {
				kept = append(kept, item)
			}
		}
		data["backup_items"] = kept
		if err := WriteJSONFile(DataPath("protection.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/protection/db-files/batch-backup", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Paths []string `json:"paths"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		results := []map[string]any{}
		for _, p := range req.Paths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			res, already, err := protectionAddBackup(p, "")
			if err != nil {
				results = append(results, map[string]any{"path": p, "ok": false, "error": "加入备份失败"})
				continue
			}
			if already {
				results = append(results, map[string]any{"path": p, "ok": true, "already": true})
			} else {
				results = append(results, map[string]any{
					"path": p, "ok": true, "already": false,
					"task_id": str(mapOf(res["task"])["id"]),
				})
			}
		}
		return WriteJSON(w, 200, map[string]any{"results": results})
	})
	a.Post("/api/protection/ignore", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Kind      string `json:"kind"`
			Key       string `json:"key"`
			Name      string `json:"name"`
			Permanent bool   `json:"permanent"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if req.Kind != "docker" && req.Kind != "db_file" {
			return NewHTTPError(400, "kind 必须是 docker 或 db_file")
		}
		key := strings.TrimSpace(req.Key)
		if key == "" {
			return NewHTTPError(400, "key 不能为空")
		}
		data := loadProtection()
		items := protectionList(data, "ignored")
		now := time.Now().Format("2006-01-02T15:04:05")
		for _, item := range items {
			if str(item["kind"]) == req.Kind && str(item["key"]) == key {
				item["ignored_at"] = now
				item["permanent"] = req.Permanent
				if req.Name != "" {
					item["name"] = req.Name
				}
				data["ignored"] = items
				if err := WriteJSONFile(DataPath("protection.json"), data); err != nil {
					return err
				}
				return WriteJSON(w, 200, map[string]any{"ok": true, "already": true, "permanent": req.Permanent})
			}
		}
		items = append(items, map[string]any{
			"kind": req.Kind, "key": key, "name": req.Name,
			"ignored_at": now, "permanent": req.Permanent,
		})
		data["ignored"] = items
		if err := WriteJSONFile(DataPath("protection.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "already": false, "permanent": req.Permanent})
	})
	a.Post("/api/protection/unignore", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Kind string `json:"kind"`
			Key  string `json:"key"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		data := loadProtection()
		kept := []map[string]any{}
		for _, item := range protectionList(data, "ignored") {
			if !(str(item["kind"]) == req.Kind && str(item["key"]) == req.Key) {
				kept = append(kept, item)
			}
		}
		data["ignored"] = kept
		if err := WriteJSONFile(DataPath("protection.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Get("/api/protection/ignored", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{"ignored": protectionCurrentIgnored()})
	})
	a.Get("/api/protection/backups", perm("firewall"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{"backups": protectionList(loadProtection(), "backup_items")})
	})
}

var protectionMu sync.Mutex

// dbDataPathForImage 返回常见数据库镜像的数据目录。
func dbDataPathForImage(image string) string {
	img := strings.ToLower(image)
	switch {
	case strings.Contains(img, "mysql"), strings.Contains(img, "mariadb"):
		return "/var/lib/mysql"
	case strings.Contains(img, "postgres"):
		return "/var/lib/postgresql/data"
	case strings.Contains(img, "mongo"):
		return "/data/db"
	case strings.Contains(img, "redis"):
		return "/data"
	}
	return ""
}

// mapDockerContainerData 把数据库容器的数据目录迁移到命名卷并重建容器。
func mapDockerContainerData(name string) (map[string]any, error) {
	raw, err := dockerInspectRaw(name)
	if err != nil {
		return nil, NewHTTPError(404, "容器不存在")
	}
	config := mapOf(raw["Config"])
	image := str(config["Image"])
	dataPath := dbDataPathForImage(image)
	if dataPath == "" {
		return nil, NewHTTPError(400, "该容器镜像不是已支持的数据库类型（MySQL/MariaDB/PostgreSQL/MongoDB/Redis）")
	}
	cname := strings.TrimPrefix(str(raw["Name"]), "/")
	if cname == "" {
		cname = name
	}
	for _, m := range sliceOf(raw["Mounts"]) {
		mm := mapOf(m)
		if str(mm["Destination"]) == dataPath {
			typ := str(mm["Type"])
			if typ == "bind" || (typ == "volume" && !strings.HasPrefix(str(mm["Name"]), "/")) {
				return map[string]any{
					"ok": true, "already": true, "container": cname,
					"volume": str(mm["Name"]), "path": dataPath, "data_dir": dataPath,
					"message": "数据目录已持久化映射，无需迁移",
				}, nil
			}
		}
	}
	volume := "graw_" + strings.NewReplacer("/", "_", ".", "_", ":", "_").Replace(cname) + "_data"
	if res := dockerRun(60*time.Second, "volume", "create", volume); res.Code != 0 {
		return nil, NewHTTPError(500, "创建命名卷失败: "+strings.TrimSpace(res.Stderr+res.Stdout))
	}
	// 停止旧容器，保证复制期间数据一致。
	if res := dockerRun(120*time.Second, "stop", cname); res.Code != 0 {
		return nil, NewHTTPError(500, "停止容器失败: "+strings.TrimSpace(res.Stderr+res.Stdout))
	}
	helper := "graw_map_tmp_" + randomHex(4)
	dockerRun(60*time.Second, "rm", "-f", helper)
	if res := dockerRun(180*time.Second, "run", "-d", "--name", helper,
		"-v", volume+":/graw-target", "busybox", "sleep", "3600"); res.Code != 0 {
		// 旧容器已停止：辅助容器创建失败时恢复运行，避免数据库被动宕机。
		_ = dockerRun(120*time.Second, "start", cname)
		return nil, NewHTTPError(500, "创建迁移辅助容器失败（需要 busybox 镜像）: "+strings.TrimSpace(res.Stderr+res.Stdout))
	}
	// 将旧容器数据复制进辅助容器的命名卷。复制失败时必须中止并恢复旧容器：
	// 继续重建会把空命名卷挂上去，等同于清空数据库。
	cpRes := dockerRun(600*time.Second, "cp", cname+":"+dataPath+"/.", helper+":/graw-target/")
	dockerRun(60*time.Second, "rm", "-f", helper)
	if cpRes.Code != 0 {
		_ = dockerRun(120*time.Second, "start", cname)
		return nil, NewHTTPError(500, "复制容器数据失败: "+strings.TrimSpace(cpRes.Stderr+cpRes.Stdout))
	}
	// 在 inspect 数据中追加命名卷挂载后重建。
	mounts := sliceOf(raw["Mounts"])
	filtered := []any{}
	for _, m := range mounts {
		if str(mapOf(m)["Destination"]) != dataPath {
			filtered = append(filtered, m)
		}
	}
	filtered = append(filtered, map[string]any{
		"Type": "volume", "Name": volume, "Source": volume, "Destination": dataPath,
	})
	raw["Mounts"] = filtered
	newID, err := dockerRecreate(raw, nil, nil)
	if err != nil {
		return nil, NewHTTPError(500, "重建容器失败: "+err.Error())
	}
	return map[string]any{
		"ok": true, "already": false, "container": cname,
		"volume": volume, "path": dataPath, "data_dir": dataPath, "new_container_id": newID,
		"message": "已迁移到命名卷并重建容器",
	}, nil
}

func createProtectionBackup(w http.ResponseWriter, paths []string, name string) error {
	protectionMu.Lock()
	defer protectionMu.Unlock()
	dir := DataPath("db_backups")
	_ = EnsureDir(dir)
	data := loadProtection()
	items := protectionList(data, "backup_items")
	for _, p := range paths {
		real := HostPath(p)
		if !Exists(real) {
			continue
		}
		base := filepath.Base(p)
		if base == "" || base == "." {
			base = "db"
		}
		archive := filepath.Join(dir, base+"_"+time.Now().Format("20060102_150405")+".tar.gz")
		if err := createArchive(archive, []string{real}, "tar.gz"); err != nil {
			return err
		}
		items = append(items, map[string]any{
			"path": p, "archive": archive, "name": defaultString(name, base),
			"created_at": time.Now().Format("2006-01-02T15:04:05"),
		})
	}
	data["backup_items"] = items
	if err := WriteJSONFile(DataPath("protection.json"), data); err != nil {
		return err
	}
	return WriteJSON(w, 200, map[string]any{"ok": true, "path": paths[0]})
}

// --- 网页防篡改 ---

const defaultBackupInterval = 30
const defaultScanInterval = 60

var defaultIgnorePatterns = []string{".git", "node_modules", "*.log", "*.tmp", "cache", ".well-known"}

func loadTamper() map[string]any {
	data := map[string]any{"enabled": true, "disabled_until": nil, "sites": []any{}, "history": []any{}}
	_ = ReadJSON(DataPath("tamper.json"), &data)
	if data == nil {
		return map[string]any{"enabled": true, "disabled_until": nil, "sites": []any{}, "history": []any{}}
	}
	// 历史版本用空字符串表示「无临时停用」，统一归一化为 nil，避免前端误判 temporarily_disabled。
	if v, ok := data["disabled_until"].(string); ok && strings.TrimSpace(v) == "" {
		data["disabled_until"] = nil
	}
	if _, ok := data["sites"]; !ok {
		data["sites"] = []any{}
	}
	if _, ok := data["history"]; !ok {
		data["history"] = []any{}
	}
	return data
}

// tamperParseTime 解析防篡改时间字段，兼容旧版空格分隔与 ISO/RFC3339 格式。
func tamperParseTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// tamperTemporarilyDisabled 判断是否处于「临时停用且尚未到期」状态。
func tamperTemporarilyDisabled(data map[string]any) bool {
	raw := str(data["disabled_until"])
	if raw == "" {
		return false
	}
	t, ok := tamperParseTime(raw)
	return ok && t.After(time.Now())
}

// tamperStatusPayload 汇总防篡改全局状态（REST / WS 共用，字段与旧版 Python 对齐）。
func tamperStatusPayload(data map[string]any) map[string]any {
	sites := tamperSites(data)
	enabledSites := 0
	for _, s := range sites {
		if boolOf(s["enabled"]) {
			enabledSites++
		}
	}
	history := []map[string]any{}
	if arr, ok := data["history"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				history = append(history, m)
			}
		}
	}
	var last any
	if len(history) > 0 {
		last = history[len(history)-1]
	}
	var disabledUntil any
	if raw := str(data["disabled_until"]); raw != "" {
		disabledUntil = raw
	}
	return map[string]any{
		"enabled": boolOf(data["enabled"]), "disabled_until": disabledUntil,
		"temporarily_disabled": tamperTemporarilyDisabled(data),
		"site_count":           len(sites), "enabled_site_count": enabledSites,
		"last_event": last, "sites": summaries(sites),
	}
}

func tamperSites(data map[string]any) []map[string]any {
	out := []map[string]any{}
	if arr, ok := data["sites"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func tamperSummary(site map[string]any) map[string]any {
	root := str(site["root"])
	protected := toStringSlice(site["protected_files"])
	ignores := toStringSlice(site["ignore_patterns"])
	return map[string]any{
		"site_id": str(site["site_id"]), "site_name": defaultString(str(site["site_name"]), str(site["site_id"])),
		"root": root, "enabled": boolOf(site["enabled"]),
		"protected_files": protected, "protected_count": len(protected),
		"ignore_patterns": ignores, "ignore_count": len(ignores),
		"default_ignore_patterns": defaultIgnorePatterns,
		"backup_interval_minutes": site["backup_interval_minutes"],
		"scan_interval_seconds":   site["scan_interval_seconds"],
		"last_backup_at":          site["last_backup_at"],
		"last_scan_at":            site["last_scan_at"],
		"last_tamper_at":          site["last_tamper_at"],
		"root_exists":             IsDir(HostPath(root)),
	}
}

func tamperSiteBackupDir(siteID string) string {
	// site_id 来自站点配置：归一化后再拼 data 目录，避免跳出备份根目录。
	return DataPath("tamper_backups", strings.TrimPrefix(cleanHostView(siteID), "/"))
}

func siteResolveFile(root, rel string) (string, bool) {
	rel = strings.TrimLeft(strings.ReplaceAll(rel, "\\", "/"), "/")
	if !filepath.IsLocal(rel) {
		return "", false
	}
	full := filepath.Join(HostPath(root), filepath.FromSlash(rel))
	base := filepath.Clean(HostPath(root))
	if !withinBase(base, filepath.Clean(full)) {
		return "", false
	}
	return full, true
}

func fileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	_, _ = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

func tamperBackupSite(site map[string]any) int {
	siteID := str(site["site_id"])
	root := str(site["root"])
	backupDir := tamperSiteBackupDir(siteID)
	_ = EnsureDir(backupDir)
	hashes := map[string]any{}
	count := 0
	for _, rel := range toStringSlice(site["protected_files"]) {
		relPath := filepath.FromSlash(strings.TrimLeft(strings.ReplaceAll(rel, "\\", "/"), "/"))
		if !filepath.IsLocal(relPath) {
			continue
		}
		real, ok := siteResolveFile(root, rel)
		if !ok || !Exists(real) {
			continue
		}
		dst := filepath.Join(backupDir, relPath)
		_ = os.MkdirAll(filepath.Dir(dst), 0o700)
		_ = CopyFile(real, dst)
		hashes[rel] = fileSHA256(real)
		count++
	}
	site["hashes"] = hashes
	site["last_backup_at"] = time.Now().Format(time.RFC3339)
	return count
}

func discoverProtectedFiles(root string, ignores []string) []string {
	out := []string{}
	real := HostPath(root)
	if !IsDir(real) {
		return out
	}
	_ = filepath.Walk(real, func(p string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(real, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		for _, ig := range ignores {
			if ok, _ := filepath.Match(ig, filepath.Base(rel)); ok || strings.Contains(rel, ig+"/") {
				return nil
			}
		}
		out = append(out, rel)
		if len(out) >= 2000 {
			return io.EOF
		}
		return nil
	})
	sort.Strings(out)
	return out
}

var (
	tamperMu sync.Mutex
)

func registerTamperRoutes(a *App) {
	read := protected()
	write := perm("tamper")
	a.Get("/api/tamper/status", read, func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, tamperStatusPayload(loadTamper()))
	})
	a.Get("/api/tamper/sites", read, func(w http.ResponseWriter, r *http.Request) error {
		data := loadTamper()
		candidates := []map[string]any{}
		for _, st := range loadSites() {
			candidates = append(candidates, map[string]any{
				"site_id": str(st["id"]), "name": str(st["name"]), "type": str(st["type"]),
				"root": str(st["root"]), "enabled": boolOf(st["enabled"]),
			})
		}
		return WriteJSON(w, 200, map[string]any{
			"protections": summaries(tamperSites(data)), "candidates": candidates,
		})
	})
	a.Get("/api/tamper/sites/{site_id}", read, func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		for _, s := range tamperSites(loadTamper()) {
			if str(s["site_id"]) == id {
				return WriteJSON(w, 200, tamperSummary(s))
			}
		}
		return NewHTTPError(404, "未找到该站点的防篡改配置")
	})
	a.Post("/api/tamper/sites", write, func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			SiteID                string   `json:"site_id"`
			SiteName              string   `json:"site_name"`
			Root                  string   `json:"root"`
			ProtectedFiles        []string `json:"protected_files"`
			IgnorePatterns        []string `json:"ignore_patterns"`
			BackupIntervalMinutes int      `json:"backup_interval_minutes"`
			ScanIntervalSeconds   int      `json:"scan_interval_seconds"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.SiteID) == "" || strings.TrimSpace(req.Root) == "" {
			return NewHTTPError(400, "site_id 与 root 必填")
		}
		tamperMu.Lock()
		data := loadTamper()
		sites := tamperSites(data)
		for _, s := range sites {
			if str(s["site_id"]) == req.SiteID {
				tamperMu.Unlock()
				return NewHTTPError(400, "该站点已配置防篡改")
			}
		}
		protected := req.ProtectedFiles
		if len(protected) == 0 {
			ignores := append(append([]string{}, defaultIgnorePatterns...), req.IgnorePatterns...)
			protected = discoverProtectedFiles(req.Root, ignores)
		}
		site := map[string]any{
			"site_id": req.SiteID, "site_name": defaultString(req.SiteName, req.SiteID),
			"root": req.Root, "enabled": true, "protected_files": protected,
			"ignore_patterns": req.IgnorePatterns,
			"backup_interval_minutes": func() int {
				if req.BackupIntervalMinutes <= 0 {
					return defaultBackupInterval
				}
				return req.BackupIntervalMinutes
			}(),
			"scan_interval_seconds": func() int {
				if req.ScanIntervalSeconds <= 0 {
					return defaultScanInterval
				}
				return req.ScanIntervalSeconds
			}(),
		}
		tamperBackupSite(site)
		sites = append(sites, site)
		data["sites"] = sites
		err := WriteJSONFile(DataPath("tamper.json"), data)
		tamperMu.Unlock()
		if err != nil {
			return err
		}
		return WriteJSON(w, 200, tamperSummary(site))
	})
	a.Put("/api/tamper/sites/{site_id}", write, func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		var req map[string]any
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		tamperMu.Lock()
		defer tamperMu.Unlock()
		data := loadTamper()
		sites := tamperSites(data)
		var site map[string]any
		for _, s := range sites {
			if str(s["site_id"]) == id {
				site = s
				for _, k := range []string{"site_name", "root", "protected_files", "ignore_patterns",
					"backup_interval_minutes", "scan_interval_seconds", "enabled"} {
					if v, ok := req[k]; ok {
						s[k] = v
					}
				}
			}
		}
		if site == nil {
			return NewHTTPError(404, "未找到该站点的防篡改配置")
		}
		tamperBackupSite(site)
		data["sites"] = sites
		if err := WriteJSONFile(DataPath("tamper.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, tamperSummary(site))
	})
	a.Delete("/api/tamper/sites/{site_id}", write, func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		// 与后台监控/扫描共用 tamperMu：否则监控用旧快照回写时会复活刚删除的站点。
		tamperMu.Lock()
		defer tamperMu.Unlock()
		data := loadTamper()
		kept := []map[string]any{}
		for _, s := range tamperSites(data) {
			if str(s["site_id"]) != id {
				kept = append(kept, s)
			}
		}
		data["sites"] = kept
		if err := WriteJSONFile(DataPath("tamper.json"), data); err != nil {
			return err
		}
		_ = os.RemoveAll(tamperSiteBackupDir(id))
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/tamper/sites/{site_id}/backup-now", write, func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		tamperMu.Lock()
		defer tamperMu.Unlock()
		data := loadTamper()
		sites := tamperSites(data)
		var site map[string]any
		for _, s := range sites {
			if str(s["site_id"]) == id {
				site = s
			}
		}
		if site == nil {
			return NewHTTPError(404, "未找到该站点的防篡改配置")
		}
		count := tamperBackupSite(site)
		data["sites"] = sites
		_ = WriteJSONFile(DataPath("tamper.json"), data)
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "protected_count": count, "last_backup_at": site["last_backup_at"],
		})
	})
	a.Post("/api/tamper/sites/{site_id}/scan-now", write, func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		tamperMu.Lock()
		data := loadTamper()
		sites := tamperSites(data)
		var site map[string]any
		for _, s := range sites {
			if str(s["site_id"]) == id {
				site = s
			}
		}
		if site == nil {
			tamperMu.Unlock()
			return NewHTTPError(404, "未找到该站点的防篡改配置")
		}
		events := tamperScan(site)
		nowStr := time.Now().Format(time.RFC3339)
		site["last_scan_at"] = nowStr
		if len(events) > 0 {
			site["last_tamper_at"] = nowStr
		}
		history := []map[string]any{}
		if arr, ok := data["history"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					history = append(history, m)
				}
			}
		}
		history = append(history, events...)
		if len(history) > 200 {
			history = history[len(history)-200:]
		}
		data["history"] = history
		data["sites"] = sites
		_ = WriteJSONFile(DataPath("tamper.json"), data)
		tamperMu.Unlock()
		for _, ev := range events {
			tamperBroadcast(map[string]any{"type": "tamper_alert", "data": ev})
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "tampered_count": len(events), "events": events})
	})
	a.Post("/api/tamper/sites/{site_id}/restore", write, func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		var req struct {
			File string `json:"file"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		rel := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(req.File), "\\", "/"), "/")
		if rel == "" || !filepath.IsLocal(filepath.FromSlash(rel)) {
			return NewHTTPError(400, "非法文件路径")
		}
		tamperMu.Lock()
		defer tamperMu.Unlock()
		data := loadTamper()
		for _, site := range tamperSites(data) {
			if str(site["site_id"]) != id {
				continue
			}
			backupRoot := filepath.Clean(tamperSiteBackupDir(id))
			src := filepath.Join(backupRoot, filepath.FromSlash(rel))
			if !withinBase(backupRoot, filepath.Clean(src)) || !Exists(src) || IsDir(src) {
				return NewHTTPError(404, "备份文件不存在")
			}
			dst, ok := siteResolveFile(str(site["root"]), rel)
			if !ok {
				return NewHTTPError(404, "备份文件不存在")
			}
			if err := CopyFile(src, dst); err != nil {
				return NewHTTPError(500, "恢复失败: "+err.Error())
			}
			if hashes, ok := site["hashes"].(map[string]any); ok {
				hashes[rel] = fileSHA256(dst)
				site["hashes"] = hashes
				_ = WriteJSONFile(DataPath("tamper.json"), data)
			}
			return WriteJSON(w, 200, map[string]any{"ok": true, "file": rel})
		}
		return NewHTTPError(404, "未找到该站点的防篡改配置")
	})
	a.Post("/api/tamper/disable", write, func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Minutes *int   `json:"minutes"`
			Mode    string `json:"mode"`
		}
		if err := DecodeOptionalJSON(r, &req); err != nil {
			return err
		}
		mode := strings.TrimSpace(strings.ToLower(req.Mode))
		if mode == "" {
			mode = "temporary"
		}
		if mode != "temporary" && mode != "manual" {
			return NewHTTPError(400, "mode 仅支持 temporary/manual")
		}
		tamperMu.Lock()
		data := loadTamper()
		if mode == "manual" {
			data["enabled"] = false
			data["disabled_until"] = nil
		} else {
			minutes := 10
			if req.Minutes != nil && *req.Minutes > 0 {
				minutes = *req.Minutes
			}
			if minutes > 1440 {
				minutes = 1440
			}
			data["enabled"] = true
			data["disabled_until"] = time.Now().Add(time.Duration(minutes) * time.Minute).Format(time.RFC3339)
		}
		err := WriteJSONFile(DataPath("tamper.json"), data)
		tamperMu.Unlock()
		if err != nil {
			return err
		}
		payload := tamperStatusPayload(loadTamper())
		tamperBroadcast(map[string]any{"type": "status", "data": payload})
		return WriteJSON(w, 200, payload)
	})
	a.Post("/api/tamper/enable", write, func(w http.ResponseWriter, r *http.Request) error {
		tamperMu.Lock()
		data := loadTamper()
		data["enabled"] = true
		data["disabled_until"] = nil
		err := WriteJSONFile(DataPath("tamper.json"), data)
		tamperMu.Unlock()
		if err != nil {
			return err
		}
		payload := tamperStatusPayload(loadTamper())
		tamperBroadcast(map[string]any{"type": "status", "data": payload})
		return WriteJSON(w, 200, payload)
	})
	a.Get("/api/tamper/history", read, func(w http.ResponseWriter, r *http.Request) error {
		history := []any{}
		if arr, ok := loadTamper()["history"].([]any); ok {
			history = arr
		}
		return WriteJSON(w, 200, map[string]any{"history": history})
	})
	a.wsRoute("/api/tamper/ws", tamperWS)
}

func summaries(sites []map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, s := range sites {
		out = append(out, tamperSummary(s))
	}
	return out
}

// tamperClients 是在线防篡改告警 WS 订阅者集合（与旧版 Python 一致，支持多端同时弹窗）。
var (
	tamperClientsMu sync.Mutex
	tamperClients   = map[*wsConn]struct{}{}
)

func tamperBroadcast(payload map[string]any) {
	raw := mustJSON(payload)
	tamperClientsMu.Lock()
	clients := make([]*wsConn, 0, len(tamperClients))
	for c := range tamperClients {
		clients = append(clients, c)
	}
	tamperClientsMu.Unlock()
	for _, c := range clients {
		if err := c.WriteText(raw); err != nil {
			tamperClientsMu.Lock()
			delete(tamperClients, c)
			tamperClientsMu.Unlock()
		}
	}
}

// tamperMonitorOnce 执行一轮后台巡检：处理临时停用到期恢复、到期扫描（含自动恢复）、
// 到期备份，并返回新产生的篡改事件与状态是否变化。
func tamperMonitorOnce() ([]map[string]any, bool) {
	tamperMu.Lock()
	defer tamperMu.Unlock()
	data := loadTamper()
	if !boolOf(data["enabled"]) {
		return nil, false
	}
	statusChanged := false
	if raw := str(data["disabled_until"]); raw != "" {
		if t, ok := tamperParseTime(raw); ok && t.After(time.Now()) {
			return nil, false
		}
		// 临时停用到期：清除截止时间并恢复巡检。
		data["disabled_until"] = nil
		statusChanged = true
	}
	now := time.Now()
	dirty := statusChanged
	events := []map[string]any{}
	sites := tamperSites(data)
	for _, site := range sites {
		if !boolOf(site["enabled"]) {
			continue
		}
		interval := intOf(site["scan_interval_seconds"])
		if interval <= 0 {
			interval = defaultScanInterval
		}
		lastScan, ok := tamperParseTime(str(site["last_scan_at"]))
		if !ok || now.Sub(lastScan) >= time.Duration(interval)*time.Second {
			evs := tamperScan(site)
			site["last_scan_at"] = now.Format(time.RFC3339)
			dirty = true
			if len(evs) > 0 {
				site["last_tamper_at"] = site["last_scan_at"]
				events = append(events, evs...)
			}
		}
		bInterval := intOf(site["backup_interval_minutes"])
		if bInterval <= 0 {
			bInterval = defaultBackupInterval
		}
		lastBackup, ok := tamperParseTime(str(site["last_backup_at"]))
		if !ok || now.Sub(lastBackup) >= time.Duration(bInterval)*time.Minute {
			tamperBackupSite(site)
			dirty = true
		}
	}
	if len(events) > 0 {
		history := []map[string]any{}
		if arr, ok := data["history"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					history = append(history, m)
				}
			}
		}
		history = append(history, events...)
		if len(history) > 200 {
			history = history[len(history)-200:]
		}
		data["history"] = history
		dirty = true
	}
	if dirty {
		data["sites"] = sites
		_ = WriteJSONFile(DataPath("tamper.json"), data)
	}
	return events, statusChanged
}

// StartTamperMonitor 启动网页防篡改后台巡检（按站点 scan_interval 周期校验哈希）。
func StartTamperMonitor() {
	go func() {
		for {
			func() {
				defer func() { _ = recover() }()
				events, statusChanged := tamperMonitorOnce()
				if statusChanged {
					tamperBroadcast(map[string]any{"type": "status", "data": tamperStatusPayload(loadTamper())})
				}
				for _, ev := range events {
					tamperBroadcast(map[string]any{"type": "tamper_alert", "data": ev})
				}
			}()
			time.Sleep(30 * time.Second)
		}
	}()
}

// tamperIgnored 判断相对路径是否命中忽略规则（默认规则 + 站点自定义规则）。
func tamperIgnored(patterns []string, rel string) bool {
	rel = strings.Trim(filepath.ToSlash(strings.TrimSpace(rel)), "/")
	for _, p := range patterns {
		p = strings.Trim(strings.TrimSpace(p), "/")
		if p == "" {
			continue
		}
		if ok, _ := filepath.Match(p, filepath.Base(rel)); ok {
			return true
		}
		if ok, _ := filepath.Match(p, rel); ok {
			return true
		}
		if strings.HasPrefix(rel, p+"/") || strings.Contains(rel, "/"+p+"/") {
			return true
		}
	}
	return false
}

// tamperRestoreFile 从站点备份目录恢复单个文件；成功返回 true。
func tamperRestoreFile(site map[string]any, rel string) bool {
	rel = strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(rel), "\\", "/"), "/")
	if rel == "" || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false
	}
	src := filepath.Join(tamperSiteBackupDir(str(site["site_id"])), filepath.FromSlash(rel))
	if !Exists(src) || IsDir(src) {
		return false
	}
	dst, ok := siteResolveFile(str(site["root"]), rel)
	if !ok {
		return false
	}
	return CopyFile(src, dst) == nil
}

// tamperScan 扫描站点受保护文件：与基线哈希不一致/缺失时自动从备份恢复并生成事件。
func tamperScan(site map[string]any) []map[string]any {
	events := []map[string]any{}
	hashes := mapOf(site["hashes"])
	root := str(site["root"])
	siteID := str(site["site_id"])
	siteName := defaultString(str(site["site_name"]), siteID)
	ignores := append(append([]string{}, defaultIgnorePatterns...), toStringSlice(site["ignore_patterns"])...)
	for _, rel := range toStringSlice(site["protected_files"]) {
		if tamperIgnored(ignores, rel) {
			continue
		}
		real, ok := siteResolveFile(root, rel)
		if !ok {
			continue
		}
		expect := str(hashes[rel])
		if expect == "" {
			// 基线缺失（快照之后新增的受保护文件）：等待下次备份纳入。
			continue
		}
		reason := ""
		if !Exists(real) {
			reason = "missing"
		} else if fileSHA256(real) != expect {
			reason = "hash_mismatch"
		} else {
			continue
		}
		restored := tamperRestoreFile(site, rel)
		action := "failed"
		if restored {
			action = "restored"
		}
		events = append(events, map[string]any{
			"id": randomHex(12), "time": time.Now().Format(time.RFC3339),
			"site_id": siteID, "site_name": siteName, "root": root,
			"file": rel, "action": action, "reason": reason, "restored": restored,
		})
	}
	return events
}

func tamperWS(w http.ResponseWriter, r *http.Request) {
	u := AuthenticateWS(r)
	// 与 HTTP 路由一致：默认密码账号必须先改密；否则可绕过强制改密订阅告警。
	if u == nil {
		WriteJSON(w, 401, map[string]any{"detail": "未认证"})
		return
	}
	if NeedsPasswordChange(u) || !HasPerm(u, "tamper") {
		WriteJSON(w, 403, map[string]any{"detail": "无权限"})
		return
	}
	token := r.URL.Query().Get("token")
	if n := currentNode(); str(n["type"]) == "ssh" && agentReady(n) {
		bridgeAgentWS(w, r, n, "/api/tamper/ws")
		return
	}
	conn, err := upgradeWS(w, r)
	if err != nil {
		return
	}
	defer conn.Close()
	tamperClientsMu.Lock()
	tamperClients[conn] = struct{}{}
	tamperClientsMu.Unlock()
	defer func() {
		tamperClientsMu.Lock()
		delete(tamperClients, conn)
		tamperClientsMu.Unlock()
	}()
	// 连入即回放当前状态，前端可据此恢复开关/临时停用 UI。
	_ = conn.WriteText(mustJSON(map[string]any{"type": "status", "data": tamperStatusPayload(loadTamper())}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			if token != "" && !WSStillValid(token) {
				return
			}
			_ = conn.WriteText(mustJSON(map[string]any{"type": "status", "data": tamperStatusPayload(loadTamper())}))
		}
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// --- 面板更新 ---

var updateState struct {
	sync.Mutex
	running bool
}

// selfContainerName 返回面板自身容器名：优先 GRAW_CONTAINER_NAME，否则用容器 hostname。
// host 网络部署下容器 hostname 是宿主机名，无法定位自身；此时必须显式配置。
func selfContainerName() string {
	if name := strings.TrimSpace(os.Getenv("GRAW_CONTAINER_NAME")); name != "" {
		return name
	}
	name, _ := os.Hostname()
	return strings.TrimSpace(name)
}

// detectComposeDir 通过当前容器 label 自动探测 docker compose 项目目录。
// 显式配置 GRAW_COMPOSE_DIR 优先；探测失败返回空串（docker-run 部署需手动升级）。
func detectComposeDir() string {
	if dir := strings.TrimSpace(os.Getenv("GRAW_COMPOSE_DIR")); dir != "" {
		return dir
	}
	name := selfContainerName()
	if name == "" {
		return ""
	}
	res := dockerRun(10*time.Second, "inspect", name, "--format",
		`{{index .Config.Labels "com.docker.compose.project.working_dir"}}`)
	if res.Code != 0 {
		return ""
	}
	dir := strings.TrimSpace(res.Stdout)
	if dir == strings.TrimSpace("<no value>") || !strings.HasPrefix(dir, "/") {
		return ""
	}
	return dir
}

// updateVersionTagRe 只接受语义版本 tag（1.2.3 / v1.2.3），过滤 latest、buildcache 等非版本标签。
var updateVersionTagRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)

// fetchLatestVersion 查询 Docker Hub 上最新的语义版本 tag；网络/解析失败返回空串。
// 不能直接取 tags 接口第一条：仓库里可能存在 buildcache / latest 等非版本标签。
func fetchLatestVersion() string {
	client := &http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequest(http.MethodGet,
		"https://hub.docker.com/v2/repositories/shunx/graw/tags?page_size=100&ordering=last_updated", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "Graw-Panel")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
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
	return strings.TrimPrefix(latest, "v")
}

func registerUpdateRoutes(a *App) {
	a.Get("/api/update/status", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		current := SelfAppVersion()
		latest := fetchLatestVersion()
		deployMode, deployDetail := "local", "local"
		if isRunningInContainer() {
			deployMode = "docker"
			deployDetail = "docker-run"
			if dir := detectComposeDir(); dir != "" {
				// 只有 compose 项目目录在当前进程内可见时才能执行 compose 更新，
				// 否则 /api/update/apply 会在 cd 时失败，前端不应显示「立即更新」。
				if st, err := os.Stat(dir); err == nil && st.IsDir() {
					deployDetail = "compose"
				}
			}
		}
		return WriteJSON(w, 200, map[string]any{
			"current_version": current, "latest_version": latest,
			"update_available": latest != "" && compareVersion(latest, current) > 0,
			"deploy_mode":      deployMode, "deploy_detail": deployDetail,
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
		updateState.Lock()
		if updateState.running {
			updateState.Unlock()
			return NewHTTPError(409, "已有更新任务正在进行，请稍后再试")
		}
		updateState.running = true
		updateState.Unlock()
		dir := detectComposeDir()
		if dir == "" {
			updateState.Lock()
			updateState.running = false
			updateState.Unlock()
			return NewHTTPError(400, "无法获取面板自身 compose 信息，请设置 GRAW_COMPOSE_DIR 或使用「Docker 管理-容器升级」手动更新。")
		}
		if st, serr := os.Stat(dir); serr != nil || !st.IsDir() {
			updateState.Lock()
			updateState.running = false
			updateState.Unlock()
			return NewHTTPError(400, "compose 项目目录在当前面板进程内不可见，请挂载该目录或设置 GRAW_COMPOSE_DIR，或使用「Docker 管理-容器升级」手动更新。")
		}
		go func() {
			defer func() {
				updateState.Lock()
				updateState.running = false
				updateState.Unlock()
			}()
			logPath := DataPath("update.log")
			f, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if f != nil {
				defer func() {
					if cerr := f.Close(); cerr != nil {
						log.Printf("graw: 关闭更新日志失败: %v", cerr)
					}
				}()
				fmt.Fprintf(f, "[%s] 开始一键更新（%s）\n", time.Now().Format("2006-01-02 15:04:05"), dir)
			}
			res := runCommand(600*time.Second, "sh", "-c", "cd "+shellQuote(dir)+" && docker compose pull && docker compose up -d")
			if f != nil {
				fmt.Fprintf(f, "[%s] 更新完成 code=%d\n%s\n", time.Now().Format("2006-01-02 15:04:05"), res.Code, res.Stdout+res.Stderr)
			}
		}()
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "started": true,
			"message": "更新已启动，面板容器将自动重建。重建期间页面会短暂不可用，请稍后刷新。",
		})
	})
}

func versionKey(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, _ := strconv.Atoi(regexp.MustCompile(`[^0-9].*$`).ReplaceAllString(p, ""))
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
