package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"native-launcher/internal/cacheauth"
)

func TestImageToolGatewayQueue(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	c, err := readChoices(b.stateDir())
	if err != nil || c.Mode != autoMode {
		t.Fatal("default selections")
	}
	c.WAI, c.Portable = true, true
	if err = c.save(b.stateDir()); err != nil {
		t.Fatal(err)
	}
	child, err := b.startNativeGateway("0")
	if err != nil {
		t.Fatal(err)
	}
	defer child.stop()
	url := "http://" + child.native.Addr
	var out bytes.Buffer
	call := func(key, data string, args ...string) error {
		out.Reset()
		return invokeImageTool(url, key, args, strings.NewReader(data), &out)
	}
	key := child.native.key
	if call("wrong", `{"prompt":"lake"}`, "create") == nil {
		t.Fatal("auth bypass")
	}
	for _, data := range []string{`{"prompt":"a","url":"file"}`, `{"prompt":"a"}{}`, `{"prompt":"a","workflow":"../a"}`} {
		if call(key, data, "create") == nil {
			t.Fatal("accepted bad input")
		}
	}
	if err := call(key, `{"prompt":"lake","session":"fixture"}`, "create"); err != nil {
		t.Fatal(err)
	}
	var record struct{ ID string }
	if json.Unmarshal(out.Bytes(), &record) != nil || !imageJobID.MatchString(record.ID) {
		t.Fatal("no job ID")
	}
	j, err := readImageJob(b.stateDir(), record.ID)
	if err != nil || j.Session != "fixture" || !j.Portable || j.Mode != autoMode || j.Width != 832 || j.Height != 1216 {
		t.Fatal("wrong job snapshot")
	}
	tpl, err := portableConfig().template(j.Workflow)
	if err != nil {
		t.Fatal(err)
	}
	graph := applyImageFields(tpl, j)
	if graph["1"].Inputs["ckpt_name"] != waiFile || graph["2"].Inputs["text"] != "lake" || graph["5"].Inputs["seed"] != j.Seed {
		t.Fatal("workflow binding")
	}
	s := imageSupervisor{app: &application{backend: b}, ctx: context.Background(), snapshotActive: func() imageSnapshot { return imageSnapshot{} }}
	slots.requests.RLock()
	s.claimAndRun(s.scanImageActivity())
	slots.requests.RUnlock()
	if err := call(key, "", "status", j.ID); err != nil || !strings.Contains(out.String(), `"queued"`) {
		t.Fatal("claim did not wait for stream")
	}
	if err := call(key, "", "cancel", j.ID); err != nil {
		t.Fatal(err)
	}
	if err := call(key, "", "output", j.ID); err == nil {
		t.Fatal("canceled image exposed")
	}
}

func elasticFixture(t *testing.T) imageSnapshot {
	run := t.TempDir()
	fixtureFile(t, run, "config.json", `{"args":["--kv-resident","32768","--vram-elastic"]}`)
	fixtureFile(t, run, "status.json", `{"phase":"ready","backend":"strata"}`)
	return imageSnapshot{live: true, resolved: true, run: run, record: readyLaunch{Run: filepath.Base(run), model: model{Engine: "strata", Version: "0.1.74"}}}
}

