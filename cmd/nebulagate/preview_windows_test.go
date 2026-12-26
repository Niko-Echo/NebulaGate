package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"native-launcher/internal/cacheauth"
)

func fixtureFile(t *testing.T, root, name, content string) string {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func strataFixture(version string) map[string]string {
	return map[string]string{
		"engine-component.json": fmt.Sprintf(`{"id":"strata-q4-lite","version":%q,"platform":"windows-x86_64","backend":"cuda","variant":"cuda13"}`, version),
		"strata.exe":            "fake engine", "strata-q4-lite.exe": "fake engine",
		"cublas64_13.dll": "fake dll", "cublasLt64_13.dll": "fake dll",
	}
}

func TestLibraryVersionBindingAndExactReuse(t *testing.T) {
	root := t.TempDir()
	modelPath := fixtureFile(t, root, "外部/model.json", "\ufeff"+`{"model_name":"外部模型","exe":"component:strata-q4-lite","args":["--pack","weights.pack"]}`)
	item, err := inspectSource(modelPath)
	if err != nil || item.Engine != "strata" {
		t.Fatalf("%+v %v", item, err)
	}
	item.Version = "0.1.74"
	db := filepath.Join(root, "models.json")
	if err := (library{Models: []model{item}}).save(db); err != nil {
		t.Fatal(err)
	}
	result, err := openLibrary(db)
	if err != nil || len(result.Models) != 1 || item != result.Models[0] {
		t.Fatalf("%+v %v", result, err)
	}
	engines := filepath.Join(root, "existing")
	for _, version := range []string{"0.1.74", "0.1.77"} {
		for file, contents := range strataFixture(version) {
			fixtureFile(t, engines, version+"-windows-x86_64-cuda-cuda13/"+file, contents)
		}
	}
	found := discover(root, []engineRoot{{engines, "strata"}})
	if len(found) != 2 {
		t.Fatalf("discovery: %+v", found)
	}
	if got, ok := resolveEngine(found, item); !ok || got.Version != "0.1.74" {
		t.Fatalf("bound engine: %+v", got)
	}
	if got, ok := resolveEngine(found[1:], item); ok {
		t.Fatalf("silently selected %+v", got)
	}
	bad := item
	bad.Version = "latest"
	if err := (library{Models: []model{bad}}).save(db); err != nil {
		t.Fatal(err)
	}
	if _, err := openLibrary(db); err == nil {
		t.Fatal("accepted unbound/invalid model")
	}
}

func TestBasaltReuseAndWrongVersion(t *testing.T) {
	root := t.TempDir()
	filename := "bin/basalt.exe"
	pkg := filepath.Join(root, "basalt")
	fixtureFile(t, pkg, "serve/server.py", "")
	fixtureFile(t, pkg, filename, "expected binary")
	// Fingerprints allow a packaging layout with no version in its path.
	old := basaltBinaryHashes["0.7.0"]
	basaltBinaryHashes["0.7.0"] = fmt.Sprintf("%x", sha256.Sum256([]byte("expected binary")))
	t.Cleanup(func() { basaltBinaryHashes["0.7.0"] = old })
	if got := identifyBasalt(pkg); got != "0.7.0" {
		t.Fatalf("unversioned known binary = %q", got)
	}
	wrong := filepath.Join(root, "basalt-v0.7.1-windows-x64")
	fixtureFile(t, wrong, "serve/server.py", "")
	fixtureFile(t, wrong, filename, "expected binary")
	if got := identifyBasalt(wrong); got != "" {
		t.Fatalf("mislabeled binary accepted as %q", got)
	}
	later := filepath.Join(root, "basalt-v0.7.8-windows-x64")
	fixtureFile(t, later, "serve/server.py", "")
	fixtureFile(t, later, filename, "newer fixture")
	got := discover(root, []engineRoot{{pkg, "basalt"}, {root, "basalt"}})
	if len(got) != 2 || got[1].Version != "0.7.8" {
		t.Fatalf("discovery: %+v", got)
	}
}

func archiveFixture(t *testing.T, format string, files map[string]string) []byte {
	t.Helper()
	var data bytes.Buffer
	if format == "zip" {
		z := zip.NewWriter(&data)
		for name, value := range files {
			w, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(w, value); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return data.Bytes()
	}
	z := gzip.NewWriter(&data)
	writer := tar.NewWriter(z)
	for name, value := range files {
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(value))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(writer.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestStageVerifyPublishAndPreserve(t *testing.T) {
	for _, test := range []struct{ name, engine, version string }{
		{"tar", "strata", "0.1.77"}, {"zip", "basalt", "0.7.42"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			files := strataFixture(test.version)
			if test.engine == "basalt" {
				prefix := "basalt-v" + test.version + "-windows-x64/"
				files = map[string]string{prefix + "bin/basalt.exe": "fixture", prefix + "serve/server.py": "fixture"}
			}
			payload := archiveFixture(t, test.name, files)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Write(payload)
			}))
			defer server.Close()
			r := release{test.engine, test.version, server.URL, fmt.Sprintf("%064d", 0), int64(len(payload))}
			report := func(string, int) {}
			if err := fetchRelease(t.Context(), server.Client(), root, r, report); !errors.Is(err, errHash) {
				t.Fatalf("invalid checksum: %v", err)
			}
			parent := filepath.Join(root, "engines", r.Engine)
			children, err := os.ReadDir(parent)
			if err != nil || len(children) != 0 {
				t.Fatalf("partial stage left behind: %v %v", children, err)
			}
			r.SHA256 = fmt.Sprintf("%x", sha256.Sum256(payload))
			if err := fetchRelease(t.Context(), server.Client(), root, r, report); err != nil {
				t.Fatal(err)
			}
			var receipt release
			slot := filepath.Join(parent, r.Version)
			if err := readJSON(filepath.Join(slot, "preview-release.json"), &receipt); err != nil || receipt != r {
				t.Fatalf("release receipt = %+v, %v", receipt, err)
			}
			if err := fetchRelease(t.Context(), server.Client(), root, r, report); err == nil {
				t.Fatal("existing version could be overwritten")
			}
		})
	}
}

