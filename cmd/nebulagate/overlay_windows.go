package main

import (
	"fmt"
	"slices"
	"syscall"
	"time"
	"unsafe"
)

var (
	monitorFromWindow   = user.NewProc("MonitorFromWindow")
	getMonitorInfo      = user.NewProc("GetMonitorInfoW")
	setThreadDPIContext = user.NewProc("SetThreadDpiAwarenessContext")
	getForegroundWindow = user.NewProc("GetForegroundWindow")
	getDPIForWindow     = user.NewProc("GetDpiForWindow")
	destroyWindow       = user.NewProc("DestroyWindow")
	updateLayeredWindow = user.NewProc("UpdateLayeredWindow")
	getTextExtent       = gdi.NewProc("GetTextExtentPoint32W")
	createFont          = gdi.NewProc("CreateFontW")
	moveTo              = gdi.NewProc("MoveToEx")
	lineTo              = gdi.NewProc("LineTo")
	setPixel            = gdi.NewProc("SetPixelV")
	createCompatibleDC  = gdi.NewProc("CreateCompatibleDC")
	deleteDC            = gdi.NewProc("DeleteDC")
	createDIBSection    = gdi.NewProc("CreateDIBSection")
	flushGDI            = gdi.NewProc("GdiFlush")
	textOut             = gdi.NewProc("TextOutW")
)

type screenInfo struct {
	size         uint32
	screen, work rect
	flags        uint32
}

func foregroundScreen(hwnd uintptr) (screenInfo, bool) {
	h, _, _ := monitorFromWindow.Call(hwnd, 2)
	return monitorScreen(h)
}

func monitorScreen(h uintptr) (screenInfo, bool) {
	var info screenInfo
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, _ := getMonitorInfo.Call(h, uintptr(unsafe.Pointer(&info)))
	return info, ok != 0
}

// Use physical coordinates only in this scope. The main UI retains its own
// system DPI and scroll geometry even on mixed-scale desktops.
func physicalCoordinates() func() {
	set := setThreadDPIContext
	if set.Find() == nil {
		old, _, _ := set.Call(^uintptr(3)) // per-monitor v2
		if old == 0 {
			old, _, _ = set.Call(^uintptr(2))
		}
		if old != 0 {
			return func() { set.Call(old) }
		}
	}
	return func() {}
}

func overlayBounds(r rect, margin int32, pos int, size point) rect {
	w, h := size.X, size.Y
	x, y := r.Left+(r.Right-r.Left-w)/2, r.Bottom-margin-h
	if pos == 0 {
		y = r.Bottom - h
	}
	if pos == 1 || pos == 2 {
		y = r.Top + margin
	}
	if pos == 1 || pos == 3 {
		x = r.Left + margin
	}
	if pos == 2 || pos == 4 {
		x = r.Right - margin - w
	}
	return rect{x, y, x + w, y + h}
}

const overlayStyle = 0x080800a8 // NOACTIVATE | LAYERED | TOOLWINDOW | TRANSPARENT | TOPMOST
var overlayProc = syscall.NewCallback(overlayWindowProc)

func overlayWindowProc(h uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case 0x84:
		return ^uintptr(0) // HTTRANSPARENT
	case 0x21:
		return 3 // MA_NOACTIVATE
	case 0x14:
		return 1
	}
	r, _, _ := defWindowProc.Call(h, uintptr(msg), wp, lp)
	return r
}

func (a *application) hideOverlay() {
	if h := a.monitor.overlay; h != 0 {
		a.monitor.overlay = 0
		a.monitor.paintCells = nil
		a.monitor.hadTrace = false
		destroyWindow.Call(h)
	}
}

func traceHasWindow(points []ratePoint, now time.Time, seconds int) bool {
	span := time.Duration(seconds) * time.Second
	for i := len(points) - 1; i >= 0; i-- {
		if now.Sub(points[i].at) > span {
			break
		}
		if points[i].value > 0 {
			return true
		}
	}
	return false
}

func (m *monitorState) frameDue(now time.Time, c monitorConfig) bool {
	return m.overlay == 0 || m.paintConfig != c || now.Sub(m.painted) >= time.Second/2
}

