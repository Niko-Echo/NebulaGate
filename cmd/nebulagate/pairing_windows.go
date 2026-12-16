package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const importRuntime = 3603

// One card per engine family: name, status and path texts, a version
// dropdown and the row's 切换/下载/取消 button. Each group takes three
// consecutive ids (row i uses base+i), so the bases sit 10 apart and the
// triples never collide with each other.
const (
	engineNameID   = 3620
	engineStatusID = 3630
	enginePathID   = 3640
	engineComboID  = 3650
	engineActionID = 3660
)

var families = []string{"strata", "basalt", portableEngine}

func header(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReaderSize(io.LimitReader(f, 32<<20), 65536)
	read := func(x any) bool { return binary.Read(r, binary.LittleEndian, x) == nil }
	var h struct {
		Magic, Version uint32
		Tensors, Pairs uint64
	}
	bad := fmt.Errorf("GGUF 文件头无效或缺少架构")
	if !read(&h) || h.Magic != 0x46554747 || h.Version < 2 || h.Version > 3 || h.Tensors == 0 || h.Pairs > 65536 {
		return "", bad
	}
	strval := func() string {
		var n uint64
		if !read(&n) || n > 65536 {
			return ""
		}
		b := make([]byte, n)
		if _, e := io.ReadFull(r, b); e != nil {
			return ""
		}
		return string(b)
	}
	arch, q := "", ""
	for i := uint64(0); i < h.Pairs; i++ {
		k := strval()
		var t uint32
		if k == "" || !read(&t) {
			return "", bad
		}
		if k == "general.architecture" && t == 8 {
			arch = strval()
		} else if k == "general.file_type" && t == 4 {
			var v uint32
			if !read(&v) {
				return "", bad
			}
			q = map[uint32]string{0: "F32", 1: "F16", 2: "Q4_0", 3: "Q4_1", 7: "Q8_0", 10: "Q2_K", 11: "Q3_K_S", 12: "Q3_K_M", 13: "Q3_K_L", 14: "Q4_K_S", 15: "Q4_K_M", 16: "Q5_K_S", 17: "Q5_K_M", 18: "Q6_K", 32: "BF16"}[v]
			if q == "" {
				q = fmt.Sprintf("GGUF type %d", v)
			}
		} else {
			n := uint64(1)
			if t == 9 {
				if !read(&t) || !read(&n) || n > 1000000 {
					return "", bad
				}
			}
			if t == 8 {
				for j := uint64(0); j < n; j++ {
					b, err := r.Peek(8)
					if err != nil {
						return "", bad
					}
					size := binary.LittleEndian.Uint64(b)
					if size > 8<<20 {
						return "", bad
					}
					if _, err = r.Discard(int(size) + 8); err != nil {
						return "", bad
					}
				}
			} else {
				size := map[uint32]uint64{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}[t]
				if size == 0 {
					return "", bad
				}
				if _, err := r.Discard(int(size * n)); err != nil {
					return "", bad
				}
			}
		}
		if arch != "" && q != "" {
			break
		}
	}
	if arch == "" {
		return "", bad
	}
	if q == "" {
		q = "量化未知"
	}
	return arch + " · " + q, nil
}
func primary(src string) string {
	if strings.EqualFold(filepath.Ext(src), ".gguf") {
		return src
	}
	var d struct {
		Cwd  string
		Args []string
	}
	if readJSON(src, &d) == nil {
		base := filepath.Dir(src)
		if d.Cwd != "" {
			base = weightPath(base, d.Cwd)
		}
		for i, s := range d.Args {
			key, v, joined := strings.Cut(s, "=")
			if key == "--native" || key == "--model" || key == "--native-dense-gguf" {
				if !joined && i+1 < len(d.Args) {
					v = d.Args[i+1]
				}
				return weightPath(base, v)
			}
		}
	}
	return configWeight(src, "", false)
}
func (a *application) plan(m model, e installation) (model, error) {
	if !a.usable(e) {
		return model{}, fmt.Errorf("缺少 %s 运行环境", engineLabel(e.Engine))
	}
	path := primary(m.Source)
	if m.Engine == "gguf" || m.Engine != e.Engine {
		if !strings.EqualFold(filepath.Ext(path), ".gguf") {
			return model{}, fmt.Errorf("该配置不含可独立使用的 GGUF")
		}
		meta, err := header(path)
		if err != nil {
			return model{}, err
		}
		if e.Engine == "strata" {
			candidates := []string{}
			for _, x := range a.library.Models {
				if x.Engine == "strata" {
					candidates = append(candidates, x.Source)
				}
			}
			files, _ := filepath.Glob(filepath.Join(os.Getenv("LOCALAPPDATA"), "Strata", "install", "*.json"))
			candidates = append(candidates, files...)
			m = model{}
			for _, src := range candidates {
				if strings.EqualFold(primary(src), path) {
					if rec, err := inspectSource(src); err == nil && rec.Engine == "strata" {
						m = rec
						break
					}
				}
			}
			if m.Source == "" {
				m, err = a.nativePack(path, meta)
				if err != nil {
					return model{}, err
				}
			}
		} else {
			if !strings.Contains(strings.ToLower(meta), "qwen4") {
				return model{}, fmt.Errorf("Basalt 暂未验证 %s", meta)
			}
			if strings.Contains(filepath.Base(path), "-of-") {
				return model{}, fmt.Errorf("分片权重需要完整的 Basalt 配置")
			}
			m, err = a.wrapGGUF(path)
			if err != nil {
				return model{}, err
			}
		}
	}
	m.Version = e.Version
	if err := checkTextFiles(m); err != nil {
		return model{}, err
	}
	return m, nil
}
func (a *application) preflight() {
	a.reason = ""
	a.planned = model{}
	c := a.choices
	if c.Source == "" || c.Version == "" {
		return
	}
	e, ok := resolveEngine(a.engines, model{Engine: c.Engine, Version: c.Version})
	if !ok {
		a.reason = "引擎未安装，请重新选择"
		return
	}
	for _, m := range a.library.Models {
		if strings.EqualFold(c.Source, m.Source) {
			p, err := a.plan(m, e)
			if err != nil {
				a.reason = err.Error()
			} else {
				a.planned = p
			}
			return
		}
	}
	a.reason = "模型已移除"
}
func imported(home string) []installation {
	var list []installation
	if home != "" {
		readJSON(filepath.Join(home, "local-engines.json"), &list)
	}
	return list
}
func (a *application) register(useFolder bool) {
	dir := ""
	if useFolder {
		dir = folder(a.hwnd)
		if dir == "" {
			return
		}
	} else {
		p, err := pickFile(a.hwnd, "选择引擎目录内的 EXE 或组件清单", "*.exe;engine-component.json;server.py")
		if err != nil {
			a.detail(err.Error(), true)
			return
		}
		if p == "" {
			return
		}
		dir = filepath.Dir(p)
	}
	if strings.EqualFold(filepath.Base(dir), "bin") || strings.EqualFold(filepath.Base(dir), "serve") {
		dir = filepath.Dir(dir)
	}
	eng, v := "strata", identifyStrata(dir)
	if v == "" {
		eng, v = "basalt", identifyBasalt(dir)
	}
	if v == "" {
		a.detail("未识别完整的 Strata q4-lite 或 Basalt 0.7.x 引擎目录", true)
		return
	}
	list := slices.DeleteFunc(imported(a.home), func(i installation) bool { return i.Engine == eng && i.Version == v })
	list = append(list, installation{eng, v, dir, "本地导入"})
	data, _ := json.Marshal(list)
	if err := atomicWrite(filepath.Join(a.home, "local-engines.json"), data); err != nil {
		a.detail(err.Error(), true)
		return
	}
	a.rememberEnginePick(release{Engine: eng, Version: v})
	a.scan()
}
func (a *application) syncPicks() {
	portableLabel := comfyVersion()
	if portableLabel == "" {
		portableLabel = "本机便携版"
	}
	for i, engine := range families {
		h := a.controls[engineComboID+i].handle
		send.Call(h, 0x14b, 0, 0)
		pick, priority := -1, 0
		for _, x := range a.engineChoices {
			if x.Engine != engine {
				continue
			}
			label := x.Version
			if engine == portableEngine {
				label = portableLabel
			}
			installed := a.engineInstalled(x)
			current := a.choices.Engine == engine && a.choices.Version == x.Version
			if engine == portableEngine {
				current = a.choices.WAI && a.choices.Portable
			}
			var color uintptr
			switch {
			case installed && current:
				label, color = "✓ "+label+" · 当前", greenColor
			case installed:
				label, color = "✓ "+label+" · 已装", greenColor
			case trustedRelease(x) && !a.invalidSlots[x]:
				label, color = "↓ "+label+" · 可下载", secondaryColor
			}
			index, _, _ := send.Call(h, 0x143, 0, str(label)) // CB_ADDSTRING
			if int32(index) < 0 {
				continue
			}
			send.Call(h, comboSetItemData, index, color)
			rank := 1
			switch {
			case x == a.transfer:
				rank = 6
			case a.enginePicks[engine] == x.Version:
				rank = 5
			case current:
				rank = 4
			case installed && a.library.Preferred[engine] == x.Version:
				rank = 3
			case installed:
				rank = 2
			}
			if rank > priority {
				pick, priority = int(index), rank
			}
		}
		if pick >= 0 {
			send.Call(h, 0x14e, uintptr(pick), 0)
		}
	}
}

