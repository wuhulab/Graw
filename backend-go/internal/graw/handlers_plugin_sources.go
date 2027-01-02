package graw

// 社区插件源（GitHub 连接）：
// 社区生态的插件项目直接托管在 GitHub 仓库中，面板通过仓库地址（owner/repo 或
// github.com URL）连接插件源，拉取仓库根目录的 plugin.yml（单插件项目）或
// index.json（多插件目录），合并进「插件专区」目录并支持一键安装。
// 所有远程拉取统一走 fetchAppURL（SSRF 防护 + 大小限制），图标缓存到本地面板数据目录，
// 由 /api/plugins/icon/{id} 同源提供（满足 CSP img-src 'self'）。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	pluginSourceCacheTTL   = 600 // 秒：GitHub 插件源解析结果缓存时间
	pluginSourceMaxPlugins = 64  // 单个仓库最多收录的插件数
	pluginSourceMaxBytes   = 2 << 20
)

var (
	githubSourceRepoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	githubSourceRefRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
	// 远程地址基址独立成变量：便于单测指向 httptest 服务，生产保持 GitHub 官方地址。
	githubRawBaseURL = "https://raw.githubusercontent.com/"
	githubAPIBaseURL = "https://api.github.com/"
)

type pluginSourceCacheEntry struct {
	at      float64
	entries []map[string]any
	ref     string
	err     string
}

var pluginSourceCache = struct {
	mu sync.Mutex
	m  map[string]*pluginSourceCacheEntry
}{m: map[string]*pluginSourceCacheEntry{}}

func clearPluginSourceCache() {
	pluginSourceCache.mu.Lock()
	pluginSourceCache.m = map[string]*pluginSourceCacheEntry{}
	pluginSourceCache.mu.Unlock()
}

// --- 数据持久化 ---

func loadPluginSources() []map[string]any {
	data := map[string]any{"sources": []any{}}
	_ = ReadJSON(DataPath("plugin_sources.json"), &data)
	out := []map[string]any{}
	if arr, ok := data["sources"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok && str(m["repo"]) != "" {
				out = append(out, m)
			}
		}
	}
	return out
}

func savePluginSources(sources []map[string]any) error {
	arr := make([]any, 0, len(sources))
	for _, s := range sources {
		arr = append(arr, s)
	}
	return WriteJSONFile(DataPath("plugin_sources.json"), map[string]any{"sources": arr})
}

// --- GitHub 仓库地址解析 ---

// normalizeGitHubSource 解析 GitHub 插件源输入，返回 (owner/repo, ref)。
// 支持：owner/repo、github:owner/repo[@ref]、https://github.com/owner/repo[/tree/<ref>]。
func normalizeGitHubSource(raw string) (string, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", NewHTTPError(400, "GitHub 仓库地址不能为空")
	}
	if strings.HasPrefix(s, "github:") {
		s = strings.TrimSpace(strings.TrimPrefix(s, "github:"))
	} else if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") {
			return "", "", NewHTTPError(400, "仅支持 github.com 仓库地址")
		}
		host := strings.ToLower(u.Hostname())
		if host != "github.com" && host != "www.github.com" {
			return "", "", NewHTTPError(400, "仅支持 github.com 仓库地址")
		}
		s = strings.Trim(u.Path, "/")
	} else if lower := strings.ToLower(s); strings.HasPrefix(lower, "github.com/") || strings.HasPrefix(lower, "www.github.com/") {
		idx := strings.Index(s, "/")
		s = strings.Trim(s[idx+1:], "/")
	}
	if s == "" {
		return "", "", NewHTTPError(400, "GitHub 仓库地址缺少 owner/repo")
	}
	if strings.HasSuffix(s, "@") {
		return "", "", NewHTTPError(400, "GitHub 分支/标签名不能为空")
	}
	ref := ""
	if i := strings.LastIndex(s, "@"); i > 0 {
		s, ref = s[:i], s[i+1:]
	}
	parts := strings.Split(strings.Trim(s, "/"), "/")
	if len(parts) >= 4 && parts[2] == "tree" {
		if ref == "" {
			ref = strings.Join(parts[3:], "/")
		}
		parts = parts[:2]
	}
	if len(parts) != 2 {
		return "", "", NewHTTPError(400, "GitHub 插件源格式应为 owner/repo 或 https://github.com/owner/repo")
	}
	repo := strings.TrimSuffix(parts[0]+"/"+parts[1], ".git")
	if !githubSourceRepoRe.MatchString(repo) {
		return "", "", NewHTTPError(400, "GitHub 仓库地址格式非法: "+repo)
	}
	ref = strings.TrimSpace(ref)
	if ref != "" && (!githubSourceRefRe.MatchString(ref) || strings.Contains(ref, "..")) {
		return "", "", NewHTTPError(400, "GitHub 分支/标签名非法: "+ref)
	}
	return repo, ref, nil
}

