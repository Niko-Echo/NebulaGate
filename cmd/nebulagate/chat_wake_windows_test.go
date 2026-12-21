package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWakePeer(t *testing.T) {
	exe, _ := os.Executable()
	g := nativeGateway{backend: backend{share: exe}}
	l := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.remotePeer(r.RemoteAddr) {
			t.Error("owner not verified")
		}
		fake := nativeGateway{backend: backend{share: "unrelated.exe"}, port: g.port}
		if fake.remotePeer(r.RemoteAddr) {
			t.Error("untrusted")
		}
	}))
	g.port = l.Listener.Addr().(*net.TCPAddr).Port
	l.Start()
	defer l.Close()
	r, e := l.Client().Get(l.URL)
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
}
func TestWakeGuard(t *testing.T) {
	for _, raw := range []string{`{"model":"x","messages":[]}`, `{"model":"x","messages":[{"role":"assistant","content":"a"}]}`, `{"model":"y","messages":[{"role":"user","content":"a"}]}`, `{"model":"x","messages":[{"role":"user","content":" "}]}`} {
		if _, ok := wakeQuestion([]byte(raw), "x"); ok {
			t.Error(raw)
		}
	}
	s, ok := wakeQuestion([]byte(`{"model":"x","messages":[{"role":"user","content":"你好"}],"stream":true}`), "x")
	if !s || !ok {
		t.Fatal("question")
	}
	w := chatWake{}
	if b, _ := w.join("x"); b != nil {
		t.Fatal("disabled")
	}
	w.change(wakeOn)
	b, first := w.join("x")
	c, next := w.join("x")
	if !first || next || b != c {
		t.Fatal("not merged")
	}
	if d, _ := w.join("y"); d != nil {
		t.Fatal("model switched")
	}
	for i := 2; i < 8; i++ {
		w.join("x")
	}
	if d, _ := w.join("x"); d != nil {
		t.Fatal("queue unbounded")
	}
	w.finish(b, "failed")
	if d, _ := w.join("x"); d != nil {
		t.Fatal("cooldown")
	}
}
func TestWakeSSE(t *testing.T) {
	for _, stream := range []bool{true, false} {
		rec := httptest.NewRecorder()
		b := &wakeBatch{since: time.Now(), done: make(chan struct{})}
		dir := t.TempDir()
		b.run.Store(&dir)
		os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600)
		go func() { time.Sleep(70 * time.Millisecond); close(b.done) }()
		w, ok := wakeWait(context.Background(), rec, b, stream, 5*time.Millisecond)
		if !ok {
			t.Fatal("wait")
		}
		w.WriteHeader(200)
		io.WriteString(w, "data: answer\n\n")
		body := rec.Body.String()
		if strings.Contains(body, ": nebulagate loading") != stream || strings.Count(body, "data:") != 1 || stream && !strings.Contains(body, "stage_percent=50") {
			t.Fatal(body)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := wakeWait(ctx, httptest.NewRecorder(), &wakeBatch{since: time.Now()}, true, time.Second); ok {
		t.Fatal("canceled")
	}
}
func TestWakeColdHTTP(t *testing.T) {
	exe, _ := os.Executable()
	b := backend{script: filepath.Join(t.TempDir(), "backend", "launcher.py"), share: exe}
	a := &application{}
	a.wake.change(wakeAuto)
	g := &nativeGateway{Server: &http.Server{}, backend: b, key: "test", transport: &http.Transport{}, wakeApp: a}
	server := httptest.NewUnstartedServer(http.HandlerFunc(g.forward))
	a.wake.listener.Store(g)
	g.port = server.Listener.Addr().(*net.TCPAddr).Port
	server.Start()
	defer server.Close()
	state := b.stateDir()
	fixtureFile(t, state, "control.lock", "0")
	fixtureFile(t, state, "last-ready.json", `{"schema":1,"name":"x","engine":"strata","version":"0.1.74","source":"E:/test.json","executable":"strata.exe"}`)
	const chat = `{"model":"x","messages":[{"role":"user","content":"original question"}],"stream":true}`
	call := func(method, path, auth string) (int, string) {
		r, _ := http.NewRequest(method, server.URL+path, strings.NewReader(chat))
		r.Header.Set("Authorization", "Bearer "+auth)
		r.Header.Set("Content-Type", "application/json")
		resp, e := server.Client().Do(r)
		if e != nil {
			return 0, e.Error()
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if c, _ := call("POST", "/v1/chat/completions", "bad"); c != 401 {
		t.Fatal(c)
	}
	if c, s := call("GET", "/v1/models", "test"); c != 200 || !strings.Contains(s, "standby") {
		t.Fatal(c, s)
	}
	if a.wake.active != nil {
		t.Fatal("probe triggered wake")
	}
	if a.wake.last.Load() != nil {
		t.Fatal("auth rejection or model probe left diagnostics")
	}
	for _, tc := range []struct {
		body string
		why  wakeReason
	}{
		{`{"model":"secret-alias","messages":[{"role":"user","content":"private text"}]}`, wakeModel},
		{`{"model":"x","messages":[{"role":"tool","content":"private text"}]}`, wakeMessage},
		{`{"model":"x","model":"x"}`, wakeJSON},
		{"", wakeLength},
	} {
		var body io.Reader = strings.NewReader(tc.body)
		if tc.body == "" {
			body = io.NopCloser(strings.NewReader(chat))
		}
		req, _ := http.NewRequest("POST", server.URL+"/v1/chat/completions", body)
		req.Header.Set("Authorization", "Bearer test")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		got := a.wake.last.Load()
		if resp.StatusCode != 400 || got == nil || got.reason != tc.why || a.wake.active != nil || strings.Contains(got.label(), "secret") || strings.Contains(got.label(), "private") {
			t.Fatal(resp.StatusCode, got)
		}
	}
	a.wake.manualUnload()
	if c, s := call("POST", "/v1/chat/completions", "test"); c != 503 || !strings.Contains(s, "manual unload") {
		t.Fatal(c, s)
	}
	a.wake.resumeAuto()
	a.monitor.game.Store(&gameDetection{since: time.Now()})
	if c, s := call("POST", "/v1/chat/completions", "test"); c != 503 || !strings.Contains(s, "game") {
		t.Fatal(c, s)
	}
	a.monitor.game.Store(nil)
	a.wake.listener.Store(nil)
	if _, s := call("GET", "/v1/models", "test"); strings.Contains(s, "standby") {
		t.Fatal(s)
	}
	a.wake.listener.Store(g)
	out := make(chan string, 2)
	for i := 0; i < 2; i++ {
		go func() { _, v := call("POST", "/v1/chat/completions", "test"); out <- v }()
	}
	var batch *wakeBatch
	defer func() {
		if batch != nil {
			a.wake.finish(batch, "failed")
		}
	}()
	for count := 0; count < 150; count++ {
		a.wake.mu.Lock()
		batch = a.wake.active
		two := batch != nil && batch.waiting == 2
		a.wake.mu.Unlock()
		if two {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if batch == nil {
		t.Fatal("not queued")
	}
	time.Sleep(2200 * time.Millisecond)
	a.taskMu.Lock()
	tasks := len(a.tasks)
	a.taskMu.Unlock()
	if tasks != 1 {
		t.Fatal(tasks)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != chat {
			t.Error("request changed")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: answer\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	id := strings.Repeat("b", 32)
	run := filepath.Join(state, id)
	fixtureFile(t, state, "active.json", `{"run":"`+id+`"}`)
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","backend":"basalt","port":%d}`, upstream.Listener.Addr().(*net.TCPAddr).Port))
	fixtureFile(t, run, "api.key", strings.Repeat("b", 43))
	lock, e := tryStateLock(filepath.Join(run, "live.lock"), true)
	if e != nil || lock == nil {
		t.Fatal(e)
	}
	defer lock.Close()
	a.wake.finish(batch, "")
	for i := 0; i < 2; i++ {
		v := <-out
		if !strings.Contains(v, "stage_percent=100") || !strings.Contains(v, "elapsed=") || !strings.HasSuffix(v, "data: answer\n\ndata: [DONE]\n\n") {
			t.Fatal(v)
		}
	}
	last := a.wake.last.Load()
	if last == nil || last.reason != wakeReady || !last.stream || last.elapsed < 2*time.Second {
		t.Fatal(last)
	}
	if _, v := call("POST", "/v1/chat/completions", "test"); v != "data: answer\n\ndata: [DONE]\n\n" {
		t.Fatal(v)
	}
	if last != a.wake.last.Load() {
		t.Fatal("hot request changed wake result")
	}
}

func TestWakeProgressAndParts(t *testing.T) {
	if stream, ok := wakeQuestion([]byte(`{"model":"x","messages":[{"role":"system","content":"a"},{"role":"user","content":[{"type":"text","text":"question"}]}],"stream":true}`), "x"); !ok || !stream {
		t.Fatal("text parts")
	}
	dir := t.TempDir()
	b := &wakeBatch{since: time.Now(), waiting: 1, name: "private-model"}
	b.run.Store(&dir)
	for _, v := range []struct{ file, label string }{{"cache-cleaning", "清理系统 RAM"}, {"cache-cleanup.json", "清理已回报"}, {"config.json", "加载模型"}, {"ready.json", "验证就绪"}} {
		fixtureFile(t, dir, v.file, "{}")
		if s := b.progress(); !strings.Contains(s, v.label) || strings.Contains(s, dir) || strings.Contains(s, b.name) {
			t.Fatal(s)
		}
	}
}

func TestWakeManualModes(t *testing.T) {
	if parseWakeMode(" AUTO\r\n") != wakeAuto {
		t.Fatal("migration")
	}
	var a application
	a.wake.change(wakeOn)
	old, current := &nativeGateway{}, &nativeGateway{}
	a.wake.listener.Store(current)
	if b, _ := a.wake.joinFrom("x", old); b != nil {
		t.Fatal("stale sharing instance")
	}
	a.gatewayIntent = gatewayIntent{Running: true, Share: true}
	a.forcing = true
	b, _ := a.wake.joinFrom("x", current)
	a.launchWake(b)
	if b.failure == "" || a.modelOp != nil {
		t.Fatal("force stop must win")
	}
	for raw, m := range map[string]wakeMode{"on": wakeOn, "off": wakeOff, "auto": wakeAuto, "broken": wakeOff, "": wakeOff} {
		var w chatWake
		w.change(parseWakeMode(raw))
		if w.mode() != m {
			t.Fatal(raw)
		}
		b, _ := w.join("x")
		w.manualUnload()
		if b != nil {
			select {
			case <-b.done:
			default:
				t.Fatal("stale batch")
			}
			w.finish(b, "")
		}
		if m == wakeAuto && (w.mode() != wakePaused || w.mode().allowed() || !w.resumeAuto()) {
			t.Fatal(raw)
		}
		if w.mode() != m || parseWakeMode(raw) != m {
			t.Fatal(raw)
		}
	}
}
