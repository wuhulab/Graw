package graw

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 站点扩展：SSL 证书、伪静态、站点增强（防盗链/gzip/缓存）、PHP 版本、访问统计、WAF。

var rewriteTemplates = map[string]map[string]any{
	"wordpress":   {"name": "WordPress", "desc": "WordPress 博客/企业站常用伪静态", "content": "location / {\n    try_files $uri $uri/ /index.php?$args;\n}"},
	"laravel":     {"name": "Laravel", "desc": "Laravel 框架路由伪静态（public 入口）", "content": "location / {\n    try_files $uri $uri/ /index.php?$query_string;\n}"},
	"thinkphp":    {"name": "ThinkPHP", "desc": "ThinkPHP 5/6/8 框架路由伪静态", "content": "location / {\n    if (!-e $request_filename) {\n        rewrite ^(.*)$ /index.php?s=$1 last;\n    }\n}"},
	"typecho":     {"name": "Typecho", "desc": "Typecho 轻量博客伪静态", "content": "location / {\n    if (!-e $request_filename) {\n        rewrite ^(.*)$ /index.php$1 last;\n    }\n}"},
	"discuz":      {"name": "Discuz", "desc": "Discuz 论坛伪静态（X3 系列）", "content": "location / {\n    rewrite ^([^\\.]*)/topic-(.+)\\.html$ /portal.php?mod=topic&topic=$2 last;\n    rewrite ^([^\\.]*)/([0-9]+)-(.*)\\.html$ /index.php?$1=$2 last;\n}"},
	"dedecms":     {"name": "DedeCMS", "desc": "织梦 CMS 栏目/文章伪静态", "content": "location / {\n    rewrite ^/list-([0-9]+)-([0-9]+)\\.html$ /plus/list.php?tid=$1&PageNo=$2 last;\n    rewrite ^/view-([0-9]+)-([0-9]+)\\.html$ /plus/view.php?aid=$1&pageno=$2 last;\n}"},
	"codeigniter": {"name": "CodeIgniter", "desc": "CodeIgniter 框架路由伪静态", "content": "location / {\n    try_files $uri $uri/ /index.php?$query_string;\n}"},
	"yii":         {"name": "Yii2", "desc": "Yii2 框架路由伪静态", "content": "location / {\n    try_files $uri $uri/ /index.php?$args;\n}"},
	"symfony":     {"name": "Symfony", "desc": "Symfony 框架路由伪静态", "content": "location / {\n    try_files $uri /index.php$is_args$args;\n}"},
	"drupal":      {"name": "Drupal", "desc": "Drupal 站点伪静态", "content": "location / {\n    try_files $uri @rewrite;\n}\nlocation @rewrite {\n    rewrite ^/(.*)$ /index.php?q=$1 last;\n}"},
	"joomla":      {"name": "Joomla", "desc": "Joomla 站点伪静态", "content": "location / {\n    try_files $uri $uri/ /index.php?$args;\n}"},
	"zblog":       {"name": "Z-Blog", "desc": "Z-Blog 博客伪静态", "content": "location / {\n    try_files $uri $uri/ /index.php?$args;\n}"},
}

func rewriteFragment(id string) string {
	t, ok := rewriteTemplates[id]
	if !ok {
		return ""
	}
	return str(t["content"])
}

// 静态资源扩展名白名单（防盗链 / 缓存匹配目标），与 Python sitesopts 保持一致。
const optsStaticExts = "jpg|jpeg|png|gif|webp|bmp|ico|svg|css|js|mjs|mp3|mp4|webm|zip|rar|7z" +
	"|woff|woff2|ttf|eot|pdf|doc|docx|xls|xlsx"

// 缓存时长上限：7 天（秒），与 Python MAX_CACHE_SECONDS 一致。
const optsMaxCacheSeconds = 86400 * 7

var optsDomainRe = regexp.MustCompile(`^(\*\.)?([A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?\.)+[A-Za-z]{2,63}$`)

// phpVersionRe 限定 PHP 版本号格式（如 8.2、7.4、8.2.12）。
// 该值会拼进 nginx 的 fastcgi_pass unix:/run/php/php<ver>-fpm.sock，
// 若允许换行/分号/花括号，等价于把任意 nginx 指令写进站点配置。
var phpVersionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// boolOfDefault 取值缺失时回退默认值（用于 allow_empty_referer 默认 True）。
func boolOfDefault(v any, def bool) bool {
	if v == nil {
		return def
	}
	return boolOf(v)
}

// sanitizeOptsDomain 清洗允许来源域名：仅放行域名白名单（含通配子域）。
func sanitizeOptsDomain(d string) (string, bool) {
	d = strings.ToLower(strings.TrimSpace(d))
	if optsDomainRe.MatchString(d) {
		return d, true
	}
	return "", false
}

// cacheExpires 将秒数转为 nginx expires 时长；0/非法返回空串。
func cacheExpires(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	if seconds > optsMaxCacheSeconds {
		seconds = optsMaxCacheSeconds
	}
	if seconds%86400 == 0 {
		return itoa(seconds/86400) + "d"
	}
	if seconds%3600 == 0 {
		return itoa(seconds/3600) + "h"
	}
	if seconds%60 == 0 {
		return itoa(seconds/60) + "m"
	}
	return itoa(seconds) + "s"
}

// siteOptsExtra 对应 Python sitesopts.get_nginx_extra：按站点顶层
// hotlink / gzip / cache_expire 生成注入 nginx server 块的片段。
func siteOptsExtra(site map[string]any) []string {
	siteType := siteStr(site, "type")
	if siteType == "" {
		siteType = siteTypeStatic
	}
	if siteType != siteTypeStatic && siteType != siteTypeSubsite {
		return nil
	}
	hotlink := mapOf(site["hotlink"])
	gzipEnabled := boolOf(mapOf(site["gzip"])["enabled"])
	cacheSeconds := intOf(site["cache_expire"])

	blocks := []string{}
	needStatic := boolOf(hotlink["enabled"]) || cacheSeconds > 0
	if needStatic {
		lines := []string{
			"# 防盗链 + 静态资源缓存（面板站点增强配置）",
			`    location ~* \.(` + optsStaticExts + `)$ {`,
		}
		if boolOf(hotlink["enabled"]) {
			domains := []string{}
			for _, raw := range toStringSlice(hotlink["allowed"]) {
				if clean, ok := sanitizeOptsDomain(raw); ok {
					domains = append(domains, clean)
				}
			}
			refs := "server_names"
			if boolOf(hotlink["allow_empty_referer"]) {
				refs = "none blocked " + refs
			}
			if len(domains) > 0 {
				refs += " " + strings.Join(domains, " ")
			}
			lines = append(lines, "        valid_referers "+refs+";",
				"        if ($invalid_referer) {", "            return 403;", "        }")
		}
		if exp := cacheExpires(cacheSeconds); exp != "" {
			lines = append(lines, "        expires "+exp+";")
		}
		lines = append(lines, "    }")
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	if gzipEnabled {
		blocks = append(blocks, strings.Join([]string{
			"# gzip 压缩（面板站点增强配置）",
			"    gzip on;",
			"    gzip_min_length 1024;",
			"    gzip_types text/css application/javascript application/json application/xml application/x-font-woff image/svg+xml text/plain;",
		}, "\n"))
	}
	return blocks
}

// --- SSL ---

type CertInfo struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Domains   []string `json:"domains"`
	Type      string   `json:"type"`
	CertPath  string   `json:"cert_path"`
	KeyPath   string   `json:"key_path"`
	CreatedAt string   `json:"created_at"`
	ExpiresAt string   `json:"expires_at,omitempty"`
}

func loadSSLCerts() map[string]any {
	data := map[string]any{"certs": []any{}}
	_ = ReadJSON(DataPath("ssl.json"), &data)
	if _, ok := data["certs"]; !ok {
		data["certs"] = []any{}
	}
	return data
}