// parseGitHubInstallSource 判断安装请求的 source 是否指向 GitHub 仓库。
// 返回 ok=false 时按原有 local / dir / 远程 URL 逻辑处理。
func parseGitHubInstallSource(source string) (repo, ref string, ok bool, err error) {
	s := strings.TrimSpace(source)
	if s == "" {
		return "", "", false, nil
	}
	if strings.HasPrefix(s, "github:") {
		repo, ref, err := normalizeGitHubSource(s)
		return repo, ref, true, err
	}
	if strings.Contains(strings.ToLower(s), "github.com/") {
		repo, ref, err := normalizeGitHubSource(s)
		if err == nil {
			return repo, ref, true, nil
		}
		// 形如 github.com/<owner>/<repo>/raw/<ref>/plugin.yml 的社区插件清单地址
		// 不是仓库根地址，不能按 GitHub 仓库源解析；应继续走远程清单 URL 分支。
		if strings.HasPrefix(strings.ToLower(s), "http://") || strings.HasPrefix(strings.ToLower(s), "https://") {
			return "", "", false, nil
		}
		return repo, ref, true, err
	}
	// owner/repo 简写：仅当它不是已存在的本地目录时才按 GitHub 仓库处理
	if githubSourceRepoRe.MatchString(s) && !IsDir(cleanHostView(s)) {
		repo, ref, err := normalizeGitHubSource(s)
		return repo, ref, true, err
	}
	return "", "", false, nil
}

func githubRawBase(repo, ref string) string {
	return githubRawBaseURL + repo + "/" + ref
}

// githubDefaultBranch 查询仓库默认分支（失败返回空串，由调用方回退 main/master）。
func githubDefaultBranch(repo string) string {
	text, err := fetchAppURL(githubAPIBaseURL+"repos/"+repo, 15*time.Second, 1<<20)
	if err != nil {
		return ""
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return ""
	}
	b := strings.TrimSpace(str(data["default_branch"]))
	if b == "" || !githubSourceRefRe.MatchString(b) || strings.Contains(b, "..") {
		return ""
	}
	return b
}

func githubCandidateRefs(repo, ref string) []string {
	if ref != "" {
		return []string{ref}
	}
	refs := []string{}
	add := func(r string) {
		for _, x := range refs {
			if x == r {
				return
			}
		}
		refs = append(refs, r)
	}
	if b := githubDefaultBranch(repo); b != "" {
		add(b)
	}
	add("main")
	add("master")
	return refs
}

// --- 插件源解析 ---

func clonePluginEntries(in []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, e := range in {
		c := map[string]any{}
		for k, v := range e {
			c[k] = v
		}
		out = append(out, c)
	}
	return out
}

func resolvePluginSource(repo, ref string, refresh bool) ([]map[string]any, string, error) {
	key := repo + "@" + ref
	now := float64(time.Now().Unix())
	if !refresh {
		pluginSourceCache.mu.Lock()
		if c := pluginSourceCache.m[key]; c != nil && now-c.at < pluginSourceCacheTTL {
			entries, resolvedRef, errText := clonePluginEntries(c.entries), c.ref, c.err
			pluginSourceCache.mu.Unlock()
			if errText != "" {
				return nil, resolvedRef, NewHTTPError(502, errText)
			}
			return entries, resolvedRef, nil
		}
		pluginSourceCache.mu.Unlock()
	}
	entries, resolvedRef, err := fetchPluginSourceEntries(repo, ref)
	errText := ""
	if err != nil {
		errText = err.Error()
	}
	pluginSourceCache.mu.Lock()
	pluginSourceCache.m[key] = &pluginSourceCacheEntry{
		at: now, entries: clonePluginEntries(entries), ref: resolvedRef, err: errText,
	}
	pluginSourceCache.mu.Unlock()
	return entries, resolvedRef, err
}