func (a *application) updateOverlay() {
	if a.inSizeMove {
		return
	}
	c := a.monitor.config()
	now := time.Now()
	if !c.Overlay || a.closing || c.HideHUDInGame && a.monitor.game.Load().busy(now) {
		a.hideOverlay()
		return
	}
	if !a.monitor.frameDue(now, c) {
		return
	}
	defer physicalCoordinates()()
	fg, _, _ := getForegroundWindow.Call()
	if fg == 0 {
		fg = a.hwnd
	}
	info, ok := foregroundScreen(fg)
	if !ok {
		return
	}
	r := info.work
	if c.Position == 0 || fullMonitor(fg, info.screen) {
		r = info.screen
	}
	h := a.monitor.overlay
	created := h == 0
	if created {
		const class = "NativeLauncherStatsHUD"
		wc := windowClass{procedure: overlayProc, instance: a.instance, name: utf16(class)}
		wc.size = uint32(unsafe.Sizeof(wc))
		if id, _, e := registerWindowClass.Call(uintptr(unsafe.Pointer(&wc))); id == 0 && e != syscall.Errno(1410) {
			return
		}
		h, _, _ = createWindow.Call(overlayStyle, uintptr(unsafe.Pointer(wc.name)), 0, 0x80000000,
			uintptr(r.Left), uintptr(r.Top), 1, 1, 0, 0, a.instance, 0)
		if h == 0 {
			return
		}
		a.monitor.overlay = h
	}
	// Updating the layered window moves and resizes it together. If the move
	// changes its DPI, measure and redraw at the destination DPI.
	var red []ratePoint
	var its reading
	if c.Detail >= 2 {
		red, its = a.monitor.comfy.snapshot(now)
	} else if c.Detail == 1 {
		its = a.monitor.comfy.latest(now)
	}
	cells := a.monitor.cells(c, its, now)
	hasTrace := c.Detail >= 2 && (traceHasWindow(a.monitor.text.points, now, c.GraphSeconds) || traceHasWindow(red, now, c.GraphSeconds))
	dpi, _, _ := getDPIForWindow.Call(h)
	if !created && a.monitor.paintDPI == dpi && a.monitor.paintConfig == c && a.monitor.paintArea == r && !hasTrace && !a.monitor.hadTrace && slices.Equal(cells, a.monitor.paintCells) {
		a.monitor.painted = now
		return
	}
	a.monitor.painted, a.monitor.paintConfig = now, c
	for range 2 {
		a.monitor.paintDPI = dpi
		if !drawOverlay(h, r, max(96, int(dpi)), c, cells, a.monitor.text.points, red, now) {
			a.hideOverlay()
			return
		}
		dpi, _, _ = getDPIForWindow.Call(h)
		if dpi == a.monitor.paintDPI {
			break
		}
	}
	a.monitor.paintArea, a.monitor.paintCells, a.monitor.hadTrace = r, cells, hasTrace
	if created {
		above := ^uintptr(0) // HWND_TOPMOST
		if a.gameToast != 0 {
			above = a.gameToast // Keep the entry toast above a newly created HUD.
		}
		if ok, _, _ := setWindowPos.Call(h, above, 0, 0, 0, 0, 0x53); ok == 0 { // SHOWWINDOW | NOACTIVATE | NOMOVE | NOSIZE
			a.hideOverlay()
		}
	}
}

var textGreen, imageRed = rgb(68, 247, 125), rgb(255, 83, 83)
var stripWhite, stripDivider = rgb(245, 245, 245), rgb(107, 110, 116)

type stripCell struct {
	label, number, unit string // empty number reserves the shared plot
	color               uintptr
	divider             bool
}

func stripNumber(v reading, integer bool) string {
	if !v.valid || (integer && v.value >= 999.5) {
		return "—"
	}
	if integer {
		return fmt.Sprintf("%.0f", v.value)
	}
	if v.value == 0 {
		return "0"
	}
	// Use a compact prefix when three digits would round up to four.
	// The final prefix covers every counter-derived rate, including a
	// uint64 counter changing by its full range in one nanosecond.
	const prefixes = " kMGTPEZYRQ"
	value, i := v.value, 0
	for value >= 999.5 {
		i++
		if i == len(prefixes) {
			return "—"
		}
		value /= 1000
	}
	if i == 0 {
		if value >= 99.95 {
			return fmt.Sprintf("%.0f", value)
		}
		return decimal(v, "")
	}
	if value < 9.95 {
		return fmt.Sprintf("%.1f%c", value, prefixes[i])
	}
	return fmt.Sprintf("%.0f%c", value, prefixes[i])
}

