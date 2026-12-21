package main

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Outlives gateway replacement. Unlike the inference lease this covers tool
// handoffs, review, queued work and the final streamed byte. Probes never enter.
type taskClock struct {
	sync.Mutex
	active int
	last   time.Time
}

func (c *taskClock) begin() func() {
	c.Lock()
	c.active++
	c.Unlock()
	return func() { c.Lock(); c.active--; c.last = time.Now(); c.Unlock() }
}
func (c *taskClock) touch() { c.Lock(); c.last = time.Now(); c.Unlock() }
func (c *taskClock) idle(now time.Time) time.Duration {
	c.Lock()
	defer c.Unlock()
	if c.active != 0 || c.last.IsZero() {
		return 0
	}
	return max(0, now.Sub(c.last))
}
func (a *application) idleLimit() time.Duration {
	if a.wake.mode() != wakeAuto {
		return 0
	}
	return time.Duration(a.wake.policy().Idle) * time.Minute
}
func (a *application) observeIdle(now time.Time) bool {
	if a.model.Phase != "ready" || !runID.MatchString(a.model.Run) {
		a.idleRun = ""
		return false
	}
	if a.idleRun != a.model.Run || a.monitor.resourceGameBusy() || !a.modelActionsAvailable() || a.confirming || a.modelOp != nil || a.inSizeMove || slots.waiting.Load() != 0 {
		a.idleRun = a.model.Run
		slots.activity.touch()
		return false
	}
	limit := a.idleLimit()
	if limit <= 0 || now.Before(a.nextIdleCheck) || slots.activity.idle(now) < limit {
		return false
	}
	a.nextIdleCheck = now.Add(15 * time.Second)
	return true
}

// Run the potentially large queue scan on the polling worker. Every local
// enqueue/claim holds a task or owner lease; a completion invalidates this scan.
func idleQueueClear(dir string) bool {
	entries, err := os.ReadDir(imagesDirFor(dir))
	if err != nil {
		return os.IsNotExist(err)
	}
	for _, e := range entries {
		name := e.Name()
		if len(name) != 37 || name[32:] != ".json" || !imageJobID.MatchString(name[:32]) {
			continue
		}
		j, err := readImageJob(dir, name[:32])
		if err != nil || j.Phase == "queued" || j.Phase == "running" {
			return false
		}
	}
	return true
}

// UI thread: never wait for a task/owner. Revalidate the exact run under
// the same lock the supervisor uses to publish readiness and active.json.
func (a *application) commitIdle(id string) bool {
	if !runID.MatchString(id) || a.model.Run != id || a.idleRun != id || a.model.Phase != "ready" || !a.modelActionsAvailable() || a.confirming || a.modelOp != nil || a.pending != nil || a.inSizeMove || a.wakeOp != nil || !slots.owner.TryLock() {
		return false
	}
	defer slots.owner.Unlock()
	if a.imageWorker != nil && a.imageWorker.pending != nil {
		return false
	}
	if !slots.requests.TryLock() {
		return false
	}
	defer slots.requests.Unlock()
	if !a.wake.mu.TryLock() {
		return false
	}
	defer a.wake.mu.Unlock()
	if a.wake.active != nil {
		return false
	}
	dir := a.backend.stateDir()
	lock, err := tryStateLock(filepath.Join(dir, "control.lock"), true)
	if err != nil || lock == nil {
		return false
	}
	defer lock.Close()
	run, err := a.backend.activeRun()
	if err != nil || run != filepath.Join(dir, id) || !supervisorLive(run) || !regular(filepath.Join(run, "idle-grace-v1")) {
		return false
	}
	var s struct{ Phase string }
	var owner runOwner
	if readJSON(filepath.Join(run, "status.json"), &s) != nil || s.Phase != "ready" || readJSON(filepath.Join(run, "owner.json"), &owner) != nil || owner.Run != id || !owner.live() {
		return false
	}
	stop := filepath.Join(run, "stop")
	if _, err := os.Lstat(stop); !os.IsNotExist(err) {
		return false
	}
	c := &slots.activity
	if !c.TryLock() {
		return false
	}
	defer c.Unlock()
	limit := a.idleLimit()
	if limit <= 0 || c.active != 0 || c.last.IsZero() || time.Since(c.last) < limit || slots.waiting.Load() != 0 || slots.draining.Load() || a.monitor.resourceGameBusy() {
		return false
	}
	if atomicWrite(stop, []byte("idle-grace-v1")) != nil {
		return false
	}
	c.last = time.Now()
	a.modelGeneration++
	a.model.Phase = "stopping"
	return true
}