func fetchPluginSourceEntries(repo, ref string) ([]map[string]any, string, error) {
	var lastErr error
	for _, r := range githubCandidateRefs(repo, ref) {
		base := githubRawBase(repo, r)
		// 1) 单插件仓库：根目录 plugin.yml
		if text, err := fetchAppURL(base+"/plugin.yml", 20*time.Second, pluginSourceMaxBytes); err == nil {
			entry, berr := buildCommunityPluginEntry(repo, r, base+"/plugin.yml", text, base)
			if berr == nil {
				return []map[string]any{entry}, r, nil
			}
			lastErr = berr
		} else {
			lastErr = err
		}
		// 2) 多插件仓库：根目录 index.json（plugins 数组）
		if text, err := fetchAppURL(base+"/index.json", 20*time.Second, pluginSourceMaxBytes); err == nil {
			entries, perr := parseCommunityPluginIndex(repo, r, base, text)
			if perr == nil && len(entries) > 0 {
				return entries, r, nil
			}
			if perr != nil {
				lastErr = perr
			}
		}
	}
	if lastErr != nil && strings.Contains(lastErr.Error(), "HTTP 404") {
		return nil, "", NewHTTPError(404, "未在 GitHub 仓库 "+repo+" 找到 plugin.yml 或 index.json")
	}
	if lastErr != nil {
		return nil, "", NewHTTPError(502, "解析 GitHub 插件源失败: "+lastErr.Error())
	}
	return nil, "", NewHTTPError(404, "未在 GitHub 仓库 "+repo+" 找到 plugin.yml 或 index.json")
}

func buildCommunityPluginEntry(repo, ref, manifestURL, ymlText, base string) (map[string]any, error) {
	var raw map[string]any
	if err := yaml.Unmarshal([]byte(ymlText), &raw); err != nil {
		return nil, NewHTTPError(400, "插件清单解析失败: "+err.Error())
	}
	manifest, err := validatePluginManifest(raw)
	if err != nil {
		return nil, err
	}
	id := str(manifest["id"])
	category := str(manifest["category"])
	if category == "" {
		category = "社区插件"
	}
	entry := map[string]any{
		"id": str(manifest["id"]), "name": str(manifest["name"]),
		"description": str(manifest["description"]), "category": category,
		"version": str(manifest["version"]), "author": str(manifest["author"]),
		"homepage": str(manifest["homepage"]), "source": str(manifest["source"]),
		"kind": str(manifest["kind"]), "module": str(manifest["module"]),
		"tags": manifest["tags"], "manifest_url": manifestURL,
		"community": true, "source_type": "community",
		"repo": repo, "repo_url": "https://github.com/" + repo, "ref": ref,
	}
	if entry["tags"] == nil {
		entry["tags"] = []any{}
	}
	if entry["source"] == "" {
		entry["source"] = "https://github.com/" + repo
	}
	iconName := str(manifest["icon"])
	if iconName != "" {
		if cacheCommunityPluginIcon(repo, id, base, iconName) {
			entry["icon"] = communityIconURL(repo, id)
		}
	} else {
		for _, name := range []string{"icon.svg", "icon.png"} {
			if cacheCommunityPluginIcon(repo, id, base, name) {
				entry["icon"] = communityIconURL(repo, id)
				break
			}
		}
	}
	return entry, nil
}

