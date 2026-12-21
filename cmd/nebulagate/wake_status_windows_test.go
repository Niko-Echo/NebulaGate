package main

import (
	"encoding/json"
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

func TestWakeStatusReadOnlyAndRedacted(t *testing.T) {
	exe, _ := os.Executable()
	b := backend{script: filepath.Join(t.TempDir(), "backend", "launcher.py"), share: exe}
	a := &application{
		gatewayIntent: gatewayIntent{Running: true, Share: true},
		gateway: gatewayStatus{
			Gateway: serviceStatus{Phase: "running"},
			Remote:  serviceStatus{Phase: "running"},
		},
	}
	p := defaultWakePolicy()
	p.Mode = "custom"
	a.wake.apply(p)

	g := &nativeGateway{Server: &http.Server{}, backend: b, key: "secret-gateway-bearer-key", transport: &http.Transport{}, wakeApp: a}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(g.forward))
	a.wake.listener.Store(g)
	g.port = srv.Listener.Addr().(*net.TCPAddr).Port
	srv.Start()
	defer srv.Close()

	// Drain UI task queue deterministically so serveWakeStatus exercises the live UI snapshot branch.
	stopDrain := make(chan struct{})
	defer close(stopDrain)
	go func() {
		for {
			select {
			case <-stopDrain:
				return
			default:
				for {
					fn := a.takeTask()
					if fn == nil {
						break
					}
					fn()
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	state := b.stateDir()
	fixtureFile(t, state, "control.lock", "0")
	fixtureFile(t, state, "last-ready.json", `{"schema":1,"name":"private-model-name","engine":"strata","version":"0.1.74","source":"E:/Private/SecretWeights/model.gguf","executable":"strata.exe"}`)

	getStatus := func(method, uri, token string) (int, wakeStatusResponse, string) {
		req, _ := http.NewRequest(method, srv.URL+uri, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var parsed wakeStatusResponse
		_ = json.Unmarshal(raw, &parsed)
		return resp.StatusCode, parsed, string(raw)
	}

	// 1. Auth & exact raw URI enforcement (no POST, no query aliases, no missing bearer).
	if code, _, _ := getStatus("GET", "/v1/wake/status", ""); code != 401 {
		t.Fatalf("expected 401 without token, got %d", code)
	}
	if code, _, _ := getStatus("GET", "/v1/wake/status", "wrong-key"); code != 401 {
		t.Fatalf("expected 401 with wrong token, got %d", code)
	}
	if code, _, _ := getStatus("POST", "/v1/wake/status", "secret-gateway-bearer-key"); code != 404 {
		t.Fatalf("expected 404 on POST, got %d", code)
	}
	if code, _, _ := getStatus("GET", "/v1/wake/status?probe=1", "secret-gateway-bearer-key"); code != 404 {
		t.Fatalf("expected 404 on query alias, got %d", code)
	}
	if code, _, _ := getStatus("GET", "/v1/wake/../wake/status", "secret-gateway-bearer-key"); code != 404 {
		t.Fatalf("expected 404 on path traversal alias, got %d", code)
	}

	// 2. Standby read must NOT trigger wake, must NOT touch taskClock, and must redact model/path/waiting.
	slots.activity.Lock()
	slots.activity.last = time.Time{}
	slots.activity.Unlock()

	code, st, raw := getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if code != 200 || st.State != "standby" || st.Mode != "custom" {
		t.Fatalf("expected 200 standby custom, got code=%d st=%+v raw=%s", code, st, raw)
	}
	if a.wake.active != nil {
		t.Fatal("status read triggered wake")
	}
	slots.activity.Lock()
	touched := !slots.activity.last.IsZero() || slots.activity.active != 0
	slots.activity.Unlock()
	if touched {
		t.Fatal("status read touched idle taskClock")
	}
	for _, secret := range []string{"private-model-name", "SecretWeights", "model.gguf", "waiting"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("response leaked %q: %s", secret, raw)
		}
	}

	// 3. Manual pause & game pause states.
	a.wake.manualUnload()
	_, st, _ = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "paused_manual" {
		t.Fatalf("expected paused_manual, got %+v", st)
	}
	a.wake.resumeAuto()
	a.monitor.game.Store(&gameDetection{since: time.Now()})
	_, st, _ = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "paused_game" {
		t.Fatalf("expected paused_game, got %+v", st)
	}
	a.monitor.game.Store(nil)

	// 4. Active cold wake progress uses dynamic bands, redacting waiting count.
	runDir := t.TempDir()
	batch, first := a.wake.joinFrom("private-model-name", g)
	if batch == nil || !first {
		t.Fatal("failed to start mock batch")
	}
	_, _ = a.wake.joinFrom("private-model-name", g) // waiting == 2 from another session
	batch.since = time.Now().Add(-7 * time.Second)
	batch.run.Store(&runDir)
	fixtureFile(t, runDir, "cache-cleaning", "{}")

	_, st, raw = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "waking" || st.Stage != "清理系统 RAM" || st.Percent < 5 || st.Percent >= 15 || st.Elapsed < 6 {
		t.Fatalf("unexpected cleanup stage: %+v", st)
	}
	if strings.Contains(raw, "waiting") || strings.Contains(raw, "private-model-name") || strings.Contains(raw, filepath.Base(runDir)) {
		t.Fatalf("active waking leaked session/path info: %s", raw)
	}

	fixtureFile(t, runDir, "config.json", "{}")
	_, st, _ = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "waking" || st.Stage != "加载模型" || st.Percent < 15 || st.Percent >= 90 {
		t.Fatalf("unexpected loading stage: %+v", st)
	}

	fixtureFile(t, runDir, "ready.json", "{}")
	_, st, _ = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "waking" || st.Stage != "验证就绪" || st.Percent < 90 || st.Percent >= 100 {
		t.Fatalf("unexpected verification stage: %+v", st)
	}

	a.wake.finish(batch, "failed")
	_, st, _ = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "cooling" {
		t.Fatalf("expected cooling after failed wake, got %+v", st)
	}

	// 5. Ready live backend reports state=ready, percent=100 immediately.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()
	id := strings.Repeat("c", 32)
	liveRun := filepath.Join(state, id)
	fixtureFile(t, state, "active.json", `{"run":"`+id+`"}`)
	fixtureFile(t, liveRun, "status.json", fmt.Sprintf(`{"phase":"ready","backend":"basalt","port":%d}`, upstream.Listener.Addr().(*net.TCPAddr).Port))
	fixtureFile(t, liveRun, "api.key", strings.Repeat("d", 43))
	lock, err := tryStateLock(filepath.Join(liveRun, "live.lock"), true)
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	defer lock.Close()

	_, st, raw = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "ready" || st.Percent != 100 || strings.Contains(raw, id) {
		t.Fatalf("expected clean ready 100%%, got st=%+v raw=%s", st, raw)
	}
	a.backend = b
	op := a.beginModel(true)
	defer op.cancel()
	fixtureFile(t, filepath.Join(state, op.next), "config.json", "{}")
	_, st, raw = getStatus("GET", "/v1/wake/status", "secret-gateway-bearer-key")
	if st.State != "waking" || st.Percent < 15 || st.Percent >= 90 || strings.Contains(raw, op.next) {
		t.Fatal(st)
	}
	if home := a.loading(time.Now()); home.stage != st.Stage || home.percent < st.Percent {
		t.Fatal(home, st)
	}
}