func sslCertsList(data map[string]any) []map[string]any {
	out := []map[string]any{}
	if arr, ok := data["certs"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

var certDomainRe = regexp.MustCompile(`(?i)^(\*\.)?([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,63}$`)

// certPathRe 限定可读取的证书路径：Unix 绝对路径且以常见证书扩展名结尾。
// 证书路径来自请求（签发/上传）或同步数据，虽只用于解析到期时间、内容不会回传，
// 但仍需拦住 ../../ 之类的任意文件读取。
var certPathRe = regexp.MustCompile(`^(/[^/]+)+\.(pem|crt|cer)$`)

func readCertExpiry(path string) string {
	// 证书路径可能是面板 data 文件，也可能是 /etc/letsencrypt；
	// 容器部署下只有后者需要叠加 HOST_ROOT。
	// 只允许 data 目录内的文件，或以证书扩展名结尾的 Unix 绝对路径。
	// 先剔除 .. 片段再 Clean，避免被构造成跨目录读取。
	p := filepath.Clean(strings.ReplaceAll(strings.TrimSpace(path), "..", ""))
	dataRoot := filepath.Clean(GetConfig().DataDir)
	if !strings.HasPrefix(p, dataRoot+string(filepath.Separator)) && !certPathRe.MatchString(p) {
		return ""
	}
	b, err := os.ReadFile(HostFilePath(p))
	if err != nil {
		return ""
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return ""
	}
	return cert.NotAfter.Format("2006-01-02T15:04:05")
}

func registerSSLRoutes(a *App) {
	a.Get("/api/ssl/list", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadSSLCerts()
		return WriteJSON(w, 200, map[string]any{
			"certs": sslCertsList(data), "certbot": HostWhich("certbot") != "",
		})
	})
	a.Post("/api/ssl/upload", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			return NewHTTPError(400, "上传表单解析失败")
		}
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" || len(name) > 64 || strings.HasPrefix(name, "-") {
			return NewHTTPError(400, "证书名称非法")
		}
		certFile, _, err := r.FormFile("cert")
		if err != nil {
			return NewHTTPError(400, "缺少证书文件")
		}
		defer certFile.Close()
		keyFile, _, err := r.FormFile("key")
		if err != nil {
			return NewHTTPError(400, "缺少私钥文件")
		}
		defer keyFile.Close()
		readLimited := func(f io.Reader, what string) ([]byte, error) {
			data, err := io.ReadAll(io.LimitReader(f, 1024*1024+1))
			if err != nil {
				return nil, NewHTTPError(400, "读取"+what+"失败")
			}
			if len(data) > 1024*1024 {
				return nil, NewHTTPError(413, what+" 文件过大（上限 1MB）")
			}
			if len(data) == 0 {
				return nil, NewHTTPError(400, what+" 文件为空")
			}
			return data, nil
		}
		certData, err := readLimited(certFile, "证书")
		if err != nil {
			return err
		}
		keyData, err := readLimited(keyFile, "私钥")
		if err != nil {
			return err
		}
		// 先校验证书与私钥是否成对：否则会记录一个永远无法被 nginx 使用的证书，
		// 用户直到启用 HTTPS 时才发现，排查成本高。
		if _, perr := tls.X509KeyPair(certData, keyData); perr != nil {
			return NewHTTPError(400, "证书与私钥不匹配或 PEM 格式非法")
		}
		id := randomHex(8)
		dir := DataPath("ssl")
		_ = EnsureDir(dir)
		certPath := filepath.Join(dir, id+".crt")
		keyPath := filepath.Join(dir, id+".key")
		// 写入失败必须中止：否则 ssl.json 会记录指向不存在文件的证书。
		if werr := os.WriteFile(certPath, certData, 0o600); werr != nil {
			return NewHTTPError(500, "写入证书失败: "+werr.Error())
		}
		if werr := os.WriteFile(keyPath, keyData, 0o600); werr != nil {
			_ = os.Remove(certPath)
			return NewHTTPError(500, "写入私钥失败: "+werr.Error())
		}
		domains := []string{}
		for _, d := range strings.Split(r.FormValue("domains"), ",") {
			if s := strings.TrimSpace(d); s != "" {
				domains = append(domains, s)
			}
		}
		data := loadSSLCerts()
		certs := append(sslCertsList(data), map[string]any{
			"id": id, "name": name, "domains": domains, "type": "custom",
			"cert_path": certPath, "key_path": keyPath,
			"created_at": time.Now().Format("2006-01-02T15:04:05"),
			"expires_at": readCertExpiry(certPath),
		})
		data["certs"] = certs
		if err := WriteJSONFile(DataPath("ssl.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/ssl/letsencrypt", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Domains []string `json:"domains"`
			Email   string   `json:"email"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if HostWhich("certbot") == "" {
			return NewHTTPError(503, "certbot not installed")
		}
		if len(req.Domains) == 0 || len(req.Domains) > 32 {
			return NewHTTPError(400, "domains 必须是 1-32 个域名")
		}
		for _, d := range req.Domains {
			if !certDomainRe.MatchString(d) {
				return NewHTTPError(400, "域名格式非法: "+d)
			}
		}
		if !strings.Contains(req.Email, "@") || strings.ContainsAny(req.Email, " \t\r\n") {
			return NewHTTPError(400, "邮箱格式非法")
		}
		args := []string{"certonly", "--standalone", "--agree-tos", "-m", req.Email, "-n",
			"--preferred-challenges", "http"}
		for _, d := range req.Domains {
			args = append(args, "-d", d)
		}
		res := HostCmd(120*time.Second, "certbot", args...)
		if res.Code != 0 {
			return NewHTTPError(500, strings.TrimSpace(res.Stderr+res.Stdout))
		}
		first := req.Domains[0]
		data := loadSSLCerts()
		certs := append(sslCertsList(data), map[string]any{
			"id": "le_" + randomHex(6), "name": first, "domains": req.Domains,
			"type":       "letsencrypt",
			"cert_path":  "/etc/letsencrypt/live/" + first + "/fullchain.pem",
			"key_path":   "/etc/letsencrypt/live/" + first + "/privkey.pem",
			"created_at": time.Now().Format("2006-01-02T15:04:05"),
		})
		data["certs"] = certs
		if err := WriteJSONFile(DataPath("ssl.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/ssl/{cert_id}/delete", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "cert_id")
		data := loadSSLCerts()
		var cert map[string]any
		kept := []map[string]any{}
		for _, c := range sslCertsList(data) {
			if str(c["id"]) == id {
				cert = c
			} else {
				kept = append(kept, c)
			}
		}
		if cert == nil {
			return NewHTTPError(404, "Certificate not found")
		}
		if str(cert["type"]) == "letsencrypt" && HostWhich("certbot") != "" {
			HostCmd(30*time.Second, "certbot", "delete", "--cert-name", str(cert["name"]))
		}
		for _, p := range []string{str(cert["cert_path"]), str(cert["key_path"])} {
			if p != "" {
				_ = os.Remove(HostFilePath(p))
			}
		}
		data["certs"] = kept
		if err := WriteJSONFile(DataPath("ssl.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	registerSSLCenterRoutes(a)
}

// --- 伪静态 ---

func registerRewriteRoutes(a *App) {
	a.Get("/api/rewrite/templates", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		items := []map[string]any{}
		for id, t := range rewriteTemplates {
			items = append(items, map[string]any{
				"id": id, "name": t["name"], "desc": t["desc"],
				"content": t["content"], "nginx": t["content"], "apache": t["content"],
			})
		}
		sort.Slice(items, func(i, j int) bool { return str(items[i]["name"]) < str(items[j]["name"]) })
		return WriteJSON(w, 200, map[string]any{"templates": items})
	})
	a.Get("/api/rewrite/sites", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		sites := []map[string]any{}
		for _, s := range loadSites() {
			sites = append(sites, map[string]any{
				"id": str(s["id"]), "name": str(s["name"]), "type": str(s["type"]),
				"enabled": siteBool(s, "enabled"), "rewrite": str(s["rewrite"]),
			})
		}
		return WriteJSON(w, 200, map[string]any{"sites": sites})
	})
	a.Post("/api/rewrite/apply", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			SiteID     string `json:"site_id"`
			TemplateID string `json:"template_id"`
			RewriteID  string `json:"rewrite_id"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		templateID := strings.TrimSpace(req.TemplateID)
		if templateID == "" {
			templateID = strings.TrimSpace(req.RewriteID)
		}
		if _, ok := rewriteTemplates[templateID]; !ok {
			return NewHTTPError(400, "伪静态模板不存在")
		}
		if strings.TrimSpace(req.SiteID) == "" {
			return NewHTTPError(400, "请选择站点")
		}
		sites := loadSites()
		var site map[string]any
		for _, s := range sites {
			if str(s["id"]) == req.SiteID {
				site = s
				break
			}
		}
		if site == nil {
			return NewHTTPError(404, "Site not found")
		}
		siteType := siteStr(site, "type")
		if siteType != siteTypeStatic && siteType != siteTypeSubsite {
			return NewHTTPError(400, "仅静态网址与子网站支持伪静态规则")
		}
		site["rewrite"] = templateID
		if siteBool(site, "enabled") {
			if err := applySiteConfig(site, true); err != nil {
				return err
			}
			if err := reloadIfNginxStrict(); err != nil {
				return NewHTTPError(500, "Web 服务器配置校验失败："+err.Error())
			}
		}
		if err := saveSites(sites); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "site_id": req.SiteID, "template_id": templateID, "engine": webServerType(),
		})
	})
	a.Post("/api/rewrite/clear", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			SiteID string `json:"site_id"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		sites := loadSites()
		for _, s := range sites {
			if str(s["id"]) == req.SiteID {
				delete(s, "rewrite")
				if siteBool(s, "enabled") {
					if err := applySiteConfig(s, true); err != nil {
						return err
					}
					if err := reloadIfNginxStrict(); err != nil {
						return NewHTTPError(500, "Web 服务器配置校验失败："+err.Error())
					}
				}
			}
		}
		if err := saveSites(sites); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "site_id": req.SiteID})
	})
}

// --- 站点增强 ---

// loadSiteOptsExternal 读取外部真实站点的增强配置（site_id -> opts）。
// 与 Python 一致：外部站点不在 sites.json，增强配置单独持久化。
func loadSiteOptsExternal() map[string]map[string]any {
	out := map[string]map[string]any{}
	var raw map[string]any
	_ = ReadJSON(DataPath("sitesopts_external.json"), &raw)
	for k, v := range raw {
		if m, ok := v.(map[string]any); ok {
			out[k] = m
		}
	}
	return out
}

func saveSiteOptsExternal(data map[string]map[string]any) error {
	return WriteJSONFile(DataPath("sitesopts_external.json"), data)
}

// findAnySite 在自建站点与真实外部站点中按 id 反查，并标记是否外部站点。
func findAnySite(id string) (map[string]any, bool) {
	for _, s := range loadSites() {
		if siteStr(s, "id") == id {
			return s, false
		}
	}
	if ext := findExternalSite(id); ext != nil {
		return ext, true
	}
	return nil, false
}

// writeExternalSiteConfig 把生成的 nginx 配置写回外部站点真实 conf 文件。
func writeExternalSiteConfig(site map[string]any) error {
	confPath := siteStr(site, "conf_path")
	if confPath == "" {
		return nil
	}
	root := ""
	if siteBool(site, "maintenance") {
		root = maintenanceRoot(site)
	}
	if err := writeHostFile(confPath, nginxSiteConfig(site, root)); err != nil {
		return err
	}
	if err := reloadIfNginxStrict(); err != nil {
		return NewHTTPError(500, "Web 服务器配置校验失败："+err.Error())
	}
	return nil
}

func registerSiteOptsRoutes(a *App) {
	a.Get("/api/sitesopts/sites", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		extOpts := loadSiteOptsExternal()
		items := []map[string]any{}
		for _, s := range mergedSites() {
			id := str(s["id"])
			var hotlink map[string]any
			var gzipEnabled bool
			var cacheSeconds int
			if boolOf(s["external"]) {
				o := extOpts[id]
				hotlink = mapOf(o["hotlink"])
				gzipEnabled = boolOf(mapOf(o["gzip"])["enabled"])
				cacheSeconds = intOf(o["cache_expire"])
			} else {
				hotlink = mapOf(s["hotlink"])
				gzipEnabled = boolOf(mapOf(s["gzip"])["enabled"])
				cacheSeconds = intOf(s["cache_expire"])
			}
			items = append(items, map[string]any{
				"id": id, "name": str(s["name"]), "type": str(s["type"]),
				"external":                    boolOf(s["external"]),
				"enabled":                     boolOf(s["enabled"]),
				"hotlink_enabled":             boolOf(hotlink["enabled"]),
				"hotlink_allowed":             toStringSlice(hotlink["allowed"]),
				"hotlink_allow_empty_referer": boolOfDefault(hotlink["allow_empty_referer"], true),
				"gzip_enabled":                gzipEnabled,
				"cache_expire":                cacheSeconds,
			})
		}
		return WriteJSON(w, 200, map[string]any{"sites": items})
	})
	a.Post("/api/sitesopts/apply", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			SiteID         string   `json:"site_id"`
			Hotlink        bool     `json:"hotlink_enabled"`
			HotlinkAllowed []string `json:"hotlink_allowed"`
			AllowEmpty     *bool    `json:"hotlink_allow_empty_referer"`
			Gzip           bool     `json:"gzip_enabled"`
			CacheExpire    int      `json:"cache_expire"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.SiteID) == "" {
			return NewHTTPError(400, "请选择站点")
		}
		site, external := findAnySite(req.SiteID)
		if site == nil {
			return NewHTTPError(404, "站点不存在")
		}
		siteType := siteStr(site, "type")
		if siteType != siteTypeStatic && siteType != siteTypeSubsite {
			return NewHTTPError(400, "仅静态网址与子网站支持防盗链/缓存配置")
		}
		allowed := []string{}
		seen := map[string]bool{}
		for _, d := range req.HotlinkAllowed {
			if clean, ok := sanitizeOptsDomain(d); ok && !seen[clean] {
				seen[clean] = true
				allowed = append(allowed, clean)
			}
		}
		if len(allowed) > 32 {
			return NewHTTPError(400, "允许来源域名过多（最多 32 个）")
		}
		cache := req.CacheExpire
		if cache < 0 {
			return NewHTTPError(400, "缓存时长不能为负数")
		}
		if cache > optsMaxCacheSeconds {
			cache = optsMaxCacheSeconds
		}
		allowEmpty := true
		if req.AllowEmpty != nil {
			allowEmpty = *req.AllowEmpty
		}
		opts := map[string]any{
			"hotlink": map[string]any{
				"enabled": req.Hotlink, "allowed": allowed, "allow_empty_referer": allowEmpty,
			},
			"gzip":         map[string]any{"enabled": req.Gzip},
			"cache_expire": cache,
		}
		if external {
			ext := loadSiteOptsExternal()
			ext[req.SiteID] = opts
			if err := saveSiteOptsExternal(ext); err != nil {
				return err
			}
			site["hotlink"] = opts["hotlink"]
			site["gzip"] = opts["gzip"]
			site["cache_expire"] = cache
			if siteBool(site, "enabled") {
				if err := writeExternalSiteConfig(site); err != nil {
					return err
				}
			}
			return WriteJSON(w, 200, map[string]any{"ok": true, "site_id": req.SiteID, "engine": webServerType()})
		}
		sites := loadSites()
		// 必须复用刚写入的条目生成 Nginx 配置：site 是上面 findAnySite 读出的旧副本，
		// 用它 apply 会把修改前的 hotlink/gzip/cache 重新写回配置，接口虽返回成功但改动不生效。
		updated := site
		for _, s := range sites {
			if siteStr(s, "id") == req.SiteID {
				s["hotlink"] = opts["hotlink"]
				s["gzip"] = opts["gzip"]
				s["cache_expire"] = cache
				updated = s
			}
		}
		if err := saveSites(sites); err != nil {
			return err
		}
		ws := webServerType()
		if siteBool(updated, "enabled") && (ws == "nginx" || ws == "openresty") {
			if err := applySiteConfig(updated, true); err != nil {
				return err
			}
			if err := reloadIfNginxStrict(); err != nil {
				return NewHTTPError(500, "Web 服务器配置校验失败："+err.Error())
			}
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "site_id": req.SiteID, "engine": ws})
	})
	a.Post("/api/sitesopts/clear", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			SiteID string `json:"site_id"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.SiteID) == "" {
			return NewHTTPError(400, "请选择站点")
		}
		site, external := findAnySite(req.SiteID)
		if site == nil {
			return NewHTTPError(404, "站点不存在")
		}
		if external {
			ext := loadSiteOptsExternal()
			delete(ext, req.SiteID)
			if err := saveSiteOptsExternal(ext); err != nil {
				return err
			}
			delete(site, "hotlink")
			delete(site, "gzip")
			delete(site, "cache_expire")
			if siteBool(site, "enabled") {
				if err := writeExternalSiteConfig(site); err != nil {
					return err
				}
			}
			return WriteJSON(w, 200, map[string]any{"ok": true, "site_id": req.SiteID})
		}
		sites := loadSites()
		// 同 apply：必须用删除后的条目重建配置，不能拿旧副本把已清理的选项写回去。
		updated := site
		for _, s := range sites {
			if siteStr(s, "id") == req.SiteID {
				delete(s, "hotlink")
				delete(s, "gzip")
				delete(s, "cache_expire")
				updated = s
			}
		}
		if err := saveSites(sites); err != nil {
			return err
		}
		ws := webServerType()
		if siteBool(updated, "enabled") && (ws == "nginx" || ws == "openresty") {
			if err := applySiteConfig(updated, true); err != nil {
				return err
			}
			if err := reloadIfNginxStrict(); err != nil {
				return NewHTTPError(500, "Web 服务器配置校验失败："+err.Error())
			}
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "site_id": req.SiteID})
	})
}

// registerSiteExtraRoutes 注册网站扩展模块（SSL/伪静态/站点增强/PHP/统计/WAF）。
func registerSiteExtraRoutes(a *App) {
	registerSSLRoutes(a)
	registerRewriteRoutes(a)
	registerSiteOptsRoutes(a)
	registerPHPVersionRoutes(a)
	registerWebStatsRoutes(a)
	registerWAFRoutes(a)
}

// --- PHP 版本 ---

// 系统 PHP 可执行文件探测目录（宿主机视角，与 Python 旧版保持一致）。
var (
	phpBinDirs    = []string{"/usr/bin", "/usr/local/bin"}
	phpFPMBinDirs = []string{"/usr/sbin", "/usr/local/sbin", "/usr/bin"}
	phpBinNameRe  = regexp.MustCompile(`^php(\d+(?:\.\d+){0,2})$`)
	phpFPMNameRe  = regexp.MustCompile(`^php-fpm(\d+(?:\.\d+){0,2})$`)
	phpVersionOut = regexp.MustCompile(`PHP\s+v?(\d+(?:\.\d+){0,2})`)
)

// normalizePHPVersion 把版本号归一化为 major.minor（如 8.2.10 -> 8.2），
// 并再次按白名单校验，避免异常文件名进入 nginx fastcgi_pass 拼接。
func normalizePHPVersion(v string) string {
	v = strings.TrimSpace(v)
	if !phpVersionRe.MatchString(v) {
		return ""
	}
	parts := strings.Split(v, ".")
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return v
}

func phpVersionFromOutput(stdout string) string {
	m := phpVersionOut.FindStringSubmatch(stdout)
	if len(m) < 2 {
		return ""
	}
	return normalizePHPVersion(m[1])
}

// hostExecutable 判断宿主机视角路径是否为可执行普通文件。
func hostExecutable(viewPath string) bool {
	if remoteActive() {
		return HostCmd(5*time.Second, "test", "-x", viewPath).Code == 0
	}
	st, err := os.Stat(HostPath(viewPath))
	return err == nil && !st.IsDir() && st.Mode()&0111 != 0
}

func detectPHPVersions() []map[string]any {
	if windowsTarget() && !remoteActive() {
		if p, err := exec.LookPath("php"); err == nil {
			res := HostCmd(8*time.Second, p, "-v")
			if v := phpVersionFromOutput(res.Stdout); v != "" {
				return []map[string]any{{"version": v, "sapi": "cli", "path": p, "fpm_sock": ""}}
			}
		}
		return []map[string]any{}
	}
	type phpEntry struct{ version, sapi, path string }
	found := []phpEntry{}
	seen := map[string]bool{}
	// 1) 扫描 CLI：php<版本>（版本号从文件名解析）与不带版本号的 php（执行 -v 推断）。
	for _, dir := range phpBinDirs {
		entries, err := HostListDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir {
				continue
			}
			name := e.Name
			m := phpBinNameRe.FindStringSubmatch(name)
			if m == nil && name != "php" {
				continue
			}
			hostPath := dir + "/" + name
			if !hostExecutable(hostPath) {
				continue
			}
			ver := ""
			if m != nil {
				ver = normalizePHPVersion(m[1])
			} else {
				// 版本号从 -v 输出解析；容器部署下必须传宿主机视角路径给 HostCmd（chroot 后可见）。
				if res := HostCmd(5*time.Second, hostPath, "-v"); res.Code == 0 {
					ver = phpVersionFromOutput(res.Stdout)
				}
			}
			if ver == "" || seen[ver] {
				continue
			}
			seen[ver] = true
			found = append(found, phpEntry{ver, "cli", hostPath})
		}
	}
	// 2) 扫描 php-fpm：只有 fpm 没有 cli 的版本同样要展示出来。
	for _, dir := range phpFPMBinDirs {
		entries, err := HostListDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir {
				continue
			}
			name := e.Name
			m := phpFPMNameRe.FindStringSubmatch(name)
			if m == nil && name != "php-fpm" {
				continue
			}
			hostPath := dir + "/" + name
			if !hostExecutable(hostPath) {
				continue
			}
			ver := ""
			if m != nil {
				ver = normalizePHPVersion(m[1])
			} else {
				if res := HostCmd(5*time.Second, hostPath, "-v"); res.Code == 0 {
					ver = phpVersionFromOutput(res.Stdout)
				}
			}
			if ver == "" || seen[ver] {
				continue
			}
			seen[ver] = true
			found = append(found, phpEntry{ver, "fpm", hostPath})
		}
	}
	out := make([]map[string]any, 0, len(found))
	for _, f := range found {
		out = append(out, map[string]any{
			"version": f.version, "sapi": f.sapi, "path": f.path,
			"fpm_sock": "/run/php/php" + f.version + "-fpm.sock",
		})
	}
	sort.Slice(out, func(i, j int) bool { return str(out[i]["version"]) < str(out[j]["version"]) })
	return out
}

func registerPHPVersionRoutes(a *App) {
	a.Get("/api/phpversions/list", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		versions := detectPHPVersions()
		reason := ""
		if len(versions) == 0 {
			reason = "未检测到已安装的系统 PHP 版本"
		}
		return WriteJSON(w, 200, map[string]any{
			"available": len(versions) > 0, "php_versions": versions, "reason": reason,
		})
	})
	a.Get("/api/phpversions/status", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		versions := detectPHPVersions()
		reason := ""
		if len(versions) == 0 {
			reason = "未检测到已安装的系统 PHP 版本"
		}
		return WriteJSON(w, 200, map[string]any{
			"available": len(versions) > 0, "php_versions": versions, "reason": reason,
		})
	})
	a.Get("/api/phpversions/sites", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		items := []map[string]any{}
		for _, s := range loadSites() {
			items = append(items, map[string]any{
				"id": str(s["id"]), "name": str(s["name"]), "type": str(s["type"]),
				"enabled": boolOf(s["enabled"]), "php_version": str(s["php_version"]),
			})
		}
		return WriteJSON(w, 200, map[string]any{"sites": items})
	})
	a.Post("/api/phpversions/site/{site_id}/set-php", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		var req struct {
			Version string `json:"version"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		ver := strings.TrimSpace(req.Version)
		// 版本号会原样拼进 nginx 的 fastcgi_pass 路径，必须限定字符集。
		if ver != "" && !phpVersionRe.MatchString(ver) {
			return NewHTTPError(400, "PHP 版本格式非法（示例：8.2）")
		}
		if ver != "" {
			// fastcgi_pass 使用的是 major.minor 级别的 socket（php8.2-fpm.sock），
			// 传入 8.2.1 这类完整版本号时归一化，避免生成不存在的 socket 路径。
			ver = normalizePHPVersion(ver)
		}
		sites := loadSites()
		var site map[string]any
		for _, s := range sites {
			if str(s["id"]) == id {
				site = s
				break
			}
		}
		if site == nil {
			return NewHTTPError(404, "站点不存在")
		}
		if st := str(site["type"]); st != siteTypeStatic && st != siteTypeSubsite {
			return NewHTTPError(400, "仅静态网址 / 子网站类型支持绑定系统 PHP 版本")
		}
		site["php_version"] = ver
		if siteBool(site, "enabled") {
			if err := applySiteConfig(site, true); err != nil {
				return err
			}
			if err := reloadIfNginxStrict(); err != nil {
				return NewHTTPError(500, "Web 服务器配置校验失败："+err.Error())
			}
		}
		if err := saveSites(sites); err != nil {
			return err
		}
		return WriteJSON(w, 200, site)
	})
}

