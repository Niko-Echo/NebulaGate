package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type settings map[string]string

type parameter struct {
	key, label, initial, choices, help string
}

var textParams = []parameter{
	{"context", "上下文", "131072", "32768|65536|131072|262144", "重载后限制输入和回答的 token 总数。例：65536 适合短篇；越长越占内存，客户端也可能更早截断。"},
	{"kv", "KV 格式", "int8", "int8|fp16", "重载后决定历史信息的保存精度。例：int8 省显存；fp16 精度更高，缓存约占两倍空间。"},
	{"resident", "常驻 KV", "32768", "20480|32768|65536", "重载后每个 QSA 层留在显存的缓存单元数。例：20480 更省显存，长文可能变慢；弹性调节需要 32768。"},
	{"method", "推测方法", "MTP", "MTP|关闭", "重载后是否提前预测下一个 token。例：MTP 命中时加速但占内存；关闭移除草稿层，原生包仍需窗口 2。"},
	{"depth", "推测深度", "3", "2|3|4", "仅重载并启用 MTP 后有效。例：3 表示每轮预测窗口；4 可能更快，也可能因猜错而变慢。"},
	{"experts", "专家缓存", "auto", "", "重载后设置显存中的专家预算。例：auto 自动分配，512 固定较小预算，省显存但可能多读磁盘（1–8192）。"},
	{"reserve", "预留 MiB", "512", "", "重载后为其他程序留显存。例：2048 让桌面更宽裕，模型缓存变小。范围 512–8192；Control 可上调下限。"},
	{"elastic", "弹性显存", "自动", "自动|开|关", "仅 GPU 0 且常驻 KV 为 32768 时可临时让出显存。例：自动随便携图片非独占模式开启；显存充足时无需弹性也可共存。"},
	{"vision", "视觉", "开", "开|关", "重载后启用看图。例：开可分析附件，但常驻读图器且须通过加载前清理；关可节省内存。"},
	{"device", "视觉设备", "CPU", "CPU|GPU", "仅重载并开启视觉后有效。例：CPU 节省显存，GPU 较快但与绘图争显存，Control 可能回退 CPU。"},
	{"tokens", "视觉 token", "300", "", "仅重载并开启视觉后有效。例：300 token 适合概览；提高到 1024 可保留细节，但更慢且占上下文（64–2048）。"},
	{"thinking", "请求思考", "跟随", "跟随|开|关", "应用后对当前绑定的下次网关对话生效。例：开适合推理但等待更久；跟随不改请求，客户端显式设置优先。"},
}

var imageParams = []parameter{
	{"sampler", "采样器", "euler_ancestral", "euler_ancestral|euler|dpmpp_2m", "新任务去噪算法。例：euler_ancestral 变化丰富，dpmpp_2m 更平稳；换算法会改变相同种子的效果。"},
	{"scheduler", "调度器", "karras", "normal|karras|simple", "新任务各步去噪强度的分配。例：karras 偏重后段细节，也可能改变对比度，需配合采样器。"},
	{"steps", "步数", "28", "", "新任务去噪次数（1–80）。例：18 出图快，30 通常更细致，继续增加耗时且收益递减。"},
	{"cfg", "提示强度 CFG", "5.5", "", "新任务遵循提示的力度（1–20）。例：5.5 较自然；过高可能过饱和、出现硬边。"},
	{"width", "宽度", "832", "", "单图默认宽度，例：832。64–2048，8 的倍数，宽高积不超 4194304，请求优先。"},
	{"height", "高度", "1216", "", "单图默认高度，例：1216。64–2048，8 的倍数，宽高积不超 4194304，请求优先。"},
	{"seed", "种子", "-1", "", "新任务的初始噪声。例：42 便于对比，-1 随机更有变化；最大 281474976710655。请求指定时优先。"},
	{"positive", "正向前缀", "", "", "新任务加在提示前，例：soft light，统一光线但限制变化；前缀最多 1000 字，合计最多 4000 字。"},
	{"negative", "负向前缀", "", "", "新任务加在负面提示前，例：blurry 减少模糊，也可能压制柔焦；前缀最多 1000 字，合计最多 2000 字。"},
	{"comfy", "Comfy 预留 GB", "1.5", "", "下次便携引擎启动的显存余量（0.5–6）。例：2 给文字留更多空间，绘图可能更慢；不改变共存准入检查。"},
	{"wd", "WD 标签", "开", "开|关", "应用后允许下次标签分析。例：开可在内存充足时用 CPU 提取提示词；未授权、关闭自动清理或非弹性时跳过清理。"},
	{"threshold", "WD 阈值", "0.35", "", "下次开启 WD 分析时筛选普通标签（0–1）。例：0.5 减少误报也会漏掉细节；人物阈值仍为 0.85。"},
	{"review", "自动审图", "关", "关|开", "新 WAI MCP 或对话绘图任务生效。例：开会用已就绪且空闲的视觉模型检查原始要求；确认不符时最多重画一次。无法审图或重画未改善时保留首图。"},
}

var builtins = []string{"日常均衡", "极致速度", "长篇创作", "图文共存"}

func presetValues(image bool, name string) settings {
	fields := textParams
	if image {
		fields = imageParams
	}
	v := settings{}
	for _, f := range fields {
		v[f.key] = f.initial
	}
	switch name {
	case "极致速度":
		if image {
			v["steps"], v["width"], v["height"] = "16", "768", "1024"
		} else {
			v["context"], v["depth"], v["thinking"], v["vision"] = "32768", "4", "关", "关"
		}
	case "长篇创作":
		if image {
			v["steps"], v["sampler"], v["scheduler"] = "32", "dpmpp_2m", "karras"
		} else {
			v["context"], v["thinking"] = "262144", "开"
		}
	case "图文共存":
		if image {
			v["comfy"], v["steps"] = "2", "22"
		} else {
			v["elastic"], v["reserve"] = "开", "2048"
		}
	}
	return v
}

