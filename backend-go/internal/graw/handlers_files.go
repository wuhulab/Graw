package graw

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// forbiddenDataPath 判断宿主机视角路径是否落在面板 data 目录内。
// 必须同时覆盖容器内路径、GRAW_HOST_DATA 与 HOST_ROOT 映射路径：
// 容器部署下文件管理操作的是宿主机视角（如 /opt/graw/data），只比对容器内
// 路径会让 secret.key / users.json 可经文件模块读取。
func forbiddenDataPath(view string) bool {
	return dataDirGuardMatch(view)
}

// dataDirGuardMatch 是 data 目录防护的统一判定：先按字符串比对，再解析符号链接后比对。
// Why：日志/网站统计等接口允许用户指定日志路径，攻击者可构造指向 data 目录的软链
// （如 /tmp/log -> <data>），仅比对未解析的路径会放行，进而读取 secret.key 伪造管理员令牌。
// 远程节点的路径不在本机文件系统上，不能做本地 realpath，保持原有字符串语义。
func dataDirGuardMatch(view string) bool {
	view = strings.TrimSpace(view)
	if view == "" {
		return false
	}
	if pathInDataDir(view) {
		return true
	}
	if remoteActive() {
		return false
	}
	resolved := resolveExistingSymlinks(view)
	if pathInDataDir(resolved) {
		return true
	}
	// data 目录本身也可能是软链：解析后与各视角的 data 变体再比一次。
	norm := func(s string) string {
		s = filepath.ToSlash(filepath.Clean(s))
		if isWindows() {
			s = strings.ToLower(s)
		}
		return s
	}
	nr := norm(resolved)
	for _, base := range dataPathVariants() {
		nb := norm(resolveExistingSymlinks(base))
		if nb == "" {
			continue
		}
		if nr == nb || strings.HasPrefix(nr, strings.TrimRight(nb, "/")+"/") {
			return true
		}
	}
	return false
}