// --- 访问统计 ---

var accessLogCandidates = []string{
	"/var/log/nginx/access.log",
	"/var/log/nginx/openresty/access.log",
	"/usr/local/openresty/nginx/logs/access.log",
	"/usr/local/nginx/logs/access.log",
	"/var/log/httpd/access_log",
}

var combinedLogRe = regexp.MustCompile(`^(\S+)\s+-\s+(\S+)\s+\[([^\]]+)\]\s+"([^"]*)"\s+(\d{3})\s+(\d+)\s+"([^"]*)"\s+"([^"]*)"`)

func discoverAccessLogs() []string {
	found := []string{}
	for _, p := range accessLogCandidates {
		if Exists(HostPath(p)) {
			found = append(found, p)
		}
	}
	// 外部面板兼容布局：容器化 OpenResty 全局日志、站点级日志与聚合日志目录。
	globs := []string{
		"/opt/*/apps/openresty/openresty/log/access.log",
		"/opt/*/www/sites/*/log/access.log",
		"/opt/*/wwwlogs/*.log",
	}
	for _, g := range globs {
		matches, _ := filepath.Glob(HostPath(g))
		for _, m := range matches {
			found = append(found, UnhostPath(m))
		}
	}
	return found
}

func registerWebStatsRoutes(a *App) {
	registerWebStatsEnhancedRoutes(a)
	a.Get("/api/webstats/logs", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{"logs": discoverAccessLogs()})
	})
	a.Get("/api/webstats/analyze", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		path := r.URL.Query().Get("log_path")
		days := QueryInt(r, "days", 7)
		domain := r.URL.Query().Get("domain")
		if days < 1 || days > 365 {
			days = 7
		}
		if path == "" {
			// 指定域名且存在外部面板站点级日志时优先使用它（日志已限定该域名，
			// 置空 domain 避免再按 host 过滤把无 vhost 字段的行全部排空）。
			if d := sanitizeWebDomain(domain); d != "" {
				for _, g := range []string{"/opt/*/www/sites/" + d + "/log/access.log"} {
					if matches, _ := filepath.Glob(HostPath(g)); len(matches) > 0 {
						path = UnhostPath(matches[0])
						domain = ""
						break
					}
				}
			}
		}
		if path == "" {
			found := discoverAccessLogs()
			if len(found) == 0 {
				return NewHTTPError(400, "未在常见路径找到 nginx 访问日志，请手动指定日志路径")
			}
			path = found[0]
		}
		if strings.Contains(path, "..") || strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") {
			return NewHTTPError(400, "非法日志路径")
		}
		real := HostPath(path)
		st, err := os.Stat(real)
		if err != nil || st.IsDir() {
			return NewHTTPError(400, "日志文件不存在: "+path)
		}
		if forbiddenDataPath(path) {
			return NewHTTPError(403, "无权访问面板数据目录")
		}
		const maxLogBytes = int64(200 * 1024 * 1024)
		text := readTailText(real, maxLogBytes)
		truncated := st.Size() > maxLogBytes
		// 多天统计时合并轮转日志 access.log.1，避免跨天数据只覆盖当天。
		if days > 1 {
			rotated := filepath.Join(filepath.Dir(real), "access.log.1")
			if rst, rerr := os.Stat(rotated); rerr == nil && !rst.IsDir() {
				text = readTailText(rotated, maxLogBytes) + text
				if rst.Size() > maxLogBytes {
					truncated = true
				}
			}
		}
		result := aggregateAccessLog(text, days, domain)
		result["file"] = path
		result["days"] = days
		result["domain"] = domain
		result["lines"] = strings.Count(text, "\n")
		result["truncated"] = truncated
		return WriteJSON(w, 200, result)
	})
}

