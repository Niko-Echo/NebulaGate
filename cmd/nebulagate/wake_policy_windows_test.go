package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"native-launcher/internal/remote"
)

func TestWakePolicyMigration(t *testing.T) {
	for raw, want := range map[string]string{"auto": "custom", "on": "on", "off": "off", "broken": "off", "": "off"} {
		dir := t.TempDir()
		fixtureFile(t, dir, wakeFile, raw)
		p, e := loadWakePolicy(dir)
		if e != nil || p.Mode != want || p.Idle != 0 || !p.Game || !p.Manual {
			t.Fatal(raw, p, e)
		}
		if old, e := os.ReadFile(filepath.Join(dir, wakeFile)); e != nil || string(old) != raw {
			t.Fatal("legacy modified")
		}
		p.Mode = "custom"
		p.Idle = 15
		p.Timeout = 180
		p.Cooldown = 30
		if e = p.save(dir); e != nil {
			t.Fatal(e)
		}
		var w chatWake
		w.apply(p)
		batch, _ := w.join("fixture")
		if batch.limit() != 180*time.Second {
			t.Fatal("timeout")
		}
		w.finish(batch, "failed")
		if time.Until(w.cooldown) < 29*time.Second {
			t.Fatal("cooldown")
		}
		w.manualUnload()
		got, e := loadWakePolicy(dir)
		if e != nil || got != p || w.mode() != wakePaused {
			t.Fatal(got, e)
		}
		var restart chatWake
		restart.apply(got)
		if restart.mode() != wakeAuto {
			t.Fatal("pause persisted")
		}
		got.Manual = false
		w.apply(got)
		w.manualUnload()
		if w.mode() != wakeAuto {
			t.Fatal("unexpected pause")
		}
		fixtureFile(t, dir, wakePolicyFile, `{"schema":2,"mode":"on"}`)
		if bad, e := loadWakePolicy(dir); e == nil || bad.Mode != "off" {
			t.Fatal("unsafe fallback", bad)
		}
	}
}

func TestWakeCustomGameAndProgress(t *testing.T) {
	a := &application{gatewayIntent: gatewayIntent{Running: true, Share: true}, gateway: gatewayPhases("running", "running")}
	a.wake.listener.Store(&nativeGateway{})
	p := defaultWakePolicy()
	p.Mode = "custom"
	p.Game = false
	a.wake.apply(p)
	a.monitor.game.Store(&gameDetection{since: time.Now()})
	if a.wakeGameBlock() == "" {
		t.Fatal("performance protection bypass")
	}
	c := defaultMonitor()
	c.Mode = gameBalanced
	a.monitor.settings.Store(&c)
	if a.wakeGameBlock() != "" {
		t.Fatal("balanced coexistence blocked")
	}
	p.Game = true
	a.wake.apply(p)
	if state, _ := a.wakeStandby(); state != "paused_game" {
		t.Fatal(state)
	}
	a.monitor.game.Store(nil)
	if state, h := a.wakeStandby(); state != "standby" || !strings.Contains(h, "待命") {
		t.Fatal(state, h)
	}
	a.wake.manualUnload()
	var s remote.State
	a.controlWake(&s)
	if !s.CanResume || s.WakeState != "paused_manual" {
		t.Fatal(s)
	}
	a.wake.resumeAuto()
	b, _ := a.wake.join("private-name")
	dir := t.TempDir()
	b.run.Store(&dir)
	b.since = time.Now().Add(-5 * time.Second)
	a.modelOp = &modelOperation{next: newRunID(), since: b.since}
	for _, row := range []struct {
		file      string
		low, high int
	}{{"cache-cleaning", 5, 14}, {"config.json", 15, 89}, {"ready.json", 90, 99}} {
		fixtureFile(t, dir, row.file, "{}")
		s = remote.State{}
		a.controlWake(&s)
		data, _ := json.Marshal(s)
		if s.WakeElapsed < 5 || s.WakeWaiting != 1 || s.WakePercent < row.low || s.WakePercent > row.high || strings.Contains(string(data), b.name) {
			t.Fatal(s)
		}
	}
	a.wake.finish(b, "")
	a.model = serviceStatus{Phase: "ready", Run: a.modelOp.next}
	a.modelOp = nil
	if v := a.loading(time.Now()); v.percent != 100 || v.elapsed < 5 {
		t.Fatal(v)
	}
	if v := a.loading(time.Now().Add(5 * time.Second)); v.percent != 0 {
		t.Fatal(v)
	}
}

