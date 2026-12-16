package main

import "syscall"

const (
	advancedHelpID = 241
	helpDrawFlags  = 0x10 | 0x800 | 0x2000 // DT_WORDBREAK | DT_NOPREFIX | DT_EDITCONTROL
)

var comctl = syscall.NewLazyDLL("comctl32.dll")

var advancedHelpProc = syscall.NewCallback(func(hwnd uintptr, code uint32, wp, lp, id, data uintptr) uintptr {
	if code == 0x0084 { // WM_NCHITTEST
		return ^uintptr(0) // HTTRANSPARENT: covered controls still receive the click.
	}
	r, _, _ := comctl.NewProc("DefSubclassProc").Call(hwnd, uintptr(code), wp, lp)
	return r
})

func (a *application) createAdvancedHelp() error {
	h, _, err := createWindow.Call(0, str("STATIC"), 0,
		0x4400000d, 0, 0, 0, 0, a.homeView, advancedHelpID, a.instance, 0) // Child, clip siblings, owner draw.
	if h == 0 {
		return err
	}
	if ok, _, err := comctl.NewProc("SetWindowSubclass").Call(h, advancedHelpProc, 1, 0); ok == 0 {
		return err
	}
	a.helpView = h
	return nil
}

func (a *application) dismissAdvancedHelp() {
	if a.helpPanel != nil {
		a.helpPanel = nil
		show.Call(a.helpView, 0)
	}
}

func (a *application) toggleAdvancedHelp(d *advancedPanel, index int) {
	if a.helpPanel == d && a.helpIndex == index {
		a.dismissAdvancedHelp()
		return
	}
	a.helpPanel, a.helpIndex = d, index
	a.showAdvancedHelp()
}

func (a *application) showAdvancedHelp() {
	d, i := a.helpPanel, a.helpIndex
	if !d.expanded || a.closing {
		a.dismissAdvancedHelp()
		return
	}
	text := parameterHelp(d.fields[i], d.status[i])
	// Work in screen coordinates to intersect the viewport with its parent,
	// then convert back to viewport client coordinates for SetWindowPos.
	client := func(h uintptr) rect {
		var r rect
		user.NewProc("GetClientRect").Call(h, pointer(&r))
		user.NewProc("MapWindowPoints").Call(h, 0, pointer(&r), 2)
		return r
	}
	view, root := client(a.homeView), client(a.hwnd)
	l, t := max(view.Left, root.Left), max(view.Top, root.Top)
	r, b := min(view.Right, root.Right), min(view.Bottom, root.Bottom)
	var icon rect
	user.NewProc("GetWindowRect").Call(d.handles[infoBase+i], pointer(&icon))
	if icon.Right <= l || icon.Left >= r || icon.Bottom <= t || icon.Top >= b {
		a.dismissAdvancedHelp()
		return
	}
	rowTop, rowBottom := icon.Top, icon.Bottom
	rowStart := i - i%2
	for j := rowStart; j < min(rowStart+2, len(d.fields)); j++ {
		for _, base := range []int{labelBase, infoBase, fieldBase} {
			var control rect
			user.NewProc("GetWindowRect").Call(d.handles[base+j], pointer(&control))
			rowTop, rowBottom = min(rowTop, control.Top), max(rowBottom, control.Bottom)
		}
	}
	margin, gap, pad := int32(a.px(6)), int32(a.px(4)), int32(a.px(10))
	top, bottom := t+margin, b-margin
	left, right := l+margin, r-margin
	width := min(int32(a.px(450)), right-left)
	above, below := rowTop-gap-top, bottom-rowBottom-gap
	if width <= pad*2 || max(above, below) <= pad*2 {
		a.dismissAdvancedHelp()
		return
	}
	box := rect{Right: width - pad*2}
	dc, _, _ := user.NewProc("GetDC").Call(a.helpView)
	selectObject := gdi.NewProc("SelectObject")
	old, _, _ := selectObject.Call(dc, a.font)
	user.NewProc("DrawTextW").Call(dc, str(text), ^uintptr(0), pointer(&box), helpDrawFlags|0x400)
	selectObject.Call(dc, old)
	user.NewProc("ReleaseDC").Call(a.helpView, dc)
	height := min(box.Bottom+pad*2, max(above, below))
	x := min(max((icon.Left+icon.Right-width)/2, left), right-width)
	y := rowBottom + gap
	if below < height {
		y = rowTop - gap - height
	}
	setText.Call(a.helpView, str(text))
	user.NewProc("SetWindowPos").Call(a.helpView, 0, uintptr(x-view.Left), uintptr(y-view.Top),
		uintptr(width), uintptr(height), 0x50) // HWND_TOP, SWP_NOACTIVATE | SWP_SHOWWINDOW
}

func (a *application) paintAdvancedHelp(item *drawItem) {
	area := item.area
	fillColor(item.dc, area, cardColor)
	roundBox(item.dc, area, a.px(12), rgb(31, 35, 48), rgb(56, 62, 82))
	pad := int32(a.px(10))
	area.Left, area.Top, area.Right, area.Bottom = area.Left+pad, area.Top+pad, area.Right-pad, area.Bottom-pad
	gdi.NewProc("SetBkMode").Call(item.dc, 1)
	gdi.NewProc("SetTextColor").Call(item.dc, rgb(244, 244, 245))
	selectObject := gdi.NewProc("SelectObject")
	old, _, _ := selectObject.Call(item.dc, a.font)
	user.NewProc("DrawTextW").Call(item.dc, str(controlValue(item.hwnd)), ^uintptr(0), pointer(&area), helpDrawFlags|0x8000)
	selectObject.Call(item.dc, old)
}

func (a *application) isAdvancedInfo(hwnd uintptr) bool {
	id, _, _ := user.NewProc("GetDlgCtrlID").Call(hwnd)
	d := a.panelFor(int(id))
	return d != nil && int(id) >= d.base+infoBase && int(id) < d.base+infoBase+len(d.fields) &&
		d.handles[int(id)-d.base] == hwnd
}
