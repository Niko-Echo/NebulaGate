package main

import (
	"testing"
	"time"
)

func TestLoadMotionLocalFrames(t *testing.T) {
	start := time.Unix(123456, 0)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	var m loadMotion
	ready := loadIndicator{stage: "已就绪", percent: 100}
	m.observe(start, time.Time{}, ready, true)
	if m.frame(start).percent != 0 {
		t.Fatal("warm flash")
	}
	s := loadIndicator{stage: "加载模型", percent: 15}
	m.observe(start, start, s, false)
	m.frame(at(250))
	if m.value <= 15 || m.value >= 16 {
		t.Fatal("no fractional movement", m.value)
	}
	s.percent = 90
	m.observe(at(500), start, s, false)
	if m.value >= 16 {
		t.Fatal("jump", m.value)
	}
	last := m.value
	for ms := 510; ms <= 2000; ms += 10 {
		m.frame(at(ms))
		if m.value < last || m.value-last > 3.2 || m.value >= 91 {
			t.Fatal(ms, m.value, last)
		}
		last = m.value
	}
	s.percent = 99
	m.observe(at(2010), start, s, false)
	if m.frame(at(60000)).percent != 99 || m.value >= 100 {
		t.Fatal("premature completion")
	}
	m.observe(at(60000), time.Time{}, loadIndicator{}, true)
	if m.frame(at(60349)).percent >= 100 || m.frame(at(60350)).percent != 100 {
		t.Fatal("fill length")
	}
	m.observe(at(60500), time.Time{}, ready, true)
	if m.frame(at(61349)).percent != 100 || m.frame(at(61350)).percent != 0 {
		t.Fatal("hold length")
	}
	m.observe(at(62000), time.Time{}, ready, true)
	if m.frame(at(62000)).percent != 0 {
		t.Fatal("hold restarted")
	}
}

func TestLoadMotionRestartAndAbort(t *testing.T) {
	var m loadMotion
	start := time.Unix(123456, 0)
	m.observe(start, start, loadIndicator{percent: 28}, false)
	m.observe(start, time.Time{}, loadIndicator{percent: 100}, true)
	if v := m.frame(start.Add(175 * time.Millisecond)); v.percent != 82 {
		t.Fatal(v)
	}
	next := start.Add(time.Second)
	m.observe(next, next, loadIndicator{percent: 2}, false)
	if m.frame(next).percent != 2 {
		t.Fatal("previous run carried over")
	}
	m.observe(next, time.Time{}, loadIndicator{}, false)
	if m.frame(next).percent != 0 || m.value != 0 {
		t.Fatal("abort")
	}
}
