package graw

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestParseImageRef(t *testing.T) {
	cases := []struct {
		in       string
		wantRepo string
		wantTag  string
	}{
		{"shunx/graw:latest", "shunx/graw", "latest"},
		{"shunx/graw", "shunx/graw", ""},
		{"shunx/graw:2.0.1", "shunx/graw", "2.0.1"},
		{"registry.example.com:5000/shunx/graw:1.2.3", "registry.example.com:5000/shunx/graw", "1.2.3"},
		{"shunx/graw@sha256:abcdef", "shunx/graw", ""},
		{"shunx/graw:2.0.1@sha256:abcdef", "shunx/graw", "2.0.1"},
		{"registry.example.com:5000/shunx/graw", "registry.example.com:5000/shunx/graw", ""},
	}
	for _, c := range cases {
		repo, tag := parseImageRef(c.in)
		if repo != c.wantRepo || tag != c.wantTag {
			t.Fatalf("parseImageRef(%q) = (%q, %q)，期望 (%q, %q)", c.in, repo, tag, c.wantRepo, c.wantTag)
		}
	}
}

func TestBuildDockerRunCreateRequest(t *testing.T) {
	self := map[string]any{
		"Id":   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"Name": "/graw-panel",
		"Config": map[string]any{
			"Image":      "shunx/graw:2.0.0",
			"Hostname":   "0123456789ab",
			"Env":        []any{"HOST_ROOT=/host", "GRAW_HOST_DATA=/opt/graw/data"},
			"Labels":     map[string]any{"com.docker.compose.project": "graw"},
			"Cmd":        []any{"/app/backend-go/graw-go"},
			"Entrypoint": []any{},
			"Tty":        false,
			"OpenStdin":  false,
			"StopSignal": "SIGTERM",
		},
		"HostConfig": map[string]any{
			"Binds":         []any{"/opt/graw/data:/app/backend/data", "/:/host:rslave", "/var/run/docker.sock:/var/run/docker.sock"},
			"NetworkMode":   "host",
			"Privileged":    true,
			"PidMode":       "host",
			"RestartPolicy": map[string]any{"Name": "unless-stopped", "MaximumRetryCount": float64(0)},
			"Memory":        float64(0),
			"AutoRemove":    false,
		},
		"Mounts": []any{},
	}
	create, err := buildDockerRunCreateRequest(self, "shunx/graw:2.0.1")
	if err != nil {
		t.Fatalf("构造重建参数失败: %v", err)
	}
	if create["Image"] != "shunx/graw:2.0.1" {
		t.Fatalf("目标镜像未被替换: %v", create["Image"])
	}
	if _, ok := create["Hostname"]; ok {
		t.Fatalf("默认短容器 ID hostname 不应透传")
	}
	if _, ok := create["Tty"]; ok {
		t.Fatalf("false 布尔字段不应透传")
	}
	hc := create["HostConfig"].(map[string]any)
	if hc["NetworkMode"] != "host" || hc["Privileged"] != true || hc["PidMode"] != "host" {
		t.Fatalf("HostConfig 关键字段透传不符: %#v", hc)
	}
	if _, ok := hc["AutoRemove"]; ok {
		t.Fatalf("false 的 AutoRemove 不应透传")
	}
	if _, ok := hc["Memory"]; ok {
		t.Fatalf("0 的内存限制不应透传")
	}
	binds, ok := hc["Binds"].([]string)
	if !ok || len(binds) != 3 {
		t.Fatalf("Binds 透传不符: %#v", hc["Binds"])
	}
	rp, ok := hc["RestartPolicy"].(map[string]any)
	if !ok || rp["Name"] != "unless-stopped" {
		t.Fatalf("RestartPolicy 透传不符: %#v", hc["RestartPolicy"])
	}
}

