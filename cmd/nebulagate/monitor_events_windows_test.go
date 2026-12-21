package main

import (
	"slices"
	"testing"
	"time"
)

func TestMonitorEventTransitions(t *testing.T) {
	base := time.Unix(1800000000, 0)
	var e monitorEvents
	for i, s := range []struct {
		model, image string
		yield        bool
	}{
		{"stopped", "failed", false}, // historical failure at launch
		{"starting", "loading", false},
		{"loading", "loading", false},
		{"ready", "generating", false},
		{"unavailable", "unavailable", false},
		{"ready", "generating", false},
		{"stopping", "releasing", true},
		{"stopped", "", true},
		{"stopped", "", false},
		{"loading", "", false},
		{"failed", "", false},
	} {
		e.observe(base.Add(time.Duration(i)*time.Second), s.model, "", s.image, s.yield)
	}
	end := base.Add(time.Minute)
	e.observe(end, "ready", "", "", false) // wake is not a known load
	var got []string
	e.visible(end, func(ev monitorEvent, _ int) { got = append(got, ev.label) })
	want := []string{"模型加载中", "绘图准备", "模型就绪", "绘图推理", "模型卸载中", "绘图释放资源", "游戏让路", "模型已停止", "绘图活动结束", "让路结束", "模型加载中", "模型异常"}
	if !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	e.observe(base, "ready", "", "", false)
	if e.count != 0 {
		t.Fatal("clock rollback left future events")
	}
}

func TestMonitorEventSelectionAndWindow(t *testing.T) {
	base := time.Unix(1800000000, 0)
	end := base.Add(10 * time.Minute)
	var e monitorEvents
	e.add(base, "A", greenColor)
	e.add(base.Add(time.Second), "B", amberColor)
	e.add(base.Add(5*time.Second), "C", errorColor)
	for _, width := range []int32{529, 661, 794} {
		area := rect{Right: width}
		x := plotX(area, eventIndex(end, base), monitorCount)
		for _, want := range []string{"A", "B", "A"} {
			e.pick(end, area, x)
			if e.selected.label != want {
				t.Fatalf("width %d selected %q, want %q", width, e.selected.label, want)
			}
		}
		e.pick(end, area, x-60)
		if !e.selected.at.IsZero() {
			t.Fatal("blank area selected an event")
		}
	}
	e.selected = e.ring[0]
	for i := range eventLimit {
		e.add(end.Add(time.Duration(i)*time.Second), "D", greenColor)
	}
	if e.count != eventLimit || !e.selected.at.IsZero() {
		t.Fatal("overwritten event still selected")
	}
	e.visible(end.Add(40*time.Minute), func(monitorEvent, int) { t.Fatal("expired event displayed") })
}

func TestMonitorPeakSelection(t *testing.T) {
	base := time.Unix(1800000000, 0)
	v := resourceView{long: true, at: base.Add(30 * time.Minute)}
	v.series[4].push(base, measured(900), false)
	v.series[4].push(base.Add(7*time.Second), measured(430), false)
	v.series[4].push(base.Add(8*time.Second), measured(4), false)
	v.series[4].push(v.at, reading{}, false)
	v.series[5].push(v.at, measured(0), false)
	if p := v.peak(4); !p.valid || p.value != 430 || !p.at.Equal(base.Add(7*time.Second)) {
		t.Fatalf("wrong retained read peak: %+v", p)
	}
	if v.peak(3).valid || v.peak(5).reading != measured(0) {
		t.Fatal("missing VRAM and measured zero write peak confused")
	}
}
