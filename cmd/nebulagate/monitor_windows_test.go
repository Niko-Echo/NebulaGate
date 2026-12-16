package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Runs on the private desktop at each DPI, painting through the launcher into a bitmap.
func testMonitorPlots(t *testing.T, a *application) {
	t.Helper()
	dc, pixel, release := comboPaintSurface(t, a.hwnd, a.px(760), a.px(540))
	defer release()
	history := a.resourceView.history
	defer func() { a.resourceView.history = history }()
	px := func(n int) int32 { return int32(a.px(n)) }
	checkPixel := func(x, y int32, want uintptr) {
		t.Helper()
		if got := pixel(x, y); got != want {
			t.Fatalf("pixel (%d,%d) on page %d: got COLORREF %#06x, want %#06x", x, y, a.page, got, want)
		}
	}
	miniColors := [...]uintptr{launcherAccent, greenColor, amberColor, rgb(139, 92, 246)}
	miniBorders := [...]uintptr{rgb(29, 51, 88), rgb(17, 66, 55), rgb(82, 59, 22), rgb(52, 40, 88)}
	detailBorders := [...]uintptr{rgb(39, 61, 86), rgb(68, 55, 81), rgb(46, 70, 53), rgb(63, 68, 47),
		rgb(81, 67, 46), rgb(83, 55, 54), rgb(60, 58, 85), rgb(59, 56, 87)}
	check := func(parent uintptr, id int, card rect, plot rect, row int, color, edge uintptr, mini bool) {
		t.Helper()
		h := a.controls[id].handle
		var bounds rect
		user.NewProc("GetWindowRect").Call(h, pointer(&bounds))
		user.NewProc("MapWindowPoints").Call(0, parent, pointer(&bounds), 2)
		if bounds != plot || card.Left >= plot.Left || card.Right <= plot.Right || card.Top >= plot.Top || card.Bottom <= plot.Bottom {
			t.Fatalf("plot %d bounds %v, want %v inset within %v", id, bounds, plot, card)
		}
		cardX := (card.Left + card.Right) / 2
		checkPixel(cardX, card.Top, cardEdge)
		checkPixel(cardX, card.Bottom-2, cardColor)
		checkPixel(cardX, card.Bottom-1, cardEdge)
		if pixel(cardX, card.Bottom) == cardEdge {
			t.Fatalf("card %d edge extends below its 80 logical px bounds", id)
		}

		w, hgt := plot.Right-plot.Left, plot.Bottom-plot.Top
		item := drawItem{controlID: uint32(id), hwnd: h, dc: dc, area: rect{Right: w, Bottom: hgt}}
		a.resourceView.history = [resourceRows]resourceHistory{}
		a.paintItem(&item)
		x := w / 2
		checkPixel(x, 0, edge)
		checkPixel(x, hgt-1, edge)
		checkPixel(0, hgt/2, edge)
		checkPixel(w-1, hgt/2, edge)
		checkPixel(x, 1, rgb(18, 20, 26))
		checkPixel(x, hgt-2, rgb(18, 20, 26))
		vertical := rgb(32, 34, 40)
		for col := int32(1); col < w-1; col++ {
			want := slotColor
			if col == w/5 || col == 2*w/5 || col == 3*w/5 || col == 4*w/5 {
				want = vertical
			}
			checkPixel(col, 1, want)
			checkPixel(col, hgt-2, want)
		}
		for i, guide := range [...]uintptr{rgb(37, 39, 44), rgb(51, 53, 58), rgb(37, 39, 44)} {
			y := hgt * int32(i+1) / 4
			checkPixel(x, y, guide)
			checkPixel(x, y+1, rgb(18, 20, 26))
			checkPixel(w/5, y, guide)
		}

		for range historyLength {
			a.resourceView.history[row].push(measured(100))
			if mini {
				a.resourceView.history[row+1].push(measured(0))
			}
		}
		a.paintItem(&item)
		checkPixel(x, 2, color)
		checkPixel(x, 0, edge)
		checkPixel(x, hgt/2, rgb(51, 53, 58))
		for i := int32(1); i <= 4; i++ {
			checkPixel(w*i/5, hgt/2+1, vertical)
		}
		if mini {
			checkPixel(x, hgt-2, resourceColors[row+1])
		}
	}
	a.paintHomeBackground(a.homeView, dc)
	for i, color := range miniColors {
		x := 172 + 144*i
		left, right := px(x)-px(156), px(x+136)-px(156)
		check(a.homeView, resourceGraph+i, rect{left, px(212), right, px(292)},
			rect{px(x+9) - px(156), px(256), px(x+127) - px(156), px(284)}, i*2, color, miniBorders[i], true)
	}
	a.navigate(performancePage)
	defer a.navigate(homePage)
	a.paintBackground(dc)
	for i, color := range resourceColors {
		x, y := 182+276*(i%2), 54+110*(i/2)
		check(a.hwnd, detailGraph+i, rect{px(x), px(y), px(x + 271), px(y + 107)},
			rect{px(x + 9), px(y + 23), px(x + 262), px(y + 103)}, i, color, detailBorders[i], false)
	}
}

