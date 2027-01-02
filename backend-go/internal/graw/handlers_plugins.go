package graw

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// 插件开放协议（GPOP）：与 Python plugin_protocol.py / routers/plugins.py 对齐。
// 注册表结构：{ "api_version": 1, "enabled": true, "plugins": { <id>: {...} } }

const (
	pluginAPIVersion     = 1
	pluginDefaultPanel   = "http://127.0.0.1:8000"
	pluginMaxConfigBytes = 64 * 1024
)

var (
	pluginIDRe      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	pluginVersionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
	pluginCaps      = []string{"panel_info", "notify", "audit", "config"}
)

// 面板插件（kind=panel）的模块白名单：这些能力已从内核拆分为按需安装的插件。
// 插件记录里 module 字段命中这里时，安装/启用后对应模块的路由与前端入口才会生效。
var pluginPanelModules = map[string]bool{
	"frp": true, "vpn": true, "netmap": true, "ai": true, "foxcode": true,
}

// pluginPanelModuleList 返回允许的面板插件模块 key（按字母序），用于错误提示。
func pluginPanelModuleList() []string {
	out := make([]string, 0, len(pluginPanelModules))
	for m := range pluginPanelModules {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

func pluginKindOf(rec map[string]any) string {
	if rec == nil {
		return "app"
	}
	if k := strings.TrimSpace(str(rec["kind"])); k == "panel" {
		return "panel"
	}
	return "app"
}

// pluginModuleActive 判断某个面板插件模块是否已安装且启用。
// 总开关关闭时所有面板插件一律视为未启用（与「关闭插件后不加载插件代码」一致）。
func pluginModuleActive(module string) bool {
	if !pluginPanelModules[module] || !pluginFeatureEnabled() {
		return false
	}
	for _, rec := range pluginRecords(loadPluginStore()) {
		if pluginKindOf(rec) == "panel" && str(rec["module"]) == module && boolOf(rec["enabled"]) {
			return true
		}
	}
	return false
}

// pluginEnabledModules 返回当前已启用的面板插件模块 key 列表（按字母序）。
func pluginEnabledModules() []string {
	out := []string{}
	if !pluginFeatureEnabled() {
		return out
	}
	seen := map[string]bool{}
	for _, rec := range pluginRecords(loadPluginStore()) {
		if pluginKindOf(rec) != "panel" || !boolOf(rec["enabled"]) {
			continue
		}
		m := str(rec["module"])
		if pluginPanelModules[m] && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// pluginBlockedModule 检查路由声明的模块权限中是否有「已拆分为插件但尚未安装/启用」的模块。
// 返回被拦截的模块 key，供 route() 统一返回可读提示。
func pluginBlockedModule(modules []string) (string, bool) {
	for _, m := range modules {
		if pluginPanelModules[m] && !pluginModuleActive(m) {
			return m, true
		}
	}
	return "", false
}

func pluginCapabilityKnown(c string) bool {
	for _, cap := range pluginCaps {
		if cap == c {
			return true
		}
	}
	return false
}

func pluginDefaultStore() map[string]any {
	return map[string]any{
		"api_version": pluginAPIVersion, "enabled": true, "plugins": map[string]any{},
	}
}

// loadPluginStore 读取注册表；兼容旧 Go 版的数组结构并自动迁移为字典。
func loadPluginStore() map[string]any {
	data := pluginDefaultStore()
	_ = ReadJSON(DataPath("plugins.json"), &data)
	if data == nil {
		data = pluginDefaultStore()
	}
	if data["api_version"] == nil {
		data["api_version"] = pluginAPIVersion
	}
	if _, ok := data["enabled"]; !ok {
		data["enabled"] = true
	}
	switch plugins := data["plugins"].(type) {
	case map[string]any:
		data["plugins"] = plugins
	case []any:
		migrated := map[string]any{}
		for _, item := range plugins {
			if m, ok := item.(map[string]any); ok && str(m["id"]) != "" {
				migrated[str(m["id"])] = m
			}
		}
		data["plugins"] = migrated
	default:
		data["plugins"] = map[string]any{}
	}
	return data
}

func savePluginStore(data map[string]any) error {
	return WriteJSONFile(DataPath("plugins.json"), data)
}

func pluginFeatureEnabled() bool {
	return boolOfDefault(loadPluginStore()["enabled"], true)
}

func pluginRecords(data map[string]any) []map[string]any {
	plugins := mapOf(data["plugins"])
	ids := make([]string, 0, len(plugins))
	for id := range plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []map[string]any{}
	for _, id := range ids {
		if m, ok := plugins[id].(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func getPluginRecord(id string) map[string]any {
	plugins := mapOf(loadPluginStore()["plugins"])
	if m, ok := plugins[id].(map[string]any); ok {
		return m
	}
	return nil
}

func updatePluginRecord(id string, fields map[string]any) map[string]any {
	data := loadPluginStore()
	plugins := mapOf(data["plugins"])
	rec, ok := plugins[id].(map[string]any)
	if !ok {
		return nil
	}
	for k, v := range fields {
		if k == "id" || k == "token_hash" {
			continue
		}
		rec[k] = v
	}
	_ = savePluginStore(data)
	return rec
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// randomTokenURLSafe 生成插件令牌。熵源失败必须返回错误：继续返回全零缓冲区
// 会产出可预测的令牌，等同于插件鉴权被绕过。
func randomTokenURLSafe() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// --- 公共记录 ---

func pluginPublic(rec map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range rec {
		if k == "token_hash" || k == "manifest" {
			continue
		}
		out[k] = v
	}
	// 兼容旧记录：缺省 kind 视为 app 插件。
	if _, ok := out["kind"]; !ok {
		out["kind"] = "app"
	}
	manifest := mapOf(rec["manifest"])
	if env, ok := manifest["env"]; ok {
		out["env"] = env
	}
	hasCompose := false
	if compose := str(rec["compose_file"]); compose != "" {
		root, _ := filepath.Abs(DataPath())
		cand, err := filepath.Abs(compose)
		if err == nil && (cand == root || strings.HasPrefix(cand, root+string(os.PathSeparator))) {
			hasCompose = Exists(compose)
		}
	}
	out["has_compose"] = hasCompose
	return out
}

// --- 清单校验 ---

func validatePluginManifest(raw map[string]any) (map[string]any, error) {
	if raw == nil {
		return nil, NewHTTPError(400, "插件清单必须是 YAML/JSON 对象")
	}
	apiVersion := pluginAPIVersion
	if v, ok := raw["api_version"]; ok && v != nil {
		n, ok := toIntStrict(v)
		if !ok {
			return nil, NewHTTPError(400, "api_version 必须是整数")
		}
		if n > pluginAPIVersion {
			return nil, NewHTTPError(400, "插件协议版本过新（清单 "+itoa(n)+" > 面板支持 "+itoa(pluginAPIVersion)+"）")
		}
		apiVersion = n
	}
	manifest := map[string]any{}
	for _, f := range []string{"id", "name", "version", "description"} {
		val := strings.TrimSpace(str(raw[f]))
		if val == "" {
			return nil, NewHTTPError(400, "插件清单缺少必填字段: "+f)
		}
		if len(val) > 2000 {
			return nil, NewHTTPError(400, "字段 "+f+" 过长")
		}
		manifest[f] = val
	}
	pid := str(manifest["id"])
	if !pluginIDRe.MatchString(pid) {
		return nil, NewHTTPError(400, "插件 ID 只能包含英文字母 / 数字 / _ / - / .，且必须以字母或数字开头")
	}
	if !pluginVersionRe.MatchString(str(manifest["version"])) {
		return nil, NewHTTPError(400, "version 只能包含英文字母 / 数字 / . / _ / + / -")
	}
	for _, f := range []string{"author", "category", "homepage"} {
		if val := strings.TrimSpace(str(raw[f])); val != "" {
			manifest[f] = cropText(val, 2000)
		}
	}
	if src := strings.TrimSpace(str(raw["source"])); strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		manifest["source"] = cropText(src, 2048)
	}
	if composeURL := strings.TrimSpace(str(raw["compose_url"])); strings.HasPrefix(composeURL, "http://") || strings.HasPrefix(composeURL, "https://") {
		manifest["compose_url"] = cropText(composeURL, 2048)
	}
	// 插件类型：app（默认，Docker Compose 应用）或 panel（面板内置能力插件）。
	kind := strings.TrimSpace(str(raw["kind"]))
	if kind == "" {
		kind = "app"
	}
	if kind != "app" && kind != "panel" {
		return nil, NewHTTPError(400, "kind 仅支持 app / panel")
	}
	manifest["kind"] = kind
	if kind == "panel" {
		module := strings.TrimSpace(str(raw["module"]))
		if !pluginPanelModules[module] {
			return nil, NewHTTPError(400, "panel 插件缺少合法的 module 字段（可选："+strings.Join(pluginPanelModuleList(), "/")+"）")
		}
		manifest["module"] = module
	}
	if tagsRaw, ok := raw["tags"]; ok {
		if arr, ok := tagsRaw.([]any); ok {
			tags := []any{}
			for _, t := range arr {
				if s := strings.TrimSpace(str(t)); s != "" && len(s) <= 64 {
					tags = append(tags, s)
				}
			}
			if len(tags) > 0 {
				manifest["tags"] = tags
			}
		}
	}
	if icon := strings.TrimSpace(str(raw["icon"])); icon != "" && len(icon) <= 128 {
		manifest["icon"] = cropText(icon, 128)
	}
	caps := []any{}
	if rawCaps, ok := raw["capabilities"]; ok && rawCaps != nil {
		arr, ok := rawCaps.([]any)
		if !ok {
			return nil, NewHTTPError(400, "capabilities 必须是字符串列表")
		}
		for _, c := range arr {
			if cs, ok := c.(string); ok && pluginCapabilityKnown(cs) {
				caps = append(caps, cs)
			}
		}
	}
	manifest["capabilities"] = caps
	if entryRaw, ok := raw["entry"]; ok {
		if entry, ok := entryRaw.(map[string]any); ok {
			clean := map[string]any{}
			if svc := strings.TrimSpace(str(entry["service"])); svc != "" {
				clean["service"] = cropText(svc, 128)
			}
			if p, ok := toIntStrict(entry["port"]); ok && p >= 1 && p <= 65535 {
				clean["port"] = p
			}
			if path := str(entry["path"]); strings.HasPrefix(path, "/") {
				clean["path"] = cropText(path, 512)
			}
			if len(clean) > 0 {
				manifest["entry"] = clean
			}
		}
	}
	if envRaw, ok := raw["env"]; ok {
		if arr, ok := envRaw.([]any); ok {
			cleanEnvs := []any{}
			for _, item := range arr {
				e, ok := item.(map[string]any)
				if !ok {
					continue
				}
				name := strings.TrimSpace(str(e["name"]))
				if name == "" || len(name) > 128 {
					continue
				}
				cleanEnvs = append(cleanEnvs, map[string]any{
					"name": name, "default": cropText(str(e["default"]), 512),
					"desc": cropText(str(e["desc"]), 512),
				})
			}
			if len(cleanEnvs) > 0 {
				manifest["env"] = cleanEnvs
			}
		}
	}
	manifest["api_version"] = apiVersion
	return manifest, nil
}

func toIntStrict(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), n == float64(int(n))
	case json.Number:
		i, err := n.Int64()
		return int(i), err == nil
	}
	return 0, false
}

func cropText(s string, max int) string {
	if len(s) > max {
		return truncateStr(s, max)
	}
	return s
}

// --- 本地示例插件 ---

func localPluginRoots() []string {
	roots := []string{}
	if d := appStoreDir(); d != "" {
		roots = append(roots, filepath.Join(d, "plugins"))
		if parent := filepath.Dir(d); parent != "" {
			roots = append(roots, filepath.Join(parent, "plugin-examples"))
		}
	}
	roots = append(roots, "plugin-examples")
	return roots
}

func readLocalManifest(pluginID string) (string, string, bool) {
	if !pluginIDRe.MatchString(pluginID) {
		return "", "", false
	}
	for _, root := range localPluginRoots() {
		pdir := filepath.Join(root, pluginID)
		b, err := os.ReadFile(filepath.Join(pdir, "plugin.yml"))
		if err == nil {
			abs, _ := filepath.Abs(pdir)
			return string(b), abs, true
		}
	}
	return "", "", false
}

func findLocalCompose(pdir string) (string, error) {
	for _, name := range []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml"} {
		p := filepath.Join(pdir, name)
		if Exists(p) {
			return p, nil
		}
	}
	return "", NewHTTPError(404, "本地插件目录缺少 docker-compose.yml: "+pdir)
}

func localPluginExamples() []map[string]any {
	found := map[string]bool{}
	for _, root := range localPluginRoots() {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				found[e.Name()] = true
			}
		}
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := []map[string]any{}
	for _, id := range ids {
		out = append(out, map[string]any{"id": id})
	}
	return out
}

// --- 安装 ---

type pluginInstallRequest struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	PanelURL string `json:"panel_url"`
	Port     int    `json:"port"`
	Pull     *bool  `json:"pull"`
	Restart  string `json:"restart"`
}

func injectPluginEnv(services map[string]any, entrySvc, pid, token, panelURL string) {
	svc, ok := services[entrySvc].(map[string]any)
	if !ok {
		return
	}
	envs := map[string]string{
		"GRAW_PLUGIN_ID": pid, "GRAW_PLUGIN_TOKEN": token,
		"GRAW_PANEL_URL": panelURL, "GRAW_PLUGIN_API_VERSION": itoa(pluginAPIVersion),
	}
	switch env := svc["environment"].(type) {
	case map[string]any:
		for k, v := range envs {
			env[k] = v
		}
	case []any:
		existing := map[string]bool{}
		for _, item := range env {
			existing[strings.SplitN(str(item), "=", 2)[0]] = true
		}
		keys := make([]string, 0, len(envs))
		for k := range envs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !existing[k] {
				env = append(env, k+"="+envs[k])
			}
		}
		svc["environment"] = env
	default:
		svc["environment"] = envs
	}
}

func applyPluginPort(svc map[string]any, external int) {
	if svc == nil {
		return
	}
	ports, ok := svc["ports"].([]any)
	if !ok {
		svc["ports"] = []any{itoa(external) + ":" + itoa(external)}
		return
	}
	svc["ports"] = append(ports, itoa(external)+":"+itoa(external))
}

func openPluginFirewallPort(port int, pluginID string) {
	rule := map[string]any{
		"id": randomHex(8), "port": port, "protocol": "tcp", "action": "allow",
		"comment": "插件 " + pluginID, "created_at": nowISO(),
	}
	addPortRule(rule)
	data := loadFirewall()
	data["port_rules"] = append(firewallRules(data, "port_rules"), rule)
	_ = saveFirewall(data)
}

// installPanelPlugin 安装/启用一个面板内置能力插件（kind=panel）。
// 不创建容器、不写 compose，只登记注册表；模块路由与前端入口由注册表状态门控。
func installPanelPlugin(pid string, manifest map[string]any, req pluginInstallRequest) (map[string]any, error) {
	module := str(manifest["module"])
	if !pluginPanelModules[module] {
		return nil, NewHTTPError(400, "panel 插件缺少合法的 module 字段")
	}
	panelURL := strings.TrimRight(strings.TrimSpace(req.PanelURL), "/")
	if panelURL != "" && !strings.HasPrefix(panelURL, "http://") && !strings.HasPrefix(panelURL, "https://") {
		return nil, NewHTTPError(400, "panel_url 必须是 http/https 地址")
	}
	token, err := randomTokenURLSafe()
	if err != nil {
		return nil, NewHTTPError(500, "生成插件令牌失败")
	}
	data := loadPluginStore()
	plugins := mapOf(data["plugins"])
	// 同一模块只允许一个已安装插件提供，避免两个插件争抢同一模块入口。
	for id, raw := range plugins {
		rec, ok := raw.(map[string]any)
		if !ok || id == pid {
			continue
		}
		if pluginKindOf(rec) == "panel" && str(rec["module"]) == module {
			return nil, NewHTTPError(400, "模块 "+module+" 已由插件 "+id+" 提供，请先卸载")
		}
	}
	record := map[string]any{
		"id": pid, "name": str(manifest["name"]), "version": str(manifest["version"]),
		"api_version": intOf(manifest["api_version"]),
		"author":      str(manifest["author"]), "description": str(manifest["description"]),
		"category": str(manifest["category"]), "capabilities": manifest["capabilities"],
		"manifest": manifest, "token_hash": hashToken(token),
		"kind": "panel", "module": module,
		"port": nil, "enabled": true, "status": "running", "installed_at": nowISO(),
	}
	plugins[pid] = record
	data["plugins"] = plugins
	if err := savePluginStore(data); err != nil {
		return nil, err
	}
	AuditRecord("安装面板插件", "plugin:"+pid, "", "模块 "+module+" 已启用")
	return map[string]any{
		"ok": true, "plugin": pluginPublic(record), "token": token,
		"kind": "panel", "module": module, "panel_url": panelURL, "warnings": []any{},
	}, nil
}

// pluginList 从商店索引数据中取出插件专区的插件列表。
func pluginList(data map[string]any) []map[string]any {
	out := []map[string]any{}
	if arr, ok := data["plugins"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

// mergePluginInstalled 给商店插件条目补充本机安装状态（installed/enabled/status）。
func mergePluginInstalled(entries []map[string]any) []map[string]any {
	records := map[string]map[string]any{}
	for _, rec := range pluginRecords(loadPluginStore()) {
		records[str(rec["id"])] = rec
	}
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		item := map[string]any{}
		for k, v := range entry {
			item[k] = v
		}
		id := str(item["id"])
		item["installed"] = false
		item["enabled"] = false
		if rec := records[id]; rec != nil {
			item["installed"] = true
			item["enabled"] = boolOf(rec["enabled"])
			item["status"] = str(rec["status"])
			item["installed_at"] = rec["installed_at"]
			if k := str(rec["kind"]); k != "" {
				item["kind"] = k
			}
			if m := str(rec["module"]); m != "" {
				item["module"] = m
			}
		}
		out = append(out, item)
	}
	return out
}

// localPluginCatalog 扫描本地插件目录（app-store/plugins/<id>/plugin.yml）生成目录条目，
// 供索引里没有 plugins 字段（旧索引 / 本地调试）时兜底。
func localPluginCatalog() []map[string]any {
	seen := map[string]bool{}
	out := []map[string]any{}
	for _, root := range localPluginRoots() {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			id := e.Name()
			if seen[id] {
				continue
			}
			b, err := os.ReadFile(filepath.Join(root, id, "plugin.yml"))
			if err != nil {
				continue
			}
			var raw map[string]any
			if err := yaml.Unmarshal(b, &raw); err != nil {
				continue
			}
			manifest, err := validatePluginManifest(raw)
			if err != nil {
				continue
			}
			seen[id] = true
			entry := map[string]any{
				"id": str(manifest["id"]), "name": str(manifest["name"]),
				"description": str(manifest["description"]), "category": str(manifest["category"]),
				"version": str(manifest["version"]), "author": str(manifest["author"]),
				"homepage": str(manifest["homepage"]), "source": str(manifest["source"]),
				"kind": str(manifest["kind"]), "module": str(manifest["module"]),
				"tags": manifest["tags"],
				"icon": "/api/appstore/icons/" + str(manifest["id"]),
			}
			if entry["tags"] == nil {
				entry["tags"] = []any{}
			}
			out = append(out, entry)
		}
	}
	sort.Slice(out, func(i, j int) bool { return str(out[i]["id"]) < str(out[j]["id"]) })
	return out
}

// pluginCatalog 汇总商店索引中的插件专区列表并合并安装状态。
func pluginCatalog() (string, []map[string]any) {
	source := "local"
	entries := []map[string]any{}
	if src, data, _, err := loadAppIndex(false); err == nil && data != nil {
		if p := pluginList(data); len(p) > 0 {
			entries = p
			source = src
		}
	}
	if len(entries) == 0 {
		entries = localPluginCatalog()
	}
	for _, entry := range entries {
		entry["icon"] = "/api/appstore/icons/" + str(entry["id"])
	}
	// 合并通过 GitHub 连接的社区插件源（按插件 id 去重，官方商店条目优先）。
	entries = mergeCommunityPlugins(entries)
	return source, mergePluginInstalled(entries)
}

func installPlugin(req pluginInstallRequest) (map[string]any, error) {
	pid := strings.TrimSpace(req.ID)
	if !pluginIDRe.MatchString(pid) {
		return nil, NewHTTPError(400, "插件 ID 只能包含英文字母 / 数字 / _ / - / .，且必须以字母或数字开头")
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "local"
	}
	var ymlText, pdir, baseURL, sourceType string
	ghRepo, ghRef, isGitHub, ghErr := parseGitHubInstallSource(source)
	if ghErr != nil {
		return nil, ghErr
	}
	switch {
	case isGitHub:
		// GitHub 仓库插件源：直接拉取仓库根目录 plugin.yml 作为清单。
		text, manifestURL, _, err := resolveGitHubPluginManifest(ghRepo, ghRef)
		if err != nil {
			return nil, err
		}
		ymlText, baseURL, sourceType = text, manifestURL, "remote"
	case source == "local" || strings.HasPrefix(source, "local:"):
		lookID := pid
		if strings.Contains(source, ":") {
			lookID = strings.TrimSpace(strings.SplitN(source, ":", 2)[1])
		}
		text, dir, ok := readLocalManifest(lookID)
		if !ok {
			return nil, NewHTTPError(404, "本地示例插件不存在: "+lookID)
		}
		ymlText, pdir, sourceType = text, dir, "local"
	case strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://"):
		text, err := fetchAppURL(source, 30*time.Second, 4<<20)
		if err != nil {
			return nil, err
		}
		ymlText, baseURL, sourceType = text, source, "remote"
	default:
		dirSource := cleanHostView(source)
		if !IsDir(dirSource) {
			return nil, NewHTTPError(400, "非法 source: "+source)
		}
		b, err := os.ReadFile(filepath.Join(dirSource, "plugin.yml"))
		if err != nil {
			return nil, NewHTTPError(404, "目录缺少 plugin.yml: "+source)
		}
		ymlText, pdir, sourceType = string(b), dirSource, "dir"
	}

	var raw map[string]any
	if err := yaml.Unmarshal([]byte(ymlText), &raw); err != nil {
		return nil, NewHTTPError(400, "插件清单解析失败: "+err.Error())
	}
	manifest, err := validatePluginManifest(raw)
	if err != nil {
		return nil, err
	}
	if str(manifest["id"]) != pid {
		return nil, NewHTTPError(400, "清单 ID 不一致: "+str(manifest["id"])+" != "+pid)
	}
	// 面板插件（kind=panel）：能力已内置在面板，只是按插件方式安装/启停，无需 Docker Compose。
	if str(manifest["kind"]) == "panel" {
		return installPanelPlugin(pid, manifest, req)
	}

	var composeText string
	if sourceType == "remote" {
		composeURL := str(manifest["compose_url"])
		if composeURL == "" {
			base := baseURL
			if idx := strings.LastIndex(baseURL, "/"); idx >= 0 {
				base = baseURL[:idx]
			}
			composeURL = base + "/docker-compose.yml"
		}
		composeText, err = fetchAppURL(composeURL, 60*time.Second, 4<<20)
		if err != nil {
			return nil, err
		}
	} else {
		composePath, cerr := findLocalCompose(pdir)
		if cerr != nil {
			return nil, cerr
		}
		b, rerr := os.ReadFile(composePath)
		if rerr != nil {
			return nil, NewHTTPError(500, "读取 docker-compose.yml 失败")
		}
		composeText = string(b)
	}

	var cdata map[string]any
	if err := yaml.Unmarshal([]byte(composeText), &cdata); err != nil {
		return nil, NewHTTPError(400, "docker-compose.yml 解析失败: "+err.Error())
	}
	services, ok := cdata["services"].(map[string]any)
	if cdata == nil || !ok || len(services) == 0 {
		return nil, NewHTTPError(400, "docker-compose.yml 缺少 services 定义")
	}

	entrySvc := ""
	if entry := mapOf(manifest["entry"]); entry != nil {
		entrySvc = strings.TrimSpace(str(entry["service"]))
	}
	if entrySvc == "" || services[entrySvc] == nil {
		ids := make([]string, 0, len(services))
		for id := range services {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		if len(ids) > 0 {
			entrySvc = ids[0]
		}
	}
	if entrySvc == "" {
		return nil, NewHTTPError(400, "compose 中没有可用的服务定义")
	}

	token, err := randomTokenURLSafe()
	if err != nil {
		return nil, NewHTTPError(500, "生成插件令牌失败")
	}
	panelURL := strings.TrimRight(strings.TrimSpace(req.PanelURL), "/")
	if panelURL == "" {
		panelURL = pluginDefaultPanel
	}
	if !strings.HasPrefix(panelURL, "http://") && !strings.HasPrefix(panelURL, "https://") {
		return nil, NewHTTPError(400, "panel_url 必须是 http/https 地址")
	}
	injectPluginEnv(services, entrySvc, pid, token, panelURL)

	port := req.Port
	if port == 0 {
		port = intOf(mapOf(manifest["entry"])["port"])
	}
	if port > 0 {
		if svc, ok := services[entrySvc].(map[string]any); ok {
			setServiceEnv(svc, "GRAW_ENTRY_PORT", itoa(port))
			applyPluginPort(svc, port)
		}
		openPluginFirewallPort(port, pid)
	}
	restart := req.Restart
	if !validRestartPolicies[restart] {
		restart = "always"
	}
	for _, raw := range services {
		if svc, ok := raw.(map[string]any); ok {
			svc["restart"] = restart
		}
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(cdata); err != nil {
		return nil, NewHTTPError(500, "docker-compose.yml 序列化失败: "+err.Error())
	}
	_ = enc.Close()

	projectDir := DataPath("plugins", pid)
	if err := EnsureDir(projectDir); err != nil {
		return nil, err
	}
	composePath := filepath.Join(projectDir, "docker-compose.yml")
	if err := os.WriteFile(composePath, buf.Bytes(), 0o600); err != nil {
		return nil, err
	}
	enginePath := HostVisiblePath(composePath)
	pull := true
	if req.Pull != nil {
		pull = *req.Pull
	}
	if pull {
		_ = dockerRun(1800*time.Second, "compose", "-f", enginePath, "pull")
	}
	_ = dockerRun(1800*time.Second, "compose", "-f", enginePath, "up", "-d", "--remove-orphans")

	record := map[string]any{
		"id": pid, "name": str(manifest["name"]), "version": str(manifest["version"]),
		"api_version": intOf(manifest["api_version"]),
		"author":      str(manifest["author"]), "description": str(manifest["description"]),
		"category": str(manifest["category"]), "capabilities": manifest["capabilities"],
		"manifest": manifest, "token_hash": hashToken(token), "compose_file": composePath,
		"port": nil, "enabled": true, "status": "running", "installed_at": nowISO(),
	}
	if port > 0 {
		record["port"] = port
	}
	data := loadPluginStore()
	mapOf(data["plugins"])[pid] = record
	if err := savePluginStore(data); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok": true, "plugin": pluginPublic(record), "token": token,
		"entry_service": entrySvc, "panel_url": panelURL,
		"compose_file": composePath, "warnings": []any{},
	}, nil
}

// --- 插件 compose 操作 ---

func pluginEnginePath(rec map[string]any) (string, error) {
	compose := str(rec["compose_file"])
	root, _ := filepath.Abs(DataPath())
	cand, err := filepath.Abs(compose)
	if compose == "" || err != nil || !(cand == root || strings.HasPrefix(cand, root+string(os.PathSeparator))) {
		return "", NewHTTPError(400, "插件缺少 compose 文件: "+str(rec["id"]))
	}
	if !Exists(compose) {
		return "", NewHTTPError(400, "插件缺少 compose 文件: "+str(rec["id"]))
	}
	return HostVisiblePath(compose), nil
}

func requirePluginCompose(id string) (map[string]any, string, error) {
	rec := getPluginRecord(id)
	if rec == nil {
		return nil, "", NewHTTPError(404, "插件不存在: "+id)
	}
	enginePath, err := pluginEnginePath(rec)
	if err != nil {
		return nil, "", err
	}
	return rec, enginePath, nil
}

func cropHTTPDetail(text string) string {
	text = strings.TrimSpace(text)
	if len(text) > 2000 {
		return truncateTailStr(text, 2000)
	}
	return text
}

// --- 路由 ---

func registerPluginRoutes(a *App) {
	// 总开关路由始终注册（关闭后仍可重新打开，需重启生效）
	a.Get("/api/plugins/settings", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{
			"enabled": pluginFeatureEnabled(), "api_version": pluginAPIVersion,
			"capabilities": pluginCaps, "restart_required": true,
		})
	})
	a.Put("/api/plugins/settings", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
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
		data := loadPluginStore()
		data["enabled"] = enabled
		if err := savePluginStore(data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "enabled": enabled, "restart_required": true,
			"hint": "插件开关修改后需重启面板生效",
		})
	})

	// 当前已启用的面板插件模块：登录即可读取（前端据此决定是否展示插件化功能入口）。
	// 总开关关闭时返回空列表，不暴露任何插件能力。
	a.Get("/api/plugins/enabled", loginOnly(), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{
			"modules": pluginEnabledModules(), "plugin_enabled": pluginFeatureEnabled(),
		})
	})

	// 关闭插件功能时不加载业务路由（重启后完全生效，与 Python 一致）
	if !pluginFeatureEnabled() {
		return
	}

	a.Get("/api/plugins/catalog", perm("appstore"), func(w http.ResponseWriter, r *http.Request) error {
		if refresh := strings.TrimSpace(r.URL.Query().Get("refresh")); refresh == "1" || strings.EqualFold(refresh, "true") {
			clearPluginSourceCache()
		}
		source, plugins := pluginCatalog()
		return WriteJSON(w, 200, map[string]any{
			"source": source, "count": len(plugins), "plugins": plugins,
		})
	})
	// 社区插件源（GitHub 连接）：列表 / 连接 / 断开 / 刷新 / 图标同源提供。
	registerPluginSourceRoutes(a)
	a.Get("/api/plugins/protocol", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{
			"api_version": pluginAPIVersion, "capabilities": pluginCaps,
			"name": "Graw Plugin Open Protocol", "local_examples": localPluginExamples(),
		})
	})
	a.Get("/api/plugins", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		records := pluginRecords(loadPluginStore())
		out := []map[string]any{}
		for _, rec := range records {
			out = append(out, pluginPublic(rec))
		}
		return WriteJSON(w, 200, map[string]any{
			"api_version": pluginAPIVersion, "count": len(out), "plugins": out,
		})
	})
	a.Get("/api/plugins/{plugin_id}", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "plugin_id")
		rec := getPluginRecord(id)
		if rec == nil {
			return NewHTTPError(404, "插件不存在: "+id)
		}
		return WriteJSON(w, 200, pluginPublic(rec))
	})
	a.Post("/api/plugins/install", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		var req pluginInstallRequest
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		res, err := installPlugin(req)
		if err != nil {
			return err
		}
		return WriteJSON(w, 200, res)
	})
	pluginComposeAction := func(action string, status string, enabled bool) func(http.ResponseWriter, *http.Request) error {
		return func(w http.ResponseWriter, r *http.Request) error {
			id := PathParam(r, "plugin_id")
			rec := getPluginRecord(id)
			if rec == nil {
				return NewHTTPError(404, "插件不存在: "+id)
			}
			// 面板插件没有容器：启停即切换注册表里的 enabled/status，模块路由立即生效。
			if pluginKindOf(rec) == "panel" {
				updatePluginRecord(id, map[string]any{"status": status, "enabled": enabled})
				return WriteJSON(w, 200, map[string]any{
					"ok": true, "plugin_id": id, "kind": "panel", "enabled": enabled,
				})
			}
			_, enginePath, err := requirePluginCompose(id)
			if err != nil {
				return err
			}
			res := dockerRun(300*time.Second, "compose", "-f", enginePath, action)
			if res.Code != 0 {
				detail := strings.TrimSpace(res.Stderr)
				if detail == "" {
					detail = strings.TrimSpace(res.Stdout)
				}
				if detail == "" {
					detail = "compose " + action + " 失败"
				}
				return NewHTTPError(500, cropHTTPDetail(detail))
			}
			if status != "" {
				updatePluginRecord(id, map[string]any{"status": status, "enabled": enabled})
			}
			return WriteJSON(w, 200, map[string]any{"ok": true, "plugin_id": id})
		}
	}
	a.Post("/api/plugins/{plugin_id}/start", adminOnly(), pluginComposeAction("start", "running", true))
	a.Post("/api/plugins/{plugin_id}/stop", adminOnly(), pluginComposeAction("stop", "stopped", false))
	a.Post("/api/plugins/{plugin_id}/restart", adminOnly(), pluginComposeAction("restart", "running", true))
	a.Post("/api/plugins/{plugin_id}/uninstall", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "plugin_id")
		rec := getPluginRecord(id)
		if rec == nil {
			return NewHTTPError(404, "插件不存在: "+id)
		}
		if pluginKindOf(rec) != "panel" {
			_, enginePath, err := requirePluginCompose(id)
			if err != nil {
				return err
			}
			_ = dockerRun(600*time.Second, "compose", "-f", enginePath, "down", "--remove-orphans")
		} else {
			// 卸载面板插件时停掉该模块可能托管的后台进程，避免功能入口消失但进程残留。
			switch str(rec["module"]) {
			case "vpn":
				vpnStop()
			case "frp":
				frpStop()
			}
		}
		data := loadPluginStore()
		delete(mapOf(data["plugins"]), id)
		if err := savePluginStore(data); err != nil {
			return err
		}
		AuditRecord("卸载插件", "plugin:"+id, "", "")
		return WriteJSON(w, 200, map[string]any{"ok": true, "plugin_id": id})
	})
	a.Post("/api/plugins/{plugin_id}/rotate-token", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "plugin_id")
		if getPluginRecord(id) == nil {
			return NewHTTPError(404, "插件不存在: "+id)
		}
		token, err := randomTokenURLSafe()
		if err != nil {
			return NewHTTPError(500, "生成插件令牌失败")
		}
		data := loadPluginStore()
		rec, _ := mapOf(data["plugins"])[id].(map[string]any)
		if rec == nil {
			return NewHTTPError(404, "插件不存在: "+id)
		}
		rec["token_hash"] = hashToken(token)
		if err := savePluginStore(data); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "plugin_id": id, "token": token, "plugin": pluginPublic(rec),
		})
	})
	a.Get("/api/plugins/{plugin_id}/config", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "plugin_id")
		if getPluginRecord(id) == nil {
			return NewHTTPError(404, "插件不存在: "+id)
		}
		return WriteJSON(w, 200, map[string]any{"plugin_id": id, "config": loadPluginConfig(id)})
	})

	// --- 插件开放接口（令牌鉴权） ---
	a.Get("/api/op/protocol", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		return WriteJSON(w, 200, map[string]any{
			"api_version": pluginAPIVersion, "capabilities": pluginCaps,
			"name": "Graw Plugin Open Protocol",
		})
	})
	a.Get("/api/op/me", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		rec, err := pluginAuth(r)
		if err != nil {
			return err
		}
		if err := requirePluginCapability(rec, "panel_info"); err != nil {
			return err
		}
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		_, offset := time.Now().Zone()
		return WriteJSON(w, 200, map[string]any{
			"plugin": pluginPublic(rec),
			"panel": map[string]any{
				"panel_url":           scheme + "://" + r.Host,
				"server_time":         nowISO(),
				"timezone_utc_offset": formatUTCOffset(offset),
			},
		})
	})
	a.Post("/api/op/notify", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		rec, err := pluginAuth(r)
		if err != nil {
			return err
		}
		if err := requirePluginCapability(rec, "notify"); err != nil {
			return err
		}
		var req struct {
			Title   string `json:"title"`
			Message string `json:"message"`
			Level   string `json:"level"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		title := strings.TrimSpace(req.Title)
		if title == "" || len(title) > 200 {
			return NewHTTPError(400, "title 不能为空且不超过 200 字符")
		}
		level := req.Level
		if level != "info" && level != "warn" && level != "error" {
			level = "info"
		}
		message := "[插件:" + str(rec["id"]) + "] " + title
		if body := strings.TrimSpace(req.Message); body != "" {
			message += " - " + body
		}
		sent := 0
		if PushAllFunc != nil {
			sent, _ = PushAllFunc(message)
		}
		AuditRecord("插件通知", "plugin:"+str(rec["id"]), "", cropText("插件推送通知: "+message, 200))
		return WriteJSON(w, 200, map[string]any{"ok": true, "level": level, "channels_sent": sent})
	})
	a.Post("/api/op/audit", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		rec, err := pluginAuth(r)
		if err != nil {
			return err
		}
		if err := requirePluginCapability(rec, "audit"); err != nil {
			return err
		}
		var req struct {
			Action string `json:"action"`
			Detail string `json:"detail"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		action := cropText(strings.TrimSpace(req.Action), 64)
		if action == "" {
			action = "插件事件"
		}
		AuditRecord(action, "plugin:"+str(rec["id"]), "", cropText(strings.TrimSpace(req.Detail), 2000))
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Get("/api/op/config", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		rec, err := pluginAuth(r)
		if err != nil {
			return err
		}
		if err := requirePluginCapability(rec, "config"); err != nil {
			return err
		}
		id := str(rec["id"])
		return WriteJSON(w, 200, map[string]any{"plugin_id": id, "config": loadPluginConfig(id)})
	})
	a.Put("/api/op/config", customAuth(), func(w http.ResponseWriter, r *http.Request) error {
		rec, err := pluginAuth(r)
		if err != nil {
			return err
		}
		if err := requirePluginCapability(rec, "config"); err != nil {
			return err
		}
		var req struct {
			Config map[string]any `json:"config"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if req.Config == nil {
			req.Config = map[string]any{}
		}
		id := str(rec["id"])
		payload, _ := json.Marshal(req.Config)
		if len(payload) > pluginMaxConfigBytes {
			return NewHTTPError(400, "配置过大（上限 64KB）")
		}
		if err := savePluginConfig(id, req.Config); err != nil {
			return err
		}
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "plugin_id": id, "config": loadPluginConfig(id),
		})
	})
}

func formatUTCOffset(seconds int) string {
	sign := "+"
	if seconds < 0 {
		sign = "-"
		seconds = -seconds
	}
	return sign + pad2(seconds/3600) + pad2((seconds%3600)/60)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

func pluginAuth(r *http.Request) (map[string]any, error) {
	pid := strings.TrimSpace(r.Header.Get("X-Graw-Plugin-Id"))
	if pid == "" {
		return nil, NewHTTPError(401, "缺少 X-Graw-Plugin-Id 头")
	}
	token := BearerToken(r)
	if token == "" {
		return nil, NewHTTPError(401, "缺少 Bearer 令牌")
	}
	rec := getPluginRecord(pid)
	if rec == nil || !hmac.Equal([]byte(hashToken(token)), []byte(str(rec["token_hash"]))) {
		return nil, NewHTTPError(401, "插件令牌校验失败")
	}
	if !boolOf(rec["enabled"]) {
		return nil, NewHTTPError(403, "插件未启用")
	}
	return rec, nil
}

func requirePluginCapability(rec map[string]any, capability string) error {
	for _, c := range toStringSlice(rec["capabilities"]) {
		if c == capability {
			return nil
		}
	}
	return NewHTTPError(403, "插件未声明 "+capability+" 能力")
}

func loadPluginConfig(id string) map[string]any {
	cfg := map[string]any{}
	_ = ReadJSON(DataPath("plugins", id, "config.json"), &cfg)
	if cfg == nil {
		cfg = map[string]any{}
	}
	return cfg
}

func savePluginConfig(id string, cfg map[string]any) error {
	dir := DataPath("plugins", id)
	if err := EnsureDir(dir); err != nil {
		return err
	}
	return WriteJSONFile(filepath.Join(dir, "config.json"), cfg)
}

// 保留给其他模块可能使用的辅助：插件端口字符串转换为整数。
func pluginPortInt(v any) int {
	n, _ := strconv.Atoi(str(v))
	return n
}
