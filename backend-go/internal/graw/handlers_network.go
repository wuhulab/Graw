package graw

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// 内网映射 / Frp 内网穿透 / VPN 转发策略 / 站点 Git 自动部署。

// --- 内网映射 ---

func loadNetmap() map[string]any {
	data := map[string]any{"version": 1, "items": []any{}}
	_ = ReadJSON(DataPath("netmap.json"), &data)
	if _, ok := data["items"]; !ok {
		data["items"] = []any{}
	}
	return data
}

func netmapItems(data map[string]any) []map[string]any {
	out := []map[string]any{}
	if arr, ok := data["items"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func validateNetmapURL(raw string) (string, *HTTPError) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", NewHTTPError(400, "目标地址必须为 http(s)://host[:port][/path]")
	}
	return u.String(), nil
}

func findNetmapItem(id string) map[string]any {
	for _, item := range netmapItems(loadNetmap()) {
		if str(item["id"]) == id {
			return item
		}
	}
	return nil
}

func registerNetmapRoutes(a *App) {
	a.Get("/api/netmap", perm("netmap"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{"items": netmapItems(loadNetmap())})
	})
	a.Post("/api/netmap", perm("netmap"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		target, err := validateNetmapURL(req.URL)
		if err != nil {
			return err
		}
		item := map[string]any{
			"id": randomHex(10), "name": defaultString(strings.TrimSpace(req.Name), target),
			"url": target, "created_at": time.Now().Unix(),
		}
		data := loadNetmap()
		data["items"] = append(netmapItems(data), item)
		if err := WriteJSONFile(DataPath("netmap.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "item": item})
	})
	a.Put("/api/netmap/{iid}", perm("netmap"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "iid")
		var req struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		target, err := validateNetmapURL(req.URL)
		if err != nil {
			return err
		}
		data := loadNetmap()
		items := netmapItems(data)
		var item map[string]any
		for _, it := range items {
			if str(it["id"]) == id {
				it["name"] = defaultString(strings.TrimSpace(req.Name), target)
				it["url"] = target
				item = it
			}
		}
		if item == nil {
			return NewHTTPError(404, "映射条目不存在")
		}
		data["items"] = items
		if err := WriteJSONFile(DataPath("netmap.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "item": item})
	})
	a.Delete("/api/netmap/{iid}", perm("netmap"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "iid")
		data := loadNetmap()
		items := netmapItems(data)
		kept := []map[string]any{}
		for _, it := range items {
			if str(it["id"]) != id {
				kept = append(kept, it)
			}
		}
		if len(kept) == len(items) {
			return NewHTTPError(404, "映射条目不存在")
		}
		data["items"] = kept
		if err := WriteJSONFile(DataPath("netmap.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	for _, method := range []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"} {
		a.routeMethod(method, "/api/netmap/proxy/{item_id}", customAuth(), netmapProxyHandler)
		a.routeMethod(method, "/api/netmap/proxy/{item_id}/{sub_path...}", customAuth(), netmapProxyHandler)
	}
}

// netmapHopByHop 是代理两侧不应透传的逐跳头（RFC 7230）。
var netmapHopByHop = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true,
	"proxy-authorization": true, "te": true, "trailers": true,
	"transfer-encoding": true, "upgrade": true, "host": true, "content-length": true,
}

// netmapSanitizeReferer 从 Referer 中剥离 __graw_token。
// 浏览器把带令牌的代理 URL 作为页面地址，子资源请求的 Referer 会原样带上它；
// 若直接转发，被代理的目标服务（可能是被攻破的内网应用）即可拿到完整面板 JWT。
func netmapSanitizeReferer(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	q := u.Query()
	if _, ok := q["__graw_token"]; ok {
		q.Del("__graw_token")
		u.RawQuery = q.Encode()
	}
	return u.String()
}

// netmapStripAuthQuery 从查询串中剥离 __graw_token，避免把面板 JWT 透传给目标服务。
func netmapStripAuthQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		// 解析失败时逐段过滤，至少保证鉴权参数不会原样下发。
		kept := []string{}
		for _, kv := range strings.Split(rawQuery, "&") {
			if !strings.HasPrefix(kv, "__graw_token=") {
				kept = append(kept, kv)
			}
		}
		return strings.Join(kept, "&")
	}
	values.Del("__graw_token")
	return values.Encode()
}

// netmapRewriteLocation 把目标 origin 的绝对地址改写为本地代理相对路径。
// 相对 Location 本就按代理路径解析，原样放行。
func netmapRewriteLocation(location, baseURL, proxyPrefix string) string {
	if location == "" {
		return location
	}
	loc, err := url.Parse(location)
	if err != nil {
		return location
	}
	tgt, err := url.Parse(baseURL)
	if err != nil {
		return location
	}
	if (loc.Scheme == "http" || loc.Scheme == "https") && loc.Host == tgt.Host {
		path := loc.Path
		if path == "" {
			path = "/"
		}
		basePath := strings.TrimRight(tgt.Path, "/")
		if basePath != "" && strings.HasPrefix(path, basePath) {
			path = strings.TrimPrefix(path, basePath)
			if path == "" {
				path = "/"
			}
		}
		rewritten := proxyPrefix + path
		if loc.RawQuery != "" {
			rewritten += "?" + loc.RawQuery
		}
		return rewritten
	}
	return location
}

// netmapUnreachablePage 目标服务不可达时的友好提示页（替代裸 JSON）。
// iframe 场景下 JSON 只会显示成一段代码；返回 HTML 并放宽 frame 限制，
// 保证提示页能在窗口内正常渲染。
func netmapUnreachablePage(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	w.WriteHeader(status)
	const html = `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><title>无映射端口</title>
<style>body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#f5f7fa;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif}.card{text-align:center;padding:40px 48px;border-radius:12px;background:#fff;box-shadow:0 2px 12px rgba(0,0,0,.08);max-width:420px}h1{font-size:18px;color:#334;margin:0 0 10px}p{font-size:13px;color:#889;margin:0;line-height:1.7}</style></head>
<body><div class="card"><h1>无映射端口</h1><p>该节点上的目标服务没有响应（端口未开放或服务未启动）。<br>请确认服务已运行、端口正确，然后刷新重试。</p></div></body></html>`
	_, _ = w.Write([]byte(html))
}

func netmapProxyHandler(w http.ResponseWriter, r *http.Request) error {
	// iframe 场景无法携带 Authorization 头：允许 ?__graw_token= 查询参数。
	u, authErr := Authenticate(r, true)
	if authErr != nil {
		token := r.URL.Query().Get("__graw_token")
		if token == "" {
			return WriteJSON(w, 401, map[string]any{"detail": "未登录或令牌无效"})
		}
		claims := DecodeToken(token)
		if claims == nil {
			return WriteJSON(w, 401, map[string]any{"detail": "未登录或令牌无效"})
		}
		full, err := GetUser(claims.Subject)
		if err != nil || full == nil || !VerifyTokenVersion(claims) || !SessionActive(claims.Sid) ||
			NeedsPasswordChange(full) {
			return WriteJSON(w, 401, map[string]any{"detail": "未登录或令牌无效"})
		}
		u = full
	}
	if !HasPerm(u, "netmap") {
		return WriteJSON(w, 403, map[string]any{"detail": "需要 netmap 模块权限"})
	}
	if !pluginModuleActive("netmap") {
		return WriteJSON(w, 404, map[string]any{"detail": "模块「netmap」已拆分为插件，请先在应用商店「插件专区」安装并启用对应插件"})
	}
	item := findNetmapItem(PathParam(r, "item_id"))
	if item == nil {
		return WriteJSON(w, 404, map[string]any{"detail": "映射条目不存在"})
	}
	base, err := url.Parse(str(item["url"]))
	if err != nil || base.Host == "" {
		return WriteJSON(w, 502, map[string]any{"detail": "目标地址非法"})
	}
	sub := PathParam(r, "sub_path")
	base.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(sub, "/")
	// 保留映射目标 URL 自带的查询参数，再追加（已剥离面板令牌的）请求查询参数。
	if reqQuery := netmapStripAuthQuery(r.URL.RawQuery); reqQuery != "" {
		if base.RawQuery != "" {
			base.RawQuery += "&" + reqQuery
		} else {
			base.RawQuery = reqQuery
		}
	}
	var body io.Reader
	if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		data, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(r.Method, base.String(), body)
	if err != nil {
		return WriteJSON(w, 502, map[string]any{"detail": "构造代理请求失败"})
	}
	// 转发端到端头，剥离逐跳头、Authorization 与 Cookie：
	// 这些都是面板同源凭据，不应泄漏给不同源的目标服务。
	// Referer 里可能带着 __graw_token（浏览器按页面地址生成），必须净化。
	for k, vals := range r.Header {
		low := strings.ToLower(k)
		if netmapHopByHop[low] || low == "authorization" || low == "cookie" {
			continue
		}
		if low == "referer" {
			for _, v := range vals {
				if safe := netmapSanitizeReferer(v); safe != "" {
					req.Header.Add(k, safe)
				}
			}
			continue
		}
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	// 目标必须直连：不能被系统代理环境变量劫持到代理服务器（内网地址会全部失败）。
	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
		// 重定向交给浏览器按代理路径重新发起；自动跟随会绕过 Location 改写。
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		netmapUnreachablePage(w, http.StatusBadGateway)
		return nil
	}
	defer resp.Body.Close()
	for k, vals := range resp.Header {
		low := strings.ToLower(k)
		// 剥离逐跳头、目标自身的嵌入限制（面板同源 iframe 需要嵌套）与 Set-Cookie：
		// 代理响应与面板同源，目标服务不能借此为面板域写入/覆盖 Cookie。
		if netmapHopByHop[low] || low == "content-security-policy" || low == "x-frame-options" || low == "set-cookie" {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	// 面板窗口需要 iframe 嵌套：覆盖全局 CSP/X-Frame-Options（仅对本代理响应放宽）。
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	if loc := resp.Header.Get("Location"); loc != "" {
		w.Header().Set("Location", netmapRewriteLocation(loc, str(item["url"]), "/api/netmap/proxy/"+str(item["id"])))
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, resp.Body)
	}
	return nil
}

// --- Frp ---

func defaultFRP() map[string]any {
	return map[string]any{
		"mode": "server", "serverBin": "frps", "clientBin": "frpc",
		"server": map[string]any{
			"configPath": "", "bindAddr": "0.0.0.0", "bindPort": 7000, "token": "",
			"dashboardAddr": "127.0.0.1", "dashboardPort": 0,
			"dashboardUser": "admin", "dashboardPwd": "", "logLevel": "info",
		},
		"client": map[string]any{
			"serverAddr": "", "serverPort": 7000, "token": "", "configPath": "",
			"loginFailExit": true, "logLevel": "info", "proxies": []any{},
		},
	}
}

// loadFRP 读取 frp.json 并与默认结构深合并。
// 代理列表与 Python 旧版、前端一致存放在 client.proxies；早期 Go 版本曾写到顶层
// proxies，这里在读取时迁移到 client.proxies，避免历史配置丢失。
func loadFRP() map[string]any {
	data := defaultFRP()
	var raw map[string]any
	if err := ReadJSON(DataPath("frp.json"), &raw); err == nil && raw != nil {
		for k, v := range raw {
			if k == "proxies" {
				continue
			}
			if k == "server" || k == "client" {
				if m, ok := v.(map[string]any); ok {
					cur := mapOf(data[k])
					for ck, cv := range m {
						cur[ck] = cv
					}
					data[k] = cur
					continue
				}
			}
			data[k] = v
		}
		if legacy, ok := raw["proxies"].([]any); ok && len(legacy) > 0 {
			client := mapOf(data["client"])
			if cur, ok := client["proxies"].([]any); !ok || len(cur) == 0 {
				client["proxies"] = legacy
				data["client"] = client
			}
		}
	}
	client := mapOf(data["client"])
	if _, ok := client["proxies"].([]any); !ok {
		client["proxies"] = []any{}
	}
	return data
}

var (
	frpProxyNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	frpProxyTypes  = map[string]bool{"tcp": true, "udp": true, "http": true, "https": true}
	frpDomainSegRe = regexp.MustCompile(`^[A-Za-z0-9*]([A-Za-z0-9-]*[A-Za-z0-9])?$`)
)

func frpClientProxies(data map[string]any) []map[string]any {
	return frpItems(mapOf(data["client"]), "proxies")
}

func setFRPClientProxies(data map[string]any, proxies []map[string]any) {
	client := mapOf(data["client"])
	list := make([]any, 0, len(proxies))
	for _, p := range proxies {
		list = append(list, p)
	}
	client["proxies"] = list
	data["client"] = client
}

// frpValidateProxy 校验并规范化一条客户端代理规则（与 Python 旧版校验口径一致）。
func frpValidateProxy(req map[string]any) (map[string]any, *HTTPError) {
	name := strings.TrimSpace(str(req["name"]))
	if !frpProxyNameRe.MatchString(name) {
		return nil, NewHTTPError(400, "代理名仅允许字母、数字、_、-，且长度为 1-64")
	}
	typ := strings.ToLower(strings.TrimSpace(str(req["type"])))
	if typ == "" {
		typ = "tcp"
	}
	if !frpProxyTypes[typ] {
		return nil, NewHTTPError(400, "不支持的代理类型")
	}
	localIP := strings.TrimSpace(str(req["localIp"]))
	if localIP == "" {
		localIP = "127.0.0.1"
	}
	if nsCtrlRe.MatchString(localIP) || strings.ContainsAny(localIP, " \t\r\n") {
		return nil, NewHTTPError(400, "本地地址包含非法字符")
	}
	localPort := intOf(req["localPort"])
	if localPort < 1 || localPort > 65535 {
		return nil, NewHTTPError(400, "本地端口需在 1-65535 之间")
	}
	remark := strings.TrimSpace(str(req["remark"]))
	if nsCtrlRe.MatchString(remark) {
		return nil, NewHTTPError(400, "备注不能包含控制字符")
	}
	out := map[string]any{
		"name": name, "type": typ, "localIp": localIP, "localPort": localPort,
		"useEncryption": boolOf(req["useEncryption"]), "useCompression": boolOf(req["useCompression"]),
		"enabled": true, "remark": remark,
	}
	if v, ok := req["enabled"]; ok {
		out["enabled"] = boolOf(v)
	}
	if typ == "tcp" || typ == "udp" {
		remotePort := intOf(req["remotePort"])
		if remotePort < 1 || remotePort > 65535 {
			return nil, NewHTTPError(400, "tcp/udp 代理必须填写 1-65535 的远程端口")
		}
		out["remotePort"] = remotePort
		out["customDomains"] = ""
		return out, nil
	}
	domains := []string{}
	for _, part := range strings.Split(str(req["customDomains"]), ",") {
		d := strings.ToLower(strings.TrimSpace(part))
		if d == "" {
			continue
		}
		segs := strings.Split(d, ".")
		valid := len(segs) >= 2
		for _, seg := range segs {
			if !frpDomainSegRe.MatchString(seg) {
				valid = false
				break
			}
		}
		if !valid {
			return nil, NewHTTPError(400, "自定义域名格式非法: "+d)
		}
		domains = append(domains, d)
	}
	if len(domains) == 0 {
		return nil, NewHTTPError(400, "http/https 代理必须填写自定义域名")
	}
	out["customDomains"] = strings.Join(domains, ",")
	out["remotePort"] = nil
	return out, nil
}

func frpConfigPath(data map[string]any) string {
	mode := str(data["mode"])
	if mode == "client" {
		if p := str(mapOf(data["client"])["configPath"]); p != "" {
			return p
		}
		return "/etc/frp/frpc.toml"
	}
	if p := str(mapOf(data["server"])["configPath"]); p != "" {
		return p
	}
	return "/etc/frp/frps.toml"
}

// frpConfigBaseDir 是 frp 配置文件允许写入的基目录（与 Python FRP_CONFIG_DIR 一致）。
const frpConfigBaseDir = "/etc/frp"

// validateFRPConfigPath 约束自定义 configPath 必须落在 /etc/frp 内且不存在 .. 穿越。
// 该值会直接用于宿主机任意文件写入，若不限制，受限管理员可借 frp 模块覆盖系统文件。
func validateFRPConfigPath(p string) (string, *HTTPError) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if nsCtrlRe.MatchString(p) || strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return "", NewHTTPError(400, "配置文件路径包含非法字符")
	}
	if !strings.HasPrefix(p, "/") {
		return "", NewHTTPError(400, "配置文件必须为绝对路径")
	}
	clean := path.Clean(p)
	if clean != frpConfigBaseDir && !strings.HasPrefix(clean, frpConfigBaseDir+"/") {
		return "", NewHTTPError(400, "配置文件必须位于 /etc/frp 目录内")
	}
	// 本地已存在的路径再做一次真实路径校验，阻断经符号链接逃逸。
	if !remoteActive() {
		real := cleanHostView(clean)
		if resolved, err := filepath.EvalSymlinks(HostPath(real)); err == nil {
			hostReal := cleanHostView(resolved)
			if hostReal != frpConfigBaseDir && !strings.HasPrefix(hostReal, frpConfigBaseDir+"/") {
				return "", NewHTTPError(400, "配置文件不能经符号链接指向 /etc/frp 之外的路径")
			}
		}
	}
	return clean, nil
}