func parseNginxTime(value string) time.Time {
	layouts := []string{"02/Jan/2006:15:04:05 -0700", "02/Jan/2006:15:04:05"}
	for _, l := range layouts {
		if t, err := time.Parse(l, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

func aggregateAccessLog(text string, days int, domain string) map[string]any {
	cut := time.Now().AddDate(0, 0, -days)
	pv, pagePV, bots := 0, 0, 0
	ipSet, uaSet := map[string]bool{}, map[string]bool{}
	dailyPV := map[string]int{}
	dailyIP := map[string]map[string]bool{}
	status := map[string]int{}
	pages, ips, referers := map[string]int{}, map[string]int{}, map[string]int{}
	staticRe := regexp.MustCompile(`(?i)\.(css|js|png|jpe?g|gif|webp|svg|ico|woff2?|ttf|eot|map)(\?.*)?$`)
	botRe := regexp.MustCompile(`(?i)bot|spider|crawl|slurp|scan|curl|wget|python-requests|Go-http|postman`)
	for _, line := range strings.Split(text, "\n") {
		entry, ok := parseAccessLine(line)
		if !ok {
			continue
		}
		ip, tstr, request, code, referer, ua := entry.IP, entry.Time, entry.Method+" "+entry.Path, itoa(entry.Status), entry.Referer, entry.UA
		tm := parseNginxTime(tstr)
		if tm.IsZero() || tm.Before(cut) {
			continue
		}
		if domain != "" && !webDomainMatches(entry.Host, domain) {
			continue
		}
		reqPath := entry.Path
		if reqPath == "" {
			reqPath = request
		}
		pv++
		ipSet[ip] = true
		uaSet[ua] = true
		if botRe.MatchString(ua) {
			bots++
		}
		status[code]++
		day := tm.Format("2006-01-02")
		dailyPV[day]++
		if dailyIP[day] == nil {
			dailyIP[day] = map[string]bool{}
		}
		dailyIP[day][ip] = true
		if !staticRe.MatchString(reqPath) {
			pagePV++
			clean := strings.Split(reqPath, "?")[0]
			if len(clean) > 200 {
				clean = truncateStr(clean, 200)
			}
			pages[clean]++
		}
		ips[ip]++
		if referer != "" && referer != "-" && !strings.HasPrefix(referer, "/") {
			host := referer
			if idx := strings.Index(referer, "://"); idx >= 0 {
				host = referer[idx+3:]
			}
			if idx := strings.IndexAny(host, "/?#"); idx >= 0 {
				host = host[:idx]
			}
			if host != "" {
				referers[host]++
			}
		}
	}
	daily := []map[string]any{}
	keys := []string{}
	for k := range dailyPV {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		daily = append(daily, map[string]any{"date": k, "pv": dailyPV[k], "uv": len(dailyIP[k])})
	}
	statusOut := map[string]int{}
	for k, v := range status {
		statusOut[k] = v
	}
	type kv struct {
		K string
		V int
	}
	topList := func(m map[string]int, limit int) []kv {
		list := []kv{}
		for k, v := range m {
			list = append(list, kv{k, v})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].V > list[j].V })
		if len(list) > limit {
			list = list[:limit]
		}
		return list
	}
	topPages := []map[string]any{}
	for _, p := range topList(pages, 20) {
		topPages = append(topPages, map[string]any{"path": p.K, "count": p.V})
	}
	topIPs := []map[string]any{}
	for _, p := range topList(ips, 20) {
		topIPs = append(topIPs, map[string]any{"ip": p.K, "count": p.V})
	}
	topRefs := []map[string]any{}
	for _, p := range topList(referers, 20) {
		topRefs = append(topRefs, map[string]any{"host": p.K, "count": p.V})
	}
	return map[string]any{
		"pv": pv, "page_pv": pagePV, "uv": len(uaSet), "ip_count": len(ipSet),
		"bots": bots, "daily": daily, "status": statusOut,
		"top_pages": topPages, "top_ips": topIPs, "referers": topRefs,
	}
}

// --- WAF ---

func wafDefaultConfig(site string) map[string]any {
	return map[string]any{
		"site": site, "enabled": false,
		"frequency": map[string]any{
			"access":   map[string]any{"mode": "url", "period": 60, "count": 100, "ban": 600},
			"attack":   map[string]any{"mode": "url", "period": 60, "count": 30, "ban": 600},
			"notfound": map[string]any{"mode": "url", "period": 60, "count": 10, "ban": 600},
		},
		"defense": map[string]any{
			"sql": true, "webshell": true, "directory": true, "xss": true,
			"param": true, "ua": true, "header": true, "cookie": true, "http": true, "url": true,
		},
		"custom": map[string]any{"upload_limit_mb": 20, "cdn": false},
		"other":  map[string]any{"malicious_ip_groups": []any{}, "spider_pool": true},
		"blackwhite": map[string]any{
			"ip_whitelist": []any{}, "ip_blacklist": []any{}, "url_whitelist": []any{},
			"url_blacklist": []any{}, "ua_whitelist": []any{}, "ua_blacklist": []any{}, "ip_groups": []any{},
		},
		"geo":          map[string]any{"enabled": false, "action": "block", "countries": []any{}},
		"acl":          []any{},
		"waiting_hall": map[string]any{"enabled": false, "url": "/waf_challenge"},
		"updated_at":   time.Now().Format("2006-01-02T15:04:05"),
	}
}

func loadWAF() map[string]any {
	data := map[string]any{"enabled": false, "sites": []any{}}
	_ = ReadJSON(DataPath("waf.json"), &data)
	if data == nil {
		return map[string]any{"enabled": false, "sites": []any{}}
	}
	return data
}

func saveWAF(data map[string]any) error {
	CaptureSnapshot("waf", "waf", DataPath("waf.json"))
	return WriteJSONFile(DataPath("waf.json"), data)
}

// wafSiteActive 判断某个站点的 WAF 是否生效（全局开关 + 站点开关）。
func wafSiteActive(siteID string) bool {
	data := loadWAF()
	if !boolOf(data["enabled"]) {
		return false
	}
	if arr, ok := data["sites"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok && str(m["site"]) == siteID {
				return boolOf(m["enabled"])
			}
		}
	}
	return false
}