// Runs inside testInlineAdvanced's private desktop with both panels expanded.
func testMonitorControls(t *testing.T, a *application, bounds func(uintptr) rect) {
	t.Helper()
	a.sampling = true // drive the existing renderer with fixture samples
	defer func() { a.sampling = false; a.hideOverlay() }()
	a.revealHome(a.controls[resourceGraph+1].handle)
	if a.homeOffset == 0 {
		t.Fatal("fixture did not scroll")
	}
	if a.monitor.overlay != 0 || a.monitor.config() != defaultMonitor() {
		t.Fatal("defaults")
	}
	testNativeGameToast(t, a, bounds)
	click := func(id int) { send.Call(a.controls[id].handle, 0xf5, 0, 0) }
	testMonitorHits(t, a, bounds)
	a.navigate(performancePage)
	click(hardwareToggle)
	if !a.hardwareInfoVisible {
		t.Fatal("hardware details not shown")
	}
	click(hardwareToggle)
	if a.hardwareInfoVisible {
		t.Fatal("plots not restored")
	}
	checkLabels := func(wants [resourceRows]string) {
		t.Helper()
		for i, want := range wants {
			h := a.controls[detailLabel+i].handle
			if got := controlValue(h); got != want {
				t.Fatalf("label %d: got %q, want %q", i, got, want)
			}
			assertResourceTextFits(t, h, a.font, want)
		}
	}
	a.renderResources(resourceSample{cpu: measured(0), gpuState: "无 NVIDIA"})
	checkLabels([resourceRows]string{"CPU   0.0%(—) —", "内存   —", "GPU 0   —(—) —   无 NVIDIA",
		"显存   — 无 NVIDIA", "模型盘读   —", "模型盘写   —", "实时速度   --", "本轮均速   --"})
	testSpeedDisplays(t, a)
	a.renderResources(resourceSample{
		cpu: measured(100), cpuTemperature: measured(105), cpuPower: measured(250),
		gpu: measured(100), temperature: measured(110), power: measured(600),
		gpuName: "NVIDIA GeForce RTX 5090", clock: measured(3000), fan: measured(100),
		ram: measured(1024 << 30), ramTotal: 2048 << 30, vram: measured(24 << 30), vramTotal: 24 << 30,
		read: measured(13500), write: measured(6400), live: measured(128), mean: measured(32),
	})
	checkLabels([resourceRows]string{"CPU   100.0%(105.0°C) 250.0W", "内存   1024/2048 GiB (50.0%)",
		"GPU 0   100.0%(110.0°C) 600.0W", "显存   24.0/24.0 GiB (100.0%)",
		"模型盘读   13500 MB/s", "模型盘写   6400 MB/s", "实时速度   128.0 tok/s", "本轮均速   32.0 tok/s"})
	hInfo := a.controls[gpuInfo].handle
	wantInfo := "NVIDIA GeForce RTX 5090   3000 MHz   风扇 100.0%"
	if got := controlValue(hInfo); got != wantInfo {
		t.Fatalf("GPU info: got %q, want %q", got, wantInfo)
	}
	assertResourceTextFits(t, hInfo, a.small, wantInfo)
	for i, want := range []float64{13500, 13500, 128, 128} {
		if got := a.graphScale(i + 4); got != want {
			t.Fatalf("graph scale %d: got %v, want %v", i+4, got, want)
		}
	}
	// BM_CLICK itself focuses its button. Establish that focus before testing
	// the effects of creating and repositioning the popup.
	user.NewProc("SetFocus").Call(a.controls[overlayToggle].handle)
	focus, _, _ := user.NewProc("GetFocus").Call()
	active, _, _ := user.NewProc("GetActiveWindow").Call()
	click(overlayToggle)
	h := a.monitor.overlay
	if h == 0 {
		t.Fatal("overlay creation")
	}
	for i := range positions {
		combo := a.controls[overlayPosition].handle
		send.Call(combo, 0x14e, uintptr(i), 0)
		send.Call(a.hwnd, 0x111, 1<<16|overlayPosition, combo)
		user.NewProc("UpdateWindow").Call(h)
		style, _, _ := user.NewProc("GetWindowLongW").Call(h, ^uintptr(19))
		hitCode, _, _ := send.Call(h, 0x84, 0, 0)
		activate, _, _ := send.Call(h, 0x21, 0, 0)
		if style&overlayStyle != overlayStyle || int32(hitCode) != -1 || activate != 3 || a.monitor.overlay != h {
			t.Fatal("overlay flags", style, hitCode, activate)
		}
		if current, _, _ := user.NewProc("GetFocus").Call(); current != focus {
			t.Fatal("overlay took focus", current, focus, h)
		}
		if current, _, _ := user.NewProc("GetActiveWindow").Call(); current != active || current == h {
			t.Fatal("activation changed")
		}
		func() {
			defer physicalCoordinates()()
			info, ok := foregroundScreen(h)
			if !ok {
				t.Fatal("no fixture monitor")
			}
			dpi, _, _ := user.NewProc("GetDpiForWindow").Call(h)
			dc, _, _ := gdi.NewProc("CreateCompatibleDC").Call(0)
			defer gdi.NewProc("DeleteDC").Call(dc)
			margin := int32((&application{dpi: int(dpi)}).px(4))
			c := a.monitor.config()
			cells := a.monitor.cells(c, reading{}, time.Now())
			layout := layoutStrip(dc, int(dpi), c, info.screen.Right-info.screen.Left-2*margin, cells)
			defer gdi.NewProc("DeleteObject").Call(layout.font)
			if i == 0 {
				info.work = info.screen
			}
			if got := bounds(h); got != overlayBounds(info.work, margin, i, layout.size) && got != overlayBounds(info.screen, margin, i, layout.size) {
				t.Fatal("wrong overlay bounds", got, info, dpi, i)
			}
		}()
		var persisted monitorState
		persisted.load(a.backend.stateDir())
		if c := persisted.config(); !c.Overlay || c.Position != i {
			t.Fatal("position not persisted", c)
		}
	}
	click(overlayToggle)
	if alive, _, _ := user.NewProc("IsWindow").Call(h); alive != 0 {
		t.Fatal("overlay remained")
	}
	click(stripOpen)
	testStripControls(t, a)
	testHUDGameControls(t, a, click)
	click(stripBack)
	if a.page != performancePage {
		t.Fatal("strip back")
	}
	click(perfGame)
	for _, id := range []int{473, 474, 475, 476, 477, 478, 479, 480, 481, 482, 483, 484, 485, 486, 487, 488, gameStatus} {
		h := a.controls[id].handle
		font, _, _ := send.Call(h, 0x31, 0, 0)
		assertResourceTextFits(t, h, font, controlValue(h))
	}
	send.Call(a.controls[gameMode].handle, 0x14e, gamePerformance, 0)
	a.text(gameField, "23")
	a.text(gameField+2, "3072")
	a.text(gameField+3, "1536")
	a.text(gameField+5, "Test.exe")
	click(gameSave)
	var saved monitorState
	saved.load(a.backend.stateDir())
	if c := saved.config(); c != a.monitor.config() || c.Mode != gamePerformance || c.Percent != 23 ||
		c.DedicatedMiB != 3072 || c.MiB != 1536 || c.Include != "Test.exe" {
		t.Fatal(c)
	}
	click(perfBack)
}