func parseCommunityPluginIndex(repo, ref, base, text string) ([]map[string]any, error) {
	var data map[string]any
	if err := json.Unmarshal([]byte(text), &data); err != nil {
		return nil, NewHTTPError(400, "index.json 解析失败: "+err.Error())
	}
	arr, ok := data["plugins"].([]any)
	if !ok {
		return nil, nil
	}
	out := []map[string]any{}
	seen := map[string]bool{}
	for _, item := range arr {
		if len(out) >= pluginSourceMaxPlugins {
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := strings.TrimSpace(str(m["id"]))
		if !pluginIDRe.MatchString(id) || seen[id] {
			continue
		}
		manifestURL := strings.TrimSpace(str(m["manifest_url"]))
		if manifestURL == "" {
			manifestURL = base + "/plugins/" + id + "/plugin.yml"
		}
		if !strings.HasPrefix(manifestURL, "https://") && !strings.HasPrefix(manifestURL, "http://") {
			continue
		}
		ymlText, err := fetchAppURL(manifestURL, 20*time.Second, pluginSourceMaxBytes)
		if err != nil {
			continue
		}
		mbase := manifestURL
		if idx := strings.LastIndex(mbase, "/"); idx > 0 {
			mbase = mbase[:idx]
		}
		entry, err := buildCommunityPluginEntry(repo, ref, manifestURL, ymlText, mbase)
		if err != nil || str(entry["id"]) != id {
			continue
		}
		seen[id] = true
		out = append(out, entry)
	}
	return out, nil
}

// communityIconKey 按仓库命名空间生成图标缓存文件名，避免不同来源的同名插件互相覆盖图标。
func communityIconKey(repo, id string) string {
	sum := sha256.Sum256([]byte(repo))
	return hex.EncodeToString(sum[:8]) + "-" + id
}

func communityIconURL(repo, id string) string {
	return "/api/plugins/community/icons/" + id + "?repo=" + url.QueryEscape(repo)
}

// communitySVGActiveContentRe 匹配可能执行脚本或加载外部内容的 SVG 片段。
var communitySVGActiveContentRe = regexp.MustCompile(`(?i)<\s*(script|foreignobject|iframe|object|embed)\b|\bjavascript:|\bon[a-z]+\s*=`)

// cacheCommunityPluginIcon 抓取社区插件图标并缓存到本地数据目录（供同源路由提供）。
func cacheCommunityPluginIcon(repo, id, base, rel string) bool {
	rel = strings.TrimSpace(rel)
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") || strings.Contains(rel, "..") {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	if clean == "." || strings.HasPrefix(clean, "..") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(clean))
	if ext != ".svg" && ext != ".png" {
		return false
	}
	text, err := fetchAppURL(base+"/"+clean, 15*time.Second, 512<<10)
	if err != nil {
		return false
	}
	if ext == ".svg" && communitySVGActiveContentRe.MatchString(text) {
		return false
	}
	dir := DataPath("plugin_sources", "icons")
	if err := EnsureDir(dir); err != nil {
		return false
	}
	key := communityIconKey(repo, id)
	for _, e := range []string{".svg", ".png"} {
		if e != ext {
			_ = os.Remove(filepath.Join(dir, key+e))
		}
	}
	return os.WriteFile(filepath.Join(dir, key+ext), []byte(text), 0o600) == nil
}

// mergeCommunityPlugins 把已连接的 GitHub 插件源合并进插件目录（按插件 id 去重，官方优先）。
func mergeCommunityPlugins(entries []map[string]any) []map[string]any {
	seen := map[string]bool{}
	for _, e := range entries {
		seen[str(e["id"])] = true
	}
	for _, src := range loadPluginSources() {
		repo := str(src["repo"])
		if repo == "" {
			continue
		}
		plugins, _, err := resolvePluginSource(repo, str(src["ref"]), false)
		if err != nil {
			continue
		}
		for _, p := range plugins {
			id := str(p["id"])
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			entries = append(entries, p)
		}
	}
	return entries
}

// pluginSourcePublic 汇总单个插件源的公开信息与解析状态（供前端管理界面展示）。
func pluginSourcePublic(src map[string]any, refresh bool) map[string]any {
	repo := str(src["repo"])
	ref := str(src["ref"])
	out := map[string]any{
		"id": repo, "repo": repo, "ref": ref,
		"repo_url": "https://github.com/" + repo,
		"added_at": str(src["added_at"]),
	}
	plugins, resolvedRef, err := resolvePluginSource(repo, ref, refresh)
	if err != nil {
		out["error"] = err.Error()
		out["count"] = 0
		out["plugins"] = []any{}
		return out
	}
	if resolvedRef != "" {
		out["ref"] = resolvedRef
	}
	list := make([]any, 0, len(plugins))
	for _, p := range plugins {
		list = append(list, map[string]any{
			"id": str(p["id"]), "name": str(p["name"]), "version": str(p["version"]),
		})
	}
	out["count"] = len(list)
	out["plugins"] = list
	return out
}

// resolveGitHubPluginManifest 从 GitHub 仓库根目录拉取 plugin.yml（安装链路使用）。
func resolveGitHubPluginManifest(repo, ref string) (ymlText, manifestURL, resolvedRef string, err error) {
	for _, r := range githubCandidateRefs(repo, ref) {
		base := githubRawBase(repo, r)
		if text, e := fetchAppURL(base+"/plugin.yml", 20*time.Second, pluginSourceMaxBytes); e == nil {
			return text, base + "/plugin.yml", r, nil
		}
	}
	return "", "", "", NewHTTPError(404, "未在 GitHub 仓库 "+repo+" 根目录找到 plugin.yml")
}

// --- 路由 ---

func registerPluginSourceRoutes(a *App) {
	a.Get("/api/plugins/sources", perm("appstore"), func(w http.ResponseWriter, r *http.Request) error {
		refresh := strings.EqualFold(r.URL.Query().Get("refresh"), "1") ||
			strings.EqualFold(r.URL.Query().Get("refresh"), "true")
		if refresh {
			clearPluginSourceCache()
		}
		sources := loadPluginSources()
		out := make([]map[string]any, 0, len(sources))
		for _, s := range sources {
			out = append(out, pluginSourcePublic(s, refresh))
		}
		return WriteJSON(w, 200, map[string]any{"sources": out, "count": len(out)})
	})
	a.Post("/api/plugins/sources", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			URL  string `json:"url"`
			Repo string `json:"repo"`
			Ref  string `json:"ref"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		raw := strings.TrimSpace(req.URL)
		if raw == "" {
			raw = strings.TrimSpace(req.Repo)
		}
		repo, ref, err := normalizeGitHubSource(raw)
		if err != nil {
			return err
		}
		if reqRef := strings.TrimSpace(req.Ref); reqRef != "" {
			if !githubSourceRefRe.MatchString(reqRef) || strings.Contains(reqRef, "..") {
				return NewHTTPError(400, "GitHub 分支/标签名非法: "+reqRef)
			}
			ref = reqRef
		}
		// 连接前先解析一次，确认仓库确实是有效的 Graw 插件源。
		entries, resolvedRef, err := resolvePluginSource(repo, ref, true)
		if err != nil {
			return err
		}
		sources := loadPluginSources()
		found := false
		for _, s := range sources {
			if str(s["repo"]) == repo {
				s["ref"] = ref
				s["resolved_ref"] = resolvedRef
				found = true
				break
			}
		}
		if !found {
			sources = append(sources, map[string]any{
				"repo": repo, "ref": ref, "resolved_ref": resolvedRef,
				"added_at": nowISO(),
			})
		}
		if err := savePluginSources(sources); err != nil {
			return err
		}
		AuditRecord("连接 GitHub 插件源", "plugin-source:"+repo, "", "发现 "+itoa(len(entries))+" 个插件")
		return WriteJSON(w, 200, map[string]any{
			"ok": true, "repo": repo, "ref": resolvedRef,
			"count": len(entries), "plugins": entries,
		})
	})
	a.Post("/api/plugins/sources/remove", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Repo string `json:"repo"`
			URL  string `json:"url"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		raw := strings.TrimSpace(req.Repo)
		if raw == "" {
			raw = strings.TrimSpace(req.URL)
		}
		repo, _, err := normalizeGitHubSource(raw)
		if err != nil {
			return err
		}
		sources := loadPluginSources()
		out := make([]map[string]any, 0, len(sources))
		removed := false
		for _, s := range sources {
			if str(s["repo"]) == repo {
				removed = true
				continue
			}
			out = append(out, s)
		}
		if !removed {
			return NewHTTPError(404, "插件源不存在: "+repo)
		}
		if err := savePluginSources(out); err != nil {
			return err
		}
		clearPluginSourceCache()
		AuditRecord("断开 GitHub 插件源", "plugin-source:"+repo, "", "")
		return WriteJSON(w, 200, map[string]any{"ok": true, "repo": repo})
	})
	a.Post("/api/plugins/sources/refresh", adminOnly(), func(w http.ResponseWriter, r *http.Request) error {
		clearPluginSourceCache()
		return WriteJSON(w, 200, map[string]any{"ok": true})
	})
	a.Get("/api/plugins/community/icons/{plugin_id}", public(), func(w http.ResponseWriter, r *http.Request) error {
		id := PathParam(r, "plugin_id")
		if !pluginIDRe.MatchString(id) {
			return NewHTTPError(400, "非法插件 ID")
		}
		repo := strings.TrimSpace(r.URL.Query().Get("repo"))
		if repo != "" && !githubSourceRepoRe.MatchString(repo) {
			return NewHTTPError(400, "非法插件源仓库")
		}
		prefix := id
		if repo != "" {
			prefix = communityIconKey(repo, id)
		}
		dir := DataPath("plugin_sources", "icons")
		for _, item := range []struct{ name, mime string }{
			{prefix + ".svg", "image/svg+xml"},
			{prefix + ".png", "image/png"},
		} {
			p := filepath.Join(dir, item.name)
			if Exists(p) {
				w.Header().Set("Content-Type", item.mime)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				// 图标来自外部仓库：禁止 SVG 内脚本执行与外链加载，避免同源存储型 XSS。
				w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
				http.ServeFile(w, r, p)
				return nil
			}
		}
		return NewHTTPError(404, "插件图标不存在: "+id)
	})
}