// safeUserPath 规范化用户提交的宿主机视角路径并拦截面板数据目录。
// 远程 SSH 节点按 POSIX 规则规范化（不访问控制器的本地文件系统）。
func safeUserPath(input string) (string, error) {
	if strings.TrimSpace(input) == "" {
		input = "/"
	}
	if strings.HasPrefix(input, `\\?\`) || strings.HasPrefix(input, `\\.\`) ||
		strings.HasPrefix(input, `\\`) || strings.HasPrefix(input, "//") && remoteActive() {
		return "", NewHTTPError(400, "非法路径（不支持设备命名空间路径）")
	}
	if remoteActive() {
		p := strings.ReplaceAll(input, "\\", "/")
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		p = path.Clean(p)
		return p, nil
	}
	abs, err := filepath.Abs(input)
	if err != nil {
		return "", NewHTTPError(400, "非法路径")
	}
	abs = resolveExistingSymlinks(abs)
	if forbiddenDataPath(abs) {
		return "", NewHTTPError(403, "无权访问面板数据目录")
	}
	return abs, nil
}

// resolveExistingSymlinks 对路径做 realpath；目标尚不存在（写文件/建目录）时，
// 回溯到最近的已存在祖先做 realpath 再拼回剩余段，防止经符号链接父目录
// 绕过 data 目录拦截（例如 /tmp/link -> data 目录，写 /tmp/link/secret.key）。
func resolveExistingSymlinks(abs string) string {
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	parent := filepath.Dir(abs)
	remainder := filepath.Base(abs)
	for parent != filepath.Dir(parent) {
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Join(resolved, remainder)
		}
		remainder = filepath.Join(filepath.Base(parent), remainder)
		parent = filepath.Dir(parent)
	}
	return abs
}

func registerFileRoutes(a *App) {
	a.Get("/api/files/list", perm("files"), filesListHandler)
	a.Get("/api/files/roots", perm("files"), filesRootsHandler)
	a.Get("/api/files/read", perm("files"), filesReadHandler)
	a.Post("/api/files/write", perm("files"), filesWriteHandler)
	a.Post("/api/files/delete", perm("files"), filesDeleteHandler)
	a.Post("/api/files/mkdir", perm("files"), filesMkdirHandler)
	a.Post("/api/files/rename", perm("files"), filesRenameHandler)
	a.Get("/api/files/download", perm("files"), filesDownloadHandler)
	a.Post("/api/files/upload", perm("files"), filesUploadHandler)
	a.Post("/api/files/chmod", perm("files"), filesChmodHandler)
	a.Post("/api/files/copy", perm("files"), filesCopyHandler)
	a.Post("/api/files/compress", perm("files"), filesCompressHandler)
	a.Post("/api/files/extract", perm("files"), filesExtractHandler)
	registerFileEnhancedRoutes(a)

	a.Get("/api/recycle/config", perm("files"), func(w http.ResponseWriter, r *http.Request) error {
		cfg := LoadRecycleConfig()
		return WriteJSON(w, 200, map[string]any{
			"enabled": cfg.Enabled, "auto_delete": cfg.AutoDelete,
			"auto_delete_days": cfg.AutoDeleteDays, "trash_root": TrashRoot(),
		})
	})
	a.Post("/api/recycle/config", perm("files"), func(w http.ResponseWriter, r *http.Request) error {
		u := CurrentUser(r)
		var req struct {
			Enabled        bool `json:"enabled"`
			AutoDelete     bool `json:"auto_delete"`
			AutoDeleteDays int  `json:"auto_delete_days"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if req.AutoDeleteDays < 1 || req.AutoDeleteDays > 365 {
			return NewHTTPError(400, "保留天数需在 1-365 之间")
		}
		cfg, err := SaveRecycleConfig(req.Enabled, req.AutoDelete, req.AutoDeleteDays)
		if err != nil {
			return err
		}
		AuditRecord("回收站配置", u.Username(), ClientIP(r), fmt.Sprintf("enabled=%v auto_delete=%v days=%d", cfg.Enabled, cfg.AutoDelete, cfg.AutoDeleteDays))
		return WriteJSON(w, 200, cfg)
	})
	a.Get("/api/recycle/list", perm("files"), func(w http.ResponseWriter, r *http.Request) error {
		PurgeExpiredTrash(0)
		return WriteJSON(w, 200, map[string]any{"items": ListTrashItems(), "trash_root": TrashRoot()})
	})
	a.Post("/api/recycle/restore", perm("files"), func(w http.ResponseWriter, r *http.Request) error {
		u := CurrentUser(r)
		var req struct {
			Path string `json:"path"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		res, err := RestoreTrashItem(req.Path)
		if err != nil {
			return err
		}
		AuditRecord("恢复回收站", u.Username(), ClientIP(r), toString(res["original"]))
		return WriteJSON(w, 200, res)
	})
	a.Post("/api/recycle/delete", perm("files"), func(w http.ResponseWriter, r *http.Request) error {
		u := CurrentUser(r)
		var req struct {
			Path string `json:"path"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if err := DeleteTrashItem(req.Path); err != nil {
			return err
		}
		AuditRecord("彻底删除", u.Username(), ClientIP(r), req.Path)
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/recycle/empty", perm("files"), func(w http.ResponseWriter, r *http.Request) error {
		u := CurrentUser(r)
		n := EmptyTrash()
		AuditRecord("清空回收站", u.Username(), ClientIP(r), "共 "+itoa(n)+" 条")
		return WriteJSON(w, 200, map[string]any{"ok": true, "count": n})
	})
}

// pathOrFileClean 按当前节点路径风格规范化（远程 POSIX / 本地 filepath）。
func pathOrFileClean(p string) string {
	if remoteActive() {
		return path.Clean(p)
	}
	return filepath.Clean(p)
}