func (m *monitorState) cells(c monitorConfig, its reading, now time.Time) []stripCell {
	s := m.sample
	s.live = s.freshSpeed(now)
	cells := make([]stripCell, 0, 13)
	addSpeed := func(label string, v reading, unit string) {
		number := missingSpeed
		if v.valid {
			number = stripNumber(v, false)
		}
		cells = append(cells, stripCell{label, number, unit, textGreen, false})
	}
	add := func(label string, v reading, unit string, col uintptr, divider bool) {
		cells = append(cells, stripCell{label, stripNumber(v, unit == "%" || unit == "°C"), unit, col, divider})
	}
	addSpeed("", s.live, "tok/s")
	if c.Detail == 0 {
		return cells
	}
	lo, hi := m.text.extrema(c.RangeSeconds)
	addSpeed("AVG", s.mean, "")
	add("↓", lo, "", textGreen, false)
	add("↑", hi, "", textGreen, false)
	add("", its, "it/s", imageRed, true)
	if c.Detail >= 2 {
		cells = append(cells, stripCell{})
	}
	if c.Detail < 3 {
		return cells
	}
	cells = append(cells, stripCell{"CPU", cpuText(s, true), "", resourceColors[0], true})
	add("GPU", s.gpu, "%", rgb(81, 225, 218), false)
	if c.Detail < 4 {
		return cells
	}
	ram := memoryPercent(s.ram, s.ramTotal)
	vram := memoryPercent(s.vram, s.vramTotal)
	add("VRAM", vram, "%", monitorColor(3, vram), false)
	add("", s.temperature, "°C", rgb(255, 169, 94), false)
	add("RAM", ram, "%", resourceColors[1], false)
	add("R", s.read, "MB/s", resourceColors[4], true)
	add("W", s.write, "MB/s", resourceColors[5], false)
	return cells
}

func stripExtent(dc uintptr, text string) point {
	if text == "" {
		return point{}
	}
	s, _ := syscall.UTF16FromString(text)
	var size point
	getTextExtent.Call(dc, uintptr(unsafe.Pointer(&s[0])), uintptr(len(s)-1), uintptr(unsafe.Pointer(&size)))
	return size
}

type stripPlacement struct {
	box                 rect
	label, number, unit int32 // x origins for the three text runs
	divider             int32 // zero when there is no divider
}

type stripLayout struct {
	size       point
	textTop    int32
	font       uintptr
	placements []stripPlacement
}

// Measure the supported numeric formats in the selected font so a sample
// changing value (or becoming unavailable) cannot move any field or the HUD.
func stripNumberWidths(dc uintptr) (rate, integer int32) {
	var digit int32
	for _, ch := range "0123456789" {
		digit = max(digit, stripExtent(dc, string(ch)).X)
	}
	dash := stripExtent(dc, "—").X
	integer = max(3*digit, dash)
	var prefix int32
	for _, ch := range "kMGTPEZYRQ" {
		prefix = max(prefix, stripExtent(dc, string(ch)).X)
	}
	dot := stripExtent(dc, ".").X
	rate = max(integer, stripExtent(dc, missingSpeed).X, 3*digit+prefix, 2*digit+dot+prefix,
		3*digit+dot, 2*digit+stripExtent(dc, "<.").X)
	return
}