func TestBuildDockerRunCreateRequestMountsAndExplicitHostname(t *testing.T) {
	self := map[string]any{
		"Id":   "abcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcd",
		"Name": "/graw-panel",
		"Config": map[string]any{
			"Image":    "shunx/graw:latest",
			"Hostname": "panel.example.com",
		},
		"HostConfig": map[string]any{
			"NetworkMode": "default",
		},
		"Mounts": []any{
			map[string]any{"Type": "bind", "Source": "/opt/graw/data", "Destination": "/app/backend/data", "Mode": "rw"},
			map[string]any{"Type": "tmpfs", "Destination": "/tmp"},
		},
	}
	create, err := buildDockerRunCreateRequest(self, "shunx/graw:latest")
	if err != nil {
		t.Fatalf("构造重建参数失败: %v", err)
	}
	if create["Hostname"] != "panel.example.com" {
		t.Fatalf("显式 hostname 应保留: %v", create["Hostname"])
	}
	hc := create["HostConfig"].(map[string]any)
	if hc["NetworkMode"] != "bridge" {
		t.Fatalf("default 网络模式应归一化为 bridge: %v", hc["NetworkMode"])
	}
	binds, ok := hc["Binds"].([]string)
	if !ok || len(binds) != 1 || binds[0] != "/opt/graw/data:/app/backend/data:rw" {
		t.Fatalf("Mounts 转 Binds 不符: %#v", hc["Binds"])
	}
}

func TestBuildDockerRunCreateRequestRejectsContainerNetwork(t *testing.T) {
	self := map[string]any{
		"Config":     map[string]any{"Image": "shunx/graw:latest"},
		"HostConfig": map[string]any{"NetworkMode": "container:other"},
	}
	if _, err := buildDockerRunCreateRequest(self, "shunx/graw:latest"); err == nil {
		t.Fatalf("container: 网络模式应被拒绝")
	}
	selfAutoRemove := map[string]any{
		"Config":     map[string]any{"Image": "shunx/graw:latest"},
		"HostConfig": map[string]any{"NetworkMode": "host", "AutoRemove": true},
	}
	if _, err := buildDockerRunCreateRequest(selfAutoRemove, "shunx/graw:latest"); err == nil {
		t.Fatalf("AutoRemove 容器应被拒绝（停止即删除无法回滚）")
	}
}

func TestComposeInfoFromLabels(t *testing.T) {
	labels := map[string]string{
		"com.docker.compose.project":              "graw",
		"com.docker.compose.service":              "graw",
		"com.docker.compose.project.working_dir":  "/opt/graw",
		"com.docker.compose.project.config_files": "/opt/graw/docker-compose.yml,/opt/graw/docker-compose.override.yml",
	}
	info := composeInfoFromLabels(labels)
	if info.WorkingDir != "/opt/graw" || info.Project != "graw" || info.Service != "graw" {
		t.Fatalf("compose 上下文解析不符: %#v", info)
	}
	if len(info.ConfigFiles) != 2 || info.ConfigFiles[1] != "/opt/graw/docker-compose.override.yml" {
		t.Fatalf("config_files 解析不符: %#v", info.ConfigFiles)
	}
	// 上次更新写入的 update-override.yml 不应被当作基础配置文件带入下一次更新
	info3 := composeInfoFromLabels(map[string]string{
		"com.docker.compose.project":              "graw",
		"com.docker.compose.project.working_dir":  "/opt/graw",
		"com.docker.compose.project.config_files": "/opt/graw/docker-compose.yml,/app/backend/data/update-override.yml",
	})
	if len(info3.ConfigFiles) != 1 || info3.ConfigFiles[0] != "/opt/graw/docker-compose.yml" {
		t.Fatalf("update-override.yml 应被过滤: %#v", info3.ConfigFiles)
	}
	// working_dir 缺失时用首个配置文件目录兜底
	info2 := composeInfoFromLabels(map[string]string{
		"com.docker.compose.project.config_files": "/srv/app/docker-compose.yml",
	})
	if info2.WorkingDir != "/srv/app" {
		t.Fatalf("working_dir 兜底不符: %q", info2.WorkingDir)
	}
}

func TestContainerBindMapPrefersMountSourceForNamedVolume(t *testing.T) {
	self := map[string]any{
		"HostConfig": map[string]any{
			"Binds": []any{"graw-data:/app/backend/data"},
		},
		"Mounts": []any{
			map[string]any{
				"Type":        "volume",
				"Name":        "graw-data",
				"Source":      "/var/lib/docker/volumes/graw-data/_data",
				"Destination": "/app/backend/data",
			},
		},
	}
	binds := containerBindMap(self)
	if got := binds["app/backend/data"]; got != "/var/lib/docker/volumes/graw-data/_data" {
		t.Fatalf("命名卷应优先解析为宿主机挂载点，实际 %q", got)
	}
	if got := resolveHostDataDir(self); got != "/var/lib/docker/volumes/graw-data/_data" {
		t.Fatalf("resolveHostDataDir 应返回命名卷挂载点，实际 %q", got)
	}
	// Mounts 缺失时仍保留 Binds 中的卷名，供 docker -v 挂卷兜底
	selfNoMounts := map[string]any{
		"HostConfig": map[string]any{"Binds": []any{"graw-data:/app/backend/data"}},
	}
	if got := containerBindMap(selfNoMounts)["app/backend/data"]; got != "graw-data" {
		t.Fatalf("Binds 卷名兜底不符: %q", got)
	}
}

