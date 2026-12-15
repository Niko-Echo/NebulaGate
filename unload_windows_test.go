package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Exercise WM_COMMAND on the private non-input desktop. Answer only the
// fixture's own modal confirmation, first No, then Yes, while the slot is held.
func testBusyUnloadClick(t *testing.T, a *application) {
	t.Helper()
	slots.owner.Lock()
	defer slots.owner.Unlock()
	op := a.beginModel(true)
	a.work("fixture", func() (string, error) {
		release, err := op.acquire()
		if release != nil {
			release()
		}
		return "stale completion", err
	})
	for _, answer := range []uintptr{7, 6} {
		var responded, defaultNo bool
		callback := syscall.NewCallback(func(_ uintptr, _ uint32, id uintptr, _ uint32) uintptr {
			dialog, _, _ := user.NewProc("GetLastActivePopup").Call(a.hwnd)
			if dialog != 0 && dialog != a.hwnd {
				button, _, _ := send.Call(dialog, 0x400, 0, 0) // DM_GETDEFID
				defaultNo = button&0xffff == 7
				responded = true
				user.NewProc("KillTimer").Call(0, id)
				post.Call(dialog, 0x111, answer, 0)
			}
			return 0
		})
		timer, _, _ := user.NewProc("SetTimer").Call(0, 0, 30, callback)
		if timer == 0 {
			t.Fatal("confirmation fixture timer")
		}
		send.Call(a.controls[stopModel].handle, 0xf5, 0, 0)
		user.NewProc("KillTimer").Call(0, timer)
		if !responded || !defaultNo || a.forcing != (answer == 6) {
			t.Fatal("busy button did not route to default-No confirmation", answer, responded, defaultNo, a.forcing)
		}
		if answer == 7 && (op.canceled.Load() || !a.busy || regular(filepath.Join(a.backend.stateDir(), "cancel-"+op.next))) {
			t.Fatal("declined force changed pending model")
		}
	}
	for a.forcing || a.busy {
		runGatewayTask(t, a)
	}
	if !op.canceled.Load() || controlValue(a.controls[footer].handle) != "已取消加载" {
		t.Fatal("late completion replaced emergency result")
	}
}

func testUnloadStates(t *testing.T, a *application) {
	t.Helper()
	h := a.controls[stopModel].handle
	for _, tc := range []struct {
		phase string
		busy  bool
		op    *modelOperation
		want  string
		on    bool
	}{
		{"stopped", false, nil, "卸载模型", false},
		{"ready", false, nil, "卸载模型", true},
		{"starting", true, nil, "强制卸载", true},
		{"stopping", false, nil, "强制卸载", true},
		{"loading", false, nil, "强制卸载", true},
		{"stopped", true, &modelOperation{next: newRunID()}, "强制卸载", true},
		{"ready", true, &modelOperation{previous: newRunID()}, "强制卸载", true},
		{"failed", false, nil, "卸载模型", false},
	} {
		a.model.Phase, a.busy, a.modelOp = tc.phase, tc.busy, tc.op
		a.updateButtons()
		on, _, _ := user.NewProc("IsWindowEnabled").Call(h)
		if (on != 0) != tc.on || controlValue(h) != tc.want {
			t.Fatalf("DPI %d %+v: enabled=%v text=%s", a.dpi, tc, on, controlValue(h))
		}
		assertResourceTextFits(t, h, a.font, tc.want)
	}
}

func TestCancelPendingModelWhileSlotBusy(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	op := &modelOperation{next: newRunID()}
	slots.owner.Lock()
	defer slots.owner.Unlock()
	done := make(chan error, 1)
	go func() {
		release, err := op.acquire()
		if release != nil {
			release()
		}
		done <- err
	}()
	target, err := b.forceTarget(serviceStatus{}, op)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.requestForce(target, serviceStatus{}, op); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !regular(filepath.Join(b.stateDir(), "cancel-"+op.next)) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation queued behind model slot")
	}
}

