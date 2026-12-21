package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
)

// Only the live producer can attach the already sanitized front PNG. A job
// record, replay, external image ID or HTTP request cannot select a file.
type frontInput struct {
	png    []byte
	view   int
	tuning frontTuning
}

type frontTuning struct {
	side, back, start, end float64
	profile                string
}

func defaultFrontTuning() frontTuning {
	return frontTuning{side: 0.55, back: 0.42, start: 0, end: 0.75}
}

func (p frontTuning) invalid() string {
	switch {
	case p.profile != "" && p.profile != "linear" && p.profile != "style":
		return "front_profile"
	case !(p.side >= 0.1 && p.side <= 0.8):
		return "front_side_weight"
	case !(p.back >= 0.1 && p.back <= 0.8):
		return "front_back_weight"
	case !(p.start >= 0 && p.start <= 0.5):
		return "front_start"
	case !(p.end >= 0.4 && p.end <= 1):
		return "front_end"
	case p.end-p.start < 0.2-1e-12:
		return "front_end - front_start must be >= 0.2"
	}
	return ""
}

var frontInputs sync.Map

const (
	adapterFolder = "ComfyUI_IPAdapter_plus"
	adapterWeight = "ip-adapter-plus_sdxl_vit-h.safetensors"
	visionWeight  = "CLIP-ViT-H-14-laion2B-s32B-b79K.safetensors"
	adapterPin    = "NEBULAGATE_TRUSTED_IPADAPTER_SHA256"
	frontApplied  = "已接入本次正面图 IP-Adapter Plus SDXL 条件"
	// This installation's extra_model_paths.yaml adds only the WAI checkpoint.
	// Other configs could inject a second custom_nodes tree under the same name.
	waiPathsHash = "42cb2cb8ea7b29a445b8bd9545c8af48946cc2d8dfafe0fb4da93487f8d85fd6"
)

func readAdapterFile(path string, limit int64) []byte {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) != info.Size() {
		return nil
	}
	return b
}

// A local operator pins the exact reviewed archive. Stage those same bytes,
// never an installed directory discovered by scanning or a path from MCP.
func stageAdapter(cfg imageConfig) (string, string) {
	pin := os.Getenv(adapterPin)
	if len(pin) != 64 {
		return "", "降级为文本：未在本机授权 IP-Adapter 节点包"
	}
	base := filepath.Dir(cfg.Output)
	for _, pair := range [][2]string{{"ipadapter", adapterWeight}, {"clip_vision", visionWeight}} {
		f, err := os.Lstat(filepath.Join(base, "models", pair[0], pair[1]))
		if err != nil || !f.Mode().IsRegular() || f.Size() == 0 {
			return "", "降级为文本：缺少 " + pair[1]
		}
	}
	paths := readAdapterFile(filepath.Join(cfg.Root, "extra_model_paths.yaml"), 4096)
	cli := readAdapterFile(filepath.Join(cfg.Root, "comfy", "cli_args.py"), 1<<20)
	if fmt.Sprintf("%x", sha256.Sum256(paths)) != waiPathsHash || !bytes.Contains(cli, []byte("--whitelist-custom-nodes")) || !bytes.Contains(cli, []byte("--disable-all-custom-nodes")) || !bytes.Contains(cli, []byte("--models-directory")) {
		return "", "降级为文本：ComfyUI 路径配置或白名单能力未通过检查"
	}
	raw := readAdapterFile(filepath.Join(base, "trusted", adapterFolder+".zip"), 8<<20)
	if len(raw) == 0 || fmt.Sprintf("%x", sha256.Sum256(raw)) != pin {
		return "", "降级为文本：节点包缺失或 SHA256 不匹配"
	}
	dir, err := os.MkdirTemp(base, "ng-ip-")
	if err != nil {
		return "", "降级为文本：无法建立隔离目录"
	}
	if !extractAdapter(raw, dir) {
		os.RemoveAll(dir)
		return "", "降级为文本：受信节点包结构无效"
	}
	return dir, "引导待检查"
}