// On narrow monitors, reduce the font before omitting any trailing fields.
// The plot width is a separate setting, independent of the chosen font.
func layoutStrip(dc uintptr, dpi int, c monitorConfig, maxWidth int32, cells []stripCell) stripLayout {
	px := func(n int) int32 { return int32((n*dpi + 48) / 96) }
	padding, gap, dividerGap, labelGap := px(4), px(4), px(3), px(2)
	if c.Detail >= 3 {
		padding, gap, dividerGap, labelGap = px(3), px(2), px(2), px(1)
	}
	for size := c.FontSize; size >= 10; size-- {
		font, _, _ := createFont.Call(uintptr(-px(size)), 0, 0, 0, 500,
			0, 0, 0, 1, 0, 0, 4, 0, uintptr(unsafe.Pointer(utf16("Arial"))))
		if font == 0 {
			return stripLayout{}
		}
		old, _, _ := selectObject.Call(dc, font)
		rate, integer := stripNumberWidths(dc)
		top := px(1)
		line := stripExtent(dc, "Ag").Y
		layout := stripLayout{size: point{0, line + 2*top}, textTop: top, font: font,
			placements: make([]stripPlacement, 0, len(cells))}
		x := padding
		for i, cell := range cells {
			p := stripPlacement{}
			switch {
			case cell.divider:
				p.divider = x + dividerGap
				x = p.divider + 1 + dividerGap
			case i != 0:
				x += gap
			}
			p.box = rect{Left: x, Top: top, Bottom: top + line}
			if cell.number == "" {
				x += px(c.GraphWidth)
			} else {
				p.label = x
				if cell.label != "" {
					x += stripExtent(dc, cell.label).X + labelGap
				}
				slot := rate
				if cell.label == "CPU" {
					slot = 2*integer + rate + stripExtent(dc, "%(°C) W").X
				}
				if cell.unit == "%" || cell.unit == "°C" {
					slot = integer
				}
				x += slot
				p.number = x - stripExtent(dc, cell.number).X
				if cell.unit == "tok/s" || cell.unit == "it/s" || cell.unit == "MB/s" {
					x += labelGap
				}
				p.unit = x
				x += stripExtent(dc, cell.unit).X
			}
			if x+padding > maxWidth {
				break
			}
			p.box.Right = x
			layout.placements = append(layout.placements, p)
			layout.size.X = x + padding
		}
		selectObject.Call(dc, old)
		if len(layout.placements) == len(cells) || size == 10 {
			return layout
		}
		deleteObject.Call(font)
	}
	return stripLayout{}
}

func projectTrace(b rect, points []ratePoint, now time.Time, seconds int, emit func(x, y int32, start bool)) {
	span := time.Duration(seconds) * time.Second
	for len(points) > 0 && now.Sub(points[0].at) > span {
		points = points[1:]
	}
	var peak float64
	for _, p := range points {
		peak = max(peak, p.value)
	}
	if peak == 0 {
		return
	}
	for i, p := range points {
		x := b.Right - 1 - int32(float64(b.Right-b.Left-1)*float64(max(0, now.Sub(p.at)))/float64(span))
		y := b.Bottom - 1 - int32(float64(b.Bottom-b.Top-1)*p.value/peak)
		emit(x, y, i == 0 || p.start)
	}
}
func plotTrace(dc uintptr, b rect, points []ratePoint, now time.Time, seconds int, col uintptr) {
	if len(points) == 0 {
		return
	}
	pen, _, _ := createPen.Call(0, 1, col)
	old, _, _ := selectObject.Call(dc, pen)
	projectTrace(b, points, now, seconds, func(x, y int32, start bool) {
		if start {
			moveTo.Call(dc, uintptr(x), uintptr(y), 0)
		} else {
			lineTo.Call(dc, uintptr(x), uintptr(y))
		}
		setPixel.Call(dc, uintptr(x), uintptr(y), col)
	})
	selectObject.Call(dc, old)
	deleteObject.Call(pen)
}