func TestWakeIdleAdmission(t *testing.T) {
	id := newRunID()
	a := &application{backend: backend{script: filepath.Join(t.TempDir(), "launcher.py")}, model: serviceStatus{Run: id, Phase: "ready"}, gatewayIntent: gatewayIntent{Running: true, Share: true}}
	dir := a.backend.stateDir()
	run := filepath.Join(dir, id)
	fixtureFile(t, dir, "active.json", `{"run":"`+id+`"}`)
	fixtureFile(t, run, "status.json", `{"phase":"ready"}`)
	fixtureFile(t, run, "live.lock", "")
	live, e := tryStateLock(filepath.Join(run, "live.lock"), true)
	if e != nil || live == nil {
		t.Fatal(e)
	}
	defer live.Close()
	var created, exit, kernelTime, userTime windows.Filetime
	if e := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exit, &kernelTime, &userTime); e != nil {
		t.Fatal(e)
	}
	owner := runOwner{id, uint32(os.Getpid()), uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)}
	raw, _ := json.Marshal(owner)
	fixtureFile(t, run, "owner.json", string(raw))
	p := defaultWakePolicy()
	p.Mode = "custom"
	p.Idle = 1
	a.wake.apply(p)
	if a.observeIdle(time.Now()) {
		t.Fatal("immediate unload")
	}
	expire := func() {
		slots.activity.Lock()
		slots.activity.last = time.Now().Add(-2 * time.Minute)
		slots.activity.Unlock()
	}
	defer slots.activity.touch()
	expire()
	if a.commitIdle(id) {
		t.Fatal("legacy supervisor")
	}
	fixtureFile(t, run, "idle-grace-v1", "")
	endA, endB := slots.activity.begin(), slots.activity.begin()
	endA()
	if a.commitIdle(id) {
		t.Fatal("task still running")
	}
	endB()
	if a.commitIdle(id) {
		t.Fatal("last task just completed")
	}
	expire()
	slots.requests.RLock()
	committed := a.commitIdle(id)
	slots.requests.RUnlock()
	if committed {
		t.Fatal("stream active")
	}
	b, _ := a.wake.join("fixture")
	if a.commitIdle(id) {
		t.Fatal("queued wake")
	}
	a.wake.finish(b, "")
	a.monitor.game.Store(&gameDetection{since: time.Now()})
	if a.commitIdle(id) {
		t.Fatal("game")
	}
	a.monitor.game.Store(nil)
	a.busy = true
	if a.commitIdle(id) {
		t.Fatal("manual action")
	}
	a.busy = false
	j := imageJob{Schema: 1, ID: newRunID(), Phase: "queued"}
	if writeImageJob(dir, j) != nil || idleQueueClear(dir) {
		t.Fatal("image queue")
	}
	j.Phase = "completed"
	if writeImageJob(dir, j) != nil || !idleQueueClear(dir) {
		t.Fatal("queue never cleared")
	}
	p.Mode = "on"
	a.wake.apply(p)
	if a.commitIdle(id) {
		t.Fatal("always on")
	}
	p.Mode = "custom"
	a.wake.apply(p)
	if !a.commitIdle(id) {
		t.Fatal("idle commit failed")
	}
	stop, _ := os.ReadFile(filepath.Join(run, "stop"))
	if string(stop) != "idle-grace-v1" || regular(filepath.Join(run, "force.json")) || !a.wake.mode().allowed() || !a.gatewayIntent.Running || !a.gatewayIntent.Share {
		t.Fatal("unexpected idle side effects")
	}
}
