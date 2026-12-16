package main

import (
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func waitLauncherTask(a *application, deadline <-chan time.Time) func() {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if task := a.takeTask(); task != nil {
			return task
		}
		select {
		case <-deadline:
			return nil
		case <-tick.C:
		}
	}
}

func testCapturedCaptionDrag(t *testing.T, a *application) {
	t.Helper()
	h := a.hwnd
	bounds := func() (r rect) {
		getWindowRect.Call(h, pointer(&r))
		return
	}
	original := bounds()
	defer func() {
		a.endCaptionDrag(captionCancelled)
		a.stopUITimers()
		setWindowPos.Call(h, 0, uintptr(original.Left), uintptr(original.Top), 0, 0, captionMoveFlags)
	}()
	var cursor point
	oldCursor := captionCursor
	captionCursor = func() (point, bool) { return cursor, true }
	defer func() { captionCursor = oldCursor }()
	oldScreen := captionScreen
	captionScreen = func(point) (screenInfo, bool) { return screenInfo{}, false }
	defer func() { captionScreen = oldScreen }()

	child := a.controls[navMonitor].handle
	lastCapture := func() uintptr {
		captured, _, _ := getCapture.Call()
		return captured
	}
	getFocus := user.NewProc("GetFocus")
	getActive := user.NewProc("GetActiveWindow")
	getWindow := user.NewProc("GetWindow")
	windowState := func() [4]uintptr {
		focus, _, _ := getFocus.Call()
		active, _, _ := getActive.Call()
		prev, _, _ := getWindow.Call(h, 3) // GW_HWNDPREV
		next, _, _ := getWindow.Call(h, 2) // GW_HWNDNEXT
		return [4]uintptr{focus, active, prev, next}
	}
	initialState := windowState()
	placements, reentered := 0, 0
	observe := syscall.NewCallback(func(hwnd uintptr, code uint32, wp, lp, _, _ uintptr) uintptr {
		if code == 0x0047 { // WM_WINDOWPOSCHANGED
			placements++
			if a.captionDrag.placing {
				// A synchronous move notification must never sample again or write.
				saved := cursor
				cursor.X += 100
				send.Call(hwnd, wmMouseMove, 1, 0)
				cursor = saved
				reentered++
			}
		}
		r, _, _ := defSubclass.Call(hwnd, uintptr(code), wp, lp)
		return r
	})
	if ok, _, err := setSubclass.Call(h, observe, 3, 0); ok == 0 {
		t.Fatal(err)
	}
	defer removeSubclass.Call(h, observe, 3)

	start := func() (rect, point) {
		t.Helper()
		r := bounds()
		press := point{r.Left + 80, r.Top + 12}
		cursor = press
		a.dispatchMessage(&message{hwnd: h, code: wmNCLButtonDown, wparam: htCaption, lparam: 0x77776666, pt: press})
		if lastCapture() != h || !a.captionDrag.captured || a.inSizeMove {
			t.Fatal("caption press did not capture without entering the move")
		}
		return r, press
	}
	check := func(start rect, dx, dy int32) {
		t.Helper()
		want := rect{start.Left + dx, start.Top + dy, start.Right + dx, start.Bottom + dy}
		if got := bounds(); got != want {
			t.Fatalf("window bounds = %+v, want %+v", got, want)
		}
		if got := windowState(); got != initialState {
			t.Fatalf("focus, activation or Z-order changed: %v -> %v", initialState, got)
		}
	}
	move := func() { send.Call(h, wmMouseMove, 1, 0x76544321) }
	peek := user.NewProc("PeekMessageW")
	take := func(code uintptr) (msg message, ok bool) {
		result, _, _ := peek.Call(pointer(&msg), h, code, code, 1)
		return msg, result != 0
	}
	r, press := start()
	cursor.X += a.captionDrag.threshold.X - 1
	move()
	check(r, 0, 0)
	if a.inSizeMove || placements != 0 {
		t.Fatal("sub-threshold jitter started a drag")
	}
	// Cross into negative screen coordinates while retaining the press offset.
	cursor = point{press.X - r.Left - 230, press.Y - r.Top - 150}
	before := time.Now()
	move()
	period := a.dragRate.period(press)
	if next := a.captionDrag.nextMove; next.Before(before.Add(period)) || next.After(time.Now().Add(period)) {
		t.Fatalf("%s Hz: placement deadline outside expected interval", a.dragRate)
	}
	check(r, cursor.X-press.X, cursor.Y-press.Y)
	if !a.inSizeMove || placements != 1 {
		t.Fatal("threshold crossing did not move immediately and suspend UI")
	}
	applied := false
	a.queue(func() { applied = true })
	send.Call(h, msgTask, 0, 0)
	if applied {
		t.Fatal("task ran during the captured move")
	}

	const batches, batchSize = 4, 512
	for i := range batches {
		// Simulate a busy interval deterministically, with a checkpoint at
		// its end. Travel changes on every sample; the queued points lie.
		a.captionDrag.nextMove = time.Now().Add(time.Hour)
		for j := range batchSize {
			if ok, _, err := post.Call(h, wmMouseMove, 1, uintptr(j)|uintptr(batchSize-j)<<16); ok == 0 {
				t.Fatal(err)
			}
		}
		for j := range batchSize {
			msg, ok := take(wmMouseMove)
			if !ok {
				t.Fatalf("backlog drained early at sample %d", j)
			}
			cursor = point{press.X + int32(j) - 650, press.Y - int32(i)*20 - 50}
			if j == batchSize-1 {
				a.captionDrag.nextMove = time.Now()
			}
			a.dispatchMessage(&msg)
		}
		check(r, cursor.X-press.X, cursor.Y-press.Y)
		if placements != i+2 {
			t.Fatalf("batch %d: got %d total placements, want %d", i, placements, i+2)
		}
	}
	// A quiet tail must flush without another move. While the deadline is
	// closed, also simulate delivery of a stale timer from a previous batch.
	a.captionDrag.nextMove = time.Now().Add(time.Hour)
	cursor = point{press.X - 260, press.Y + 130}
	move()
	send.Call(h, 0x0113, timerCaptionDrag, 0)
	if !a.captionDrag.timer || placements != batches+1 {
		t.Fatal("throttled tail did not arm exactly one pending flush")
	}
	a.captionDrag.nextMove = time.Now()
	deadline := time.Now().Add(time.Second)
	for a.captionDrag.timer && time.Now().Before(deadline) {
		if msg, ok := take(0x0113); ok {
			a.dispatchMessage(&msg)
		} else {
			time.Sleep(time.Millisecond)
		}
	}
	check(r, -260, 130)
	if a.captionDrag.timer || placements != batches+2 {
		t.Fatal("quiet tail did not flush from WM_TIMER")
	}
	a.captionDrag.nextMove = time.Now().Add(time.Hour)
	cursor = point{press.X - 290, press.Y + 155}
	move()
	cursor = point{press.X - 310, press.Y + 175}
	send.Call(h, wmLButtonUp, 0, 0x12873456)
	check(r, -310, 175)
	if lastCapture() != 0 || a.captionDrag.captured || a.inSizeMove || placements != batches+3 || reentered != placements {
		t.Fatal("release did not place immediately, end capture, and resume UI")
	}
	if msg, ok := take(msgTask); ok {
		a.dispatchMessage(&msg)
	}
	if !applied {
		t.Fatal("deferred task did not resume")
	}
	t.Logf("%s Hz: %d backlogged moves -> %d placements; quiet tail and release each placed once", a.dragRate, batches*batchSize, batches)

	for _, cancel := range []struct {
		name string
		run  func()
		want uintptr
	}{
		{"Escape in child", func() { a.dispatchMessage(&message{hwnd: child, code: 0x0100, wparam: 0x1b}) }, 0},
		{"capture stolen by child", func() { setCapture.Call(child) }, child},
		{"WM_CANCELMODE", func() { send.Call(h, 0x001f, 0, 0) }, 0},
	} {
		r, press := start()
		cursor = point{press.X - 30, press.Y + 40}
		move()
		check(r, -30, 40)
		a.captionDrag.nextMove = time.Now().Add(time.Hour)
		cursor = point{press.X + 70, press.Y - 95}
		move()
		cancel.run()
		send.Call(h, 0x0113, timerCaptionDrag, 0)
		check(r, 0, 0)
		if a.inSizeMove || a.captionDrag.captured || lastCapture() != cancel.want {
			t.Fatalf("%s: capture or UI suspension was not cleaned up", cancel.name)
		}
		if cancel.want != 0 {
			releaseCapture.Call()
		}
	}
}