func (v settings) number(k string) int      { n, _ := strconv.Atoi(v[k]); return n }
func (v settings) decimal(k string) float64 { n, _ := strconv.ParseFloat(v[k], 64); return n }

func (v settings) validate(image bool) error {
	fields := textParams
	if image {
		fields = imageParams
	}
	if len(v) != len(fields) {
		return errors.New("参数数量不匹配")
	}
	problems := v.problems(image)
	for _, f := range fields {
		if reason := problems[f.key]; reason != "" {
			return fmt.Errorf("%s：%s", f.label, reason)
		}
	}
	return nil
}

func (v settings) problems(image bool) settings {
	fields := textParams
	if image {
		fields = imageParams
	}
	problems := settings{}
	for _, f := range fields {
		s, ok := v[f.key]
		valid := ok && !strings.ContainsAny(s, "\x00\r\n")
		if f.choices != "" {
			valid = valid && slices.Contains(strings.Split(f.choices, "|"), s)
		}
		integer := func(lo, hi int) bool {
			n, e := strconv.Atoi(s)
			return e == nil && strconv.Itoa(n) == s && n >= lo && n <= hi
		}
		decimal := func(lo, hi float64) bool {
			n, e := strconv.ParseFloat(s, 64)
			return e == nil && !math.IsNaN(n) && n >= lo && n <= hi && strings.Trim(s, "0123456789.") == ""
		}
		switch f.key {
		case "experts":
			valid = valid && (s == "auto" || integer(1, 8192))
		case "reserve":
			valid = valid && integer(512, 8192)
		case "tokens":
			valid = valid && integer(64, 2048)
		case "steps":
			valid = valid && integer(1, 80)
		case "cfg":
			valid = valid && decimal(1, 20)
		case "comfy":
			valid = valid && decimal(.5, 6)
		case "threshold":
			valid = valid && decimal(0, 1)
		case "width", "height":
			valid = valid && integer(imageMinDimension, imageMaxDimension) && imageDimensionOK(v.number(f.key))
		case "seed":
			valid = valid && integer(-1, imageMaxSeed)
		case "positive", "negative":
			valid = valid && len([]rune(s)) <= 1000
		}
		if !valid {
			problems[f.key] = "值不符合说明中的选项或范围"
		}
	}
	markPair := func(a, b, reason string) {
		if problems[a] == "" && problems[b] == "" {
			problems[a], problems[b] = reason, reason
		}
	}
	if image && problems["width"] == "" && problems["height"] == "" && v.number("width")*v.number("height") > imageMaxPixels {
		markPair("width", "height", "宽 × 高不能超过 4194304")
	}
	if !image && v.number("resident") > v.number("context") {
		markPair("resident", "context", "常驻 KV 不能超过上下文")
	}
	if v["elastic"] == "开" && v["resident"] != "32768" {
		markPair("elastic", "resident", "弹性共存需要常驻 KV 32768")
	}
	return problems
}

type profile struct {
	Applied settings
	Custom  map[string]settings
}

// Source identity, engine family and exact release partition the presets.
// The single portable WAI binding has its own namespace.
var waiBinding = model{Source: waiID, Engine: "comfy-portable", Version: "17"}

func profilePath(dir string, m model) string {
	id := strings.ToLower(filepath.Clean(m.Source)) + "\x00" + m.Engine + "\x00" + m.Version
	return filepath.Join(dir, fmt.Sprintf("advanced-%x.json", sha256.Sum256([]byte(id))))
}
func loadProfile(dir string, m model) (profile, error) {
	p := profile{Custom: map[string]settings{}}
	err := readJSON(profilePath(dir, m), &p)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil || p.Custom == nil {
		return profile{}, errors.New("高级参数文件无法读取")
	}
	if p.Applied != nil {
		err = p.Applied.validate(m == waiBinding)
	}
	return p, err
}
func (p profile) save(dir string, m model) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return errors.New("预设文件超过 4 MiB，请删除部分自定义预设")
	}
	return atomicWrite(profilePath(dir, m), data)
}
func (p profile) edit(old, name string, v settings) (profile, error) {
	if old != "" && p.Custom[old] == nil {
		return p, errors.New("请先选择自定义预设")
	}
	if name != "" && (slices.Contains(builtins, name) || name == "当前设置" || len([]rune(name)) > 30 || name != old && p.Custom[name] != nil) {
		return p, errors.New("名称已占用或超过 30 字")
	}
	p.Custom = maps.Clone(p.Custom)
	delete(p.Custom, old)
	if name != "" {
		p.Custom[name] = maps.Clone(v)
	}
	return p, nil
}

func supportedText(m model) bool {
	var src struct {
		Model string `json:"model_name"`
		GPU   int
		Args  []string
	}
	if m.Engine != "strata" || readJSON(m.Source, &src) != nil || strings.TrimSpace(src.Model) == "" || src.GPU < 0 {
		return false
	}
	// The panel edits the whole MTP/PLE profile, not individual flags.
	seen := map[string]bool{}
	for i, arg := range src.Args {
		flag, value, joined := strings.Cut(arg, "=")
		switch flag {
		case "--draft", "--draft-model":
			return false
		case "--mtp", "--ple-gguf":
			if !joined && i+1 < len(src.Args) {
				value = src.Args[i+1]
			}
			if seen[flag] || strings.TrimSpace(value) == "" || strings.HasPrefix(value, "--") {
				return false
			}
			seen[flag] = true
		}
	}
	return seen["--mtp"] && seen["--ple-gguf"]
}