// Only temporary state and a Python sleeper can reach the supervisor. The
// worker's binary gate must open before it creates a second disposable process.
func TestForceOwnedInferenceTree(t *testing.T) {
	for _, phase := range []string{"starting", "stopping"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			b := detectBackend(root, os.Getenv("LOCALAPPDATA"), root)
			if b.python == "" {
				t.Skip("Python unavailable")
			}
			id := newRunID()
			run := filepath.Join(b.stateDir(), id)
			fixtureFile(t, run, "preset.json", `{"model_name":"fixture"}`)
			fixtureFile(t, b.stateDir(), "cache-after.json", "true")
			fixtureFile(t, filepath.Dir(b.script), "sleeper.py", `
import sys, subprocess, time, json, os
from pathlib import Path
assert sys.stdin.buffer.read(1)==b'S'
child=subprocess.Popen([sys.executable, '-B','-c','import time;time.sleep(30)'])
Path('tree.json').write_text(json.dumps([os.getpid(),child.pid]))
time.sleep(30)
`)
			script := fixtureFile(t, filepath.Dir(b.script), "fixture.py", `
from pathlib import Path
import sys,contextlib
sys.path.insert(0,str(Path(__file__).resolve().parent))
import launcher, wincache
launcher.SCRIPT = Path(__file__).with_name('sleeper.py')
launcher.model_cache_guard=contextlib.nullcontext
launcher.automatic_cache_cleanup=lambda *args,**kwargs:None
wincache.cleanup=lambda:dict(outcome='completed')
run=launcher.STATE/sys.argv[1]
if sys.argv[2]=='stopping':
    launcher.await_ready=lambda *args:12345
sys.exit(launcher.supervise(run,"",20))
`)
			gateway, err := b.startNativeGateway("0")
			if err != nil {
				t.Fatal(err)
			}
			defer gateway.stop()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd, err := b.command(ctx, script, id, phase)
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					cancel()
					cmd.Wait()
				}
			}()
			var pids []uint32
			until := time.Now().Add(5 * time.Second)
			for readJSON(filepath.Join(run, "tree.json"), &pids) != nil {
				if time.Now().After(until) {
					cancel()
					cmd.Wait()
					t.Fatal("fixture startup", stderr.String())
				}
				time.Sleep(20 * time.Millisecond)
			}
			if len(pids) != 2 {
				t.Fatal(pids)
			}
			var handles []windows.Handle
			for _, pid := range pids {
				h, e := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
				if e != nil {
					t.Fatal(e)
				}
				defer windows.CloseHandle(h)
				handles = append(handles, h)
			}
			status := serviceStatus{Run: id, Phase: phase}
			var op *modelOperation
			if phase == "stopping" {
				op = &modelOperation{previous: id, next: newRunID()}
				stop, err := b.command(ctx, filepath.Join(filepath.Dir(b.script), "preview_bridge.py"), "stop-owned", id)
				if err != nil {
					t.Fatal(err)
				}
				if err = stop.Start(); err != nil {
					t.Fatal(err)
				}
				defer stop.Wait()
				for !regular(filepath.Join(run, "stop")) {
					if time.Now().After(until) {
						t.Fatal("normal stop was not submitted")
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
			target, err := b.forceTarget(status, op)
			if err != nil {
				t.Fatal(err)
			}
			if target.owner.PID != uint32(cmd.Process.Pid) {
				t.Fatal("not fixture supervisor")
			}
			// Same Python executable, outside the job. It must survive, even
			// when the inference worker ignores EOF during normal shutdown.
			other, err := b.command(ctx, "-c", "import time; time.sleep(20)")
			if err != nil {
				t.Fatal(err)
			}
			if err = other.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { cancel(); other.Wait() }()
			outside, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(other.Process.Pid))
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(outside)
			// Reuse a valid PID with the wrong creation time, then simulate a
			// different active run during the confirmation dialog.
			stale := target.owner
			stale.Created++
			raw, _ := json.Marshal(stale)
			fixtureFile(t, run, "owner.json", string(raw))
			if b.requestForce(target, status, op) == nil || stale.live() {
				t.Fatal("PID reuse accepted")
			}
			raw, _ = json.Marshal(target.owner)
			fixtureFile(t, run, "owner.json", string(raw))
			fixtureFile(t, b.stateDir(), "active.json", `{"run":"`+newRunID()+`"}`)
			if b.requestForce(target, status, op) == nil || regular(filepath.Join(run, "force.json")) {
				t.Fatal("retargeted force")
			}
			fixtureFile(t, b.stateDir(), "active.json", `{"run":"`+id+`"}`)
			if err = b.requestForce(target, status, op); err != nil {
				t.Fatal(err)
			}
			if err = cmd.Wait(); err != nil {
				t.Fatal(err, stderr.String())
			}
			if err = b.waitForce(target.owner); err != nil {
				t.Fatal(err)
			}
			if !regular(filepath.Join(run, "force-accepted")) || !regular(filepath.Join(run, "cache-after.json")) {
				t.Fatal("missing force or cleanup receipt")
			}
			if op != nil && (!op.canceled.Load() || !regular(filepath.Join(b.stateDir(), "cancel-"+op.next))) {
				t.Fatal("reload still pending")
			}
			for _, h := range handles {
				if result, e := windows.WaitForSingleObject(h, 1000); e != nil || result != 0 {
					t.Fatal("surviving inference process", result, e)
				}
			}
			c, e := net.DialTimeout("tcp4", gateway.native.Addr, time.Second)
			if e != nil {
				t.Fatal("gateway stopped", e)
			}
			c.Close()
			if result, e := windows.WaitForSingleObject(outside, 0); e != nil || result != uint32(windows.WAIT_TIMEOUT) {
				t.Fatal("unrelated interpreter stopped", result, e)
			}
		})
	}
}