func filesListHandler(w http.ResponseWriter, r *http.Request) error {
	sp, err := safeUserPath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if !HostExists(sp) {
		return NewHTTPError(404, "Path not found")
	}
	if !HostIsDir(sp) {
		return NewHTTPError(400, "Not a directory")
	}
	entries, listErr := HostListDir(sp)
	if listErr != nil {
		return NewHTTPError(403, "Permission denied")
	}
	real := HostPath(sp)
	items := []map[string]any{}
	trashReal := pathOrFileClean(HostPath(TrashRoot()))
	for _, en := range entries {
		fullView := HostPathJoin(sp, en.Name)
		// 两侧都必须换算成进程可见路径再比较：容器部署下回收站视角路径是
		// /var/lib/graw-trash，实际位于 /host/var/lib/graw-trash，直接比视角路径
		// 会让回收站目录出现在普通文件列表里。
		if pathOrFileClean(HostPath(fullView)) == trashReal {
			continue
		}
		items = append(items, map[string]any{
			"name": en.Name, "path": UnhostPath(HostPathJoin(real, en.Name)),
			"is_dir": en.IsDir, "size": en.Size, "modified": en.Modified,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		di, dj := items[i]["is_dir"].(bool), items[j]["is_dir"].(bool)
		if di != dj {
			return di
		}
		return strings.ToLower(items[i]["name"].(string)) < strings.ToLower(items[j]["name"].(string))
	})
	var parent any = nil
	if pathOrFileClean(sp) != "/" && HostDir(sp) != sp {
		parent = UnhostPath(HostDir(sp))
	}
	// 主文件夹：供文件管理「样式2」侧栏的「主文件夹」与常用目录（文档/音乐/图片/视频/下载）定位。
	// 必须与 path/items 处于同一节点/路径坐标系；取不到时下发空串，前端回退到根目录。
	home := filesHomeDir()
	return WriteJSON(w, 200, map[string]any{"path": sp, "parent": parent, "items": items, "home": home})
}

// filesHomeDir 返回当前节点主文件夹的「视角路径」。
//   - 远程 SSH 节点：在子节点上查询实际登录用户的 passwd 家目录（而非控制器的 $HOME）；
//   - 本地容器部署（HOST_ROOT 非空）：优先读宿主机 /etc/passwd 中当前 uid 的家目录，
//     避免返回容器自身的 HOME；都取不到时再把 os.UserHomeDir 映射回宿主机视角；
//   - 本机直跑：直接使用 os.UserHomeDir（Windows 下保持原生反斜杠路径）。
func filesHomeDir() string {
	if remoteActive() {
		res := remoteExec(currentNode(), 10*time.Second,
			`h=$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6); [ -n "$h" ] || h="$HOME"; printf '%s' "$h"`, nil)
		if res.Code == 0 {
			h := strings.TrimSpace(res.Stdout)
			if strings.HasPrefix(h, "/") {
				return path.Clean(h)
			}
		}
		return ""
	}
	root := GetConfig().HostRoot
	if root != "" {
		if h := passwdHomeForUID(filepath.Join(root, "etc", "passwd"), os.Getuid()); h != "" {
			return h
		}
	}
	h, err := os.UserHomeDir()
	if err != nil || h == "" {
		return ""
	}
	if root != "" {
		h = UnhostPath(HostPath(h))
	}
	return h
}

// passwdHomeForUID 从 passwd 文件内容中按 uid 查出登录用户家目录（POSIX 绝对路径）。
func passwdHomeForUID(passwdPath string, uid int) string {
	data, err := os.ReadFile(passwdPath)
	if err != nil {
		return ""
	}
	want := strconv.Itoa(uid)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 7 || parts[2] != want {
			continue
		}
		home := strings.TrimSpace(parts[5])
		if home == "" || !strings.HasPrefix(home, "/") {
			return ""
		}
		return path.Clean(home)
	}
	return ""
}

func filesRootsHandler(w http.ResponseWriter, r *http.Request) error {
	roots := []string{"/"}
	if runtime.GOOS == "windows" && !remoteActive() {
		roots = []string{}
		for c := 'A'; c <= 'Z'; c++ {
			p := string(c) + ":\\"
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				roots = append(roots, p)
			}
		}
	}
	return WriteJSON(w, 200, map[string]any{"roots": roots})
}

func filesReadHandler(w http.ResponseWriter, r *http.Request) error {
	sp, err := safeUserPath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if !HostIsFile(sp) {
		return NewHTTPError(404, "File not found")
	}
	if HostSize(sp) > 2*1024*1024 {
		return NewHTTPError(413, "File too large (>2MB)")
	}
	data, readErr := HostReadBytes(sp)
	if readErr != nil {
		return filesOpError(readErr, "读取文件失败")
	}
	return WriteJSON(w, 200, map[string]any{"path": sp, "content": string(data)})
}

