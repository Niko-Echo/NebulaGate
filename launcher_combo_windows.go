package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

const (
	comboGetSelection = 0x0147
	comboGetText      = 0x0148
	comboGetTextLen   = 0x0149
	comboGetItemData  = 0x0150
	comboSetItemData  = 0x0151
	comboSetHeight    = 0x0153
)

type comboBoxInfo struct {
	size         uint32
	item, button rect
	buttonState  uint32
	combo, edit  uintptr
	list         uintptr
}

type paintStruct struct {
	dc              uintptr
	erase           int32
	area            rect
	restore, update int32
	reserved        [32]byte
}

var (
	defSubclass    = comctl.NewProc("DefSubclassProc")
	setSubclass    = comctl.NewProc("SetWindowSubclass")
	removeSubclass = comctl.NewProc("RemoveWindowSubclass")
	uiTheme        = syscall.NewLazyDLL("uxtheme.dll")
)

func comboInfo(hwnd uintptr) comboBoxInfo {
	var info comboBoxInfo
	info.size = uint32(unsafe.Sizeof(info))
	user.NewProc("GetComboBoxInfo").Call(hwnd, pointer(&info))
	return info
}

func comboText(hwnd, index uintptr) string {
	if int32(index) < 0 {
		return ""
	}
	n, _, _ := send.Call(hwnd, comboGetTextLen, index, 0)
	if int32(n) <= 0 {
		return ""
	}
	buffer := make([]uint16, int(n)+1)
	send.Call(hwnd, comboGetText, index, pointer(&buffer[0]))
	return syscall.UTF16ToString(buffer)
}

func comboItemColor(hwnd, index, fallback uintptr) uintptr {
	id, _, _ := getDlgCtrlID.Call(hwnd)
	if i := int(id) - engineComboID; i >= 0 && i < len(families) {
		color, _, _ := send.Call(hwnd, comboGetItemData, index, 0)
		if color != 0 && int32(color) != -1 {
			return color
		}
	}
	return fallback
}

func trackControlHover(hwnd uintptr) {
	type trackMouse struct {
		size, flags uint32
		hwnd        uintptr
		hoverTime   uint32
	}
	request := trackMouse{flags: 2, hwnd: hwnd} // TME_LEAVE
	request.size = uint32(unsafe.Sizeof(request))
	user.NewProc("TrackMouseEvent").Call(pointer(&request))
}

func controlHovered(hwnd uintptr) bool {
	var pt point
	if ok, _, _ := user.NewProc("GetCursorPos").Call(pointer(&pt)); ok == 0 {
		return false
	}
	under, _, _ := user.NewProc("WindowFromPoint").Call(uintptr(uint32(pt.X)) | uintptr(uint32(pt.Y))<<32)
	return under == hwnd
}

var launcherButtonProc = syscall.NewCallback(func(hwnd uintptr, code uint32, wp, lp, id, _ uintptr) uintptr {
	switch code {
	case 0x0203: // WM_LBUTTONDBLCLK
		if enabled, _, _ := user.NewProc("IsWindowEnabled").Call(hwnd); enabled == 0 {
			return 0
		}
		// BS_OWNERDRAW sends BN_DOUBLECLICKED on the second press. Let the
		// native button handle it as a press and click only on a valid release.
		code = 0x0201 // WM_LBUTTONDOWN
	case 0x0200: // WM_MOUSEMOVE
		trackControlHover(hwnd)
		fallthrough
	case 0x02a3: // WM_MOUSELEAVE
		user.NewProc("InvalidateRect").Call(hwnd, 0, 0)
	case 0x0082: // WM_NCDESTROY
		removeSubclass.Call(hwnd, id, id)
	}
	r, _, _ := defSubclass.Call(hwnd, uintptr(code), wp, lp)
	return r
})