func TestWDOptionalStandby(t *testing.T) {
	snap := elasticFixture(t)
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	ctx := context.Background()
	s := &imageSupervisor{app: &application{backend: b}, ctx: ctx, snapshotActive: func() imageSnapshot { return snap },
		gameBusy: func() bool { return false }, ramOK: func() bool { return true }}
	g := nativeGateway{backend: b, worker: s}
	loads, calls := 0, 0
	load := func(context.Context) (string, error) { loads++; return "tags", nil }
	fixtureFile(t, b.stateDir(), "cache-auto.json", "false")
	if _, err := g.withTagReceipt(ctx, load); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, b.stateDir(), "cache-auto.json", "true")
	for _, result := range []cacheauth.Result{cacheauth.Completed, cacheauth.Partial, cacheauth.GuardBusy, cacheauth.Unverified, cacheauth.Completed} {
		s.standby = func() (cacheauth.Result, error) { calls++; return result, nil }
		if _, err := g.withTagReceipt(ctx, load); (err == nil) != (result == cacheauth.Completed) {
			t.Fatal("WD cleanup outcome")
		}
	}
	s.standby = func() (cacheauth.Result, error) { return cacheauth.Completed, cacheauth.ErrUnavailable }
	if _, err := g.withTagReceipt(ctx, load); err != nil || calls != 5 || loads != 4 {
		t.Fatal("WD missing authorization fallback")
	}
	s.standby = nil
	fixtureFile(t, snap.run, "config.json", `{"gpu":1}`)
	if _, err := g.withTagReceipt(ctx, load); err != nil || loads != 5 {
		t.Fatal("non-elastic WD")
	}
	s.ramOK = func() bool { return false }
	if _, err := g.withTagReceipt(ctx, load); err == nil || loads != 5 {
		t.Fatal("low RAM allowed WD")
	}
	s.ramOK = func() bool { return true }
	s.gameBusy = func() bool { return true }
	if _, err := g.withTagReceipt(ctx, load); err == nil {
		t.Fatal("WD during game")
	}
	s.gameBusy = func() bool { return false }
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := g.withTagReceipt(canceled, load); err == nil {
		t.Fatal("WD after cancellation")
	}
	slots.waiting.Add(1)
	_, err := g.withTagReceipt(ctx, load)
	slots.waiting.Add(-1)
	if err == nil {
		t.Fatal("WD during manual preemption")
	}
	snap = elasticFixture(t)
	s.standby = func() (cacheauth.Result, error) {
		snap.epoch++
		return cacheauth.Completed, nil
	}
	if _, err := g.withTagReceipt(ctx, load); err == nil || loads != 5 {
		t.Fatal("WD after model change")
	}
}

