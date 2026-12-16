package main

import (
	"syscall"
	"unsafe"
)

const (
	gameToastText  = "游戏模式"
	gameToastMS    = 3000
	gameToastTimer = 1 // local to the toast window
)

var gameToastProc = syscall.NewCallback(gameToastWindowProc)

func gameToastBounds(screen rect, dpi int) rect {
	scale := application{dpi: dpi}
	return overlayBounds(screen, 0, 2, point{int32(scale.px(124)), int32(scale.px(36))})
}

func (a *application) showGameToast(monitor uintptr) {
	if a.closing {
		return
	}
	defer physicalCoordinates()()
	info, ok := monitorScreen(monitor)
	if !ok {
		return
	}
	const class = "NativeLauncherGameToast"
	wc := windowClass{procedure: gameToastProc, instance: a.instance, name: utf16(class)}
	wc.size = uint32(unsafe.Sizeof(wc))
	if id, _, err := user.NewProc("RegisterClassExW").Call(pointer(&wc)); id == 0 && err != syscall.Errno(1410) {
		return
	}
	a.hideGameToast()
	screen := info.screen
	h, _, _ := createWindow.Call(overlayStyle, str(class), str(gameToastText), 0x80000000, // WS_POPUP
		uintptr(screen.Right-1), uintptr(screen.Top), 1, 1, 0, 0, a.instance, 0)
	if h == 0 {
		return
	}
	a.gameToast = h
	dpi, _, _ := user.NewProc("GetDpiForWindow").Call(h)
	bounds := gameToastBounds(screen, max(96, int(dpi)))
	layered, _, _ := user.NewProc("SetLayeredWindowAttributes").Call(h, 0, 255, 2) // LWA_ALPHA
	timer, _, _ := user.NewProc("SetTimer").Call(h, gameToastTimer, gameToastMS, 0)
	if layered == 0 || timer == 0 {
		a.hideGameToast()
		return
	}
	shown, _, _ := user.NewProc("SetWindowPos").Call(h, ^uintptr(0), uintptr(bounds.Left), uintptr(bounds.Top),
		uintptr(bounds.Right-bounds.Left), uintptr(bounds.Bottom-bounds.Top), 0x50) // SHOWWINDOW | NOACTIVATE
	if shown == 0 {
		a.hideGameToast()
	}
}

func (a *application) hideGameToast() {
	if h := a.gameToast; h != 0 {
		a.gameToast = 0
		user.NewProc("KillTimer").Call(h, gameToastTimer)
		user.NewProc("DestroyWindow").Call(h)
	}
}

func gameToastWindowProc(h uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case 0x000f: // WM_PAINT
		var paint struct { // PAINTSTRUCT
			dc              uintptr
			erase           int32
			bounds          rect
			restore, update int32
			reserved        [32]byte
		}
		dc, _, _ := user.NewProc("BeginPaint").Call(h, pointer(&paint))
		if dc != 0 {
			paintGameToast(h, dc)
			user.NewProc("EndPaint").Call(h, pointer(&paint))
		}
		return 0
	case 0x0113: // WM_TIMER
		if wp == gameToastTimer && app != nil && app.gameToast == h {
			app.hideGameToast()
			return 0
		}
	}
	return overlayWindowProc(h, msg, wp, lp)
}

func paintGameToast(h, dc uintptr) {
	dpi, _, _ := user.NewProc("GetDpiForWindow").Call(h)
	scale := application{dpi: max(96, int(dpi))}
	px := func(n int) int32 { return int32(scale.px(n)) }
	var client rect
	user.NewProc("GetClientRect").Call(h, pointer(&client))
	black, _, _ := gdi.NewProc("GetStockObject").Call(4) // BLACK_BRUSH
	white, _, _ := gdi.NewProc("GetStockObject").Call(0) // WHITE_BRUSH
	noPen, _, _ := gdi.NewProc("GetStockObject").Call(8) // NULL_PEN
	accent := brush(launcherAccent)
	defer gdi.NewProc("DeleteObject").Call(accent)
	fill := user.NewProc("FillRect")
	fill.Call(dc, pointer(&client), black)
	stripe := rect{0, 0, px(3), client.Bottom}
	square := rect{px(10), px(6), px(34), px(30)}
	fill.Call(dc, pointer(&stripe), accent)
	fill.Call(dc, pointer(&square), accent)

	// White gamepad silhouette with an accent-colored D-pad and two buttons.
	pad := [...]point{
		{px(17), px(12)}, {px(27), px(12)}, {px(30), px(15)},
		{px(32), px(22)}, {px(30), px(24)}, {px(27), px(24)},
		{px(24), px(21)}, {px(20), px(21)}, {px(17), px(24)},
		{px(14), px(24)}, {px(12), px(22)}, {px(14), px(15)},
	}
	selectObject := gdi.NewProc("SelectObject")
	oldBrush, _, _ := selectObject.Call(dc, white)
	oldPen, _, _ := selectObject.Call(dc, noPen)
	gdi.NewProc("Polygon").Call(dc, pointer(&pad[0]), uintptr(len(pad)))
	selectObject.Call(dc, oldPen)
	selectObject.Call(dc, oldBrush)
	for _, mark := range [...]rect{
		{px(17), px(15), px(19), px(21)}, {px(15), px(17), px(21), px(19)},
		{px(24), px(17), px(26), px(19)}, {px(27), px(15), px(29), px(17)},
	} {
		fill.Call(dc, pointer(&mark), accent)
	}

	font := scale.makeFont(16, 600)
	if font != 0 {
		defer gdi.NewProc("DeleteObject").Call(font)
		oldFont, _, _ := selectObject.Call(dc, font)
		defer selectObject.Call(dc, oldFont)
	}
	gdi.NewProc("SetBkMode").Call(dc, 1) // TRANSPARENT
	gdi.NewProc("SetTextColor").Call(dc, rgb(255, 255, 255))
	client.Left = px(43)
	user.NewProc("DrawTextW").Call(dc, str(gameToastText), ^uintptr(0), pointer(&client), 0x824) // NOPREFIX | SINGLELINE | VCENTER
}
