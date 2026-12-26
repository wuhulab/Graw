package graw

// hardening_test.go —— 安全边界回归用例。
//
// 覆盖三类「误操作/注入会直接破坏宿主机或越权」的逻辑：
//   - 文件删除的关键路径守卫（refuseCriticalDelete / hostPathContains）；
//   - Agent 代理前置鉴权所依赖的路由元信息（public/custom/模块权限）；
//   - 工具箱端口扫描的主机白名单，以及 PowerShell 双引号转义。
//
// 这些用例不依赖网络与外部命令，可在任意平台执行。

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// TestRefuseCriticalDeleteBlocksSystemPaths 验证根目录与一级系统目录被拒绝。
func TestRefuseCriticalDeleteBlocksSystemPaths(t *testing.T) {
	blocked := []string{"/", "/etc", "/usr", "/var", "/bin", "/boot"}
	for _, p := range blocked {
		if err := refuseCriticalDelete(p); err == nil {
			t.Errorf("refuseCriticalDelete(%q) 应被拒绝，实际放行", p)
		}
	}
}

// TestRefuseCriticalDeleteAllowsNormalPath 验证普通业务路径不会被误伤。
func TestRefuseCriticalDeleteAllowsNormalPath(t *testing.T) {
	dir := t.TempDir()
	if err := refuseCriticalDelete(filepath.Join(dir, "site", "index.html")); err != nil {
		t.Errorf("普通路径不应被拒绝: %v", err)
	}
}

// TestRefuseCriticalDeleteBlocksDataDirAncestor 验证包含面板数据目录的祖先路径被拒绝。
func TestRefuseCriticalDeleteBlocksDataDirAncestor(t *testing.T) {
	data := GetConfig().DataDir
	parent := filepath.Dir(data)
	if parent == data {
		t.Skip("数据目录已位于文件系统根，无需测试祖先路径")
	}
	if err := refuseCriticalDelete(parent); err == nil {
		t.Errorf("包含 data 目录的父路径 %q 应被拒绝", parent)
	}
}

// TestHostPathContains 验证按路径分段判断祖先关系，避免 /var 匹配到 /varx。
func TestHostPathContains(t *testing.T) {
	root := filepath.Join(string(os.PathSeparator), "srv")
	if !hostPathContains(root, filepath.Join(root, "app")) {
		t.Errorf("%q 应包含 %q", root, filepath.Join(root, "app"))
	}
	if !hostPathContains(root, root) {
		t.Errorf("%q 应包含自身", root)
	}
	if hostPathContains(root, root+"x") {
		t.Errorf("%q 不应包含 %q", root, root+"x")
	}
}

// TestMatchRoutePattern 验证代理鉴权用的模式匹配（含伪静态前缀的误匹配防护）。
func TestMatchRoutePattern(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    bool
	}{
		{"/api/appstore/icons/{app_id}", "/api/appstore/icons/hello", true},
		{"/api/appstore/icons/{app_id}", "/api/appstore/icons", false},
		{"/api/files/{sub...}", "/api/files/a/b", true},
		{"/api/sites/{site_id}", "/api/sitesopts/mode", false},
		{"/api/system/overview", "/api/system/overview", true},
		{"/api/system/overview", "/api/system/overviews", false},
	}
	for _, c := range cases {
		if got := matchRoutePattern(c.pattern, c.path); got != c.want {
			t.Errorf("matchRoutePattern(%q, %q) = %v，期望 %v", c.pattern, c.path, got, c.want)
		}
	}
}

// TestProxyRouteAuthMetadata 验证 public/custom/模块权限被正确登记，
// 这是「Agent 节点下图标与插件令牌不再 401」的前提。
func TestProxyRouteAuthMetadata(t *testing.T) {
	a := NewApp()
	if info := a.routeInfoFor("GET", "/api/appstore/icons/foo"); info == nil || !info.Public {
		t.Errorf("应用图标路由应为 public，实际 %+v", info)
	}
	if info := a.routeInfoFor("GET", "/api/op/me"); info == nil || !info.Custom {
		t.Errorf("/api/op/me 应为 custom 鉴权，实际 %+v", info)
	}
	info := a.routeInfoFor("GET", "/api/files/list")
	if info == nil || len(info.Modules) != 1 || info.Modules[0] != "files" {
		t.Errorf("/api/files/list 应声明 files 模块权限，实际 %+v", info)
	}
}

// TestSessionActiveRejectsEmptySID 验证空 sid 的旧令牌不再被放行。
func TestSessionActiveRejectsEmptySID(t *testing.T) {
	if SessionActive("") {
		t.Fatal("空 sid 不应被视为有效会话")
	}
}

// TestPortScanRejectsInjectedHost 验证端口扫描不会把非法 host 拼进远程脚本。
func TestPortScanRejectsInjectedHost(t *testing.T) {
	_, err := execToolboxTool("port_scan", map[string]any{
		"host":  "127.0.0.1;touch /tmp/pwn",
		"ports": []any{float64(80)},
	})
	if err == nil {
		t.Fatal("非法主机地址应返回错误")
	}
}

// TestPowerShellEscapeDouble 验证 $、反引号与双引号都会被转义。
func TestPowerShellEscapeDouble(t *testing.T) {
	in := "C:\\tmp\\$(calc)`x\"y"
	want := "C:\\tmp\\`$(calc)``x`\"y"
	if got := powershellEscapeDouble(in); got != want {
		t.Errorf("powershellEscapeDouble(%q) = %q，期望 %q", in, got, want)
	}
}

// TestCheckBodyLimitUsesContentLength 验证全局请求体限额读取 r.ContentLength。
// net/http 会把 Content-Length 从 Header 移到该字段，只读 Header 会让限额永久失效。
func TestCheckBodyLimitUsesContentLength(t *testing.T) {
	over := GetConfig().MaxBodyBytes + 1
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.ContentLength = over
	if checkBodyLimit(rec, req) {
		t.Fatal("超过普通限额的请求应被拒绝")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("状态码 = %d，期望 413", rec.Code)
	}

	// multipart 走上传限额，同样大小的请求应放行。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/files/upload", nil)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	req.ContentLength = over
	if !checkBodyLimit(rec, req) {
		t.Errorf("multipart 请求不应被普通限额拦截，状态码 = %d", rec.Code)
	}

	// chunked 无法在读取前判断大小，必须 411。
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.TransferEncoding = []string{"chunked"}
	if checkBodyLimit(rec, req) {
		t.Fatal("chunked 请求应被拒绝")
	}
	if rec.Code != http.StatusLengthRequired {
		t.Errorf("状态码 = %d，期望 411", rec.Code)
	}
}

// TestWAFRateUsesValidNginxUnit 验证限流速率换算为 nginx 支持的 r/m。
// limit_req_zone 不接受 "100r/60s" 这类写法，否则 nginx -t 直接失败。
func TestWAFRateUsesValidNginxUnit(t *testing.T) {
	cases := []struct{ count, period, want int }{
		{100, 60, 100},
		{100, 0, 100},
		{100, 1, 6000},
		{1, 3600, 1},
		{0, 60, 0},
	}
	for _, c := range cases {
		if got := wafRatePerMinute(c.count, c.period); got != c.want {
			t.Errorf("wafRatePerMinute(%d, %d) = %d，期望 %d", c.count, c.period, got, c.want)
		}
	}
	data := map[string]any{"sites": []any{map[string]any{
		"site": "site1", "enabled": true,
		"frequency": map[string]any{
			"access": map[string]any{"count": 100, "period": 60},
		},
	}}}
	zones := wafZonesConfig(data)
	if !strings.Contains(zones, "rate=100r/m;") {
		t.Errorf("zones 未生成合法速率：\n%s", zones)
	}
	if strings.Contains(zones, "r/60s") {
		t.Errorf("zones 仍包含 nginx 不支持的 r/<秒>s 写法：\n%s", zones)
	}
}

