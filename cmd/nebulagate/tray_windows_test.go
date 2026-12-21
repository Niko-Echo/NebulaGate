package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestModelTrayState(t *testing.T) {
	now := time.Now()
	s := resourceSample{vram: measured(12 << 30), vramTotal: 16 << 30, tokenAt: now, live: measured(64.2)}
	m := monitorState{sample: s}
	if got, want := m.trayValues(now).summary(trayReady), "NebulaGate · 模型就绪 · 显存 75.0% · 实时 64.2 tok/s"; got != want {
		t.Fatalf("traySummary = %q, want %q", got, want)
	}
	later := now.Add(staleRate + time.Second)
	m.comfy.add(later, 2.4)
	if got, want := m.trayValues(later).summary(trayReady), "NebulaGate · 模型就绪 · 显存 75.0% · 实时 2.4 it/s"; got != want {
		t.Fatalf("traySummary image fallback = %q, want %q", got, want)
	}
	m.sample = resourceSample{}
	if got, want := m.trayValues(later.Add(time.Minute)).summary(trayIdle), "NebulaGate · 空闲 · 显存 — · 实时 --"; got != want {
		t.Fatalf("traySummary idle = %q, want %q", got, want)
	}
	if alloc := testing.AllocsPerRun(100, func() { m.trayValues(later) }); alloc != 0 {
		t.Fatalf("tray status copied trace or formatted strings: %g allocations", alloc)
	}
	for _, tt := range []struct {
		name, text, image  string
		yielding, changing bool
		want               trayState
	}{
		{name: "before first observation", want: trayIdle},
		{name: "starting", text: "starting", want: trayIdle},
		{name: "loading", text: "loading", want: trayIdle},
		{name: "stopping", text: "stopping", want: trayIdle},
		{name: "stopped", text: "stopped", want: trayIdle},
		{name: "disabled", text: "disabled", want: trayIdle},
		{name: "status unavailable", text: "unavailable", want: trayIdle},
		{name: "manual transition suppresses stale error", text: "failed", changing: true, want: trayIdle},
		{name: "live ready", text: "ready", want: trayReady},
		{name: "image generation", text: "stopped", image: "generating", want: trayReady},
		{name: "historical image error", text: "stopped", image: "failed", want: trayIdle},
		{name: "start failed", text: "failed", want: trayFault},
		{name: "lost health", text: "unhealthy", want: trayFault},
		{name: "auto yield supersedes model transition", text: "unhealthy", yielding: true, want: trayYield},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := modelTrayState(tt.text, tt.image, tt.yielding, tt.changing); got != tt.want {
				t.Fatalf("tray state = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTrayGameSwitchPersistsPolicy(t *testing.T) {
	root := t.TempDir()
	a := application{backend: backend{home: root}}
	dir := a.backend.stateDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// A pre-NebulaGate configuration has a mode but no remembered mode.
	legacy := defaultMonitor()
	legacy.Mode = gameBalanced
	legacy.Overlay = false
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "monitor.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	a.monitor.load(dir)
	a.monitor.game.Store(&gameDetection{until: time.Now().Add(time.Minute)})
	if !a.monitor.resourceGameBusy() {
		t.Fatal("confirmed cooldown should be yielding")
	}
	a.command(gameSwitch, 0)
	if a.monitor.resourceGameBusy() {
		t.Fatal("disabling auto yield should take effect during cooldown")
	}
	var reopened application
	reopened.backend = a.backend
	reopened.monitor.load(dir)
	reopened.command(gameSwitch, 0)
	if got := reopened.monitor.config(); got.Mode != gameBalanced || got.Cooldown != legacy.Cooldown {
		t.Fatalf("restored policy = %+v", got)
	}
}

func TestTrayActionsUseExistingGuards(t *testing.T) {
	a := application{gateway: gatewayStatus{Remote: serviceStatus{Phase: "running", URL: "https://nebula.example.ts.net/v1"}}}
	if !a.canQuickLoad() || !a.canCopyRemote() {
		t.Fatal("last-ready fallback and valid remote address should be available")
	}
	a.model.Phase = "ready"
	if a.canQuickLoad() {
		t.Fatal("cannot load over a live model")
	}
	if label, enabled := a.unloadAction(); label != "卸载模型" || !enabled {
		t.Fatalf("unload = %q, %v", label, enabled)
	}
	a.model.Phase = "starting"
	a.busy = true
	if label, enabled := a.unloadAction(); label != "强制卸载" || !enabled || a.canCopyRemote() {
		t.Fatalf("busy unload = %q, %v; copy = %v", label, enabled, a.canCopyRemote())
	}
	a.confirming = true
	if _, enabled := a.unloadAction(); enabled {
		t.Fatal("an outstanding confirmation must disable unload")
	}
	a.busy = false
	a.gateway.Remote.URL = "https://nebula.example.ts.net.evil.test/v1"
	if a.canCopyRemote() {
		t.Fatal("an invalid Tailscale URL must not be copied")
	}
}

func TestEmbeddedNebulaGateIcons(t *testing.T) {
	instance, _, _ := kernel.NewProc("GetModuleHandleW").Call(0)
	for id := uintptr(brandIconID); id <= firstTrayIconID+uintptr(trayFault); id++ {
		sizes := []uintptr{16, 24, 32, 48}
		if id == brandIconID {
			sizes = append(sizes, 256)
		}
		for _, size := range sizes {
			icon := loadIconResource(instance, id, size)
			if icon == 0 {
				t.Fatalf("LoadImageW resource %d at %d px failed", id, size)
			}
			if ok, _, _ := destroyIcon.Call(icon); ok == 0 {
				t.Fatalf("DestroyIcon resource %d at %d px failed", id, size)
			}
		}
	}
}
