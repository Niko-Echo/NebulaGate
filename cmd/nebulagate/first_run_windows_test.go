package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFirstRunModels(t *testing.T) {
	local := t.TempDir()
	old := filepath.Join(local, "Modles")
	t.Setenv("NEBULAGATE_MODELS_DIR", "relative")
	if got := resolveModelsRoot(local, old); got != filepath.Join(local, "NebulaGate", "models") {
		t.Fatal(got)
	}
	if err := os.Mkdir(old, 0700); err != nil {
		t.Fatal(err)
	}
	if got := resolveModelsRoot(local, old); got != old {
		t.Fatal(got)
	}
	custom := filepath.Join(local, "custom")
	t.Setenv("NEBULAGATE_MODELS_DIR", custom)
	if got := resolveModelsRoot(local, old); got != custom {
		t.Fatal(got)
	}
	if waiPath() != filepath.Join(custom, "WAI-illustrious-SDXL-v17", waiFile) ||
		portableConfig().Output != filepath.Join(custom, "NativeLauncherPreview", "output") {
		t.Fatal("image paths ignored the models override")
	}
}

func TestFirstRunWD(t *testing.T) {
	home, old := t.TempDir(), t.TempDir()
	t.Setenv("NEBULAGATE_WD_PYTHON", "")
	t.Setenv("NEBULAGATE_WD_CACHE", "relative")
	check := func(wantPython, wantCache string) {
		t.Helper()
		if python, cache := wdPaths(home, old); python != wantPython || cache != wantCache {
			t.Fatalf("got %q, %q; want %q, %q", python, cache, wantPython, wantCache)
		}
	}
	const exe = `vision-env\wd\Scripts\python.exe`
	cache := filepath.Join(home, "vision-env", "cache")
	check(filepath.Join(home, exe), cache)
	check(fixtureFile(t, old, exe, ""), filepath.Join(old, "vision-env", "cache"))
	check(fixtureFile(t, home, exe, ""), cache)
	custom := fixtureFile(t, home, "custom.exe", "")
	t.Setenv("NEBULAGATE_WD_PYTHON", custom)
	check(custom, cache)
	t.Setenv("NEBULAGATE_WD_CACHE", home)
	check(custom, home)
}

func TestFirstRunBackend(t *testing.T) {
	local, exe, old := t.TempDir(), t.TempDir(), t.TempDir()
	for _, key := range []string{"NATIVE_PREVIEW_PYTHON", "NATIVE_PREVIEW_BASALT_PYTHON", "NATIVE_PREVIEW_STRATA_CONTROL"} {
		t.Setenv(key, "")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	pathPython := fixtureFile(t, bin, "python.exe", "")
	check := func(control, python, basalt string) {
		t.Helper()
		b := detectBackendPaths(local, local, exe, old)
		if b.control != control || b.python != python || b.basaltPython != basalt {
			t.Fatalf("unexpected backend: %+v", b)
		}
	}
	check("", pathPython, pathPython)
	fixtureFile(t, old, `control\serve\server.py`, "")
	legacyPython := fixtureFile(t, old, `control\python\python.exe`, "")
	check(filepath.Join(old, "control"), legacyPython, legacyPython)
	fixtureFile(t, exe, `control\serve\server.py`, "")
	portable := fixtureFile(t, exe, `python\python.exe`, "")
	check(filepath.Join(exe, "control"), portable, portable)
	t.Setenv("NATIVE_PREVIEW_STRATA_CONTROL", filepath.Join(old, "control"))
	t.Setenv("NATIVE_PREVIEW_PYTHON", pathPython)
	t.Setenv("NATIVE_PREVIEW_BASALT_PYTHON", legacyPython)
	check(filepath.Join(old, "control"), pathPython, legacyPython)
	roots := knownRoots(local, exe)
	for _, engine := range []string{"strata", "basalt"} {
		for _, base := range []string{exe, filepath.Join(local, "NebulaGate")} {
			if !slices.Contains(roots, engineRoot{filepath.Join(base, "engines", engine), engine}) {
				t.Fatalf("missing %s under %s", engine, base)
			}
		}
	}
}

func TestFirstRunPrompts(t *testing.T) {
	for _, tc := range []struct {
		models, engines     int
		model, engine, hint string
	}{
		{0, 0, "去模型库导入", "去引擎库扫描", "请先到「引擎库」扫描或导入引擎"},
		{1, 0, "选择模型", "去引擎库扫描", "请先到「引擎库」扫描或导入引擎"},
		{0, 1, "去模型库导入", "选择引擎", "请到「模型库」导入文字模型"},
		{1, 1, "选择模型", "选择引擎", ""},
	} {
		m, e, hint := homePrompts(tc.models, tc.engines)
		if m != tc.model || e != tc.engine || hint != tc.hint {
			t.Errorf("%d models, %d engines: %q %q %q", tc.models, tc.engines, m, e, hint)
		}
	}
}