func testCaptionActivation(t *testing.T, a *application) {
	t.Helper()
	var bounds rect
	getWindowRect.Call(a.hwnd, pointer(&bounds))
	// A partially overlapping, ordinary top-level window on the same
	// private desktop. Neither window is permanently topmost.
	other, _, err := createWindow.Call(0, str("STATIC"), str("overlapping fixture"), windowStyle,
		uintptr(bounds.Left+160), uintptr(bounds.Top), 280, 220, 0, 0, a.instance, 0)
	if other == 0 {
		t.Fatal(err)
	}
	defer destroyWindow.Call(other)
	show.Call(other, 5)
	setActive := user.NewProc("SetActiveWindow")
	setActive.Call(other)
	getActive := user.NewProc("GetActiveWindow")
	getWindow := user.NewProc("GetWindow")
	assertActiveAbove := func(stage string, active, behind uintptr) {
		t.Helper()
		got, _, _ := getActive.Call()
		prev := behind
		for prev != 0 && prev != active {
			prev, _, _ = getWindow.Call(prev, 3) // GW_HWNDPREV
		}
		if got != active || prev == 0 {
			t.Fatalf("%s: expected %#x active and above %#x; active=%#x, above=%v", stage, active, behind, got, prev != 0)
		}
	}
	assertActiveAbove("setup", other, a.hwnd)
	if result, _, _ := send.Call(a.hwnd, wmMouseActivate, a.hwnd, wmNCLButtonDown<<16|htCaption); result != 1 {
		t.Fatalf("WM_MOUSEACTIVATE = %d, want MA_ACTIVATE without eating the press", result)
	}
	// Windows can deny SetForegroundWindow on a non-input desktop.
	// In that case model the activation User32 performs for MA_ACTIVATE
	// before it delivers the caption press.
	raised, _, _ := setForegroundWindow.Call(a.hwnd)
	active, _, _ := getActive.Call()
	if raised == 0 || active != a.hwnd {
		t.Log("private desktop denied foreground activation; applying MA_ACTIVATE on the owning thread")
		setActive.Call(a.hwnd)
	} else {
		setActive.Call(other)
	}
	// SendMessage returns MA_ACTIVATE to us, not to the input manager.
	// Apply it locally as User32 would before delivering the press. A
	// non-input desktop cannot rely on foreground-stealing permission.
	user.NewProc("SetActiveWindow").Call(a.hwnd)

	press := point{bounds.Left + 80, bounds.Top + 10}
	oldCursor := captionCursor
	captionCursor = func() (point, bool) { return press, true }
	defer func() {
		a.endCaptionDrag(captionCancelled)
		captionCursor = oldCursor
	}()
	// Deliver the press directly to the app loop, without desktop input.
	a.dispatchMessage(&message{hwnd: a.hwnd, code: wmNCLButtonDown, wparam: htCaption, pt: press})
	assertActiveAbove("caption press", a.hwnd, other)
	if !a.captionDrag.captured {
		t.Fatal("activation consumed the caption press")
	}
	send.Call(a.hwnd, wmLButtonUp, 0, 0)
	var after rect
	getWindowRect.Call(a.hwnd, pointer(&after))
	exStyle, _, _ := user.NewProc("GetWindowLongW").Call(a.hwnd, ^uintptr(19)) // GWL_EXSTYLE (-20)
	if after != bounds || a.captionDrag.captured || a.inSizeMove || exStyle&8 != 0 {
		t.Fatal("stationary caption click moved the launcher, left drag state, or made it topmost")
	}
	setActive.Call(other)
	assertActiveAbove("reactivation", other, a.hwnd)
	t.Log("MA_ACTIVATE preserved the caption press and allowed subsequent reactivation")
}

