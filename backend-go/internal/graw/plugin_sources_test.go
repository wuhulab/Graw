package graw

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// useTempDataDir 把全局配置的 DataDir 临时指向测试目录，避免污染真实 data/。
func useTempDataDir(t *testing.T) string {
	t.Helper()
	_ = GetConfig()
	old := cfgVal
	dir := t.TempDir()
	cfgVal = &Config{DataDir: dir}
	t.Cleanup(func() { cfgVal = old })
	return dir
}

func TestNormalizeGitHubSource(t *testing.T) {
	good := []struct {
		in   string
		repo string
		ref  string
	}{
		{"wuhulab/Graw-Plugin-FoxCode", "wuhulab/Graw-Plugin-FoxCode", ""},
		{"github:wuhulab/Graw-Plugin-FoxCode", "wuhulab/Graw-Plugin-FoxCode", ""},
		{"github:wuhulab/Graw-Plugin-FoxCode@v1.0.0", "wuhulab/Graw-Plugin-FoxCode", "v1.0.0"},
		{"https://github.com/wuhulab/Graw-Plugin-FoxCode", "wuhulab/Graw-Plugin-FoxCode", ""},
		{"https://github.com/wuhulab/Graw-Plugin-FoxCode.git", "wuhulab/Graw-Plugin-FoxCode", ""},
		{"https://github.com/wuhulab/Graw-Plugin-FoxCode/tree/dev", "wuhulab/Graw-Plugin-FoxCode", "dev"},
		{"github.com/wuhulab/Graw-Plugin-FoxCode", "wuhulab/Graw-Plugin-FoxCode", ""},
	}
	for _, c := range good {
		repo, ref, err := normalizeGitHubSource(c.in)
		if err != nil {
			t.Errorf("normalizeGitHubSource(%q) 报错: %v", c.in, err)
			continue
		}
		if repo != c.repo || ref != c.ref {
			t.Errorf("normalizeGitHubSource(%q) = (%q,%q)，期望 (%q,%q)", c.in, repo, ref, c.repo, c.ref)
		}
	}
	bad := []string{
		"",
		"onlyowner",
		"https://gitlab.com/owner/repo",
		"github:owner/repo@../evil",
		"owner/../evil",
		"owner/repo@",
	}
	for _, in := range bad {
		if _, _, err := normalizeGitHubSource(in); err == nil {
			t.Errorf("normalizeGitHubSource(%q) 应被拒绝", in)
		}
	}
}

func TestResolvePluginSourceFromGitHub(t *testing.T) {
	useTempDataDir(t)
	t.Setenv("GRAW_APPSTORE_ALLOW_PRIVATE_NET", "1")

	mux := http.NewServeMux()
	mux.HandleFunc("/owner/repo/main/plugin.yml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("api_version: 1\nid: demo-plugin\nname: Demo\nversion: 1.0.0\ndescription: demo\nkind: app\nsource: https://github.com/owner/repo\n"))
	})
	mux.HandleFunc("/owner/repo/main/icon.svg", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldRaw, oldAPI := githubRawBaseURL, githubAPIBaseURL
	githubRawBaseURL = srv.URL + "/"
	githubAPIBaseURL = srv.URL + "/api/"
	t.Cleanup(func() {
		githubRawBaseURL, githubAPIBaseURL = oldRaw, oldAPI
		clearPluginSourceCache()
	})

	entries, ref, err := resolvePluginSource("owner/repo", "", true)
	if err != nil {
		t.Fatalf("resolvePluginSource 失败: %v", err)
	}
	if ref != "main" || len(entries) != 1 {
		t.Fatalf("解析结果异常: ref=%q entries=%d", ref, len(entries))
	}
	e := entries[0]
	if str(e["id"]) != "demo-plugin" || e["community"] != true {
		t.Fatalf("社区插件条目字段错误: %+v", e)
	}
	if got := str(e["manifest_url"]); got != srv.URL+"/owner/repo/main/plugin.yml" {
		t.Errorf("manifest_url = %q", got)
	}
	if got := str(e["icon"]); got != "/api/plugins/community/icons/demo-plugin" {
		t.Errorf("icon 路由 = %q", got)
	}
	iconPath := filepath.Join(GetConfig().DataDir, "plugin_sources", "icons", "demo-plugin.svg")
	if b, err := os.ReadFile(iconPath); err != nil || !strings.Contains(string(b), "<svg") {
		t.Errorf("社区插件图标应缓存到本地: %v", err)
	}
}

