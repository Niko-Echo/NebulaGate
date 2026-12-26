package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	waiFile    = "waiIllustriousSDXL_v170.safetensors"
	waiID      = "wai-v17"
	autoMode   = "自动"
	sharedMode = "共存"
	soleMode   = "独占"
)

var modes = []string{autoMode, sharedMode, soleMode}

// Only catalog identities are persisted. No executable or workflow paths come
// from this file, and choosing a different version never edits last-ready.
type homeChoices struct {
	Schema                  int
	Source, Engine, Version string
	WAI, Portable           bool
	Checkpoint              string `json:",omitempty"`
	Mode                    string
}

func readChoices(dir string) (homeChoices, error) {
	var c homeChoices
	err := readJSON(filepath.Join(dir, "home.json"), &c)
	if os.IsNotExist(err) {
		return homeChoices{Schema: 1, Mode: autoMode}, nil
	}
	if err != nil || c.Schema != 1 || !slices.Contains(modes, c.Mode) || c.Portable && !c.WAI || c.Checkpoint != "" && (!c.WAI || !validCheckpoint(c.Checkpoint)) ||
		c.Source != "" && (!filepath.IsAbs(c.Source) || c.Version != "" && !validBinding(c.Engine, c.Version)) {
		return homeChoices{}, errors.New("首页选择记录无效，无法安全读取")
	}
	return c, nil
}

func (c homeChoices) save(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "home.json"), data)
}

func (a *application) homeModel() (model, bool) {
	return a.planned, a.planned.Source != ""
}

func homePrompts(models, engines int) (modelLabel, engineLabel, hint string) {
	modelLabel, engineLabel = "选择模型", "选择引擎"
	if models == 0 {
		modelLabel, hint = "去模型库导入", "请到「模型库」导入文字模型"
	}
	if engines == 0 {
		engineLabel, hint = "去引擎库扫描", "请先到「引擎库」扫描或导入引擎"
	}
	return
}

func (a *application) renderChoices() {
	fill := func(id int, labels []string, idx int) {
		h := a.controls[id].handle
		send.Call(h, 0x14b, 0, 0)
		for _, label := range labels {
			send.Call(h, 0x143, 0, str(label))
		}
		send.Call(h, 0x14e, uintptr(max(idx, 0)), 0)
	}
	names, versions := []string{"选择模型"}, []string{"选择引擎"}
	mi, vi := 0, 0
	c := a.choices
	a.homeText, a.homeImages = nil, nil
	wai, comfy := []string{"选择模型"}, []string{"选择引擎"}
	wi, ci := 0, 0
	for i, m := range a.library.Models {
		if m.Engine == portableEngine {
			a.homeImages = append(a.homeImages, i)
			wai = append(wai, a.library.display(m))
			if c.WAI && strings.EqualFold(m.Source, c.imagePath()) {
				wi = len(a.homeImages)
			}
			continue
		}
		a.homeText = append(a.homeText, i)
		names = append(names, a.library.display(m))
		if strings.EqualFold(m.Source, c.Source) {
			mi = len(a.homeText)
		}
	}
	a.homeVersions = nil
	for _, e := range a.engines {
		key := e.Engine + "/" + e.Version
		if !slices.Contains(a.homeVersions, key) {
			a.homeVersions = append(a.homeVersions, key)
			versions = append(versions, engineLabel(e.Engine)+" "+e.Version)
			if c.Engine == e.Engine && c.Version == e.Version {
				vi = len(a.homeVersions)
			}
		}
	}
	names[0], versions[0], _ = homePrompts(len(a.homeText), len(a.homeVersions))
	a.preflight()
	fill(textChoice, names, mi)
	fill(engineChoice, versions, vi)
	a.imageAssets = c.assets()
	if c.WAI && a.imageAssets.weights && a.imageAssets.engine {
		comfy = append(comfy, "ComfyUI 便携")
	}
	if c.Portable {
		ci = len(comfy) - 1
	}
	fill(imageChoice, wai, wi)
	fill(comfyChoice, comfy, ci)
	fill(modeChoice, modes, slices.Index(modes, c.Mode))
	for _, panel := range []*advancedPanel{&a.textPanel, &a.imagePanel} {
		if panel.expanded {
			panel.syncBinding()
		}
	}
	a.renderImageStatus()
	a.renderStatus()
}