func nginxHasGeoIP() bool {
	if webServerAvailable(webServerBinary()) == false {
		return false
	}
	res := HostCmd(10*time.Second, webServerBinary(), "-V")
	return strings.Contains(res.Stdout+res.Stderr, "geoip2")
}

func wafSafePattern(s string) string {
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "}", "")
	s = strings.ReplaceAll(s, "{", "")
	if len(s) > 200 {
		s = truncateStr(s, 200)
	}
	return s
}

func wafStringList(v any) []string {
	out := []string{}
	for _, item := range toStringSlice(v) {
		if s := strings.TrimSpace(item); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// wafRatePerMinute 把「period 秒内 count 次」换算成 nginx 支持的限流速率。
// limit_req_zone 的 rate 只接受整数 r/s 与 r/m，直接拼 "100r/60s" 会生成非法配置
// （nginx -t 报 invalid rate），这里统一换算为每分钟速率并向上取整。
func wafRatePerMinute(count, period int) int {
	if count <= 0 {
		return 0
	}
	if period <= 0 {
		period = 60
	}
	// 用 int64 计算防止 count*60 溢出；上限避免生成 nginx 无法解析的超大数字。
	rpm := (int64(count)*60 + int64(period) - 1) / int64(period)
	if rpm < 1 {
		rpm = 1
	}
	if rpm > 1000000000 {
		rpm = 1000000000
	}
	return int(rpm)
}

// wafZonesConfig 生成 http 上下文的 map/limit_req_zone 定义（所有启用站点汇总）。
// wafNginxID 把站点 ID 转换为合法的 nginx 变量/zone 名称片段：
// nginx 变量名只允许字母/数字/下划线，站点 ID 中的 "-" 等字符必须替换，
// 同时附加哈希后缀避免不同站点替换后撞名。
func wafNginxID(id string) string {
	var b strings.Builder
	changed := false
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
			changed = true
		}
	}
	if !changed && b.Len() > 0 {
		return b.String()
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return b.String() + "_" + strconv.FormatUint(uint64(h.Sum32()), 16)
}

func wafZonesConfig(data map[string]any) string {
	lines := []string{"# Managed by Graw WAF - zones (http context)", ""}
	if arr, ok := data["sites"].([]any); ok {
		for _, item := range arr {
			m, ok := item.(map[string]any)
			if !ok || !boolOf(m["enabled"]) {
				continue
			}
			id := str(m["site"])
			if !siteIDRe.MatchString(id) {
				continue
			}
			nid := wafNginxID(id)
			bw := mapOf(m["blackwhite"])
			lines = append(lines, "map $remote_addr $graw_waf_bl_"+nid+" {", "    default 0;")
			for _, ip := range wafStringList(bw["ip_blacklist"]) {
				if validateIPValue(ip) == nil {
					lines = append(lines, "    "+ip+" 1;")
				}
			}
			lines = append(lines, "}")
			lines = append(lines, "map $remote_addr $graw_waf_wl_"+nid+" {", "    default 0;")
			for _, ip := range wafStringList(bw["ip_whitelist"]) {
				if validateIPValue(ip) == nil {
					lines = append(lines, "    "+ip+" 1;")
				}
			}
			lines = append(lines, "}")
			freq := mapOf(mapOf(m["frequency"])["access"])
			// 与 wafNginxConfig 的 limit_req 判定保持一致：只要 count>0 就定义 zone，
			// period 缺失时按 60 秒换算，避免站点片段引用未定义 zone 导致 nginx 校验失败。
			if rate := wafRatePerMinute(intOf(freq["count"]), intOf(freq["period"])); rate > 0 {
				lines = append(lines, "limit_req_zone $binary_remote_addr zone=graw_waf_req_"+nid+
					":10m rate="+itoa(rate)+"r/m;")
			}
			lines = append(lines, "")
		}
	}
	return strings.Join(lines, "\n")
}

// wafNginxConfig 生成站点级 WAF include 片段（IP/URL/UA 黑白名单、频率限制、Geo、上传限制）。
func wafNginxConfig(cfg map[string]any) string {
	id := str(cfg["site"])
	if !siteIDRe.MatchString(id) {
		return "# invalid site id\n"
	}
	nid := wafNginxID(id)
	lines := []string{"# Managed by Graw WAF - site " + id, "set $graw_waf_deny 0;", ""}
	bw := mapOf(cfg["blackwhite"])
	for _, ip := range wafStringList(bw["ip_blacklist"]) {
		if validateIPValue(ip) == nil {
			lines = append(lines, "deny "+ip+";")
		}
	}
	for _, ip := range wafStringList(bw["ip_whitelist"]) {
		if validateIPValue(ip) == nil {
			lines = append(lines, "allow "+ip+";")
		}
	}
	lines = append(lines, "if ($graw_waf_bl_"+nid+" = 1) { set $graw_waf_deny 1; }")
	lines = append(lines, "if ($graw_waf_wl_"+nid+" = 1) { set $graw_waf_deny 0; }")
	for _, p := range wafStringList(bw["url_blacklist"]) {
		if pat := wafSafePattern(p); pat != "" {
			lines = append(lines, "if ($request_uri ~* \""+pat+"\") { set $graw_waf_deny 1; }")
		}
	}
	for _, p := range wafStringList(bw["ua_blacklist"]) {
		if pat := wafSafePattern(p); pat != "" {
			lines = append(lines, "if ($http_user_agent ~* \""+pat+"\") { set $graw_waf_deny 1; }")
		}
	}
	// 基础攻击特征（SQL 注入 / 路径穿越 / XSS / 命令注入）。
	lines = append(lines,
		"if ($query_string ~* \"(union[[:space:]]+select|select[[:space:]]+.*[[:space:]]+from|sleep\\\\([0-9]+\\\\)|benchmark\\\\(|information_schema)\") { set $graw_waf_deny 1; }",
		"if ($request_uri ~* \"(\\\\.\\\\./|/etc/passwd|/proc/self|%00|\\\\.git/)\") { set $graw_waf_deny 1; }",
		"if ($query_string ~* \"(\\\\.\\\\./|<script|javascript:|onerror[[:space:]]*=)\") { set $graw_waf_deny 1; }",
		"if ($request_uri ~* \"(;|\\\\||`|\\\\$\\\\(|wget[[:space:]]|curl[[:space:]])\") { set $graw_waf_deny 1; }",
	)
	for _, p := range wafStringList(bw["url_whitelist"]) {
		if pat := wafSafePattern(p); pat != "" {
			lines = append(lines, "if ($request_uri ~* \""+pat+"\") { set $graw_waf_deny 0; }")
		}
	}
	for _, p := range wafStringList(bw["ua_whitelist"]) {
		if pat := wafSafePattern(p); pat != "" {
			lines = append(lines, "if ($http_user_agent ~* \""+pat+"\") { set $graw_waf_deny 0; }")
		}
	}
	lines = append(lines, "if ($graw_waf_deny = 1) { return 403; }")
	if geo := mapOf(cfg["geo"]); boolOf(geo["enabled"]) && nginxHasGeoIP() {
		countries := wafStringList(geo["countries"])
		if len(countries) > 0 {
			action := "return 403"
			if str(geo["action"]) == "challenge" {
				action = "return 302 /waf_challenge"
			}
			lines = append(lines, "if ($geoip2_country_code ~* \"^("+
				wafSafePattern(strings.Join(countries, "|"))+")$\") { "+action+"; }")
		}
	}
	if freq := mapOf(mapOf(cfg["frequency"])["access"]); intOf(freq["count"]) > 0 {
		burst := intOf(freq["count"])
		lines = append(lines, "limit_req zone=graw_waf_req_"+nid+" burst="+itoa(burst)+" nodelay;")
		lines = append(lines, "limit_req_status 429;")
	}
	if uploadMB := intOf(mapOf(cfg["custom"])["upload_limit_mb"]); uploadMB > 0 {
		lines = append(lines, "client_max_body_size "+itoa(uploadMB)+"m;")
	}
	if hall := mapOf(cfg["waiting_hall"]); boolOf(hall["enabled"]) {
		urlVal := defaultString(str(hall["url"]), "/waf_challenge")
		lines = append(lines, "error_page 429 = @graw_waf_waiting;",
			"location @graw_waf_waiting { return 302 "+wafSafePattern(urlVal)+"; }")
	}
	return strings.Join(lines, "\n") + "\n"
}

// ensureWAFInclude 把 zones 文件 include 到 nginx.conf 的 http 块中。
func ensureWAFInclude() {
	confPath := HostPath(webServerBaseDir() + "/nginx.conf")
	content, err := os.ReadFile(confPath)
	if err != nil {
		return
	}
	include := "include " + webServerBaseDir() + "/waf/zones.conf;"
	lines := strings.Split(string(content), "\n")
	// zones.conf 含 map / limit_req_zone，只能出现在 http 上下文。不能用
	// 「http { 之后第一个 }」定位：http 块内通常已有 server/map 嵌套块，
	// 会把 include 插进子块，导致 map 指令非法、nginx -t 失败。
	httpLine := -1
	for i, ln := range lines {
		if strings.Contains(ln, "http {") || strings.Contains(ln, "http{") {
			httpLine = i
			break
		}
	}
	if httpLine < 0 {
		return
	}
	// 已正确紧跟 http 行：无需改写文件。
	if httpLine+1 < len(lines) && strings.TrimSpace(lines[httpLine+1]) == include {
		return
	}
	// 先剔除历史版本可能插到嵌套块里的 include 行，再统一插到 http 行之后。
	cleaned := make([]string, 0, len(lines)+1)
	for _, ln := range lines {
		if strings.TrimSpace(ln) == include {
			continue
		}
		cleaned = append(cleaned, ln)
	}
	for i, ln := range cleaned {
		if strings.Contains(ln, "http {") || strings.Contains(ln, "http{") {
			cleaned = append(cleaned[:i+1], append([]string{"    " + include}, cleaned[i+1:]...)...)
			break
		}
	}
	_ = os.WriteFile(confPath, []byte(strings.Join(cleaned, "\n")), 0o644)
}

// wafApplyAll 生成 zones 与各站点 WAF include，并重写站点配置以挂载/移除 include。
func wafApplyAll(data map[string]any) (int, int) {
	dir := webServerBaseDir() + "/waf"
	_ = os.MkdirAll(HostPath(dir), 0o755)
	zones := "# Managed by Graw WAF\n"
	if boolOf(data["enabled"]) {
		zones = wafZonesConfig(data)
		ensureWAFInclude()
	}
	_ = writeHostFile(dir+"/zones.conf", zones)
	written, skipped := 0, 0
	enabledIDs := map[string]bool{}
	if boolOf(data["enabled"]) {
		if arr, ok := data["sites"].([]any); ok {
			for _, item := range arr {
				m, ok := item.(map[string]any)
				if !ok || !boolOf(m["enabled"]) {
					continue
				}
				id := str(m["site"])
				if !siteIDRe.MatchString(id) {
					continue
				}
				if err := writeHostFile(dir+"/"+id+".conf", wafNginxConfig(m)); err != nil {
					skipped++
					continue
				}
				enabledIDs[id] = true
				written++
			}
		}
	}
	// 清理已停用的站点片段，避免 include 残留导致 nginx 报错。
	entries, _ := os.ReadDir(HostPath(dir))
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".conf") || name == "zones.conf" {
			continue
		}
		id := strings.TrimSuffix(name, ".conf")
		if !enabledIDs[id] {
			_ = os.Remove(HostPath(dir + "/" + name))
		}
	}
	for _, site := range loadSites() {
		if boolOf(site["enabled"]) {
			_ = applySiteConfig(site, true)
		}
	}
	reloadIfNginx()
	return written, skipped
}