// validateFRPBin 校验 frp 可执行文件路径：自定义绝对路径的文件名必须包含 frp，
// 防止把 serverBin 指向 /bin/sh 等任意程序（限制的是 frp 模块的文件执行面）。
func validateFRPBin(p string) (string, *HTTPError) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if nsCtrlRe.MatchString(p) {
		return "", NewHTTPError(400, "frp 可执行文件路径包含非法字符")
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(p, "\\", "/")))
	if strings.Contains(p, "/") || strings.Contains(p, "\\") {
		if base != "frps" && base != "frpc" && !strings.HasPrefix(base, "frps.") && !strings.HasPrefix(base, "frpc.") {
			return "", NewHTTPError(400, "frp 可执行文件名非法（必须为 frps / frpc）")
		}
	} else if base != "frps" && base != "frpc" {
		return "", NewHTTPError(400, "frp 可执行文件仅支持 frps / frpc")
	}
	return p, nil
}

func frpRender(data map[string]any) string {
	mode := str(data["mode"])
	lines := []string{}
	if mode == "client" {
		c := mapOf(data["client"])
		lines = append(lines,
			"serverAddr = "+tomlStr(str(c["serverAddr"]))+"",
			fmt.Sprintf("serverPort = %d", intOf(c["serverPort"])),
			"loginFailExit = "+boolToml(boolOf(c["loginFailExit"])),
			"log.level = "+tomlStr(defaultString(str(c["logLevel"]), "info")))
		if tok := str(c["token"]); tok != "" {
			lines = append(lines, "auth.token = "+tomlStr(tok))
		}
		for _, p := range frpItems(c, "proxies") {
			if !boolOf(p["enabled"]) {
				continue
			}
			ptype := defaultString(strings.ToLower(strings.TrimSpace(str(p["type"]))), "tcp")
			lines = append(lines, "", "[[proxies]]")
			lines = append(lines, "name = "+tomlStr(str(p["name"])))
			lines = append(lines, "type = "+tomlStr(ptype))
			lines = append(lines, "localIP = "+tomlStr(defaultString(str(p["localIp"]), "127.0.0.1")))
			lines = append(lines, fmt.Sprintf("localPort = %d", intOf(p["localPort"])))
			if ptype == "tcp" || ptype == "udp" {
				if rp := intOf(p["remotePort"]); rp > 0 {
					lines = append(lines, fmt.Sprintf("remotePort = %d", rp))
				}
			} else {
				domains := []string{}
				for _, part := range strings.Split(str(p["customDomains"]), ",") {
					if d := strings.TrimSpace(part); d != "" {
						domains = append(domains, tomlStr(d))
					}
				}
				if len(domains) > 0 {
					lines = append(lines, "customDomains = ["+strings.Join(domains, ", ")+"]")
				}
			}
			if boolOf(p["useEncryption"]) {
				lines = append(lines, "transport.useEncryption = true")
			}
			if boolOf(p["useCompression"]) {
				lines = append(lines, "transport.useCompression = true")
			}
		}
	} else {
		s := mapOf(data["server"])
		lines = append(lines,
			"bindAddr = "+tomlStr(defaultString(str(s["bindAddr"]), "0.0.0.0")),
			fmt.Sprintf("bindPort = %d", intOf(s["bindPort"])))
		if tok := str(s["token"]); tok != "" {
			lines = append(lines, "auth.token = "+tomlStr(tok))
		}
		if intOf(s["dashboardPort"]) > 0 {
			lines = append(lines,
				fmt.Sprintf("webServer.addr = %s", tomlStr(str(s["dashboardAddr"]))),
				fmt.Sprintf("webServer.port = %d", intOf(s["dashboardPort"])),
				"webServer.user = "+tomlStr(str(s["dashboardUser"])),
				"webServer.password = "+tomlStr(str(s["dashboardPwd"])))
		}
		lines = append(lines, "log.level = "+tomlStr(defaultString(str(s["logLevel"]), "info")))
	}
	return strings.Join(lines, "\n") + "\n"
}