// TestBackupCronCommandExpandsDate 验证计划备份文件名中的 $(date) 保留在单引号外。
// 若整个归档路径被 shellQuote，$() 不会展开，每次备份都会覆盖同一个字面量文件。
func TestBackupCronCommandExpandsDate(t *testing.T) {
	if windowsTarget() {
		t.Skip("Windows 使用 PowerShell 分支，不适用")
	}
	cmd, err := backupCronCommand("/var/www/my_site", "/backup", "my_site", 0)
	if err != nil {
		t.Fatalf("backupCronCommand: %v", err)
	}
	want := "my_site_$(date +\\%Y\\%m\\%d_\\%H\\%M\\%S).tar.gz"
	if !strings.Contains(cmd, want) {
		t.Errorf("归档文件名缺少可展开的日期表达式：\n%s", cmd)
	}
	if strings.Contains(cmd, "'/backup/my_site_$(date") {
		t.Errorf("日期表达式被单引号包裹，不会展开：\n%s", cmd)
	}
}

// TestRemoveOneCronLineMatchesSchedule 验证编辑/删除任务只移除对应的调度行。
// 同命令不同调度的任务、以及停用任务都不应误删其它任务的 crontab 行。
func TestRemoveOneCronLineMatchesSchedule(t *testing.T) {
	line := func(schedule, command string) map[string]any {
		return map[string]any{"schedule": schedule, "command": command, "enabled": true}
	}
	crons := []map[string]any{
		line("0 1 * * *", "echo hi"),
		line("0 2 * * *", "echo hi"),
		line("0 3 * * *", "echo hi2"),
	}
	kept := removeOneCronLine(crons, "0 2 * * *", "echo hi", true)
	if len(kept) != 2 {
		t.Fatalf("应只删除一条，实际剩余 %d 条: %+v", len(kept), kept)
	}
	if str(kept[0]["schedule"]) != "0 1 * * *" || str(kept[1]["schedule"]) != "0 3 * * *" {
		t.Errorf("删除了错误的调度行: %+v", kept)
	}
	// 停用任务不在 crontab 中，不能删掉同命令的其它任务。
	if got := removeOneCronLine(crons, "0 1 * * *", "echo hi", false); len(got) != len(crons) {
		t.Errorf("停用任务不应删除任何调度行，实际剩余 %d 条", len(got))
	}
	// 历史数据里调度被手工改过：启用任务退回按命令删除一条。
	if got := removeOneCronLine(crons, "0 9 * * *", "echo hi", true); len(got) != 2 {
		t.Errorf("找不到精确调度时应按命令回退删除一条，实际剩余 %d 条", len(got))
	}
}

// TestCronExactLineHelpers 验证导入/同步使用的精确匹配 helper：
// 找不到完全一致的调度行时必须保持原样，避免误删其它任务的同命令行。
func TestCronExactLineHelpers(t *testing.T) {
	line := func(schedule, command string) map[string]any {
		return map[string]any{"schedule": schedule, "command": command, "enabled": true}
	}
	crons := []map[string]any{
		line("0 1 * * *", "echo hi"),
		line("0 2 * * *", "echo hi"),
	}
	if got := removeExactCronLine(crons, "0 9 * * *", "echo hi"); len(got) != 2 {
		t.Errorf("调度不匹配时不应删除任何行，实际剩余 %d 条", len(got))
	}
	if got := removeExactCronLine(crons, "0 2 * * *", "echo hi"); len(got) != 1 || str(got[0]["schedule"]) != "0 1 * * *" {
		t.Errorf("应只删除精确匹配的一行: %+v", got)
	}
	if !cronLineExists(crons, "0 1 * * *", "echo hi") {
		t.Error("cronLineExists 未识别已存在的调度行")
	}
	if cronLineExists(crons, "0 1 * * *", "echo hi2") {
		t.Error("cronLineExists 对不存在的命令返回 true")
	}
}

// vpnTestConfig 返回一份最小可用的 VPN 配置，供 YAML/状态用例复用。
func vpnTestConfig() map[string]any {
	return map[string]any{
		"enabled": true, "portForward": true, "globalProxy": false, "lowPower": true,
		"idleMinutes": 15, "mixedPort": 7890, "controllerPort": 9097, "controllerSecret": "s3cret",
		"nodes": []any{
			map[string]any{"name": "n1", "type": "ss", "server": "1.2.3.4", "port": 8388, "cipher": "aes-256-gcm", "password": "p"},
		},
		"forwards": []any{
			map[string]any{"listenPort": 13306, "targetHost": "127.0.0.1", "targetPort": 3306, "viaProxy": true},
		},
	}
}

// TestVPNSubscriptionRulesRespectPolicy 验证订阅分流规则与前端策略一致：
// 仅端口转发端口走 VPN、全局代理关闭时兜底必须直连。
func TestVPNSubscriptionRulesRespectPolicy(t *testing.T) {
	data := vpnTestConfig()
	out := vpnSubscriptionYAML(data)
	if !strings.Contains(out, "  - DST-PORT,13306,PROXY") {
		t.Errorf("端口转发规则缺失：\n%s", out)
	}
	if !strings.Contains(out, "  - MATCH,DIRECT") || strings.Contains(out, "  - MATCH,PROXY") {
		t.Errorf("未开启全局代理时兜底规则应为直连：\n%s", out)
	}
	// 全局代理开启后才允许 MATCH 走 VPN。
	data["globalProxy"] = true
	if out := vpnSubscriptionYAML(data); !strings.Contains(out, "  - MATCH,PROXY") {
		t.Errorf("开启全局代理后缺少 MATCH,PROXY：\n%s", out)
	}
	// 无节点时端口转发也不能指向不存在的 PROXY 组。
	data = vpnTestConfig()
	data["nodes"] = []any{}
	out = vpnSubscriptionYAML(data)
	if !strings.Contains(out, "  - DST-PORT,13306,DIRECT") {
		t.Errorf("无节点时端口转发应回退直连：\n%s", out)
	}
	if !strings.Contains(out, "proxies: []") {
		t.Errorf("无节点时应输出空 proxies：\n%s", out)
	}
}

