package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResourceWeightsUseSelectedOrRunningConfig(t *testing.T) {
	root := t.TempDir()
	selected := model{Engine: "strata", Source: fixtureFile(t, root, "source/strata.json",
		`{"cwd":"assets","args":["--expert-profile","other","--native-dense-gguf=weights.gguf","--mtp","draft"]}`)}
	want := filepath.Join(root, "source", "assets", "weights.gguf")
	if got, key := resourceWeight("", selected, ""); got != want || key == "" {
		t.Fatalf("selected path = %q, key = %q; want %q", got, key, want)
	}
	if got, key := resourceWeight("", model{}, ""); got != "" || key != "" {
		t.Fatalf("unselected path = %q, key = %q", got, key)
	}
	run := filepath.Join(root, "run")
	fixtureFile(t, run, "config.json", `{"models":[{"model":"one.gguf","alias":"first"},{"model":"sub/two.gguf","alias":"active"}]}`)
	want = filepath.Join(run, "sub", "two.gguf")
	if got, _ := resourceWeight(run, selected, "active"); got != want {
		t.Fatalf("running path = %q; want %q", got, want)
	}
	if got, key := resourceWeight(run, selected, "unknown"); got != "" || key == "" {
		t.Fatalf("unresolved running config fell back to selection: %q, %q", got, key)
	}
	if got, _ := resourceWeight(run, selected, ""); got != "" {
		t.Fatalf("guessed an active model without a known identity: %q", got)
	}
}

func TestResourceCountersDistinguishZeroMissingAndReset(t *testing.T) {
	now := time.Now()
	if sample := cpuRate(cpuTicks{10, 20, 1}, cpuTicks{15, 25, 1}); !sample.valid || sample.value != 0 {
		t.Fatalf("idle CPU = %+v", sample)
	}
	if sample := cpuRate(cpuTicks{15, 25, 1}, cpuTicks{15, 25, 1}); sample.valid {
		t.Fatalf("no CPU interval = %+v", sample)
	}
	last := diskSample{at: now, read: 10, write: 20, device: 1}
	current := diskSample{at: now.Add(2 * time.Second), read: 6_000_010, write: 20, device: 1}
	read, write := diskRates(last, current)
	if !read.valid || read.value != 3 || !write.valid || write.value != 0 {
		t.Fatalf("read/write = %+v / %+v", read, write)
	}
	current.read = 0
	if read, write := diskRates(last, current); read.valid || !write.valid {
		t.Fatalf("counter reset = %+v / %+v", read, write)
	}
	current.device++
	if read, write := diskRates(last, current); read.valid || write.valid {
		t.Fatalf("volume change = %+v / %+v", read, write)
	}
	if decimal(reading{}, " MB/s") != "—" || decimal(measured(0), " MB/s") != "0.0 MB/s" {
		t.Fatal("missing and measured zero have the same display")
	}
}