func testSpeedDisplays(t *testing.T, a *application) {
	t.Helper()
	now := time.Now()
	for _, tc := range []struct {
		name       string
		live, mean reading
		home, hud  [2]string
	}{
		{"missing", reading{}, reading{}, [2]string{"--", "--"}, [2]string{"--", "--"}},
		{"pending", measured(0), reading{}, [2]string{"0.0 tok/s", "--"}, [2]string{"0", "--"}},
		{"idle after output", reading{}, measured(32), [2]string{"--", "32.0 tok/s"}, [2]string{"--", "32.0"}},
		{"measured zero", measured(0), measured(0), [2]string{"0.0 tok/s", "0.0 tok/s"}, [2]string{"0", "0"}},
	} {
		a.renderResources(resourceSample{tokenAt: now, live: tc.live, mean: tc.mean})
		hud := a.monitor.cells(defaultMonitor(), reading{}, now)
		for i, want := range tc.home {
			if got := controlValue(a.controls[resourceValue+6+i].handle); got != want {
				t.Errorf("%s: home speed %d = %q, want %q", tc.name, i, got, want)
			}
			if got, label := controlValue(a.controls[detailLabel+6+i].handle), resourceNames[6+i]+"   "+want; got != label {
				t.Errorf("%s: detail speed %d = %q, want %q", tc.name, i, got, label)
			}
			if got := hud[i].number; got != tc.hud[i] {
				t.Errorf("%s: HUD speed %d = %q, want %q", tc.name, i, got, tc.hud[i])
			}
		}
	}
	hud := a.monitor.cells(defaultMonitor(), reading{}, now.Add(staleRate+time.Second))
	if hud[0].number != "--" || hud[1].number != "0" {
		t.Fatal("stale HUD live rate did not expire independently of the mean", hud[:2])
	}
}