func TestArchiveRejectsTraversalAndCancel(t *testing.T) {
	for _, name := range []string{"../../escape", "dir/../../escape", "bin/NUL.dll", "engine:stream", "C:/engine", "dir\\file", "dir./file"} {
		if validArchivePath(name) {
			t.Errorf("accepted unsafe path %q", name)
		}
	}
	root := t.TempDir()
	payload := archiveFixture(t, "zip", map[string]string{"../escape": "bad"})
	path := fixtureFile(t, root, "fixture.zip", string(payload))
	dest := filepath.Join(root, "dest")
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := unpack(t.Context(), path, dest, "basalt"); err == nil || regular(filepath.Join(root, "escape")) {
		t.Fatalf("archive traversal not blocked: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := unpack(ctx, path, dest, "basalt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestPrivateAuthorizationFrames(t *testing.T) {
	child := &gatewayChild{}
	read, write := io.Pipe()
	done := make(chan struct{})
	publish := func(shareFrame) error { return nil }
	go func() { defer read.Close(); child.scanPrivate(read, publish); close(done) }()
	const prompt = "https://login.tailscale.com/a/fixture-token"
	invalid := &gatewayChild{}
	invalid.scanPrivate(strings.NewReader(`{"authorization":"`+prompt+`"}`+"\n"+`{"phase":"awaiting_authorization"}`+"\n"), func(shareFrame) error { t.Fatal("continued after unsolicited authorization"); return nil })
	if invalid.authorization() != "" {
		t.Fatal("accepted authorization without a waiting phase")
	}
	invalid.scanPrivate(strings.NewReader("{\"phase\":\"awaiting_authorization\"}\n"+
		`{"authorization":"https://login.tailscale.com.example/a/fixture-token"}`+"\n"+`{"phase":"running","url":"https://fixture.ts.net/v1"}`+"\n"), func(f shareFrame) error {
		if f.Phase == "running" {
			t.Fatal("continued after invalid host")
		}
		return nil
	})
	if invalid.authorization() != "" {
		t.Fatal("accepted an invalid authorization host")
	}
	io.WriteString(write, "{\"phase\":\"awaiting_authorization\"}\n"+`{"authorization":"`+prompt+`"}`+"\n")
	deadline := time.Now().Add(time.Second)
	for child.authorization() == "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if child.authorization() != prompt {
		t.Fatal("did not accept expected private frame")
	}
	io.WriteString(write, "{\"phase\":\"running\",\"url\":\"https://fixture.ts.net/v1\"}\n")
	deadline = time.Now().Add(time.Second)
	for child.authorization() != "" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if child.authorization() != "" {
		t.Fatal("authorization remained available after the running frame")
	}
	write.Close()
	<-done
	if child.authorization() != "" {
		t.Fatal("authorization survived pipe close")
	}
}

func TestNativeGatewayWithoutPython(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NATIVE_PREVIEW_PYTHON", filepath.Join(root, "missing-python.exe"))
	b := detectBackend(root, root, "")
	if b.python != "" {
		t.Fatal("unexpected Python fallback")
	}
	child, err := b.startGateway("0", false)
	if err != nil {
		t.Fatal(err)
	}
	defer child.stop()
	_, port, err := net.SplitHostPort(child.native.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if competing, err := b.startGateway(port, false); err == nil {
		competing.stop()
		t.Fatal("exclusive listener accepted second bind")
	}
	base := "http://" + child.native.Addr
	key, err := readBearer(filepath.Join(b.stateDir(), "gateway.key"))
	if err != nil {
		t.Fatal("isolated key missing or invalid")
	}
	check := func(method, path, host, auth string, body io.Reader, want int) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := (&http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s: got %d want %d", method, path, resp.StatusCode, want)
		}
	}
	check("GET", "/v1/models", "", "", nil, 401)
	check("GET", "/v1/models", "foreign.invalid", key, nil, 400)
	check("GET", "/v1/models?x=1", "", key, nil, 404)
	check("POST", "/v1/chat/completions", "", key, io.NopCloser(strings.NewReader("{}")), 400)
	check("GET", "/v1/models", "", key, nil, 503)
	model, err := b.modelStatus()
	gateway := b.gatewayStatus(child, port)
	if model.Phase != "stopped" || gateway.Gateway.Phase != "running" || err != nil {
		t.Fatalf("status: %+v %+v %v", model, gateway, err)
	}
	if err := child.stop(); err != nil {
		t.Fatal(err)
	}
	if b.gatewayStatus(child, port).Gateway.Phase != "stopped" {
		t.Fatal("gateway did not stop")
	}
	if conn, err := net.DialTimeout("tcp4", child.native.Addr, time.Second); err == nil {
		conn.Close()
		t.Fatal("gateway still listening")
	}
	if regular(b.script) {
		t.Fatal("native gateway staged the Python bridge")
	}
}

func TestBridgeGatewayStatusWithoutPython(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "backend", "launcher.py")}
	const port = "47834" // Only used as a fixture filename; never bound or dialed.
	const local = "http://127.0.0.1:" + port + "/v1"
	const remote = "https://fixture.ts.net/v1"
	state := b.stateDir()
	name := "gateway-" + port
	check := func(want gatewayStatus) {
		t.Helper()
		if got := b.gatewayStatus(nil, port); got != want {
			t.Fatalf("status = %+v, want %+v", got, want)
		}
	}
	check(gatewayPhases("stopped", "stopped"))
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("status lookup created state")
	}
	lockPath := fixtureFile(t, state, name+".lock", "")
	noShare, err := syscall.CreateFile(utf16(lockPath), syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	check(gatewayPhases("unavailable", "unavailable"))
	syscall.CloseHandle(noShare)

	lock, err := tryStateLock(lockPath, true)
	if err != nil || lock == nil {
		t.Fatalf("exclusive fixture lock: %v", err)
	}
	defer lock.Close()
	check(gatewayPhases("starting", "starting"))
	fixtureFile(t, state, name+".json", `{"gateway":{"phase":"stopped"},"remote":{"phase":"stopped"}}`)
	check(gatewayPhases("starting", "starting"))
	fixtureFile(t, state, name+".json", `{`)
	check(gatewayPhases("unavailable", "unavailable"))

	running := gatewayStatus{Gateway: serviceStatus{Phase: "running", URL: local}}
	writeRemote := func(record string) {
		fixtureFile(t, state, name+".json", `{"gateway":{"phase":"running","url":"`+local+`"},"remote":`+record+`}`)
	}
	writeRemote(`{"phase":"awaiting_authorization","authorization":"https://login.tailscale.com/a/fixture-token"}`)
	running.Remote = serviceStatus{Phase: "awaiting_authorization"}
	check(running)
	for _, share := range []bool{false, true} {
		if _, err := b.startGateway(port, share); err == nil || err.Error() != "该端口已有网关实例" {
			t.Fatalf("start did not reject the externally held lock: %v", err)
		}
	}
	writeRemote(`{"phase":"running","url":"https://login.tailscale.com/a/fixture-token"}`)
	running.Remote = serviceStatus{Phase: "unavailable"}
	check(running)
	writeRemote(`{"phase":"running","url":"` + remote + `"}`)
	running.Remote = serviceStatus{Phase: "running", URL: remote}
	check(running)
	writeRemote(`{"phase":"failed","reason":"private fixture detail"}`)
	running.Remote = serviceStatus{Phase: "failed"}
	check(running)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	check(gatewayPhases("stopped", "stopped"))
	dead := &gatewayChild{done: make(chan struct{})}
	close(dead.done)
	if got := b.gatewayStatus(dead, port); got != gatewayPhases("stopped", "stopped") {
		t.Fatal("exited child made stale status live")
	}
	if regular(b.script) || regular(filepath.Join(state, "gateway.key")) {
		t.Fatal("status or rejected start wrote bridge files or a key")
	}
}

