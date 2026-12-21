package main

import (
	"fmt"
	"time"
)

const diskSpan = 30 * time.Second

// Anonymous host readings only: read/write MB/s, instantaneous queue, VRAM
// and RAM percentages. Never retain resourceSample (paths, run IDs, etc.).
type diskValues [5]reading

type diskObservation struct {
	at     time.Time
	values diskValues
}

type diskWindow struct {
	// Six event-relative bins, nearest the trigger first. The trigger itself
	// stays in diskNotice so neither side inherits a spike from the other.
	bins     [diskSpan / monitorBucket]diskValues
	count    int
	complete bool
}

func (v *diskValues) merge(sample diskValues) {
	for i, r := range sample {
		if r.valid && (!v[i].valid || r.value > v[i].value) {
			v[i] = r
		}
	}
}

func (w *diskWindow) add(distance time.Duration, values diskValues) {
	if distance <= 0 || distance > diskSpan {
		return
	}
	w.bins[(distance-1)/monitorBucket].merge(values)
	w.count++
}

func (w *diskWindow) peaks() (out diskValues) {
	for _, bin := range w.bins {
		out.merge(bin)
	}
	return
}

type diskContext struct {
	// More than 30 seconds even at one host sample per second. At most
	// three concurrent windows: each pressure latch has a one-minute cooldown.
	recent  [32]diskObservation
	next    int
	pending [3]*diskNotice
}

func (c *diskContext) remember(s diskObservation) {
	c.recent[c.next] = s
	c.next = (c.next + 1) % len(c.recent)
}

func (c *diskContext) begin(n *diskNotice) {
	for _, s := range c.recent {
		if s.at.IsZero() {
			continue
		}
		age := n.at.Sub(s.at)
		if age >= diskSpan {
			n.before.complete = true
		}
		n.before.add(age, s.values)
	}
	for i, p := range c.pending {
		if p == nil {
			c.pending[i], n.collecting = n, true
			break
		}
	}
}

func (c *diskContext) advance(s diskObservation) {
	for i, n := range c.pending {
		if n == nil {
			continue
		}
		age := s.at.Sub(n.at)
		n.after.add(age, s.values)
		if age >= diskSpan {
			n.collecting, n.after.complete = false, true
			c.pending[i] = nil
		}
	}
}

func (c *diskContext) stop() {
	for _, n := range c.pending {
		if n != nil {
			n.collecting = false
		}
	}
	*c = diskContext{}
}

func (p *diskPressure) reset() {
	p.context.stop()
	*p = diskPressure{}
}

func (a *application) diskContextFor(row int) *diskNotice {
	v := &a.resourceView
	if (row == 6 || row == 7) && v.long && !a.hardwareInfoVisible {
		return v.events.selected.disk
	}
	return nil
}

func (n *diskNotice) windowTitle(row int) string {
	side, w := "前", &n.before
	if row == 7 {
		side, w = "后", &n.after
	}
	state := ""
	if row == 7 && n.collecting {
		state = " · 采集中"
	} else if !w.complete {
		state = " · 不完整"
	}
	return fmt.Sprintf("事件%s30秒峰值 · %d次%s", side, w.count, state)
}

func (w *diskWindow) lines() (string, string) {
	v := w.peaks()
	q := "—"
	if v[2].valid {
		q = fmt.Sprintf("%.0f", v[2].value)
	}
	return "读 " + stripNumber(v[0], false) + "  写 " + stripNumber(v[1], false) + " MB/s  队列 " + q,
		"显存 " + decimal(v[3], "%") + "    内存 " + decimal(v[4], "%")
}

func (a *application) paintDiskContext(info *drawItem, n *diskNotice, row int) {
	w := &n.before
	if row == 7 {
		w = &n.after
	}
	top, bottom := info.area, info.area
	top.Bottom = (top.Top + top.Bottom) / 2
	bottom.Top = top.Bottom
	first, second := w.lines()
	fillRect.Call(info.dc, pointer(&info.area), a.slot)
	drawLineText(info.dc, a.small, top, first, diskPressureColor, 1)
	drawLineText(info.dc, a.small, bottom, second, textColor, 1)
}
