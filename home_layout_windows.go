package main

import (
	"syscall"
	"unsafe"
)

const (
	homeViewClass = "NativeLauncherHomeViewport"
	homeViewID    = 240
	homeLeft      = 156
	homeBottom    = 505 // Leave the status footer fixed below the viewport.
	textCardEnd   = 116
	imageCardTop  = 126
	imageCardEnd  = 202
	gatewayTop    = 296
	gatewayURLTop = 34
	homeContent   = 505
)

type homeItem struct {
	id, x, y int
}

type scrollInfo struct {
	size, mask      uint32
	min, max        int32
	page            uint32
	position, track int32
}

var homeViewProc = syscall.NewCallback(func(hwnd uintptr, code uint32, wp, lp uintptr) uintptr {
	a := app
	switch code {
	case 0x0201: // Gaps and padding are part of the same target as the child statics.
		x, y := int(int16(lp)), int(int16(lp>>16))+a.homeOffset
		text, image := a.expandedHeights()
		top := resourceTop + text + image
		if a.page == homePage && !a.closing && x >= a.px(resourceLeft)-a.px(homeLeft) && x < a.px(resourceLeft+3*resourceStep+resourceWidth)-a.px(homeLeft) && y >= a.px(top) && y < a.px(top+resourceHeight) {
			a.command(resourceGraph, 0)
			return 0
		}
	case 0x0005: // WM_SIZE
		a.dismissAdvancedHelp()
	case 0x0014: // WM_ERASEBKGND: background is drawn in WM_PAINT.
		return 1
	case 0x000f: // WM_PAINT
		var paint paintStruct
		dc, _, _ := beginPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		a.paintHomeBackground(hwnd, dc)
		endPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		return 0
	case 0x0318: // WM_PRINTCLIENT
		a.paintHomeBackground(hwnd, wp)
		return 0
	case 0x0111: // WM_COMMAND
		a.command(int(wp&0xffff), int((wp>>16)&0xffff))
		return 0
	case 0x002b: // WM_DRAWITEM
		if lp != 0 {
			var item drawItem
			copyMemory.Call(uintptr(unsafe.Pointer(&item)), lp, unsafe.Sizeof(item))
			a.paintItem(&item)
		}
		return 1
	case 0x0133, 0x0134, 0x0138:
		return a.colorControl(wp, lp, code)
	case 0x0115: // WM_VSCROLL
		a.scrollHomeBar(hwnd, int(wp&0xffff))
		return 0
	case 0x020a: // WM_MOUSEWHEEL
		if a.homeWheel(wp, lp) {
			return 0
		}
	case advancedObservation:
		if !a.inSizeMove {
			a.textPanel.receiveObservation()
			a.imagePanel.receiveObservation()
		}
		return 0
	}
	r, _, _ := defWindowProc.Call(hwnd, uintptr(code), wp, lp)
	return r
})

func (a *application) createHomeView() error {
	cursor, _, _ := user.NewProc("LoadCursorW").Call(0, 32512)
	wc := windowClass{procedure: homeViewProc, instance: a.instance, cursor: cursor, name: utf16(homeViewClass)}
	wc.size = uint32(unsafe.Sizeof(wc))
	if ok, _, err := user.NewProc("RegisterClassExW").Call(pointer(&wc)); ok == 0 && err != syscall.Errno(1410) {
		return err
	}
	var err error
	// WS_EX_CONTROLPARENT lets IsDialogMessage traverse the viewport's controls.
	a.homeView, _, err = createWindow.Call(0x10000, str(homeViewClass), 0, 0x42200000,
		uintptr(a.px(homeLeft)), 0, uintptr(a.px(760)-a.px(homeLeft)), uintptr(a.px(homeBottom)),
		a.hwnd, homeViewID, a.instance, 0)
	if a.homeView == 0 {
		return err
	}
	return nil
}

func (a *application) panelFor(id int) *advancedPanel {
	// Command IDs outside the Home panels can also be above imagePanelID.
	switch {
	case a.imagePanel.handles[id-imagePanelID] != 0:
		return &a.imagePanel
	case a.textPanel.handles[id-textPanelID] != 0:
		return &a.textPanel
	}
	return nil
}

func (a *application) toggleAdvanced(id int) {
	defer a.batchPageRedraw()()
	d := &a.textPanel
	if id == imageAdvanced {
		d = &a.imagePanel
	}
	d.expanded = !d.expanded
	if d.expanded {
		d.syncBinding()
		a.text(id, "高级 ▴")
		d.refreshObservation()
	} else {
		a.text(id, "高级 ▾")
		focus, _, _ := user.NewProc("GetFocus").Call()
		for _, handle := range d.handles {
			if focus == handle {
				a.focusHome(a.controls[id].handle)
				break
			}
		}
	}
	a.layoutHome()
	if d.expanded {
		a.revealHome(d.handles[presetList])
	}
}

func (a *application) expandedHeights() (text, image int) {
	if a.textPanel.expanded {
		text = a.textPanel.height
	}
	if a.imagePanel.expanded {
		image = a.imagePanel.height
	}
	return
}