func TestHybridSlotAndRecovery(t *testing.T) {
	snap := elasticFixture(t)
	var released, cleaned atomic.Bool
	var prompts atomic.Int32
	var data bytes.Buffer
	png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/system_stats":
			fmt.Fprint(w, `{}`)
		case "/object_info/CheckpointLoaderSimple":
			fmt.Fprintf(w, `{"CheckpointLoaderSimple":{"input":{"required":{"ckpt_name":[[%q]]}}}}`, waiFile)
		case "/prompt":
			prompts.Add(1)
			if !cleaned.Load() || !slots.requests.TryRLock() {
				t.Error("cleanup missing or text offline")
			} else {
				slots.requests.RUnlock()
			}
			fmt.Fprint(w, `{"prompt_id":"p"}`)
		case "/history/p":
			fmt.Fprint(w, `{"p":{"status":{"status_str":"success"},"outputs":{"7":{"images":[{"filename":"image.png","type":"output"}]}}}}`)
		case "/view":
			w.Write(data.Bytes())
		case "/free":
			released.Store(true)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	var order []string
	no := func() bool { return false }
	cfg := portableConfig()
	cfg.Output = t.TempDir()
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	fixtureFile(t, b.stateDir(), "cache-auto.json", "true")
	s := imageSupervisor{app: &application{backend: b}, ctx: context.Background(), snapshotActive: func() imageSnapshot { return snap }, gameBusy: no,
		free: func() int { return 8600 }, ramOK: func() bool { return true }, standby: func() (cacheauth.Result, error) {
			if slots.requests.TryRLock() {
				slots.requests.RUnlock()
				t.Error("text admitted during cleanup")
			}
			cleaned.Store(true)
			return cacheauth.Completed, nil
		},
		resize: func(_ imageSnapshot, v any) error { order = append(order, fmt.Sprint(v)); return nil },
		spawn: func(imageConfig) (func(), error) {
			return func() {
				if !released.Load() {
					t.Error("missing /free")
				}
				order = append(order, "closed")
			}, nil
		}}
	client := newComfyClient(port)
	client.client.Transport = ownedTransport(uint32(os.Getpid()), port)
	job := imageJob{Mode: autoMode, ID: strings.Repeat("a", 32)}
	slots.requests.Lock()
	defer slots.requests.Unlock()
	run := func(active *imageSnapshot) error { return s.runComfySlot(cfg, client, nil, &job, no, active) }
	err := s.dispatch(cfg, &job, no, run)
	if err != nil || job.Cleanup != "completed standby" || job.ModelStopped || !job.Restored || !slices.Equal(order, []string{"10240", "closed", "<nil>"}) {
		t.Fatalf("hybrid %v %v", err, order)
	}
	stored, err := os.ReadFile(job.Image)
	if err != nil || !bytes.Equal(stored, data.Bytes()) {
		t.Fatal("missing output")
	}
	order = nil
	for _, result := range []cacheauth.Result{cacheauth.Partial, cacheauth.Failed, cacheauth.TimedOut, cacheauth.GuardBusy, cacheauth.Unverified, cacheauth.Completed} {
		s.standby = func() (cacheauth.Result, error) {
			if result == cacheauth.Completed {
				return result, os.ErrDeadlineExceeded
			}
			return result, nil
		}
		released.Store(false)
		job = imageJob{Mode: autoMode, Cleanup: "completed standby"}
		if s.dispatch(cfg, &job, no, run) == nil || !job.Restored || !released.Load() || prompts.Load() != 1 || strings.HasPrefix(job.Cleanup, "completed") {
			t.Fatalf("failed receipt %v: %+v", result, job)
		}
	}
	s.standby = func() (cacheauth.Result, error) { return cacheauth.Unverified, cacheauth.ErrUnavailable }
	job = imageJob{Mode: sharedMode}
	if s.dispatch(cfg, &job, no, run) != nil || !strings.HasPrefix(job.Cleanup, "skipped standby") {
		t.Fatal("missing grant")
	}
	fixtureFile(t, b.stateDir(), "cache-auto.json", "false")
	s.standby = nil
	if s.dispatch(cfg, &job, no, run) != nil || job.Cleanup != "disabled" {
		t.Fatal("auto off")
	}
	job = imageJob{Mode: sharedMode}
	err = s.dispatch(cfg, &job, no, func(*imageSnapshot) error { return errImageComfyCanceled })
	if !errors.Is(err, errImageComfyCanceled) || !job.Restored {
		t.Fatal("cancellation did not reset")
	}
	snap.record.Version = "0.1.77"
	if !snap.elastic() {
		t.Fatal("elastic capability rejected solely due to release")
	}
	fixtureFile(t, snap.run, "config.json", `{"args":["--kv-resident","32768"]}`)
	s.free = func() int { return 4096 }
	if s.dispatch(cfg, &job, no, func(*imageSnapshot) error { return nil }) == nil {
		t.Fatal("forced coexistence silently fell back")
	}
	s.stopModel = func(imageSnapshot) (bool, error) { return true, nil }
	s.restoreModel = func(_ imageSnapshot, _ bool, j *imageJob) { j.Restored = true }
	job = imageJob{Mode: autoMode}
	err = s.dispatch(cfg, &job, no, func(*imageSnapshot) error { return errors.New("mock failure") })
	if err == nil || !job.ModelStopped || !job.Restored {
		t.Fatal("exclusive failure lost restore")
	}
}

func TestAuthenticatedReserveAndOutput(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		expected := `{"reserve_mib":10240}`
		if calls.Add(1) == 2 {
			expected = `{"reserve_mib":null}`
		}
		if r.Method != "POST" || r.URL.Path != "/v1/vram" || string(body) != expected || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("reserve contract mismatch")
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	defer server.Close()
	for _, v := range []any{10240, nil} {
		if err := postReserve(server.Listener.Addr().(*net.TCPAddr).Port, "fixture", v); err != nil {
			t.Fatal(err)
		}
	}
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	dir := b.stateDir()
	cfg := imageConfig{Schema: 1, Root: dir, Python: dir, Output: dir, Workflows: dir, Port: 8188, ReadyTimeout: 1, JobTimeout: 1}
	raw, _ := json.Marshal(cfg)
	fixtureFile(t, dir, "image.json", string(raw))
	id := strings.Repeat("c", 32)
	j := imageJob{Schema: 1, ID: id, Phase: "completed", Image: fixtureFile(t, dir, id+".png", "fixture image")}
	if err := writeImageJob(dir, j); err != nil {
		t.Fatal(err)
	}
	child, err := b.startNativeGateway("0")
	if err != nil {
		t.Fatal(err)
	}
	defer child.stop()
	var out bytes.Buffer
	get := func(key string) error {
		return invokeImageTool("http://"+child.native.Addr, key, []string{"output", id}, nil, &out)
	}
	if get("wrong") == nil || get(child.native.key) != nil || out.String() != "fixture image" {
		t.Fatal("output authorization")
	}
	j.Image = fixtureFile(t, dir, "other.png", "other")
	if writeImageJob(dir, j) != nil || get(child.native.key) == nil {
		t.Fatal("cross-job output allowed")
	}
}

