package graw

// 独立更新容器内的执行逻辑（graw-go self-update-helper <config.json>）。
//
// helper 容器由面板通过 `docker run -d --rm --entrypoint <graw-go>` 启动，
// 挂载 docker.sock + 面板 data 目录（+ compose 目录），因此在面板容器被
// stop / 重建时本进程不受影响，能完整写回 update.log 并完成更新。
//
// 两种模式：
//   - compose：执行 `docker compose -p <项目> --project-directory <目录> -f ... pull/up -d`，
//     目录按宿主机相同绝对路径挂载，相对路径解析与宿主机一致；
//   - docker-run：通过 Docker Engine API（unix socket / tcp）拉镜像、创建新容器
//     （先以临时名创建校验配置）→ 停旧容器 → 改名切换 → 启动并等待稳定 →
//     删除旧容器；任一步失败自动回滚到旧容器。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// updateHelperConfig 是面板写入 data/update-helper.json 交给 helper 的配置。
// 注意：docker-run 模式下的 Create 含原容器环境变量（可能包含密钥），
// 文件以 0600 落在 0700 的 data 目录，helper 读取后立即删除。
type updateHelperConfig struct {
	Mode      string                 `json:"mode"`
	LogPath   string                 `json:"log_path"`
	Compose   *composeHelperConfig   `json:"compose,omitempty"`
	DockerRun *dockerRunHelperConfig `json:"docker_run,omitempty"`
}

type composeHelperConfig struct {
	WorkDir      string   `json:"work_dir"`
	Project      string   `json:"project,omitempty"`
	ConfigFiles  []string `json:"config_files,omitempty"`
	OverrideFile string   `json:"override_file,omitempty"`
}

type dockerRunHelperConfig struct {
	ContainerID string         `json:"container_id"`
	Name        string         `json:"name"`
	BackupName  string         `json:"backup_name"`
	TempName    string         `json:"temp_name"`
	TargetImage string         `json:"target_image"`
	PullRepo    string         `json:"pull_repo"`
	PullTag     string         `json:"pull_tag"`
	Create      map[string]any `json:"create"`
}

// RunUpdateHelperCLI 在 main() 最早期调用：命中 self-update-helper 子命令时
// 直接执行 helper 流程并返回退出码，不启动面板 HTTP 服务与后台协程。
func RunUpdateHelperCLI(args []string) (handled bool, code int) {
	if len(args) == 0 || args[0] != "self-update-helper" {
		return false, 0
	}
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "用法: graw-go self-update-helper <config.json>")
		return true, 2
	}
	return true, runUpdateHelper(args[1])
}

// --- 日志 ---

type updateLogger struct {
	mu sync.Mutex
	f  *os.File
}

func newUpdateLogger(path string) *updateLogger {
	lg := &updateLogger{}
	path = strings.TrimSpace(path)
	if path == "" {
		return lg
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		lg.f = f
	}
	return lg
}

func (l *updateLogger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}

func (l *updateLogger) logf(format string, args ...any) {
	line := fmt.Sprintf("[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
	l.mu.Lock()
	if l.f != nil {
		_, _ = l.f.WriteString(line)
		_ = l.f.Sync()
	}
	l.mu.Unlock()
	fmt.Print(line)
}

// writeRaw 把命令输出逐行写入日志（每行补时间戳），过多时只保留最后 200 行。
func (l *updateLogger) writeRaw(raw string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.TrimRight(raw, "\n")
	if strings.TrimSpace(raw) == "" {
		return
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > 200 {
		l.logf("（输出过长，仅保留最后 200 行，共 %d 行）", len(lines))
		lines = lines[len(lines)-200:]
	}
	for _, line := range lines {
		l.logf("%s", strings.TrimRight(line, "\r"))
	}
}

// --- helper 入口 ---

func runUpdateHelper(cfgPath string) (code int) {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取更新配置失败: %v\n", err)
		return 2
	}
	// 立即删除含敏感环境变量的配置文件，避免面板重建后长期滞留
	_ = os.Remove(cfgPath)
	var cfg updateHelperConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fmt.Fprintf(os.Stderr, "解析更新配置失败: %v\n", err)
		return 2
	}
	lg := newUpdateLogger(cfg.LogPath)
	defer lg.Close()
	defer func() {
		if r := recover(); r != nil {
			lg.logf("更新进程异常退出: %v", r)
			code = 2
		}
	}()
	switch cfg.Mode {
	case "compose":
		return runComposeUpdate(&cfg, lg)
	case "docker-run":
		return runDockerRunUpdate(&cfg, lg)
	default:
		lg.logf("未知更新模式: %s", cfg.Mode)
		return 2
	}
}

