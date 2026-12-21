package main

import "time"

const (
	eventStrip   = 420
	peakButton   = 421
	eventCaption = 424
	eventLimit   = 256
)

type monitorEvent struct {
	at    time.Time
	label string
	color uintptr
	disk  *diskNotice
}

// UI-thread only. Store fixed captions, never worker handles, paths or names.
type monitorEvents struct {
	ring                   [eventLimit]monitorEvent
	next, count            int
	last                   time.Time
	model, run, image      string
	yield                  bool
	selected               monitorEvent
	paintBucket            int64
	paintCursor, paintNext int
}

func (e *monitorEvents) add(now time.Time, label string, color uintptr) *monitorEvent {
	if e.ring[e.next] == e.selected {
		e.selected = monitorEvent{}
	}
	ev := &e.ring[e.next]
	*ev = monitorEvent{at: now, label: label, color: color}
	e.next = (e.next + 1) % eventLimit
	e.count = min(e.count+1, eventLimit)
	return ev
}

func (a *application) observeMonitorEvents(now time.Time) {
	image := ""
	if a.imageWorker != nil {
		if act := a.imageWorker.activity.Load(); act != nil {
			image = act.phase
		}
	}
	yield := a.monitor.config().Mode != gameOff && a.monitor.game.Load().busy(now)
	a.resourceView.events.observe(now.Round(0), a.model.Phase, a.model.Run, image, yield)
}

func (e *monitorEvents) observe(now time.Time, model, run, image string, yield bool) {
	if now.Before(e.last) {
		*e = monitorEvents{}
	}
	// Establish a baseline on startup/resume. Never invent transitions during
	// sleep or infer a stop from an unavailable status.
	baseline := e.last.IsZero() || now.Sub(e.last) > monitorGap
	e.last = now
	if baseline {
		e.model, e.run, e.image, e.yield = model, run, image, yield
		return
	}
	if model != "" && model != "unavailable" {
		if model != e.model || run != "" && e.run != "" && run != e.run {
			switch model {
			case "loading", "starting":
				if e.model != "starting" && e.model != "loading" {
					e.add(now, "模型加载中", resourceColors[0])
				}
			case "ready":
				if modelLive(e.model) || e.model == "stopped" || e.model == "failed" {
					e.add(now, "模型就绪", resourceColors[0])
				}
			case "stopping":
				e.add(now, "模型卸载中", resourceColors[0])
			case "stopped":
				if modelLive(e.model) {
					e.add(now, "模型已停止", resourceColors[0])
				}
			case "failed", "unhealthy":
				if modelLive(e.model) || e.model == "stopped" {
					e.add(now, "模型异常", errorColor)
				}
			}
		}
		e.model, e.run = model, run
	}
	if image != e.image && image != "unavailable" {
		switch image {
		case "loading":
			e.add(now, "绘图准备", resourceColors[6])
		case "generating":
			e.add(now, "绘图推理", resourceColors[6])
		case "releasing":
			e.add(now, "绘图释放资源", resourceColors[6])
		case "", "queued", "failed":
			// The public card exposes activity, not a completion receipt.
			if e.image == "generating" || e.image == "releasing" || e.image == "loading" || e.image == "ready" {
				e.add(now, "绘图活动结束", resourceColors[6])
			}
		}
		e.image = image
	}
	if yield != e.yield {
		if yield {
			e.add(now, "游戏让路", amberColor)
		} else {
			e.add(now, "让路结束", greenColor)
		}
		e.yield = yield
	}
}

func eventIndex(end, at time.Time) int {
	if at.IsZero() {
		return -1
	}
	i := int(bucketOf(at)-bucketOf(end)) + monitorCount - 1
	if i < 0 || i >= monitorCount {
		return -1
	}
	return i
}

func (e *monitorEvents) visible(end time.Time, visit func(monitorEvent, int)) {
	for n := 0; n < e.count; n++ {
		ev := e.ring[(e.next-e.count+n+eventLimit)%eventLimit]
		if i := eventIndex(end, ev.at); i >= 0 {
			visit(ev, i)
		}
	}
}

// Cycle coincident markers on repeated clicks. Do not silently drop the
// earlier phases when several transitions occur inside one five-second bin.
func (e *monitorEvents) pick(end time.Time, area rect, x int32) {
	var first, next monitorEvent
	best := max(int32(3), (area.Right-area.Left)/100)
	after := false
	e.visible(end, func(ev monitorEvent, i int) {
		dx := plotX(area, i, monitorCount) - x
		d := max(dx, -dx)
		if d > best {
			return
		}
		if d < best || first.at.IsZero() {
			best, first, next, after = d, ev, monitorEvent{}, false
		}
		if after && next.at.IsZero() {
			next = ev
		}
		after = ev == e.selected
	})
	e.selected = first
	if !next.at.IsZero() {
		e.selected = next
	}
}