var launcherComboProc = syscall.NewCallback(func(hwnd uintptr, code uint32, wp, lp, id, _ uintptr) uintptr {
	switch code {
	case 0x0082:
		removeSubclass.Call(hwnd, id, id)
	case 0x0014: // WM_ERASEBKGND: the face covers its entire client area.
		return 1
	case 0x000f: // WM_PAINT
		var paint paintStruct
		dc, _, _ := beginPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		app.paintComboFace(hwnd, dc)
		endPaint.Call(hwnd, uintptr(unsafe.Pointer(&paint)))
		return 0
	case 0x0317, 0x0318: // WM_PRINT / WM_PRINTCLIENT
		if code == 0x0318 || lp&4 != 0 {
			app.paintComboFace(hwnd, wp)
		}
		return 0
	case 0x0134: // The ComboLBox asks the combo and/or its parent for colors.
		return app.colorControl(wp, lp, code)
	case 0x007b: // WM_CONTEXTMENU (mouse or Shift+F10)
		controlID, _, _ := getDlgCtrlID.Call(hwnd)
		if i := int(controlID) - engineComboID; i >= 0 && i < len(families) {
			app.engineVersionMenu(hwnd, lp, i)
			return 0
		}
	}
	r, _, _ := defSubclass.Call(hwnd, uintptr(code), wp, lp)
	switch code {
	case 0x0200:
		trackControlHover(hwnd)
		fallthrough
	case 0x02a3, 0x0201, 0x0202, 0x020a, 0x0215, // mouse and capture
		0x0007, 0x0008, 0x000a, 0x0030, 0x0100, 0x0102, 0x0104, 0x0128, // focus, enable, font, keys, UI state
		0x0143, 0x0144, 0x014a, 0x014b, 0x014c, 0x014e, 0x014f, comboSetHeight:
		user.NewProc("InvalidateRect").Call(hwnd, 0, 0)
	}
	return r
})

var launcherComboListProc = syscall.NewCallback(func(hwnd uintptr, code uint32, wp, lp, id, _ uintptr) uintptr {
	if code == 0x0082 {
		removeSubclass.Call(hwnd, id, id)
	}
	if code == 0x0014 {
		var area rect
		user.NewProc("GetClientRect").Call(hwnd, pointer(&area))
		user.NewProc("FillRect").Call(wp, pointer(&area), app.input)
		return 1
	}
	r, _, _ := defSubclass.Call(hwnd, uintptr(code), wp, lp)
	switch code {
	case 0x0085, 0x0115, 0x020a, 0x0100, 0x0197: // NC paint, scroll, wheel, key, LB_SETTOPINDEX
		paintPopupChrome(hwnd)
	}
	return r
})

func paintPopupChrome(hwnd uintptr) {
	var bounds rect
	user.NewProc("GetWindowRect").Call(hwnd, pointer(&bounds))
	dc, _, _ := user.NewProc("GetWindowDC").Call(hwnd)
	if dc == 0 {
		return
	}
	defer user.NewProc("ReleaseDC").Call(hwnd, dc)
	frame := rect{Right: bounds.Right - bounds.Left, Bottom: bounds.Bottom - bounds.Top}
	edge := brush(controlEdge)
	user.NewProc("FrameRect").Call(dc, pointer(&frame), edge)
	gdi.NewProc("DeleteObject").Call(edge)

	// Paint over the native scrollbar's pixels. User32 still owns hit testing,
	// thumb tracking and scroll messages, including on systems with light themes.
	type scrollbarInfo struct {
		size                     uint32
		bounds                   rect
		line, thumbTop, thumbEnd int32
		reserved                 int32
		state                    [6]uint32
	}
	var sb scrollbarInfo
	sb.size = uint32(unsafe.Sizeof(sb))
	ok, _, _ := user.NewProc("GetScrollBarInfo").Call(hwnd, 0xfffffffb, pointer(&sb)) // OBJID_VSCROLL
	if ok == 0 || sb.state[0]&0x18000 != 0 || sb.line <= 0 {
		return
	}
	r := sb.bounds
	r.Left, r.Right = r.Left-bounds.Left, r.Right-bounds.Left
	r.Top, r.Bottom = r.Top-bounds.Top, r.Bottom-bounds.Top
	fillColor(dc, r, controlColor)
	if sb.thumbTop < sb.thumbEnd && sb.state[3]&0x18000 == 0 {
		thumb := rect{r.Left + 2, r.Top + sb.thumbTop, r.Right - 2, r.Top + sb.thumbEnd}
		roundBox(dc, thumb, 5, hoverEdge, hoverEdge)
	}
	x := (r.Left + r.Right) / 2
	for _, arrow := range [...]struct{ y, direction int32 }{{r.Top + sb.line/2, -2}, {r.Bottom - sb.line/2, 2}} {
		drawLine(dc, []point{{x - 3, arrow.y}, {x, arrow.y + arrow.direction}, {x + 3, arrow.y}}, secondaryColor)
	}
}