func TestResolvePluginSourceIndexJSON(t *testing.T) {
	useTempDataDir(t)
	t.Setenv("GRAW_APPSTORE_ALLOW_PRIVATE_NET", "1")

	mux := http.NewServeMux()
	mux.HandleFunc("/owner/multi/main/index.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"plugins": []any{map[string]any{"id": "alpha"}, map[string]any{"id": "beta"}},
		})
	})
	mux.HandleFunc("/owner/multi/main/plugins/alpha/plugin.yml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("api_version: 1\nid: alpha\nname: Alpha\nversion: 1.0.0\ndescription: a\nkind: app\n"))
	})
	mux.HandleFunc("/owner/multi/main/plugins/beta/plugin.yml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("api_version: 1\nid: beta\nname: Beta\nversion: 1.0.0\ndescription: b\nkind: app\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldRaw, oldAPI := githubRawBaseURL, githubAPIBaseURL
	githubRawBaseURL = srv.URL + "/"
	githubAPIBaseURL = srv.URL + "/api/"
	t.Cleanup(func() {
		githubRawBaseURL, githubAPIBaseURL = oldRaw, oldAPI
		clearPluginSourceCache()
	})

	entries, _, err := resolvePluginSource("owner/multi", "", true)
	if err != nil {
		t.Fatalf("多插件 index.json 解析失败: %v", err)
	}
	if len(entries) != 2 || str(entries[0]["id"]) != "alpha" || str(entries[1]["id"]) != "beta" {
		t.Fatalf("多插件解析结果错误: %+v", entries)
	}
}

func TestInstallPanelPluginFromGitHubSource(t *testing.T) {
	useTempDataDir(t)
	t.Setenv("GRAW_APPSTORE_ALLOW_PRIVATE_NET", "1")

	mux := http.NewServeMux()
	mux.HandleFunc("/owner/fox/main/plugin.yml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("api_version: 1\nid: foxcode\nname: Foxcode\nversion: 1.0.0\ndescription: fox\nkind: panel\nmodule: foxcode\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldRaw, oldAPI := githubRawBaseURL, githubAPIBaseURL
	githubRawBaseURL = srv.URL + "/"
	githubAPIBaseURL = srv.URL + "/api/"
	t.Cleanup(func() {
		githubRawBaseURL, githubAPIBaseURL = oldRaw, oldAPI
		clearPluginSourceCache()
	})

	res, err := installPlugin(pluginInstallRequest{
		ID: "foxcode", Source: "github:owner/fox", PanelURL: "http://127.0.0.1:8000",
	})
	if err != nil {
		t.Fatalf("从 GitHub 源安装面板插件失败: %v", err)
	}
	if res["kind"] != "panel" || res["module"] != "foxcode" {
		t.Fatalf("安装响应异常: %+v", res)
	}
	if !pluginModuleActive("foxcode") {
		t.Fatal("安装后 foxcode 模块应处于启用状态")
	}
	rec := getPluginRecord("foxcode")
	if rec == nil || str(rec["module"]) != "foxcode" {
		t.Fatalf("插件注册表记录异常: %+v", rec)
	}
}

func TestPluginCatalogMergesCommunitySource(t *testing.T) {
	useTempDataDir(t)
	t.Setenv("GRAW_APPSTORE_ALLOW_PRIVATE_NET", "1")

	mux := http.NewServeMux()
	mux.HandleFunc("/owner/community/main/plugin.yml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("api_version: 1\nid: community-demo\nname: Community Demo\nversion: 1.0.0\ndescription: demo\nkind: app\n"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	oldRaw, oldAPI := githubRawBaseURL, githubAPIBaseURL
	githubRawBaseURL = srv.URL + "/"
	githubAPIBaseURL = srv.URL + "/api/"
	t.Cleanup(func() {
		githubRawBaseURL, githubAPIBaseURL = oldRaw, oldAPI
		clearPluginSourceCache()
	})

	if err := savePluginSources([]map[string]any{{"repo": "owner/community", "ref": "", "added_at": nowISO()}}); err != nil {
		t.Fatalf("保存插件源失败: %v", err)
	}
	_, plugins := pluginCatalog()
	found := false
	for _, p := range plugins {
		if str(p["id"]) == "community-demo" {
			found = true
			if p["community"] != true || str(p["repo"]) != "owner/community" {
				t.Errorf("社区插件条目字段错误: %+v", p)
			}
		}
	}
	if !found {
		t.Fatalf("插件目录应包含社区源插件，实际 %+v", plugins)
	}
}