// wafRewriteSite 重新生成某站点的 WAF 片段并刷新其 nginx 配置。
func wafRewriteSite(id string) {
	data := loadWAF()
	var cfg map[string]any
	if arr, ok := data["sites"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok && str(m["site"]) == id {
				cfg = m
			}
		}
	}
	dir := webServerBaseDir() + "/waf"
	_ = os.MkdirAll(HostPath(dir), 0o755)
	if cfg != nil && boolOf(data["enabled"]) && boolOf(cfg["enabled"]) && siteIDRe.MatchString(id) {
		_ = writeHostFile(dir+"/"+id+".conf", wafNginxConfig(cfg))
	} else {
		_ = os.Remove(HostPath(dir + "/" + id + ".conf"))
	}
	for _, site := range loadSites() {
		if str(site["id"]) == id && boolOf(site["enabled"]) {
			_ = applySiteConfig(site, true)
		}
	}
	reloadIfNginx()
}

func registerWAFRoutes(a *App) {
	a.Get("/api/waf/status", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadWAF()
		platform := "linux"
		if windowsTarget() {
			platform = "windows"
		}
		return WriteJSON(w, 200, map[string]any{
			"enabled": boolOf(data["enabled"]), "platform": platform,
			"nginx_available": webServerAvailable("nginx") || webServerAvailable("openresty"),
			"waf_dir":         webServerBaseDir() + "/waf",
		})
	})
	a.Post("/api/waf/toggle", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if req.Enabled == nil {
			return NewHTTPError(400, "缺少 enabled 参数")
		}
		enabled := *req.Enabled
		data := loadWAF()
		data["enabled"] = enabled
		if err := saveWAF(data); err != nil {
			return err
		}
		wafApplyAll(data)
		return WriteJSON(w, 200, map[string]any{"enabled": enabled})
	})
	a.Get("/api/waf/sites", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		cfgMap := map[string]map[string]any{}
		if arr, ok := loadWAF()["sites"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					cfgMap[str(m["site"])] = m
				}
			}
		}
		result := []map[string]any{}
		for _, s := range mergedSites() {
			name := str(s["id"])
			if !siteIDRe.MatchString(name) {
				continue
			}
			cfg, hasCfg := cfgMap[name]
			enabled := false
			if hasCfg {
				enabled = boolOf(cfg["enabled"])
			}
			result = append(result, map[string]any{
				"site": name, "enabled": enabled, "secured": hasCfg,
			})
		}
		return WriteJSON(w, 200, map[string]any{"sites": result, "global_enabled": boolOf(loadWAF()["enabled"])})
	})
	a.Get("/api/waf/site/{site_id}", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		if arr, ok := loadWAF()["sites"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok && str(m["site"]) == id {
					return WriteJSON(w, 200, m)
				}
			}
		}
		return WriteJSON(w, 200, wafDefaultConfig(id))
	})
	a.Put("/api/waf/site/{site_id}", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		var body map[string]any
		if err := DecodeJSON(r, &body); err != nil {
			return err
		}
		body["site"] = id
		body["updated_at"] = time.Now().Format("2006-01-02T15:04:05")
		data := loadWAF()
		arr := []map[string]any{}
		replaced := false
		if old, ok := data["sites"].([]any); ok {
			for _, item := range old {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if str(m["site"]) == id {
					arr = append(arr, body)
					replaced = true
				} else {
					arr = append(arr, m)
				}
			}
		}
		if !replaced {
			arr = append(arr, body)
		}
		data["sites"] = arr
		if err := saveWAF(data); err != nil {
			return err
		}
		wafApplyAll(data)
		writeRes := map[string]any{"written": false, "path": webServerBaseDir() + "/waf/" + id + ".conf", "nginx": webServerAvailable("nginx") || webServerAvailable("openresty")}
		if boolOf(data["enabled"]) && boolOf(body["enabled"]) && siteIDRe.MatchString(id) {
			if Exists(HostPath(str(writeRes["path"]))) {
				writeRes["written"] = true
			}
		}
		return WriteJSON(w, 200, map[string]any{"saved": true, "config": body, "write": writeRes})
	})
	a.Post("/api/waf/site/{site_id}/disable", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "site_id")
		data := loadWAF()
		if arr, ok := data["sites"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok && str(m["site"]) == id {
					m["enabled"] = false
				}
			}
		}
		_ = saveWAF(data)
		_ = os.Remove(HostPath(webServerBaseDir() + "/waf/" + id + ".conf"))
		wafRewriteSite(id)
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Get("/api/waf/preview", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		id := r.URL.Query().Get("site_id")
		cfg := wafDefaultConfig(id)
		if arr, ok := loadWAF()["sites"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok && str(m["site"]) == id {
					cfg = m
				}
			}
		}
		content := wafNginxConfig(cfg)
		return WriteJSON(w, 200, map[string]any{"site": id, "content": content})
	})
	a.Post("/api/waf/apply", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadWAF()
		if !boolOf(data["enabled"]) {
			wafApplyAll(data)
			return WriteJSON(w, 200, map[string]any{"ok": false, "message": "全局 WAF 未开启，已移除站点 WAF 引用"})
		}
		written, skipped := wafApplyAll(data)
		return WriteJSON(w, 200, map[string]any{"ok": true, "written": written, "skipped": skipped})
	})
	a.Post("/api/waf/logs/record", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		// 供 nginx / 外部脚本上报拦截记录（sites 模块管理员或插件令牌均可）。
		// 不能只要求「已登录」：普通用户与任意 scope 的 API Key 都能向日志表写入
		// 任意内容，既污染审计数据，也可用超大条目撑爆 data/waf_logs.json。
		authed := false
		if BearerToken(r) != "" {
			if u, err := Authenticate(r, true); err == nil && HasPerm(u, "sites") {
				authed = true
			}
		}
		if !authed {
			if _, err := pluginAuth(r); err == nil {
				authed = true
			}
		}
		if !authed {
			return NewHTTPError(401, "未认证")
		}
		var logs []map[string]any
		_ = ReadJSON(DataPath("waf_logs.json"), &logs)
		var entry map[string]any
		if err := DecodeJSON(r, &entry); err == nil {
			// 单条上限 8KB：日志表最多保留 2000 条，避免匿名/低权限入口写入
			// 16MB 的大对象把清单文件撑到数十 GB。
			if raw, merr := json.Marshal(entry); merr != nil {
				return NewHTTPError(400, "日志格式非法")
			} else if len(raw) > 8<<10 {
				return NewHTTPError(413, "单条日志不能超过 8KB")
			}
			entry["time"] = time.Now().Format("2006-01-02 15:04:05")
			logs = append([]map[string]any{entry}, logs...)
			if len(logs) > 2000 {
				logs = logs[:2000]
			}
			_ = WriteJSONFile(DataPath("waf_logs.json"), logs)
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "count": len(logs)})
	})
	a.Get("/api/waf/logs", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		var logs []map[string]any
		_ = ReadJSON(DataPath("waf_logs.json"), &logs)
		site := r.URL.Query().Get("site")
		action := r.URL.Query().Get("action")
		ip := r.URL.Query().Get("ip")
		limit := QueryInt(r, "limit", 200)
		out := []map[string]any{}
		for _, l := range logs {
			if site != "" && str(l["site"]) != site {
				continue
			}
			if action != "" && str(l["action"]) != action {
				continue
			}
			if ip != "" && str(l["ip"]) != ip {
				continue
			}
			out = append(out, l)
		}
		total := len(out)
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		return WriteJSON(w, 200, map[string]any{"logs": out, "total": total})
	})
	a.Post("/api/waf/logs/clear", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		_ = WriteJSONFile(DataPath("waf_logs.json"), []any{})
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Get("/api/waf/blockmap", perm("sites"), func(w http.ResponseWriter, r *http.Request) error {
		days := QueryInt(r, "days", 30)
		if days < 1 {
			days = 1
		}
		if days > 90 {
			days = 90
		}
		var logs []map[string]any
		_ = ReadJSON(DataPath("waf_logs.json"), &logs)
		since := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
		buckets := map[string]int{}
		for _, l := range logs {
			rawTime := strings.TrimSpace(str(l["time"]))
			if rawTime != "" {
				t, ok := certParseExpiry(rawTime)
				if !ok {
					if parsed, err := time.Parse(time.RFC3339, rawTime); err == nil {
						t, ok = parsed, true
					}
				}
				if ok && t.Before(since) {
					continue
				}
			}
			geo := strings.TrimSpace(str(l["geo"]))
			if geo == "" {
				geo = wafGeoOfIP(str(l["ip"]))
			}
			buckets[geo]++
		}
		data := []map[string]any{}
		total := 0
		for geo, count := range buckets {
			data = append(data, map[string]any{"geo": geo, "count": count})
			total += count
		}
		sort.Slice(data, func(i, j int) bool {
			ci, cj := intOf(data[i]["count"]), intOf(data[j]["count"])
			if ci != cj {
				return ci > cj
			}
			return str(data[i]["geo"]) < str(data[j]["geo"])
		})
		return WriteJSON(w, 200, map[string]any{"days": days, "data": data, "total": total})
	})
}

// wafGeoOfIP 是拦截地图的朴素 IP 归属兜底（与旧版 Python _ip_to_geo 口径一致）：
// 私有/回环单独标记，公网 IPv4 按首字节粗略分桶，未配置 GeoIP 库时也能展示分布。
func wafGeoOfIP(ipStr string) string {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return "unknown"
	}
	if ip.IsLoopback() {
		return "本机回环"
	}
	if ip.IsPrivate() {
		return "私有 IP"
	}
	if v4 := ip.To4(); v4 != nil {
		b := int(v4[0])
		ranges := []struct {
			start int
			label string
		}{
			{216, "北美"}, {200, "南美"}, {180, "中国互联"}, {103, "亚太"},
			{80, "欧洲"}, {79, "欧洲"}, {58, "亚太"}, {42, "中国互联"},
			{36, "亚太"}, {26, "北美"}, {24, "北美"}, {1, "北美"}, {0, "全球未知"},
		}
		for _, r := range ranges {
			if b >= r.start {
				return r.label
			}
		}
	}
	return "全球未知"
}