// --- compose 模式 ---

// resolveComposeCommand 优先 docker compose（v2 插件），不可用时回退 docker-compose。
func resolveComposeCommand() (string, []string) {
	if _, err := exec.LookPath("docker"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ok := exec.CommandContext(ctx, "docker", "compose", "version").Run() == nil
		cancel()
		if ok {
			return "docker", []string{"compose"}
		}
	}
	if p, err := exec.LookPath("docker-compose"); err == nil {
		return p, nil
	}
	return "docker", []string{"compose"}
}

func commandExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 127
}

var (
	composeBaseFileNames     = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}
	composeOverrideFileNames = []string{"compose.override.yaml", "compose.override.yml", "docker-compose.override.yaml", "docker-compose.override.yml"}
)

// discoverComposeFiles 在 WorkDir 中按 Docker Compose 默认文件优先级查找基础 compose
// 文件及可选 override 文件，用于 GRAW_COMPOSE_DIR / 容器缺少 config_files label 的场景。
func discoverComposeFiles(workDir string) []string {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return nil
	}
	var files []string
	for _, name := range composeBaseFileNames {
		p := filepath.Join(workDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			files = append(files, p)
			break
		}
	}
	if len(files) == 0 {
		return nil
	}
	for _, name := range composeOverrideFileNames {
		p := filepath.Join(workDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			files = append(files, p)
			break
		}
	}
	return files
}

func runComposeUpdate(cfg *updateHelperConfig, lg *updateLogger) int {
	pc := cfg.Compose
	if pc == nil || (pc.WorkDir == "" && len(pc.ConfigFiles) == 0) {
		lg.logf("compose 更新配置不完整")
		return 2
	}
	files := append([]string{}, pc.ConfigFiles...)
	if len(files) == 0 && strings.TrimSpace(pc.WorkDir) != "" {
		files = discoverComposeFiles(pc.WorkDir)
	}
	if len(files) == 0 {
		lg.logf("未找到基础 compose 配置文件（目录：%s），无法执行更新", pc.WorkDir)
		return 2
	}
	bin, prefix := resolveComposeCommand()
	baseArgs := append([]string{}, prefix...)
	if pc.Project != "" {
		baseArgs = append(baseArgs, "-p", pc.Project)
	}
	if pc.WorkDir != "" {
		baseArgs = append(baseArgs, "--project-directory", pc.WorkDir)
	}
	for _, f := range files {
		baseArgs = append(baseArgs, "-f", f)
	}
	if override := strings.TrimSpace(pc.OverrideFile); override != "" {
		baseArgs = append(baseArgs, "-f", override)
	}
	runStep := func(label string, extra ...string) int {
		args := append(append([]string{}, baseArgs...), extra...)
		lg.logf("--- %s ---", label)
		lg.logf("执行: %s %s", bin, strings.Join(args, " "))
		ctx, cancel := context.WithTimeout(context.Background(), 900*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		if pc.WorkDir != "" {
			cmd.Dir = pc.WorkDir
		}
		cmd.Env = os.Environ()
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		err := cmd.Run()
		if buf.Len() > 0 {
			lg.writeRaw(buf.String())
		}
		if ctx.Err() == context.DeadlineExceeded {
			lg.logf("%s超时（900 秒）", label)
			return 124
		}
		if err != nil {
			code := commandExitCode(err)
			lg.logf("%s失败（退出码 %d）", label, code)
			return code
		}
		return 0
	}
	if code := runStep("拉取镜像", "pull"); code != 0 {
		return code
	}
	if code := runStep("重建容器", "up", "-d", "--remove-orphans"); code != 0 {
		return code
	}
	lg.logf("更新完成，面板容器已重建，新版本即将生效")
	return 0
}

// --- Docker Engine API 客户端（docker-run 模式） ---

type dockerEngineClient struct {
	baseURL string
	client  *http.Client
}

func newDockerEngineClient() (*dockerEngineClient, error) {
	host := strings.TrimSpace(os.Getenv("DOCKER_HOST"))
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	if strings.HasPrefix(host, "unix://") {
		sock := strings.TrimPrefix(host, "unix://")
		if sock == "" {
			return nil, fmt.Errorf("DOCKER_HOST 缺少 socket 路径")
		}
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}
		return &dockerEngineClient{baseURL: "http://docker", client: &http.Client{Transport: tr}}, nil
	}
	if strings.HasPrefix(host, "tcp://") {
		host = "http://" + strings.TrimPrefix(host, "tcp://")
	}
	if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
		return nil, fmt.Errorf("不支持的 DOCKER_HOST: %s", host)
	}
	return &dockerEngineClient{baseURL: strings.TrimRight(host, "/"), client: &http.Client{}}, nil
}