func filesOpError(err error, fallback string) error {
	if err == nil {
		return nil
	}
	if os.IsPermission(err) {
		return NewHTTPError(403, "权限不足："+err.Error())
	}
	if os.IsNotExist(err) {
		return NewHTTPError(404, "文件或目录不存在："+err.Error())
	}
	var he *HTTPError
	if ok := asHTTPError(err, &he); ok {
		return he
	}
	return NewHTTPError(500, fallback+"："+err.Error())
}

func asHTTPError(err error, target **HTTPError) bool {
	if he, ok := err.(*HTTPError); ok {
		*target = he
		return true
	}
	return false
}

func filesWriteHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	sp, err := safeUserPath(req.Path)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if !remoteActive() {
		if st, e := os.Stat(HostPath(sp)); e == nil {
			mode = st.Mode().Perm()
		}
	}
	if err := HostWriteBytes(sp, []byte(req.Content), mode); err != nil {
		return filesOpError(err, "写入文件失败")
	}
	AuditRecord("写文件", u.Username(), ClientIP(r), sp)
	return WriteJSON(w, 200, map[string]any{"ok": true})
}

func filesDeleteHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Path string `json:"path"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	sp, err := safeUserPath(req.Path)
	if err != nil {
		return err
	}
	if !HostExists(sp) {
		return NewHTTPError(404, "Not found")
	}
	// 移入回收站同样要拦截整机级路径（搬移失败也不能把根目录当普通文件处理）。
	if err := refuseCriticalDelete(sp); err != nil {
		return err
	}
	if LoadRecycleConfig().Enabled && !PathInTrash(sp) {
		item, err := MoveToTrash(sp, u.Username())
		if err != nil {
			return filesOpError(err, "删除失败")
		}
		AuditRecord("删除(回收站)", u.Username(), ClientIP(r), sp+" -> "+item.Trash)
	} else {
		if err := HostRemove(sp); err != nil {
			return filesOpError(err, "删除失败")
		}
		AuditRecord("删除", u.Username(), ClientIP(r), sp)
	}
	return WriteJSON(w, 200, map[string]any{"ok": true})
}

func filesMkdirHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Path string `json:"path"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	sp, err := safeUserPath(req.Path)
	if err != nil {
		return err
	}
	if err := HostMkdirAll(sp, 0o755); err != nil {
		return filesOpError(err, "新建目录失败")
	}
	AuditRecord("新建目录", u.Username(), ClientIP(r), sp)
	return WriteJSON(w, 200, map[string]any{"ok": true})
}

func filesRenameHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Src string `json:"src"`
		Dst string `json:"dst"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	src, err := safeUserPath(req.Src)
	if err != nil {
		return err
	}
	dst, err := safeUserPath(req.Dst)
	if err != nil {
		return err
	}
	if !HostExists(src) {
		return NewHTTPError(404, "Source not found")
	}
	// 与删除共用关键路径守卫：否则把 /etc 等目录重命名走即可绕过删除保护。
	if err := refuseCriticalDelete(src); err != nil {
		return err
	}
	if err := HostRename(src, dst); err != nil {
		return filesOpError(err, "重命名失败")
	}
	AuditRecord("重命名", u.Username(), ClientIP(r), req.Src+" -> "+req.Dst)
	return WriteJSON(w, 200, map[string]any{"ok": true})
}

func filesDownloadHandler(w http.ResponseWriter, r *http.Request) error {
	sp, err := safeUserPath(r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	if !HostIsFile(sp) {
		return NewHTTPError(404, "File not found")
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": HostBase(sp)})
	if disposition != "" {
		w.Header().Set("Content-Disposition", disposition)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if err := HostCopyTo(sp, w); err != nil {
		return filesOpError(err, "下载失败")
	}
	recordTransfer("download", UnhostPath(sp), HostSize(sp), "done")
	return nil
}

func filesUploadHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		return NewHTTPError(400, "上传表单解析失败")
	}
	targetView, err := safeUserPath(r.FormValue("path"))
	if err != nil {
		return err
	}
	if !HostIsDir(targetView) {
		return NewHTTPError(400, "Target directory not found")
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		return NewHTTPError(400, "缺少上传文件")
	}
	defer file.Close()
	name := HostBase(strings.ReplaceAll(header.Filename, "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" {
		return NewHTTPError(400, "非法文件名")
	}
	rel := strings.Trim(r.FormValue("relpath"), "/\\")
	rel = strings.ReplaceAll(rel, "\\", "/")
	if rel != "" {
		parts := strings.Split(rel, "/")
		if len(parts) > 1 {
			parts = parts[:len(parts)-1]
		} else {
			parts = nil
		}
		for _, seg := range parts {
			if seg == "" || seg == "." || seg == ".." {
				return NewHTTPError(400, "非法路径")
			}
			targetView = HostPathJoin(targetView, seg)
			if err := HostMkdirAll(targetView, 0o755); err != nil {
				return filesOpError(err, "上传失败")
			}
		}
	}
	target := HostPathJoin(targetView, name)
	if err := HostWriteFrom(target, file, 0o644); err != nil {
		return filesOpError(err, "上传失败")
	}
	recordTransfer("upload", UnhostPath(target), header.Size, "done")
	AuditRecord("上传文件", u.Username(), ClientIP(r), UnhostPath(target))
	return WriteJSON(w, 200, map[string]any{"ok": true, "path": UnhostPath(target)})
}

func filesChmodHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Path string `json:"path"`
		Mode int    `json:"mode"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	sp, err := safeUserPath(req.Path)
	if err != nil {
		return err
	}
	if !HostExists(sp) {
		return NewHTTPError(404, "Not found")
	}
	if err := HostChmod(sp, os.FileMode(req.Mode)); err != nil {
		return filesOpError(err, "修改权限失败")
	}
	AuditRecord("修改权限", u.Username(), ClientIP(r), fmt.Sprintf("%s -> %o", sp, req.Mode))
	return WriteJSON(w, 200, map[string]any{"ok": true})
}

func uniqueDst(dst string) string {
	if !HostExists(dst) {
		return dst
	}
	ext := path.Ext(dst)
	if !remoteActive() {
		ext = filepath.Ext(dst)
	}
	stem := strings.TrimSuffix(dst, ext)
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if !HostExists(cand) {
			return cand
		}
	}
	return fmt.Sprintf("%s-%d%s", stem, time.Now().Unix(), ext)
}

func filesCopyHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Src string `json:"src"`
		Dst string `json:"dst"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	srcView, err := safeUserPath(req.Src)
	if err != nil {
		return err
	}
	dstView, err := safeUserPath(req.Dst)
	if err != nil {
		return err
	}
	// 自查重只能用「实际路径」比较，但后续文件操作必须继续传「宿主机视角路径」：
	// uniqueDst / HostCopyPath 内部会再走一次 HostPath 映射，传实际路径会在
	// 容器部署下被重复叠加 HOST_ROOT（/host/host/...），复制必然失败。
	srcReal, dstReal := HostPath(srcView), HostPath(dstView)
	if !HostExists(srcView) {
		return NewHTTPError(404, "Source not found")
	}
	if HostIsDir(srcView) {
		sep := string(os.PathSeparator)
		if remoteActive() {
			sep = "/"
		}
		if dstReal == srcReal || strings.HasPrefix(dstReal+sep, srcReal+sep) {
			return NewHTTPError(400, "不能把目录复制到其自身内部")
		}
	}
	dstView = uniqueDst(dstView)
	if err := HostCopyPath(srcView, dstView); err != nil {
		return filesOpError(err, "复制失败")
	}
	AuditRecord("复制", u.Username(), ClientIP(r), req.Src+" -> "+dstView)
	return WriteJSON(w, 200, map[string]any{"ok": true, "dst": dstView})
}

func filesCompressHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Paths   []string `json:"paths"`
		Archive string   `json:"archive"`
		Fmt     string   `json:"fmt"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	archiveView, err := safeUserPath(req.Archive)
	if err != nil {
		return err
	}
	archive := HostPath(archiveView)
	paths := []string{}
	for _, p := range req.Paths {
		v, err := safeUserPath(p)
		if err != nil {
			return err
		}
		// 存在性必须走 HostExists：远程 SSH 节点下 HostPath 返回的是远端路径，
		// 用本地 Exists 判断会误报「Paths not found」，远程压缩永远失败。
		if !HostExists(v) {
			return NewHTTPError(404, "Paths not found: "+p)
		}
		paths = append(paths, HostPath(v))
	}
	if len(paths) == 0 {
		return NewHTTPError(400, "请选择要压缩的路径")
	}
	format := req.Fmt
	if format == "" {
		format = "zip"
	}
	var err2 error
	if remoteActive() {
		err2 = remoteCreateArchive(archive, paths, format)
	} else {
		err2 = createArchive(archive, paths, format)
	}
	if err2 != nil {
		return filesOpError(err2, "压缩失败")
	}
	AuditRecord("压缩", u.Username(), ClientIP(r), archiveView)
	return WriteJSON(w, 200, map[string]any{"ok": true, "archive": archiveView})
}