func tomlStr(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", "").Replace(s) + `"`
}
func boolToml(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func frpItems(data map[string]any, key string) []map[string]any {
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

var (
	frpMu      sync.Mutex
	frpProcess *os.Process
	// frpAlive 由等待协程在子进程退出时置 false。
	// 不能用 Process.Signal(nil) 探测存活：Windows 下除 Kill 外的信号一律返回不支持，
	// 会把仍在运行的 frp 误判为已退出，导致重复启动多个进程。
	frpAlive  bool
	frpDone   chan struct{} // 当前进程的退出信号：frpStop 用它等待端口释放后再重启
	frpReason string
)

func frpBinary(data map[string]any) string {
	if str(data["mode"]) == "client" {
		return defaultString(str(data["clientBin"]), "frpc")
	}
	return defaultString(str(data["serverBin"]), "frps")
}

func frpRunning() bool {
	frpMu.Lock()
	defer frpMu.Unlock()
	return frpProcess != nil && frpAlive
}

func frpStart(data map[string]any) error {
	if frpRunning() {
		return nil
	}
	binName := frpBinary(data)
	bin := HostWhich(binName)
	if bin == "" {
		local := HostPath(binName)
		if !Exists(local) {
			return NewHTTPError(400, "未检测到 frp 可执行文件: "+binName)
		}
		bin = local
	}
	if !execNameRe.MatchString(bin) {
		return NewHTTPError(400, "frp 可执行文件路径非法")
	}
	cfgView, err := validateFRPConfigPath(frpConfigPath(data))
	if err != nil {
		return err
	}
	cfg := HostPath(cfgView)
	_ = os.MkdirAll(filepath.Dir(cfg), 0o755)
	if err := os.WriteFile(cfg, []byte(frpRender(data)), 0o600); err != nil {
		return NewHTTPError(500, "写入 frp 配置失败: "+err.Error())
	}
	cmd := exec.Command(bin, "-c", cfg)
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return NewHTTPError(500, "启动 frp 失败: "+err.Error())
	}
	frpMu.Lock()
	proc := cmd.Process
	done := make(chan struct{})
	frpProcess = proc
	frpAlive = true
	frpDone = done
	frpReason = "running"
	frpMu.Unlock()
	// 等待协程负责回收进程并更新存活标记；先比较指针，避免旧进程退出时
	// 把刚启动的新进程状态覆盖掉。
	go func() {
		_ = cmd.Wait()
		close(done)
		frpMu.Lock()
		if frpProcess == proc {
			frpProcess = nil
			frpAlive = false
			frpDone = nil
			frpReason = "stopped"
		}
		frpMu.Unlock()
	}()
	return nil
}

func frpStop() {
	frpMu.Lock()
	proc := frpProcess
	done := frpDone
	frpProcess = nil
	frpAlive = false
	frpDone = nil
	frpReason = "stopped"
	frpMu.Unlock()
	if proc != nil {
		_ = proc.Kill()
	}
	// 重启前等待旧进程退出，避免 bindPort/本地端口仍被占用导致 frp 启动失败。
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

func registerFRPRoutes(a *App) {
	a.Get("/api/frp/status", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadFRP()
		platform := "linux"
		if isWindows() {
			platform = "windows"
		}
		bin := frpBinary(data)
		return WriteJSON(w, 200, map[string]any{
			"mode": str(data["mode"]), "installed": HostWhich(bin) != "" || Exists(HostPath(bin)),
			"running": frpRunning(), "configPath": frpConfigPath(data),
			"binPath": bin, "systemdActive": false, "platform": platform,
		})
	})
	a.Get("/api/frp/config", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, loadFRP())
	})
	a.Get("/api/frp/preview", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{"toml": frpRender(loadFRP())})
	})
	a.Put("/api/frp/config", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		var req map[string]any
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		data := loadFRP()
		mode := str(req["mode"])
		if mode == "client" || mode == "server" {
			data["mode"] = mode
		}
		for _, key := range []string{"serverBin", "clientBin"} {
			if v, ok := req[key].(string); ok && v != "" {
				validated, err := validateFRPBin(v)
				if err != nil {
					return err
				}
				data[key] = validated
			}
		}
		for _, key := range []string{"server", "client"} {
			if m, ok := req[key].(map[string]any); ok {
				cur := mapOf(data[key])
				for k, v := range m {
					if k == "configPath" {
						p, err := validateFRPConfigPath(str(v))
						if err != nil {
							return err
						}
						cur[k] = p
						continue
					}
					cur[k] = v
				}
				data[key] = cur
			}
		}
		// 兼容旧版调用方把 proxies 放在顶层的写法，统一落到 client.proxies。
		if v, ok := req["proxies"].([]any); ok {
			setFRPClientProxies(data, sliceOfMaps(v))
		}
		delete(data, "proxies")
		if err := WriteJSONFile(DataPath("frp.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, data)
	})
	a.Post("/api/frp/mode", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Mode string `json:"mode"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if req.Mode != "server" && req.Mode != "client" {
			return NewHTTPError(400, "mode 仅支持 server/client")
		}
		data := loadFRP()
		data["mode"] = req.Mode
		if err := WriteJSONFile(DataPath("frp.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "mode": req.Mode})
	})
	a.Post("/api/frp/proxies", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		var req map[string]any
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		proxy, herr := frpValidateProxy(req)
		if herr != nil {
			return herr
		}
		data := loadFRP()
		proxies := frpClientProxies(data)
		for _, p := range proxies {
			if str(p["name"]) == str(proxy["name"]) {
				return NewHTTPError(400, "代理名已存在: "+str(proxy["name"]))
			}
		}
		proxy["id"] = "proxy_" + randomHex(8)
		proxy["created_at"] = time.Now().Format("2006-01-02T15:04:05")
		proxies = append(proxies, proxy)
		setFRPClientProxies(data, proxies)
		if err := WriteJSONFile(DataPath("frp.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, proxy)
	})
	a.Put("/api/frp/proxies/{proxy_id}", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "proxy_id")
		var req map[string]any
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		// 代理 ID 由服务端生成，编辑接口不允许覆盖。
		stripManagedFields(req, "id")
		data := loadFRP()
		proxies := frpClientProxies(data)
		var proxy map[string]any
		for _, p := range proxies {
			if str(p["id"]) == id {
				proxy = p
				break
			}
		}
		if proxy == nil {
			return NewHTTPError(404, "代理不存在")
		}
		merged := map[string]any{}
		for k, v := range proxy {
			merged[k] = v
		}
		for k, v := range req {
			merged[k] = v
		}
		normalized, herr := frpValidateProxy(merged)
		if herr != nil {
			return herr
		}
		for _, p := range proxies {
			if str(p["id"]) == id && str(p["name"]) == str(normalized["name"]) {
				continue
			}
			if str(p["name"]) == str(normalized["name"]) {
				return NewHTTPError(400, "代理名已存在: "+str(normalized["name"]))
			}
		}
		for k, v := range normalized {
			proxy[k] = v
		}
		setFRPClientProxies(data, proxies)
		if err := WriteJSONFile(DataPath("frp.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, proxy)
	})
	a.Delete("/api/frp/proxies/{proxy_id}", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "proxy_id")
		data := loadFRP()
		kept := []map[string]any{}
		found := false
		for _, p := range frpClientProxies(data) {
			if str(p["id"]) == id {
				found = true
				continue
			}
			kept = append(kept, p)
		}
		if !found {
			return NewHTTPError(404, "代理不存在")
		}
		setFRPClientProxies(data, kept)
		if err := WriteJSONFile(DataPath("frp.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Post("/api/frp/toggle-proxy/{proxy_id}", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "proxy_id")
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := DecodeOptionalJSON(r, &req); err != nil {
			return err
		}
		data := loadFRP()
		proxies := frpClientProxies(data)
		enabled := false
		found := false
		for _, p := range proxies {
			if str(p["id"]) != id {
				continue
			}
			found = true
			if req.Enabled != nil {
				p["enabled"] = *req.Enabled
			} else {
				p["enabled"] = !boolOf(p["enabled"])
			}
			enabled = boolOf(p["enabled"])
		}
		if !found {
			return NewHTTPError(404, "代理不存在")
		}
		setFRPClientProxies(data, proxies)
		if err := WriteJSONFile(DataPath("frp.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "enabled": enabled})
	})
	a.Post("/api/frp/start", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		if err := frpStart(loadFRP()); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "running": true})
	})
	a.Post("/api/frp/stop", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		frpStop()
		return WriteJSON(w, 200, map[string]any{"ok": true, "running": false})
	})
	a.Post("/api/frp/restart", perm("frp"), func(w http.ResponseWriter, r *http.Request) error {
		frpStop()
		if err := frpStart(loadFRP()); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "running": true})
	})
}