func dockerAPIError(status int, data []byte) error {
	var payload struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &payload) == nil && payload.Message != "" {
		return fmt.Errorf("HTTP %d: %s", status, payload.Message)
	}
	msg := strings.TrimSpace(string(data))
	if len(msg) > 300 {
		msg = msg[:300]
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return fmt.Errorf("HTTP %d: %s", status, msg)
}

func (c *dockerEngineClient) request(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

// pullImage 拉取镜像；Docker 可能以 HTTP 200 返回流式进度并在其中携带 error 字段。
func (c *dockerEngineClient) pullImage(repo, tag string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 1800*time.Second)
	defer cancel()
	q := url.Values{}
	q.Set("fromImage", repo)
	q.Set("tag", tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return dockerAPIError(resp.StatusCode, data)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var ev struct {
			Error       string `json:"error"`
			ErrorDetail *struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("读取拉取进度失败: %w", err)
		}
		if ev.Error != "" {
			return fmt.Errorf("%s", ev.Error)
		}
		if ev.ErrorDetail != nil && ev.ErrorDetail.Message != "" {
			return fmt.Errorf("%s", ev.ErrorDetail.Message)
		}
	}
	return nil
}

type dockerContainerState struct {
	Running    bool
	Restarting bool
	Status     string
}

