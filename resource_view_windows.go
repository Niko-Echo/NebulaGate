package main

import (
	"fmt"
	"strings"
	"time"
	"unsafe"
)

const (
	resourceRows   = 8
	resourceGraph  = 300
	resourceName   = 310
	resourceValue  = 320
	resourceLeft   = 172
	resourceTop    = 212
	resourceWidth  = 136
	resourceHeight = 80
	resourceStep   = 144
	plotHeight     = 28
	plotInset      = 9
	historyLength  = 32
)

var resourceNames = [resourceRows]string{"CPU", "内存", "GPU 0", "显存", "模型盘读", "模型盘写", "实时速度", "本轮均速"}
var miniResourceNames = [resourceRows]string{"CPU", "内存", "GPU 0", "显存", "盘读", "盘写", "实时", "均速"}

func (a *application) smallSize() int {
	if a.dpi < 90 {
		return 11
	}
	return 12
}

var resourceColors = [resourceRows]uintptr{
	rgb(94, 168, 239), rgb(198, 146, 224), rgb(118, 200, 124), rgb(178, 190, 102),
	rgb(244, 187, 98), rgb(250, 146, 125), rgb(169, 154, 235), rgb(164, 147, 244),
}

type resourceHistory struct {
	values [historyLength]reading
	next   int
}

func (h *resourceHistory) push(value reading) {
	h.values[h.next] = value
	h.next = (h.next + 1) % len(h.values)
}

type resourceView struct {
	history        [resourceRows]resourceHistory
	names, values  [resourceRows]string
	diskKey, round string
	at             time.Time
	selection      model
}

func (a *application) buildResourceControls() {
	for i, name := range miniResourceNames {
		x, y := resourceLeft+resourceStep*(i/2), resourceTop+7+17*(i%2)
		const notify = 0x100
		if i%2 == 0 {
			a.add(homePage, resourceGraph+i/2, "STATIC", "", notify|0x000d, x+plotInset, resourceTop+44, resourceWidth-2*plotInset, plotHeight, a.small)
		}
		a.add(homePage, resourceName+i, "STATIC", name, notify|0x4080, x+9, y, 39, 17, a.small)
		a.add(homePage, resourceValue+i, "STATIC", "—", notify|0x4082, x+49, y, resourceWidth-58, 17, a.small)
		a.resourceView.names[i], a.resourceView.values[i] = resourceNames[i], "—"
	}
	a.renderResources(resourceSample{diskState: "未选"})
}

func (a *application) pollResources() {
	if a.sampling || a.closing {
		return
	}
	if visible, _, _ := user.NewProc("IsWindowVisible").Call(a.hwnd); !a.monitor.config().Overlay && (visible == 0 || a.page != homePage && a.page != performancePage) {
		return
	}
	selected, _ := a.homeModel()
	if a.resourceView.selection != selected {
		a.resourceView.selection = selected
		for _, row := range []int{4, 5} {
			a.resourceView.history[row] = resourceHistory{}
			a.setResourceText(row, resourceNames[row], "—")
		}
		user.NewProc("InvalidateRect").Call(a.controls[resourceGraph+2].handle, 0, 0)
	}
	a.sampling = true
	imageSelected := a.choices.WAI && a.page == homePage
	choice := a.choices
	performanceVisible := a.page == performancePage
	go func() {
		var assets portableImageAssets
		if imageSelected {
			assets = choice.assets()
		}
		sample := a.sampler.sample(a.backend, selected)
		if performanceVisible {
			sample.cpuTemperature, sample.cpuPower = sampleCPUSensors()
		}
		a.queue(func() {
			a.sampling = false
			current, _ := a.homeModel()
			if a.page == homePage && imageSelected && a.choices == choice && !a.closing {
				a.imageAssets = assets
				a.renderImageStatus()
			}
			if current == selected && !a.closing {
				a.renderResources(sample)
			}
		})
	}()
}

func decimal(value reading, unit string) string {
	if !value.valid {
		return "—"
	}
	if value.value > 0 && value.value < 0.05 {
		return "<0.1" + unit
	}
	if value.value >= 1000 {
		return fmt.Sprintf("%.0f%s", value.value, unit)
	}
	return fmt.Sprintf("%.1f%s", value.value, unit)
}

const missingSpeed = "--"