// --- VPN 转发策略 ---

func defaultVPN() map[string]any {
	return map[string]any{
		"enabled": false, "portForward": true, "globalProxy": false, "lowPower": true,
		"idleMinutes": 15, "mixedPort": 7890, "controllerPort": 9097, "controllerSecret": "",
		"binPath": "", "nodes": []any{}, "forwards": []any{}, "subToken": "",
	}
}

func loadVPN() map[string]any {
	data := defaultVPN()
	var raw map[string]any
	if err := ReadJSON(DataPath("vpn.json"), &raw); err == nil && raw != nil {
		for k, v := range raw {
			data[k] = v
		}
	}
	return data
}

func vpnItems(data map[string]any, key string) []map[string]any {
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

// validateVPNBin 校验自定义核心路径：实际执行的必须是 mihomo/clash 类程序，
// 防止把 binPath 设为 /bin/sh 后借 `-f 配置文件` 执行任意脚本。
func validateVPNBin(p string) (string, *HTTPError) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if nsCtrlRe.MatchString(p) {
		return "", NewHTTPError(400, "VPN 核心路径包含非法字符")
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(p, "\\", "/")))
	if !strings.Contains(base, "mihomo") && !strings.Contains(base, "clash") {
		return "", NewHTTPError(400, "VPN 核心可执行文件名必须为 mihomo / clash 系列")
	}
	return p, nil
}

func vpnDetectBinary(data map[string]any) string {
	if p := strings.TrimSpace(str(data["binPath"])); p != "" {
		return p
	}
	for _, name := range []string{"mihomo", "clash-meta", "clash"} {
		if p := HostWhich(name); p != "" {
			return p
		}
	}
	return ""
}

// vpnNodeTypes 是节点类型白名单；未知类型无法生成合法的 Clash proxies 条目。
var vpnNodeTypes = map[string]bool{
	"ss": true, "vmess": true, "vless": true, "trojan": true,
	"hysteria2": true, "socks5": true, "http": true,
}

// vpnReservedNames 是 Clash 内置的出入口/分组名，节点与之重名会让配置直接被拒绝。
var vpnReservedNames = map[string]bool{
	"direct": true, "reject": true, "proxy": true, "auto": true,
}

// vpnNodeHostRe 限定节点/转发目标的字符集：这些值会进入 Clash YAML，
// 虽然输出时统一双引号转义，仍拒绝空白与控制字符，避免生成不可解析的配置。
var vpnNodeHostRe = regexp.MustCompile(`^[A-Za-z0-9._:\[\]-]{1,255}$`)

// vpnValidForward 判断一条端口转发是否可安全写入 Clash listeners。
func vpnValidForward(f map[string]any) bool {
	return intOf(f["listenPort"]) >= 1024 && intOf(f["listenPort"]) <= 65535 &&
		vpnNodeHostRe.MatchString(strings.TrimSpace(str(f["targetHost"]))) &&
		intOf(f["targetPort"]) >= 1 && intOf(f["targetPort"]) <= 65535
}

// vpnValidNode 判断节点是否具备生成 proxies 条目的最小字段。
func vpnValidNode(n map[string]any) bool {
	name := strings.TrimSpace(str(n["name"]))
	return name != "" && len([]rune(name)) <= 64 && !vpnReservedNames[strings.ToLower(name)] &&
		vpnNodeTypes[strings.ToLower(strings.TrimSpace(str(n["type"])))] &&
		vpnNodeHostRe.MatchString(strings.TrimSpace(str(n["server"]))) &&
		intOf(n["port"]) >= 1 && intOf(n["port"]) <= 65535
}

// vpnNodeYAML 按 Clash 字段规则生成单个 proxies 条目。
// 不同协议的 TLS 字段名不同（vmess/vless 用 servername，trojan/hysteria2 用 sni），
// 通用地输出 sni 会让 TLS 节点在 mihomo 中握手失败。
func vpnNodeYAML(n map[string]any) []string {
	typ := strings.ToLower(strings.TrimSpace(str(n["type"])))
	server := strings.TrimSpace(str(n["server"]))
	lines := []string{
		"  - name: " + yamlStr(strings.TrimSpace(str(n["name"]))),
		"    type: " + yamlStr(typ),
		"    server: " + yamlStr(server),
		"    port: " + itoa(intOf(n["port"])),
	}
	add := func(key, value string) {
		if value != "" {
			lines = append(lines, "    "+key+": "+yamlStr(value))
		}
	}
	addBool := func(key string) {
		if boolOf(n[key]) {
			lines = append(lines, "    "+key+": true")
		}
	}
	switch typ {
	case "ss":
		add("cipher", defaultString(strings.TrimSpace(str(n["cipher"])), "aes-256-gcm"))
		add("password", str(n["password"]))
		addBool("udp")
	case "vmess":
		add("uuid", strings.TrimSpace(str(n["uuid"])))
		lines = append(lines, "    alterId: 0", "    cipher: \"auto\"")
		addBool("udp")
		if boolOf(n["tls"]) {
			lines = append(lines, "    tls: true")
			add("servername", defaultString(strings.TrimSpace(str(n["sni"])), server))
		}
	case "vless":
		add("uuid", strings.TrimSpace(str(n["uuid"])))
		lines = append(lines, "    network: \"tcp\"")
		addBool("udp")
		add("flow", strings.TrimSpace(str(n["flow"])))
		if boolOf(n["tls"]) {
			lines = append(lines, "    tls: true")
			add("servername", defaultString(strings.TrimSpace(str(n["sni"])), server))
		}
	case "trojan":
		add("password", str(n["password"]))
		addBool("udp")
		add("sni", strings.TrimSpace(str(n["sni"])))
	case "hysteria2":
		add("password", str(n["password"]))
		add("sni", strings.TrimSpace(str(n["sni"])))
	case "socks5":
		add("username", strings.TrimSpace(str(n["username"])))
		add("password", str(n["password"]))
		addBool("udp")
		if boolOf(n["tls"]) {
			lines = append(lines, "    tls: true")
		}
	case "http":
		add("username", strings.TrimSpace(str(n["username"])))
		add("password", str(n["password"]))
		if boolOf(n["tls"]) {
			lines = append(lines, "    tls: true")
		}
	}
	if boolOf(n["skipCertVerify"]) && typ != "ss" && typ != "hysteria2" {
		lines = append(lines, "    skip-cert-verify: true")
	}
	return lines
}

