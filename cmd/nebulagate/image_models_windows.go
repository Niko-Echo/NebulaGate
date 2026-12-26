package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

const (
	animaID      = "local-anima"
	animaEncoder = "qwen_3_06b_base.safetensors"
	animaVAE     = "qwen_image_vae.safetensors"
)

//go:embed anima.json
var animaTemplate []byte

// Names are relative to the same category roots passed to ComfyUI. A loose
// checkpoint has no category root, so expose just its parent directory.
type imageLayout struct {
	dir, name string
	anima     bool
}

func locateImageModel(path string) imageLayout {
	path = filepath.Clean(path)
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if !strings.EqualFold(filepath.Base(filepath.Dir(dir)), "models") {
			continue
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			break
		}
		switch strings.ToLower(filepath.Base(dir)) {
		case "checkpoints":
			return imageLayout{dir, name, false}
		case "diffusion_models":
			if strings.Contains(strings.ToLower(name), "anima") {
				return imageLayout{dir, name, true}
			}
		}
		break
	}
	return imageLayout{filepath.Dir(path), filepath.Base(path), false}
}

func (m imageLayout) paths() map[string]any {
	if !m.anima {
		return map[string]any{"is_default": true, "checkpoints": m.dir}
	}
	root := filepath.Dir(m.dir)
	return map[string]any{"is_default": true, "diffusion_models": m.dir,
		"text_encoders": filepath.Join(root, "text_encoders"), "vae": filepath.Join(root, "vae")}
}

// WalkDir visits names deterministically. Prefer the canonical file even
// when a different Qwen variant sorts before it or lives in a subdirectory.
func companionName(dir, preferred string) string {
	if regular(filepath.Join(dir, preferred)) {
		return preferred
	}
	var found string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		name := strings.ToLower(d.Name())
		if name == preferred {
			found, _ = filepath.Rel(dir, path)
			return fs.SkipAll
		}
		if preferred == animaEncoder && found == "" && strings.HasPrefix(name, "qwen_3_") && strings.HasSuffix(name, ".safetensors") {
			found, _ = filepath.Rel(dir, path)
		}
		return nil
	})
	return found
}

// Only fixed component names may be reported to remote tool callers.
type animaProblem string

const errAnimaFeature animaProblem = "Anima 支持单图自然语言和标签；三视图、局部重绘、IP-Adapter、ControlNet 和 WAI 风格预设请切换到 WAI v17。"

func (p animaProblem) Error() string { return string(p) }

func (m imageLayout) companions() (string, string, error) {
	root := filepath.Dir(m.dir)
	clip := companionName(filepath.Join(root, "text_encoders"), animaEncoder)
	vae := companionName(filepath.Join(root, "vae"), animaVAE)
	var missing []string
	if clip == "" {
		missing = append(missing, "models/text_encoders/"+animaEncoder+" (qwen_3_*.safetensors)")
	}
	if vae == "" {
		missing = append(missing, "models/vae/"+animaVAE)
	}
	if len(missing) > 0 {
		return "", "", animaProblem("Anima 缺少组件：" + strings.Join(missing, "、"))
	}
	return clip, vae, nil
}

func (c imageConfig) checkLoaders(ctx context.Context, comp *comfyClient, graph map[string]imageNode) error {
	layout := locateImageModel(c.weight())
	type loader struct{ id, class, field, name string }
	loaders := []loader{{"1", "CheckpointLoaderSimple", "ckpt_name", layout.name}}
	if layout.anima {
		clip, _ := graph["clip"].Inputs["clip_name"].(string)
		vae, _ := graph["vae"].Inputs["vae_name"].(string)
		loaders = []loader{{"1", "UNETLoader", "unet_name", layout.name}, {"clip", "CLIPLoader", "clip_name", clip}, {"vae", "VAELoader", "vae_name", vae}}
	}
	for _, l := range loaders {
		var info map[string]struct {
			Input struct {
				Required map[string][]json.RawMessage `json:"required"`
			} `json:"input"`
		}
		err := comp.do(ctx, "GET", "/object_info/"+l.class, nil, &info)
		options := info[l.class].Input.Required[l.field]
		var names []string
		if err != nil || len(options) == 0 || json.Unmarshal(options[0], &names) != nil {
			return fmt.Errorf("ComfyUI 无法读取 %s.%s", l.class, l.field)
		}
		// Comfy validates combo values literally, including separator and case.
		var matched string
		for _, name := range names {
			if strings.EqualFold(filepath.FromSlash(name), l.name) {
				matched = name
				break
			}
		}
		if matched == "" {
			return fmt.Errorf("ComfyUI 未识别 %s：%s", l.class, l.name)
		}
		if inputs := graph[l.id].Inputs; inputs != nil {
			inputs[l.field] = matched
		}
	}
	return nil
}