func (c *dockerEngineClient) containerState(id string) (dockerContainerState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	status, data, err := c.request(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil)
	if err != nil {
		return dockerContainerState{}, err
	}
	if status != http.StatusOK {
		return dockerContainerState{}, dockerAPIError(status, data)
	}
	var raw struct {
		State struct {
			Running    bool   `json:"Running"`
			Restarting bool   `json:"Restarting"`
			Status     string `json:"Status"`
		} `json:"State"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return dockerContainerState{}, err
	}
	return dockerContainerState{
		Running:    raw.State.Running,
		Restarting: raw.State.Restarting,
		Status:     raw.State.Status,
	}, nil
}

func (c *dockerEngineClient) createContainer(name string, body map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	status, data, err := c.request(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), body)
	if err != nil {
		return "", err
	}
	if status != http.StatusCreated {
		return "", dockerAPIError(status, data)
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(data, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("创建容器响应缺少 Id")
	}
	return out.ID, nil
}

func (c *dockerEngineClient) renameContainer(id, newName string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	status, data, err := c.request(ctx, http.MethodPost,
		"/containers/"+url.PathEscape(id)+"/rename?name="+url.QueryEscape(newName), nil)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusOK {
		return dockerAPIError(status, data)
	}
	return nil
}

func (c *dockerEngineClient) startContainer(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	status, data, err := c.request(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusOK || status == http.StatusNotModified {
		return nil
	}
	return dockerAPIError(status, data)
}

func (c *dockerEngineClient) stopContainer(id string, timeoutSeconds int) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSeconds+30)*time.Second)
	defer cancel()
	path := "/containers/" + url.PathEscape(id) + "/stop?t=" + fmt.Sprintf("%d", timeoutSeconds)
	status, data, err := c.request(ctx, http.MethodPost, path, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusOK || status == http.StatusNotModified {
		return nil
	}
	return dockerAPIError(status, data)
}

func (c *dockerEngineClient) removeContainer(id string, force bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	path := "/containers/" + url.PathEscape(id)
	if force {
		path += "?force=true"
	}
	status, data, err := c.request(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusOK || status == http.StatusNotFound {
		return nil
	}
	return dockerAPIError(status, data)
}

// --- docker-run 重建流程 ---

func shortContainerID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func waitContainerStable(eng *dockerEngineClient, id string, timeout time.Duration) (bool, string) {
	deadline := time.Now().Add(timeout)
	var last string
	streak := 0
	for {
		remain := time.Until(deadline)
		if remain <= 0 {
			return false, last
		}
		wait := 2 * time.Second
		if remain < wait {
			wait = remain
		}
		time.Sleep(wait)
		st, err := eng.containerState(id)
		if err != nil {
			streak = 0
			last = err.Error()
			continue
		}
		if st.Running && !st.Restarting {
			// 连续两次观测到稳定运行才算成功，避免「刚启动就崩溃」被误判
			streak++
			if streak >= 2 {
				return true, ""
			}
			continue
		}
		streak = 0
		last = "容器未处于运行状态（status=" + st.Status + "）"
	}
}

func runDockerRunUpdate(cfg *updateHelperConfig, lg *updateLogger) int {
	dr := cfg.DockerRun
	if dr == nil {
		lg.logf("docker-run 更新配置不完整")
		return 2
	}
	eng, err := newDockerEngineClient()
	if err != nil {
		lg.logf("初始化 Docker 客户端失败: %v", err)
		return 1
	}
	lg.logf("开始一键更新（docker run 重建，目标镜像 %s）", dr.TargetImage)
	lg.logf("--- 拉取镜像 %s ---", dr.TargetImage)
	if err := eng.pullImage(dr.PullRepo, dr.PullTag); err != nil {
		lg.logf("镜像拉取失败: %v", err)
		return 1
	}
	lg.logf("镜像拉取完成")
	if _, err := eng.containerState(dr.ContainerID); err != nil {
		lg.logf("找不到面板旧容器: %v", err)
		return 1
	}
	// 短暂等待，确保触发更新的 HTTP 响应已返回浏览器
	time.Sleep(time.Second)

	lg.logf("--- 创建新容器（临时名 %s）---", dr.TempName)
	newID, err := eng.createContainer(dr.TempName, dr.Create)
	if err != nil {
		lg.logf("创建新容器失败: %v", err)
		return 2
	}
	lg.logf("新容器已创建: %s", shortContainerID(newID))

	oldStopped := false
	oldRenamed := false
	rollback := func(reason string) int {
		lg.logf("面板更新失败，开始回滚: %s", reason)
		if err := eng.removeContainer(newID, true); err != nil {
			lg.logf("移除未成功的新容器失败（可手动清理）: %v", err)
		} else {
			lg.logf("已移除未成功启动的新容器")
		}
		if oldRenamed {
			if err := eng.renameContainer(dr.ContainerID, dr.Name); err != nil {
				lg.logf("回滚失败：无法把旧容器改回原名 %s（当前备份名 %s）: %v", dr.Name, dr.BackupName, err)
				return 2
			}
			lg.logf("旧面板容器已恢复原名")
		}
		if oldStopped {
			if err := eng.startContainer(dr.ContainerID); err != nil {
				lg.logf("回滚失败：无法重新启动旧容器 %s: %v", dr.Name, err)
				return 2
			}
			lg.logf("旧面板容器已重新启动（回滚成功）")
		} else {
			lg.logf("旧面板容器保持原状态（回滚成功）")
		}
		return 2
	}

	lg.logf("--- 停止旧容器（面板将短暂离线）---")
	if err := eng.stopContainer(dr.ContainerID, 15); err != nil {
		if st, stErr := eng.containerState(dr.ContainerID); stErr == nil && !st.Running {
			oldStopped = true
		} else {
			return rollback(fmt.Sprintf("停止旧容器失败: %v", err))
		}
	} else {
		oldStopped = true
	}

	lg.logf("--- 重命名旧容器并启用新容器 ---")
	if err := eng.renameContainer(dr.ContainerID, dr.BackupName); err != nil {
		return rollback("旧容器改名失败: " + err.Error())
	}
	oldRenamed = true
	if err := eng.renameContainer(newID, dr.Name); err != nil {
		return rollback("新容器改名失败: " + err.Error())
	}
	if err := eng.startContainer(newID); err != nil {
		return rollback("启动新容器失败: " + err.Error())
	}
	lg.logf("新容器已启动，等待其稳定运行...")
	if ok, detail := waitContainerStable(eng, newID, 60*time.Second); !ok {
		if detail == "" {
			detail = "新面板容器未能稳定运行"
		}
		return rollback(detail)
	}
	lg.logf("新面板容器运行稳定，移除旧容器")
	if err := eng.removeContainer(dr.ContainerID, true); err != nil {
		lg.logf("移除旧容器失败（可手动清理备份容器 %s）: %v", dr.BackupName, err)
	} else {
		lg.logf("旧容器已移除")
	}
	lg.logf("面板更新完成，新版本已生效")
	return 0
}