func TestIsDockerMountSource(t *testing.T) {
	for _, s := range []string{"/opt/graw/data", "graw-data", "graw_data.1"} {
		if !isDockerMountSource(s) {
			t.Fatalf("应接受挂载源 %q", s)
		}
	}
	for _, s := range []string{"", "./data", "../data", "a/b", "a:b", ".hidden"} {
		if isDockerMountSource(s) {
			t.Fatalf("应拒绝挂载源 %q", s)
		}
	}
}

func TestPanelContainerScoreExcludesUpdateHelper(t *testing.T) {
	panel := map[string]any{
		"Name": "/graw-panel",
		"Config": map[string]any{
			"Image": "shunx/graw:2.0.5",
		},
		"HostConfig": map[string]any{
			"Binds": []any{"/:/host:rslave", "/opt/graw/data:/app/backend/data", "/var/run/docker.sock:/var/run/docker.sock"},
		},
	}
	helper := map[string]any{
		"Name": "/graw-update-helper-1",
		"Config": map[string]any{
			"Image":  "shunx/graw:2.0.5",
			"Labels": map[string]any{"graw.update.helper": "1"},
		},
		"HostConfig": map[string]any{
			"Binds": []any{"/:/host:rslave", "/opt/graw/data:/app/backend/data", "/var/run/docker.sock:/var/run/docker.sock"},
		},
	}
	if score := panelContainerScore(panel); score < 7 {
		t.Fatalf("面板特征分应达标，实际 %d", score)
	}
	if score := panelContainerScore(helper); score >= 7 {
		t.Fatalf("更新 helper 不应被识别为面板，实际得分 %d", score)
	}
}

func TestIsPanelSelfCandidateRequiresRunning(t *testing.T) {
	baseConfig := map[string]any{
		"Image": "shunx/graw:2.0.5",
	}
	baseHC := map[string]any{
		"Binds": []any{"/:/host:rslave", "/opt/graw/data:/app/backend/data", "/var/run/docker.sock:/var/run/docker.sock"},
	}
	stopped := map[string]any{
		"Name":       "/graw-panel",
		"Config":     baseConfig,
		"HostConfig": baseHC,
		"State":      map[string]any{"Running": false},
	}
	if isPanelSelfCandidate(stopped, true) || isPanelSelfCandidate(stopped, false) {
		t.Fatalf("已停止容器不应作为面板自身候选")
	}
	running := map[string]any{
		"Name":       "/graw-panel",
		"Config":     baseConfig,
		"HostConfig": baseHC,
		"State":      map[string]any{"Running": true},
	}
	if !isPanelSelfCandidate(running, true) || !isPanelSelfCandidate(running, false) {
		t.Fatalf("运行中的面板容器应被接受")
	}
}

func TestDockerRunTargetForLatest(t *testing.T) {
	t.Setenv("GRAW_VERSION", "2.0.5")
	self := map[string]any{"Config": map[string]any{"Image": "shunx/graw:latest"}}
	target, repo, tag, err := dockerRunTargetForLatest(self, "2.0.6")
	if err != nil || target != "shunx/graw:2.0.6" || repo != "shunx/graw" || tag != "2.0.6" {
		t.Fatalf("latest 应更新到最高语义版本: target=%q repo=%q tag=%q err=%v", target, repo, tag, err)
	}
	selfBare := map[string]any{"Config": map[string]any{"Image": "shunx/graw"}}
	if target, _, tag, err = dockerRunTargetForLatest(selfBare, "v2.0.6"); err != nil || target != "shunx/graw:2.0.6" || tag != "2.0.6" {
		t.Fatalf("无 tag 镜像应更新到最高语义版本: target=%q tag=%q err=%v", target, tag, err)
	}
	if _, _, _, err = dockerRunTargetForLatest(self, "2.0.4"); err == nil {
		t.Fatalf("目标版本低于当前版本时应拒绝降级")
	}
}

