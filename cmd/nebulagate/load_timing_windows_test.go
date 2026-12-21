package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"native-launcher/internal/remote"
)

func timedFile(t *testing.T, dir, name, data string, at time.Time) {
	t.Helper()
	fixtureFile(t, dir, name, data)
	if err := os.Chtimes(filepath.Join(dir, name), at, at); err != nil {
		t.Fatal(err)
	}
}

func TestDynamicLoadClock(t *testing.T) {
	start := time.Unix(1800000000, 0)
	dir := t.TempDir()
	var c loadCurve
	last := 0
	check := func(offset, low, high int) {
		t.Helper()
		v := c.view(dir, start, start.Add(time.Duration(offset)*time.Second), 0)
		if v.percent < low || v.percent > high || v.percent < last {
			t.Fatalf("t=%d: %+v after %d", offset, v, last)
		}
		last = v.percent
	}
	check(0, 1, 4)
	check(4, 4, 4)
	timedFile(t, dir, "load-clean-start", "", start.Add(5*time.Second))
	check(5, 5, 5)
	check(9, 9, 9)
	timedFile(t, dir, "config.json", "{}", start.Add(10*time.Second))
	check(10, 15, 15)
	check(40, 45, 45)
	check(70, 75, 75)
	check(69, 75, 75)
	check(130, 85, 89)
	check(610, 89, 89)
	timedFile(t, dir, "load-verify", "", start.Add(611*time.Second))
	check(611, 90, 90)
	check(1000, 99, 99)
	if err := os.Remove(filepath.Join(dir, "load-verify")); err != nil {
		t.Fatal(err)
	}
	check(1001, 99, 99)
	dir = t.TempDir()
	last = 0
	check(1, 1, 4)
	timedFile(t, dir, "cache-cleanup.json", `{"outcome":"skipped"}`, start)
	check(2, 1, 4)
	timedFile(t, dir, "config.json", "{}", start.Add(3*time.Second))
	check(3, 15, 15)
	timedFile(t, dir, "load-verify", "", start.Add(4*time.Second))
	check(4, 90, 90)
}

func TestDynamicLoadTraining(t *testing.T) {
	root := t.TempDir()
	start := time.Unix(1800000000, 0)
	dir := filepath.Join(root, newRunID())
	path := filepath.Join(root, timingFile)
	binding := func(name, version, arg string) {
		fixtureFile(t, dir, "launch.json", fmt.Sprintf(`{"preset":{"_native_launch":{"name":%q,"source":"PrivatePath","engine":"strata","version":%q},"args":[%q]}}`, name, version, arg))
	}
	binding("private-model", "v1", "ctx=4096")
	k := timingKey(dir, false)
	if len(k) != 64 || k == timingKey(dir, true) {
		t.Fatal("cleanup collision")
	}
	for _, v := range [][3]string{{"other", "v1", "ctx=4096"}, {"private-model", "v2", "ctx=4096"}, {"private-model", "v1", "ctx=8192"}} {
		binding(v[0], v[1], v[2])
		if k == timingKey(dir, false) {
			t.Fatal("different launch grouped together")
		}
	}
	binding("private-model", "v1", "ctx=4096")
	timedFile(t, dir, "config.json", "{}", start.Add(time.Second))
	timedFile(t, dir, "load-verify", "", start.Add(11*time.Second))
	timedFile(t, dir, "status.json", `{"phase":"failed"}`, start.Add(12*time.Second))
	op := func() *modelOperation { return &modelOperation{next: filepath.Base(dir)} }
	op().learn(dir, start, true)
	timedFile(t, dir, "status.json", `{"phase":"ready"}`, start.Add(12*time.Second))
	canceled := op()
	canceled.canceled.Store(true)
	canceled.learn(dir, start, true)
	op().learn(dir, start, false)
	op().learn(dir, start.Add(3*time.Second), true)
	if regular(path) {
		t.Fatal("unaccepted run persisted")
	}
	one := op()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); one.learn(dir, start, true) }()
	}
	wg.Wait()
	g := timingGroups(path)
	if len(g) != 1 || len(g[0].Times) != 1 || g[0].Times[0] != (loadTimes{1000, 0, 10000, 1000}) {
		t.Fatal(g)
	}
	var curve loadCurve
	if got := curve.view(dir, start, start.Add(5*time.Second), 0); got.percent < 90 {
		t.Fatal("observed milestone must win", got)
	}
	if err := os.Remove(filepath.Join(dir, "load-verify")); err != nil {
		t.Fatal(err)
	}
	var fresh loadCurve
	if got := fresh.view(dir, start, start.Add(6*time.Second), 0); got.percent != 45 {
		t.Fatal("learned clock", got)
	}
	for i := 1; i <= 11; i++ {
		storeTiming(path, k, loadTimes{1000, 0, int64(10000 + i*100), 1000})
	}
	storeTiming(path, k, loadTimes{1000, 0, 150000, 1000})
	g = timingGroups(path)
	if len(g) != 1 || len(g[0].Times) != 10 || g[0].Times[0][2] != 10200 || readEstimate(dir, false)[2] != 10800 {
		t.Fatal(g)
	}
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	for _, secret := range []string{"PrivatePath", "private-model", "ctx=", filepath.Base(dir), "strata"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("sensitive history")
		}
	}
	for i := 0; i < 34; i++ {
		storeTiming(path, fmt.Sprintf("%064x", i), loadTimes{1000, 0, 10000, 1000})
	}
	if g = timingGroups(path); len(g) != 32 || g[0].Key != fmt.Sprintf("%064x", 2) {
		t.Fatal("group cap")
	}
	fixtureFile(t, root, timingFile, "{")
	if readEstimate(dir, false) != estimates(nil) {
		t.Fatal("corrupt history")
	}
}