// Paint a private top-down BGRA bitmap. Only the black backing takes the
// configured opacity; the foreground stays readable even at low opacity.
func drawOverlay(h uintptr, area rect, dpi int, c monitorConfig, cells []stripCell, green, red []ratePoint, now time.Time) bool {
	dc, _, _ := createCompatibleDC.Call(0)
	if dc == 0 {
		return false
	}
	defer deleteDC.Call(dc)
	margin := int32((&application{dpi: dpi}).px(4))
	layout := layoutStrip(dc, dpi, c, area.Right-area.Left-2*margin, cells)
	defer deleteObject.Call(layout.font)
	size := layout.size
	if size.X == 0 || size.Y > area.Bottom-area.Top-2*margin {
		return false
	}
	header := [11]int32{40, size.X, -size.Y, 32<<16 | 1}
	var pixels *uint32
	bmp, _, _ := createDIBSection.Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&pixels)), 0, 0)
	if bmp == 0 {
		return false
	}
	defer deleteObject.Call(bmp)
	prev, _, _ := selectObject.Call(dc, bmp)
	defer selectObject.Call(dc, prev)
	data := unsafe.Slice(pixels, int(size.X)*int(size.Y))
	clear(data)
	paintStrip(dc, layout, cells, green, red, now, c.GraphSeconds)
	flushGDI.Call()
	alpha := uint32(c.Opacity*255/100) << 24
	for i, p := range data {
		if p == 0 {
			data[i] = alpha
		} else {
			data[i] = p | 0xff000000
		}
	}
	bounds := overlayBounds(area, margin, c.Position, size)
	origin, destination := point{}, point{bounds.Left, bounds.Top}
	dest, dimensions := &destination, &size
	var current rect
	if ok, _, _ := getWindowRect.Call(h, uintptr(unsafe.Pointer(&current))); ok != 0 {
		if current.Left == destination.X && current.Top == destination.Y {
			dest = nil
		}
		if current.Right-current.Left == size.X && current.Bottom-current.Top == size.Y {
			dimensions = nil
		}
	}
	blend := uint32(0x01ff0000)
	ok, _, _ := updateLayeredWindow.Call(h, 0, uintptr(unsafe.Pointer(dest)), uintptr(unsafe.Pointer(dimensions)),
		dc, uintptr(unsafe.Pointer(&origin)), 0, uintptr(unsafe.Pointer(&blend)), 2)
	return ok != 0
}

func paintRateGraph(dc uintptr, box rect, green, red []ratePoint, now time.Time, seconds int) {
	// Keep the scale labels inside the configured graph footprint.
	row := (box.Bottom - box.Top) / 2
	plot := box
	if row >= 8 {
		font, _, _ := createFont.Call(uintptr(row), 0, 0, 0, 600,
			0, 0, 0, 1, 0, 0, 4, 0, uintptr(unsafe.Pointer(utf16("Arial"))))
		if font != 0 {
			old, _, _ := selectObject.Call(dc, font)
			width := stripExtent(dc, "8888").X + 3
			if width*2 < box.Right-box.Left {
				plot.Right -= width
				label := func(points []ratePoint, top int32, color uintptr) {
					var peak float64
					for _, sample := range points {
						if now.Sub(sample.at) <= time.Duration(seconds)*time.Second {
							peak = max(peak, sample.value)
						}
					}
					if peak <= 0 {
						return
					}
					value := stripNumber(measured(peak), false)
					extent := stripExtent(dc, value)
					if extent.X+1 > width || extent.Y > row {
						return
					}
					setTextColor.Call(dc, color)
					text := syscall.StringToUTF16(value)
					textOut.Call(dc, uintptr(box.Right-extent.X), uintptr(top), uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)-1))
				}
				label(green, box.Top, textGreen)
				label(red, box.Top+row, imageRed)
			}
			selectObject.Call(dc, old)
			deleteObject.Call(font)
		}
	}
	plotTrace(dc, plot, green, now, seconds, textGreen)
	plotTrace(dc, plot, red, now, seconds, imageRed)
}

func paintStrip(dc uintptr, layout stripLayout, cells []stripCell, green, red []ratePoint, now time.Time, seconds int) {
	old, _, _ := selectObject.Call(dc, layout.font)
	defer selectObject.Call(dc, old)
	setBkMode.Call(dc, 1)
	draw := func(x int32, text string, color uintptr) {
		if text != "" {
			s, _ := syscall.UTF16FromString(text)
			setTextColor.Call(dc, color)
			textOut.Call(dc, uintptr(x), uintptr(layout.textTop), uintptr(unsafe.Pointer(&s[0])), uintptr(len(s)-1))
		}
	}
	for i, p := range layout.placements {
		if p.divider != 0 {
			center := layout.size.Y / 2
			for y := center - layout.size.Y/6; y <= center+layout.size.Y/6; y++ {
				setPixel.Call(dc, uintptr(p.divider), uintptr(y), stripDivider)
			}
		}
		cell := cells[i]
		if cell.number == "" {
			paintRateGraph(dc, p.box, green, red, now, seconds)
			continue
		}
		draw(p.label, cell.label, cell.color)
		draw(p.number, cell.number, stripWhite)
		draw(p.unit, cell.unit, cell.color)
	}
}