func TestTokenWindowsDoNotMixConcurrentRequests(t *testing.T) {
	now := time.Now()
	s := tokenSampler{}
	snap := func(seconds int, turns ...liveTurn) tokenSnapshot {
		return tokenSnapshot{at: now.Add(time.Duration(seconds) * time.Second), busy: len(turns) > 0, turns: turns}
	}
	// A count is not a rate without elapsed time.
	_, live, mean := s.update(snap(0, liveTurn{id: "A", started: 1, tokens: 10}))
	if mean.valid || live.valid {
		t.Fatalf("one count is not a window: %+v %+v", live, mean)
	}
	// A newer turn must not inherit the previous turn's rate.
	id, live, mean := s.update(snap(2, liveTurn{id: "A", started: 1, tokens: 70}, liveTurn{id: "B", started: 2, tokens: 5}))
	if id != "B" || mean.valid || live.valid {
		t.Fatalf("new turn inherited a previous rate: %s %+v %+v", id, live, mean)
	}
	// A window without growth is a measured zero, not a missing reading.
	id, live, mean = s.update(snap(4, liveTurn{id: "A", started: 1, tokens: 100}, liveTurn{id: "B", started: 2, tokens: 5}))
	if id != "B" || !mean.valid || mean.value != 0 || !live.valid || live.value != 0 {
		t.Fatalf("zero-token window: %s %+v %+v", id, live, mean)
	}
	// Each request keeps its own window; the readings follow the newest turn.
	id, live, mean = s.update(snap(6, liveTurn{id: "A", started: 1, tokens: 120}))
	if id != "A" || mean.value != 110.0/6 || live.value != 10 {
		t.Fatalf("per-request rates: %s %+v %+v", id, live, mean)
	}
	// A finished round keeps its final mean until the next round; the live
	// speed stops with the task.
	output, ms := int64(120), 4000.0
	done := snap(8)
	done.completed = []finishedTurn{{ID: "A", Output: &output, MS: &ms}}
	if id, live, mean := s.update(done); id != "A" || mean.value != 30 || live.valid {
		t.Fatalf("completed round lost its final mean: %s %+v %+v", id, live, mean)
	}
	if id, live, mean := s.update(snap(9)); id != "A" || live.valid || !mean.valid || mean.value != 30 {
		t.Fatal("idle mean expired")
	}
	// A busy engine without an attributable turn is a task without output:
	// live speed is an explicit zero and the old mean is cleared.
	busy := snap(10)
	busy.busy = true
	busy.completed = done.completed
	if id, live, mean := s.update(busy); id != "" || !live.valid || live.value != 0 || mean.valid {
		t.Fatalf("task without output: %s %+v %+v", id, live, mean)
	}
	if id, live, mean := s.update(done); id != "" || live.valid || mean.valid {
		t.Fatalf("old completion returned after a new pending round: %s %+v %+v", id, live, mean)
	}
	// A completed total may supply a mean, but never a live speed.
	done.completed[0].ID = "C"
	if id, live, mean := s.update(done); id != "C" || !mean.valid || live.valid {
		t.Fatalf("a completed total may supply a mean, but never a live speed: %s %+v %+v", id, live, mean)
	}
}

