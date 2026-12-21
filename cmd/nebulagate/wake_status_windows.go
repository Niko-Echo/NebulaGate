package main

import (
	"encoding/json"
	"net/http"
	"time"
)

// wakeStatusResponse is a strictly sanitized, read-only snapshot for authenticated
// remote/local chat clients (Paseo daemon, OpenCode server). It never exposes file
// paths, run IDs, model weights, prompt contents, queue waiting counts from other
// sessions, or host control capabilities, and NEVER triggers a wake or touches taskClock.
type wakeStatusResponse struct {
	Schema  int    `json:"schema"`
	State   string `json:"state"`             // ready | waking | standby | paused_manual | paused_game | cooling | failed | off | unavailable
	Mode    string `json:"mode"`              // off | on | custom
	Stage   string `json:"stage,omitempty"`   // fixed stage label when waking/loading
	Percent int    `json:"percent,omitempty"` // 0..100
	Elapsed int    `json:"elapsed,omitempty"` // seconds since current load started
	Detail  string `json:"detail,omitempty"`  // fixed diagnostic category label only
}

func (g *nativeGateway) serveWakeStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")

	now := time.Now()
	resp := wakeStatusResponse{Schema: 1, State: "unavailable", Mode: "off"}

	// 1. Check live ready backend first (works even without UI wakeApp).
	if port, _, _, _ := g.gatewayChatTarget(); port != 0 && port != g.port {
		resp.State = "ready"
		resp.Percent = 100
		if a := g.wakeApp; a != nil {
			resp.Mode = a.wake.policy().Mode
		}
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	a := g.wakeApp
	if a == nil {
		_ = json.NewEncoder(w).Encode(resp)
		return
	}
	resp.Mode = a.wake.policy().Mode

	// 2. Active remote wake batch (thread-safe read, waiting count omitted for session privacy).
	a.wake.mu.Lock()
	active := a.wake.active
	cooldown := time.Until(a.wake.cooldown)
	var stage string
	var pct, elapsed int
	if active != nil {
		stage, pct = active.step()
		elapsed = max(0, int(now.Sub(active.since).Seconds()))
	}
	a.wake.mu.Unlock()

	if active != nil {
		resp.State = "waking"
		resp.Stage = stage
		resp.Percent = pct
		resp.Elapsed = elapsed
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	// 3. Local manual/replay load in progress on the host (read via short UI queue hop, fallback safe).
	type localSnap struct {
		ind    loadIndicator
		state  string
		detail string
		phase  string
		shared bool
	}
	ch := make(chan localSnap, 1)
	a.queue(func() {
		if a.closing {
			close(ch)
			return
		}
		st, hint := a.wakeStandby()
		ch <- localSnap{
			ind:    a.loadView,
			state:  st,
			detail: hint,
			phase:  a.model.Phase,
			shared: a.wake.listener.Load() == g,
		}
	})

	select {
	case snap, ok := <-ch:
		if ok {
			if snap.ind.percent > 0 && snap.ind.percent < 100 {
				resp.State = "waking"
				resp.Stage = snap.ind.stage
				resp.Percent = snap.ind.percent
				resp.Elapsed = max(0, snap.ind.elapsed)
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			if snap.phase == "ready" {
				resp.State = "ready"
				resp.Percent = 100
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			if snap.phase == "failed" || snap.phase == "unhealthy" {
				resp.State = "failed"
				resp.Detail = phaseLabel(snap.phase)
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			// Remote callers via share require active share listener binding.
			if g.remotePeer(r.RemoteAddr) && !snap.shared {
				resp.State = "unavailable"
				resp.Detail = "共享尚未上线"
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			switch snap.state {
			case "standby", "paused_manual", "paused_game", "cooling", "off":
				resp.State = snap.state
			default:
				resp.State = "unavailable"
				resp.Detail = "状态暂不可用"
			}
			if cooldown > 0 && resp.State == "cooling" {
				if last := a.wake.last.Load(); last != nil && last.reason != wakeReady {
					resp.Detail = wakeReasons[last.reason] + " · " + resp.Detail
				}
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
	case <-r.Context().Done():
		return
	case <-time.After(400 * time.Millisecond):
		// Fallback without blocking if UI thread is momentarily in a modal/drag loop.
	}

	m := a.wake.mode()
	switch {
	case m == wakeOff:
		resp.State, resp.Detail = "off", "自动唤醒：常关"
	case m == wakePaused:
		resp.State, resp.Detail = "paused_manual", "手动暂停"
	case cooldown > 0:
		resp.State, resp.Detail = "cooling", "自动唤醒冷却中"
	default:
		resp.State, resp.Detail = "standby", "自动唤醒待命"
	}
	_ = json.NewEncoder(w).Encode(resp)
}