func (a *application) choose(id int) {
	i := listIndex(a.controls[id].handle, 0x147)
	if i < 0 {
		return
	}
	c := a.choices
	switch id {
	case textChoice:
		c.Source = ""
		if i > 0 && i <= len(a.homeText) {
			m := a.library.Models[a.homeText[i-1]]
			c.Source = m.Source
			if c.Version == "" {
				c.Engine, c.Version = m.Engine, m.Version
				if c.Version == "" {
					c.Version = a.library.Preferred[m.Engine]
				}
			}
		}
	case engineChoice:
		c.Version = ""
		if i > 0 && i <= len(a.homeVersions) {
			c.Engine, c.Version, _ = strings.Cut(a.homeVersions[i-1], "/")
		}
	case imageChoice:
		c.WAI, c.Portable, c.Checkpoint = false, false, ""
		if i > 0 && i <= len(a.homeImages) {
			c.selectImage(a.library.Models[a.homeImages[i-1]].Source, false)
		}
	case comfyChoice:
		c.Portable = c.WAI && i == 1
	case modeChoice:
		if i >= len(modes) {
			return
		}
		c.Mode = modes[i]
	}
	if err := c.save(a.backend.stateDir()); err != nil {
		a.detail(err.Error(), true)
	} else {
		a.choices = c
		a.text(footer, "选择已保存 · 下次加载或调用时生效")
	}
	a.renderChoices()
	a.updateButtons()
}

func resolveModelsRoot(local, legacy string) string {
	if dir := os.Getenv("NEBULAGATE_MODELS_DIR"); filepath.IsAbs(dir) {
		return filepath.Clean(dir)
	}
	if existingDir(legacy) {
		return legacy
	}
	return filepath.Join(local, "NebulaGate", "models")
}

func modelsRoot() string {
	return resolveModelsRoot(os.Getenv("LOCALAPPDATA"), filepath.Join(legacyStrata, "Modles"))
}

func waiPath() string { return filepath.Join(modelsRoot(), "WAI-illustrious-SDXL-v17", waiFile) }

var portableLookup struct {
	sync.Mutex
	models, root, python string
	until                time.Time
}

func portableDirs(dir string) []string {
	f, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer f.Close()
	entries, _ := f.ReadDir(128)
	var dirs []string
	for _, ent := range entries {
		if ent.IsDir() && ent.Type()&os.ModeSymlink == 0 {
			dirs = append(dirs, filepath.Join(dir, ent.Name()))
		}
	}
	slices.Sort(dirs)
	return dirs
}

func portablePaths(models string) (string, string) {
	base := filepath.Join(models, "ComfyUI_windows_portable")
	root, python := filepath.Join(base, "ComfyUI"), filepath.Join(base, "python_embeded", "python.exe")
	valid := func(dir string) bool {
		return regular(filepath.Join(dir, "main.py")) && regular(filepath.Join(dir, "comfy", "cli_args.py"))
	}
	if regular(python) && valid(root) {
		return root, python
	}
	c := &portableLookup
	c.Lock()
	defer c.Unlock()
	if models == c.models && time.Now().Before(c.until) {
		return c.root, c.python
	}
	// Only inspect children of a parent with a portable interpreter.
	parents := append([]string{base, models}, portableDirs(models)...)
	for _, parent := range parents {
		for _, folder := range []string{"python_embeded", "python_embedded"} {
			py := filepath.Join(parent, folder, "python.exe")
			if !regular(py) {
				continue
			}
			for _, dir := range append([]string{filepath.Join(parent, "ComfyUI"), parent}, portableDirs(parent)...) {
				if valid(dir) {
					c.models, c.root, c.python, c.until = models, dir, py, time.Now().Add(10*time.Second)
					return dir, py
				}
			}
		}
	}
	c.models, c.root, c.python, c.until = models, root, python, time.Now().Add(3*time.Second)
	return root, python
}

func portableConfig() imageConfig {
	models := modelsRoot()
	root, python := portablePaths(models)
	return imageConfig{Schema: 1, Python: python, Root: root,
		Workflows: root, Output: filepath.Join(models, "NativeLauncherPreview", "output"), ReadyTimeout: 100, JobTimeout: 300, portable: true}
}