func tokenSpeed(value reading) string {
	if !value.valid {
		return missingSpeed
	}
	return decimal(value, " tok/s")
}

func memoryReading(used reading, total uint64) (fraction reading, text string) {
	if !used.valid || total == 0 {
		return reading{}, "—"
	}
	usedText := decimal(measured(used.value/(1<<30)), "")
	totalText := decimal(measured(float64(total)/(1<<30)), " GiB")
	return measured(100 * used.value / float64(total)), usedText + "/" + totalText
}

func (a *application) renderResources(sample resourceSample) {
	view := &a.resourceView
	now := time.Now()
	if !view.at.IsZero() && now.Sub(view.at) > 3*resourceInterval {
		view.history = [resourceRows]resourceHistory{}
	}
	view.at = now
	if view.diskKey != sample.diskKey {
		view.history[4], view.history[5] = resourceHistory{}, resourceHistory{}
		view.diskKey = sample.diskKey
	}
	if view.round != sample.round {
		view.history[6], view.history[7] = resourceHistory{}, resourceHistory{}
		view.round = sample.round
	}
	ram, ramText := memoryReading(sample.ram, sample.ramTotal)
	vram, vramText := memoryReading(sample.vram, sample.vramTotal)
	gpuText := decimal(sample.gpu, "%")
	if !sample.gpu.valid && sample.gpuState != "" {
		gpuText += " " + sample.gpuState
	}
	if !sample.vram.valid && sample.gpuState != "" {
		vramText += " " + sample.gpuState
	}
	names := resourceNames
	if sample.volume != "" {
		names[4], names[5] = sample.volume+" 读", sample.volume+" 写"
	}
	diskRead, diskWrite := decimal(sample.read, " MB/s"), decimal(sample.write, " MB/s")
	if sample.diskState != "" {
		diskRead, diskWrite = "— "+sample.diskState, "— "+sample.diskState
	}
	values := [resourceRows]string{decimal(sample.cpu, "%"), ramText, gpuText, vramText, diskRead, diskWrite,
		tokenSpeed(sample.live), tokenSpeed(sample.mean)}
	points := [resourceRows]reading{sample.cpu, ram, sample.gpu, vram, sample.read, sample.write, sample.live, sample.mean}
	for row, value := range values {
		a.setResourceText(row, names[row], value)
		view.history[row].push(points[row])
	}
	for col := range resourceRows / 2 {
		user.NewProc("InvalidateRect").Call(a.controls[resourceGraph+col].handle, 0, 0)
	}
	a.renderPerformance(sample)
}

func (a *application) setResourceText(row int, name, value string) {
	view := &a.resourceView
	if name != view.names[row] {
		mini := name
		if name == resourceNames[row] {
			mini = miniResourceNames[row]
		}
		a.text(resourceName+row, mini)
		view.names[row] = name
	}
	if value != view.values[row] {
		mini := strings.Replace(value, " GiB", "G", 1)
		a.text(resourceValue+row, mini)
		view.values[row] = value
	}
}

func (a *application) graphScale(row int) float64 {
	scale := 100.0
	if row >= 4 {
		// Share scales within the disk and speed pairs so the lines are comparable.
		scale = 1
		above := row &^ 1
		for _, h := range a.resourceView.history[above : above+2] {
			for _, value := range h.values {
				if value.valid {
					scale = max(scale, value.value)
				}
			}
		}
	}
	return scale
}

func (a *application) paintResourceGraph(info *drawItem, row int) {
	color := resourceColors[row]
	a.paintResourcePlot(info.dc, info.area, color)
	a.drawResourceTrace(info.dc, info.area, row, color, a.px(2), false)
}

func (a *application) paintMiniGraph(info *drawItem, row int) {
	area, dc := info.area, info.dc
	colors := [...]uintptr{launcherAccent, greenColor, amberColor, rgb(139, 92, 246)}
	a.paintResourcePlot(dc, area, colors[row/2])
	a.drawResourceTrace(dc, area, row, colors[row/2], 1, true)
	a.drawResourceTrace(dc, area, row+1, resourceColors[row+1], 1, false)
}

func blendPlotColor(color uintptr, percent uint32) uintptr {
	channel := func(shift uint) uint32 {
		base, ink := uint32(slotColor>>shift&255), uint32(color>>shift&255)
		return (base*(100-percent) + ink*percent + 50) / 100
	}
	return rgb(channel(0), channel(8), channel(16))
}

