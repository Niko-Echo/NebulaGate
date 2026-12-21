package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	referenceApplied     = "已接入本次附件参考图 IP-Adapter Plus SDXL 条件"
	referenceMaxEdge     = 4096
	referenceMaxPixels   = 16 << 20
	referenceCanvasLimit = 1024
)

type referenceInput struct {
	control *cannyControl
	png     []byte
	tuning  referenceTuning
	note    string
}

type referenceTuning struct {
	scope      string
	weightType string
	weight     float64
	start      float64
	end        float64
}

func (p referenceTuning) invalid() bool {
	switch p.scope {
	case "style", "subject", "both":
	default:
		return true
	}
	switch p.weightType {
	case "linear", "ease out", "style transfer":
	default:
		return true
	}
	if math.IsNaN(p.weight) || math.IsInf(p.weight, 0) || p.weight < 0.1 || p.weight > 0.8 {
		return true
	}
	if math.IsNaN(p.start) || math.IsInf(p.start, 0) || p.start < 0 || p.start > 0.5 {
		return true
	}
	if math.IsNaN(p.end) || math.IsInf(p.end, 0) || p.end < 0.4 || p.end > 1 || p.end-p.start < 0.2-1e-12 {
		return true
	}
	return false
}

// In-memory job-ID binding only: reference bytes and attachment IDs are never
// persisted into imageJob JSON or accepted from file paths or URLs.
var referenceInputs sync.Map

var userEditHint = regexp.MustCompile(`(?i)改成|换成|改为|换穿|改穿|不要原|改变|染成|剪短|留长|换装|改色|\b(change|replace|instead of|recolor|swap|dye|remove)\b`)
var referenceMedium = regexp.MustCompile(`(?i)\b(watercolou?r|oil painting|pencil|ink wash|pixel art|photorealistic|monochrome|sketch|gouache)\b|水彩|水墨|油画|素描|改画风`)

func hasExplicitSubjectEdits(req imageRequest, requirements string) bool {
	if userEditHint.MatchString(requirements) {
		return true
	}
	check := func(text string) bool {
		for _, tag := range splitWAITags(text) {
			if waiWeightedTag.MatchString(tag) {
				return true
			}
			key := waiStyleSeparator.Replace(waiTagKey(tag))
			for _, slot := range visualSlots(key) {
				if strings.HasSuffix(slot, " color") || slot == "hair length" || slot == "hood" {
					return true
				}
			}
		}
		return false
	}
	if check(req.Prompt) || check(req.Negative) {
		return true
	}
	for _, r := range req.regions {
		if check(r.Tags) {
			return true
		}
	}
	return false
}

func hasExplicitStyleEdits(req imageRequest) bool {
	if req.waiStyle != "" || referenceMedium.MatchString(req.Prompt) {
		return true
	}
	check := func(text string) bool {
		for _, tag := range splitWAITags(text) {
			key := waiStyleSeparator.Replace(waiTagKey(tag))
			if isGlobalSharedStyleTag(key) {
				return true
			}
		}
		return false
	}
	for _, region := range req.regions {
		if check(region.Tags) || referenceMedium.MatchString(region.Tags) {
			return true
		}
	}
	return check(req.Prompt) || check(req.Negative)
}

