package main

import "testing"

func testLauncherButtonPaint(t *testing.T, a *application) {
	t.Helper()
	// Use a solid Latin glyph so GetPixel can check the exact text color.
	font, _, _ := gdi.NewProc("CreateFontW").Call(uintptr(-a.px(13)), 0, 0, 0, 700,
		0, 0, 0, 1, 0, 0, 3, 0, str("Segoe UI")) // NONANTIALIASED_QUALITY
	if font == 0 {
		t.Fatal("could not create test font")
	}
	defer gdi.NewProc("DeleteObject").Call(font)
	const interactive = 0x01 | 0x10 | 0x40 // ODS_SELECTED | ODS_FOCUS | ODS_HOTLIGHT
	type palette struct{ fill, border, ink uintptr }
	neutral := palette{rgb(22, 24, 32), rgb(35, 38, 50), rgb(82, 82, 91)}
	red := palette{rgb(220, 38, 38), rgb(220, 38, 38), rgb(255, 255, 255)}
	hotRed := palette{rgb(239, 68, 68), red.border, red.ink}
	for _, id := range []int{quickLoad, startModel, authorize, stopModel, navHome, navLibrary,
		textAdvanced, imageAdvanced, textPanelID + reloadDraft, shareToggle, textPanelID + infoBase, imagePanelID + infoBase} {
		h := a.controls[id].handle
		var area rect
		if ok, _, _ := user.NewProc("GetClientRect").Call(h, pointer(&area)); ok == 0 {
			t.Fatalf("button %d has no client rect", id)
		}
		caption := controlValue(h)
		oldFont, _, _ := send.Call(h, 0x31, 0, 0)
		send.Call(h, 0x30, font, 0)
		probe := "H"
		if id == shareToggle {
			probe = "远程共享：开" // Exercise the status dot as well.
		}
		setText.Call(h, str(probe))
		dc, pixel, release := comboPaintSurface(t, h, int(area.Right), int(area.Bottom))
		parent, _, _ := user.NewProc("GetParent").Call(h)
		item := drawItem{controlType: 4, controlID: uint32(id), hwnd: h, dc: dc, area: area}
		x, y := area.Right/2, area.Bottom/2
		check := func(state uint32, want palette) {
			t.Helper()
			item.state = state
			if ok, _, _ := send.Call(parent, 0x2b, uintptr(id), pointer(&item)); ok != 1 {
				t.Fatalf("button %d: WM_DRAWITEM not handled", id)
			}
			if edge, inside := pixel(x, 0), pixel(x, 1); edge != want.border || inside != want.fill {
				t.Fatalf("button %d state %#x: border %#x, fill %#x", id, state, edge, inside)
			}
			foundInk := false
			for row := int32(1); row < area.Bottom-1; row++ {
				for col := int32(1); col < area.Right-1; col++ {
					color := pixel(col, row)
					if color == want.ink {
						foundInk = true
					} else if color != want.fill && color != want.border && color != cardColor && color != chromeColor {
						t.Fatalf("button %d state %#x: unexpected pixel %#x at %d,%d", id, state, color, col, row)
					}
				}
			}
			if !foundInk {
				t.Fatalf("button %d state %#x: missing text or glyph of color %#x", id, state, want.ink)
			}
		}
		wantDisabled := neutral
		switch id {
		case quickLoad, startModel, authorize, textPanelID + reloadDraft:
			wantDisabled = palette{rgb(23, 37, 68), rgb(30, 58, 110), rgb(107, 135, 184)}
		case stopModel:
			wantDisabled = palette{rgb(42, 22, 27), rgb(69, 31, 38), rgb(142, 87, 96)}
		}
		check(drawDisabled, wantDisabled)
		check(drawDisabled|interactive, wantDisabled)
		if id == stopModel {
			wasEnabled, _, _ := user.NewProc("IsWindowEnabled").Call(h)
			a.enabled(id, true)
			check(0, red)
			check(0x10, red) // Focus keeps the red border.
			check(0x40, hotRed)
			check(interactive, hotRed) // Hover still works after clicking.
			op := a.modelOp
			a.modelOp = &modelOperation{}
			amber := palette{rgb(217, 119, 6), rgb(217, 119, 6), red.ink}
			check(0, amber)
			check(interactive, amber)
			a.modelOp = op

			// The owner-drawn button must repaint when the mouse enters or leaves.
			for _, code := range []uint32{0x0200, 0x02a3} { // WM_MOUSEMOVE, WM_MOUSELEAVE
				user.NewProc("ValidateRect").Call(h, 0)
				a.dispatchMessage(&message{hwnd: h, code: code, lparam: uintptr(x) | uintptr(y)<<16})
				if dirty, _, _ := user.NewProc("GetUpdateRect").Call(h, 0, 0); dirty == 0 {
					t.Fatalf("unload button did not invalidate on mouse message %#x", code)
				}
			}
			a.enabled(id, wasEnabled != 0)
		}
		if id == navHome {
			item.state = interactive
			send.Call(parent, 0x2b, uintptr(id), pointer(&item))
			if pixel(x, 0) != launcherAccent || pixel(x, y) != selectedColor || pixel(2, y) != launcherAccent {
				t.Fatal("enabled active navigation lost its focus edge, selected fill or indicator")
			}
		}
		release()
		setText.Call(h, str(caption))
		send.Call(h, 0x30, oldFont, 0)
	}
}

