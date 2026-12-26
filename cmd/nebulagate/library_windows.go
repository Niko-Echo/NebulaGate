package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const portableEngine = "comfy-portable"
const portableVersion = "portable"

func validCheckpoint(path string) bool {
	return filepath.IsAbs(path) && strings.EqualFold(filepath.Ext(path), ".safetensors") && !strings.ContainsAny(path, "\x00\r\n")
}

func (c homeChoices) imagePath() string {
	if c.Checkpoint != "" {
		return c.Checkpoint
	}
	return waiPath()
}
func (c *homeChoices) selectImage(path string, bound bool) {
	c.WAI, c.Portable, c.Checkpoint = true, bound, path
	if strings.EqualFold(path, waiPath()) {
		c.Checkpoint = ""
	}
}
func (c homeChoices) assets() portableImageAssets {
	assets := checkPortableImageAssets()
	if c.Checkpoint != "" {
		assets.weights = regular(c.Checkpoint)
		if layout := locateImageModel(c.Checkpoint); assets.weights && layout.anima {
			if _, _, err := layout.companions(); err != nil {
				assets.weights, assets.problem = false, err.Error()
			}
		}
	}
	return assets
}
func (cfg imageConfig) weight() string { return (homeChoices{Checkpoint: cfg.checkpoint}).imagePath() }
func (cfg imageConfig) workflowID() string {
	if cfg.checkpoint != "" {
		if locateImageModel(cfg.checkpoint).anima {
			return animaID
		}
		return "local-sdxl"
	}
	return waiID
}

func (a *application) storeChoice(c homeChoices) bool {
	if err := c.save(a.backend.stateDir()); err != nil {
		a.detail(err.Error(), true)
		return false
	}
	a.choices = c
	return true
}

func imageModel(path string) model {
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if strings.EqualFold(path, waiPath()) {
		name = "WAI v17"
	}
	return model{Name: name, Source: path, Engine: portableEngine, Version: portableVersion}
}

// Migrate the built-in selection in memory. A removed record must stay removed
// even when the original weights are still present on the next scan.
func (a *application) includeWAI() {
	if a.libraryErr != nil || a.library.HideWAI || (!regular(waiPath()) && !(a.choices.WAI && a.choices.Checkpoint == "")) {
		return
	}
	for _, m := range a.library.Models {
		if strings.EqualFold(m.Source, waiPath()) {
			return
		}
	}
	a.library.Models = append(a.library.Models, imageModel(waiPath()))
}

func nameKey(m model) string { return strings.ToLower(filepath.Clean(m.Source)) }
func (l library) display(m model) string {
	if name := l.Names[nameKey(m)]; name != "" {
		return strings.ReplaceAll(name, "\x00", "")
	}
	return strings.ReplaceAll(m.Name, "\x00", "")
}
func (l library) withName(m model, name string) library {
	l.Names = maps.Clone(l.Names)
	if l.Names == nil {
		l.Names = map[string]string{}
	}
	if name == "" || name == m.Name {
		delete(l.Names, nameKey(m))
	} else {
		l.Names[nameKey(m)] = name
	}
	return l
}

func (a *application) localRecord(path string) (model, error) {
	if !filepath.IsAbs(path) || !regular(path) {
		return model{}, fmt.Errorf("请选择已有模型或配置文件")
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json":
		var spec struct {
			Checkpoint string `json:"checkpoint"`
			Workflow   string `json:"workflow"`
		}
		if readJSON(path, &spec) == nil && spec.Checkpoint != "" && (spec.Workflow == "local-sdxl" || spec.Workflow == animaID) {
			source := weightPath(filepath.Dir(path), spec.Checkpoint)
			if !validCheckpoint(source) || spec.Workflow == animaID && !locateImageModel(source).anima {
				return model{}, fmt.Errorf("绘图模型路径无效，请检查文件名及模型目录")
			}
			return imageModel(source), nil
		}
		return inspectSource(path)
	case ".safetensors":
		if validCheckpoint(path) {
			return imageModel(path), nil
		}
	case ".gguf":
		return model{Name: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), Source: path, Engine: "gguf"}, nil
	}
	return model{}, fmt.Errorf("请选择模型 JSON、GGUF、完整检查点或 Anima 扩散模型")
}

