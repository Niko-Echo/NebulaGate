package main

import (
	"context"
	"errors"
	"native-launcher/internal/remote"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (a *application) startControl() func() {
	token := os.Getenv("NEBULAGATE_CONTROL_TOKEN")
	if token == "" {
		if dir := os.Getenv("LOCALAPPDATA"); filepath.IsAbs(dir) {
			path := filepath.Join(dir, "NativeLauncherPreview", "control.key")
			if st, e := os.Lstat(path); e == nil && st.Mode().IsRegular() && st.Size() <= 256 {
				if data, e := os.ReadFile(path); e == nil {
					token = strings.TrimSpace(string(data))
				}
			}
		}
	}
	stop, e := remote.Start(token, a.controlRequest)
	if e != nil {
		a.detail("远程控制端口不可用", true)
	}
	return stop
}
func (a *application) controlRequest(parent context.Context, r remote.Action) (remote.State, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	ram := ""
	if r.Action == "status" {
		ram = a.backend.lastRAM()
	}
	ch := make(chan remote.State, 1)
	a.queue(func() {
		defer close(ch)
		if ctx.Err() != nil || a.closing {
			return
		}
		const slot = "当前配置"
		s := remote.State{Host: "Windows · NebulaGate", Models: []string{slot}, Phase: a.model.Phase}
		if s.Phase == "" {
			s.Phase = "空闲"
		}
		if modelLive(a.model.Phase) {
			s.Running = []string{slot}
		}
		if a.modelActionsAvailable() && !a.confirming && !a.forceMode() && !a.monitor.resourceGameBusy() {
			s.CanLoad = a.canQuickLoad()
			s.CanUnload = a.model.Phase == "ready"
		}
		if r.Action == "status" {
			a.controlWake(&s)
			if ram != "" {
				s.Phase += "\n最近清理 " + ram
			}
		}
		if r.Action != "status" {
			if r.Model != slot {
				return
			}
			if r.Action == "resume_wake" && a.modelActionsAvailable() && !a.confirming && a.wake.resumeAuto() {
				a.updateButtons()
			} else if r.Action == "load" && s.CanLoad {
				a.command(quickLoad, 0)
			} else if r.Action == "unload" && s.CanUnload {
				a.unload()
			} else {
				return
			}
			s.CanLoad = false
			s.CanUnload = false
			s.Phase = "已请求，请刷新确认"
		}
		ch <- s
	})
	select {
	case s, ok := <-ch:
		if ok {
			return s, nil
		}
	case <-ctx.Done():
	}
	return remote.State{}, errors.New("unavailable")
}

func (a *application) controlWake(s *remote.State) {
	s.WakeMode = a.wake.policy().Mode
	state, hint := a.wakeStandby()
	v := a.loading(time.Now())
	s.CanResume = a.wake.mode() == wakePaused && a.modelActionsAvailable() && !a.confirming
	if v.percent > 0 {
		state = "waking"
		if v.percent == 100 {
			state = "ready"
		}
		s.WakeStage, s.WakePercent, s.WakeElapsed, s.WakeWaiting = v.stage, v.percent, v.elapsed, v.waiting
		hint = "自动唤醒：" + a.wake.mode().title()
	} else if modelLive(a.model.Phase) {
		state = a.model.Phase
		hint = "自动唤醒：" + a.wake.mode().title()
	}
	s.WakeState = state
	s.Phase = phaseLabel(a.model.Phase) + " · " + hint
	if recent := a.wake.last.Load(); recent != nil {
		s.Phase += "\n最近：" + recent.label()
	}
}
