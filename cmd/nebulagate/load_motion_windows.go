package main

import (
	"math"
	"time"
)

// Presentation only. The control API, scheduler and SSE use the original
// observations. A frame never reads files, probes the engine or queues work.
type loadMotion struct {
	start, at, finish time.Time
	from, value       float64
	sample            loadIndicator
}

const (
	loadFill = 350 * time.Millisecond
	loadHold = time.Second
)

func (m *loadMotion) observe(now, start time.Time, v loadIndicator, ready bool) {
	if v.percent > 0 && v.percent < 100 {
		if !m.start.Equal(start) || m.sample.percent == 0 || !m.finish.IsZero() {
			*m = loadMotion{start: start, at: now, from: float64(v.percent), value: float64(v.percent), sample: v}
			return
		}
		m.frame(now)
		if v.percent > m.sample.percent {
			m.at, m.from = now, m.value
		}
		v.percent = max(v.percent, m.sample.percent)
		m.sample = v
		return
	}
	if !ready {
		*m = loadMotion{}
		return
	}
	// Do not animate an already warm model or restart the hold when the
	// server repeats 100%. A direct transition to ready may have no percent.
	if m.sample.percent != 0 && m.finish.IsZero() {
		m.frame(now)
		m.finish, m.from = now, m.value
		m.sample.elapsed = max(m.sample.elapsed, v.elapsed)
		m.sample.waiting = 0
	}
}

func (m *loadMotion) frame(now time.Time) loadIndicator {
	v := m.sample
	if v.percent == 0 {
		return v
	}
	if !m.finish.IsZero() {
		d := now.Sub(m.finish)
		if d >= loadFill+loadHold {
			*m = loadMotion{}
			return loadIndicator{}
		}
		if d >= loadFill {
			m.value = 100
			v.stage, v.percent = "已就绪", 100
			return v
		}
		u := 1 - float64(max(0, d))/float64(loadFill)
		m.value = max(m.value, 100-(100-m.from)*u*u)
		v.stage = "已就绪"
	} else {
		t := max(0., now.Sub(m.at).Seconds())
		// Drift by less than one source unit between updates. Repeated
		// samples never reset the clock or let a stalled phase run away.
		target := float64(v.percent)
		m.value = max(m.value, m.from+(target-m.from)*(1-math.Exp(-t/.24))+.95*(1-math.Exp(-t/1.6)))
	}
	v.percent = min(99, int(m.value))
	return v
}

func (a *application) loadTimer(on bool) {
	if on == a.loadTicking || a.hwnd == 0 {
		return
	}
	if on {
		id, _, _ := setWindowTimer.Call(a.hwnd, timerLoadFrame, 33, 0)
		a.loadTicking = id != 0
	} else {
		killWindowTimer.Call(a.hwnd, timerLoadFrame)
		a.loadTicking = false
	}
}

func (a *application) animateLoad(now time.Time) {
	if !a.loadTicking {
		return
	}
	if a.page != homePage || a.closing || !a.panelShown() {
		a.loadTimer(false)
		return
	}
	old := a.motion.value
	v := a.motion.frame(now)
	if v.percent == 0 {
		a.loadTimer(false)
		a.loadView = v
		a.paintTextStatus()
		return
	}
	if v != a.loadView {
		a.loadView = v
		a.textIfChanged(modelStatus, "●  "+v.caption())
	} else if old != a.motion.value {
		h := a.controls[modelStatus].handle
		var r rect
		getClientRect.Call(h, pointer(&r))
		r.Left += int32(a.px(12))
		r.Top = r.Bottom - int32(a.px(4))
		if int(float64(r.Right-r.Left)*old/100) != int(float64(r.Right-r.Left)*a.motion.value/100) {
			user.NewProc("InvalidateRect").Call(h, pointer(&r), 0)
		}
	}
}