func (a *application) layoutHome() {
	a.dismissAdvancedHelp()
	text, image := a.expandedHeights()
	var view rect
	user.NewProc("GetClientRect").Call(a.homeView, pointer(&view))
	info := scrollInfo{mask: 0x07, max: int32(a.px(homeContent+text+image) - 1), page: uint32(view.Bottom)}
	a.homeOffset = min(max(0, a.homeOffset), max(0, int(info.max)+1-int(info.page)))
	info.size, info.position = uint32(unsafe.Sizeof(info)), int32(a.homeOffset)
	user.NewProc("SetScrollInfo").Call(a.homeView, 1, pointer(&info), 1) // SB_VERT

	batch, _, _ := user.NewProc("BeginDeferWindowPos").Call(uintptr(len(a.homeItems)))
	for _, c := range a.homeItems {
		y, visible := c.y, true
		switch {
		case c.id >= imagePanelID:
			y += imageCardEnd + text
			visible = a.imagePanel.expanded
		case c.id >= textPanelID:
			y += textCardEnd
			visible = a.textPanel.expanded
		case y >= imageCardEnd:
			y += text + image
		case y >= imageCardTop:
			y += text
		}
		h := a.controls[c.id].handle
		style, _, _ := user.NewProc("GetWindowLongW").Call(h, ^uintptr(15)) // GWL_STYLE
		shown := style&0x10000000 != 0
		flags := uintptr(0x1d) // NOSIZE | NOZORDER | NOREDRAW | NOACTIVATE
		switch {
		case visible && !shown:
			flags |= 0x40 // SHOWWINDOW
		case !visible && shown:
			flags |= 0x82 // HIDEWINDOW | NOMOVE
		case !visible:
			continue
		}
		batch, _, _ = user.NewProc("DeferWindowPos").Call(batch, h, 0,
			uintptr(a.px(c.x)-a.px(homeLeft)), uintptr(a.px(y)-a.homeOffset), 0, 0, flags)
	}
	user.NewProc("EndDeferWindowPos").Call(batch)
	if !a.batchingPage {
		user.NewProc("RedrawWindow").Call(a.homeView, 0, 0, 0x85) // INVALIDATE | ERASE | ALLCHILDREN
	}
}

func (a *application) scrollHomeTo(offset int) {
	text, image := a.expandedHeights()
	var view rect
	user.NewProc("GetClientRect").Call(a.homeView, pointer(&view))
	offset = min(max(0, offset), max(0, a.px(homeContent+text+image)-int(view.Bottom)))
	if offset != a.homeOffset {
		a.homeOffset = offset
		a.layoutHome()
	}
}

func (a *application) scrollHomeBar(hwnd uintptr, action int) {
	a.dismissAdvancedHelp()
	offset := a.homeOffset
	switch action {
	case 0:
		offset -= a.px(32)
	case 1:
		offset += a.px(32)
	case 2:
		offset -= a.px(homeBottom - 32)
	case 3:
		offset += a.px(homeBottom - 32)
	case 4, 5:
		info := scrollInfo{mask: 0x10}
		info.size = uint32(unsafe.Sizeof(info))
		user.NewProc("GetScrollInfo").Call(hwnd, 1, pointer(&info))
		offset = int(info.track)
	case 6:
		offset = 0
	case 7:
		offset = a.px(homeContent + a.textPanel.height + a.imagePanel.height)
	default:
		return
	}
	a.scrollHomeTo(offset)
}

func (a *application) homeWheel(wp, lp uintptr) bool {
	if a.page != homePage || a.homeView == 0 {
		return false
	}
	var bounds rect
	user.NewProc("GetWindowRect").Call(a.homeView, pointer(&bounds))
	x, y := int32(int16(lp)), int32(int16(lp>>16))
	if x < bounds.Left || x >= bounds.Right || y < bounds.Top || y >= bounds.Bottom {
		return false
	}
	a.dismissAdvancedHelp()
	focus, _, _ := user.NewProc("GetFocus").Call()
	if dropped, _, _ := send.Call(focus, 0x157, 0, 0); dropped != 0 { // CB_GETDROPPEDSTATE
		return false
	}
	a.homeWheelDelta += int(int16(wp >> 16))
	steps := a.homeWheelDelta / 120
	a.homeWheelDelta %= 120
	var lines uint32 = 3
	user.NewProc("SystemParametersInfoW").Call(0x68, 0, pointer(&lines), 0) // SPI_GETWHEELSCROLLLINES
	distance := a.px(20) * int(lines)
	if lines == ^uint32(0) {
		distance = a.px(homeBottom - 32)
	}
	a.scrollHomeTo(a.homeOffset - steps*distance)
	return true
}

func (a *application) revealHome(handle uintptr) {
	if a.page != homePage || handle == 0 {
		return
	}
	if child, _, _ := user.NewProc("IsChild").Call(a.homeView, handle); child == 0 {
		return
	}
	var control, viewport rect
	user.NewProc("GetWindowRect").Call(handle, pointer(&control))
	user.NewProc("GetWindowRect").Call(a.homeView, pointer(&viewport))
	if control.Top < viewport.Top {
		a.scrollHomeTo(a.homeOffset + int(control.Top-viewport.Top))
	} else if control.Bottom > viewport.Bottom {
		a.scrollHomeTo(a.homeOffset + int(control.Bottom-viewport.Bottom))
	}
}

