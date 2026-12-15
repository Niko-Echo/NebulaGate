package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func gatewayIntentApp(t *testing.T, b backend) *application {
	t.Helper()
	intent, err := readGatewayIntent(b.stateDir())
	if err != nil {
		t.Fatal(err)
	}
	return &application{backend: b, gatewayIntent: intent,
		polling: true, pollingGateway: true, gateway: gatewayPhases("stopped", "stopped")}
}

func runGatewayTask(t *testing.T, a *application) {
	t.Helper()
	task := waitLauncherTask(a, time.After(15*time.Second))
	if task == nil {
		t.Fatal("gateway task did not complete")
	}
	task()
}

func checkGatewayIntent(t *testing.T, b backend, want gatewayIntent) {
	t.Helper()
	got, err := readGatewayIntent(b.stateDir())
	if err != nil || got != want {
		t.Fatalf("saved intent = %+v, %v; want %+v", got, err, want)
	}
}

func TestGatewayIntentRestartAndManualStop(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	want := gatewayIntent{Running: true}
	if err := want.save(b.stateDir()); err != nil {
		t.Fatal(err)
	}
	first := gatewayIntentApp(t, b)
	child, err := first.gatewayIntent.restore(b, "0")
	if err != nil || child == nil || child.native == nil {
		t.Fatalf("local restore: %v", err)
	}
	defer child.stop()
	_, port, err := net.SplitHostPort(child.native.Addr)
	if err != nil {
		t.Fatal(err)
	}
	// A second bind fails without erasing the saved choice.
	if competing, err := want.restore(b, port); err == nil {
		competing.stop()
		t.Fatal("restored over a live gateway")
	}
	checkGatewayIntent(t, b, want)

	first.child = child
	first.finishExit()
	runGatewayTask(t, first)
	checkGatewayIntent(t, b, want)

	reopened := gatewayIntentApp(t, b)
	reopened.child, err = reopened.gatewayIntent.restore(b, port)
	if err != nil || reopened.child == nil || reopened.child.native == nil {
		t.Fatalf("restart did not restore local-only mode: %v", err)
	}
	stopped := reopened.child
	defer stopped.stop()
	reopened.toggleGateway()
	for reopened.busy {
		runGatewayTask(t, reopened)
	}
	select {
	case <-stopped.done:
	default:
		t.Fatal("manual stop did not close the listener")
	}
	checkGatewayIntent(t, b, gatewayIntent{})
	again := gatewayIntentApp(t, b)
	if child, err := again.gatewayIntent.restore(b, port); err != nil || child != nil {
		t.Fatalf("manually stopped gateway restored: %v", err)
	}
}

func TestGatewayIntentManualStopKeepsSharingSelection(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	if err := (gatewayIntent{Running: true, Share: true}).save(b.stateDir()); err != nil {
		t.Fatal(err)
	}
	a := gatewayIntentApp(t, b)
	// The shared startup path fails safely without its helper.
	if child, err := a.gatewayIntent.restore(b, "0"); err == nil || child != nil {
		t.Fatal("shared intent did not use the shared startup path")
	}
	checkGatewayIntent(t, b, gatewayIntent{Running: true, Share: true})

	a.toggleGateway() // Explicitly cancel future startup after a failure.
	for a.busy {
		runGatewayTask(t, a)
	}
	checkGatewayIntent(t, b, gatewayIntent{Share: true})
	reopened := gatewayIntentApp(t, b)
	if child, err := reopened.gatewayIntent.restore(b, "0"); err != nil || child != nil {
		t.Fatal("sharing preference alone started a gateway")
	}
	// Sharing can be switched off even when its helper is unavailable.
	reopened.toggleSharing()
	for reopened.busy {
		runGatewayTask(t, reopened)
	}
	checkGatewayIntent(t, b, gatewayIntent{})
}

func TestGatewayIntentSharingOffAfterFailure(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	if err := (gatewayIntent{Running: true, Share: true}).save(b.stateDir()); err != nil {
		t.Fatal(err)
	}
	a := gatewayIntentApp(t, b)
	a.gateway = gatewayPhases("failed", "stopped")
	a.toggleSharing()
	for a.busy {
		runGatewayTask(t, a)
	}
	if a.child != nil {
		t.Fatal("changing the switch while stopped started a gateway")
	}
	checkGatewayIntent(t, b, gatewayIntent{Running: true})
	reopened := gatewayIntentApp(t, b)
	child, err := reopened.gatewayIntent.restore(b, "0")
	if err != nil || child == nil || child.native == nil {
		t.Fatalf("restart after disabling sharing did not stay local: %v", err)
	}
	defer child.stop()
}

func TestGatewayIntentMissingOrCorruptDefaultsOff(t *testing.T) {
	dir := t.TempDir()
	if got, err := readGatewayIntent(dir); got != (gatewayIntent{}) || err != nil {
		t.Fatalf("missing intent = %+v, %v", got, err)
	}
	for _, data := range []string{
		"", "gateway=true\n", "sharing=true\n", "gateway=true\nsharing=null\n",
		"gateway=true\nsharing=true\nsharing=false\n", "gateway=true\nsharing=true\njunk",
	} {
		if err := os.WriteFile(filepath.Join(dir, gatewayIntentFile), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := readGatewayIntent(dir); got != (gatewayIntent{}) || err == nil {
			t.Errorf("corrupt intent %q = %+v, %v", data, got, err)
		}
	}
}
