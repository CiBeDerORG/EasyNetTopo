package hosts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/CiBeDerORG/EasyNetTopo/internal/packagebuilder"
	"github.com/CiBeDerORG/EasyNetTopo/internal/storage"
	"gopkg.in/yaml.v3"
)

// TestRealAgentPortConfigInterop 使用固定 Deploy 源中的真实 DSH 安装包、真实配对 Agent 和 Docker。
// 只在专用 CI 中启用；不会触碰日常开发主机上的应用。
func TestRealAgentPortConfigInterop(t *testing.T) {
	deploy := os.Getenv("EASYNETTOPO_TEST_DEPLOY_ROOT")
	binary := os.Getenv("EASYNETTOPO_TEST_AGENT_BINARY")
	revision := os.Getenv("EASYNETTOPO_TEST_DEPLOY_REVISION")
	if deploy == "" || binary == "" || revision == "" {
		t.Skip("仅在隔离 Docker 跨仓库验收中执行")
	}
	if os.Geteuid() != 0 {
		t.Fatal("真实 Linux Agent 安装测试需要隔离 CI root")
	}
	const app = "deepseek-harness"
	const source = "11111111-1111-4111-8111-111111111111"
	const key = "EASY_DOCKER_EXTRA_PORTS"
	if exec.Command("docker", "container", "inspect", app).Run() == nil {
		t.Fatal("测试环境已有同名容器，拒绝覆盖")
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", app).Run() })

	dataDir := filepath.Join(t.TempDir(), "agent-state")
	softwareRoot := filepath.Join(t.TempDir(), "software")
	for _, dir := range []string{dataDir, softwareRoot} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "EASYHOSTAGENT_DATA_DIR="+dataDir,
		"EASYHOSTAGENT_SOFTWARE_ROOT="+softwareRoot,
		"EASYHOSTAGENT_LISTEN_ADDRESS="+endpoint)
	cli := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Agent CLI 失败：%v（输出省略）", err)
		}
		return string(out)
	}
	identity := cli("-identity")
	agentID := mustCLIValue(t, identity, "Agent ID", realAgentIDLine)
	pin := mustCLIValue(t, identity, "TLS SPKI", realSPKILine)
	cmd := exec.Command(binary)
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	client, err := NewClient(endpoint, agentID, pin)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	ready, stopReady := context.WithTimeout(ctx, 20*time.Second)
	for {
		_, err = client.Identity(ready)
		if err == nil {
			break
		}
		if ready.Err() != nil {
			stopReady()
			t.Fatal("Agent 未就绪", err)
		}
		time.Sleep(150 * time.Millisecond)
	}
	stopReady()
	db, err := storage.Open(filepath.Join(t.TempDir(), "controller", "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc, err := NewService(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	host, err := svc.Register(ctx, "DSH port integration", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	code := mustCLIValue(t, cli("-pairing-code"), "pairing code", realCodeLine)
	if _, err := svc.Pair(ctx, host.ID, agentID, pin, code); err != nil {
		t.Fatal("配对失败", err)
	}
	// 控制端的包生成器使用真实源声明及所有固定文件。
	rawManifest, err := os.ReadFile(filepath.Join(deploy, app, "app.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Package struct {
			Files []struct{ Source, Destination, Mode string }
		}
	}
	if err := yaml.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatal(err)
	}
	var files []packagebuilder.Resource
	for _, f := range manifest.Package.Files {
		raw, err := os.ReadFile(filepath.Join(deploy, f.Source))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, packagebuilder.Resource{Source: f.Source, Destination: f.Destination, Mode: f.Mode, Content: raw})
	}
	sum := sha256.Sum256(rawManifest)
	pkg, err := packagebuilder.Build(packagebuilder.Identity{SourceID: source, ApplicationID: app,
		GitRevision: revision, ManifestSHA256: hex.EncodeToString(sum[:])}, rawManifest, files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CacheBundle(ctx, host.ID, pkg.SHA256, pkg.ZIP); err != nil {
		t.Fatal(err)
	}
	ref := map[string]string{"source_id": source, "app_id": app}
	action := func(name string, body any) json.RawMessage {
		t.Helper()
		raw, err := svc.AppAction(ctx, host.ID, name, body)
		if err != nil {
			t.Fatalf("操作 %s 失败：%v", name, err)
		}
		return raw
	}
	wait := func(name string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Minute)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			var result struct {
				Apps []struct {
					Action, Result, State, Message string
					PortConfigAvailable            bool `json:"port_config_available"`
				}
			}
			if err := json.Unmarshal(action("status", map[string]any{"apps": []map[string]string{ref}}), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Apps) == 1 && result.Apps[0].Action == name {
				row := result.Apps[0]
				if row.Result == "failed" || row.Result == "unknown" {
					t.Fatalf("%s 失败：%s", name, row.Message)
				}
				if row.Result == "succeeded" {
					if name != "uninstall" && (row.State != "running" || !row.PortConfigAvailable) {
						t.Fatalf("端口能力或容器状态异常：%+v", row)
					}
					return
				}
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("%s 未在测试期限完成", name)
	}
	action("install", map[string]any{"source_id": source, "app_id": app, "bundle_sha256": pkg.SHA256,
		"config": map[string]string{"DSH_BIND_IP": "127.0.0.1", "DSH_PORT": "3080", key: "18000-18002"}})
	wait("install")
	type configResponse struct {
		Revision string
		Config   []struct{ Key, Type, Default string }
	}
	query := func(want string) configResponse {
		t.Helper()
		var got configResponse
		if err := json.Unmarshal(action("port_config", ref), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Revision) != 64 || len(got.Config) != 1 || got.Config[0].Key != key ||
			got.Config[0].Type != "port_ranges" || got.Config[0].Default != want {
			t.Fatal("实际端口配置未正确回读")
		}
		return got
	}
	inspect := func(format string) string {
		t.Helper()
		out, err := exec.Command("docker", "inspect", "-f", format, app).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	assertPorts := func(want ...int) {
		t.Helper()
		var ports map[string][]struct{ HostIP, HostPort string }
		if err := json.Unmarshal([]byte(inspect("{{json .NetworkSettings.Ports}}")), &ports); err != nil {
			t.Fatal(err)
		}
		expected := map[string]bool{}
		for _, p := range want {
			expected[strconv.Itoa(p)+"/tcp"] = true
		}
		for p, bindings := range ports {
			for _, binding := range bindings {
				if !expected[p] || binding.HostIP != "127.0.0.1" || binding.HostPort+"/tcp" != p {
					t.Fatalf("异常端口映射 %s", p)
				}
				delete(expected, p)
			}
		}
		if len(expected) != 0 {
			t.Fatal("缺少实际 Docker 映射", expected)
		}
	}
	assertPorts(3080, 18000, 18001, 18002)
	image := inspect("{{.Image}}")
	type authInstallResult struct {
		Auth struct {
			Provider   string `json:"provider"`
			State      string `json:"state"`
			SetupToken string `json:"setup_token"`
		} `json:"auth"`
	}
	readAuth := func() authInstallResult {
		t.Helper()
		var result authInstallResult
		if err := json.Unmarshal(action("install_result", ref), &result); err != nil {
			t.Fatal(err)
		}
		if result.Auth.Provider != "dsh-webui-auth" {
			t.Fatal("DSH 认证提供方无效")
		}
		return result
	}
	initialAuth := readAuth()
	if initialAuth.Auth.State != "pending_setup" || initialAuth.Auth.SetupToken == "" {
		t.Fatal("DSH 首次安装未返回 Setup Token")
	}
	const authURL = "http://127.0.0.1:3080"
	const authUsername = "ciadmin"
	const authPassword = "Ci-Dsh-Only-2026!"
	newAuthClient := func() *http.Client {
		t.Helper()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Client{Jar: jar, Timeout: 15 * time.Second}
	}
	postAuth := func(client *http.Client, path string, payload any) (int, struct {
		OK       bool   `json:"ok"`
		Error    string `json:"error"`
		Redirect string `json:"redirect"`
	}) {
		t.Helper()
		var result struct {
			OK       bool   `json:"ok"`
			Error    string `json:"error"`
			Redirect string `json:"redirect"`
		}
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, authURL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", authURL)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("DSH 认证请求失败：%v", err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatalf("DSH 认证响应无效（HTTP %d）", resp.StatusCode)
		}
		return resp.StatusCode, result
	}
	authStatus := func(client *http.Client) struct {
		Enabled           bool   `json:"enabled"`
		Carrier           string `json:"carrier"`
		SessionsPersisted bool   `json:"sessionsPersisted"`
		Gate              struct {
			OK bool `json:"ok"`
		} `json:"gate"`
	} {
		t.Helper()
		var result struct {
			Enabled           bool   `json:"enabled"`
			Carrier           string `json:"carrier"`
			SessionsPersisted bool   `json:"sessionsPersisted"`
			Gate              struct {
				OK bool `json:"ok"`
			} `json:"gate"`
		}
		resp, err := client.Get(authURL + "/dsh-webui-auth/status")
		if err != nil {
			t.Fatalf("读取 DSH 认证状态失败：%v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("读取 DSH 认证状态失败：HTTP %d", resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			t.Fatal("DSH 认证状态响应无效")
		}
		return result
	}
	original := query("18000-18002")
	payload := func(rev, value string) map[string]any {
		return map[string]any{"source_id": source, "app_id": app, "revision": rev, "config": map[string]string{key: value}}
	}
	// 真实普通进程监听，确保错误发生在容器和配置变更之前。
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	busyPort := strconv.Itoa(busy.Addr().(*net.TCPAddr).Port)
	_, err = svc.AppAction(ctx, host.ID, "configure_ports", payload(original.Revision, busyPort))
	_ = busy.Close()
	var failure *AppError
	if !errors.As(err, &failure) || failure.Status != 422 {
		t.Fatal("已占用宿主端口未被拒绝")
	}
	if query("18000-18002").Revision != original.Revision {
		t.Fatal("预检失败不应修改配置")
	}
	if auth := readAuth(); auth.Auth.State != "pending_setup" || auth.Auth.SetupToken != initialAuth.Auth.SetupToken {
		t.Fatal("端口预检失败不应重建容器或轮换 Setup Token")
	}
	action("configure_ports", payload(original.Revision, "18010-18012"))
	wait("configure_ports")
	current := query("18010-18012")
	assertPorts(3080, 18010, 18011, 18012)
	if current.Revision == original.Revision {
		t.Fatal("端口编辑后未刷新配置修订号")
	}
	if inspect("{{.Image}}") != image {
		t.Fatal("端口编辑不应改变容器镜像")
	}
	// 插件每次进程启动都会为 pending_setup 生成新令牌；容器重建后
	// 控制端必须重新读取本次启动的令牌，不能要求旧令牌保持不变。
	restartedAuth := readAuth()
	if restartedAuth.Auth.State != "pending_setup" || restartedAuth.Auth.SetupToken == "" ||
		restartedAuth.Auth.SetupToken == initialAuth.Auth.SetupToken {
		t.Fatal("未创建管理员时，容器重建后应返回新的 Setup Token")
	}
	setupClient := newAuthClient()
	status, setupResult := postAuth(setupClient, "/dsh-webui-auth/setup", map[string]string{
		"token": restartedAuth.Auth.SetupToken, "username": authUsername, "password": authPassword,
	})
	if status != http.StatusOK || !setupResult.OK {
		t.Fatalf("使用重建后返回的 Setup Token 创建管理员失败（HTTP %d，错误码 %s）", status, setupResult.Error)
	}
	if auth := authStatus(setupClient); !auth.Enabled || auth.Carrier != "session" || !auth.SessionsPersisted || !auth.Gate.OK {
		t.Fatal("首次创建管理员后认证会话或持久化状态异常")
	}
	_, err = svc.AppAction(ctx, host.ID, "configure_ports", payload(original.Revision, "18020"))
	failure = nil
	if !errors.As(err, &failure) || failure.Status != 409 {
		t.Fatal("旧配置修订号未被拒绝")
	}
	action("configure_ports", payload(current.Revision, ""))
	wait("configure_ports")
	query("")
	assertPorts(3080)
	if inspect("{{.Image}}") != image {
		t.Fatal("清空额外端口后未保留原镜像")
	}
	// 管理员创建后重建容器应继续使用原凭据，不再产生/返回 Setup Token。
	configuredAuth := readAuth()
	if configuredAuth.Auth.State != "initialized" || configuredAuth.Auth.SetupToken != "" {
		t.Fatal("管理员凭据未跨容器重建保留，或错误地重新进入首次设置状态")
	}
	// 插件会话也保存在持久化数据目录中；原浏览器会话应能跨重建恢复。
	if auth := authStatus(setupClient); !auth.Enabled || auth.Carrier != "session" || !auth.SessionsPersisted || !auth.Gate.OK {
		t.Fatal("容器重建后原认证会话未能恢复")
	}
	// 再用全新 Cookie Jar 登录，独立验证管理员账号和密码确实持久化。
	loginClient := newAuthClient()
	status, loginResult := postAuth(loginClient, "/dsh-webui-auth/login", map[string]string{
		"username": authUsername, "password": authPassword,
	})
	if status != http.StatusOK || !loginResult.OK {
		t.Fatalf("容器重建后管理员账号无法登录（HTTP %d，错误码 %s）", status, loginResult.Error)
	}
	if auth := authStatus(loginClient); !auth.Enabled || auth.Carrier != "session" || !auth.SessionsPersisted || !auth.Gate.OK {
		t.Fatal("容器重建后管理员登录会话无效")
	}
	action("uninstall", ref)
	wait("uninstall")
}
