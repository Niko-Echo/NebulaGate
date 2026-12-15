package main

import (
	"strings"
	"unsafe"
)

var (
	canvasColor    = rgb(16, 17, 22)
	chromeColor    = rgb(11, 12, 16)
	dividerColor   = rgb(30, 32, 40)
	cardColor      = rgb(22, 24, 32)
	cardEdge       = rgb(35, 38, 50)
	controlColor   = rgb(29, 32, 43)
	controlEdge    = rgb(44, 48, 64)
	hoverEdge      = rgb(59, 65, 84)
	selectedColor  = rgb(27, 34, 52)
	slotColor      = rgb(18, 20, 26)
	primaryColor   = rgb(37, 99, 235)
	textColor      = rgb(244, 244, 245)
	secondaryColor = rgb(161, 161, 170)
	mutedColor     = rgb(113, 113, 122)
	disabledText   = rgb(82, 82, 91)
	greenColor     = rgb(16, 185, 129)
	amberColor     = rgb(245, 158, 11)
	unloadColor    = rgb(220, 38, 38)
	errorColor     = rgb(239, 68, 68)
)

const drawDisabled = 0x0004 // ODS_DISABLED

const (
	sidebarBrandTitle      = 200
	sidebarBrandCenterY    = 32
	sidebarBrandIconLeft   = 18
	sidebarBrandIconSize   = 22
	sidebarBrandIconTop    = sidebarBrandCenterY - sidebarBrandIconSize/2
	sidebarBrandTextLeft   = sidebarBrandIconLeft + sidebarBrandIconSize + 8
	sidebarBrandTextHeight = 20
)

var drawIconEx = user.NewProc("DrawIconEx")

func (a *application) createStyle() {
	a.background, a.card, a.input = brush(canvasColor), brush(cardColor), brush(controlColor)
	a.chrome, a.slot = brush(chromeColor), brush(slotColor)
	a.font = a.makeFont(13, 400)
	a.heading = a.makeFont(18, 600)
	a.hero = a.makeFont(25, 600)
	a.small = a.makeFont(a.smallSize(), 400)
	a.brand = a.makeFont(14, 600)
	a.brandTitleFont = a.makeFont(14, 700)
	a.brandIcon = loadIconResource(a.instance, brandIconID, uintptr(a.px(sidebarBrandIconSize)))
	a.urlFont = a.makeTypeface("Consolas", 12, 400)
}

func (a *application) deleteStyle() {
	if a.brandIcon != 0 {
		destroyIcon.Call(a.brandIcon)
		a.brandIcon = 0
	}
	for _, object := range []uintptr{a.background, a.card, a.input, a.chrome, a.slot, a.font, a.heading, a.hero, a.small, a.brand, a.brandTitleFont, a.urlFont} {
		gdi.NewProc("DeleteObject").Call(object)
	}
}

func adjustClientRect(bounds *rect, style, dpi uintptr) {
	adjust := user.NewProc("AdjustWindowRectExForDpi")
	if dpi != 0 && adjust.Find() == nil {
		if ok, _, _ := adjust.Call(pointer(bounds), style, 0, 0, dpi); ok != 0 {
			return
		}
	}
	user.NewProc("AdjustWindowRectEx").Call(pointer(bounds), style, 0, 0)
}

func (a *application) statusColor(id int) uintptr {
	phase := a.model.Phase
	if id == imageModelStatus {
		phase = a.imageModel.Phase
	}
	switch phase {
	case "ready":
		return greenColor
	case "starting", "loading", "stopping", "generating", "releasing":
		return rgb(96, 165, 250)
	case "standby", "queued":
		return amberColor
	case "failed", "unhealthy", "missing":
		return errorColor
	default:
		return secondaryColor
	}
}

func fillColor(dc uintptr, area rect, color uintptr) {
	fill := brush(color)
	fillRect.Call(dc, uintptr(unsafe.Pointer(&area)), fill)
	deleteObject.Call(fill)
}

func roundBox(dc uintptr, area rect, diameter int, fill, edge uintptr) {
	b := brush(fill)
	p, _, _ := createPen.Call(0, 1, edge)
	oldBrush, _, _ := selectObject.Call(dc, b)
	oldPen, _, _ := selectObject.Call(dc, p)
	roundRect.Call(dc, uintptr(area.Left), uintptr(area.Top), uintptr(area.Right), uintptr(area.Bottom), uintptr(diameter), uintptr(diameter))
	selectObject.Call(dc, oldPen)
	selectObject.Call(dc, oldBrush)
	deleteObject.Call(p)
	deleteObject.Call(b)
}

func drawLine(dc uintptr, points []point, color uintptr) {
	pen, _, _ := createPen.Call(0, 1, color)
	old, _, _ := selectObject.Call(dc, pen)
	polyline.Call(dc, uintptr(unsafe.Pointer(&points[0])), uintptr(len(points)))
	selectObject.Call(dc, old)
	deleteObject.Call(pen)
}

// drawSingleLine uses the control's font for both normal and owner-drawn peers.
func drawSingleLine(dc, hwnd uintptr, area rect, caption string, color, alignment uintptr) {
	font, _, _ := send.Call(hwnd, 0x31, 0, 0) // WM_GETFONT
	drawLineText(dc, font, area, caption, color, alignment)
}

