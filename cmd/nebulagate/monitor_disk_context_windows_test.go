package main

import (
	"strings"
	"testing"
	"time"
)

func TestDiskContextBoundariesAndPeaks(t *testing.T) {
	base := time.Unix(1800000000, 0)
	var a application
	tick := func(sec int, read, write, ram, vram float64) {
		d := diskMetrics{readMS: measured(1), queue: measured(0)}
		if sec >= -4 && sec <= 0 {
			d.readMS, d.queue = measured(35), measured(9)
		}
		a.acceptResources(resourceSample{diskKey: "A", diskIO: d, read: measured(read), write: measured(write),
			ram: measured(ram), ramTotal: 100, vram: measured(vram), vramTotal: 100}, base.Add(time.Duration(sec)*time.Second), true, false)
	}
	for sec := -80; sec <= -32; sec += 2 {
		tick(sec, 900, 900, 100, 100)
	}
	tick(-30, 800, 1, 32, 8)
	for sec := -28; sec < 0; sec += 2 {
		tick(sec, 12, 60, 65, 91)
	}
	tick(0, 999, 999, 100, 100)
	e := &a.resourceView.events
	n := e.ring[0].disk
	if e.count != 2 || n == nil || e.ring[1].disk != n || !n.collecting || !n.before.complete || n.before.count != 15 || n.after.count != 0 {
		t.Fatal("concurrent pressure events did not share a complete pre-window")
	}
	if got := n.before.peaks(); got != (diskValues{measured(800), measured(60), measured(9), measured(91), measured(65)}) {
		t.Fatal("wrong pre-window peaks", got)
	}
	e.selected = e.ring[0]
	a.acceptResources(resourceSample{read: measured(9000)}, base.Add(time.Second), false, true)
	for sec := 2; sec < 30; sec += 2 {
		tick(sec, 1, 2, 48, -1)
	}
	tick(30, 0, 123, 20, -1)
	tick(32, 9000, 9000, 100, 100)
	if n.collecting || !n.after.complete || n.after.count != 15 || n.rate[0] != measured(999) || e.selected.disk != n {
		t.Fatal("post-window did not freeze separately from trigger")
	}
	if got := n.after.peaks(); got != (diskValues{measured(1), measured(123), measured(0), {}, measured(48)}) {
		t.Fatal("wrong post-window or missing treated as zero", got)
	}
}

func TestDiskContextInterrupted(t *testing.T) {
	base := time.Unix(1800000000, 0)
	for _, why := range []string{"switch", "sleep", "rollback"} {
		t.Run(why, func(t *testing.T) {
			var a application
			s := resourceSample{diskKey: "A", diskIO: diskMetrics{queue: measured(8)}, read: measured(10)}
			for _, sec := range []int{0, 5, 10, 15} {
				a.acceptResources(s, base.Add(time.Duration(sec)*time.Second), true, false)
			}
			n := a.resourceView.events.ring[0].disk
			if n == nil || n.before.complete || !n.collecting || !strings.Contains(n.windowTitle(7), "采集中") {
				t.Fatal("startup coverage incorrectly reported")
			}
			at := base.Add(20 * time.Second)
			switch why {
			case "switch":
				s.diskKey = "B"
			case "sleep":
				at = base.Add(28 * time.Second)
			case "rollback":
				at = base.Add(-time.Second)
			}
			s.read = measured(999)
			a.acceptResources(s, at, true, false)
			if n.after.count != 1 || n.after.peaks()[0] != measured(10) || n.collecting || n.after.complete || !strings.Contains(n.windowTitle(7), "不完整") {
				t.Fatal("interrupted snapshot absorbed unrelated samples")
			}
		})
	}
}