// Replay the messages User32 delivers for a fast second press on the same
// HWND. The fixture is on a non-input desktop, so no global input is injected.
func launcherButtonMouse(t *testing.T, a *application, hwnd uintptr) func(uint32) {
	t.Helper()
	var area rect
	if ok, _, _ := user.NewProc("GetClientRect").Call(hwnd, pointer(&area)); ok == 0 {
		t.Fatal("missing button")
	}
	center := uintptr(area.Right/2) | uintptr(area.Bottom/2)<<16
	return func(code uint32) {
		a.dispatchMessage(&message{hwnd: hwnd, code: code, wparam: boolWord(code != 0x0202), lparam: center})
	}
}

func testLauncherButtons(t *testing.T, a *application) {
	t.Helper()
	mouse := func(id int) func(uint32) { return launcherButtonMouse(t, a, a.controls[id].handle) }
	click := func(button func(uint32), down uint32) {
		button(down)
		button(0x0202)
	}
	nav := mouse(navMonitor)
	click(nav, 0x0201)
	if a.page != performancePage {
		t.Fatal("sidebar button did not open Monitor")
	}

	defer a.hideOverlay()
	hud := mouse(overlayToggle)
	checkHUD := func(want bool, caption string) {
		t.Helper()
		var saved monitorState
		saved.load(a.backend.stateDir())
		if a.monitor.config().Overlay != want || saved.config().Overlay != want ||
			(a.monitor.overlay != 0) != want || controlValue(a.controls[overlayToggle].handle) != caption {
			t.Fatalf("HUD did not reach %q in memory, on disk and on screen", caption)
		}
	}
	click(hud, 0x0201)
	checkHUD(true, "HUD：开")
	overlay := a.monitor.overlay
	hud(0x0203)
	checkHUD(true, "HUD：开") // The second press alone must not click.
	hud(0x0202)
	checkHUD(false, "HUD：关")
	if alive, _, _ := user.NewProc("IsWindow").Call(overlay); alive != 0 {
		t.Fatal("rapid second click left the HUD window alive")
	}
	a.enabled(overlayToggle, false)
	click(hud, 0x0203)
	checkHUD(false, "HUD：关")
	a.enabled(overlayToggle, true)

	h := a.controls[overlayToggle].handle
	user.NewProc("SetFocus").Call(h)
	a.dispatchMessage(&message{hwnd: h, code: 0x0100, wparam: 32, lparam: 1})
	a.dispatchMessage(&message{hwnd: h, code: 0x0101, wparam: 32, lparam: 0xc0000001})
	checkHUD(true, "HUD：开")
	click(hud, 0x0201)
	checkHUD(false, "HUD：关")

	click(nav, 0x0201)
	nav(0x0203)
	if capture, _, _ := user.NewProc("GetCapture").Call(); capture != a.controls[navMonitor].handle {
		t.Fatal("rapid sidebar press did not enter native button capture")
	}
	nav(0x0202)
	click(mouse(perfBack), 0x0201)
	if a.page != homePage {
		t.Fatal("Monitor back button did not return Home")
	}
	advanced := mouse(textAdvanced)
	click(advanced, 0x0201)
	if !a.textPanel.expanded {
		t.Fatal("first press did not expand advanced controls")
	}
	click(advanced, 0x0203)
	if a.textPanel.expanded {
		t.Fatal("rapid second press did not collapse advanced controls")
	}
}