func (v *resourceView) peak(row int) monitorPoint {
	var best monitorPoint
	for i := range monitorCount {
		p := v.plotPoint(row, i, true)
		if p.valid && (!best.valid || p.value > best.value) {
			best = p
		}
	}
	return best
}

func (v *resourceView) cursorIndex() int {
	if v.picked.valid {
		return eventIndex(v.at, v.picked.at)
	}
	return eventIndex(v.at, v.events.selected.at)
}

func (a *application) layoutTimeline() {
	long := a.resourceView.long
	height := 80
	if long {
		height = 38
	}
	for _, row := range []int{6, 7} {
		x, y := detailCardOrigin(row)
		x, y = x+plotInset, y+23
		setWindowPos.Call(a.controls[detailGraph+row].handle, 0, 0, 0, uintptr(a.px(x+detailCardWidth-2*plotInset)-a.px(x)), uintptr(a.px(y+height)-a.px(y)), 0x16)
	}
	for id := eventStrip; id <= eventCaption; id++ {
		show.Call(a.controls[id].handle, boolWord(long && !a.hardwareInfoVisible)*5)
	}
}

var peakNames = [...]string{"显存峰值 ", "读峰 ", "写峰 "}

func peakText(row int, p monitorPoint) string {
	unit := " MB/s"
	if row == 3 {
		unit = "%"
	}
	return peakNames[row-3] + decimal(p.reading, unit)
}

func (a *application) refreshTimeline() {
	v := &a.resourceView
	if !v.long || a.hardwareInfoVisible {
		return
	}
	if eventIndex(v.at, v.events.selected.at) < 0 {
		v.events.selected = monitorEvent{}
	}
	for i := range peakNames {
		p := v.peak(i + 3)
		a.textIfChanged(peakButton+i, peakText(i+3, p))
	}
	label := "近30分 · 点标记查看事件"
	if ev := v.events.selected; !ev.at.IsZero() {
		label = ev.at.Format("15:04:05") + "  " + ev.label
	} else if v.picked.valid {
		label = v.picked.at.Format("15:04:05") + "  已定位"
	}
	a.textIfChanged(eventCaption, label)
	e := &v.events
	bucket, cursor := bucketOf(v.at), v.cursorIndex()
	if e.paintBucket != bucket || e.paintNext != e.next || e.paintCursor != cursor {
		e.paintBucket, e.paintNext, e.paintCursor = bucket, e.next, cursor
		user.NewProc("InvalidateRect").Call(a.controls[eventStrip].handle, 0, 0)
	}
}

func (a *application) paintTimeline(item *drawItem) {
	v := &a.resourceView
	dc, area := item.dc, item.area
	fillRect.Call(dc, pointer(&area), a.slot)
	top := area.Bottom
	for i := 1; i < 6; i++ {
		x := area.Left + (area.Right-area.Left)*int32(i)/6
		fillColor(dc, rect{x, area.Top, x + 1, top}, controlEdge)
	}
	half := int32(a.px(1))
	brushes := make(map[uintptr]uintptr, 5)
	v.events.visible(v.at, func(ev monitorEvent, i int) {
		x := plotX(area, i, monitorCount)
		if brushes[ev.color] == 0 {
			brushes[ev.color] = brush(ev.color)
		}
		r := rect{x - half, area.Top + 2, x + half + 1, top - 2}
		fillRect.Call(dc, pointer(&r), brushes[ev.color])
	})
	for _, b := range brushes {
		deleteObject.Call(b)
	}
	if i := v.cursorIndex(); i >= 0 {
		x := plotX(area, i, monitorCount)
		fillColor(dc, rect{x, area.Top, x + 1, top}, stripWhite)
	}
}

func (a *application) timelineCommand(id int) {
	v := &a.resourceView
	if !v.long || a.hardwareInfoVisible {
		return
	}
	if id == eventStrip {
		h := a.controls[id].handle
		pos, _, _ := user.NewProc("GetMessagePos").Call()
		pt := point{int32(int16(pos)), int32(int16(pos >> 16))}
		var area rect
		if ok, _, _ := user.NewProc("ScreenToClient").Call(h, pointer(&pt)); ok == 0 {
			return
		}
		getClientRect.Call(h, pointer(&area))
		v.picked = monitorPoint{}
		v.events.pick(v.at, area, pt.X)
	} else {
		v.events.selected = monitorEvent{}
		v.pickRow = id - peakButton + 3
		v.picked = v.peak(v.pickRow)
	}
	a.refreshResourcePage()
}