// selectReferenceTuning maps scope ("style" / "subject" / "both") to distinct
// IPAdapterPlus SDXL conditioning profiles while attenuating weight and range
// when explicit user edits or multi-region layouts are present.
func selectReferenceTuning(req imageRequest, scope, requirements string) (referenceTuning, string, bool) {
	multiRegion := len(req.regions) >= 2
	subjectEdited := hasExplicitSubjectEdits(req, requirements)
	styleEdited := hasExplicitStyleEdits(req) || referenceMedium.MatchString(requirements)

	switch scope {
	case "style":
		t := referenceTuning{
			scope:      "style",
			weightType: "style transfer",
			weight:     0.55,
			start:      0.0,
			end:        0.80,
		}
		var notes []string
		if styleEdited {
			t.weight, t.end = 0.40, 0.65
			notes = append(notes, "检测到显式画风改动已收紧参考权重")
		}
		return t, strings.Join(notes, "；"), true

	case "subject":
		if multiRegion {
			return referenceTuning{}, "降级为文本：多区域单图（regions≥2）不启用整图人物像素引导，防止单人特征跨区串染", false
		}
		t := referenceTuning{
			scope:      "subject",
			weightType: "ease out",
			weight:     0.52,
			start:      0.0,
			end:        0.72,
		}
		var notes []string
		if subjectEdited {
			t.weight, t.end = 0.38, 0.60
			notes = append(notes, "优先用户显式外观/服装改动已收紧参考权重")
		}
		return t, strings.Join(notes, "；"), true

	case "both":
		if multiRegion {
			t := referenceTuning{
				scope:      "style",
				weightType: "style transfer",
				weight:     0.50,
				start:      0.0,
				end:        0.75,
			}
			notes := []string{"多区域单图仅接入参考画风以避免人物跨区克隆"}
			if styleEdited {
				t.weight, t.end = 0.38, 0.62
				notes = append(notes, "检测到显式画风改动已收紧参考权重")
			}
			return t, strings.Join(notes, "；"), true
		}
		t := referenceTuning{
			scope:      "both",
			weightType: "linear",
			weight:     0.54,
			start:      0.05,
			end:        0.75,
		}
		var notes []string
		if subjectEdited || styleEdited {
			t.weight, t.end = 0.40, 0.62
			notes = append(notes, "优先用户显式改动已收紧参考权重")
		}
		return t, strings.Join(notes, "；"), true
	}
	return referenceTuning{}, "降级为文本：参考范围无效", false
}

// sanitizeReferencePNG decodes in-memory attachment bytes (PNG/JPEG), strips all
// metadata chunks, downscales huge dimensions to <=1024, and pads non-square
// images onto a neutral white square canvas so CLIP Vision center-crop keeps the
// full subject and framing intact. Unsupported formats (such as WebP without an
// external decoder) return an explicit fallback reason instead of failing the job.
func sanitizeReferencePNG(data []byte) ([]byte, string) {
	return sanitizeAttachment(data, true)
}

func sanitizeCannyPNG(data []byte) ([]byte, string) {
	return sanitizeAttachment(data, false)
}