// vpnSubscriptionYAML 生成订阅 YAML（策略规则 + 节点组），供订阅接口与预览共用。
// 分流规则必须与前端策略一致：仅端口转发端口走 VPN，或显式开启全局代理时才 MATCH VPN。
func vpnSubscriptionYAML(data map[string]any) string {
	lines := []string{
		"mixed-port: " + itoa(intOf(data["mixedPort"])),
		"allow-lan: false",
		"mode: rule",
		"log-level: info",
	}
	nodes := []map[string]any{}
	seenNames := map[string]bool{}
	for _, n := range vpnItems(data, "nodes") {
		name := strings.ToLower(strings.TrimSpace(str(n["name"])))
		// 历史数据可能有重名节点：Clash 会因 proxies 名称重复拒绝整份配置。
		if !vpnValidNode(n) || seenNames[name] {
			continue
		}
		seenNames[name] = true
		nodes = append(nodes, n)
	}
	if len(nodes) == 0 {
		lines = append(lines, "proxies: []")
	} else {
		lines = append(lines, "proxies:")
		for _, n := range nodes {
			lines = append(lines, vpnNodeYAML(n)...)
		}
		// 与 Python 旧版保持一致：主组可选「自动测速」或任一节点，并保留直连出口。
		lines = append(lines,
			"proxy-groups:",
			"  - name: PROXY",
			"    type: select",
			"    proxies:",
			"      - AUTO",
		)
		for _, n := range nodes {
			lines = append(lines, "      - "+yamlStr(strings.TrimSpace(str(n["name"]))))
		}
		lines = append(lines, "      - DIRECT",
			"  - name: AUTO",
			"    type: url-test",
			"    proxies:")
		for _, n := range nodes {
			lines = append(lines, "      - "+yamlStr(strings.TrimSpace(str(n["name"]))))
		}
		lines = append(lines,
			"    url: http://www.gstatic.com/generate_204",
			"    interval: 300",
			"    tolerance: 50")
	}
	group := "DIRECT"
	if len(nodes) > 0 {
		group = "PROXY"
	}
	lines = append(lines, "rules:")
	if boolOf(data["portForward"]) {
		seenPorts := map[int]bool{}
		for _, f := range vpnItems(data, "forwards") {
			if !vpnValidForward(f) || seenPorts[intOf(f["listenPort"])] {
				continue
			}
			seenPorts[intOf(f["listenPort"])] = true
			lines = append(lines, "  - DST-PORT,"+itoa(intOf(f["listenPort"]))+","+group)
		}
	}
	if boolOf(data["globalProxy"]) && group == "PROXY" {
		lines = append(lines, "  - MATCH,PROXY")
	} else {
		lines = append(lines, "  - MATCH,DIRECT")
	}
	return strings.Join(lines, "\n") + "\n"
}

// vpnCoreYAML 生成核心进程配置：订阅配置 + 控制器 + 端口转发 listeners。
// external-controller 必须写入，否则低占用看门狗无法查询活跃连接，
// 会误判空闲并在仍被使用时停掉核心。
func vpnCoreYAML(data map[string]any) string {
	var b strings.Builder
	b.WriteString(vpnSubscriptionYAML(data))
	b.WriteString("external-controller: " + yamlStr("127.0.0.1:"+itoa(intOf(data["controllerPort"]))) + "\n")
	b.WriteString("secret: " + yamlStr(str(data["controllerSecret"])) + "\n")
	forwards := []map[string]any{}
	seenPorts := map[int]bool{}
	for _, f := range vpnItems(data, "forwards") {
		if p := intOf(f["listenPort"]); vpnValidForward(f) && !seenPorts[p] {
			seenPorts[p] = true
			forwards = append(forwards, f)
		}
	}
	if len(forwards) > 0 {
		hasNodes := false
		for _, n := range vpnItems(data, "nodes") {
			if vpnValidNode(n) {
				hasNodes = true
				break
			}
		}
		b.WriteString("listeners:\n")
		for i, f := range forwards {
			proxy := "DIRECT"
			if boolOf(f["viaProxy"]) && hasNodes {
				proxy = "PROXY"
			}
			b.WriteString("  - name: " + yamlStr("graw-fw-"+itoa(i)) + "\n")
			b.WriteString("    type: tunnel\n")
			b.WriteString("    port: " + itoa(intOf(f["listenPort"])) + "\n")
			b.WriteString("    target: " + yamlStr(strings.TrimSpace(str(f["targetHost"]))+":"+itoa(intOf(f["targetPort"]))) + "\n")
			b.WriteString("    proxy: " + yamlStr(proxy) + "\n")
		}
	}
	return b.String()
}

// validateVPNConfig 校验保存请求中的节点/转发条目与数值范围。
// 这些字段最终会进入 Clash YAML：非法端口、空名称或缺失字段会让核心启动失败。
func validateVPNConfig(req map[string]any) *HTTPError {
	checkPort := func(key string, min int) *HTTPError {
		if v, ok := req[key]; ok {
			n := intOf(v)
			if n < min || n > 65535 {
				return NewHTTPError(400, key+" 需在 "+itoa(min)+"-65535 之间")
			}
		}
		return nil
	}
	for _, key := range []string{"mixedPort", "controllerPort"} {
		if err := checkPort(key, 1024); err != nil {
			return err
		}
	}
	if v, ok := req["idleMinutes"]; ok {
		n := intOf(v)
		if n < 1 || n > 1440 {
			return NewHTTPError(400, "idleMinutes 需在 1-1440 之间")
		}
	}
	if raw, ok := req["nodes"].([]any); ok {
		if len(raw) > 200 {
			return NewHTTPError(400, "节点数量不能超过 200 个")
		}
		names := map[string]bool{}
		for _, item := range raw {
			n, ok := item.(map[string]any)
			if !ok {
				return NewHTTPError(400, "节点数据格式非法")
			}
			name := strings.TrimSpace(str(n["name"]))
			typ := strings.ToLower(strings.TrimSpace(str(n["type"])))
			server := strings.TrimSpace(str(n["server"]))
			if !vpnNodeTypes[typ] {
				return NewHTTPError(400, "不支持的节点类型: "+typ)
			}
			if name == "" || len([]rune(name)) > 64 {
				return NewHTTPError(400, "节点名称必填且不超过 64 字")
			}
			if vpnReservedNames[strings.ToLower(name)] {
				return NewHTTPError(400, "节点名称不能使用 Clash 保留名: "+name)
			}
			if names[strings.ToLower(name)] {
				return NewHTTPError(400, "节点名称重复: "+name)
			}
			names[strings.ToLower(name)] = true
			if !vpnNodeHostRe.MatchString(server) {
				return NewHTTPError(400, "节点服务器地址非法: "+server)
			}
			port := intOf(n["port"])
			if port < 1 || port > 65535 {
				return NewHTTPError(400, "节点端口需在 1-65535 之间")
			}
			n["name"], n["type"], n["server"] = name, typ, server
			for _, key := range []string{"uuid", "password", "cipher", "username", "sni", "flow"} {
				if s := str(n[key]); len(s) > 256 {
					return NewHTTPError(400, "节点字段过长: "+key)
				}
			}
		}
	}
	if raw, ok := req["forwards"].([]any); ok {
		if len(raw) > 200 {
			return NewHTTPError(400, "端口转发条目不能超过 200 个")
		}
		ports := map[int]bool{}
		for _, item := range raw {
			f, ok := item.(map[string]any)
			if !ok {
				return NewHTTPError(400, "端口转发数据格式非法")
			}
			listen := intOf(f["listenPort"])
			if listen < 1024 || listen > 65535 {
				return NewHTTPError(400, "监听端口需在 1024-65535 之间")
			}
			if ports[listen] {
				return NewHTTPError(400, "监听端口重复: "+itoa(listen))
			}
			ports[listen] = true
			host := strings.TrimSpace(str(f["targetHost"]))
			if !vpnNodeHostRe.MatchString(host) {
				return NewHTTPError(400, "转发目标地址非法: "+host)
			}
			if p := intOf(f["targetPort"]); p < 1 || p > 65535 {
				return NewHTTPError(400, "转发目标端口需在 1-65535 之间")
			}
			f["targetHost"] = host
		}
	}
	return nil
}

