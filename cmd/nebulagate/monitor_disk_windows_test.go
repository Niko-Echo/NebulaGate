package main

import (
	"testing"
	"time"
)

func TestDiskPerformanceUnitsAndReset(t *testing.T) {
	base := diskSample{at: time.Unix(1800000000, 0), device: 2, read: 100, write: 500, readTime: 90000, writeTime: 10, readCount: 11, writeCount: 19, queueDepth: 50}
	cur := base
	cur.at = base.at.Add(2 * time.Second)
	cur.read += 8_000_000
	cur.write += 6_000_000
	cur.readTime += 75000
	cur.writeTime += 700000
	cur.readCount += 3
	cur.writeCount += 2
	cur.queueDepth = 4
	r, w, d := diskInterval(base, cur)
	if r != measured(4) || w != measured(3) || d.readMS != measured(2.5) || d.writeMS != measured(35) || d.queue != measured(4) {
		t.Fatal("expected MB/s, mean ms/op and instantaneous queue", r, w, d)
	}
	idle := base
	idle.at = cur.at
	idle.queueDepth = 0
	r, w, d = diskInterval(base, idle)
	if r != measured(0) || w != measured(0) || d.readMS.valid || d.writeMS.valid || d.queue != measured(0) {
		t.Fatal("no operations must not fabricate latency", r, w, d)
	}
	stalled := cur
	stalled.readTime = base.readTime
	r, _, d = diskInterval(base, stalled)
	if r != measured(4) || d.readMS.valid || d.writeMS != measured(35) {
		t.Fatal("stalled timer must not fabricate zero latency or hide throughput")
	}
	for _, change := range []func(*diskSample){
		func(c *diskSample) { c.readTime = 1 },
		func(c *diskSample) { c.readCount = 0 },
		func(c *diskSample) { c.read = 2 },
	} {
		reset := cur
		change(&reset)
		r, w, d = diskInterval(base, reset)
		if r.valid || d.readMS.valid || d.queue.valid || !w.valid || d.writeMS != measured(35) {
			t.Fatalf("reset leaked or damaged independent direction: %v %v %+v", r, w, d)
		}
	}
	for _, change := range []func(*diskSample){
		func(c *diskSample) { c.device++ },
		func(c *diskSample) { c.manager[0]++ },
		func(c *diskSample) { c.at = base.at },
		func(c *diskSample) { c.at = base.at.Add(time.Minute) },
		func(c *diskSample) { c.at = base.at.Add(-time.Second) },
	} {
		other := cur
		change(&other)
		r, w, d = diskInterval(base, other)
		if r.valid || w.valid || d != (diskMetrics{}) {
			t.Fatalf("invalid interval produced measurements %v %v %+v", r, w, d)
		}
	}
}

func TestDiskWritePressureGapBudget(t *testing.T) {
	base := time.Unix(1800000000, 0)
	var a application
	s := resourceSample{diskKey: "A", write: measured(1), diskIO: diskMetrics{writeMS: measured(40), queue: measured(0)}}
	tick := func(sec int, host bool) {
		a.acceptResources(s, base.Add(time.Duration(sec)*time.Second), host, !host)
	}
	tick(0, true)
	tick(2, false)
	tick(4, false)
	tick(5, true)
	e := &a.resourceView.events
	if e.count != 0 {
		t.Fatal("token-only ticks advanced disk pressure")
	}
	tick(10, true)
	if e.count != 1 || e.ring[0].label != "盘写持续高延迟" || e.ring[0].disk.rate[1] != measured(1) {
		t.Fatal("slow writes at low throughput not identified")
	}
	for sec := 25; sec < 70; sec += 5 {
		tick(sec, true)
	}
	if e.count != 1 {
		t.Fatal("sleep bypassed per-volume cooldown")
	}
	tick(70, true)
	if e.count != 2 {
		t.Fatal("pressure did not rearm after gap and cooldown")
	}
}

func TestDiskPeakKeepsMatchingLatency(t *testing.T) {
	base := time.Unix(1800000000, 0)
	var a application
	a.acceptResources(resourceSample{diskKey: "A", read: measured(500), write: measured(3), diskIO: diskMetrics{readMS: measured(2), queue: measured(1)}}, base, true, false)
	a.acceptResources(resourceSample{diskKey: "A", read: measured(50), write: measured(70), diskIO: diskMetrics{readMS: measured(48), writeMS: measured(10), queue: measured(6)}}, base.Add(2*time.Second), true, false)
	v := &a.resourceView
	read, write := v.peak(4), v.peak(5)
	if read.disk == nil || write.disk == nil || read.disk.readMS != measured(2) || read.disk.queue != measured(1) || write.disk.writeMS != measured(10) || write.disk.queue != measured(6) {
		t.Fatalf("peaks borrowed metrics from another sample: %+v %+v", read.disk, write.disk)
	}
	if p := v.plotPoint(4, historyLength-1, false); p.disk == nil || p.disk.readMS != measured(48) {
		t.Fatal("real-time sample lost its latency")
	}
	a.acceptResources(resourceSample{diskKey: "B"}, base.Add(4*time.Second), true, false)
	if v.peak(4).valid || v.peak(5).valid || v.pressure.read.hits != 0 {
		t.Fatal("disk switch retained previous metrics")
	}
}

func TestDiskPressureSustainHysteresisThrottle(t *testing.T) {
	base := time.Unix(1800000000, 0)
	var p diskPressure
	var events monitorEvents
	tick := func(sec int, ms, q float64) {
		s := resourceSample{read: measured(900), write: measured(800), diskIO: diskMetrics{readMS: measured(ms), writeMS: measured(2), queue: measured(q)}}
		p.observe(base.Add(time.Duration(sec)*time.Second), &s, &events)
	}
	for _, s := range []int{0, 2, 4} {
		tick(s, 1, 1)
	}
	tick(6, 40, 8)
	tick(8, 40, 9)
	tick(10, -1, -1)
	tick(12, 40, 10)
	tick(14, 30, 8)
	if events.count != 0 {
		t.Fatal("throughput, short spike or missing interval triggered event")
	}
	tick(16, 35, 8)
	if events.count != 2 || events.ring[0].disk.metrics.readMS != measured(35) || events.ring[1].label != "磁盘持续积压" {
		t.Fatal("sustained read/queue pressure not recorded independently")
	}
	tick(18, 22, 6)
	tick(20, 15, 3)
	tick(22, 20, 5)
	if !p.read.active || !p.queue.active {
		t.Fatal("rearmed in hysteresis band")
	}
	tick(24, 15, 3)
	tick(26, 10, 0)
	if p.read.active || p.queue.active {
		t.Fatal("did not rearm after recovery")
	}
	for s := 28; s < 76; s += 2 {
		tick(s, 50, 0)
	}
	if events.count != 2 {
		t.Fatal("pressure event spam")
	}
	tick(76, 50, 0)
	if events.count != 3 {
		t.Fatal("new sustained pressure not reported after cooldown")
	}
	tick(78, 50, 10)
	tick(80, 50, 10)
	tick(120, 50, 10)
	if events.count != 3 {
		t.Fatal("baseline crossed sleep gap")
	}
}
