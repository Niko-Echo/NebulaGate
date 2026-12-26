package main

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNativeStatusWithoutInterpreter(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	id := strings.Repeat("b", 32)
	dir := b.stateDir()
	run := filepath.Join(dir, id)
	fixtureFile(t, dir, "active.json", `{"run":"`+id+`"}`)
	key := strings.Repeat("a", 43)
	fixtureFile(t, dir, "api.key", key)
	fixtureFile(t, run, "api.key", strings.Repeat("x", 43))
	lock, e := tryStateLock(filepath.Join(run, "live.lock"), true)
	if e != nil || lock == nil {
		t.Fatal(e)
	}
	defer lock.Close()
	var reject atomic.Bool
	var leak atomic.Bool
	var reply atomic.Value
	reply.Store(`{"data":[{"id":"fixture"}]}`)
	var basalt atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Method != "GET" {
			t.Error("unexpected request")
		}
		if r.Header.Get("Authorization") == "" {
			if reject.Load() {
				http.Redirect(w, r, "/redirect", 302)
			} else {
				w.WriteHeader(401)
			}
			return
		}
		want := key
		if basalt.Load() {
			want = strings.Repeat("x", 43)
		}
		if reject.Load() || r.Header.Get("Authorization") != "Bearer "+want {
			leak.Store(true)
		}
		fmt.Fprint(w, reply.Load().(string))
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	record := func(engine string) {
		fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","model":"fixture","backend":"%s","port":%d}`, engine, port))
	}
	check := func(phase string) {
		t.Helper()
		got, e := b.modelStatus()
		if e != nil || got.Run != id || got.Phase != phase || leak.Load() {
			t.Fatalf("%+v %v", got, e)
		}
		if phase == "ready" && got.URL != srv.URL+"/v1" {
			t.Fatal(got)
		}
	}
	record("strata")
	check("ready")
	if os.Getenv("NEBULAGATE_SENSOR_PROBE") == "1" {
		for _, action := range []string{"status", "cache-auto"} {
			var samples []time.Duration
			for range 10 {
				at := time.Now()
				if action == "status" {
					check("ready")
				} else if e := b.setCacheAuto(false); e != nil {
					t.Fatal(e)
				}
				samples = append(samples, time.Since(at))
			}
			slices.Sort(samples)
			t.Log(action, "median", (samples[4]+samples[5])/2)
		}
	}
	reject.Store(true)
	check("unhealthy")
	reject.Store(false)
	reply.Store(`{"data":[{"id":"other"}]}`)
	check("unhealthy")
	record("basalt")
	basalt.Store(true)
	fixtureFile(t, run, "config.json", `{"models":[{"alias":"fixture"},{"alias":"second"}]}`)
	for state, want := range map[string]string{"starting": "unhealthy", "failed": "unhealthy", "loaded": "ready", "loading": "loading", "unloaded": "standby"} {
		reply.Store(`{"data":[{"id":"fixture","status":{"value":"` + state + `"}},{"id":"second","status":{"value":"loaded"}}]}`)
		check(want)
	}
	reply.Store(`{"data":[{"id":"fixture","status":{"value":"loaded"}},{"id":"fixture","status":{"value":"loaded"}}]}`)
	check("unhealthy")
	fixtureFile(t, run, "stop", "")
	check("stopping")
}

func TestNativeCachePreferencesWithoutInterpreter(t *testing.T) {
	b := backend{script: filepath.Join(t.TempDir(), "launcher.py")}
	if e := b.setCacheAuto(true); e != nil {
		t.Fatal(e)
	}
	if e := b.setCacheAfter(false); e != nil {
		t.Fatal(e)
	}
	if v, e := b.cacheAutoSetting(); e != nil || !v {
		t.Fatal(v, e)
	}
	if v, e := b.cacheAfterSetting(); e != nil || v {
		t.Fatal(v, e)
	}
	if regular(b.script) {
		t.Fatal("unexpected provisioning")
	}
	if bridgePath(`C:\Users\user\AppData\Local\Microsoft\WindowsApps\python.exe`) {
		t.Fatal("store alias")
	}
}
