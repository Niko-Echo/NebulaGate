package main

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed bridge/*.py
var bridgeFiles embed.FS

var provisionMu sync.Mutex

func bridgeRuntimeOK(path string) bool {
	if !filepath.IsAbs(path) || strings.Contains(strings.ToLower(path), `\microsoft\windowsapps\`) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-I", "-S", "-B", "-c",
		`import sys,ctypes,ssl,msvcrt,sqlite3,http.server;sys.exit(sys.version_info[:2] != (3,12) or sys.maxsize < 2**32)`)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	return cmd.Run() == nil
}

const gatewayPort = "47834"

const legacyStrata = `E:\Strata`

func existingDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

type backend struct {
	home, script, python, control, basaltPython, share string
	operation                                          *modelOperation
}

func detectBackend(home, local, exeDir string) backend {
	return detectBackendPaths(home, local, exeDir, legacyStrata)
}

func detectBackendPaths(home, local, exeDir, legacy string) backend {
	pack := filepath.Join(local, "Programs", "StrataBasaltLauncher")
	b := backend{home: home, script: filepath.Join(home, "backend", "launcher.py"),
		share: filepath.Join(exeDir, "preview-share.exe")}
	for _, root := range []string{os.Getenv("NATIVE_PREVIEW_STRATA_CONTROL"), filepath.Join(exeDir, "control"),
		filepath.Join(legacy, "control"), filepath.Join(pack, "control")} {
		if root != "" && filepath.IsAbs(root) && regular(filepath.Join(root, "serve", "server.py")) {
			b.control = root
			break
		}
	}
	portable := filepath.Join(exeDir, "python", "python.exe")
	paths := []string{portable, filepath.Join(b.control, "python", "python.exe"),
		filepath.Join(pack, "python", "python.exe"), filepath.Join(local, "Programs", "Python", "Python312", "python.exe")}
	if override := os.Getenv("NATIVE_PREVIEW_PYTHON"); override != "" {
		paths = []string{override}
	}
	for _, path := range paths {
		if filepath.IsAbs(path) && regular(path) {
			b.python = path
			break
		}
	}
	if b.python == "" && os.Getenv("NATIVE_PREVIEW_PYTHON") == "" {
		if path, err := exec.LookPath("python.exe"); err == nil && filepath.IsAbs(path) {
			b.python = path
		}
	}
	for _, path := range []string{os.Getenv("NATIVE_PREVIEW_BASALT_PYTHON"), portable, filepath.Join(pack, "python", "python.exe"),
		filepath.Join(legacy, "Modles", "basalt-v0.7.0-windows-x64", ".venv", "Scripts", "python.exe"), b.python} {
		if filepath.IsAbs(path) && regular(path) {
			b.basaltPython = path
			break
		}
	}
	return b
}

func (b backend) stateDir() string {
	return filepath.Join(filepath.Dir(b.script), ".state")
}

// A locally supplied dependency bundle is scoped to the exact engine binding.
func (b backend) bundledRuntime(engine, version string) (python, control string) {
	if !validBinding(engine, version) {
		return "", ""
	}
	root := filepath.Join(b.home, "runtimes", engine, version)
	if engine == "strata" {
		control = filepath.Join(root, "control")
		if !regular(filepath.Join(control, "serve", "server.py")) {
			return "", ""
		}
		root = control
	}
	python = filepath.Join(root, "python", "python.exe")
	if !regular(python) {
		return "", ""
	}
	return python, control
}

// Status and stop use only the bridge's standard-library commands. They can use
// an available interpreter even after reopening the UI with a detached model.
func (b backend) activeBridge() backend {
	if b.python == "" {
		for _, engine := range []string{"strata", "basalt"} {
			entries, _ := os.ReadDir(filepath.Join(b.home, "runtimes", engine))
			for _, entry := range entries {
				if python, _ := b.bundledRuntime(engine, entry.Name()); entry.IsDir() && python != "" {
					b.python = python
					return b
				}
			}
		}
	}
	return b
}

func (b backend) modelRuntime(engine installation) backend {
	python, control := b.bundledRuntime(engine.Engine, engine.Version)
	if python != "" {
		b.python = python
	}
	if engine.Engine == "strata" {
		if control != "" {
			b.control = control
		}
		return b
	}
	if override := os.Getenv("NATIVE_PREVIEW_BASALT_PYTHON"); filepath.IsAbs(override) && regular(override) {
		b.basaltPython = override
	} else if python != "" {
		b.basaltPython = python
	} else if venv := filepath.Join(engine.Root, ".venv", "Scripts", "python.exe"); regular(venv) {
		b.basaltPython = venv
	}
	return b
}

func knownRoots(local, exeDir string) []engineRoot {
	pack := filepath.Join(local, "Programs", "StrataBasaltLauncher")
	work := filepath.Clean(filepath.Join(exeDir, "..", ".."))
	roots := []engineRoot{
		{filepath.Join(local, "Strata", "components", "shapes", "q4_lite", "engine"), "strata"},
		{filepath.Join(pack, "components", "shapes", "q4_lite", "engine"), "strata"},
		{filepath.Join(work, "strata-0177", "engine"), "strata"},
		{filepath.Join(pack, "basalt"), "basalt"},
		{filepath.Join(work, "basalt-071-test", "release"), "basalt"},
	}
	for _, engine := range []string{"strata", "basalt"} {
		for _, root := range filepath.SplitList(os.Getenv("NATIVE_PREVIEW_" + strings.ToUpper(engine) + "_ROOTS")) {
			if filepath.IsAbs(root) {
				roots = append(roots, engineRoot{root, engine})
			}
		}
		roots = append(roots, engineRoot{filepath.Join(exeDir, "engines", engine), engine},
			engineRoot{filepath.Join(local, "NebulaGate", "engines", engine), engine})
	}
	if legacy := filepath.Join(legacyStrata, "Modles"); existingDir(legacy) {
		roots = append(roots, engineRoot{legacy, "basalt"})
	}
	return roots
}

func (b backend) provision() error {
	provisionMu.Lock()
	defer provisionMu.Unlock()
	dir := filepath.Dir(b.script)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	files, err := bridgeFiles.ReadDir("bridge")
	if err != nil {
		return err
	}
	for _, item := range files {
		payload, err := bridgeFiles.ReadFile("bridge/" + item.Name())
		if err != nil {
			return err
		}
		path := filepath.Join(dir, item.Name())
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, payload) {
			continue
		}
		if err := atomicWrite(path, payload); err != nil {
			return err
		}
	}
	return nil
}

func (b backend) command(ctx context.Context, script string, args ...string) (*exec.Cmd, error) {
	if b.python == "" {
		return nil, fmt.Errorf("未找到模型或远程共享所需的 Python；请准备配套运行环境或设置 NATIVE_PREVIEW_PYTHON")
	}
	if err := b.provision(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, b.python, append([]string{"-E", "-s", "-X", "utf8", "-B", script}, args...)...)
	cmd.Dir = filepath.Dir(b.script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	userRoot := filepath.Join(b.home, "strata-user")
	nativeClient, _ := os.Executable()
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+userRoot, "STRATA_COMPONENTS_DIR="+filepath.Join(userRoot, "components"),
		"NATIVE_PREVIEW_BASALT_PYTHON=", "NATIVE_PREVIEW_RUN=", "NATIVE_PREVIEW_CACHE_CLIENT="+nativeClient)
	return cmd, nil
}

func runCommand(cmd *exec.Cmd) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return nil, errors.New(detail)
		}
	}
	return output, err
}

func (b backend) run(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd, err := b.command(ctx, b.script, args...)
	if err != nil {
		return nil, err
	}
	return runCommand(cmd)
}

func (b backend) modelAction(action string, item model, engine installation) (string, error) {
	var v settings
	if action != "replay" {
		p, e := loadProfile(b.stateDir(), item)
		if e != nil {
			return "", e
		}
		v = p.Applied
	}
	return b.modelActionWith(action, item, engine, v)
}

func (b backend) modelActionWith(action string, item model, engine installation, v settings) (string, error) {
	if item.Engine != engine.Engine || item.Version != engine.Version {
		return "", fmt.Errorf("模型与引擎版本不一致")
	}
	var executable string
	if action == "replay" {
		record, err := b.lastReady()
		if err != nil {
			return "", err
		}
		if record.model != item {
			return "", fmt.Errorf("上次就绪记录已更改，请重试")
		}
		executable = record.Executable
	} else {
		source, err := inspectSource(item.Source)
		if err != nil {
			return "", err
		}
		if source.Engine != item.Engine {
			return "", fmt.Errorf("模型配置的引擎已改变；请重新导入")
		}
	}
	if action != "check" {
		identify := identifyStrata
		if item.Engine == "basalt" {
			identify = identifyBasalt
		}
		if identify(engine.Root) != item.Version {
			return "", fmt.Errorf("组件已更改或不再匹配版本 %s；请重新扫描", item.Version)
		}
	}
	b = b.modelRuntime(engine)
	exe, root := filepath.Join(engine.Root, "bin", "basalt.exe"), engine.Root
	if engine.Engine == "strata" {
		if executable == "" {
			var config struct{ Exe string }
			if err := readJSON(item.Source, &config); err != nil {
				return "", err
			}
			name, err := strataExecutable(config.Exe)
			if err != nil {
				return "", err
			}
			executable = name
		}
		exe, root = filepath.Join(engine.Root, executable), b.control
		if root == "" {
			return "", fmt.Errorf("未找到 Strata Control（需要 serve/server.py）")
		}
	} else if action != "check" && b.basaltPython == "" {
		return "", fmt.Errorf("未找到 Basalt 运行环境；请准备该版本的便携依赖、.venv 或设置 NATIVE_PREVIEW_BASALT_PYTHON")
	}
	if !regular(exe) {
		return "", fmt.Errorf("引擎文件已移动，请重新扫描")
	}
	args := []string{action, item.Source, item.Engine, exe, root, item.Version}
	if v != nil {
		if !supportedText(item) || v.validate(false) != nil {
			return "", errors.New("当前绑定不支持这些高级参数")
		}
		raw, _ := json.Marshal(v)
		args = append(args, "--advanced", string(raw))
	}
	if (action == "start" || v != nil) && item.Engine == "strata" && item.Version == "0.1.74" {
		if c, e := readChoices(b.stateDir()); e == nil && c.WAI && c.Portable && c.Mode != soleMode {
			args = append(args, "--elastic")
		}
	}
	parent := context.Background()
	if b.operation != nil {
		parent = b.operation.ctx
	}
	ctx, cancel := context.WithTimeout(parent, 210*time.Second)
	defer cancel()
	cmd, err := b.command(ctx, filepath.Join(filepath.Dir(b.script), "preview_bridge.py"), args...)
	if err != nil {
		return "", err
	}
	if item.Engine == "basalt" {
		cmd.Env = append(cmd.Env, "NATIVE_PREVIEW_BASALT_PYTHON="+b.basaltPython)
	}
	if b.operation != nil && action != "check" {
		if b.operation.canceled.Load() {
			return "", context.Canceled
		}
		cmd.Env = append(cmd.Env, "NATIVE_PREVIEW_RUN="+b.operation.next)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	report, detail := splitAutoCacheReport(stderr.String())
	if err != nil && detail != "" {
		err = errors.New(detail)
	}
	return report, err
}

type serviceStatus struct {
	Phase, URL, Model string
	Run               string
}

type gatewayStatus struct {
	Gateway, Remote serviceStatus
}

type gatewayChild struct {
	local    *gatewayChild
	native   *nativeGateway
	cmd      *exec.Cmd
	input    io.WriteCloser
	done     chan struct{}
	mu       sync.Mutex
	waitErr  error
	loginURL string
}

var loginURL = regexp.MustCompile(`^https://login\.tailscale\.com/a/[A-Za-z0-9_-]+$`)
var bearerKey = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func (b backend) startGateway(port string, share bool) (*gatewayChild, error) {
	return b.startGatewayMode(port, share, false)
}
func (b backend) startGatewayMode(port string, share, reauth bool) (*gatewayChild, error) {
	status := b.bridgeGatewayStatus(port)
	switch status.Gateway.Phase {
	case "stopped":
	case "unavailable":
		return nil, fmt.Errorf("无法确认网关状态，请稍后重试")
	default:
		return nil, fmt.Errorf("该端口已有网关实例")
	}
	if !share {
		return b.startNativeGateway(port)
	}
	if !regular(b.share) {
		return nil, fmt.Errorf("未找到同目录的 preview-share.exe")
	}
	b = b.activeBridge()
	mode := "share-only"
	if reauth {
		mode = "share-reauth"
	}
	cmd, err := b.command(context.Background(), filepath.Join(filepath.Dir(b.script), "preview_bridge.py"), mode, port, b.share)
	if err != nil {
		return nil, errors.New("无法准备远程共享后台，请检查配套运行环境")
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, errors.New("无法建立远程共享控制通道")
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, errors.New("无法建立远程共享状态通道")
	}
	local, err := b.startNativeGateway(port)
	if err != nil {
		input.Close()
		output.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		local.stop()
		input.Close()
		output.Close()
		return nil, errors.New("无法启动远程共享后台")
	}
	child := &gatewayChild{cmd: cmd, input: input, local: local, done: make(chan struct{})}
	go func() {
		child.readPrivate(output)
		err := cmd.Wait()
		err = errors.Join(err, local.stop())
		child.mu.Lock()
		child.waitErr, child.loginURL = err, ""
		child.mu.Unlock()
		close(child.done)
	}()
	return child, nil
}

func (g *gatewayChild) readPrivate(out io.ReadCloser) {
	defer out.Close()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 4096)
	waiting := false
	for scanner.Scan() {
		var event map[string]string
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			break
		}
		phase, prompt := event["phase"], event["authorization"]
		g.mu.Lock()
		switch {
		case phase == "awaiting_authorization" && len(event) == 1:
			waiting = true
		case waiting && len(event) == 1 && len(prompt) <= 2048 && loginURL.MatchString(prompt):
			g.loginURL = prompt
		default:
			waiting, g.loginURL = false, ""
		}
		g.mu.Unlock()
	}
	g.mu.Lock()
	g.loginURL = ""
	g.mu.Unlock()
	io.Copy(io.Discard, out)
}

func (g *gatewayChild) authorization() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.loginURL
}

func (g *gatewayChild) stop() error {
	if g.native != nil {
		err := g.native.Close()
		<-g.done
		return errors.Join(err, g.waitErr)
	}
	g.input.Close()
	select {
	case <-g.done:
		return g.waitErr
	case <-time.After(12 * time.Second):
		if err := g.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		<-g.done
		return fmt.Errorf("后台网关未及时退出，已停止")
	}
}

func (b backend) modelStatus() (serviceStatus, error) {
	run, err := b.activeRun()
	if err != nil {
		return serviceStatus{}, err
	}
	if run == "" {
		return serviceStatus{Phase: "stopped"}, nil
	}
	var model serviceStatus
	if err := readJSON(filepath.Join(run, "status.json"), &model); err != nil {
		return serviceStatus{}, err
	}
	model.Run = filepath.Base(run)
	if model.Phase == "failed" || model.Phase == "stopped" {
		return model, nil
	}
	if !supervisorLive(run) {
		// The supervisor can publish its final record immediately before unlocking.
		if err := readJSON(filepath.Join(run, "status.json"), &model); err != nil {
			return serviceStatus{}, err
		}
		if model.Phase != "failed" && model.Phase != "stopped" {
			model.Phase = "failed"
		}
		return model, nil
	}
	out, err := b.activeBridge().run(8*time.Second, "status", "--json")
	if err != nil {
		if regular(filepath.Join(run, "stop")) {
			model.Phase = "stopping"
		} else if model.Phase == "ready" {
			model.Phase = "unhealthy"
		}
		return model, err
	}
	model = serviceStatus{}
	err = json.Unmarshal(out, &model)
	return model, err
}

func hasVersion(found []installation, r release) bool {
	return slices.ContainsFunc(found, func(i installation) bool { return i.Engine == r.Engine && i.Version == r.Version })
}