func TestGameIdentity(t *testing.T) {
	if !knownGame(`E:\Steam\steamapps\common\Dota 2 Beta\game\bin\win64\dota2.exe`) ||
		knownGame(`E:\Steam\steamapps\common\wallpaper_engine\wallpaper64.exe`) || knownGame(`E:\tools\cs2.exe`) || knownGame(`E:\Riot Games\RiotClientServices.exe`) {
		t.Fatal("game filter")
	}
}

func TestDeferredResetYieldsToStreamsGamesAndManual(t *testing.T) {
	snap := elasticFixture(t)
	snap.epoch = slots.epoch.Load()
	gaming := false
	resets := 0
	s := imageSupervisor{app: &application{backend: backend{script: filepath.Join(t.TempDir(), "launcher.py")}},
		ctx: context.Background(), snapshotActive: func() imageSnapshot { return snap }, gameBusy: func() bool { return gaming },
		free: func() int { return 8700 }, resize: func(_ imageSnapshot, v any) error {
			if v == nil {
				resets++
			}
			return nil
		}}
	slots.requests.Lock()
	err := s.dispatch(portableConfig(), &imageJob{Mode: sharedMode}, func() bool { return false }, func(*imageSnapshot) error {
		slots.requests.RLock()
		return nil
	})
	if err != nil || !s.resetDeferred || s.pending == nil {
		t.Fatal("reset blocked tool completion")
	}
	s.schedule()
	slots.requests.RUnlock()
	gaming = true
	s.schedule()
	if resets != 0 {
		t.Fatal("reset during active use")
	}
	gaming = false
	s.schedule()
	if resets != 1 || s.pending != nil {
		t.Fatal("idle reserve not restored")
	}
	s.pending = &recovery{snap: snap}
	slots.manual()()
	s.schedule()
	if resets != 1 || s.pending != nil {
		t.Fatal("manual activity superseded")
	}
}