func TestNativeGatewayForwardsManagedStreams(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "backend", "launcher.py")}
	child, err := b.startGateway("0", false)
	if err != nil {
		t.Fatal(err)
	}
	defer child.stop()
	const runID = "0123456789abcdef0123456789abcdef"
	const first = "data: first\n\n"
	backendKey := strings.Repeat("b", 43)
	finish := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != `{"stream":true}` || r.Header.Get("Authorization") != "Bearer "+backendKey ||
			r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-For") != "" ||
			r.URL.Path != "/v1/chat/completions" || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", "upstream=private")
		io.WriteString(w, first)
		w.(http.Flusher).Flush()
		<-finish
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	defer func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
	}()
	state := b.stateDir()
	run := filepath.Join(state, runID)
	fixtureFile(t, state, "active.json", `{"run":"`+runID+`"}`)
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","backend":"basalt","port":%d}`, upstream.Listener.Addr().(*net.TCPAddr).Port))
	fixtureFile(t, run, "api.key", backendKey)
	lock, err := tryStateLock(filepath.Join(run, "live.lock"), true)
	if err != nil || lock == nil {
		t.Fatalf("supervisor lock: %v", err)
	}
	defer lock.Close()
	req, _ := http.NewRequest("POST", "http://"+child.native.Addr+"/v1/chat/completions", strings.NewReader(`{"stream":true}`))
	req.Header.Set("Authorization", "Bearer "+child.native.key)
	req.Header.Set("Cookie", "client=private")
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("unexpected response: status %d, cookie present %t", resp.StatusCode, resp.Header.Get("Set-Cookie") != "")
	}
	data := make([]byte, len(first))
	if _, err := io.ReadFull(resp.Body, data); err != nil || string(data) != first {
		t.Fatalf("first chunk was not streamed before the backend completed: %q %v", data, err)
	}
	if slots.requests.TryLock() {
		slots.requests.Unlock()
		t.Fatal("stream lost its request lease before completion")
	}
	checkText := func(want int) {
		next := req.Clone(t.Context())
		next.Body, _ = req.GetBody()
		reply, e := (&http.Client{Timeout: time.Second}).Do(next)
		if e != nil {
			t.Fatal(e)
		}
		defer reply.Body.Close()
		if reply.StatusCode != want || want == 503 && reply.Header.Get("Retry-After") == "" {
			t.Fatalf("text status %d, want %d", reply.StatusCode, want)
		}
		if want == 200 {
			body, e := io.ReadAll(reply.Body)
			if e != nil || !strings.Contains(string(body), "[DONE]") {
				t.Fatal("stream did not recover")
			}
		}
	}
	snap := elasticFixture(t)
	fixtureFile(t, state, "cache-auto.json", "true")
	s := imageSupervisor{app: &application{backend: b}, snapshotActive: func() imageSnapshot { return snap }, gameBusy: func() bool { return false }}
	for _, result := range []cacheauth.Result{cacheauth.Failed, cacheauth.Completed} {
		cleaning := make(chan struct{})
		resume := make(chan struct{})
		s.standby = func() (cacheauth.Result, error) {
			close(cleaning)
			select {
			case <-resume:
			case <-t.Context().Done():
			}
			return result, nil
		}
		done := make(chan error, 1)
		go func() { done <- s.beforeImage(t.Context(), &imageJob{}, &snap, func() bool { return false }) }()
		if result == cacheauth.Failed {
			until := time.Now().Add(time.Second)
			for !slots.draining.Load() && time.Now().Before(until) {
				time.Sleep(time.Millisecond)
			}
			checkText(503)
			select {
			case <-cleaning:
				t.Fatal("cleanup during stream")
			default:
			}
			close(finish)
			if _, err := io.ReadAll(resp.Body); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-cleaning:
		case <-time.After(time.Second):
			t.Fatal("did not clean")
		}
		checkText(503)
		close(resume)
		if err := <-done; (err == nil) != (result == cacheauth.Completed) {
			t.Fatal("wrong cleanup decision")
		}
		checkText(200)
	}
	fixtureFile(t, run, "stop", "")
	if port, _ := b.gatewayTarget(); port != 0 {
		t.Fatal("stopping supervisor was still routed")
	}
}