func plotQuarterY(area rect, quarter int32) int32 {
	return area.Top + (area.Bottom-area.Top)*quarter/4
}

func plotVerticalGuides(area rect) [4]rect {
	var guides [4]rect
	for i := range guides {
		x := area.Left + (area.Right-area.Left)*int32(i+1)/5
		guides[i] = rect{x, area.Top + 1, x + 1, area.Bottom - 1}
	}
	return guides
}

func (a *application) paintResourcePlot(dc uintptr, area rect, color uintptr) {
	user.NewProc("FillRect").Call(dc, pointer(&area), a.slot)
	border := brush(blendPlotColor(color, 28))
	user.NewProc("FrameRect").Call(dc, pointer(&area), border)
	gdi.NewProc("DeleteObject").Call(border)
	vertical := brush(blendPlotColor(rgb(255, 255, 255), 6))
	for _, line := range plotVerticalGuides(area) {
		user.NewProc("FillRect").Call(dc, pointer(&line), vertical)
	}
	gdi.NewProc("DeleteObject").Call(vertical)
	for i, percent := range [...]uint32{8, 14, 8} {
		y := plotQuarterY(area, int32(i+1))
		fillColor(dc, rect{area.Left + 1, y, area.Right - 1, y + 1}, blendPlotColor(rgb(255, 255, 255), percent))
	}
}

func fillSpark(dc uintptr, area rect, points []point, color uintptr) {
	var polygon [historyLength + 2]point
	n := copy(polygon[:], points)
	bottom := area.Bottom - 1
	polygon[n], polygon[n+1] = point{points[n-1].X, bottom}, point{points[0].X, bottom}
	region, _, _ := gdi.NewProc("CreatePolygonRgn").Call(pointer(&polygon[0]), uintptr(n+2), 1)
	if region == 0 {
		return
	}
	defer gdi.NewProc("DeleteObject").Call(region)
	saved, _, _ := gdi.NewProc("SaveDC").Call(dc)
	defer gdi.NewProc("RestoreDC").Call(dc, saved)
	gdi.NewProc("ExtSelectClipRgn").Call(dc, region, 1) // RGN_AND: preserve the window's damage clip.
	for _, line := range plotVerticalGuides(area) {
		gdi.NewProc("ExcludeClipRect").Call(dc, uintptr(line.Left), uintptr(line.Top), uintptr(line.Right), uintptr(line.Bottom))
	}
	for i := int32(0); i < 4; i++ {
		// Leave the preblended guide pixels visible through the spark fill.
		row := rect{area.Left + 1, plotQuarterY(area, i) + 1, area.Right - 1, min(bottom, plotQuarterY(area, i+1))}
		fillColor(dc, row, blendPlotColor(color, uint32(i+1)*5/2))
	}
}

func (a *application) drawResourceTrace(dc uintptr, area rect, row int, color uintptr, width int, spark bool) {
	scale := a.graphScale(row)
	graph := a.resourceView.history[row]
	pen, _, _ := gdi.NewProc("CreatePen").Call(0, uintptr(width), color)
	selectObject := gdi.NewProc("SelectObject")
	old, _, _ := selectObject.Call(dc, pen)
	defer func() {
		selectObject.Call(dc, old)
		gdi.NewProc("DeleteObject").Call(pen)
	}()
	var points [historyLength]point
	count := 0
	flush := func() {
		if count > 1 {
			if spark {
				fillSpark(dc, area, points[:count], color)
			}
			gdi.NewProc("Polyline").Call(dc, uintptr(unsafe.Pointer(&points[0])), uintptr(count))
		} else if count == 1 {
			gdi.NewProc("SetPixelV").Call(dc, uintptr(points[0].X), uintptr(points[0].Y), color)
		}
		count = 0
	}
	for i := range graph.values {
		value := graph.values[(graph.next+i)%len(graph.values)]
		if !value.valid {
			flush()
			continue
		}
		x := area.Left + 2 + int32(i)*(area.Right-area.Left-4)/(historyLength-1)
		y := area.Bottom - 2 - int32(min(1, value.value/scale)*float64(area.Bottom-area.Top-4))
		points[count] = point{x, y}
		count++
	}
	flush()
}
