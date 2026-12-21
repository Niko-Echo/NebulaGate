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
	disk   [historyLength]*diskMetrics
	values [historyLength]reading
	times  [historyLength]time.Time
	next   int
}

func (h *resourceHistory) push(value reading) {
	h.pushSample(value, nil)
}

func (h *resourceHistory) pushSample(value reading, disk *diskMetrics) {
	h.disk[h.next] = disk
	h.values[h.next] = value
	h.next = (h.next + 1) % len(h.values)
}

type resourceView struct {
	pressure            diskPressure
	events              monitorEvents
	series              [resourceRows]monitorSeries
	long                bool
	picked              monitorPoint
	pickRow             int
	nextHost, nextToken time.Time
	background          bool
	history             [resourceRows]resourceHistory
	names, values       [resourceRows]string
	diskKey, round      string
	at                  time.Time
	selection           model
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
}

func (v *resourceView) due(now time.Time, background bool) (host, tokens bool) {
	// Schedule against wall-clock buckets, not the previous timer delivery.
	// Aim inside each bucket so a late tick does not move every later deadline.
	now = now.Round(0)
	if v.background && !background {
		v.nextHost = time.Time{}
	}
	v.background = background
	// Allow for timer jitter without letting the two schedules drift together.
	due := func(next *time.Time, period time.Duration) bool {
		if now.Add(100*time.Millisecond).Before(*next) && next.Sub(now) <= period {
			return false
		}
		*next = now.Add(period)
		return true
	}
	tokens = due(&v.nextToken, resourceInterval)
	if !background {
		return due(&v.nextHost, resourceInterval), tokens
	}
	if left := v.nextHost.Sub(now); left > 0 && left <= monitorBucket+time.Second {
		return false, tokens
	}
	v.nextHost = now.Truncate(monitorBucket).Add(monitorBucket + time.Second)
	return true, tokens
}