func TestDependencyBundleUsesExactVersion(t *testing.T) {
	root := t.TempDir()
	b := backend{home: root}
	control := filepath.Join(root, "runtimes", "strata", "0.1.74", "control")
	python := fixtureFile(t, control, "python/python.exe", "fixture")
	if exe, _ := b.bundledRuntime("strata", "0.1.74"); exe != "" {
		t.Fatal("accepted incomplete Strata bundle")
	}
	fixtureFile(t, control, "serve/server.py", "fixture")
	if exe, server := b.bundledRuntime("strata", "0.1.74"); exe != python || server != control {
		t.Fatal("did not use exact Strata bundle")
	}
	if exe, _ := b.bundledRuntime("strata", "0.1.77"); exe != "" {
		t.Fatal("used a dependency bundle from a different version")
	}
	basalt := fixtureFile(t, root, "runtimes/basalt/0.7.1/python/python.exe", "fixture")
	if exe, _ := b.bundledRuntime("basalt", "0.7.1"); exe != basalt {
		t.Fatal("did not use exact Basalt bundle")
	}
}

func TestBridgePreflightKeepsExternalFiles(t *testing.T) {
	local, _ := os.UserCacheDir()
	root := t.TempDir()
	b := detectBackend(root, local, "")
	if b.python == "" {
		t.Skip("Python unavailable")
	}
	if err := b.provision(); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ engine, version, config, exe string }{
		{"strata", "0.1.77", `{"model_name":"fixture","exe":"component:strata-q4-lite","cwd":"weights","args":["--pack=outside.pack","--model","outside.pack"]}`, "strata.exe"},
		{"basalt", "0.7.1", `{"version":2,"models":[{"model":"weights/outside.pack"}]}`, "bin/basalt.exe"},
	} {
		t.Run(item.engine, func(t *testing.T) {
			path := fixtureFile(t, root, item.engine+".json", item.config)
			weights := fixtureFile(t, root, "weights/outside.pack", "external fixture")
			engineRoot := filepath.Join(root, item.engine)
			fixtureFile(t, engineRoot, item.exe, "must not execute")
			b.control = engineRoot
			rec := model{"fixture", path, item.engine, item.version}
			engine := installation{item.engine, item.version, engineRoot, "test"}
			if _, err := b.modelAction("check", rec, engine); err != nil {
				t.Fatal(err)
			}
			config, err := os.ReadFile(path)
			if err != nil || string(config) != item.config {
				t.Fatal("source config changed")
			}
			if err := os.Remove(weights); err != nil {
				t.Fatal(err)
			}
			if _, err := b.modelAction("check", rec, engine); err == nil {
				t.Fatal("missing weights were accepted")
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, "backend", ".state")); !os.IsNotExist(err) {
		t.Fatal("preflight created runtime state")
	}
}

func TestReleaseCatalog(t *testing.T) {
	for _, r := range releases {
		if !validBinding(r.Engine, r.Version) || !strings.HasPrefix(r.URL, "https://github.com/") ||
			len(r.SHA256) != 64 || r.Bytes <= 0 {
			t.Fatalf("invalid entry %+v", r)
		}
		data, _ := json.Marshal(r)
		if !json.Valid(data) {
			t.Fatal("manifest not serializable")
		}
	}
}