func drawLineText(dc, font uintptr, area rect, caption string, color, alignment uintptr) {
	saved, _, _ := saveDC.Call(dc)
	defer restoreDC.Call(dc, saved)
	if font != 0 {
		selectObject.Call(dc, font)
	}
	setBkMode.Call(dc, 1)
	setTextColor.Call(dc, color)
	drawText.Call(dc, uintptr(unsafe.Pointer(utf16(caption))), ^uintptr(0), uintptr(unsafe.Pointer(&area)), alignment|4|32|0x800|0x8000)
}

func (a *application) paintURL(info *drawItem) {
	area := info.area
	user.NewProc("FillRect").Call(info.dc, pointer(&area), a.slot)
	tag, value, _ := strings.Cut(controlValue(info.hwnd), "  ·  ")
	label := area
	label.Right = label.Left + int32(a.px(32))
	drawLineText(info.dc, a.small, label, tag, mutedColor, 0)
	area.Left = label.Right + int32(a.px(6))
	font := a.small
	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		font = a.urlFont
	}
	drawLineText(info.dc, font, area, value, secondaryColor, 0)
}

func navPage(id int) int {
	switch id {
	case navHome:
		return homePage
	case navLibrary:
		return libraryPage
	case navEngines:
		return enginePage
	case navMonitor:
		return performancePage
	case navSettings:
		return settingsPage
	}
	return 0
}

func (a *application) navActive(id int) bool {
	page := a.page
	if page == gamePage || page == stripPage {
		page = performancePage
	}
	return navPage(id) == page
}

func (a *application) paintButton(info *drawItem) {
	id := int(info.controlID)
	dc, area := info.dc, info.area
	base, edge, fg, behind := controlColor, controlEdge, textColor, cardColor
	var align uintptr = 1 // DT_CENTER
	nav := navPage(id) != 0
	active := nav && a.navActive(id)
	switch id {
	case startModel, cleanCache, engineActionID, engineActionID + 1, engineActionID + 2,
		authorize, quickLoad, textPanelID + reloadDraft, imagePanelID + reloadDraft:
		base, edge = primaryColor, launcherAccent
	case filterAll, filterText, filterImage:
		if id-filterAll == a.filter {
			base, edge = selectedColor, launcherAccent
		}
	case removeModel:
		base, edge, fg = rgb(42, 22, 27), rgb(92, 35, 44), rgb(252, 165, 165)
	case exitApp:
		base, edge, fg, behind = rgb(18, 19, 25), dividerColor, mutedColor, chromeColor
		align = 0
	case copyLocal, copyRemote:
		behind = slotColor
	}
	if nav {
		base, edge, fg, behind, align = chromeColor, chromeColor, secondaryColor, chromeColor, 0
		if active {
			base, edge, fg = selectedColor, selectedColor, textColor
		}
	}
	disabled := info.state&drawDisabled != 0
	if disabled {
		switch {
		case id == stopModel:
			base, edge, fg = rgb(42, 22, 27), rgb(69, 31, 38), rgb(142, 87, 96)
		case base == primaryColor:
			base, edge, fg = rgb(23, 37, 68), rgb(30, 58, 110), rgb(107, 135, 184)
		default:
			base, edge, fg = cardColor, cardEdge, disabledText
		}
	} else if id == stopModel {
		base, edge, fg = unloadColor, unloadColor, rgb(255, 255, 255)
		if a.forceMode() {
			base, edge = rgb(217, 119, 6), rgb(217, 119, 6)
		} else if info.state&0x40 != 0 || controlHovered(info.hwnd) {
			base = errorColor
		}
	} else {
		switch {
		case info.state&1 != 0:
			edge = launcherAccent
		case info.state&0x40 != 0 || controlHovered(info.hwnd):
			edge = hoverEdge
			if base == primaryColor {
				base = launcherAccent
			}
		}
		if info.state&0x10 != 0 && info.state&0x200 == 0 {
			edge = launcherAccent
		}
	}
	fillColor(dc, area, behind)
	radius := 12
	if id >= filterAll && id <= filterImage {
		radius = 28
	}
	roundBox(dc, area, a.px(radius), base, edge)
	if active && !disabled {
		middle := (area.Top + area.Bottom) / 2
		roundBox(dc, rect{area.Left + 1, middle - int32(a.px(10)), area.Left + 1 + int32(a.px(3)), middle + int32(a.px(10))}, a.px(4), launcherAccent, launcherAccent)
	}
	if align == 0 {
		area.Left += int32(a.px(12))
	}
	caption := controlValue(info.hwnd)
	if id == shareToggle && caption == "远程共享：开" {
		dot := greenColor
		if disabled {
			dot = fg
		}
		a.statusDot(dc, area, dot, 11)
		area.Left += int32(a.px(12))
	}
	drawSingleLine(dc, info.hwnd, area, caption, fg, align)
}

func (a *application) statusDot(dc uintptr, area rect, color uintptr, inset int) {
	x := area.Left + int32(a.px(inset))
	y := (area.Top+area.Bottom)/2 - int32(a.px(3))
	size := int32(a.px(6))
	roundBox(dc, rect{x, y, x + size, y + size}, int(size), color, color)
}