func yamlStr(s string) string {
	s = strings.NewReplacer("\r", "", "\n", "").Replace(s)
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func vpnStatus(data map[string]any) map[string]any {
	bin := vpnDetectBinary(data)
	vpnMu.Lock()
	running := vpnProcess != nil && vpnAlive
	autoStop := vpnAutoStop
	startedAt := vpnStartedAt
	lastBusy := vpnLastBusy
	vpnMu.Unlock()
	enabled := boolOf(data["enabled"])
	// status 是前端状态徽标/提示的取值来源（running/sleeping/disabled/stopped），
	// 只返回 running 布尔量会让低占用休眠与已禁用无法区分。
	status := "stopped"
	switch {
	case !enabled:
		status = "disabled"
	case running:
		status = "running"
	case autoStop:
		status = "sleeping"
	}
	idleSeconds := int64(0)
	if !lastBusy.IsZero() {
		if n := int64(time.Since(lastBusy).Seconds()); n > 0 {
			idleSeconds = n
		}
	}
	stopReason := "manual"
	if autoStop {
		stopReason = "idle"
	}
	resp := map[string]any{
		"status": status, "running": running, "enabled": enabled,
		"mixedPort": intOf(data["mixedPort"]), "binary": bin,
		"lowPower": boolOf(data["lowPower"]), "mode": "mihomo", "auto_stopped": autoStop,
		"stopReason":  stopReason,
		"idleMinutes": intOf(data["idleMinutes"]), "idleSeconds": idleSeconds,
		"portForward": boolOf(data["portForward"]), "globalProxy": boolOf(data["globalProxy"]),
		"nodeCount": len(vpnItems(data, "nodes")), "forwardCount": len(vpnItems(data, "forwards")),
	}
	if !startedAt.IsZero() {
		resp["started_at"] = startedAt.Format("2006-01-02 15:04:05")
	}
	return resp
}

var (
	vpnMu        sync.Mutex
	vpnProcess   *os.Process
	vpnAlive     bool          // 由等待协程在核心退出时置 false（Signal(nil) 在 Windows 上不可用）
	vpnDone      chan struct{} // 当前进程的退出信号：vpnStop 用它等待端口释放后再重启
	vpnStartedAt time.Time
	vpnLastBusy  time.Time
	vpnAutoStop  bool
)

func vpnRunning() bool {
	vpnMu.Lock()
	defer vpnMu.Unlock()
	return vpnProcess != nil && vpnAlive
}

func vpnStart(data map[string]any) error {
	vpnMu.Lock()
	if vpnProcess != nil && vpnAlive {
		vpnMu.Unlock()
		return nil
	}
	bin := vpnDetectBinary(data)
	if bin == "" {
		vpnMu.Unlock()
		return NewHTTPError(400, "未检测到 mihomo/clash 核心，请在配置中指定 binPath")
	}
	if !execNameRe.MatchString(bin) {
		vpnMu.Unlock()
		return NewHTTPError(400, "VPN 核心路径非法")
	}
	if validated, err := validateVPNBin(bin); err != nil {
		vpnMu.Unlock()
		return err
	} else if validated == "" {
		vpnMu.Unlock()
		return NewHTTPError(400, "未检测到 mihomo/clash 核心，请在配置中指定 binPath")
	}
	cfgPath := DataPath("vpn", "config.yaml")
	_ = os.MkdirAll(filepath.Dir(cfgPath), 0o700)
	if err := os.WriteFile(cfgPath, []byte(vpnCoreYAML(data)), 0o600); err != nil {
		vpnMu.Unlock()
		return err
	}
	cmd := exec.Command(bin, "-f", cfgPath)
	logPath := DataPath("vpn", "core.log")
	logFile, logErr := os.Create(logPath)
	if logErr != nil {
		logFile = nil
	}
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		// 启动失败时子进程并未继承 fd，父进程必须自己关闭，否则反复启停会泄漏句柄。
		if logFile != nil {
			_ = logFile.Close()
		}
		vpnMu.Unlock()
		return NewHTTPError(500, "启动 VPN 核心失败: "+err.Error())
	}
	// Start 成功后 fd 已由子进程继承；父进程这侧的句柄必须立即关闭，
	// 否则每启动一次核心就永久占用一个文件描述符。
	if logFile != nil {
		_ = logFile.Close()
	}
	proc := cmd.Process
	done := make(chan struct{})
	vpnProcess = proc
	vpnAlive = true
	vpnDone = done
	vpnStartedAt = time.Now()
	vpnLastBusy = time.Now()
	vpnAutoStop = false
	vpnMu.Unlock()
	// 等待协程负责回收进程并更新存活标记；指针比较避免旧核心退出时
	// 覆盖掉随后启动的新核心状态。
	go func() {
		_ = cmd.Wait()
		close(done)
		vpnMu.Lock()
		if vpnProcess == proc {
			vpnProcess = nil
			vpnAlive = false
			vpnDone = nil
		}
		vpnMu.Unlock()
	}()
	startVPNWatchdog()
	return nil
}

func vpnStop() {
	vpnMu.Lock()
	proc := vpnProcess
	done := vpnDone
	vpnProcess = nil
	vpnAlive = false
	vpnDone = nil
	vpnStartedAt = time.Time{}
	vpnAutoStop = false
	vpnMu.Unlock()
	if proc != nil {
		_ = proc.Kill()
	}
	// 必须等旧进程真正退出（监听端口释放）再允许重启：
	// 否则配置保存触发的重启会因 mixed-port/转发端口仍被占用而启动失败。
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}
}

// vpnRestart 按当前配置重启核心；stop 内部会等待旧进程退出，避免端口占用。
func vpnRestart(data map[string]any) error {
	vpnStop()
	return vpnStart(data)
}

var vpnWatchdogOnce sync.Once

// startVPNWatchdog 低占用看门狗：空闲超时自动停核、意外退出后限频自愈、首次请求唤醒。
func startVPNWatchdog() {
	vpnWatchdogOnce.Do(func() {
		go func() {
			for {
				time.Sleep(60 * time.Second)
				func() {
					defer func() { _ = recover() }()
					// VPN 插件被停用/卸载后，看门狗退出并停掉已运行的核心。
					if !pluginModuleActive("vpn") {
						vpnStop()
						return
					}
					data := loadVPN()
					if !boolOf(data["enabled"]) || !boolOf(data["lowPower"]) {
						return
					}
					vpnMu.Lock()
					running := vpnProcess != nil && vpnAlive
					lastBusy := vpnLastBusy
					idleMinutes := intOf(data["idleMinutes"])
					vpnMu.Unlock()
					if idleMinutes <= 0 {
						idleMinutes = 15
					}
					if !running {
						// 低占用模式下不主动拉起，等待 /api/vpn/wake 或面板首次请求唤醒。
						return
					}
					if vpnActiveConnections(data) > 0 {
						vpnMu.Lock()
						vpnLastBusy = time.Now()
						vpnMu.Unlock()
						return
					}
					if time.Since(lastBusy) >= time.Duration(idleMinutes)*time.Minute {
						vpnStop()
						vpnMu.Lock()
						vpnAutoStop = true
						vpnMu.Unlock()
						appendVPNLog("空闲 " + itoa(idleMinutes) + " 分钟，自动停止核心以节省资源")
					}
				}()
			}
		}()
	})
}