var adapterModule = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\.py$`)

func extractAdapter(raw []byte, base string) bool {
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(z.File) > 128 {
		return false
	}
	dir := filepath.Join(base, "custom_nodes", adapterFolder)
	if os.MkdirAll(dir, 0700) != nil {
		return false
	}
	remaining := int64(16 << 20)
	init := false
	for _, file := range z.File {
		if !adapterModule.MatchString(file.Name) || !filepath.IsLocal(file.Name) || !file.Mode().IsRegular() {
			return false
		}
		r, err := file.Open()
		if err != nil {
			return false
		}
		data, err := io.ReadAll(io.LimitReader(r, remaining+1))
		r.Close()
		remaining -= int64(len(data))
		if err != nil || remaining < 0 {
			return false
		}
		path := filepath.Join(dir, file.Name)
		if _, err := os.Lstat(path); !os.IsNotExist(err) || os.WriteFile(path, data, 0600) != nil {
			return false
		}
		init = init || file.Name == "__init__.py"
	}
	return init
}

func adapterNode(ctx context.Context, c *comfyClient, node, field, weight string) bool {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/object_info/"+node, nil)
	if err != nil {
		return false
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var nodes map[string]struct {
		Input struct{ Required map[string][]json.RawMessage }
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&nodes) != nil {
		return false
	}
	inputs := nodes[node].Input.Required
	if field == "" {
		return len(inputs) > 0
	}
	values := inputs[field]
	var options []string
	return len(values) > 0 && json.Unmarshal(values[0], &options) == nil && slices.Contains(options, weight)
}

func applyFrontAdapter(parent context.Context, c *comfyClient, base string, front frontInput, graph map[string]imageNode) string {
	p := front.tuning
	if p.invalid() != "" {
		return "降级为文本：引导参数越界"
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if front.view < 2 || front.view > 3 || graph["5"].ClassType != "KSampler" || graph["5"].Inputs == nil || graph["1"].ClassType != "CheckpointLoaderSimple" {
		return "降级为文本：工作流不兼容"
	}
	for _, spec := range [][3]string{{"IPAdapterAdvanced", "", ""}, {"IPAdapterModelLoader", "ipadapter_file", adapterWeight}, {"CLIPVisionLoader", "clip_name", visionWeight}, {"LoadImage", "", ""}} {
		if !adapterNode(ctx, c, spec[0], spec[1], spec[2]) {
			return "降级为文本：未就绪 " + spec[0]
		}
	}
	input := filepath.Join(base, "input")
	name, err := newImageID()
	if err != nil || os.MkdirAll(input, 0700) != nil || ctx.Err() != nil {
		return "降级为文本：引导输入不可用"
	}
	name += ".png"
	if len(front.png) == 0 || os.WriteFile(filepath.Join(input, name), front.png, 0600) != nil {
		return "降级为文本：无法暂存正面图"
	}
	kind := "linear"
	if p.profile == "style" {
		kind = "style transfer"
	}
	weight := p.side
	if front.view == 3 {
		weight = p.back
	}
	graph["8"] = imageNode{"LoadImage", map[string]any{"image": name}}
	graph["9"] = imageNode{"IPAdapterModelLoader", map[string]any{"ipadapter_file": adapterWeight}}
	graph["10"] = imageNode{"CLIPVisionLoader", map[string]any{"clip_name": visionWeight}}
	graph["11"] = imageNode{"IPAdapterAdvanced", map[string]any{
		"model": []any{"1", 0}, "ipadapter": []any{"9", 0}, "clip_vision": []any{"10", 0}, "image": []any{"8", 0},
		"weight": weight, "weight_type": kind, "combine_embeds": "concat", "start_at": p.start, "end_at": p.end, "embeds_scaling": "V only",
	}}
	graph["5"].Inputs["model"] = []any{"11", 0}
	return fmt.Sprintf("%s（%s，权重 %g，区间 %g–%g）", frontApplied, kind, weight, p.start, p.end)
}