func TestEngineMetricAdapters(t *testing.T) {
	var engineMode atomic.Value
	engineMode.Store("strata")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("metrics request missing bearer")
		}
		engine := engineMode.Load().(string)
		switch {
		case engine == "strata" && r.URL.Path == "/v1/telemetry":
			fmt.Fprint(w, `{"sampled_at":103,"model":{"id":"strata"},"work":{"active":1,"slots_effective":1,"requests":[{"id":"st","state":"admitted","queued_at":100,"first_engine_token_s":1}]},"activity":{"events":[{"request_id":"st","event":"first_token","at":101}]},"rates":{"output_tokens_server_counter":321},"totals":{"output_tokens":300},"recent":[{"id":"old","output_tokens":10,"decode_ms":250}]}`)
		case r.URL.Path == "/metrics" && engine == "basalt":
			fmt.Fprint(w, `{"engine":{"model":"basalt"},"live":{"state":"generating"},"requests":[{"id":"r_0001","time":100.5,"decode_tok_s":56}]}`)
		case r.URL.Path == "/slots" && engine == "basalt":
			fmt.Fprint(w, `[{"state":"decoding","started":101.5,"generated":36},{"state":"prefill","started":102.5,"generated":0}]`)
		case r.URL.Path == "/metrics" && engine == "basalt-idle":
			fmt.Fprint(w, `{"engine":{"model":"basalt"},"live":{"state":"idle"},"requests":[{"id":"r_0002","time":101.5,"decode_tok_s":60}]}`)
		case r.URL.Path == "/metrics" && engine == "basalt-queued":
			fmt.Fprint(w, `{"engine":{"model":"basalt"},"live":{"state":"idle","queued":2},"requests":[]}`)
		case r.URL.Path == "/metrics" && engine == "legacy":
			fmt.Fprint(w, `{"engine":{"model":"legacy"},"live":{"state":"idle"},"requests":[{"id":"old","output_tokens":4,"decode_ms":200}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	_, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	s := tokenSampler{}
	strata := s.read(port, "fixture", false)
	if strata.model != "strata" || len(strata.turns) != 1 || strata.turns[0].tokens != 21 ||
		strata.turns[0].mean.value != 10 || len(strata.completed) != 1 || strata.completed[0].mean().value != 40 {
		t.Fatalf("Strata snapshot: %+v", strata)
	}
	engineMode.Store("basalt")
	basalt := s.read(port, "fixture", true)
	if basalt.model != "basalt" || len(basalt.turns) != 1 || basalt.turns[0].id != "101.5" ||
		len(basalt.completed) != 1 || basalt.completed[0].ID != "100.5" || basalt.completed[0].mean().value != 56 {
		t.Fatalf("Basalt snapshot: %+v", basalt)
	}
	engineMode.Store("basalt-idle")
	done := s.read(port, "fixture", true)
	if done.busy || len(done.completed) != 1 || done.completed[0].ID != basalt.turns[0].id {
		t.Fatalf("completed Basalt request cannot be matched to its slot: %+v", done)
	}
	engineMode.Store("basalt-queued")
	queued := s.read(port, "fixture", true)
	if !queued.busy || len(queued.turns) != 0 {
		t.Fatalf("queued Basalt task is not an output-less running task: %+v", queued)
	}
	engineMode.Store("legacy")
	legacy := s.read(port, "fixture", false)
	if !s.legacyStrata || len(legacy.turns) != 0 || len(legacy.completed) != 1 || legacy.completed[0].mean().value != 20 {
		t.Fatalf("legacy snapshot: %+v", legacy)
	}
}

func TestResourceSamplerUsesLiveRunAndClearsOnStop(t *testing.T) {
	root := t.TempDir()
	b := backend{script: filepath.Join(root, "backend", "launcher.py")}
	id := "0123456789abcdef0123456789abcdef"
	key := strings.Repeat("b", 43)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/metrics" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Errorf("unexpected metrics request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"engine":{"model":"fixture"},"live":{"state":"idle"},"requests":[{"time":100.5,"decode_tok_s":37.2}]}`)
	}))
	defer server.Close()
	fixtureFile(t, b.stateDir(), "active.json", `{"run":"`+id+`"}`)
	run := filepath.Join(b.stateDir(), id)
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","backend":"basalt","port":%d}`,
		server.Listener.Addr().(*net.TCPAddr).Port))
	fixtureFile(t, run, "api.key", key)
	weights := fixtureFile(t, run, "weights.gguf", "empty fixture")
	fixtureFile(t, run, "config.json", `{"models":[{"model":"weights.gguf","alias":"fixture"}]}`)
	lock, err := tryStateLock(filepath.Join(run, "live.lock"), true)
	if err != nil || lock == nil {
		t.Fatalf("supervisor lock: %v", err)
	}
	defer lock.Close()
	sampler := resourceSampler{}
	active := sampler.sample(b, model{Source: filepath.Join(root, "other.json")})
	if !active.mean.valid || active.mean.value != 37.2 || active.live.valid ||
		!strings.HasPrefix(active.diskKey, run+"\x00"+weights) {
		t.Fatalf("active resource sample: %+v", active)
	}
	fixtureFile(t, run, "stop", "")
	stopping := sampler.sample(b, model{})
	if stopping.mean.valid || stopping.live.valid || stopping.diskKey != active.diskKey {
		t.Fatalf("stopping resource sample: %+v", stopping)
	}
	lock.Close()
	stopped := sampler.sample(b, model{})
	if stopped.diskState != "未选" || stopped.diskKey != "" || stopped.mean.valid || stopped.live.valid ||
		regular(b.script) {
		t.Fatalf("stopped resource sample: %+v", stopped)
	}
}