func vpnActiveConnections(data map[string]any) int {
	port := intOf(data["controllerPort"])
	if port <= 0 {
		return 0
	}
	secret := str(data["controllerSecret"])
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+itoa(port)+"/connections", nil)
	if err != nil {
		return 0
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0
	}
	var payload struct {
		Connections []any `json:"connections"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload) != nil {
		return 0
	}
	return len(payload.Connections)
}

func appendVPNLog(message string) {
	_ = os.MkdirAll(DataPath("vpn"), 0o700)
	f, err := os.OpenFile(DataPath("vpn", "core.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			log.Printf("graw: 关闭 VPN 日志文件失败: %v", cerr)
		}
	}()
	_, _ = f.WriteString("[" + time.Now().Format("2006-01-02 15:04:05") + "] " + message + "\n")
}

func registerVPNRoutes(a *App) {
	a.Get("/api/vpn", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadVPN()
		// 低占用模式：面板首次打开时按需唤醒核心。
		if boolOf(data["enabled"]) && boolOf(data["lowPower"]) && !vpnRunning() {
			go func(d map[string]any) { _ = vpnStart(d) }(data)
		}
		return WriteJSON(w, 200, map[string]any{"config": data, "status": vpnStatus(data)})
	})
	a.Get("/api/vpn/status", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadVPN()
		return WriteJSON(w, 200, vpnStatus(data))
	})
	a.Put("/api/vpn/config", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		var req map[string]any
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if err := validateVPNConfig(req); err != nil {
			return err
		}
		data := loadVPN()
		for _, key := range []string{"enabled", "portForward", "globalProxy", "lowPower", "idleMinutes",
			"mixedPort", "controllerPort", "controllerSecret", "binPath", "nodes", "forwards"} {
			if v, ok := req[key]; ok {
				if key == "binPath" {
					validated, err := validateVPNBin(str(v))
					if err != nil {
						return err
					}
					req[key] = validated
				}
				data[key] = req[key]
			}
		}
		if err := WriteJSONFile(DataPath("vpn.json"), data); err != nil {
			return err
		}
		warning := ""
		if boolOf(data["enabled"]) {
			// 核心已运行时必须重启才能让新节点/转发条目生效（Python 旧版同样
			// 在保存配置后先停再启）；vpnRestart 会等待旧进程退出释放端口。
			if err := vpnRestart(data); err != nil {
				warning = err.Error()
			}
		} else {
			vpnStop()
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "config": data, "status": vpnStatus(data), "warning": warning,
		})
	})
	a.Post("/api/vpn/start", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadVPN()
		if err := vpnStart(data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "status": vpnStatus(data)})
	})
	a.Post("/api/vpn/stop", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		vpnStop()
		data := loadVPN()
		return WriteJSON(w, 200, map[string]any{"ok": true, "status": vpnStatus(data)})
	})
	a.Post("/api/vpn/wake", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadVPN()
		err := vpnStart(data)
		started := err == nil
		detail := ""
		if err != nil {
			detail = err.Error()
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "started": started, "detail": detail, "status": vpnStatus(data),
		})
	})
	a.Post("/api/vpn/subtoken", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		data := loadVPN()
		token, terr := randomHexErr(32)
		if terr != nil {
			return NewHTTPError(500, "生成订阅令牌失败")
		}
		data["subToken"] = token
		if err := WriteJSONFile(DataPath("vpn.json"), data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true, "subToken": token})
	})
	a.Post("/api/vpn/detect", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{"binary": vpnDetectBinary(loadVPN())})
	})
	a.Get("/api/vpn/preview", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		// 返回原始 YAML：前端直接把响应文本显示在预览框，包成 JSON 会显示转义后的对象。
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, err := w.Write([]byte(vpnSubscriptionYAML(loadVPN())))
		return err
	})
	a.Get("/api/vpn/log", perm("vpn"), func(w http.ResponseWriter, r *http.Request) error {
		b, err := os.ReadFile(DataPath("vpn", "core.log"))
		if err != nil {
			return WriteJSON(w, 200, map[string]any{"log": ""})
		}
		s := string(b)
		if len(s) > 16000 {
			s = truncateTailStr(s, 16000)
		}
		return WriteJSON(w, 200, map[string]any{"log": s})
	})
	a.Get("/api/vpn/sub", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		if !pluginModuleActive("vpn") {
			return NewHTTPError(404, "模块「vpn」已拆分为插件，请先在应用商店「插件专区」安装并启用对应插件")
		}
		data := loadVPN()
		token := r.URL.Query().Get("token")
		if token == "" || data["subToken"] == "" || !hmac.Equal([]byte(token), []byte(str(data["subToken"]))) {
			return NewHTTPError(401, "订阅令牌无效")
		}
		// 拉取订阅视为一次「初次请求」：低占用模式下唤醒休眠核心（与 Python 旧版一致）。
		// 必须在令牌校验通过后触发，避免匿名请求反复拉起进程。
		if boolOf(data["enabled"]) && boolOf(data["lowPower"]) && !vpnRunning() {
			go func(d map[string]any) { _ = vpnStart(d) }(data)
		}
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, err := w.Write([]byte(vpnSubscriptionYAML(data)))
		return err
	})
}

// RestoreVPN 面板启动时按配置恢复 VPN 核心（低占用模式等待首次唤醒）。
// VPN 已拆分为插件：未安装/未启用时不做任何恢复动作。
func RestoreVPN() {
	if !pluginModuleActive("vpn") {
		return
	}
	data := loadVPN()
	if boolOf(data["enabled"]) && !boolOf(data["lowPower"]) {
		if err := vpnStart(data); err != nil {
			appendVPNLog("启动恢复失败: " + err.Error())
		}
	} else if boolOf(data["enabled"]) {
		startVPNWatchdog()
	}
}

// --- 站点 Git 自动部署 ---

func loadGitDeploys() []map[string]any {
	var data map[string]any
	_ = ReadJSON(DataPath("gitdeploy.json"), &data)
	items := []map[string]any{}
	if arr, ok := data["deploys"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				items = append(items, m)
			}
		}
	}
	return items
}

func saveGitDeploys(items []map[string]any) error {
	arr := []any{}
	for _, item := range items {
		arr = append(arr, item)
	}
	return WriteJSONFile(DataPath("gitdeploy.json"), map[string]any{"version": 1, "deploys": arr})
}

var gitDeployIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func findGitDeploy(id string) map[string]any {
	for _, d := range loadGitDeploys() {
		if str(d["id"]) == id {
			return d
		}
	}
	return nil
}

func validRepoURL(raw string) bool {
	low := strings.ToLower(raw)
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") ||
		strings.HasPrefix(low, "ssh://") || strings.HasPrefix(raw, "git@")
}

// validDeployDir 与 Python _DIR_RE 一致：Linux 绝对路径或 Windows 盘符路径。
func validDeployDir(dir string) bool {
	if strings.HasPrefix(dir, "/") {
		return true
	}
	return regexp.MustCompile(`^[A-Za-z]:[\\/]`).MatchString(dir)
}

// gitDeployPublic 对外脱敏：扁平字段 + 永不返回 token / secret 明文。
func gitDeployPublic(d map[string]any) map[string]any {
	source := mapOf(d["source"])
	repo := str(source["repo_url"])
	masked := repo
	if u, err := url.Parse(repo); err == nil && u.User != nil && u.User.String() != "" {
		u.User = url.User(u.User.Username())
		masked = u.String()
	}
	return map[string]any{
		"id": str(d["id"]), "name": str(d["name"]),
		"site_id": str(d["site_id"]), "site_name": str(d["site_name"]),
		"repo_url": masked, "branch": str(source["branch"]),
		"auth":       defaultString(str(source["auth"]), "none"),
		"has_token":  str(source["token"]) != "",
		"deploy_dir": str(d["deploy_dir"]), "node_id": defaultString(str(d["node_id"]), "local"),
		"has_secret": str(d["secret"]) != "", "notify": boolOfDefault(d["notify"], true),
		"status":   defaultString(str(d["status"]), "idle"),
		"last_run": mapOf(d["last_run"]),
	}
}

func setGitDeployStatus(id, status string, lastRun map[string]any) {
	items := loadGitDeploys()
	for _, d := range items {
		if str(d["id"]) != id {
			continue
		}
		d["status"] = status
		if lastRun != nil {
			d["last_run"] = lastRun
		}
		d["updated_at"] = time.Now().Format("2006-01-02 15:04:05")
	}
	_ = saveGitDeploys(items)
}

func deployGitRepo(d map[string]any) (bool, string, string) {
	dir := str(d["deploy_dir"])
	source := mapOf(d["source"])
	repo := str(source["repo_url"])
	branch := defaultString(str(source["branch"]), "main")
	if dir == "" || !validDeployDir(dir) || strings.Contains(dir, "\n") {
		return false, "部署目录必须是绝对路径", ""
	}
	nodeID := defaultString(str(d["node_id"]), localNodeID)
	cloneURL := repo
	if str(source["auth"]) == "token" && str(source["token"]) != "" && strings.HasPrefix(strings.ToLower(repo), "http") {
		if u, err := url.Parse(repo); err == nil {
			u.User = url.UserPassword("x-access-token", str(source["token"]))
			cloneURL = u.String()
		}
	}
	script := "set -e; mkdir -p " + shellQuote(dir) + "; cd " + shellQuote(dir) + "; " +
		"if [ -d .git ]; then git fetch --all --prune && git checkout " + shellQuote(branch) + " && git reset --hard origin/" + shellQuote(branch) + "; " +
		"else git clone --branch " + shellQuote(branch) + " --depth 1 " + shellQuote(cloneURL) + " .; fi; " +
		"if [ -x ./deploy.sh ]; then ./deploy.sh; fi; git rev-parse --short HEAD"
	stdout, stderr, code, err := runShellOnNode(nodeID, script, 600*time.Second)
	if err != nil || code != 0 {
		return false, strings.TrimSpace(stderr), ""
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	rev := ""
	if len(lines) > 0 {
		rev = cropText(strings.TrimSpace(lines[len(lines)-1]), 16)
	}
	return true, "", rev
}

// runGitDeploy 执行一次部署并写入任务中心 / 状态 / 通知。
func runGitDeploy(id string) (bool, string, map[string]any) {
	d := findGitDeploy(id)
	if d == nil {
		return false, "", nil
	}
	source := mapOf(d["source"])
	branch := defaultString(str(source["branch"]), "main")
	siteName := defaultString(str(d["site_name"]), defaultString(str(d["site_id"]), id))
	task := createTaskRecord(map[string]any{
		"name": "Git 部署 " + siteName + "@" + branch, "type": "gitdeploy",
		"target": str(d["deploy_dir"]), "title": "Git 部署 " + siteName + "@" + branch,
	})
	taskID := str(task["id"])
	appendTaskLog(taskID, map[string]any{"type": "log", "line": "开始部署：" + str(d["name"]) + "（" + siteName + " @ " + branch + "）"})
	appendTaskLog(taskID, map[string]any{"type": "log", "line": "目标目录：" + str(d["deploy_dir"]) + "（节点 " + str(d["node_id"]) + "）"})
	setGitDeployStatus(id, "running", nil)
	ok, detail, rev := deployGitRepo(d)
	now := time.Now().Format("2006-01-02 15:04:05")
	if ok {
		lastRun := map[string]any{"at": now, "ok": true, "rev": rev, "error": ""}
		setGitDeployStatus(id, "success", lastRun)
		updateTaskRecord(taskID, map[string]any{
			"status": "success", "finished_at": now, "result": map[string]any{"rev": rev},
		})
		appendTaskLog(taskID, map[string]any{"type": "log", "line": "部署成功"})
		if boolOfDefault(d["notify"], true) && PushAllFunc != nil {
			_, _ = PushAllFunc("站点《" + siteName + "》Git 部署成功（" + branch + "@" + defaultString(rev, "?") + "）")
		}
		return true, "", lastRun
	}
	lastRun := map[string]any{"at": now, "ok": false, "rev": "", "error": cropText(detail, 500)}
	setGitDeployStatus(id, "failed", lastRun)
	updateTaskRecord(taskID, map[string]any{"status": "failed", "finished_at": now, "error": detail})
	appendTaskLog(taskID, map[string]any{"type": "error", "message": detail})
	if boolOfDefault(d["notify"], true) && PushAllFunc != nil {
		_, _ = PushAllFunc("站点《" + siteName + "》Git 部署失败：" + cropText(detail, 200))
	}
	return false, detail, lastRun
}

func registerGitDeployRoutes(a *App) {
	a.Get("/api/gitdeploy", perm("gitdeploy"), func(w http.ResponseWriter, r *http.Request) error {
		deploys := []map[string]any{}
		for _, d := range loadGitDeploys() {
			deploys = append(deploys, gitDeployPublic(d))
		}
		return WriteJSON(w, 200, map[string]any{"deploys": deploys})
	})
	a.Post("/api/gitdeploy", perm("gitdeploy"), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Name      string         `json:"name"`
			SiteID    string         `json:"site_id"`
			RepoURL   string         `json:"repo_url"`
			Branch    string         `json:"branch"`
			Auth      string         `json:"auth"`
			Token     string         `json:"token"`
			Source    map[string]any `json:"source"`
			DeployDir string         `json:"deploy_dir"`
			NodeID    string         `json:"node_id"`
			Notify    *bool          `json:"notify"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		repo := req.RepoURL
		branch := req.Branch
		auth := req.Auth
		token := req.Token
		if req.Source != nil {
			if v := str(req.Source["repo_url"]); v != "" {
				repo = v
			}
			if v := str(req.Source["branch"]); v != "" {
				branch = v
			}
			if v := str(req.Source["auth"]); v != "" {
				auth = v
			}
			token = str(req.Source["token"])
		}
		repo = strings.TrimSpace(repo)
		branch = defaultString(strings.TrimSpace(branch), "main")
		if !validRepoURL(repo) {
			return NewHTTPError(400, "repo_url 格式非法（仅支持 http/https/ssh/git@）")
		}
		if !regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`).MatchString(branch) {
			return NewHTTPError(400, "branch 格式非法")
		}
		siteName := ""
		dir := strings.TrimSpace(req.DeployDir)
		for _, s := range mergedSites() {
			if str(s["id"]) == req.SiteID {
				siteName = str(s["name"])
				if dir == "" {
					dir = str(s["root"])
				}
			}
		}
		if dir == "" || !validDeployDir(dir) {
			return NewHTTPError(400, "deploy_dir 必须为绝对路径")
		}
		notify := true
		if req.Notify != nil {
			notify = *req.Notify
		}
		secret, secErr := randomHexErr(32)
		if secErr != nil {
			return NewHTTPError(500, "生成 Webhook 密钥失败")
		}
		rec := map[string]any{
			"id": randomHex(10), "name": defaultString(strings.TrimSpace(req.Name), "Git 部署"),
			"site_id": req.SiteID, "site_name": siteName,
			"source": map[string]any{
				"repo_url": repo, "branch": branch,
				"auth": defaultString(auth, "none"), "token": token,
			},
			"deploy_dir": dir, "node_id": defaultString(req.NodeID, "local"),
			"secret": secret, "notify": notify, "status": "idle",
			"last_run":   map[string]any{},
			"created_at": time.Now().Format("2006-01-02T15:04:05"),
			"updated_at": time.Now().Format("2006-01-02T15:04:05"),
		}
		if err := saveGitDeploys(append(loadGitDeploys(), rec)); err != nil {
			return err
		}
		resp := gitDeployPublic(rec)
		resp["secret_once"] = secret
		return WriteJSON(w, 200, resp)
	})
	a.Put("/api/gitdeploy/{deploy_id}", perm("gitdeploy"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "deploy_id")
		if !gitDeployIDRe.MatchString(id) {
			return NewHTTPError(400, "非法的部署 ID")
		}
		var req map[string]any
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		items := loadGitDeploys()
		for _, d := range items {
			if str(d["id"]) != id {
				continue
			}
			source := mapOf(d["source"])
			if v, ok := req["name"]; ok {
				d["name"] = cropText(strings.TrimSpace(str(v)), 64)
			}
			if v, ok := req["repo_url"]; ok {
				repo := strings.TrimSpace(str(v))
				if !validRepoURL(repo) {
					return NewHTTPError(400, "repo_url 格式非法")
				}
				source["repo_url"] = repo
			}
			if s, ok := req["source"].(map[string]any); ok {
				if v := str(s["repo_url"]); v != "" {
					if !validRepoURL(v) {
						return NewHTTPError(400, "repo_url 格式非法")
					}
					source["repo_url"] = v
				}
				if v := str(s["branch"]); v != "" {
					source["branch"] = v
				}
				if v, ok := s["auth"]; ok {
					source["auth"] = str(v)
				}
				if v, ok := s["token"]; ok {
					source["token"] = str(v)
				}
			}
			if v, ok := req["branch"]; ok {
				source["branch"] = str(v)
			}
			if v, ok := req["auth"]; ok {
				source["auth"] = str(v)
			}
			if v, ok := req["token"]; ok {
				source["token"] = str(v)
			}
			if !regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`).MatchString(str(source["branch"])) {
				return NewHTTPError(400, "branch 格式非法")
			}
			d["source"] = source
			if v, ok := req["deploy_dir"]; ok {
				dir := strings.TrimSpace(str(v))
				if dir == "" || !validDeployDir(dir) {
					return NewHTTPError(400, "deploy_dir 必须为绝对路径")
				}
				d["deploy_dir"] = dir
			}
			if v, ok := req["node_id"]; ok {
				d["node_id"] = str(v)
			}
			if v, ok := req["notify"]; ok {
				d["notify"] = boolOf(v)
			}
			secretOnce := ""
			if boolOf(req["reset_secret"]) {
				newSecret, secErr := randomHexErr(32)
				if secErr != nil {
					return NewHTTPError(500, "生成 Webhook 密钥失败")
				}
				d["secret"] = newSecret
				secretOnce = newSecret
			}
			d["updated_at"] = time.Now().Format("2006-01-02T15:04:05")
			resp := gitDeployPublic(d)
			resp["secret_once"] = secretOnce
			if err := saveGitDeploys(items); err != nil {
				return err
			}
			return WriteJSON(w, 200, resp)
		}
		return NewHTTPError(404, "部署不存在")
	})
	a.Delete("/api/gitdeploy/{deploy_id}", perm("gitdeploy"), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "deploy_id")
		if !gitDeployIDRe.MatchString(id) {
			return NewHTTPError(400, "非法的部署 ID")
		}
		items := loadGitDeploys()
		kept := []map[string]any{}
		for _, d := range items {
			if str(d["id"]) != id {
				kept = append(kept, d)
			}
		}
		if len(kept) == len(items) {
			return NewHTTPError(404, "部署不存在")
		}
		if err := saveGitDeploys(kept); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	// Go 1.22 ServeMux 不允许 /webhook/{id} 与 /{id}/trigger 两个 POST
	// 模式共存（路径优先级相同），合并为一个两段通配路由再分发。
	a.Post("/api/gitdeploy/{first}/{second}", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		first, second := PathParam(r, "first"), PathParam(r, "second")
		if first == "webhook" {
			return gitDeployWebhook(w, r, second)
		}
		if second == "trigger" {
			u, err := Authenticate(r, true)
			if err != nil {
				return err
			}
			if u.Role() != "admin" || !HasPerm(u, "gitdeploy") {
				return NewHTTPError(403, "需要 gitdeploy 模块权限")
			}
			return gitDeployTrigger(w, first)
		}
		return NewHTTPError(404, "Not Found")
	})
}