func createArchive(archive string, paths []string, format string) error {
	// 压缩包不能写进被压缩目录：os.Create 先截断目标文件，随后 Walk 会把这个
	// 正在增长的压缩包也读进去，可能形成自我包含并迅速写满磁盘。
	for _, p := range paths {
		if pathOrFileClean(p) == pathOrFileClean(archive) {
			return NewHTTPError(400, "压缩包路径不能与待压缩文件相同")
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() && hostPathContains(p, archive) {
			return NewHTTPError(400, "压缩包不能保存到被压缩的目录内")
		}
	}
	if err := os.MkdirAll(filepath.Dir(archive), 0o755); err != nil {
		return err
	}
	out, err := os.Create(archive)
	if err != nil {
		return err
	}
	defer out.Close()
	switch format {
	case "zip":
		zw := zip.NewWriter(out)
		for _, p := range paths {
			base := filepath.Base(p)
			parent := filepath.Dir(p)
			st, err := os.Stat(p)
			if err != nil {
				zw.Close()
				return err
			}
			if st.IsDir() {
				err = filepath.Walk(p, func(path string, info os.FileInfo, err error) error {
					if err != nil || info.IsDir() {
						return err
					}
					rel, err := filepath.Rel(parent, path)
					if err != nil {
						return err
					}
					hdr, err := zip.FileInfoHeader(info)
					if err != nil {
						return err
					}
					hdr.Name = filepath.ToSlash(rel)
					hdr.Method = zip.Deflate
					w, err := zw.CreateHeader(hdr)
					if err != nil {
						return err
					}
					f, err := os.Open(path)
					if err != nil {
						return err
					}
					_, err = io.Copy(w, f)
					f.Close()
					return err
				})
				if err != nil {
					zw.Close()
					return err
				}
			} else {
				hdr, err := zip.FileInfoHeader(st)
				if err != nil {
					zw.Close()
					return err
				}
				hdr.Name = filepath.ToSlash(base)
				hdr.Method = zip.Deflate
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					zw.Close()
					return err
				}
				f, err := os.Open(p)
				if err != nil {
					zw.Close()
					return err
				}
				if _, err := io.Copy(w, f); err != nil {
					f.Close()
					zw.Close()
					return err
				}
				f.Close()
			}
		}
		return zw.Close()
	default:
		var tw *tar.Writer
		var gz *gzip.Writer
		if format == "tar.gz" {
			gz = gzip.NewWriter(out)
			tw = tar.NewWriter(gz)
		} else {
			tw = tar.NewWriter(out)
		}
		for _, p := range paths {
			base := filepath.Base(p)
			err := filepath.Walk(p, func(path string, info os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(filepath.Dir(p), path)
				if err != nil {
					return err
				}
				_ = base
				hdr, err := tar.FileInfoHeader(info, "")
				if err != nil {
					return err
				}
				hdr.Name = filepath.ToSlash(rel)
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				if info.IsDir() {
					return nil
				}
				f, err := os.Open(path)
				if err != nil {
					return err
				}
				_, err = io.Copy(tw, f)
				f.Close()
				return err
			})
			if err != nil {
				tw.Close()
				if gz != nil {
					gz.Close()
				}
				return err
			}
		}
		if err := tw.Close(); err != nil {
			return err
		}
		if gz != nil {
			return gz.Close()
		}
		return nil
	}
}