func TestDiscoverComposeFiles(t *testing.T) {
	dir := t.TempDir()
	if files := discoverComposeFiles(dir); len(files) != 0 {
		t.Fatalf("空目录不应发现 compose 文件: %v", files)
	}
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("services: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("docker-compose.yml")
	write("docker-compose.override.yml")
	files := discoverComposeFiles(dir)
	if len(files) != 2 || filepath.Base(files[0]) != "docker-compose.yml" || filepath.Base(files[1]) != "docker-compose.override.yml" {
		t.Fatalf("compose 文件发现不符: %v", files)
	}
	write("compose.yaml")
	files = discoverComposeFiles(dir)
	if len(files) != 2 || filepath.Base(files[0]) != "compose.yaml" {
		t.Fatalf("compose.yaml 应优先于 docker-compose.yml: %v", files)
	}
}

func TestVersionCompare(t *testing.T) {
	if compareVersion("2.0.1", "2.0.0") <= 0 {
		t.Fatalf("2.0.1 应大于 2.0.0")
	}
	if compareVersion("v2.0.1", "2.0.1") != 0 {
		t.Fatalf("v 前缀应等价")
	}
	if compareVersion("1.9.9", "2.0") >= 0 {
		t.Fatalf("1.9.9 应小于 2.0")
	}
	if versionKey("1.2.3")[2] != 3 {
		t.Fatalf("versionKey 解析错误")
	}
}

func TestUniqueContainerName(t *testing.T) {
	long := ""
	for i := 0; i < 150; i++ {
		long += "a"
	}
	got := uniqueContainerName(long, "-old-20260101120000")
	if len(got) > 120 {
		t.Fatalf("容器名超长: %d", len(got))
	}
	if got[len(got)-19:] != "-old-20260101120000" {
		t.Fatalf("后缀不应被截断: %q", got)
	}
}

// fakeDockerEngine 用最小化的 Docker Engine API 模拟器验证 docker-run 重建/回滚流程。
type fakeDockerEngine struct {
	mu         sync.Mutex
	calls      []string
	createBody map[string]any
	createName string
	oldRunning bool
	oldName    string
	newName    string
	newRunning bool
	newRemoved bool
	oldRemoved bool
	failStart  bool
}

func (f *fakeDockerEngine) record(r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.mu.Unlock()
}

func (f *fakeDockerEngine) callIndex(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, c := range f.calls {
		if c == prefix {
			return i
		}
	}
	return -1
}

func (f *fakeDockerEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/images/create":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{\"status\":\"Pulling\"}\n"))
	case r.Method == http.MethodPost && path == "/containers/create":
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		f.mu.Lock()
		f.createBody = body
		f.createName = r.URL.Query().Get("name")
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"Id":"newid"}`))
	case r.Method == http.MethodGet && path == "/containers/oldid/json":
		f.mu.Lock()
		running := f.oldRunning
		f.mu.Unlock()
		status := "exited"
		if running {
			status = "running"
		}
		writeJSONState(w, running, status)
	case r.Method == http.MethodGet && path == "/containers/newid/json":
		f.mu.Lock()
		running := f.newRunning
		f.mu.Unlock()
		status := "created"
		if running {
			status = "running"
		}
		writeJSONState(w, running, status)
	case r.Method == http.MethodPost && path == "/containers/oldid/stop":
		f.mu.Lock()
		f.oldRunning = false
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/containers/oldid/rename":
		f.mu.Lock()
		f.oldName = r.URL.Query().Get("name")
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/containers/newid/rename":
		f.mu.Lock()
		f.newName = r.URL.Query().Get("name")
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/containers/newid/start":
		f.mu.Lock()
		fail := f.failStart
		if !fail {
			f.newRunning = true
		}
		f.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"start boom"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && path == "/containers/oldid/start":
		f.mu.Lock()
		f.oldRunning = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete && path == "/containers/newid":
		f.mu.Lock()
		f.newRemoved = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete && path == "/containers/oldid":
		f.mu.Lock()
		f.oldRemoved = true
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"not found"}`))
	}
}