func (a *application) focusHome(handle uintptr) {
	user.NewProc("SetFocus").Call(handle)
	a.revealHome(handle)
}

func (a *application) dispatchMessage(msg *message) {
	if a.captionDrag.captured {
		if msg.code == 0x0100 && msg.wparam == 0x1b { // WM_KEYDOWN, VK_ESCAPE; focus may be a child.
			a.endCaptionDrag(captionCancelled)
			return
		}
		if msg.hwnd == a.hwnd && (msg.code == wmMouseMove || msg.code == wmLButtonUp || msg.code == wmNCLButtonUp) {
			dispatchMessage.Call(uintptr(unsafe.Pointer(msg)))
			return
		}
	}
	focus, _, _ := user.NewProc("GetFocus").Call()
	if a.helpPanel != nil {
		switch msg.code {
		case 0x0100: // WM_KEYDOWN
			if msg.wparam == 0x1b { // Escape
				a.dismissAdvancedHelp()
				return
			}
			if msg.wparam == 9 { // Tab
				a.dismissAdvancedHelp()
			}
		case 0x0201, 0x0203, 0x0204, 0x0207, 0x020b, 0x00a1, 0x00a4, 0x00a7, 0x00ab:
			// Client/nonclient mouse down. Leave the original message in the
			// normal dispatch path, including clicks on native combo arrows.
			if (msg.code != 0x0201 && msg.code != 0x0203) || !a.isAdvancedInfo(msg.hwnd) {
				a.dismissAdvancedHelp()
			}
		case 0x020a, 0x020e: // Mouse wheel in either direction.
			a.dismissAdvancedHelp()
		}
	}
	if msg.hwnd == a.hwnd && msg.code == wmNCLButtonDown && msg.wparam == htCaption && a.beginCaptionDrag(msg.pt) {
		return
	}
	if msg.code == 0x0100 && msg.wparam == 13 && a.isAdvancedInfo(focus) {
		if msg.lparam&(1<<30) == 0 { // Ignore auto-repeat.
			send.Call(focus, 0xf5, 0, 0) // BM_CLICK
		}
		return
	}
	if a.page == homePage && msg.code == 0x100 && (msg.wparam == 0x21 || msg.wparam == 0x22) {
		if dropped, _, _ := send.Call(focus, 0x157, 0, 0); dropped == 0 {
			a.scrollHomeBar(a.homeView, 2+int(msg.wparam-0x21))
			return
		}
	}
	if msg.code == 0x20a && a.homeWheel(msg.wparam, msg.lparam) {
		return
	}
	if done, _, _ := isDialogMessage.Call(a.hwnd, uintptr(unsafe.Pointer(msg))); done == 0 {
		translateMessage.Call(uintptr(unsafe.Pointer(msg)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(msg)))
	}
	if next, _, _ := user.NewProc("GetFocus").Call(); next != focus {
		if d := a.helpPanel; d != nil && next != d.handles[infoBase+a.helpIndex] {
			a.dismissAdvancedHelp()
		}
		a.revealHome(next)
	}
}

func (a *application) paintHomeBackground(hwnd, dc uintptr) {
	var bounds rect
	getClientRect.Call(hwnd, uintptr(unsafe.Pointer(&bounds)))
	fillRect.Call(dc, uintptr(unsafe.Pointer(&bounds)), a.background)
	box := func(x, top, w, bottom, radius int, fill, edge uintptr) {
		r := rect{int32(a.px(x) - a.px(homeLeft)), int32(a.px(top) - a.homeOffset),
			int32(a.px(x+w) - a.px(homeLeft)), int32(a.px(bottom) - a.homeOffset)}
		roundBox(dc, r, a.px(2*radius), fill, edge)
	}
	card := func(x, top, w, bottom int) {
		box(x, top, w, bottom, 8, cardColor, cardEdge)
	}
	separator := func(y int) {
		x := int32(a.px(184) - a.px(homeLeft))
		top := int32(a.px(y) - a.homeOffset)
		fillColor(dc, rect{x, top, int32(a.px(728) - a.px(homeLeft)), top + 1}, cardEdge)
	}
	text, image := a.expandedHeights()
	card(172, 14, 568, textCardEnd+text)
	card(172, imageCardTop+text, 568, imageCardEnd+text+image)
	if text > 0 {
		separator(textCardEnd)
	}
	if image > 0 {
		separator(imageCardEnd + text)
	}
	shift := text + image
	for i := range resourceRows / 2 {
		card(resourceLeft+resourceStep*i, resourceTop+shift, resourceWidth, resourceTop+shift+resourceHeight)
	}
	card(172, gatewayTop+shift, 568, 462+shift)
	for row := range 2 {
		y := gatewayTop + gatewayURLTop + row*36 + shift
		box(184, y, 544, y+30, 6, slotColor, cardEdge)
	}
}
