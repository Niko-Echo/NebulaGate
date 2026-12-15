package main

import (
	"testing"
	"time"
)

func TestGameToastBounds(t *testing.T) {
	screen := rect{-1920, -1080, 0, 0}
	for _, tc := range []struct {
		dpi  int
		want rect
	}{
		{96, rect{-124, -1080, 0, -1044}},
		{144, rect{-186, -1080, 0, -1026}},
	} {
		if got := gameToastBounds(screen, tc.dpi); got != tc.want {
			t.Errorf("DPI %d: got %v, want %v", tc.dpi, got, tc.want)
		}
	}
}

// Exercise the popup on the existing private desktop, with the HUD off.
func testNativeGameToast(t *testing.T, a *application, bounds func(uintptr) rect) {
	t.Helper()
	defer a.hideGameToast()
	focus, _, _ := user.NewProc("GetFocus").Call()
	active, _, _ := user.NewProc("GetActiveWindow").Call()
	monitor, _, _ := user.NewProc("MonitorFromWindow").Call(a.hwnd, 2)
	started := time.Now()
	windowProc(a.hwnd, msgGameEntry, monitor, 0)
	h := a.gameToast
	if h == 0 || a.monitor.overlay != 0 {
		t.Fatal("entry must show the toast independently of the HUD")
	}
	if shown, _, _ := user.NewProc("IsWindowVisible").Call(h); shown == 0 {
		t.Fatal("toast is hidden")
	}
	style, _, _ := user.NewProc("GetWindowLongW").Call(h, ^uintptr(19))
	hit, _, _ := send.Call(h, 0x84, 0, 0)
	activate, _, _ := send.Call(h, 0x21, 0, 0)
	if style&overlayStyle != overlayStyle || int32(hit) != -1 || activate != 3 {
		t.Fatal("toast must be click-through, non-activating and excluded from the shell")
	}
	if got, _, _ := user.NewProc("GetFocus").Call(); got != focus {
		t.Fatal("toast took focus")
	}
	if got, _, _ := user.NewProc("GetActiveWindow").Call(); got != active {
		t.Fatal("toast changed the active window")
	}
	if text := controlValue(h); text != "游戏模式" {
		t.Fatalf("unexpected toast text %q", text)
	}
	func() {
		defer physicalCoordinates()()
		screen, ok := monitorScreen(monitor)
		dpi, _, _ := user.NewProc("GetDpiForWindow").Call(h)
		if !ok || bounds(h) != gameToastBounds(screen.screen, max(96, int(dpi))) {
			t.Fatal("toast must sit flush with the monitor's upper-right corner")
		}
	}()
	user.NewProc("UpdateWindow").Call(h)
	if a.dpi == 96 {
		peek := user.NewProc("PeekMessageW")
		var msg message
		for a.gameToast != 0 && time.Since(started) < 6*time.Second {
			if ok, _, _ := peek.Call(pointer(&msg), h, 0x113, 0x113, 1); ok != 0 {
				a.dispatchMessage(&msg)
			} else {
				time.Sleep(10 * time.Millisecond)
			}
		}
		if elapsed := time.Since(started); a.gameToast != 0 || elapsed < 2900*time.Millisecond {
			t.Fatalf("toast did not expire after 3 seconds (elapsed %v)", elapsed)
		}
	} else {
		send.Call(h, 0x113, gameToastTimer, 0)
	}
	if alive, _, _ := user.NewProc("IsWindow").Call(h); alive != 0 {
		t.Fatal("expired toast window remained")
	}
}