func testHUDGameControls(t *testing.T, a *application, click func(int)) {
	t.Helper()
	now := time.Now()
	c := a.monitor.config()
	c.Mode, c.Overlay = gameOff, true
	if !a.saveMonitor(c) || a.monitor.overlay == 0 {
		t.Fatal("fixture HUD should be visible before confirmation")
	}
	g := gameDetection{since: now}
	a.monitor.game.Store(&g)
	a.updateOverlay()
	if a.monitor.overlay != 0 || a.monitor.resourceGameBusy() {
		t.Fatal("confirmed game must hide HUD without activating resource mode")
	}
	click(overlayGameToggle)
	var saved monitorState
	saved.load(a.backend.stateDir())
	if a.monitor.overlay == 0 || saved.config().HideHUDInGame {
		t.Fatal("manual hide-toggle change must show HUD and persist")
	}
	click(overlayGameToggle)
	a.monitor.game.Store(&gameDetection{until: now.Add(time.Minute)})
	a.updateOverlay()
	if a.monitor.overlay != 0 {
		t.Fatal("cooldown must keep HUD hidden")
	}
	a.monitor.game.Store(&gameDetection{until: now})
	a.updateOverlay()
	if a.monitor.overlay == 0 {
		t.Fatal("enabled HUD must return after cooldown")
	}
	a.monitor.game.Store(&g)
	a.updateOverlay()
	click(overlayToggle)
	a.monitor.game.Store(nil)
	a.updateOverlay()
	if a.monitor.overlay != 0 || a.monitor.config().Overlay {
		t.Fatal("manual HUD off during game must survive recovery")
	}
}

func TestLegacyMonitorSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "monitor.json"), []byte(`{"Overlay":true,"Position":4,"Percent":23,"MiB":1536,"Mode":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	var m monitorState
	m.load(dir)
	if c := m.config(); !c.valid() || !c.Overlay || !c.HideHUDInGame || c.Position != 4 ||
		c.Mode != gameOff || c.Percent != 23 || c.MiB != 1536 || c.DedicatedMiB != 2048 {
		t.Fatal(c)
	}
}

func testMonitorHits(t *testing.T, a *application, bounds func(uintptr) rect) {
	t.Helper()
	wasSampling := a.sampling
	a.sampling = true
	defer func() { a.sampling = wasSampling }()
	v := bounds(a.homeView)
	hit := func(x, y int32, want uintptr) {
		packed := uintptr(uint32(x-v.Left)) | uintptr(uint32(y-v.Top))<<32
		child, _, _ := user.NewProc("ChildWindowFromPointEx").Call(a.homeView, packed, 1)
		if child != want {
			t.Fatalf("hit %x expected %x at %d,%d", child, want, x, y)
		}
		b := bounds(child)
		lp := uintptr(x-b.Left) | uintptr(y-b.Top)<<16
		send.Call(child, 0x201, 1, lp)
		send.Call(child, 0x202, 0, lp)
		if a.page != performancePage || !a.navActive(navMonitor) || a.navActive(navHome) {
			t.Fatal("target did not open performance", child)
		}
		send.Call(a.controls[perfBack].handle, 0xf5, 0, 0)
		if a.page != homePage {
			t.Fatal("back")
		}
	}
	for _, group := range []struct{ base, count int }{{resourceGraph, resourceRows / 2}, {resourceName, resourceRows}, {resourceValue, resourceRows}} {
		for i := range group.count {
			h := a.controls[group.base+i].handle
			r := bounds(h)
			hit((r.Left+r.Right)/2, (r.Top+r.Bottom)/2, h)
		}
	}
	tx, im := a.expandedHeights()
	top := v.Top + int32(a.px(resourceTop+tx+im)-a.homeOffset)
	for _, x := range []int{resourceLeft, resourceLeft + resourceWidth, 454, 603, 737} {
		hit(v.Left+int32(a.px(x)-a.px(homeLeft)), top+1, a.homeView)
	}
	for _, step := range []struct{ id, page, active int }{
		{navMonitor, performancePage, navMonitor}, {perfGame, gamePage, navMonitor},
		{gameBack, performancePage, navMonitor}, {navLibrary, libraryPage, navLibrary}, {navHome, homePage, navHome},
	} {
		send.Call(a.controls[step.id].handle, 0xf5, 0, 0)
		if a.page != step.page || !a.navActive(step.active) {
			t.Fatalf("click %d: page %d, want %d with highlight %d", step.id, a.page, step.page, step.active)
		}
	}
}

func TestGameCountersAndTiming(t *testing.T) {
	c := defaultMonitor().gameConfig
	noReading := func() int { return -1 }
	m := map[uint32]processGPU{}
	mergeCounter(m, "pid_10_luid_x_engtype_3D", 99, true)
	mergeCounter(m, "pid_1_luid_x_engtype_VideoDecode", 100, true)
	mergeCounter(m, "pid_1_luid_x_engtype_3D", 14, true)
	mergeCounter(m, "pid_1_luid_y_engtype_3D", 12, true)
	mergeCounter(m, "pid_1_luid_x", 1<<30, false)
	if c.heavy(m[1], noReading) || !c.heavy(m[10], noReading) {
		t.Fatal(m)
	}
	mergeCounter(m, "pid_1_luid_y_engtype_3D", 15, true)
	if !c.heavy(m[1], noReading) {
		t.Fatal(m)
	}
	for _, tc := range []struct {
		name string
		gpu  processGPU
		free int
		want bool
	}{
		{"no counters", processGPU{}, 0, false},
		{"3D only", processGPU{threeD: measured(15)}, -1, true},
		{"dedicated only", processGPU{dedicated: measured(2048 << 20)}, -1, true},
		{"under dedicated", processGPU{dedicated: measured((2048 << 20) - 1)}, 1024, false},
		{"pressure at threshold", processGPU{dedicated: measured(1024 << 20)}, 1023, true},
		{"pressure at measured zero", processGPU{dedicated: measured(1024 << 20)}, 0, true},
		{"free exactly 1 GiB", processGPU{dedicated: measured(1024 << 20)}, 1024, false},
		{"free unavailable", processGPU{dedicated: measured(1024 << 20)}, -1, false},
		{"below pressure threshold", processGPU{dedicated: measured((1024 << 20) - 1)}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.heavy(tc.gpu, func() int { return tc.free }); got != tc.want {
				t.Fatal(got, tc.want)
			}
		})
	}
	if !knownGame(`D:\Steam\steamapps\common\PEAK\PEAK.exe`) {
		t.Fatal("peak")
	}
	c.Include = "game.exe;excluded.exe"
	c.Exclude = "EXCLUDED.exe"
	for _, name := range []string{"chrome.exe", "vlc.exe", "explorer.exe", "python.exe", "excluded.exe"} {
		if _, blocked := c.identity(name); !blocked {
			t.Fatal(name)
		}
	}
	if yes, _ := c.identity("Game.exe"); !yes {
		t.Fatal("include")
	}
	r := rect{-1920, 0, 0, 1080}
	if !coversScreen(r, r) || coversScreen(rect{-1920, 0, 0, 1040}, r) {
		t.Fatal("borderless")
	}
	g := gameWatch{cfg: c}
	now := time.Now()
	// Replay the missed foreground game's measured 2% / 4899 MiB, assuming
	// the fullscreen and D3D gates pass. It must take the unknown-game path.
	const missed = `D:\Steam\steamapps\common\PUKEY\Binaries\Win64\PUKEY_GODDESS_SHOT_TRICK-Win64-Shipping.exe`
	const pid = 58160
	mergeCounter(m, "pid_58160_luid_x_engtype_3D", 2, true)
	mergeCounter(m, "pid_58160_luid_x", 4899<<20, false)
	explicit, blocked := c.identity(missed)
	if explicit || blocked {
		t.Fatal("expected unknown and eligible")
	}
	match := c.heavy(m[pid], func() int {
		t.Fatal("direct dedicated threshold must not need free VRAM")
		return -1
	})
	if g.observe(now, pid, match) || g.observe(now.Add(4*time.Second), pid, match) || !g.observe(now.Add(5*time.Second), pid, match) {
		t.Fatal("missed game should confirm only after sustain")
	}
	p, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	g.process = p
	c.Mode = gameOff
	if busy, entered := g.sample(c, true); !busy || entered != 0 {
		t.Fatal("tracked process should stay busy without another entry on focus or mode changes")
	}
	g.exited(now)
	if !g.observe(now.Add(14*time.Second), 0, false) || g.observe(now.Add(15*time.Second), 0, false) {
		t.Fatal("cooldown")
	}
	if busy, entered := g.sample(c, false); busy || entered != 0 {
		t.Fatal("off")
	}
}

func TestGameRecovery(t *testing.T) {
	for _, test := range []string{"performance", "balanced", "manual", "failure", "idle", "pending", "cleanup-failed"} {
		t.Run(test, func(t *testing.T) {
			snap := elasticFixture(t)
			snap.epoch = slots.epoch.Load()
			snap.live = test != "idle"
			on := true
			c := defaultMonitor().gameConfig
			if test == "balanced" {
				c.Mode = gameBalanced
			}
			s := imageSupervisor{app: &application{backend: backend{script: filepath.Join(t.TempDir(), "launcher.py")}}, ctx: context.Background(),
				gameBusy: func() bool { return on }, snapshotActive: func() imageSnapshot { return snap }}
			settings := defaultMonitor()
			settings.gameConfig = c
			s.app.monitor.settings.Store(&settings)
			s.app.monitor.game.Store(&gameDetection{since: time.Now(), epoch: snap.epoch})
			stop, clean, restore, reserve, reset := 0, 0, 0, 0, 0
			s.stopModel = func(imageSnapshot) (bool, error) {
				stop++
				if test == "failure" {
					return false, errors.New("fixture")
				}
				return true, nil
			}
			s.gameCleanup = func(imageSnapshot) string {
				clean++
				if test == "cleanup-failed" {
					return "failed"
				}
				return "ok"
			}
			s.restoreModel = func(old imageSnapshot, stopped bool, j *imageJob) {
				if old.run != snap.run || !stopped {
					t.Fatal(old)
				}
				restore++
				j.Restored = true
			}
			s.resize = func(_ imageSnapshot, v any) error {
				if v == nil {
					reset++
				} else {
					reserve++
				}
				return nil
			}
			if test == "pending" {
				s.pending = &recovery{snap: snap, stopped: true}
			}
			job := imageJob{Schema: 1, ID: strings.Repeat("b", 32), Phase: "running"}
			if err := writeImageJob(s.stateDir(), job); err != nil {
				t.Fatal(err)
			}
			s.schedule()
			if stop+clean+restore+reserve+reset != 0 || s.handledGame != (gameAction{}) {
				t.Fatal("active job interrupted")
			}
			job.Phase = "completed"
			if err := writeImageJob(s.stateDir(), job); err != nil {
				t.Fatal(err)
			}
			slots.requests.RLock()
			s.schedule()
			slots.requests.RUnlock()
			if stop+clean+restore+reserve+reset != 0 {
				t.Fatal("stream interrupted")
			}
			s.schedule()
			s.schedule()
			if restore+reset != 0 {
				t.Fatal("early restore")
			}
			if test == "manual" {
				slots.manual()()
			}
			on = false
			s.schedule()
			s.schedule()
			got := [5]int{stop, clean, restore, reserve, reset}
			want := map[string][5]int{"performance": {1, 1, 1, 0, 0}, "cleanup-failed": {1, 1, 1, 0, 0}, "manual": {1, 1, 0, 0, 0}, "failure": {1, 0, 0, 0, 0}, "balanced": {0, 0, 0, 1, 1}, "pending": {0, 0, 1, 0, 0}}[test]
			if got != want {
				t.Fatal(got, want)
			}
		})
	}
}

func TestMachinePDH(t *testing.T) {
	if os.Getenv("MONITOR_PDH_CHECK") != "1" {
		t.Skip("opt-in passive counter read")
	}
	var q gpuQuery
	defer q.close()
	q.collect(time.Now())
	time.Sleep(1100 * time.Millisecond)
	engines, memory, both := 0, 0, 0
	for _, v := range q.collect(time.Now()) {
		if v.threeD.valid {
			engines++
		}
		if v.dedicated.valid {
			memory++
		}
		if v.threeD.valid && v.dedicated.valid {
			both++
		}
	}
	t.Logf("PID counts: 3D=%d dedicated=%d paired=%d", engines, memory, both)
	if both == 0 {
		t.Fatal("no paired counters")
	}
}
