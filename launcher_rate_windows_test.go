package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDragRatePeriods(t *testing.T) {
	old := captionRefresh
	defer func() { captionRefresh = old }()
	press := point{-1600, 200}
	var refresh uint32
	calls := 0
	captionRefresh = func(p point) uint32 {
		calls++
		if p != press {
			t.Fatalf("refresh queried at %v, want %v", p, press)
		}
		return refresh
	}
	for rate, ms := range map[dragRate]time.Duration{"": 8, drag125: 8, drag250: 4, drag500: 2} {
		if got := rate.period(press); got != ms*time.Millisecond || calls != 0 {
			t.Fatalf("%q: period %s, display queries %d", rate, got, calls)
		}
	}
	for hz, want := range map[uint32]time.Duration{
		0: 8 * time.Millisecond, 1: 8 * time.Millisecond,
		60: 16666667, 144: 6944445, 240: 4166667,
	} {
		refresh = hz
		if got := dragAuto.period(press); got != want {
			t.Fatalf("auto %d Hz: got %s, want %s", hz, got, want)
		}
	}
}

func TestDragRatePersistence(t *testing.T) {
	dir := t.TempDir()
	a := application{home: dir, dragRate: readDragRate(dir)}
	if a.dragRate != drag125 {
		t.Fatal("missing preference must default to 125 Hz")
	}
	for _, rate := range []dragRate{dragAuto, drag250, drag500, drag125} {
		if err := a.setDragRate(rate); err != nil || a.dragRate != rate || readDragRate(dir) != rate {
			t.Fatalf("setting %q: memory=%q disk=%q err=%v", rate, a.dragRate, readDragRate(dir), err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "drag-rate.txt"), []byte("250oops"), 0600); err != nil {
		t.Fatal(err)
	}
	if readDragRate(dir) != drag125 {
		t.Fatal("corrupt preference did not fall back to 125 Hz")
	}
	a.home = filepath.Join(dir, "missing")
	if err := a.setDragRate(drag500); err == nil || a.dragRate != drag125 {
		t.Fatal("failed write changed active cap")
	}
}