func sanitizeAttachment(data []byte, square bool) ([]byte, string) {
	if len(data) == 0 || len(data) > 8<<20 {
		return nil, "降级为文本：参考图大小无效"
	}
	mime := http.DetectContentType(data)
	if mime == "image/webp" {
		return nil, "降级为文本：当前轻量构建不支持 WebP 像素直接引导（请附 PNG 或 JPEG，已沿用文本/视觉标签）"
	}
	if mime != "image/png" && mime != "image/jpeg" {
		return nil, "降级为文本：参考图格式不支持像素引导"
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > referenceMaxEdge || cfg.Height > referenceMaxEdge || cfg.Width*cfg.Height > referenceMaxPixels {
		return nil, "降级为文本：参考图尺寸超出安全上限或无法解码"
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "降级为文本：参考图像素解码失败"
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	side := max(sw, sh)
	targetSide := min(side, referenceCanvasLimit)

	dw, dh := sw, sh
	if side > targetSide {
		dw = max(1, (sw*targetSide+side/2)/side)
		dh = max(1, (sh*targetSide+side/2)/side)
	}
	w, h := targetSide, targetSide
	if !square {
		w, h = dw, dh
	}
	canvas := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(canvas, canvas.Bounds(), image.White, image.Point{}, draw.Src)
	ox := (w - dw) / 2
	oy := (h - dh) / 2
	if dw == sw && dh == sh {
		draw.Draw(canvas, image.Rect(ox, oy, ox+dw, oy+dh), src, b.Min, draw.Over)
	} else {
		// Bilinear-free nearest/box downsample into clean RGBA pixels (up to 1024px for 224px CLIP Vision).
		for y := 0; y < dh; y++ {
			sy := b.Min.Y + (y*sh)/dh
			for x := 0; x < dw; x++ {
				sx := b.Min.X + (x*sw)/dw
				r, g, bl, a := src.At(sx, sy).RGBA()
				if a == 0xffff {
					canvas.SetRGBA(ox+x, oy+y, color.RGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(bl >> 8), A: 255})
				} else if a > 0 {
					// Composite premultiplied color over white background.
					inv := uint32(0xffff - a)
					canvas.SetRGBA(ox+x, oy+y, color.RGBA{R: uint8((r + inv) >> 8), G: uint8((g + inv) >> 8), B: uint8((bl + inv) >> 8), A: 255})
				}
			}
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, canvas); err != nil || out.Len() == 0 {
		return nil, "降级为文本：参考图重编码失败"
	}
	return out.Bytes(), ""
}

func applyReferenceAdapter(parent context.Context, c *comfyClient, base string, ref referenceInput, graph map[string]imageNode) string {
	p := ref.tuning
	if p.invalid() || base == "" || len(ref.png) == 0 {
		return "降级为文本：参考引导参数无效"
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	sampler, hasSampler := graph["5"]
	loader, hasLoader := graph["1"]
	if !hasSampler || sampler.ClassType != "KSampler" || sampler.Inputs == nil || !hasLoader || loader.ClassType != "CheckpointLoaderSimple" {
		return "降级为文本：工作流不兼容"
	}
	for _, spec := range [][3]string{
		{"IPAdapterAdvanced", "weight_type", p.weightType},
		{"IPAdapterModelLoader", "ipadapter_file", adapterWeight},
		{"CLIPVisionLoader", "clip_name", visionWeight},
		{"LoadImage", "", ""},
	} {
		if !adapterNode(ctx, c, spec[0], spec[1], spec[2]) {
			return "降级为文本：未就绪 " + spec[0]
		}
	}
	inputDir := filepath.Join(base, "input")
	name, err := newImageID()
	if err != nil || os.MkdirAll(inputDir, 0700) != nil || ctx.Err() != nil {
		return "降级为文本：参考引导输入不可用"
	}
	name += ".png"
	info, err := os.Lstat(inputDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "降级为文本：参考引导输入目录无效"
	}
	path := filepath.Join(inputDir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "降级为文本：无法暂存参考图"
	}
	_, writeErr := f.Write(ref.png)
	if f.Close() != nil || writeErr != nil || ctx.Err() != nil {
		_ = os.Remove(path)
		return "降级为文本：无法暂存参考图"
	}
	nextID := 8
	loadID := nextGraphNodeID(graph, &nextID)
	modelID := nextGraphNodeID(graph, &nextID)
	visionID := nextGraphNodeID(graph, &nextID)
	applyID := nextGraphNodeID(graph, &nextID)

	modelInput := sampler.Inputs["model"]
	if modelInput == nil {
		modelInput = []any{"1", 0}
	}
	graph[loadID] = imageNode{ClassType: "LoadImage", Inputs: map[string]any{"image": name}}
	graph[modelID] = imageNode{ClassType: "IPAdapterModelLoader", Inputs: map[string]any{"ipadapter_file": adapterWeight}}
	graph[visionID] = imageNode{ClassType: "CLIPVisionLoader", Inputs: map[string]any{"clip_name": visionWeight}}
	graph[applyID] = imageNode{ClassType: "IPAdapterAdvanced", Inputs: map[string]any{
		"model":          modelInput,
		"ipadapter":      []any{modelID, 0},
		"clip_vision":    []any{visionID, 0},
		"image":          []any{loadID, 0},
		"weight":         p.weight,
		"weight_type":    p.weightType,
		"combine_embeds": "concat",
		"start_at":       p.start,
		"end_at":         p.end,
		"embeds_scaling": "V only",
	}}
	graph["5"].Inputs["model"] = []any{applyID, 0}

	status := fmt.Sprintf("%s（范围 %s，%s，权重 %g，区间 %g–%g）", referenceApplied, p.scope, p.weightType, p.weight, p.start, p.end)
	if ref.note != "" {
		status += "；" + ref.note
	}
	return status
}
