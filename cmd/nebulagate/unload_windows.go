package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

// The UI owns one manual operation. next is reserved before waiting for
// streams, validation or a detached supervisor; a reload has both IDs.
type modelOperation struct {
	learnOnce      sync.Once
	curve          loadCurve
	since          time.Time
	previous, next string
	canceled       atomic.Bool
	ctx            context.Context
	cancel         context.CancelFunc
}

func newRunID() string {
	var id [16]byte
	rand.Read(id[:])
	return fmt.Sprintf("%x", id)
}

func (a *application) beginModel(load bool) *modelOperation {
	op := &modelOperation{since: time.Now()}
	op.ctx, op.cancel = context.WithCancel(context.Background())
	if modelLive(a.model.Phase) {
		op.previous = a.model.Run
	}
	if load {
		op.next = newRunID()
		a.readyUntil = time.Time{}
		a.loadRun, a.loadSince = op.next, op.since
		if a.wakeOp != nil {
			a.loadSince = a.wakeOp.since
		} else {
			a.wake.manual.Store(op)
		}
	}
	a.modelOp = op
	a.modelGeneration++
	return op
}

func (op *modelOperation) acquire() (func(), error) {
	slots.waiting.Add(1)
	slots.epoch.Add(1)
	for !op.canceled.Load() {
		if slots.owner.TryLock() {
			slots.draining.Store(true)
			for !op.canceled.Load() {
				if slots.requests.TryLock() {
					slots.draining.Store(false)
					return func() {
						slots.requests.Unlock()
						slots.owner.Unlock()
						slots.waiting.Add(-1)
					}, nil
				}
				time.Sleep(25 * time.Millisecond)
			}
			slots.draining.Store(false)
			slots.owner.Unlock()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	slots.waiting.Add(-1)
	return nil, context.Canceled
}

func (a *application) forceMode() bool {
	return a.modelOp != nil && !a.modelOp.canceled.Load() ||
		a.model.Phase == "starting" || a.model.Phase == "loading" || a.model.Phase == "stopping"
}

func (a *application) unloadAction() (string, bool) {
	label := "卸载模型"
	on := !a.busy && modelLive(a.model.Phase)
	if a.forceMode() {
		label, on = "强制卸载", true
	}
	return label, on && !a.closing && !a.forcing && !a.confirming
}

func (a *application) updateUnload() {
	label, enabled := a.unloadAction()
	a.textIfChanged(stopModel, label)
	a.enabled(stopModel, enabled)
}

func (a *application) unload() {
	if a.forceMode() {
		a.confirmForce()
		return
	}
	if a.busy || !modelLive(a.model.Phase) {
		return
	}
	a.wake.manualUnload()
	op := a.beginModel(false)
	a.work("正在卸载预览模型…", func() (string, error) {
		release, err := op.acquire()
		if err != nil {
			return "", err
		}
		defer release()
		if !runID.MatchString(op.previous) || op.canceled.Load() {
			return "", errRunChanged
		}
		b := a.backend.activeBridge()
		ctx, cancel := context.WithTimeout(op.ctx, 55*time.Second)
		defer cancel()
		cmd, err := b.command(ctx, filepath.Join(filepath.Dir(b.script), "preview_bridge.py"), "stop-owned", op.previous)
		if err != nil {
			return "", err
		}
		_, err = runCommand(cmd)
		if err == nil {
			a.queue(func() {
				if a.model.Run == op.previous {
					a.model = serviceStatus{Phase: "stopped"}
					a.renderStatus()
				}
			})
		}
		return "已卸载预览模型", err
	})
}

var errRunChanged = errors.New("无法确认当前模型运行身份或状态已变更，请刷新后重试")

type runOwner struct {
	Run     string `json:"run"`
	PID     uint32 `json:"pid"`
	Created uint64 `json:"created"`
}

func (owner runOwner) live() bool {
	// Query only. Never open a process for termination, even on a match.
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, owner.PID)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil ||
		uint64(created.HighDateTime)<<32|uint64(created.LowDateTime) != owner.Created {
		return false
	}
	state, err := windows.WaitForSingleObject(h, 0)
	return err == nil && state == uint32(windows.WAIT_TIMEOUT)
}

type forceTarget struct {
	owner   runOwner
	pending string
}

// Snapshot before the modal dialog, then compare again under the same lock
// used to publish active.json and readiness. Never follow an active-run switch.
func (b backend) forceTarget(status serviceStatus, op *modelOperation) (forceTarget, error) {
	var target forceTarget
	run, err := b.activeRun()
	if err != nil {
		return target, err
	}
	id := filepath.Base(run)
	if op != nil {
		target.pending = op.next
		if op.next != "" && id != op.next && (run == "" || !supervisorLive(run)) {
			return target, nil
		}
		if id != op.previous && id != op.next {
			return target, errRunChanged
		}
	} else if id != status.Run {
		return target, errRunChanged
	}
	var state struct{ Phase, Backend string }
	if run == "" || !supervisorLive(run) || readJSON(filepath.Join(run, "status.json"), &state) != nil {
		return target, errRunChanged
	}
	stopping := regular(filepath.Join(run, "stop"))
	if state.Phase == "ready" && !stopping {
		if op != nil && op.next != "" && id == op.previous {
			// Reload validation is still running. Cancel only its future start.
			return target, nil
		}
		if !(op != nil && op.next == "" || status.Phase == "loading" && state.Backend == "basalt" && status.Run == id) {
			return target, errRunChanged
		}
	} else if state.Phase != "starting" && state.Phase != "ready" {
		return target, errRunChanged
	}
	if readJSON(filepath.Join(run, "owner.json"), &target.owner) != nil ||
		target.owner.Run != id || !target.owner.live() {
		return target, errRunChanged
	}
	return target, nil
}

func (b backend) requestForce(target forceTarget, status serviceStatus, op *modelOperation) error {
	// Lazy Basalt loading is a probe result, not a status.json phase.
	if status.Phase == "loading" && op == nil {
		now, err := b.modelStatus()
		if err != nil || now.Run != status.Run || now.Phase != status.Phase {
			return errRunChanged
		}
	}
	dir := b.stateDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		lock, err := tryStateLock(filepath.Join(dir, "control.lock"), true)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Close()
			break
		}
		if time.Now().After(deadline) {
			return errors.New("模型控制锁繁忙，请重试")
		}
		time.Sleep(25 * time.Millisecond)
	}
	current, err := b.forceTarget(status, op)
	if err != nil || current != target {
		return errRunChanged
	}
	if target.pending != "" && target.pending != target.owner.Run {
		if !runID.MatchString(target.pending) {
			return errRunChanged
		}
		if err := atomicWrite(filepath.Join(dir, "cancel-"+target.pending), nil); err != nil {
			return err
		}
	}
	if target.owner.Run != "" {
		run := filepath.Join(dir, target.owner.Run)
		if err := atomicWrite(filepath.Join(dir, "activity.json"), []byte(`"`+newRunID()+`"`)); err != nil {
			return err
		}
		if !regular(filepath.Join(run, "stop")) {
			if err := atomicWrite(filepath.Join(run, "stop"), nil); err != nil {
				return err
			}
		}
		data, _ := json.Marshal(target.owner)
		if err := atomicWrite(filepath.Join(run, "force.json"), data); err != nil {
			return err
		}
	}
	if op != nil {
		op.canceled.Store(true)
		if op.cancel != nil {
			op.cancel() // only the waiting CLI; the detached supervisor owns teardown
		}
	}
	slots.epoch.Add(1)
	return nil
}