func (a *application) engineInstalled(r release) bool {
	if r.Engine == portableEngine {
		return a.imageAssets.engine
	}
	return hasVersion(a.engines, r)
}

// Each card acts on the native combo's actual selection.
func (a *application) engineCardView(i int) (release, bool) {
	if i < 0 || i >= len(families) {
		return release{}, false
	}
	engine := families[i]
	idx := listIndex(a.controls[engineComboID+i].handle, 0x147)
	for _, r := range a.engineChoices {
		if r.Engine == engine {
			if idx == 0 {
				return r, true
			}
			idx--
		}
	}
	return release{}, false
}

func (a *application) engineCardColor(i int) uintptr {
	r, ok := a.engineCardView(i)
	if !ok {
		return secondaryColor
	}
	return a.engineRow(r).color
}

func (a *application) rememberEnginePick(r release) {
	if a.enginePicks == nil {
		a.enginePicks = map[string]string{}
	}
	a.enginePicks[r.Engine] = r.Version
}

// Only use an adjacent native pack explicitly naming the selected GGUF.
// Expert offsets from a different quantization must never be reused.
func (a *application) nativePack(path, meta string) (model, error) {
	if !strings.HasPrefix(meta, "qwen4exp · ") {
		return model{}, fmt.Errorf("Strata q4-lite 未验证 %s", meta)
	}
	dir := filepath.Dir(path)
	for _, pack := range []string{filepath.Join(dir, "pack"), dir} {
		index := filepath.Join(pack, "index.txt")
		f, err := os.Open(index)
		if err != nil {
			continue
		}
		line, _ := bufio.NewReader(io.LimitReader(f, 1024)).ReadString('\n')
		f.Close()
		if !strings.HasSuffix(strings.TrimSpace(line), "(native experts) from "+filepath.Base(path)) {
			continue
		}
		tok := filepath.Join(pack, "tokenizer")
		for _, file := range []string{"dense.bin", "native_experts.txt", "tokenizer/tokenizer.json"} {
			if !regular(filepath.Join(pack, file)) {
				return model{}, fmt.Errorf("Strata 包缺少 %s", file)
			}
		}
		ple, _ := filepath.Glob(filepath.Join(dir, "*-00002-of-00002.gguf"))
		if len(ple) != 1 || strings.EqualFold(path, ple[0]) {
			return model{}, fmt.Errorf("无法唯一确定 PLE 分片")
		}
		args := []string{"--pack", pack, "--native", path, "--native-dense-gguf", path, "--ple-gguf", ple[0], "--expert-cache", "auto", "--kv", "int8", "--kv-resident", "32768", "--max-context", "32768"}
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		data, _ := json.Marshal(map[string]any{"model_name": name, "arch": "qwen4exp_q4_lite", "exe": "component:strata-q4-lite", "cwd": dir, "tokenizer": tok, "args": args, "port": 8080, "gpu": 0})
		dst := filepath.Join(a.home, "local-models")
		if err := os.MkdirAll(dst, 0700); err != nil {
			return model{}, err
		}
		src := filepath.Join(dst, fmt.Sprintf("strata-%x.json", sha256.Sum256(data)))
		if !regular(src) {
			if err := atomicWrite(src, data); err != nil {
				return model{}, err
			}
		}
		return inspectSource(src)
	}
	return model{}, fmt.Errorf("%s · 缺匹配的 Strata 原生包或配置", meta)
}