func TestDynamicLoadSharedAndReady(t *testing.T) {
	a := &application{backend: backend{script: filepath.Join(t.TempDir(), "launcher.py")}}
	op := a.beginModel(true)
	defer op.cancel()
	dir := filepath.Join(a.backend.stateDir(), op.next)
	timedFile(t, dir, "config.json", "{}", op.since)
	home := a.loading(op.since.Add(30 * time.Second))
	var phone remote.State
	a.controlWake(&phone)
	if home.percent != 45 || phone.WakePercent != home.percent || phone.WakeStage != home.stage {
		t.Fatal(home, phone)
	}
	a.modelOp = nil
	a.model = serviceStatus{Run: op.next, Phase: "ready"}
	if got := a.loading(op.since.Add(31 * time.Second)); got.percent != 100 {
		t.Fatal(got)
	}
	a.model.Run = newRunID()
	if got := a.loading(op.since.Add(32 * time.Second)); got.percent != 0 {
		t.Fatal("stale completion", got)
	}
}

func TestDynamicLoadCleanupHistory(t *testing.T) {
	root := t.TempDir()
	start := time.Unix(1800000000, 0)
	dir := filepath.Join(root, newRunID())
	fixtureFile(t, dir, "launch.json", `{"preset":{"_native_launch":{"name":"model","engine":"basalt","version":"0.7"},"_native_basalt_config":{"models":[{"alias":"model"}]}}}`)
	timedFile(t, dir, "load-clean-start", "", start.Add(time.Second))
	timedFile(t, dir, "config.json", "{}", start.Add(5*time.Second))
	timedFile(t, dir, "load-verify", "", start.Add(25*time.Second))
	timedFile(t, dir, "status.json", `{"phase":"ready"}`, start.Add(26*time.Second))
	for _, outcome := range []string{"failed", "completed"} {
		fixtureFile(t, dir, "cache-cleanup.json", fmt.Sprintf(`{"outcome":%q}`, outcome))
		op := &modelOperation{next: filepath.Base(dir)}
		op.learn(dir, start, true)
		if outcome == "failed" && regular(filepath.Join(root, timingFile)) {
			t.Fatal("failed cleanup learned")
		}
	}
	if got := readEstimate(dir, true); got != (loadTimes{1000, 4000, 20000, 1000}) || readEstimate(dir, false) != estimates(nil) {
		t.Fatal(got)
	}
}