func (b backend) waitForce(owner runOwner) error {
	if owner.Run == "" {
		return nil
	}
	run := filepath.Join(b.stateDir(), owner.Run)
	deadline := time.Now().Add(40 * time.Second)
	for {
		var problem struct{ Error string }
		if readJSON(filepath.Join(run, "force-error.json"), &problem) == nil {
			return fmt.Errorf("强制卸载失败：%s", problem.Error)
		}
		lock, err := tryStateLock(filepath.Join(run, "live.lock"), false)
		if err != nil {
			return err
		}
		if lock != nil {
			defer lock.Close()
			var state struct{ Phase, Reason string }
			if err := readJSON(filepath.Join(run, "status.json"), &state); err != nil {
				return err
			}
			if state.Phase != "stopped" {
				return fmt.Errorf("未确认模型已停止：%s %s", state.Phase, state.Reason)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("等待卸载或清理超时，请检查模型状态")
		}
		time.Sleep(75 * time.Millisecond)
	}
}

func (a *application) confirmForce() {
	op, status := a.modelOp, a.model
	target, err := a.backend.forceTarget(status, op)
	if err != nil {
		a.poll()
		a.detail(err.Error(), true)
		return
	}
	a.confirming = true
	a.updateUnload()
	yes := alert(a.hwnd, "强制卸载当前模型？\n将中断推理并取消本次加载或重载，未完成的请求会丢失。", 4|48|256) == 6
	a.confirming = false
	a.updateUnload()
	if !yes || a.closing {
		return
	}
	if op != a.modelOp || !a.forceMode() {
		a.text(footer, "模型状态已变更，未执行强制卸载")
		a.poll()
		return
	}
	a.forcing = true
	a.wake.manualUnload()
	slots.epoch.Add(1)
	a.updateButtons()
	a.text(footer, "正在强制卸载…")
	slots.waiting.Add(1)
	go func() {
		err := a.backend.requestForce(target, status, op)
		if err == nil {
			err = a.backend.waitForce(target.owner)
		}
		slots.waiting.Add(-1)
		current, readErr := a.backend.activeRun()
		switched := target.owner.Run != "" && current != "" && filepath.Base(current) != target.owner.Run
		if err == nil && readErr != nil {
			err = readErr
		}
		a.queue(func() {
			a.forcing = false
			a.modelGeneration++
			if a.closing {
				if !a.busy {
					a.finishExit()
				}
				return
			}
			if err == nil && !switched && target.owner.Run != "" && (a.model.Run == target.owner.Run || a.model.Run == "") {
				a.model = serviceStatus{Phase: "stopped"}
			}
			a.renderStatus()
			a.poll()
			if err != nil {
				a.detail(err.Error(), true)
			} else if target.owner.Run == "" {
				a.detail("已取消加载", false)
			} else if switched {
				a.detail("原模型已卸载，当前运行已变更", false)
			} else {
				a.detail("已卸载预览模型", false)
			}
		})
	}()
}