func gitDeployTrigger(w http.ResponseWriter, id string) error {
	if findGitDeploy(id) == nil {
		return NewHTTPError(404, "部署不存在")
	}
	ok, _, lastRun := runGitDeploy(id)
	if !ok {
		return WriteJSON(w, 200, map[string]any{
			"ok": false, "error": "部署失败，请查看任务中心日志", "last_run": lastRun,
		})
	}
	return WriteJSON(w, 200, map[string]any{"ok": true, "last_run": lastRun})
}

func gitDeployWebhook(w http.ResponseWriter, r *http.Request, id string) error {
	// Git 平台无面板登录态：按仓库密钥校验签名/令牌，且本路由不经 Agent 代理。
	if !gitDeployIDRe.MatchString(id) {
		return NewHTTPError(400, "非法的部署 ID")
	}
	d := findGitDeploy(id)
	if d == nil {
		return NewHTTPError(404, "部署不存在")
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	secret := str(d["secret"])
	if secret == "" {
		// 历史/手工数据可能没有 secret：空密钥的 HMAC 是任何人都能算出的，
		// 必须 fail-closed，不能把空 secret 当成合法签名密钥。
		return NewHTTPError(401, "签名校验失败")
	}
	ghSig := r.Header.Get("X-Hub-Signature-256")
	gitlabToken := r.Header.Get("X-Gitlab-Token")
	querySecret := r.URL.Query().Get("secret")
	verified := false
	if ghSig != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		expect := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		verified = hmac.Equal([]byte(expect), []byte(ghSig))
	}
	if !verified && gitlabToken != "" {
		verified = hmac.Equal([]byte(secret), []byte(gitlabToken))
	}
	if !verified && querySecret != "" {
		verified = hmac.Equal([]byte(secret), []byte(querySecret))
	}
	if !verified {
		return NewHTTPError(401, "签名校验失败")
	}
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	ref := str(payload["ref"])
	if ref == "" {
		ref = str(payload["head"])
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if idx := strings.LastIndex(branch, "/"); idx >= 0 && !strings.HasPrefix(ref, "refs/heads/") {
		branch = branch[idx+1:]
	}
	if branch == "" {
		// 非 push 事件（如 GitHub 创建 Webhook 时的 ping）没有 ref，不能触发部署。
		return WriteJSON(w, 200, map[string]any{"ok": true, "skipped": true, "reason": "未识别到分支信息（非 push 事件）"})
	}
	want := defaultString(str(mapOf(d["source"])["branch"]), "main")
	if branch != want {
		return WriteJSON(w, 200, map[string]any{"ok": true, "skipped": true, "reason": "branch 不匹配"})
	}
	if ok, _, _ := runGitDeploy(id); !ok {
		return WriteJSON(w, 200, map[string]any{"ok": false, "error": "部署失败，请查看任务中心日志"})
	}
	return WriteJSON(w, 200, map[string]any{"ok": true})
}