func (a *application) pollResources() {
	if a.sampling || a.closing {
		return
	}
	shown := a.panelShown()
	now := time.Now()
	c := a.monitor.config()
	overlayActive := c.Overlay && !(c.HideHUDInGame && a.monitor.game.Load().busy(now))
	host, tokens := a.resourceView.due(now, !shown && !(overlayActive && c.Detail >= 3))
	if !host && !tokens {
		return
	}
	selected, _ := a.homeModel()
	if a.resourceView.selection != selected {
		a.resourceView.selection = selected
		a.resourceView.pressure.reset()
		for _, row := range []int{4, 5} {
			a.resourceView.history[row] = resourceHistory{}
			a.resourceView.series[row] = monitorSeries{}
			a.resourceView.names[row], a.resourceView.values[row] = resourceNames[row], "—"
		}
		host = true
	}
	a.sampling = true
	imageBusy := false
	if a.imageWorker != nil {
		if act := a.imageWorker.activity.Load(); act != nil {
			imageBusy = act.phase == "generating" || act.phase == "releasing"
		}
	}
	imageSelected := host && shown && a.choices.WAI && a.page == homePage && !(imageBusy && a.imageAssets.weights && a.imageAssets.engine)
	choice := a.choices
	performanceVisible := shown && a.page == performancePage
	go func() {
		var assets portableImageAssets
		if imageSelected {
			assets = choice.assets()
		}
		sample := a.sampler.sampleParts(a.backend, selected, host, tokens)
		if host && performanceVisible {
			sample.cpuTemperature, sample.cpuPower = sampleCPUSensors()
			if !sample.cpuPower.valid {
				sample.cpuPower = a.sampler.energy.power(time.Now())
			}
		}
		a.queue(func() {
			a.sampling = false
			current, _ := a.homeModel()
			if a.page == homePage && imageSelected && a.choices == choice && !a.closing && a.panelShown() {
				a.imageAssets = assets
				a.renderImageStatus()
			}
			if current == selected && !a.closing {
				a.acceptResources(sample, now, host, tokens)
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

func memoryPercent(used reading, total uint64) reading {
	if !used.valid || total == 0 || used.value > float64(total) {
		return reading{}
	}
	return measured(100 * used.value / float64(total))
}

func memoryReading(used reading, total uint64) (fraction reading, text string) {
	fraction = memoryPercent(used, total)
	if !fraction.valid {
		return reading{}, "—"
	}
	usedText := decimal(measured(used.value/(1<<30)), "")
	totalText := decimal(measured(float64(total)/(1<<30)), " GiB")
	return fraction, usedText + "/" + totalText
}

func (a *application) renderResources(sample resourceSample) {
	a.acceptResources(sample, time.Now(), true, true)
}

func (a *application) acceptResources(sample resourceSample, now time.Time, host, tokens bool) {
	now = now.Round(0) // history includes sleep even when the monotonic clock stops
	view := &a.resourceView
	if !view.at.IsZero() && (now.Before(view.at) || now.Sub(view.at) > monitorGap) {
		view.history = [resourceRows]resourceHistory{}
		view.picked = monitorPoint{}
		if now.Before(view.at) {
			view.series = [resourceRows]monitorSeries{}
		}
		a.monitor.sample = resourceSample{diskKey: view.diskKey, round: view.round}
	}
	old := a.monitor.sample
	oldVRAM := memoryPercent(old.vram, old.vramTotal)
	if !host {
		old.round, old.live, old.mean, old.tokenAt, old.output = sample.round, sample.live, sample.mean, sample.tokenAt, sample.output
		sample = old
	} else if !tokens {
		sample.round, sample.live, sample.mean, sample.tokenAt, sample.output = old.round, old.live, old.mean, old.tokenAt, old.output
	}
	a.monitor.sample = sample
	if tokens {
		a.monitor.text.observe(sample)
	}
	view.at = now
	if view.diskKey != sample.diskKey {
		view.pressure.reset()
		view.history[4], view.history[5] = resourceHistory{}, resourceHistory{}
		view.series[4], view.series[5] = monitorSeries{}, monitorSeries{}
		if view.pickRow == 4 || view.pickRow == 5 {
			view.picked = monitorPoint{}
		}
		view.diskKey = sample.diskKey
	}
	newRound := view.round != sample.round
	if newRound {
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
	view.names, view.values = names, values
	var disk *diskMetrics
	if host {
		view.pressure.observe(now, &sample, &view.events)
		if sample.read.valid || sample.write.valid {
			// Share only the immutable numbers between both traces. Their
			// throughput peaks may come from different samples in one bucket.
			snapshot := sample.diskIO
			disk = &snapshot
		}
	}
	for row, p := range points {
		if row < 6 && !host || row >= 6 && !tokens {
			continue
		}
		h := &view.history[row]
		gapLimit := 3 * resourceInterval
		if row < 6 {
			gapLimit = monitorGap
		}
		if prev := h.times[(h.next+historyLength-1)%historyLength]; !prev.IsZero() && now.Sub(prev) > gapLimit {
			h.push(reading{})
		}
		h.times[h.next] = now
		var metrics *diskMetrics
		if row == 4 || row == 5 {
			metrics = disk
		}
		h.pushSample(p, metrics)
		view.series[row].pushSample(now, p, row >= 6 && newRound, metrics)
	}
	view.validatePick()
	a.refreshResourcePage()
	if monitorColor(3, oldVRAM) != monitorColor(3, vram) && a.panelShown() {
		if a.page == homePage {
			user.NewProc("InvalidateRect").Call(a.controls[resourceValue+3].handle, 0, 1)
		} else if a.page == performancePage {
			user.NewProc("InvalidateRect").Call(a.controls[detailLabel+3].handle, 0, 1)
		}
	}
}

func (a *application) refreshResourcePage() {
	if !a.panelShown() {
		return
	}
	if a.page == performancePage {
		a.renderPerformance(a.monitor.sample)
		return
	}
	if a.page != homePage {
		return
	}
	for row, name := range a.resourceView.names {
		if name == resourceNames[row] {
			name = miniResourceNames[row]
		}
		a.textIfChanged(resourceName+row, name)
		a.textIfChanged(resourceValue+row, strings.Replace(a.resourceView.values[row], " GiB", "G", 1))
	}
	for col := range resourceRows / 2 {
		user.NewProc("InvalidateRect").Call(a.controls[resourceGraph+col].handle, 0, 0)
	}
}

func (a *application) graphScale(row int) float64 {
	return a.traceScale(row, a.page == performancePage && a.resourceView.long)
}

func (a *application) traceScale(row int, long bool) float64 {
	scale := 100.0
	if row >= 4 {
		// Share scales within the disk and speed pairs so the lines are comparable.
		scale = 1
		above := row &^ 1
		n := historyLength
		if long {
			n = monitorCount
		}
		for r := above; r <= above+1; r++ {
			for i := range n {
				value := a.resourceView.plotPoint(r, i, long)
				if value.valid {
					scale = max(scale, value.value)
				}
			}
		}
	}
	return scale
}

func (a *application) paintResourceGraph(info *drawItem, row int) {
	if notice := a.diskContextFor(row); notice != nil {
		a.paintDiskContext(info, notice, row)
		return
	}
	color := resourceColors[row]
	a.paintResourcePlot(info.dc, info.area, color)
	a.drawResourceTrace(info.dc, info.area, row, color, a.px(2), false, true)
}

func (a *application) paintMiniGraph(info *drawItem, row int) {
	area, dc := info.area, info.dc
	colors := [...]uintptr{launcherAccent, greenColor, amberColor, rgb(139, 92, 246)}
	a.paintResourcePlot(dc, area, colors[row/2])
	a.drawResourceTrace(dc, area, row, colors[row/2], 1, true, false)
	a.drawResourceTrace(dc, area, row+1, resourceColors[row+1], 1, false, false)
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

func (a *application) drawResourceTrace(dc uintptr, area rect, row int, color uintptr, width int, spark, detail bool) {
	v := &a.resourceView
	long := detail && v.long
	n := historyLength
	if long {
		n = monitorCount
	}
	scale := a.traceScale(row, long)
	if long {
		if i := v.cursorIndex(); i >= 0 {
			x := plotX(area, i, n)
			fillColor(dc, rect{x, area.Top + 1, x + 1, area.Bottom - 1}, secondaryColor)
		}
	}
	var points [monitorCount]point
	type marker struct {
		pt    point
		color uintptr
	}
	var markers []marker
	var selected point
	hasSelected := false
	ink := color
	count := 0
	dot := func(p point, radius int32, b uintptr) {
		r := rect{max(area.Left+1, p.X-radius), max(area.Top+1, p.Y-radius), min(area.Right-1, p.X+radius+1), min(area.Bottom-1, p.Y+radius+1)}
		fillRect.Call(dc, pointer(&r), b)
	}
	flush := func() {
		if count > 1 {
			if spark {
				fillSpark(dc, area, points[:count], color)
			}
			pen, _, _ := createPen.Call(0, uintptr(width), ink)
			old, _, _ := selectObject.Call(dc, pen)
			gdi.NewProc("Polyline").Call(dc, uintptr(unsafe.Pointer(&points[0])), uintptr(count))
			selectObject.Call(dc, old)
			deleteObject.Call(pen)
		} else if count == 1 {
			if detail {
				b := brush(ink)
				dot(points[0], int32(a.px(1)), b)
				deleteObject.Call(b)
			} else {
				setPixel.Call(dc, uintptr(points[0].X), uintptr(points[0].Y), ink)
			}
		}
		count = 0
	}
	for i := range n {
		value := v.plotPoint(row, i, long)
		if !value.valid || value.start {
			flush()
		}
		if !value.valid {
			continue
		}
		if row == 3 {
			if next := monitorColor(row, value.reading); next != ink {
				if count > 0 {
					last := points[count-1]
					flush()
					points[0], count = last, 1
				}
				ink = next
			}
		}
		x := plotX(area, i, n)
		y := plotY(area, value.value, scale)
		points[count] = point{x, y}
		if detail {
			if diskPeak(row, value.reading) {
				markers = append(markers, marker{points[count], stripWhite})
			} else if vramAnomaly(row, value.reading) {
				markers = append(markers, marker{points[count], monitorColor(row, value.reading)})
			}
		}
		if detail && row == v.pickRow && v.picked.valid && !v.picked.at.IsZero() && value.at.Equal(v.picked.at) {
			selected, hasSelected = points[count], true
		}
		count++
	}
	flush()
	if len(markers) > 0 {
		// A sustained VRAM warning can have 360 dots of the same color.
		brushes := make(map[uintptr]uintptr, 3)
		for _, m := range markers {
			if brushes[m.color] == 0 {
				brushes[m.color] = brush(m.color)
			}
			dot(m.pt, int32(a.px(1)), brushes[m.color])
		}
		for _, b := range brushes {
			deleteObject.Call(b)
		}
	}
	if hasSelected {
		b := brush(launcherAccent)
		dot(selected, int32(a.px(3)), b)
		deleteObject.Call(b)
	}
}