func TestResourceControlsFitAt96And120DPI(t *testing.T) {
	for _, dpi := range []int{80, 96, 120, 144} {
		t.Run(strconv.Itoa(dpi), func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			a := application{dpi: dpi, controls: make(map[int]control)}
			previous := app
			app = &a
			defer func() { app = previous }()
			a.instance, _, _ = kernel.NewProc("GetModuleHandleW").Call(0)
			hwnd, _, err := createWindow.Call(0, str("STATIC"), str("Resource layout fixture"), 0,
				0, 0, uintptr(a.px(760)), uintptr(a.px(540)), 0, 0, a.instance, 0)
			if hwnd == 0 {
				t.Fatal(err)
			}
			a.hwnd = hwnd
			a.createStyle()
			defer a.deleteStyle()
			defer user.NewProc("DestroyWindow").Call(hwnd)
			if err := a.buildControls(); err != nil {
				t.Fatal(err)
			}
			a.page = homePage
			a.backend = backend{script: filepath.Join(t.TempDir(), "launcher.py")}
			testUnloadStates(t, &a)
			a.choices = homeChoices{Schema: 1, Mode: autoMode}
			a.model = serviceStatus{Phase: "ready", Model: "running"}
			a.library.Models = []model{{Name: "pending", Engine: "strata", Version: "0.1.77", Source: filepath.Join(t.TempDir(), "model.json")}}
			a.engines = []installation{{Engine: "basalt", Version: "0.7.1"}, {Engine: "strata", Version: "0.1.74"}}
			a.renderModels()
			for _, id := range []int{textChoice, engineChoice, modeChoice} {
				sel := uintptr(1)
				if id == engineChoice {
					sel = 2
				}
				send.Call(a.controls[id].handle, 0x14e, sel, 0)
				a.command(id, 1)
			}
			saved, err := readChoices(a.backend.stateDir())
			if err != nil || saved.Mode != sharedMode || saved.Version != "0.1.74" || saved.Source != a.library.Models[0].Source ||
				a.library.Models[0].Version != "0.1.77" || a.model.Model != "running" || a.page != homePage ||
				regular(filepath.Join(a.backend.stateDir(), "last-ready.json")) {
				t.Fatal("home choice did not stay independent")
			}
			assertResourceTextFits(t, a.controls[quickLoad].handle, a.font, "一键加载")
			assertResourceTextFits(t, a.controls[quickClean].handle, a.small, "立即清理")
			assertResourceTextFits(t, a.controls[cacheAfterToggle].handle, a.font, "卸载后清理：未知")
			assertResourceTextFits(t, a.controls[lastReadyText].handle, a.small, "暂无可恢复的就绪记录 · 请在模型库选择配置和版本")
			bounds := func(id int) (r rect) {
				user.NewProc("GetWindowRect").Call(a.controls[id].handle, pointer(&r))
				return r
			}
			imageStatus := bounds(imageModelStatus)
			for _, id := range []int{imageChoice, comfyChoice, modeChoice} {
				if imageStatus.Top <= bounds(id).Bottom {
					t.Fatalf("image status %v overlaps selector %d: %v", imageStatus, id, bounds(id))
				}
			}
			if imageStatus.Left != bounds(imageChoice).Left || imageStatus.Right >= bounds(imageAdvanced).Left ||
				imageStatus.Bottom >= bounds(resourceName).Top {
				t.Fatal("image status must align with the image selectors and stay below the text card")
			}
			for _, value := range []string{
				"●  ComfyUI 便携组件缺失", "●  按需可用 · WAI v17",
				"●  图片资源释放中… · WAI v17", "●  上次图片任务失败 · WAI v17",
			} {
				assertResourceTextFits(t, a.controls[imageModelStatus].handle, a.small, value)
			}
			preload, after, admin := bounds(cacheToggle), bounds(cacheAfterToggle), bounds(cacheAdminButton)
			if after.Left <= preload.Right || after.Top != preload.Top || admin.Left <= after.Right ||
				bounds(234).Top <= after.Bottom || bounds(cacheStatus).Top <= bounds(234).Bottom ||
				bounds(cacheStatus).Bottom-bounds(cleanCache).Top > int32(a.px(160-52-8)) {
				t.Fatal("cleanup controls must share a row and leave room below both lines")
			}
			switchButton, load, unload, clean := bounds(engineChoice), bounds(quickLoad), bounds(stopModel), bounds(quickClean)
			if bounds(imageChoice).Top <= clean.Bottom || bounds(imageChoice).Left != bounds(textChoice).Left ||
				bounds(comfyChoice).Top != bounds(imageChoice).Top || bounds(modeChoice).Right >= bounds(imageAdvanced).Left ||
				bounds(imageChoice).Right >= bounds(comfyChoice).Left || bounds(modeChoice).Bottom >= bounds(resourceName).Top ||
				switchButton.Bottom >= bounds(modelStatus).Top {
				t.Fatalf("inline selections overlap: %v %v %v %v %v %v", bounds(textChoice), switchButton, bounds(modelStatus), bounds(imageChoice), bounds(modeChoice), unload)
			}
			if switchButton.Top != load.Top || load.Top != unload.Top ||
				switchButton.Right >= load.Left || load.Right >= unload.Left {
				t.Fatal("model controls must share a row in switch, load, unload order")
			}
			for _, pair := range [][2]int{{textAdvanced, modelStatus}, {imageAdvanced, imageModelStatus}} {
				button, line := bounds(pair[0]), bounds(pair[1])
				delta := button.Top + button.Bottom - line.Top - line.Bottom
				if delta < -2 || delta > 2 || button.Right != unload.Right || line.Right >= button.Left {
					t.Fatalf("inline status alignment: %v %v %v", button, line, unload)
				}
			}
			if clean.Left != load.Left || clean.Right != load.Right || clean.Top <= unload.Bottom || bounds(lastReadyText).Top <= clean.Bottom ||
				bounds(modelStatus).Right >= clean.Left ||
				bounds(textChoice).Right >= switchButton.Left {
				t.Fatal("cleanup must sit below unload without overlapping model text")
			}
			dc, _, _ := user.NewProc("GetDC").Call(hwnd)
			defer user.NewProc("ReleaseDC").Call(hwnd, dc)
			gdi.NewProc("SelectObject").Call(dc, a.small)
			report := "部分清理完成 · 部分区域或卷未完成\n系统可用内存 10240.0 → 8192.0 MiB（-2048.0 MiB，含其他活动影响）"
			note := bounds(homeCacheStatus)
			client := rect{Right: note.Right - note.Left}
			user.NewProc("DrawTextW").Call(dc, str(report), ^uintptr(0), pointer(&client), 0x400|0x10|0x800)
			if client.Bottom > note.Bottom-note.Top || client.Right > note.Right-note.Left {
				t.Fatalf("cleanup report exceeds homepage control: %+v", client)
			}
			for _, sample := range []resourceSample{
				{gpuState: "NVML失败", diskState: "计数不可用"},
				{gpuState: "无 NVIDIA", diskState: "未选"},
				{volume: "挂载卷", read: measured(12345), write: measured(0), live: measured(1200), mean: measured(200)},
				{ram: measured(11 * (1 << 30)), ramTotal: 48 << 30, vram: measured(0), vramTotal: 16 << 30},
			} {
				a.renderResources(sample)
				for i := range resourceRows {
					if sample.volume != "" && (i == 4 || i == 5) {
						continue // Long mount names are ellipsized in the mini cards.
					}
					assertResourceTextFits(t, a.controls[resourceName+i].handle, a.small, controlValue(a.controls[resourceName+i].handle))
				}
				for _, i := range []int{0, 1, 2, 6, 7} {
					h := a.controls[resourceValue+i].handle
					assertResourceTextFits(t, h, a.small, controlValue(h))
				}
			}
		})
	}
}

func assertResourceTextFits(t *testing.T, hwnd, font uintptr, value string) {
	t.Helper()
	var bounds rect
	if ok, _, _ := user.NewProc("GetClientRect").Call(hwnd, pointer(&bounds)); ok == 0 {
		t.Fatal("resource control missing")
	}
	dc, _, _ := user.NewProc("GetDC").Call(hwnd)
	defer user.NewProc("ReleaseDC").Call(hwnd, dc)
	selectObject := gdi.NewProc("SelectObject")
	old, _, _ := selectObject.Call(dc, font)
	defer selectObject.Call(dc, old)
	var size point
	if ok, _, _ := gdi.NewProc("GetTextExtentPoint32W").Call(dc, str(value), uintptr(len([]rune(value))), pointer(&size)); ok == 0 {
		t.Fatalf("cannot measure %q", value)
	}
	if size.X > bounds.Right || size.Y > bounds.Bottom {
		t.Errorf("%q: %dx%d exceeds control %dx%d", value, size.X, size.Y, bounds.Right, bounds.Bottom)
	}
}