func TestCaptionDock(t *testing.T) {
	info := screenInfo{
		screen: rect{-1920, -1080, 0, 0},
		work:   rect{-1870, -1040, -40, -60},
	}
	size := point{780, 580}
	for _, tt := range []struct {
		name                 string
		cursor, target, want point
	}{
		{"left monitor edge", point{-1920, -650}, point{-2000, -660}, point{-1870, -660}},
		{"right work edge", point{-41, -500}, point{-121, -510}, point{-820, -640}},
		{"top preserved x", point{-960, -1040}, point{-1040, -1050}, point{-1040, -1040}},
		{"top left", point{-1919, -1079}, point{-2000, -1090}, point{-1870, -1040}},
		{"top right", point{-1, -1080}, point{-81, -1090}, point{-820, -1040}},
		{"bottom left", point{-1868, -1}, point{-1948, -11}, point{-1870, -640}},
		{"bottom right", point{-42, -61}, point{-122, -71}, point{-820, -640}},
		{"bottom alone", point{-960, -1}, point{-1040, -11}, point{-1040, -11}},
		{"interior", point{-960, -500}, point{-1040, -510}, point{-1040, -510}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := captionDock(tt.target, tt.cursor, size, info, 12); got != tt.want {
				t.Errorf("dock = %+v, want %+v", got, tt.want)
			}
		})
	}
	target := point{-2000, -1090}
	for _, tooLarge := range []point{{1900, 580}, {780, 1000}} {
		if got := captionDock(target, point{-1919, -1079}, tooLarge, info, 12); got != target {
			t.Errorf("oversized window docked at %+v", got)
		}
	}
}

