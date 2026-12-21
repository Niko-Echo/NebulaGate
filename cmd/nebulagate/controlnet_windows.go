package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/windows"
)

const (
	unionFile     = "xinsir-union-sdxl-1.0-a9e13fd6.safetensors"
	unionBytes    = 2512030408
	unionSHA      = "a9e13fd61f3193887791c8a0dd07a07202174dc47d5ddaea94ea1344f07c7467"
	unionType     = "canny/lineart/anime_lineart/mlsd"
	cannyApplied  = "已启用 ControlNet Union SDXL · Canny"
	cannyFallback = "ControlNet Canny 降级为文本："
)

type cannyControl struct{ strength, end float64 }

func (p *cannyControl) valid() bool {
	return p != nil && p.strength >= .1 && p.strength <= 1 && p.end >= .4 && p.end <= .95
}

// Hold a read-only, non-write-sharing handle through Comfy's entire lifetime.
// No path, node name or weight supplied by the caller reaches the loader.
func openUnion(root string) *os.File {
	dir := filepath.Join(root, "models", "controlnet")
	path := filepath.Join(dir, unionFile)
	for _, p := range []string{filepath.Dir(dir), dir, path} {
		name, e := windows.UTF16PtrFromString(p)
		if e != nil {
			return nil
		}
		attr, e := windows.GetFileAttributes(name)
		if e != nil || attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return nil
		}
	}
	name, _ := windows.UTF16PtrFromString(path)
	h, e := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_SEQUENTIAL_SCAN, 0)
	if e != nil {
		return nil
	}
	f := os.NewFile(uintptr(h), path)
	if info, e := f.Stat(); e == nil && info.Mode().IsRegular() && info.Size() == unionBytes {
		sum := sha256.New()
		if n, e := io.Copy(sum, f); e == nil && n == unionBytes && fmt.Sprintf("%x", sum.Sum(nil)) == unionSHA {
			return f
		}
	}
	f.Close()
	return nil
}

func cannyNodes(ctx context.Context, c *comfyClient) string {
	for _, spec := range [][3]string{{"LoadImage", "", ""}, {"ImageScale", "", ""}, {"Canny", "", ""}, {"ControlNetLoader", "control_net_name", unionFile}, {"SetUnionControlNetType", "type", unionType}, {"ControlNetApplyAdvanced", "", ""}} {
		var info map[string]struct {
			Input struct{ Required map[string][]json.RawMessage }
		}
		if c.do(ctx, "GET", "/object_info/"+spec[0], nil, &info) != nil {
			return spec[0]
		}
		required := info[spec[0]].Input.Required
		if len(required) == 0 {
			return spec[0]
		}
		if spec[1] == "" {
			continue
		}
		choices := required[spec[1]]
		if len(choices) == 0 {
			return spec[0]
		}
		var options []string
		if json.Unmarshal(choices[0], &options) != nil {
			// Comfy V3 serializes typed combo options separately.
			var combo struct{ Options []string }
			if len(choices) < 2 || string(choices[0]) != `"COMBO"` || json.Unmarshal(choices[1], &combo) != nil {
				return spec[0]
			}
			options = combo.Options
		}
		if !slices.Contains(options, spec[2]) {
			return spec[0]
		}
	}
	return ""
}

func applyCanny(parent context.Context, c *comfyClient, base string, ref referenceInput, g map[string]imageNode, job *imageJob) string {
	p := ref.control
	in := g["5"].Inputs
	if !p.valid() || base == "" || len(ref.png) == 0 || g["1"].ClassType != "CheckpointLoaderSimple" || g["5"].ClassType != "KSampler" || in["positive"] == nil || in["negative"] == nil || job.LocalEdit || job.Workflow != waiID || !job.Portable || job.Checkpoint != "" {
		return cannyFallback + "不兼容的工作流"
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	if missing := cannyNodes(ctx, c); missing != "" {
		return cannyFallback + "缺少原生节点或选项 " + missing
	}
	input := filepath.Join(base, "input")
	if info, e := os.Lstat(input); e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return cannyFallback + "临时输入不可用"
	}
	file, e := os.OpenFile(filepath.Join(input, "contours.png"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return cannyFallback + "无法暂存附件"
	}
	_, e = file.Write(ref.png)
	if file.Close() != nil || e != nil || ctx.Err() != nil {
		return cannyFallback + "暂存附件失败"
	}
	g["cnSource"] = imageNode{"LoadImage", map[string]any{"image": "contours.png"}}
	g["cnScale"] = imageNode{"ImageScale", map[string]any{"image": []any{"cnSource", 0}, "width": job.Width, "height": job.Height, "crop": "center", "upscale_method": "bilinear"}}
	g["cnEdges"] = imageNode{"Canny", map[string]any{"image": []any{"cnScale", 0}, "low_threshold": .25, "high_threshold": .55}}
	g["cnWeight"] = imageNode{"ControlNetLoader", map[string]any{"control_net_name": unionFile}}
	g["cnType"] = imageNode{"SetUnionControlNetType", map[string]any{"control_net": []any{"cnWeight", 0}, "type": unionType}}
	g["cnApply"] = imageNode{"ControlNetApplyAdvanced", map[string]any{
		"positive": in["positive"], "negative": in["negative"], "control_net": []any{"cnType", 0}, "image": []any{"cnEdges", 0},
		"strength": p.strength, "start_percent": 0.0, "end_percent": p.end,
	}}
	in["positive"], in["negative"] = []any{"cnApply", 0}, []any{"cnApply", 1}
	return fmt.Sprintf("%s（强度 %g，区间 0–%g）", cannyApplied, p.strength, p.end)
}