func withinBase(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && rel != "..")
}

func filesExtractHandler(w http.ResponseWriter, r *http.Request) error {
	u := CurrentUser(r)
	var req struct {
		Archive string `json:"archive"`
		Dest    string `json:"dest"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	archiveView, err := safeUserPath(req.Archive)
	if err != nil {
		return err
	}
	destView, err := safeUserPath(req.Dest)
	if err != nil {
		return err
	}
	archive, dest := HostPath(archiveView), HostPath(destView)
	// 存在性检查必须走 HostIsFile：远程节点下 archive 是远端路径，
	// 本地 os.Stat 只会得到「文件不存在」，远程解压会被误判为 404。
	if !HostIsFile(archiveView) {
		return NewHTTPError(404, "Archive not found")
	}
	if remoteActive() {
		// 远程分支的目标目录由 remoteExtractArchive 内部创建，不能在这里用本地
		// os.MkdirAll（会把目录建到控制器的文件系统上）。
		if err := remoteExtractArchive(archive, dest, strings.ToLower(archive)); err != nil {
			return err
		}
		AuditRecord("解压", u.Username(), ClientIP(r), archiveView+" -> "+destView)
		return WriteJSON(w, 200, map[string]any{"ok": true})
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return filesOpError(err, "解压失败")
	}
	lower := strings.ToLower(archive)
	if strings.HasSuffix(lower, ".zip") {
		err = extractZip(archive, dest)
	} else {
		err = extractTar(archive, dest)
	}
	if err != nil {
		return err
	}
	AuditRecord("解压", u.Username(), ClientIP(r), archiveView+" -> "+destView)
	return WriteJSON(w, 200, map[string]any{"ok": true})
}

func extractZip(archive, dest string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return NewHTTPError(400, "压缩包格式错误")
	}
	defer zr.Close()
	base := filepath.Clean(dest)
	for _, f := range zr.File {
		name := filepath.FromSlash(f.Name)
		if !filepath.IsLocal(name) || filepath.IsAbs(name) {
			return NewHTTPError(400, "压缩包包含非法路径（Zip Slip）")
		}
		target := filepath.Join(base, name)
		if !withinBase(base, target) {
			return NewHTTPError(400, "压缩包包含非法路径（Zip Slip）")
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return NewHTTPError(400, "压缩包包含特殊文件，已拒绝")
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, f.Mode().Perm()); err != nil {
				return filesOpError(err, "解压失败")
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return filesOpError(err, "解压失败")
		}
		rc, err := f.Open()
		if err != nil {
			return filesOpError(err, "解压失败")
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode().Perm())
		if err != nil {
			rc.Close()
			return filesOpError(err, "解压失败")
		}
		_, copyErr := io.Copy(out, rc)
		rc.Close()
		if copyErr != nil {
			_ = out.Close()
			return filesOpError(copyErr, "解压失败")
		}
		if err := out.Close(); err != nil {
			return filesOpError(err, "解压失败")
		}
	}
	return nil
}

func extractTar(archive, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return filesOpError(err, "解压失败")
	}
	defer f.Close()
	var reader io.Reader = f
	if strings.HasSuffix(strings.ToLower(archive), ".gz") || strings.HasSuffix(strings.ToLower(archive), ".tgz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return NewHTTPError(400, "压缩包格式错误")
		}
		defer gz.Close()
		reader = gz
	}
	tr := tar.NewReader(reader)
	base := filepath.Clean(dest)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return NewHTTPError(400, "压缩包格式错误")
		}
		name := filepath.FromSlash(hdr.Name)
		if !filepath.IsLocal(name) || filepath.IsAbs(name) {
			return NewHTTPError(400, "压缩包包含非法路径（Tar Slip）")
		}
		target := filepath.Join(base, name)
		if !withinBase(base, target) {
			return NewHTTPError(400, "压缩包包含非法路径（Tar Slip）")
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return NewHTTPError(400, "压缩包包含越界链接（Tar Slip）")
		}
		if hdr.Typeflag == tar.TypeChar || hdr.Typeflag == tar.TypeBlock || hdr.Typeflag == tar.TypeFifo {
			return NewHTTPError(400, "压缩包包含特殊文件，已拒绝")
		}
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return filesOpError(err, "解压失败")
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return filesOpError(err, "解压失败")
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode).Perm())
		if err != nil {
			return filesOpError(err, "解压失败")
		}
		if _, err := io.Copy(out, tr); err != nil {
			_ = out.Close()
			return filesOpError(err, "解压失败")
		}
		if err := out.Close(); err != nil {
			return filesOpError(err, "解压失败")
		}
	}
	return nil
}

// remoteCreateArchive 在裸 SSH 节点上用系统 tar/zip 生成压缩包。
func remoteCreateArchive(archive string, paths []string, format string) error {
	// 与本地 createArchive 同样的自包含防护：远端 tar/zip 读取目录时若把
	// 正在写入的压缩包也包含进去，会让归档无限增长直至写满节点磁盘。
	archiveClean := path.Clean(archive)
	for _, p := range paths {
		pClean := path.Clean(p)
		if pClean == archiveClean {
			return NewHTTPError(400, "压缩包路径不能与待压缩文件相同")
		}
		if strings.HasPrefix(archiveClean, strings.TrimRight(pClean, "/")+"/") && HostIsDir(p) {
			return NewHTTPError(400, "压缩包不能保存到被压缩的目录内")
		}
	}
	if err := HostMkdirAll(HostDir(archive), 0o755); err != nil {
		return err
	}
	var script strings.Builder
	// 覆盖写目标前先清掉旧压缩包；失败（含关键路径守卫拒绝）必须中止，不能继续写。
	if err := HostRemove(archive); err != nil {
		return err
	}
	switch format {
	case "zip":
		if HostWhich("zip") == "" {
			return NewHTTPError(400, "远程节点缺少 zip 命令")
		}
		for _, p := range paths {
			parent := path.Dir(p)
			base := path.Base(p)
			script.WriteString("cd " + shellQuote(parent) + " && zip -rq " + shellQuote(archive) + " " + shellQuote(base) + " || exit $?; ")
		}
	case "tar", "tar.gz":
		flag := "-cf"
		if format == "tar.gz" {
			flag = "-czf"
		}
		script.WriteString("tar " + flag + " " + shellQuote(archive))
		for _, p := range paths {
			script.WriteString(" -C " + shellQuote(path.Dir(p)) + " " + shellQuote(path.Base(p)))
		}
		script.WriteString(" || exit $?")
	default:
		return NewHTTPError(400, "不支持的压缩格式")
	}
	res := HostShell(600*time.Second, script.String())
	if res.Code != 0 {
		return fmt.Errorf("%s", strings.TrimSpace(res.Stderr+res.Stdout))
	}
	return nil
}

// remoteExtractArchive 在裸 SSH 节点解压，并先做 Zip Slip / Tar Slip 预检。
func remoteExtractArchive(archive, dest string, lower string) error {
	if err := HostMkdirAll(dest, 0o755); err != nil {
		return err
	}
	isZip := strings.HasSuffix(lower, ".zip")
	var listing CmdResult
	if isZip {
		if HostWhich("unzip") == "" {
			return NewHTTPError(400, "远程节点缺少 unzip 命令")
		}
		listing = HostCmd(60*time.Second, "unzip", "-Z1", archive)
	} else {
		listing = HostCmd(60*time.Second, "tar", "-tf", archive)
	}
	if listing.Code != 0 {
		return NewHTTPError(400, "压缩包格式错误")
	}
	for _, name := range strings.Split(listing.Stdout, "\n") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		clean := path.Clean("/" + strings.TrimLeft(name, "/"))
		if strings.HasPrefix(name, "/") || strings.Contains(name, "../") || clean == "/" {
			return NewHTTPError(400, "压缩包包含非法路径（Zip Slip）")
		}
	}
	var res CmdResult
	if isZip {
		res = HostCmd(600*time.Second, "unzip", "-o", archive, "-d", dest)
	} else {
		res = HostCmd(600*time.Second, "tar", "-xf", archive, "-C", dest, "--no-same-owner")
	}
	if res.Code != 0 {
		return NewHTTPError(500, "解压失败："+strings.TrimSpace(res.Stderr+res.Stdout))
	}
	return nil
}