// Run on the same private desktop as the advanced controls fixture. The
// production launcher and its startup sequence are never invoked.
func testLauncherCombos(t *testing.T, a *application) {
	t.Helper()
	client := func(hwnd uintptr) (r rect) {
		user.NewProc("GetClientRect").Call(hwnd, pointer(&r))
		return
	}
	view := client(a.homeView)
	if window := client(a.hwnd); window.Right != int32(a.px(760)) || window.Bottom != int32(a.px(540)) ||
		view.Right != int32(a.px(760)-a.px(156)) || view.Bottom != int32(a.px(505)) {
		t.Fatalf("client %v, viewport %v at %d DPI", window, view, a.dpi)
	}
	var footerBounds rect
	user.NewProc("GetWindowRect").Call(a.controls[footer].handle, pointer(&footerBounds))
	user.NewProc("MapWindowPoints").Call(0, a.hwnd, pointer(&footerBounds), 2)
	if footerBounds.Top != int32(a.px(506)) || footerBounds.Bottom != int32(a.px(540)) {
		t.Fatalf("fixed footer text bounds: %v", footerBounds)
	}
	for _, id := range []int{textChoice, engineChoice, imageChoice, comfyChoice, modeChoice,
		engineComboID, engineComboID + 1, engineComboID + 2,
		overlayPosition, gameMode, stripChoice, textPanelID + presetList, imagePanelID + presetList} {
		h := a.controls[id].handle
		style, _, _ := user.NewProc("GetWindowLongW").Call(h, ^uintptr(15))
		if style&0x0213 != 0x0213 || comboInfo(h).list == 0 {
			t.Fatalf("combo %d missing native owner-draw list", id)
		}
		height := 30
		if a.controls[id].page == homePage && id >= textPanelID {
			height = 25
		}
		if got := client(h).Bottom; got != int32(a.px(height)) {
			t.Fatalf("combo %d face height = %d, want %d", id, got, a.px(height))
		}
	}
	h := a.controls[modeChoice].handle
	list := comboInfo(h).list
	selection := func() int { return listIndex(h, comboGetSelection) }
	dropped := func() bool {
		r, _, _ := send.Call(h, 0x0157, 0, 0)
		return r != 0
	}
	key := func(v uintptr) {
		a.dispatchMessage(&message{hwnd: h, code: 0x0100, wparam: v, lparam: 1})
		a.dispatchMessage(&message{hwnd: h, code: 0x0101, wparam: v, lparam: 0xc0000001})
	}
	area := client(h)
	dc, pixel, release := comboPaintSurface(t, h, a.px(760), a.px(200))
	defer release()
	user.NewProc("SetFocus").Call(h)
	send.Call(h, 0x0318, dc, 0)
	x, y := area.Right-int32(a.px(14)), area.Bottom/2
	if pixel(0, 0) != cardColor || pixel(x, 5) != controlColor ||
		pixel(x, 0) != launcherAccent || pixel(x, y+int32(a.px(2))) != mutedColor {
		t.Fatalf("focused combo colors: corner %x face %x edge %x arrow %x",
			pixel(0, 0), pixel(x, 5), pixel(x, 0), pixel(x, y+int32(a.px(2))))
	}
	if selection() != 0 {
		t.Fatalf("initial mode selection = %d", selection())
	}
	key(0x28) // Down on a closed combo fires CBN_SELCHANGE.
	if selection() != 1 || a.choices.Mode != sharedMode {
		t.Fatal("keyboard selection did not reach the existing handler")
	}
	key(0x73) // F4 opens.
	if !dropped() {
		t.Fatal("F4 did not open the combo")
	}
	var first, second rect
	send.Call(list, 0x0198, 0, pointer(&first)) // LB_GETITEMRECT
	send.Call(list, 0x0198, 1, pointer(&second))
	send.Call(list, 0x0318, dc, 0)
	if normal, selected := pixel(first.Right-6, (first.Top+first.Bottom)/2), pixel(second.Right-6, (second.Top+second.Bottom)/2); normal != controlColor || selected != selectedColor {
		t.Fatalf("popup row colors: normal %x, selected %x", normal, selected)
	}
	key(0x1b)
	if dropped() || selection() != 1 {
		t.Fatal("Escape did not dismiss the popup and retain the selection")
	}
	mouse := func(target uintptr, code uint32, x, y int32) {
		lp := uintptr(uint16(x)) | uintptr(uint16(y))<<16
		a.dispatchMessage(&message{hwnd: target, code: code, wparam: boolWord(code == 0x0201), lparam: lp})
	}
	mouse(h, 0x0201, x, y)
	mouse(h, 0x0202, x, y)
	if !dropped() {
		t.Fatal("mouse arrow did not open the popup")
	}
	send.Call(list, 0x0198, 0, pointer(&first))
	mouse(list, 0x0200, 8, (first.Top+first.Bottom)/2)
	mouse(list, 0x0201, 8, (first.Top+first.Bottom)/2)
	mouse(list, 0x0202, 8, (first.Top+first.Bottom)/2)
	if dropped() || selection() != 0 || a.choices.Mode != autoMode {
		t.Fatal("mouse selection did not commit through the existing handler")
	}
	a.enabled(modeChoice, false)
	defer a.enabled(modeChoice, true)
	send.Call(h, 0x0318, dc, 0)
	if pixel(x, y+int32(a.px(2))) != hoverEdge || pixel(x, 5) != controlColor {
		t.Fatal("disabled combo face lost its dark palette")
	}
	previous := a.controls[comfyChoice].handle
	user.NewProc("SetFocus").Call(previous)
	a.dispatchMessage(&message{hwnd: previous, code: 0x0100, wparam: 9})
	focus, _, _ := user.NewProc("GetFocus").Call()
	if focus != a.controls[imageAdvanced].handle || selection() != 0 || dropped() {
		t.Fatalf("Tab did not skip disabled combo; focus = %#x", focus)
	}
}

func comboPaintSurface(t *testing.T, hwnd uintptr, width, height int) (uintptr, func(x, y int32) uintptr, func()) {
	t.Helper()
	windowDC, _, _ := user.NewProc("GetDC").Call(hwnd)
	dc, _, _ := gdi.NewProc("CreateCompatibleDC").Call(windowDC)
	bitmap, _, _ := gdi.NewProc("CreateCompatibleBitmap").Call(windowDC, uintptr(width), uintptr(height))
	user.NewProc("ReleaseDC").Call(hwnd, windowDC)
	if dc == 0 || bitmap == 0 {
		t.Fatal("could not create an offscreen paint surface")
	}
	old, _, _ := gdi.NewProc("SelectObject").Call(dc, bitmap)
	release := func() {
		gdi.NewProc("SelectObject").Call(dc, old)
		gdi.NewProc("DeleteObject").Call(bitmap)
		gdi.NewProc("DeleteDC").Call(dc)
	}
	return dc, func(x, y int32) uintptr {
		value, _, _ := gdi.NewProc("GetPixel").Call(dc, uintptr(x), uintptr(y))
		return value
	}, release
}