func (a *application) styleCombo(hwnd uintptr, height int) error {
	list := comboInfo(hwnd).list
	if list == 0 {
		return fmt.Errorf("无法获取下拉列表窗口")
	}
	if ok, _, err := setSubclass.Call(hwnd, launcherComboProc, launcherComboProc, 0); ok == 0 {
		return fmt.Errorf("无法绘制下拉框: %w", err)
	}
	if ok, _, err := setSubclass.Call(list, launcherComboListProc, launcherComboListProc, 0); ok == 0 {
		return fmt.Errorf("无法绘制下拉列表: %w", err)
	}
	// Theme the native popup scrollbar where the OS exposes a dark theme.
	uiTheme.NewProc("SetWindowTheme").Call(list, str("DarkMode_Explorer"), 0)
	exStyle, _, _ := user.NewProc("GetWindowLongW").Call(list, ^uintptr(19)) // GWL_EXSTYLE
	if exStyle&0x200 != 0 {                                                  // Remove the sunken client edge; the single popup border is painted above.
		user.NewProc("SetWindowLongW").Call(list, ^uintptr(19), exStyle&^0x200)
		user.NewProc("SetWindowPos").Call(list, 0, 0, 0, 0, 0, 0x237)
	}
	send.Call(hwnd, comboSetHeight, 0, uintptr(a.px(25)))
	// The native control adds padding whose size depends on the active theme.
	var area rect
	user.NewProc("GetClientRect").Call(hwnd, pointer(&area))
	itemHeight, _, _ := send.Call(hwnd, 0x0154, ^uintptr(0), 0) // CB_GETITEMHEIGHT
	padding := int(area.Bottom) - int(int32(itemHeight))
	send.Call(hwnd, comboSetHeight, ^uintptr(0), uintptr(max(1, a.px(height)-padding)))
	return nil
}

func (a *application) paintComboFace(hwnd, dc uintptr) {
	var area rect
	user.NewProc("GetClientRect").Call(hwnd, pointer(&area))
	edge, fg, arrow := controlEdge, textColor, mutedColor
	enabled, _, _ := user.NewProc("IsWindowEnabled").Call(hwnd)
	focus, _, _ := user.NewProc("GetFocus").Call()
	dropped, _, _ := send.Call(hwnd, 0x0157, 0, 0) // CB_GETDROPPEDSTATE
	switch {
	case enabled == 0:
		fg, arrow = mutedColor, hoverEdge
	case focus == hwnd || dropped != 0:
		edge = launcherAccent
	case controlHovered(hwnd):
		edge = hoverEdge
	}
	fillColor(dc, area, cardColor)
	roundBox(dc, area, a.px(12), controlColor, edge)
	x, y := area.Right-int32(a.px(14)), (area.Top+area.Bottom)/2
	dx, dy := int32(a.px(4)), int32(a.px(2))
	drawLine(dc, []point{{x - dx, y - dy}, {x, y + dy}, {x + dx, y - dy}}, arrow)
	area.Left += int32(a.px(10))
	area.Right -= int32(a.px(25))
	index, _, _ := send.Call(hwnd, comboGetSelection, 0, 0)
	drawSingleLine(dc, hwnd, area, comboText(hwnd, index), comboItemColor(hwnd, index, fg), 0)
}

func (a *application) paintComboItem(item *drawItem) {
	if item.state&0x1000 != 0 { // ODS_COMBOBOXEDIT: the face is painted by the subclass.
		user.NewProc("InvalidateRect").Call(item.hwnd, 0, 0)
		return
	}
	area := item.area
	base, fg := controlColor, textColor
	if item.state&1 != 0 {
		base = selectedColor
	}
	if item.state&4 != 0 {
		fg = mutedColor
	}
	fillColor(item.dc, area, base)
	if item.state&0x10 != 0 && item.state&0x200 == 0 {
		edge := brush(launcherAccent)
		user.NewProc("FrameRect").Call(item.dc, pointer(&area), edge)
		gdi.NewProc("DeleteObject").Call(edge)
	}
	area.Left += int32(a.px(10))
	area.Right -= int32(a.px(7))
	index := uintptr(item.itemID)
	drawSingleLine(item.dc, item.hwnd, area, comboText(item.hwnd, index), comboItemColor(item.hwnd, index, fg), 0)
}