func testCaptionDockRelease(t *testing.T, a *application) {
	t.Helper()
	// Check the real Win32 lookup on this desktop before supplying a
	// deterministic two-monitor layout for the drag sequence.
	primary, ok := captionScreen(point{})
	if !ok || primary.screen.Left != 0 || primary.screen.Top != 0 || primary.screen.Right <= 0 || primary.screen.Bottom <= 0 {
		t.Fatalf("MonitorFromPoint at the primary origin: %+v, success=%v", primary, ok)
	}
	h := a.hwnd
	bounds := func() (r rect) { getWindowRect.Call(h, pointer(&r)); return }
	original := bounds()
	oldCursor, oldScreen := captionCursor, captionScreen
	oldRate, oldRefresh := a.dragRate, captionRefresh
	a.dragRate = dragAuto
	var queries []point
	captionRefresh = func(p point) uint32 {
		queries = append(queries, p)
		if p.X < 0 {
			return 250
		}
		return 125
	}
	defer func() {
		a.dragRate, captionRefresh = oldRate, oldRefresh
		a.endCaptionDrag(captionCancelled)
		a.stopUITimers()
		captionCursor, captionScreen = oldCursor, oldScreen
		setWindowPos.Call(h, 0, uintptr(original.Left), uintptr(original.Top), 0, 0, captionMoveFlags)
	}()
	var cursor point
	captionCursor = func() (point, bool) { return cursor, true }
	lookups := 0
	captionScreen = func(release point) (screenInfo, bool) {
		lookups++
		if release.X >= 0 {
			return screenInfo{screen: rect{0, 0, 1920, 1080}, work: rect{0, 0, 1920, 1040}}, true
		}
		return screenInfo{screen: rect{-1920, -1080, 0, 0}, work: rect{-1870, -1040, 0, 0}}, true
	}
	size := point{original.Right - original.Left, original.Bottom - original.Top}
	grab := point{223, 13}
	start := func(r rect) {
		t.Helper()
		cursor = point{r.Left + grab.X, r.Top + grab.Y}
		a.dispatchMessage(&message{hwnd: h, code: wmNCLButtonDown, wparam: htCaption, pt: cursor})
		if !a.captionDrag.captured {
			t.Fatal("caption drag did not capture")
		}
	}
	check := func(want point) {
		t.Helper()
		if got := bounds(); got != (rect{want.X, want.Y, want.X + size.X, want.Y + size.Y}) {
			t.Fatalf("bounds = %+v, want origin %+v and size %+v", got, want, size)
		}
	}
	move := func(p point) {
		cursor = p
		send.Call(h, wmMouseMove, 1, 0)
		check(point{cursor.X - grab.X, cursor.Y - grab.Y})
	}
	assertEnded := func(wantLookups int) {
		t.Helper()
		if capture, _, _ := getCapture.Call(); capture != 0 || a.captionDrag.captured || a.inSizeMove || lookups != wantLookups {
			t.Fatalf("drag not cleanly ended or unexpected snap lookups: %d, want %d", lookups, wantLookups)
		}
	}

	start(original)
	firstPress := cursor
	move(point{800, 240})
	cursor = point{-1920, -1080} // Only the latest sample at button-up is over the second monitor.
	send.Call(h, wmLButtonUp, 0, 0)
	docked := point{-1870, -1040}
	check(docked)
	assertEnded(1)
	if len(queries) != 1 || queries[0] != firstPress {
		t.Fatalf("expected only the origin refresh lookup, got %v", queries)
	}

	start(bounds())
	if len(queries) != 2 || queries[1] != cursor || a.captionDrag.period != 4*time.Millisecond {
		t.Fatal("new press did not adopt the second monitor's rate")
	}
	move(point{-1400, -700})
	a.captionDrag.nextMove = time.Now().Add(time.Hour)
	cursor = point{-1, -1}
	send.Call(h, wmMouseMove, 1, 0)
	a.dispatchMessage(&message{hwnd: h, code: 0x0100, wparam: 0x1b}) // Escape.
	send.Call(h, 0x0113, timerCaptionDrag, 0)
	check(docked)
	assertEnded(1)

	start(bounds())
	move(point{900, 490})
	send.Call(h, wmLButtonUp, 0, 0)
	check(point{900 - grab.X, 490 - grab.Y})
	assertEnded(2)
	t.Log("release docked on the negative-coordinate monitor; Escape restored the dock and the next drag kept its new grab offset")
}

