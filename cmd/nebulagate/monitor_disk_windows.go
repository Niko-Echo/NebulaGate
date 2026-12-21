package main

import (
	"fmt"
	"time"
)

const (
	diskDetail  = 425
	diskPlotTop = 41
)

type diskMetrics struct {
	readMS, writeMS, queue reading
}

// A latency event need not coincide with the bucket's throughput peak.
type diskNotice struct {
	at            time.Time
	before, after diskWindow
	collecting    bool
	metrics       diskMetrics
	rate          [2]reading
}

func (d diskMetrics) caption(row int) string {
	ms := d.readMS
	if row == 5 {
		ms = d.writeMS
	}
	delay, depth := "—", "—"
	if ms.valid {
		switch {
		case ms.value > 0 && ms.value < 0.01:
			delay = "<0.01 ms"
		case ms.value < 10:
			delay = fmt.Sprintf("%.2f ms", ms.value)
		default:
			delay = decimal(ms, " ms")
		}
	}
	if d.queue.valid {
		depth = fmt.Sprintf("%.0f", d.queue.value)
	}
	return "平均延迟 " + delay + "   队列 " + depth
}

// Separate latches: alternating slow reads and writes are not a sustained
// problem in either direction. Only actual host observations count.
type pressureLatch struct {
	since, notified time.Time
	hits, lows      int
	active          bool
}

func (p *pressureLatch) observe(at time.Time, value reading, high, low float64) bool {
	if !value.valid {
		*p = pressureLatch{notified: p.notified}
		return false
	}
	if p.active {
		if value.value <= low {
			p.lows++
			if p.lows >= 2 {
				*p = pressureLatch{notified: p.notified}
			}
		} else {
			p.lows = 0
		}
		return false
	}
	if value.value < high {
		p.hits = 0
		return false
	}
	if p.hits == 0 {
		p.since = at
	}
	p.hits++
	if p.hits < 3 || at.Sub(p.since) < 4*time.Second || !p.notified.IsZero() && at.Sub(p.notified) < time.Minute {
		return false
	}
	p.active, p.notified = true, at
	return true
}

type diskPressure struct {
	context            diskContext
	last               time.Time
	read, write, queue pressureLatch
}

var diskPressureColor = rgb(72, 211, 214)

func (p *diskPressure) observe(now time.Time, sample *resourceSample, events *monitorEvents) {
	if now.Before(p.last) {
		p.reset()
	} else if !p.last.IsZero() && now.Sub(p.last) > monitorGap {
		p.context.stop()
		// A gap cancels the streak, not the per-volume notification budget.
		for _, latch := range []*pressureLatch{&p.read, &p.write, &p.queue} {
			*latch = pressureLatch{notified: latch.notified}
		}
	}
	if now.Equal(p.last) {
		return
	}
	p.last = now
	d := sample.diskIO
	current := diskObservation{at: now, values: diskValues{
		sample.read, sample.write, d.queue,
		memoryPercent(sample.vram, sample.vramTotal), memoryPercent(sample.ram, sample.ramTotal),
	}}
	p.context.advance(current)
	var notice *diskNotice
	notify := func(label string) {
		if notice == nil {
			notice = &diskNotice{at: now, metrics: d, rate: [2]reading{sample.read, sample.write}}
			p.context.begin(notice)
		}
		events.add(now, label, diskPressureColor).disk = notice
	}
	if p.read.observe(now, d.readMS, 30, 15) {
		notify("盘读持续高延迟")
	}
	if p.write.observe(now, d.writeMS, 30, 15) {
		notify("盘写持续高延迟")
	}
	if p.queue.observe(now, d.queue, 8, 3) {
		notify("磁盘持续积压")
	}
	p.context.remember(current)
}
