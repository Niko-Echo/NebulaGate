package main

import (
	"fmt"
	"path/filepath"
	"time"
)

type loadIndicator struct {
	stage                     string
	percent, elapsed, waiting int
}

func (v loadIndicator) caption() string {
	text := fmt.Sprintf("%s · 阶段 %d%% · %ds", v.stage, v.percent, v.elapsed)
	if v.waiting > 0 {
		text += fmt.Sprintf(" · %d 等待", v.waiting)
	}
	return text
}

// Called on the UI thread. Use the same run markers for local and remote loads.
func (a *application) loading(now time.Time) loadIndicator {
	if a.forcing || a.closing || a.model.Phase == "stopping" || a.modelOp != nil && a.modelOp.canceled.Load() {
		a.loadRun = ""
		a.readyUntil = time.Time{}
		return loadIndicator{}
	}
	w := &a.wake
	w.mu.Lock()
	b := w.active
	var waiting int
	if b != nil {
		waiting = b.waiting
	}
	w.mu.Unlock()
	if b != nil {
		stage, n := b.step()
		a.loadSince = b.since
		if a.modelOp != nil {
			a.loadRun = a.modelOp.next
		}
		return loadIndicator{stage, n, int(now.Sub(b.since).Seconds()), waiting}
	}
	id := a.model.Run
	if op := a.modelOp; op != nil && op.next != "" && !op.canceled.Load() && !a.forcing {
		id = op.next
		if a.loadRun != id {
			a.loadSince = op.since
		}
	} else if a.model.Phase != "starting" && a.model.Phase != "loading" {
		if a.model.Phase == "ready" && a.loadRun == id && id != "" && !a.loadSince.IsZero() {
			a.readyElapsed = int(now.Sub(a.loadSince).Seconds())
			a.readyUntil = now.Add(4 * time.Second)
		}
		a.loadRun = ""
		a.loadSince = time.Time{}
		if a.model.Phase == "ready" && now.Before(a.readyUntil) {
			return loadIndicator{"已就绪", 100, a.readyElapsed, 0}
		}
		if a.model.Phase != "ready" {
			a.readyUntil = time.Time{}
		}
		return loadIndicator{}
	} else if a.loadRun != id {
		a.loadSince = now
	}
	if !runID.MatchString(id) {
		return loadIndicator{}
	}
	a.loadRun = id
	batch := wakeBatch{}
	dir := filepath.Join(a.backend.stateDir(), id)
	batch.run.Store(&dir)
	stage, n := batch.step()
	return loadIndicator{stage, n, int(now.Sub(a.loadSince).Seconds()), 0}
}

func (a *application) wakeStandby() (string, string) {
	m := a.wake.mode()
	a.wake.mu.Lock()
	cooldown := time.Until(a.wake.cooldown)
	a.wake.mu.Unlock()
	switch {
	case m == wakeOff:
		return "off", "自动唤醒：常关"
	case a.closing || a.forcing || a.confirming || a.modelOp != nil || a.busy || slots.waiting.Load() != 0:
		return "busy", "操作保护中"
	case a.wakeGameBlock() != "":
		return "paused_game", a.wakeGameBlock()
	case m == wakePaused:
		return "paused_manual", "手动暂停 · 点设置恢复唤醒"
	case !a.gatewayIntent.Running || !a.gatewayIntent.Share:
		return "offline", "需开启网关和共享"
	case a.gateway.Remote.Phase == "awaiting_authorization":
		return "offline", "等待共享授权"
	case a.wake.listener.Load() == nil || a.gateway.Remote.Phase != "running" || a.gateway.Gateway.Phase != "running":
		return "offline", "共享尚未上线"
	case cooldown > 0:
		return "cooling", fmt.Sprintf("自动唤醒冷却 %ds", 1+int(cooldown.Seconds()))
	case a.wakeBindingIssue != "":
		return "unavailable", a.wakeBindingIssue
	case a.model.Phase == "unavailable":
		return "unavailable", "模型状态未知"
	default:
		return "standby", "自动唤醒待命（" + m.title() + "）"
	}
}