func testBusyNativeMove(t *testing.T, a *application) {
	const (
		wmTimer      = 0x0113
		wmButtonUp   = 0x0202
		wmSysCommand = 0x0112
		scMove       = 0xf010
		probeTimer   = 99
		samples      = 96
	)
	bounds := func(h uintptr) (r rect) {
		getWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
		return
	}
	c := defaultMonitor()
	c.Overlay, c.Position = true, 1
	old := a.monitor.settings.Swap(&c)
	defer a.monitor.settings.Store(old)
	a.updateOverlay()
	defer a.hideOverlay()
	hud := a.monitor.overlay
	if hud == 0 {
		t.Fatal("HUD did not initialize")
	}
	initialHUD, initialWindow := bounds(hud), bounds(a.hwnd)
	restoreWindow := func() {
		setWindowPos.Call(a.hwnd, 0, uintptr(initialWindow.Left), uintptr(initialWindow.Top), 0, 0, 0x15)
	}
	defer restoreWindow()
	model := a.model
	defer func() { a.model = model; a.renderStatus() }()
	status := a.controls[modelStatus].handle
	initialStatus := controlValue(status)
	var applied []int
	a.queue(func() {
		a.model = serviceStatus{Phase: "ready", Model: "busy drag fixture"}
		a.renderStatus()
	})

	// Enter User32's move loop via the native Move system command on
	// the private, non-input desktop. Only target these HWNDs with messages.
	produced := make(chan struct{})
	entered, exited, probed, moved, frozen, producerFinished := false, false, false, false, false, false
	var ticksDuringMove int
	hudMoved := false
	observe := syscall.NewCallback(func(h uintptr, code uint32, wp, lp, id, _ uintptr) uintptr {
		if h == hud {
			if code == 0x0046 && a.inSizeMove { // WM_WINDOWPOSCHANGING
				hudMoved = true
			}
		} else {
			switch {
			case code == wmEnterSizeMove:
				entered = true
				r, _, _ := defSubclass.Call(h, uintptr(code), wp, lp)
				go func() {
					for i := range samples {
						a.queue(func() { applied = append(applied, i) })
					}
					close(produced)
				}()
				setWindowTimer.Call(h, probeTimer, 650, 0)
				return r
			case code == wmExitSizeMove:
				exited = true
			case code == wmTimer && wp == probeTimer:
				killWindowTimer.Call(h, probeTimer)
				probed = a.inSizeMove
				select {
				case <-produced:
					producerFinished = true
				default:
				}
				// Model status and HUD position both have pending changes.
				next := c
				next.Position = 4
				a.monitor.settings.Store(&next)
				a.updateOverlay()
				for _, timer := range launcherTimers {
					windowProc(h, wmTimer, timer.id, 0) // Simulate a stale WM_TIMER.
				}
				frozen = len(applied) == 0 && bounds(hud) == initialHUD && controlValue(status) == initialStatus
				moved = true
				for _, delta := range []point{{16, 12}, {-5, 22}, {27, 9}} {
					x, y := initialWindow.Left+delta.X, initialWindow.Top+delta.Y
					setWindowPos.Call(h, 0, uintptr(x), uintptr(y), 0, 0, 0x15)
					b := bounds(h)
					moved = moved && b.Left == x && b.Top == y &&
						b.Right-b.Left == initialWindow.Right-initialWindow.Left &&
						b.Bottom-b.Top == initialWindow.Bottom-initialWindow.Top
				}
				post.Call(h, wmButtonUp, 0, 0)
				return 0
			case code == wmTimer && a.inSizeMove:
				ticksDuringMove++
			}
		}
		r, _, _ := defSubclass.Call(h, uintptr(code), wp, lp)
		return r
	})
	for _, h := range []uintptr{a.hwnd, hud} {
		if ok, _, err := setSubclass.Call(h, observe, 2, 0); ok == 0 {
			t.Fatal(err)
		}
		defer removeSubclass.Call(h, observe, 2)
	}
	a.startUITimers()
	defer a.stopUITimers()
	watchdog := time.AfterFunc(3*time.Second, func() {
		post.Call(a.hwnd, 0x001f, 0, 0) // WM_CANCELMODE
		post.Call(a.hwnd, wmButtonUp, 0, 0)
	})
	user.NewProc("SetActiveWindow").Call(a.hwnd)
	send.Call(a.hwnd, wmSysCommand, scMove, 0)
	if !watchdog.Stop() {
		t.Error("native move needed the watchdog to exit")
	}
	killWindowTimer.Call(a.hwnd, probeTimer)
	if !entered || !exited || !probed || a.inSizeMove {
		t.Fatalf("native move loop: entered=%v exited=%v timer in loop=%v paused=%v", entered, exited, probed, a.inSizeMove)
	}
	if !producerFinished || !moved || !frozen || hudMoved || ticksDuringMove != 0 {
		t.Errorf("move: producer finished=%v moved=%v UI frozen=%v HUD repositioned=%v live UI timers=%d",
			producerFinished, moved, frozen, hudMoved, ticksDuringMove)
	}
	peek := user.NewProc("PeekMessageW")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (len(applied) < samples || bounds(hud) == initialHUD) {
		var msg message
		if ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1); ok != 0 {
			a.dispatchMessage(&msg)
		} else {
			time.Sleep(time.Millisecond)
		}
	}
	if len(applied) != samples {
		t.Errorf("resumed %d of %d queued completions", len(applied), samples)
	}
	for i, n := range applied {
		if i != n {
			t.Fatalf("completion %d applied at position %d", n, i)
		}
	}
	if a.monitor.overlay != hud || bounds(hud) == initialHUD || controlValue(status) == initialStatus {
		t.Error("HUD position and model status did not refresh after the move")
	}
	t.Logf("SC_MOVE with HUD: %d UI timer ticks inside loop; %d queued completions replayed", ticksDuringMove, len(applied))
}