// Real process/Job Object, fake loopback Comfy. No production assets, GPU,
// desktop, system cleanup or live model required.
func TestImageOwnedProcessRoundTrip(t *testing.T) {
	dir := t.TempDir()
	b := detectBackend(dir, os.Getenv("LOCALAPPDATA"), dir)
	if b.python == "" {
		t.Skip("no Python for HTTP fixture")
	}
	fixtureFile(t, dir, "main.py", `
from http.server import BaseHTTPRequestHandler,HTTPServer
import json,sys
from pathlib import Path
class H(BaseHTTPRequestHandler):
    def reply(self,body):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(body)
    def do_GET(self):
        if self.path.startswith('/view?'):
            self.reply(Path('fixture.png').read_bytes())
        elif self.path=='/history/mock':
            self.reply(b'{"mock":{"status":{"status_str":"success"},"outputs":{"7":{"images":[{"filename":"fixture.png","type":"output"}]}}}}')
        else:
            self.reply(b'{}')
    def do_POST(self):
        data=json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if self.path=='/prompt':
            assert data['prompt']['2']['inputs']['text']=='lake'
            self.reply(b'{"prompt_id":"mock"}')
        elif self.path=='/free':
            Path('freed').touch()
            self.reply(b'{}')
HTTPServer(('127.0.0.1',int(sys.argv[sys.argv.index('--port')+1])),H).serve_forever()
`)
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 3, 3))); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, dir, "fixture.png", pngBytes.String())
	fixtureFile(t, dir, "mock.json", string(waiTemplate))
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := imageConfig{Schema: 1, Root: dir, Python: b.python, Output: filepath.Join(dir, "out"), Workflows: dir, Port: probe.Addr().(*net.TCPAddr).Port, ReadyTimeout: 8, JobTimeout: 5}
	probe.Close()
	raw, _ := json.Marshal(cfg)
	fixtureFile(t, b.stateDir(), "image.json", string(raw))
	child, err := b.startNativeGateway("0")
	if err != nil {
		t.Fatal(err)
	}
	defer child.stop()
	var out bytes.Buffer
	call := func(args ...string) {
		out.Reset()
		err := invokeImageTool("http://"+child.native.Addr, child.native.key, args, strings.NewReader(`{"workflow":"mock","prompt":"lake","width":832,"height":1216}`), &out)
		if err != nil {
			t.Fatal(err)
		}
	}
	call("create")
	var j imageJob
	if json.Unmarshal(out.Bytes(), &j) != nil || !imageJobID.MatchString(j.ID) {
		t.Fatal("invalid response")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s := imageSupervisor{app: &application{backend: b}, ctx: ctx, gameBusy: func() bool { return false }, comfyAt: newComfyClient}
	s.spawn = s.spawnComfy
	s.snapshotActive = s.defaultSnapshot
	s.stopModel = s.defaultStop
	s.schedule()
	saved, err := readImageJob(b.stateDir(), j.ID)
	if err != nil || saved.Phase != "completed" || !regular(filepath.Join(dir, "freed")) || s.ownedPID != 0 {
		t.Fatalf("phase %s: %s %v", saved.Phase, saved.Error, err)
	}
	call("status", j.ID)
	if strings.Contains(out.String(), "fixture.png") || !strings.Contains(out.String(), "/output") {
		t.Fatal("unexpected status")
	}
	call("output", j.ID)
	if !bytes.Equal(out.Bytes(), pngBytes.Bytes()) {
		t.Fatal("PNG bytes changed")
	}
}

func TestSharedModeUsesNativeImageGateway(t *testing.T) {
	root := t.TempDir()
	b := detectBackend(root, os.Getenv("LOCALAPPDATA"), root)
	b.python = ""
	b.share = fixtureFile(t, root, "preview-share.exe", "not executable; no ready model")
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(listener.Addr().(*net.TCPAddr).Port)
	listener.Close()
	if err := (gatewayIntent{Running: true, Share: true}).save(b.stateDir()); err != nil {
		t.Fatal(err)
	}
	intent, err := readGatewayIntent(b.stateDir())
	if err != nil {
		t.Fatal(err)
	}
	child, err := intent.restore(b, port)
	if err != nil {
		t.Fatal(err)
	}
	defer child.stop()
	until := time.Now().Add(5 * time.Second)
	for b.gatewayStatus(child, port).Remote.Phase != "waiting_for_model" {
		if time.Now().After(until) {
			t.Fatal("missing share readiness gate")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := (homeChoices{Schema: 1, Mode: autoMode, WAI: true, Portable: true}).save(b.stateDir()); err != nil {
		t.Fatal(err)
	}
	if err := invokeImageTool("http://"+child.local.native.Addr, child.local.native.key, []string{"create"}, strings.NewReader(`{"prompt":"lake"}`), io.Discard); err != nil {
		t.Fatal(err)
	}
	a := gatewayIntentApp(t, b)
	a.child = child
	a.changeGatewayIntent(gatewayIntent{Running: true}, port)
	for a.busy {
		runGatewayTask(t, a)
	}
	if a.child == nil || a.child.native == nil {
		t.Fatal("disabling sharing did not leave a local-only gateway")
	}
	defer a.child.stop()
	select {
	case <-child.done:
	default:
		t.Fatal("shared child survived disabling sharing")
	}
	checkGatewayIntent(t, b, gatewayIntent{Running: true})
}