// TestVPNCoreConfigHasControllerAndListeners 验证核心配置包含控制器与端口转发 listeners。
// 缺少 external-controller 时看门狗查不到活跃连接，会在使用中误停核心。
func TestVPNCoreConfigHasControllerAndListeners(t *testing.T) {
	out := vpnCoreYAML(vpnTestConfig())
	for _, want := range []string{
		`external-controller: "127.0.0.1:9097"`,
		`secret: "s3cret"`,
		"listeners:",
		`target: "127.0.0.1:3306"`,
		`proxy: "PROXY"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("核心配置缺少 %q：\n%s", want, out)
		}
	}
}

// TestVPNStatusFrontendFields 验证状态接口包含前端徽标/空闲提示依赖的字段。
func TestVPNStatusFrontendFields(t *testing.T) {
	data := vpnTestConfig()
	status := vpnStatus(data)
	if str(status["status"]) != "stopped" {
		t.Errorf("未运行时 status 应为 stopped，实际 %v", status["status"])
	}
	if intOf(status["idleMinutes"]) != 15 || intOf(status["nodeCount"]) != 1 || intOf(status["forwardCount"]) != 1 {
		t.Errorf("状态缺少前端依赖的统计字段: %+v", status)
	}
	if _, ok := status["idleSeconds"]; !ok {
		t.Errorf("状态缺少 idleSeconds: %+v", status)
	}
	data["enabled"] = false
	if got := str(vpnStatus(data)["status"]); got != "disabled" {
		t.Errorf("总开关关闭时 status 应为 disabled，实际 %s", got)
	}
}

// TestValidateVPNConfigRejectsBadEntries 验证保存配置时的输入校验。
func TestValidateVPNConfigRejectsBadEntries(t *testing.T) {
	if err := validateVPNConfig(vpnTestConfig()); err != nil {
		t.Errorf("合法配置不应被拒绝: %v", err)
	}
	cases := []map[string]any{
		{"mixedPort": 80},
		{"nodes": []any{map[string]any{"name": "", "type": "ss", "server": "1.2.3.4", "port": 8388}}},
		{"nodes": []any{map[string]any{"name": "n", "type": "unknown", "server": "1.2.3.4", "port": 8388}}},
		{"nodes": []any{
			map[string]any{"name": "n", "type": "ss", "server": "1.2.3.4", "port": 8388},
			map[string]any{"name": "n", "type": "ss", "server": "1.2.3.5", "port": 8388},
		}},
		{"forwards": []any{map[string]any{"listenPort": 80, "targetHost": "127.0.0.1", "targetPort": 3306}}},
		{"forwards": []any{map[string]any{"listenPort": 13306, "targetHost": "bad host", "targetPort": 3306}}},
	}
	for i, req := range cases {
		if err := validateVPNConfig(req); err == nil {
			t.Errorf("非法配置 #%d 未被拒绝: %+v", i, req)
		}
	}
}

// TestNSValidatePathRejectsTraversal 验证网络储存逻辑路径不能越出连接配置的 base。
// 攻击者可利用 ..、反斜杠与百分号编码（含双重编码）让 WebDAV/S3/SMB/FTP
// 在服务端规范化后跳出 base/共享/桶。
func TestNSValidatePathRejectsTraversal(t *testing.T) {
	bad := []string{
		"/a/../b", "..", "a/../../b", `a\..\b`, "/..", "/a/..",
		"/%2e%2e/secret", "/%252e%252e/secret", "/%2E%2E/secret",
		"/a/%2e./b", "/.. /b", "/a%5c..%5cb",
	}
	for _, p := range bad {
		if err := nsValidatePath(p); err == nil {
			t.Errorf("nsValidatePath(%q) 应被拒绝，实际放行", p)
		}
	}
	good := []string{"", "/", "/a/b", "/中文/文件.txt", "/a..b", "/a/.../b", "/dir/.hidden"}
	for _, p := range good {
		if err := nsValidatePath(p); err != nil {
			t.Errorf("nsValidatePath(%q) 不应被拒绝: %v", p, err)
		}
	}
}

// TestCreateArchiveRejectsSelfInclusion 验证压缩包不能写进被压缩目录。
// 否则先截断目标文件、再遍历目录时会把正在写入的归档读进去，可能无限增长写满磁盘。
func TestCreateArchiveRejectsSelfInclusion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "out.zip")
	if err := createArchive(archive, []string{dir}, "zip"); err == nil {
		t.Fatal("压缩包保存在被压缩目录内时应被拒绝")
	}
	if Exists(archive) {
		t.Fatal("被拒绝时不应创建压缩包")
	}
	if err := createArchive(archive, []string{filepath.Join(dir, "a.txt")}, "zip"); err != nil {
		t.Fatalf("正常压缩应成功: %v", err)
	}
}

// TestNetmapSanitizeReferer 验证代理转发前从 Referer 中剥离面板 JWT。
// 浏览器会把含 __graw_token 的代理页面地址作为子资源 Referer，直接透传会把
// 完整管理员令牌交给被代理的内部服务。
func TestNetmapSanitizeReferer(t *testing.T) {
	in := "http://panel.local/api/netmap/proxy/abc/page?__graw_token=secret-token&x=1"
	out := netmapSanitizeReferer(in)
	if strings.Contains(out, "secret-token") || strings.Contains(out, "__graw_token") {
		t.Errorf("Referer 仍包含面板令牌: %q", out)
	}
	if !strings.Contains(out, "x=1") {
		t.Errorf("普通查询参数不应被丢弃: %q", out)
	}
	if got := netmapSanitizeReferer("not a url\n"); got != "" {
		t.Errorf("非法 Referer 应被丢弃，实际 %q", got)
	}
}

// TestEveryRouteDeclaresAuthLevel 验证每条 HTTP 路由都显式声明了鉴权级别。
// 未声明级别的路由会被 route() 直接当公开接口执行，是最危险的登录绕过来源。
func TestEveryRouteDeclaresAuthLevel(t *testing.T) {
	a := NewApp()
	for _, rt := range a.routes {
		if rt.Public || rt.Custom || rt.Admin || rt.LoginOnly || rt.Protected || rt.WS || len(rt.Modules) > 0 {
			continue
		}
		t.Errorf("路由 %s %s 未声明鉴权级别", rt.Method, rt.Pattern)
	}
}

// TestProxyAuthGuardCustomRoutes 验证 Agent 隧道不会给未认证的 custom 端点注入管理员令牌。
// 子节点无条件信任该令牌；一旦注入，匿名请求即可调用子节点的 netmap 代理等能力。
func TestProxyAuthGuardCustomRoutes(t *testing.T) {
	a := NewApp()
	cases := []struct {
		name       string
		method     string
		path       string
		headers    map[string]string
		wantErr    bool
		wantInject bool
	}{
		{"netmap 无凭据", http.MethodGet, "/api/netmap/proxy/abc", nil, true, false},
		{"waf 无凭据", http.MethodPost, "/api/waf/logs/record", nil, true, false},
		{"插件协议公开", http.MethodGet, "/api/op/protocol", nil, false, false},
		{"插件端点无身份头", http.MethodGet, "/api/op/me", nil, true, false},
		{"插件令牌透传", http.MethodGet, "/api/op/me", map[string]string{
			"X-Graw-Plugin-Id": "p1", "Authorization": "Bearer plugin-token",
		}, false, false},
		{"公开图标经隧道需登录", http.MethodGet, "/api/appstore/icons/foo", nil, true, false},
		{"普通业务仍要求登录", http.MethodGet, "/api/files/list", nil, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			inject, err := a.proxyAuthGuard(req, c.path)
			if (err != nil) != c.wantErr {
				t.Fatalf("错误返回不符：err=%v wantErr=%v", err, c.wantErr)
			}
			if err == nil && inject != c.wantInject {
				t.Fatalf("inject=%v，期望 %v", inject, c.wantInject)
			}
		})
	}
}

// TestSnapshotAllowedByModule 验证配置快照按 kind 做跨模块隔离：
// 只有 backup 权限的受限管理员不能读取 AI 密钥 / DNS 令牌 / 面板安全设置。
func TestSnapshotAllowedByModule(t *testing.T) {
	full := User{"username": "root", "role": "admin"}
	backupOnly := User{"username": "ops", "role": "admin", "perms": []any{"backup"}}
	sites := User{"username": "ops", "role": "admin", "perms": []any{"backup", "sites"}}
	if !snapshotAllowed(full, "api-keys") {
		t.Error("完整管理员应可访问面板自身快照")
	}
	if snapshotAllowed(backupOnly, "api-keys") || snapshotAllowed(backupOnly, "panel-security") {
		t.Error("仅 backup 权限不应读取面板自身安全配置快照")
	}
	if snapshotAllowed(backupOnly, "ai-config") || snapshotAllowed(backupOnly, "dns-accounts") {
		t.Error("仅 backup 权限不应读取其它模块的密钥类快照")
	}
	if !snapshotAllowed(sites, "sites") || !snapshotAllowed(sites, "dns-accounts") {
		t.Error("拥有 sites 权限时应可访问站点/证书相关快照")
	}
	if snapshotAllowed(sites, "ai-config") {
		t.Error("sites 权限不应读取 AI 配置快照")
	}
}

// TestPanelDomainAllowedRejectsForgedLocalhost 验证域名绑定不能靠伪造 Host 头绕过。
func TestPanelDomainAllowedRejectsForgedLocalhost(t *testing.T) {
	list := []string{"panel.example.com"}
	if panelDomainAllowed("localhost:8000", "203.0.113.9", list) {
		t.Fatal("外部 IP 伪造 Host: localhost 不应放行")
	}
	if !panelDomainAllowed("localhost:8000", "127.0.0.1", list) {
		t.Fatal("本机回环访问应始终放行，避免锁死管理员")
	}
	if !panelDomainAllowed("panel.example.com:8000", "203.0.113.9", list) {
		t.Fatal("绑定域名应放行")
	}
	if !panelDomainAllowed("anything", "203.0.113.9", nil) {
		t.Fatal("未配置绑定域名时应放行")
	}
}

// totpCodeForTest 用指定密钥计算 TOTP 码，用于验证空密钥必须被拒绝。
func totpCodeForTest(key []byte, counter uint64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 0x0F
	code := binary.BigEndian.Uint32(digest[offset:offset+4]) & 0x7FFFFFFF
	return fmt.Sprintf("%06d", code%1000000)
}

// TestVerifyTOTPRejectsEmptySecret 验证 otp_enabled 但密钥缺失时必须 fail-closed。
// Base32 空串能成功解码，旧实现会用空 key 算出可预测验证码，等于关闭两步验证。
func TestVerifyTOTPRejectsEmptySecret(t *testing.T) {
	counter := uint64(time.Now().Unix() / 30)
	code := totpCodeForTest(nil, counter)
	if VerifyTOTP("", code) {
		t.Fatal("空 TOTP 密钥不应通过校验")
	}
	if got := totpAt("", counter); got != "" {
		t.Fatalf("空 TOTP 密钥不应生成验证码，实际 %q", got)
	}
	if VerifyTOTP("   ", code) {
		t.Fatal("仅空白的 TOTP 密钥不应通过校验")
	}
}

// TestForbiddenDataPathResolvesSymlinks 验证经软链目录仍会命中 data 目录防护。
// 日志/网站统计接口允许用户指定路径，软链是绕过字符串前缀判断的常见手法。
func TestForbiddenDataPathResolvesSymlinks(t *testing.T) {
	data := GetConfig().DataDir
	link := filepath.Join(t.TempDir(), "datalink")
	if err := os.Symlink(data, link); err != nil {
		t.Skipf("无法创建符号链接: %v", err)
	}
	if !forbiddenDataPath(filepath.Join(link, "secret.key")) {
		t.Fatal("经符号链接访问 data 目录必须被拦截")
	}
	if forbiddenDataPath(filepath.Join(t.TempDir(), "normal.txt")) {
		t.Fatal("普通临时路径不应被拦截")
	}
}

// TestSanitizeOAuthUsernameAvoidsReserved 验证 OAuth 自动建号不会占用内置账号名。
func TestSanitizeOAuthUsernameAvoidsReserved(t *testing.T) {
	for _, raw := range []string{"admin", "Admin", "agent", "local"} {
		got := sanitizeOAuthUsername(raw, "123")
		if oauthReservedUsernames[strings.ToLower(got)] {
			t.Errorf("sanitizeOAuthUsername(%q) = %q，仍是保留账号名", raw, got)
		}
	}
}

// TestSeedAdminRepairableSkipsOAuthBound 验证启动修复不会把 OAuth 绑定的同名账号提权。
func TestSeedAdminRepairableSkipsOAuthBound(t *testing.T) {
	bound := User{"username": "admin", "role": "user", "oauth_provider": "github", "oauth_subject": "1"}
	if seedAdminRepairable(bound) {
		t.Fatal("OAuth 绑定的 admin 账号不应被自动提升")
	}
	if !seedAdminRepairable(User{"username": "admin", "role": "user"}) {
		t.Fatal("被误降级的本地 admin 账号应恢复管理员")
	}
	if seedAdminRepairable(User{"username": "admin", "role": "admin"}) {
		t.Fatal("已是管理员的账号不需要修复")
	}
}

// TestClientIPLoopbackProxyUsesForwardedHeaders 验证本机反代场景不会把所有客户端都当成 127.0.0.1，
// 同时来自公网对端的伪造 X-Forwarded-For 仍必须被忽略。
func TestClientIPLoopbackProxyUsesForwardedHeaders(t *testing.T) {
	if GetConfig().ProxyDepth != 0 {
		t.Skip("已配置 TRUSTED_PROXY_DEPTH，走既有代理层数解析逻辑")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Real-IP", "198.51.100.7")
	if got := ClientIP(req); got != "198.51.100.7" {
		t.Fatalf("本机反代应使用 X-Real-IP，实际 %q", got)
	}
	req.Header.Del("X-Real-IP")
	req.Header.Set("X-Forwarded-For", "203.0.113.5")
	if got := ClientIP(req); got != "203.0.113.5" {
		t.Fatalf("本机反代应使用 X-Forwarded-For 最后一跳，实际 %q", got)
	}
	// 公网直连时 XFF 由客户端控制，必须忽略。
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	if got := ClientIP(req); got != "203.0.113.9" {
		t.Fatalf("公网直连不应信任伪造的 X-Forwarded-For，实际 %q", got)
	}
}

// TestDetectPHPVersionsFields 验证 PHP 探测返回前端约定的字段（sapi/path/fpm_sock）。
func TestDetectPHPVersionsFields(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("依赖 /bin/sh 脚本模拟 PHP 可执行文件")
	}
	dir := t.TempDir()
	writeExe := func(name, out string) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho '"+out+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExe("php8.2", "PHP 8.2.10 (cli) (built: Jan 1 2026)")
	writeExe("php-fpm8.1", "PHP 8.1.2 (fpm-fcgi) (built: Jan 1 2026)")
	oldBin, oldFPM := phpBinDirs, phpFPMBinDirs
	phpBinDirs, phpFPMBinDirs = []string{dir}, []string{dir}
	defer func() { phpBinDirs, phpFPMBinDirs = oldBin, oldFPM }()
	got := detectPHPVersions()
	if len(got) != 2 {
		t.Fatalf("应探测到 2 个 PHP 版本，实际 %d: %#v", len(got), got)
	}
	byVer := map[string]map[string]any{}
	for _, item := range got {
		byVer[str(item["version"])] = item
		for _, k := range []string{"version", "sapi", "path", "fpm_sock"} {
			if _, ok := item[k]; !ok {
				t.Errorf("PHP 条目缺少字段 %s: %#v", k, item)
			}
		}
	}
	if v := byVer["8.2"]; v == nil || str(v["sapi"]) != "cli" || str(v["path"]) != filepath.ToSlash(filepath.Join(dir, "php8.2")) {
		t.Errorf("cli 条目异常: %#v", byVer["8.2"])
	}
	if v := byVer["8.1"]; v == nil || str(v["sapi"]) != "fpm" || str(v["fpm_sock"]) != "/run/php/php8.1-fpm.sock" {
		t.Errorf("fpm 条目异常: %#v", byVer["8.1"])
	}
}

// TestParseListenIPv6AndResolveHostViewPath 验证 IPv6 listen 解析与宿主机视角符号链接解析。
func TestParseListenIPv6AndResolveHostViewPath(t *testing.T) {
	if got := parseListen("server { listen [::]:8443 ssl; }"); got != 8443 {
		t.Errorf("IPv6 listen 解析错误: got %d, want 8443", got)
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows 创建符号链接需要额外权限")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "demo.conf")
	if err := os.WriteFile(target, []byte("server{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.conf")
	if err := os.Symlink("demo.conf", link); err != nil {
		t.Fatal(err)
	}
	if got := resolveHostViewPath(link); got != filepath.ToSlash(target) {
		t.Errorf("resolveHostViewPath = %q, want %q", got, filepath.ToSlash(target))
	}
}

// TestRejectDangerousSQL 验证数据库查询过滤器覆盖可执行注释与常见文件读写/扩展加载原语。
func TestRejectDangerousSQL(t *testing.T) {
	blocked := []string{
		"SELECT /*!50000 LOAD_FILE('/etc/passwd') */",
		"SELECT /*M!100000 LOAD_FILE('/etc/shadow') */",
		"SELECT lo_import('/etc/passwd')",
		"SELECT lo_export(1234, '/tmp/pwn')",
		"SELECT load_extension('/tmp/evil.so')",
		"SELECT sys_exec('id')",
		"SELECT pg_read_file('/etc/passwd')",
		"SELECT 1 INTO OUTFILE '/tmp/pwn'",
		"COPY users FROM PROGRAM 'id'",
		"ATTACH DATABASE '/tmp/x.db' AS x",
		`SELECT "pg_read_file"('/etc/passwd')`,
		"SELECT 1; DROP TABLE users",
		"CREATE DATABASE evil",
	}
	for _, sql := range blocked {
		if !rejectDangerousSQL(sql) {
			t.Errorf("危险 SQL 未被拦截: %s", sql)
		}
	}
	allowed := []string{
		"SELECT 1",
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"SHOW TABLES",
		"INSERT INTO t(a) VALUES (1)",
		"SELECT 'a;b' AS x",
		"SELECT 'load_file' AS x",
		"CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT)",
		"DROP TABLE IF EXISTS t",
	}
	for _, sql := range allowed {
		if rejectDangerousSQL(sql) {
			t.Errorf("正常 SQL 被误拦截: %s", sql)
		}
	}
}

// TestValidateLogWritePath 验证「清空日志」只能作用于已存在的日志类文件，
// 不能借自定义日志登记截断任意配置/凭据文件。
func TestValidateLogWritePath(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "app.log")
	if err := os.WriteFile(logFile, []byte("line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateLogWritePath(logFile); err != nil {
		t.Fatalf("正常日志文件应允许清空: %v", err)
	}
	cfgFile := filepath.Join(dir, "config.json")
	if err := os.WriteFile(cfgFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateLogWritePath(cfgFile); err == nil {
		t.Fatal("非日志文件不应允许清空")
	}
	if _, err := validateLogWritePath("/etc/passwd"); err == nil {
		t.Fatal("系统配置文件不应允许清空")
	}
	if _, err := validateLogWritePath(filepath.Join(dir, "missing.log")); err == nil {
		t.Fatal("不存在的文件不应允许清空")
	}
}

// TestToolboxPortViewParsesSSOutput 验证端口排查解析 ss 输出时取的是 Local Address
// 而不是 Peer Address，且能解析进程名与 PID。
func TestToolboxPortViewParsesSSOutput(t *testing.T) {
	output := "State  Recv-Q Send-Q Local Address:Port  Peer Address:PortProcess\n" +
		`LISTEN 0      4096   127.0.0.1:8080      0.0.0.0:*    users:(("nginx",pid=1234,fd=6))` + "\n" +
		`LISTEN 0      128    [::]:443            [::]:*       users:(("caddy",pid=5678,fd=7))` + "\n"
	items := parseToolboxSSOutput(output)
	if len(items) != 2 {
		t.Fatalf("解析条目数 = %d，期望 2", len(items))
	}
	if items[0]["port"] != "8080" || items[0]["proto"] != "tcp" || items[0]["process"] != "nginx" {
		t.Fatalf("第一条解析错误: %v", items[0])
	}
	if pid, ok := items[0]["pid"].(int); !ok || pid != 1234 {
		t.Fatalf("第一条 pid 解析错误: %v", items[0]["pid"])
	}
	if items[1]["port"] != "443" || items[1]["proto"] != "tcp6" {
		t.Fatalf("IPv6 条目解析错误: %v", items[1])
	}
}

// TestToolboxPortViewParsesNetstatOutput 验证回退解析 netstat 输出。
func TestToolboxPortViewParsesNetstatOutput(t *testing.T) {
	output := "Active Internet connections\n" +
		"Proto Recv-Q Send-Q Local Address           Foreign Address         State       PID/Program name\n" +
		"tcp        0      0 0.0.0.0:22              0.0.0.0:*               LISTEN      999/sshd\n"
	items := parseToolboxNetstatLinux(output)
	if len(items) != 1 || items[0]["port"] != "22" || items[0]["process"] != "sshd" {
		t.Fatalf("netstat 解析错误: %v", items)
	}
}

// TestToolboxHashUsesFrontendAlgoField 验证哈希工具接受前端字段 algo 并支持算法切换。
func TestToolboxHashUsesFrontendAlgoField(t *testing.T) {
	res, err := execToolboxTool("hash", map[string]any{"text": "abc", "algo": "md5"})
	if err != nil {
		t.Fatalf("hash md5 失败: %v", err)
	}
	if res != "900150983cd24fb0d6963f7d28e17f72" {
		t.Fatalf("md5 结果 = %v", res)
	}
	res, err = execToolboxTool("hash", map[string]any{"text": "abc", "algorithm": "sha1"})
	if err != nil {
		t.Fatalf("hash sha1 失败: %v", err)
	}
	if res != "a9993e364706816aba3e25717850c26c9cd0d89d" {
		t.Fatalf("sha1 结果 = %v", res)
	}
	if _, err := execToolboxTool("hash", map[string]any{"text": "abc", "algo": "nope"}); err == nil {
		t.Fatal("不支持的哈希算法应报错")
	}
}

// TestToolboxPortScanAndDNSValidation 验证端口扫描区间与 DNS 类型校验。
func TestToolboxPortScanAndDNSValidation(t *testing.T) {
	if _, err := execToolboxTool("port_scan", map[string]any{"host": "127.0.0.1", "start_port": 1, "end_port": 300}); err == nil {
		t.Fatal("超过 200 个端口应被拒绝")
	}
	if _, err := execToolboxTool("port_scan", map[string]any{"host": "127.0.0.1", "start_port": 10, "end_port": 5}); err == nil {
		t.Fatal("结束端口小于起始端口应被拒绝")
	}
	if _, err := execToolboxTool("dns_lookup", map[string]any{"domain": "example.com", "type": "BAD"}); err == nil {
		t.Fatal("非法 DNS 类型应被拒绝")
	}
	if _, err := execToolboxTool("dns_lookup", map[string]any{"domain": "bad domain"}); err == nil {
		t.Fatal("非法域名应被拒绝")
	}
}

// TestRuntimeCreateAllowsEmptyHTMLPort 验证前端非 HTML 项目提交的空 html_port 不被误判为非法。
func TestRuntimeCreateAllowsEmptyHTMLPort(t *testing.T) {
	empty := ""
	req := runtimeCreateRequest{Type: "python", Name: "demo", ProjectDir: "/tmp", HTMLPort: &empty}
	if err := validateRuntimeCreate(&req); err != nil {
		t.Fatalf("空 html_port 应等价于未设置: %v", err)
	}
	if req.HTMLPort != nil {
		t.Fatalf("空 html_port 应归一化为 nil: %v", *req.HTMLPort)
	}
	bad := "abc"
	req = runtimeCreateRequest{Type: "html", Name: "demo", ProjectDir: "/tmp", HTMLPort: &bad}
	if err := validateRuntimeCreate(&req); err == nil {
		t.Fatal("非法 html_port 应被拒绝")
	}
	good := "8080"
	req = runtimeCreateRequest{Type: "html", Name: "demo", ProjectDir: "/tmp", HTMLPort: &good}
	if err := validateRuntimeCreate(&req); err != nil {
		t.Fatalf("合法 html_port 应通过: %v", err)
	}
}

// TestWAFHelpers 验证 WAF 变量名净化与拦截地图 IP 归属兜底。
func TestWAFHelpers(t *testing.T) {
	id := wafNginxID("demo-site")
	if strings.Contains(id, "-") || id == "" {
		t.Fatalf("WAF nginx 变量名不应包含中划线: %q", id)
	}
	if wafNginxID("demo_site") == id {
		t.Fatalf("不同站点 ID 替换后不应撞名: %q", id)
	}
	if got := wafGeoOfIP("127.0.0.1"); got != "本机回环" {
		t.Fatalf("回环归属 = %q", got)
	}
	if got := wafGeoOfIP("10.0.0.1"); got != "私有 IP" {
		t.Fatalf("私网归属 = %q", got)
	}
}

// TestTamperStatusAndIgnore 验证防篡改临时/手动停用状态语义与忽略规则。
func TestTamperStatusAndIgnore(t *testing.T) {
	now := time.Now()
	data := map[string]any{
		"enabled": true, "disabled_until": nil,
		"sites": []any{map[string]any{"site_id": "s1", "enabled": true}}, "history": []any{},
	}
	if tamperTemporarilyDisabled(data) {
		t.Fatal("未设置 disabled_until 时不应判为临时停用")
	}
	data["disabled_until"] = ""
	if tamperTemporarilyDisabled(data) {
		t.Fatal("空字符串 disabled_until 不应判为临时停用")
	}
	data["disabled_until"] = now.Add(time.Hour).Format(time.RFC3339)
	if !tamperTemporarilyDisabled(data) {
		t.Fatal("未来时间应判为临时停用")
	}
	status := tamperStatusPayload(data)
	if status["temporarily_disabled"] != true || status["enabled"] != true {
		t.Fatalf("临时停用状态载荷错误: %v", status)
	}
	manual := map[string]any{
		"enabled": false, "disabled_until": nil,
		"sites": []any{}, "history": []any{},
	}
	status = tamperStatusPayload(manual)
	if status["temporarily_disabled"] != false || status["enabled"] != false {
		t.Fatalf("手动关闭状态载荷错误: %v", status)
	}
	if !tamperIgnored([]string{".git", "*.log"}, "app.log") {
		t.Fatal("*.log 应命中忽略规则")
	}
	if !tamperIgnored([]string{".git"}, ".git/config") {
		t.Fatal(".git 目录应命中忽略规则")
	}
	if tamperIgnored([]string{".git"}, "index.php") {
		t.Fatal("正常文件不应被忽略")
	}
}

// TestSvcValidateItemRejectsInjectedTarget 验证服务监控目标字符集校验。
func TestSvcValidateItemRejectsInjectedTarget(t *testing.T) {
	req := map[string]any{"name": "s", "kind": "service", "target": "nginx; rm -rf /"}
	if err := svcValidateItem(req, true); err == nil {
		t.Fatal("含分号的监控目标应被拒绝")
	}
	req = map[string]any{"name": "s", "kind": "service", "target": "nginx.service"}
	if err := svcValidateItem(req, true); err != nil {
		t.Fatalf("合法服务名应通过: %v", err)
	}
	req = map[string]any{"name": "p", "kind": "port", "target": "127.0.0.1:80"}
	if err := svcValidateItem(req, true); err != nil {
		t.Fatalf("合法端口目标应通过: %v", err)
	}
}

// TestFRPClientProxiesAndRender 验证 FRP 代理存放在 client.proxies（与前端/Python 一致），
// 且渲染 frpc.toml 时按代理类型输出 remotePort 或逗号分隔的 customDomains 列表。
func TestFRPClientProxiesAndRender(t *testing.T) {
	proxy, herr := frpValidateProxy(map[string]any{
		"name": "web", "type": "tcp", "localIp": "127.0.0.1", "localPort": 8080, "remotePort": 18080, "enabled": true,
	})
	if herr != nil {
		t.Fatalf("合法 tcp 代理应通过: %v", herr)
	}
	httpProxy, herr := frpValidateProxy(map[string]any{
		"name": "site", "type": "http", "localIp": "127.0.0.1", "localPort": 8080,
		"customDomains": "a.example.com, *.b.example.com", "enabled": true,
	})
	if herr != nil {
		t.Fatalf("合法 http 代理应通过: %v", herr)
	}
	if _, herr := frpValidateProxy(map[string]any{
		"name": "bad name", "type": "tcp", "localPort": 8080, "remotePort": 18080,
	}); herr == nil {
		t.Fatal("含空格的代理名应被拒绝")
	}
	if _, herr := frpValidateProxy(map[string]any{
		"name": "noport", "type": "tcp", "localPort": 8080,
	}); herr == nil {
		t.Fatal("tcp 代理缺少远程端口应被拒绝")
	}
	if _, herr := frpValidateProxy(map[string]any{
		"name": "nodomain", "type": "http", "localPort": 8080,
	}); herr == nil {
		t.Fatal("http 代理缺少域名应被拒绝")
	}
	data := map[string]any{
		"mode": "client",
		"client": map[string]any{
			"serverAddr": "1.2.3.4", "serverPort": 7000, "logLevel": "info",
			"proxies": []any{proxy, httpProxy},
		},
	}
	out := frpRender(data)
	for _, want := range []string{
		"[[proxies]]", `name = "web"`, "remotePort = 18080",
		`customDomains = ["a.example.com", "*.b.example.com"]`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("frpc.toml 缺少 %q：\n%s", want, out)
		}
	}
}

// TestSSHPubLineReAllowsUnicodeComment 验证带中文/符号注释的公钥行仍能通过校验。
func TestSSHPubLineReAllowsUnicodeComment(t *testing.T) {
	line := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKx0 test@host 中文备注 (测试)"
	if !sshPubLineRe.MatchString(line) {
		t.Fatal("含中文注释的公钥行应被接受")
	}
	if sshPubLineRe.MatchString("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKx0 bad\ncomment") {
		t.Fatal("含换行的公钥行应被拒绝")
	}
}

// TestOpsAssistantBlockedCommands 验证运维助手的危险命令拦截覆盖参数拆分/长选项/引号等绕过写法，
// 同时不误伤普通目录清理命令。
func TestOpsAssistantBlockedCommands(t *testing.T) {
	blocked := []string{
		"rm -rf /",
		"rm -fr /",
		"rm -r -f /",
		"rm --recursive --force /",
		"rm -rf -- /",
		`rm -rf "/"`,
		`bash -c 'rm -rf /'`,
		"sudo rm -rf /*",
		"rm -rf /etc",
		"rm -r -f /etc/*",
		"rm -rf / --no-preserve-root",
		"mkfs.ext4 /dev/sda1",
		"dd if=/dev/zero of=/dev/sda",
		"shutdown -h now",
	}
	for _, cmd := range blocked {
		if _, ok := opsAssistantCommandBlocked(cmd); !ok {
			t.Errorf("危险命令应被拦截: %q", cmd)
		}
	}
	allowed := []string{
		"ls -la /",
		"rm -rf /tmp/graw-test-dir",
		"rm -f /tmp/a.txt",
		"rm -r /tmp/graw-old-dir",
		"df -h",
	}
	for _, cmd := range allowed {
		if reason, ok := opsAssistantCommandBlocked(cmd); ok {
			t.Errorf("普通命令不应被拦截: %q（原因：%s）", cmd, reason)
		}
	}
}

// TestOpsAssistantTruncateKeepsUTF8 验证输出截断不会把中文/emoji 切成非法 UTF-8。
func TestOpsAssistantTruncateKeepsUTF8(t *testing.T) {
	out := opsAssistantTruncate("a"+strings.Repeat("中", 3000), 6000)
	if !utf8.ValidString(out) {
		t.Fatal("截断后的输出包含非法 UTF-8")
	}
	if !strings.Contains(out, "输出过长已截断") {
		t.Fatal("截断提示缺失")
	}
}

// TestOpsAssistantConfigDefaults 验证运维助手默认配置（默认 API / 无限调用 / 审批模式）与范围归一化。
func TestOpsAssistantConfigDefaults(t *testing.T) {
	cfg := opsAssistantNormalizeConfig(opsAssistantConfig{})
	if cfg.BaseURL != "https://fai.shunx.top/v1" {
		t.Errorf("默认 API 应为 https://fai.shunx.top/v1，实际 %q", cfg.BaseURL)
	}
	if cfg.MaxSteps != -1 {
		t.Errorf("默认最大工具调用次数应为 -1（无限），实际 %d", cfg.MaxSteps)
	}
	if cfg.ExecMode != opsAssistantModeApprove {
		t.Errorf("默认执行模式应为 approve，实际 %q", cfg.ExecMode)
	}
	if cfg.TimeoutSeconds != opsAssistantDefaultTimeout {
		t.Errorf("默认超时应为 %d，实际 %d", opsAssistantDefaultTimeout, cfg.TimeoutSeconds)
	}
	cfg = opsAssistantNormalizeConfig(opsAssistantConfig{BaseURL: "https://example.com/v1/", MaxSteps: 999, ExecMode: "sole"})
	if cfg.BaseURL != "https://example.com/v1" {
		t.Errorf("BaseURL 应去除末尾斜杠，实际 %q", cfg.BaseURL)
	}
	if cfg.MaxSteps != opsAssistantMaxSteps {
		t.Errorf("超过上限应被截断为 %d，实际 %d", opsAssistantMaxSteps, cfg.MaxSteps)
	}
	if cfg.ExecMode != opsAssistantModeSole {
		t.Errorf("合法执行模式应保留，实际 %q", cfg.ExecMode)
	}
	cfg = opsAssistantNormalizeConfig(opsAssistantConfig{MaxSteps: -5, ExecMode: "unknown"})
	if cfg.MaxSteps != -1 {
		t.Errorf("小于 -1 的步数应归一化为 -1，实际 %d", cfg.MaxSteps)
	}
	if cfg.ExecMode != opsAssistantModeApprove {
		t.Errorf("非法执行模式应回退为 approve，实际 %q", cfg.ExecMode)
	}
}

// TestOpsAssistantParseCalls 验证工具调用解析只接受 run_terminal 的命令与超时，并生成前端审批单。
func TestOpsAssistantParseCalls(t *testing.T) {
	cfg := opsAssistantConfig{TimeoutSeconds: 30}
	calls := []any{
		map[string]any{
			"id": "c1",
			"function": map[string]any{
				"name":      "run_terminal",
				"arguments": `{"command":"df -h","timeout_seconds":45}`,
			},
		},
		map[string]any{
			"id": "c2",
			"function": map[string]any{
				"name":      "other_tool",
				"arguments": `{"command":"rm -rf /"}`,
			},
		},
	}
	parsed, public := opsAssistantParseCalls(calls, cfg)
	if len(parsed) != 2 || len(public) != 2 {
		t.Fatalf("应解析出 2 条调用，实际 parsed=%d public=%d", len(parsed), len(public))
	}
	if parsed[0].Command != "df -h" || parsed[0].TimeoutSeconds != 45 {
		t.Errorf("run_terminal 解析错误: %+v", parsed[0])
	}
	if public[0]["command"] != "df -h" || public[0]["timeout_seconds"] != 45 {
		t.Errorf("审批单展示字段错误: %+v", public[0])
	}
	if parsed[1].Name != "other_tool" || public[1]["tool"] != "other_tool" || public[1]["command"] != "" {
		t.Errorf("非白名单工具应保留名称且不暴露命令: parsed=%+v public=%+v", parsed[1], public[1])
	}
}

// TestOpsAssistantPendingLifecycle 验证审批单只能由发起人取出，且取用一次即失效。
func TestOpsAssistantPendingLifecycle(t *testing.T) {
	opsAssistantPendingMu.Lock()
	opsAssistantPendingMap = map[string]*opsAssistantPending{}
	opsAssistantPendingMu.Unlock()
	t.Cleanup(func() {
		opsAssistantPendingMu.Lock()
		opsAssistantPendingMap = map[string]*opsAssistantPending{}
		opsAssistantPendingMu.Unlock()
	})
	id, err := opsAssistantStorePending(&opsAssistantPending{
		Username: "alice", Calls: []opsAssistantCall{{ID: "c1", Name: "run_terminal", Command: "df -h"}},
	})
	if err != nil || id == "" {
		t.Fatalf("存储审批单失败: id=%q err=%v", id, err)
	}
	if p := opsAssistantTakePending(id, "bob"); p != nil {
		t.Fatal("其它用户不应能取出审批单")
	}
	p := opsAssistantTakePending(id, "alice")
	if p == nil || len(p.Calls) != 1 || p.Calls[0].Command != "df -h" {
		t.Fatalf("发起人应能取出审批单: %+v", p)
	}
	if again := opsAssistantTakePending(id, "alice"); again != nil {
		t.Fatal("审批单取用一次后应失效")
	}
}

// TestOpsAssistantApprovalLoop 验证审批模式先暂停返回待审批命令，拒绝后把拒绝结果回给模型并继续得到回答。
func TestOpsAssistantApprovalLoop(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			// 第一次返回工具调用，触发审批暂停
			_, _ = w.Write([]byte(`{"model":"fake","choices":[{"message":{"content":"先检查磁盘","tool_calls":[{"id":"call_1","type":"function","function":{"name":"run_terminal","arguments":"{\"command\":\"df -h\"}"}}]}}]}`))
			return
		}
		// 第二次收到拒绝结果后直接回答
		_, _ = w.Write([]byte(`{"model":"fake","choices":[{"message":{"content":"已取消执行"}}]}`))
	}))
	defer srv.Close()

	cfg := opsAssistantConfig{
		BaseURL: srv.URL, Model: "fake", TimeoutSeconds: 30,
		MaxSteps: -1, ExecMode: opsAssistantModeApprove,
	}
	state := &opsAssistantLoopState{
		cfg: cfg, operator: "tester",
		messages: []any{map[string]any{"role": "user", "content": "查看磁盘"}},
		traces:   []map[string]any{}, modelName: cfg.Model,
	}
	pending, _, truncated, err := state.run(context.Background())
	if err != nil {
		t.Fatalf("run 失败: %v", err)
	}
	if !pending || truncated {
		t.Fatalf("审批模式应暂停等待审批: pending=%v truncated=%v", pending, truncated)
	}
	if len(state.pendingCalls) != 1 || state.pendingCalls[0].Command != "df -h" {
		t.Fatalf("待审批命令解析错误: %+v", state.pendingCalls)
	}
	// 拒绝执行：不调用 HostShell，只把拒绝结果写回消息
	state.handleToolCalls(state.pendingCalls, true)
	if len(state.traces) != 1 || state.traces[0]["rejected"] != true {
		t.Fatalf("拒绝轨迹错误: %+v", state.traces)
	}
	pending, reply, truncated, err := state.run(context.Background())
	if err != nil {
		t.Fatalf("续跑失败: %v", err)
	}
	if pending || truncated || reply != "已取消执行" {
		t.Fatalf("续跑结果错误: pending=%v truncated=%v reply=%q", pending, truncated, reply)
	}
	if calls != 2 {
		t.Fatalf("模型应被调用 2 次，实际 %d", calls)
	}
}

// TestPluginPanelModulesIncludeFoxcode 验证 Foxcode 已纳入面板插件模块白名单。
func TestPluginPanelModulesIncludeFoxcode(t *testing.T) {
	if !pluginPanelModules["foxcode"] {
		t.Fatal("foxcode 应出现在 pluginPanelModules 白名单中")
	}
	found := false
	for _, m := range pluginPanelModuleList() {
		if m == "foxcode" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("pluginPanelModuleList 应包含 foxcode")
	}
	manifest, err := validatePluginManifest(map[string]any{
		"api_version": 1,
		"id":          "foxcode",
		"name":        "Foxcode",
		"version":     "1.0.0",
		"description": "Foxcode panel plugin",
		"kind":        "panel",
		"module":      "foxcode",
	})
	if err != nil {
		t.Fatalf("Foxcode 面板插件清单应通过校验: %v", err)
	}
	if manifest["kind"] != "panel" || manifest["module"] != "foxcode" {
		t.Fatalf("kind/module 校验结果错误: %+v", manifest)
	}
}

// TestRunCommandInputTimeoutKillsChildren 验证超时不仅杀掉直接子进程，还会杀掉其派生的子进程，
// 不会因为孙进程继续持有 stdout 管道而阻塞到命令自然结束。
func TestRunCommandInputTimeoutKillsChildren(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 使用 PowerShell 分支，不适用")
	}
	start := time.Now()
	res := runCommandInput(1*time.Second, "", "/bin/sh", "-c", "sleep 5")
	elapsed := time.Since(start)
	if res.Code != 124 {
		t.Errorf("超时退出码 = %d，期望 124", res.Code)
	}
	if !errors.Is(res.Err, context.DeadlineExceeded) {
		t.Errorf("超时错误 = %v，期望 DeadlineExceeded", res.Err)
	}
	if elapsed > 3*time.Second {
		t.Errorf("超时命令耗时 %v，子进程可能未被终止", elapsed)
	}
}

// TestValidateSiteProxyURL 验证反向代理地址校验：缺少协议时自动补 http://，
// 但 ftp://、javascript:、缺少主机等畸形地址必须被拒绝，避免生成损坏的 nginx 配置。
func TestValidateSiteProxyURL(t *testing.T) {
	good := []string{
		"http://127.0.0.1:8080",
		"https://example.com/path?x=1",
		"http://[::1]:8080",
		"localhost:8080",
	}
	for _, raw := range good {
		proxy := normalizeProxy(raw)
		if herr := validateSitePayload(siteTypeProxy, []string{"example.com"}, "", proxy, nil, "", "", "", "", nil); herr != nil {
			t.Errorf("合法代理地址 %q 被拒绝（规范化后 %q）: %v", raw, proxy, herr)
		}
	}
	bad := []string{"ftp://x", "javascript:alert(1)", "http://", "http://://x", "http://ftp://x"}
	for _, raw := range bad {
		proxy := normalizeProxy(raw)
		if herr := validateSitePayload(siteTypeProxy, []string{"example.com"}, "", proxy, nil, "", "", "", "", nil); herr == nil {
			t.Errorf("非法代理地址 %q 应被拒绝（规范化后 %q）", raw, proxy)
		}
	}
}

// TestDockerContainerCmdErrorMapping 验证不存在的容器返回 404 而不是 500。
func TestDockerContainerCmdErrorMapping(t *testing.T) {
	herr := dockerContainerCmdError(CmdResult{
		Code: 1, Stderr: "Error response from daemon: No such container: nope",
	})
	if herr.Status != http.StatusNotFound {
		t.Errorf("不存在容器的状态码 = %d，期望 404", herr.Status)
	}
	herr = dockerContainerCmdError(CmdResult{Code: 1, Stderr: "permission denied"})
	if herr.Status != http.StatusInternalServerError {
		t.Errorf("其它 Docker 错误的状态码 = %d，期望 500", herr.Status)
	}
}

// TestExternalSiteConfigParsing 验证外部 nginx 站点解析：
//   - root 必须忽略 location 块内的 root 并取 server 级最后一个；
//   - proxy_pass 只认根路径 location，兼容 = / ~ / ~* / ^~ / 修饰符；
//   - include 的片段（如 1Panel 反代片段）需要展开后再解析。
func TestExternalSiteConfigParsing(t *testing.T) {
	conf := `
server {
    listen 80;
    server_name example.com www.example.com;
    root /var/www/first;
    location /.well-known {
        root /usr/share/nginx/html;
    }
    location ^~ / {
        proxy_pass http://127.0.0.1:8080/backend;
    }
    root /var/www/site;
}
`
	if got := parseRootDir(conf); got != "/var/www/site" {
		t.Errorf("parseRootDir = %q，期望 /var/www/site", got)
	}
	if got := parseProxyPass(conf); got != "http://127.0.0.1:8080/backend" {
		t.Errorf("parseProxyPass（^~ / 修饰符）= %q", got)
	}
	for _, mod := range []string{"=", "~", "~*", "^~"} {
		c := "server {\n location " + mod + " / { proxy_pass http://127.0.0.1:9000; }\n}"
		if got := parseProxyPass(c); got != "http://127.0.0.1:9000" {
			t.Errorf("location %s / 的 proxy_pass 未识别: %q", mod, got)
		}
	}
	staticConf := `
server {
    root /var/www/site;
    location ^~ /api/ { proxy_pass http://127.0.0.1:9000; }
    location / { try_files $uri $uri/ =404; }
}
`
	if got := parseProxyPass(staticConf); got != "" {
		t.Errorf("子路径 location 的 proxy_pass 不应被视为整站反代，实际 %q", got)
	}

	dir := t.TempDir()
	proxyDir := filepath.Join(dir, "proxy")
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proxyDir, "api.conf"), []byte("location ^~ / { proxy_pass http://127.0.0.1:7000; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mainPath := filepath.Join(dir, "site.conf")
	mainConf := "server {\n server_name inc.example.com;\n root /var/www/inc;\n include " + filepath.ToSlash(proxyDir) + "/*.conf;\n}\n"
	if err := os.WriteFile(mainPath, []byte(mainConf), 0o644); err != nil {
		t.Fatal(err)
	}
	expanded, ok := resolveExternalSiteConf(mainPath)
	if !ok {
		t.Fatal("resolveExternalSiteConf 读取失败")
	}
	if got := parseProxyPass(expanded); got != "http://127.0.0.1:7000" {
		t.Errorf("include 片段未展开，parseProxyPass = %q", got)
	}
}

// TestTruncateHelpersKeepUTF8 验证所有按字节截断的辅助函数都保持 UTF-8 合法，
// 避免中文输出被切成替换字符。
func TestTruncateHelpersKeepUTF8(t *testing.T) {
	s := strings.Repeat("中", 100)
	for _, got := range []string{
		truncateStr(s, 10),
		truncateTailStr(s, 10),
		tailText(s, 10),
		cropText(s, 10),
		clipText(s, 10),
		cropHTTPDetail(s),
	} {
		if !utf8.ValidString(got) {
			t.Errorf("截断结果包含非法 UTF-8: %q", got)
		}
	}
	// 尾部截断必须保留真正的末尾内容。
	tail := truncateTailStr("前缀-中文结尾", 9)
	if !strings.HasSuffix("前缀-中文结尾", tail) || !utf8.ValidString(tail) {
		t.Errorf("truncateTailStr 结果异常: %q", tail)
	}
}

// TestDecodeOptionalJSON 验证可选请求体解析：空体放行、格式错误必须 400。
func TestDecodeOptionalJSON(t *testing.T) {
	var out struct {
		Enabled *bool `json:"enabled"`
	}
	req := httptest.NewRequest(http.MethodPost, "/api/x", bytes.NewReader([]byte("{bad")))
	if err := DecodeOptionalJSON(req, &out); err == nil {
		t.Fatal("非法 JSON 应返回错误")
	} else if he, ok := err.(*HTTPError); !ok || he.Status != http.StatusBadRequest {
		t.Fatalf("非法 JSON 状态码应为 400，实际 %v", err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/x", strings.NewReader(""))
	if err := DecodeOptionalJSON(req, &out); err != nil {
		t.Fatalf("空请求体应放行，实际 %v", err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/x", strings.NewReader(`{"enabled":false}`))
	if err := DecodeOptionalJSON(req, &out); err != nil || out.Enabled == nil || *out.Enabled {
		t.Fatalf("合法请求体解析失败: %v %+v", err, out)
	}
}

// TestHostChrootExecPath 验证容器模式下的可执行文件路径转换：
// HostWhich 返回容器可见路径（HOST_ROOT 前缀），HostCmd 需要宿主机视角路径。
func TestHostChrootExecPath(t *testing.T) {
	if remoteActive() {
		t.Skip("远程节点不涉及 HOST_ROOT 映射")
	}
	root := GetConfig().HostRoot
	if root == "" {
		t.Skip("当前测试环境未设置 HOST_ROOT")
	}
	got := hostChrootExecPath(filepath.Join(root, "usr", "bin", "mongosh"))
	if got != "/usr/bin/mongosh" {
		t.Errorf("hostChrootExecPath = %q，期望 /usr/bin/mongosh", got)
	}
}
