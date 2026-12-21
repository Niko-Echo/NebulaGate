package main

import (
	"fmt"
	"time"
)

const (
	monitorBucket = 5 * time.Second
	monitorCount  = 360
	monitorGap    = monitorBucket + 2*time.Second
)

type monitorPoint struct {
	reading
	disk  *diskMetrics
	at    time.Time
	start bool
}

// Absolute timestamps guard against stale ring slots after sleep. A missing
// observation breaks continuity without erasing an earlier peak in its bucket.
type monitorSeries struct {
	slots [monitorCount]monitorPoint
	last  time.Time
	gap   bool
}

func bucketOf(t time.Time) int64 { return t.Unix() / int64(monitorBucket/time.Second) }

func (s *monitorSeries) push(at time.Time, v reading, boundary bool) {
	s.pushSample(at, v, boundary, nil)
}

func (s *monitorSeries) pushSample(at time.Time, v reading, boundary bool, disk *diskMetrics) {
	at = at.Round(0)
	if !s.last.IsZero() && at.UnixNano() < s.last.UnixNano() {
		*s = monitorSeries{}
	}
	b := bucketOf(at)
	p := &s.slots[b%monitorCount]
	if !p.valid || bucketOf(p.at) != b {
		*p = monitorPoint{}
	}
	if !v.valid {
		s.gap = true
		return
	}
	p.start = p.start || boundary || s.gap || s.last.IsZero() || b-bucketOf(s.last) > 1 || at.Sub(s.last) > monitorGap
	if !p.valid || v.value >= p.value {
		p.at, p.reading, p.disk = at, v, disk
	}
	s.last, s.gap = at, false
}

func (s *monitorSeries) point(end time.Time, i int) monitorPoint {
	b := bucketOf(end) - int64(monitorCount-1-i)
	if b >= 0 {
		if p := s.slots[b%monitorCount]; p.valid && bucketOf(p.at) == b {
			return p
		}
	}
	return monitorPoint{}
}

func monitorColor(row int, v reading) uintptr {
	if row == 3 && v.valid {
		if v.value >= 97 {
			return imageRed
		}
		if v.value >= 92 {
			return amberColor
		}
	}
	return resourceColors[row]
}

func vramAnomaly(row int, v reading) bool {
	return row == 3 && v.valid && v.value >= 92
}

func diskPeak(row int, v reading) bool {
	return (row == 4 || row == 5) && v.valid && v.value > 300
}

func (v *resourceView) plotPoint(row, i int, long bool) monitorPoint {
	if long {
		return v.series[row].point(v.at, i)
	}
	h := &v.history[row]
	j := (h.next + i) % historyLength
	return monitorPoint{reading: h.values[j], at: h.times[j], disk: h.disk[j]}
}

func plotX(area rect, i, count int) int32 {
	return area.Left + 2 + int32(i)*(area.Right-area.Left-4)/int32(count-1)
}

func plotY(area rect, value, scale float64) int32 {
	return area.Bottom - 2 - int32(min(1, value/scale)*float64(area.Bottom-area.Top-4))
}

// Multiple buckets share a column at 96 DPI. Use the same projections as
// painting, so even two adjacent peaks can be inspected independently.
func (v *resourceView) pick(row int, area rect, pt point, scale float64) monitorPoint {
	if pt.X < area.Left || pt.X >= area.Right || pt.Y < area.Top || pt.Y >= area.Bottom {
		return monitorPoint{}
	}
	n := historyLength
	if v.long {
		n = monitorCount
	}
	tol := max(int32(3), (area.Right-area.Left)/64)
	var best monitorPoint
	bestDist := int32(1 << 30)
	for i := range n {
		dx := pt.X - plotX(area, i, n)
		if dx < -tol || dx > tol {
			continue
		}
		p := v.plotPoint(row, i, v.long)
		if !p.valid || p.at.IsZero() {
			continue
		}
		dy := pt.Y - plotY(area, p.value, scale)
		d := dx*dx + dy*dy
		if d <= tol*tol && (d < bestDist || d == bestDist && p.value > best.value) {
			best, bestDist = p, d
		}
	}
	return best
}

// Drop the pinned caption together with its dot when the point rolls off,
// the round changes, or a higher peak replaces it in the open bucket.
func (v *resourceView) validatePick() {
	if !v.picked.valid {
		return
	}
	if v.long {
		age := bucketOf(v.at) - bucketOf(v.picked.at)
		if age >= 0 && age < monitorCount {
			if p := v.plotPoint(v.pickRow, monitorCount-1-int(age), true); p.valid && p.at.Equal(v.picked.at) {
				return
			}
		}
	} else {
		for i := range historyLength {
			if p := v.plotPoint(v.pickRow, i, false); p.valid && p.at.Equal(v.picked.at) {
				return
			}
		}
	}
	v.picked = monitorPoint{}
}

func (a *application) selectMonitorPoint(row int) {
	if a.diskContextFor(row) != nil {
		a.resourceView.events.selected = monitorEvent{}
		a.refreshResourcePage()
		return
	}
	h := a.controls[detailGraph+row].handle
	pos, _, _ := user.NewProc("GetMessagePos").Call()
	pt := point{int32(int16(pos)), int32(int16(pos >> 16))}
	var area rect
	if ok, _, _ := user.NewProc("ScreenToClient").Call(h, pointer(&pt)); ok == 0 {
		return
	}
	getClientRect.Call(h, pointer(&area))
	v := &a.resourceView
	p := v.pick(row, area, pt, a.traceScale(row, v.long))
	v.events.selected = monitorEvent{}
	if !p.valid || (v.pickRow == row && v.picked.valid && !v.picked.at.IsZero() && p.at.Equal(v.picked.at)) {
		v.picked = monitorPoint{}
	} else {
		v.picked, v.pickRow = p, row
	}
	a.renderPerformance(a.monitor.sample)
}

func monitorCaption(name string, row int, p monitorPoint) string {
	unit := [resourceRows]string{"%", "%", "%", "%", " MB/s", " MB/s", " tok/s", " tok/s"}
	if name == "" {
		name = resourceNames[row]
	}
	return fmt.Sprintf("%s  %s  %s", name, p.at.Format("15:04:05"), decimal(p.reading, unit[row]))
}
