package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"path/filepath"
	"testing"
)

func TestGatewayPortOverride(t *testing.T) {
	for raw, want := range map[string]string{"1": "1", "65535": "65535", "08080": "8080", "50001": "50001"} {
		if got := resolveGatewayPort(raw); got != want {
			t.Errorf("%q: %q", raw, got)
		}
	}
	for _, raw := range []string{"", "0", "65536", "-1", "+8", " 80", "80\n", "1.2", "１２", "8080/path", "999999999999"} {
		if resolveGatewayPort(raw) != "47834" {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestRenamedPortablePaths(t *testing.T) {
	for _, parent := range []string{"ComfyUI_windows_portable", "Custom Suite"} {
		dir := t.TempDir()
		t.Setenv("NEBULAGATE_MODELS_DIR", dir)
		base := filepath.Join(dir, parent)
		root := filepath.Join(base, "任意名称")
		py := fixtureFile(t, base, "python_embeded/python.exe", "")
		fixtureFile(t, base, "aaa/main.py", "")
		fixtureFile(t, root, "main.py", "")
		fixtureFile(t, root, "comfy/cli_args.py", "")
		if cfg := portableConfig(); cfg.Root != root || cfg.Workflows != root || cfg.Python != py {
			t.Fatal(cfg)
		}
		legacy := filepath.Join(dir, "ComfyUI_windows_portable")
		fixtureFile(t, legacy, "python_embeded/python.exe", "")
		fixtureFile(t, legacy, "ComfyUI/main.py", "")
		fixtureFile(t, legacy, "ComfyUI/comfy/cli_args.py", "")
		if portableConfig().Root != filepath.Join(legacy, "ComfyUI") {
			t.Fatal("legacy priority")
		}
	}
}

func TestSingleImageBoundaries(t *testing.T) {
	cfg := imageConfig{portable: true}
	for _, n := range []int{56, 64, 1536, 2047, 2048, 2056} {
		want := n == 64 || n == 1536 || n == 2048
		_, err := validateImageRequest(cfg, imageRequest{Prompt: "lake", Width: n, Height: n})
		if (err == nil) != want {
			t.Errorf("%d: %v", n, err)
		}
	}
	for _, anima := range []bool{false, true} {
		if _, opt, ok := modelToolInput([]byte(`{"prompt":"lake","width":2048,"height":2048}`), anima); !ok {
			t.Fatal(opt.invalid)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 2048, 2048))); err != nil {
		t.Fatal(err)
	}
	if len(cleanPNG(buf.Bytes())) == 0 || len(halfPreview(buf.Bytes(), "left")) == 0 {
		t.Fatal("large single image rejected")
	}
}

func TestDirectCoexistence(t *testing.T) {
	no := func() bool { return false }
	for _, engine := range []string{"strata", "basalt"} {
		snap := elasticFixture(t)
		snap.record.Engine = engine
		fixtureFile(t, snap.run, "config.json", `{"gpu":2,"args":["--kv-resident","32768","--vram-elastic"]}`)
		fixtureFile(t, snap.run, "status.json", `{"phase":"ready","backend":"`+engine+`"}`)
		s := imageSupervisor{ctx: context.Background(), gameBusy: no, ramOK: func() bool { return true },
			snapshotActive: func() imageSnapshot { return snap }, free: func() int { return 16384 }}
		job := imageJob{Mode: autoMode, Portable: true, sharedLease: true}
		slots.requests.RLock()
		err := s.dispatch(imageConfig{portable: true}, &job, no, func(active *imageSnapshot) error {
			return s.beforeImage(s.ctx, &job, active, no)
		})
		if err != nil || job.Strategy != sharedMode {
			t.Fatal("shared lease", err)
		}
		s.free = func() int { return 4096 }
		err = s.dispatch(imageConfig{portable: true}, &job, no, func(*imageSnapshot) error {
			t.Fatal("low VRAM admitted")
			return nil
		})
		slots.requests.RUnlock()
		if !errors.Is(err, errYieldSlot) {
			t.Fatal("lost headroom must yield without unloading", err)
		}
		s.free = func() int { return 16384 }
		for _, mode := range []string{autoMode, sharedMode} {
			job := imageJob{Mode: mode, Portable: true}
			slots.requests.Lock()
			err := s.dispatch(imageConfig{portable: true}, &job, no, func(active *imageSnapshot) error {
				if active == nil || !slots.requests.TryRLock() {
					t.Fatal("text blocked")
				}
				defer slots.requests.RUnlock()
				return s.beforeImage(s.ctx, &job, active, no)
			})
			slots.requests.Unlock()
			if err != nil || job.Strategy != sharedMode || job.ModelStopped || job.Restored || s.pending != nil || job.Cleanup != "skipped standby: non-elastic profile" {
				t.Fatal(engine, mode, job, err)
			}
		}
	}
}