func testLauncherMove(t *testing.T, a *application) {
	t.Helper()
	draws := 0
	observe := syscall.NewCallback(func(h uintptr, code uint32, wp, lp, id, data uintptr) uintptr {
		if code == 0x002b { // WM_DRAWITEM
			draws++
		}
		r, _, _ := defSubclass.Call(h, uintptr(code), wp, lp)
		return r
	})
	for _, h := range []uintptr{a.hwnd, a.homeView} {
		if ok, _, err := setSubclass.Call(h, observe, 1, 0); ok == 0 {
			t.Fatal(err)
		}
		defer removeSubclass.Call(h, observe, 1)
	}
	// Move the HWND on the private desktop without feeding global input.
	bounds := func(h uintptr) (r rect) {
		user.NewProc("GetWindowRect").Call(h, pointer(&r))
		return
	}
	before, viewport := bounds(a.hwnd), bounds(a.homeView)
	source := a.controls[modeChoice].handle
	popup := comboInfo(source).list
	move := user.NewProc("SetWindowPos")
	for _, delta := range []point{{12, 7}, {-3, 19}, {0, 0}} {
		x, y := delta.X, delta.Y
		if ok, _, err := move.Call(a.hwnd, 0, uintptr(before.Left+x), uintptr(before.Top+y), 0, 0, 0x15); ok == 0 {
			t.Fatal(err)
		}
		if bounds(a.hwnd) != (rect{before.Left + x, before.Top + y, before.Right + x, before.Bottom + y}) ||
			bounds(a.homeView) != (rect{viewport.Left + x, viewport.Top + y, viewport.Right + x, viewport.Bottom + y}) {
			t.Fatal("move changed window size or child offset")
		}
		if visible, _, _ := user.NewProc("IsWindowVisible").Call(popup); visible != 0 {
			t.Fatal("move showed a closed combo popup")
		}
		draws = 0
		user.NewProc("SetCapture").Call(a.hwnd)
		a.renderStatus()
		if capture, _, _ := user.NewProc("GetCapture").Call(); capture != a.hwnd {
			t.Error("status refresh released main window capture")
		}
		user.NewProc("ReleaseCapture").Call()
		if draws != 0 {
			t.Errorf("unchanged status refresh painted %d items synchronously", draws)
		}
	}
	model := a.model
	a.model = serviceStatus{Phase: "ready", Model: "fixture"}
	a.renderStatus()
	if got := controlValue(a.controls[modelStatus].handle); got != "●  "+phaseLabel("ready")+" · fixture" {
		t.Errorf("changed status did not reach the control: %q", got)
	}
	a.model = model
	a.renderStatus()

	// Erase can be sent synchronously by User32; the client background
	// should only draw in the paint path. Use a memory bitmap, not a capture.
	for _, h := range []uintptr{a.hwnd, a.homeView} {
		dc, pixel, release := comboPaintSurface(t, h, a.px(760), a.px(540))
		sentinel := rgb(255, 0, 255)
		fillColor(dc, rect{Right: 1, Bottom: 1}, sentinel)
		send.Call(h, 0x0014, dc, 0) // WM_ERASEBKGND
		if pixel(0, 0) != sentinel {
			t.Errorf("window %#x drew its background synchronously during erase", h)
		}
		send.Call(h, 0x0318, dc, 0) // WM_PRINTCLIENT
		want := canvasColor
		if h == a.hwnd {
			want = chromeColor
		}
		if pixel(0, 0) != want {
			t.Errorf("window %#x did not paint its background", h)
		}
		release()
	}
}