// Local preflight works even when the bound engine is not installed. The
// bridge remains authoritative for normalization and launch-time checks.
func checkTextFiles(m model) error {
	var doc struct {
		Cwd, Tokenizer, Exe string
		Name                string `json:"model_name"`
		Args                []string
		Models              []map[string]any
		Engine, Server      map[string]any
	}
	if err := readJSON(m.Source, &doc); err != nil {
		return err
	}
	root := filepath.Dir(m.Source)
	check := func(s string) error {
		if strings.TrimSpace(s) == "" || strings.HasPrefix(s, "--") {
			return fmt.Errorf("配置缺少文件路径")
		}
		if m.Engine == "basalt" && (strings.HasPrefix(s, `~\`) || strings.HasPrefix(s, "~/")) {
			if home, err := os.UserHomeDir(); err == nil {
				s = filepath.Join(home, s[2:])
			}
		}
		path := weightPath(root, s)
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("缺文件 · %s", s)
		}
		return nil
	}
	if m.Engine == "basalt" {
		if len(doc.Models) == 0 {
			return fmt.Errorf("缺少 Basalt 模型")
		}
		for _, entry := range doc.Models {
			path, _ := entry["model"].(string)
			if path == "" {
				return fmt.Errorf("缺少 Basalt 模型路径")
			}
		}
		for _, entry := range append(doc.Models, doc.Engine, doc.Server) {
			for key, value := range entry {
				switch strings.TrimPrefix(strings.ReplaceAll(strings.ToLower(key), "_", "-"), "--") {
				case "model", "tokenizer", "image-dir":
					values, ok := value.([]any)
					if !ok {
						values = []any{value}
					}
					for _, v := range values {
						path, _ := v.(string)
						if err := check(path); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	if _, err := strataExecutable(doc.Exe); err != nil {
		return err
	}
	if doc.Cwd != "" {
		root = weightPath(root, doc.Cwd)
	}
	if doc.Tokenizer != "" {
		if err := check(doc.Tokenizer); err != nil {
			return err
		}
	}
	hasWeight := false
	for i := 0; i < len(doc.Args); i++ {
		flag, path, joined := strings.Cut(doc.Args[i], "=")
		switch flag {
		case "--model", "--pack", "--native", "--native-dense-gguf", "--ple-gguf":
			hasWeight = true
		case "--mtp", "--expert-profile", "--draft-conf":
		default:
			continue
		}
		if !joined && i+1 < len(doc.Args) {
			i++
			path = doc.Args[i]
		}
		if err := check(path); err != nil {
			return err
		}
	}
	if !hasWeight || doc.Name == "" {
		return fmt.Errorf("缺少 Strata 模型或权重参数")
	}
	return nil
}

func (a *application) imageRecord(m model, action string) {
	c := a.choices
	c.selectImage(m.Source, true)
	assets := c.assets()
	a.imageAssets = a.choices.assets()
	a.renderRows()
	a.updateButtons()
	if assets.problem != "" {
		a.detail(assets.problem, true)
		return
	}
	if !assets.weights || !assets.engine {
		a.detail("缺少检查点、便携 Python 或 ComfyUI 入口", true)
		return
	}
	cfg := portableConfig()
	cfg.checkpoint = c.Checkpoint
	if _, err := cfg.template(cfg.workflowID()); err != nil {
		a.detail(err.Error(), true)
		return
	}
	if action == "check" {
		a.detail("检查点、便携入口与工作流存在 · 兼容性由首次出图验证", false)
		return
	}
	if a.storeChoice(c) {
		a.renderChoices()
		a.detail("已选择 "+a.library.display(m)+" · 出图时加载 · 工作流 "+cfg.workflowID(), false)
	}
}

func trustedRelease(r release) bool {
	return slices.Contains(catalogVersions(), r) && r.Bytes > 0 && len(r.SHA256) == 64 &&
		(r.Engine == "strata" && strings.HasPrefix(r.URL, strataReleases) || r.Engine == "basalt" && strings.HasPrefix(r.URL, basaltReleases))
}
func (a *application) usable(e installation) bool {
	b := a.backend.modelRuntime(e)
	return b.python != "" && (e.Engine == "strata" && b.control != "" || e.Engine == "basalt" && b.basaltPython != "")
}

var comfyVersionLine = regexp.MustCompile(`(?m)^__version__\s*=\s*["']([0-9][0-9a-zA-Z.+-]{0,40})["']`)

func comfyVersion() string {
	data, err := os.ReadFile(filepath.Join(portableConfig().Root, "comfyui_version.py"))
	if err == nil {
		if m := comfyVersionLine.FindSubmatch(data); len(m) > 1 {
			return string(m[1])
		}
	}
	return ""
}

// All supported versions within a family share their major and minor.
func (a *application) previous(r release) string {
	if !hasVersion(a.engines, r) {
		return ""
	}
	patch := func(v string) int { n, _ := strconv.Atoi(v[strings.LastIndexByte(v, '.')+1:]); return n }
	best := ""
	for _, v := range a.readyVersions[r.Engine] {
		if patch(v) < patch(r.Version) && (best == "" || patch(v) > patch(best)) {
			best = v
		}
	}
	return best
}
func (a *application) engineVersionMenu(hwnd, coordinates uintptr, i int) {
	if a.page != enginePage || a.busy || a.closing || a.forcing || a.libraryErr != nil {
		return
	}
	r, ok := a.engineCardView(i)
	if !ok {
		return
	}
	v := a.previous(r)
	if v == "" {
		return
	}
	menu, _, _ := user.NewProc("CreatePopupMenu").Call()
	if menu == 0 {
		return
	}
	defer user.NewProc("DestroyMenu").Call(menu)
	user.NewProc("AppendMenuW").Call(menu, 0, 1, str("回退模型绑定至 "+v))
	x, y := int32(int16(coordinates)), int32(int16(coordinates>>16))
	if x == -1 && y == -1 {
		var bounds rect
		user.NewProc("GetWindowRect").Call(hwnd, pointer(&bounds))
		x, y = bounds.Left, bounds.Bottom
	}
	selected, _, _ := user.NewProc("TrackPopupMenu").Call(menu, 0x182, uintptr(x), uintptr(y), 0, a.hwnd, 0)
	if selected != 1 {
		return
	}
	if alert(a.hwnd, fmt.Sprintf("将 %s %s 的模型绑定和新导入首选回退至 %s？当前运行与就绪快照不变。", engineLabel(r.Engine), r.Version, v), 4|32|256) != 6 {
		return
	}
	a.applyRollback(r, v)
}
func (a *application) applyRollback(r release, v string) {
	if v == "" || a.previous(r) != v || a.libraryErr != nil {
		return
	}
	next := a.library
	next.Models = slices.Clone(next.Models)
	next.Preferred = maps.Clone(next.Preferred)
	if next.Preferred == nil {
		next.Preferred = map[string]string{}
	}
	next.Preferred[r.Engine] = v
	for i, m := range next.Models {
		if m.Engine == r.Engine && m.Version == r.Version {
			next.Models[i].Version = v
		}
	}
	if err := next.save(a.libraryPath); err != nil {
		a.detail(err.Error(), true)
		return
	}
	a.library = next
	c := a.choices
	if c.Engine == r.Engine && c.Version == r.Version {
		c.Version = v
		if !a.storeChoice(c) {
			a.renderEngines()
			return
		}
	}
	a.rememberEnginePick(release{Engine: r.Engine, Version: v})
	a.renderEngines()
	a.detail("已回退绑定 · "+v, false)
}

func (a *application) wrapGGUF(path string) (model, error) {
	// The bridge consumes a Basalt v2 config. Never put it beside the user's weights.
	dir := filepath.Join(a.home, "local-models")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return model{}, err
	}
	config := filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(strings.ToLower(filepath.Clean(path))))))
	if _, err := os.Lstat(config); os.IsNotExist(err) {
		data, err := json.Marshal(map[string]any{"version": 2, "models": []map[string]string{{"model": path}}})
		if err != nil {
			return model{}, err
		}
		if err = atomicWrite(config, data); err != nil {
			return model{}, err
		}
	}
	if !strings.EqualFold(configWeight(config, "", false), path) {
		return model{}, fmt.Errorf("本地模型配置不匹配")
	}
	return inspectSource(config)
}