func writeJSONState(w http.ResponseWriter, running bool, status string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"State": map[string]any{"Running": running, "Restarting": false, "Status": status},
	})
}

func startFakeDockerEngine(t *testing.T, f *fakeDockerEngine) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("监听 unix socket 失败: %v", err)
	}
	srv := &http.Server{Handler: f}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv("DOCKER_HOST", "unix://"+sock)
}

func newTestDockerRunConfig(logPath string) *updateHelperConfig {
	return &updateHelperConfig{
		Mode:    "docker-run",
		LogPath: logPath,
		DockerRun: &dockerRunHelperConfig{
			ContainerID: "oldid",
			Name:        "graw-panel",
			BackupName:  "graw-panel-old-1",
			TempName:    "graw-panel-new-1",
			TargetImage: "shunx/graw:2.0.1",
			PullRepo:    "shunx/graw",
			PullTag:     "2.0.1",
			Create:      map[string]any{"Image": "shunx/graw:2.0.1", "HostConfig": map[string]any{"NetworkMode": "host"}},
		},
	}
}

func TestRunDockerRunUpdateSuccess(t *testing.T) {
	f := &fakeDockerEngine{oldRunning: true}
	startFakeDockerEngine(t, f)
	logPath := filepath.Join(t.TempDir(), "update.log")
	lg := newUpdateLogger(logPath)
	code := runDockerRunUpdate(newTestDockerRunConfig(logPath), lg)
	lg.Close()
	if code != 0 {
		t.Fatalf("更新应成功，实际退出码 %d", code)
	}
	f.mu.Lock()
	createName := f.createName
	createBody := f.createBody
	oldName := f.oldName
	newName := f.newName
	oldRemoved := f.oldRemoved
	oldRunning := f.oldRunning
	f.mu.Unlock()
	if createName != "graw-panel-new-1" {
		t.Fatalf("新容器应以临时名创建，实际 %q", createName)
	}
	if createBody["Image"] != "shunx/graw:2.0.1" {
		t.Fatalf("创建配置镜像不符: %#v", createBody["Image"])
	}
	if oldName != "graw-panel-old-1" || newName != "graw-panel" {
		t.Fatalf("切换改名不符: old=%q new=%q", oldName, newName)
	}
	if !oldRemoved || oldRunning {
		t.Fatalf("成功后应删除旧容器: removed=%v running=%v", oldRemoved, oldRunning)
	}
	// 安全顺序：新容器先以临时名创建成功，再停止旧容器
	createIdx := f.callIndex("POST /containers/create")
	stopIdx := f.callIndex("POST /containers/oldid/stop")
	if createIdx < 0 || stopIdx < 0 || createIdx > stopIdx {
		t.Fatalf("应先创建新容器再停止旧容器: create=%d stop=%d", createIdx, stopIdx)
	}
	logData, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logData), "面板更新完成") {
		t.Fatalf("更新日志缺失完成记录: %s", string(logData))
	}
}

func TestRunDockerRunUpdateRollbackOnStartFailure(t *testing.T) {
	f := &fakeDockerEngine{oldRunning: true, failStart: true}
	startFakeDockerEngine(t, f)
	logPath := filepath.Join(t.TempDir(), "update.log")
	lg := newUpdateLogger(logPath)
	code := runDockerRunUpdate(newTestDockerRunConfig(logPath), lg)
	lg.Close()
	if code == 0 {
		t.Fatalf("启动新容器失败时应返回非零退出码")
	}
	f.mu.Lock()
	oldName := f.oldName
	newRemoved := f.newRemoved
	oldRemoved := f.oldRemoved
	oldRunning := f.oldRunning
	f.mu.Unlock()
	if !newRemoved {
		t.Fatalf("回滚时应移除未成功的新容器")
	}
	if oldRemoved {
		t.Fatalf("回滚时不应删除旧容器")
	}
	if oldName != "graw-panel" {
		t.Fatalf("旧容器应恢复原名，实际 %q", oldName)
	}
	if !oldRunning {
		t.Fatalf("旧容器应被重新启动")
	}
	logData, _ := os.ReadFile(logPath)
	if !strings.Contains(string(logData), "回滚成功") {
		t.Fatalf("更新日志缺失回滚记录: %s", string(logData))
	}
}
