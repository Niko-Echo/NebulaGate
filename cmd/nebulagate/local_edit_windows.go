package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"sync"
)

var editInputs sync.Map
var editSlot = make(chan struct{}, 1)
var errLocalEdit = errors.New("局部重绘不可用或已中断，请检查附件和受管 WAI 环境")

func editEnvironment(cfg imageConfig) bool {
	paths := readAdapterFile(filepath.Join(cfg.Root, "extra_model_paths.yaml"), 4096)
	cli := readAdapterFile(filepath.Join(cfg.Root, "comfy", "cli_args.py"), 1<<20)
	return fmt.Sprintf("%x", sha256.Sum256(paths)) == waiPathsHash && bytes.Contains(cli, []byte("--disable-all-custom-nodes")) && bytes.Contains(cli, []byte("--models-directory")) && bytes.Contains(cli, []byte("--disable-metadata"))
}

type localEdit struct {
	id, area string
	strength float64
	src      *image.RGBA
	mask     *image.Gray
}

func (e *localEdit) prepare(data []byte) bool {
	if len(data) == 0 || len(data) > 8<<20 {
		return false
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	w, h := cfg.Width, cfg.Height
	if err != nil || !imageDimensionOK(w) || !imageDimensionOK(h) || w > 1536 || h > 1536 || w*h > 1<<20 {
		return false
	}
	if format != "jpeg" && (format != "png" || len(data) < 25 || data[24] == 16) {
		return false
	}
	im, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return false
	}
	r := image.Rect(0, 0, w, h)
	src := image.NewRGBA(r)
	draw.Draw(src, r, im, image.Point{}, draw.Src)
	if !src.Opaque() {
		return false
	}
	b := resolveRegionBoxes([]imageRegion{{Area: e.area}})[0]
	box := image.Rect(int(b.x*float64(w)), int(b.y*float64(h)), int((b.x+b.w)*float64(w)+0.5), int((b.y+b.h)*float64(h)+0.5)).Intersect(r)
	if box.Empty() || box == r {
		return false
	}
	mask := image.NewGray(r)
	fade := min(32, box.Dx()/4, box.Dy()/4)
	for y := box.Min.Y; y < box.Max.Y; y++ {
		for x := box.Min.X; x < box.Max.X; x++ {
			d := fade
			if box.Min.X > 0 {
				d = min(d, x-box.Min.X)
			}
			if box.Min.Y > 0 {
				d = min(d, y-box.Min.Y)
			}
			if box.Max.X < w {
				d = min(d, box.Max.X-1-x)
			}
			if box.Max.Y < h {
				d = min(d, box.Max.Y-1-y)
			}
			mask.Pix[y*mask.Stride+x] = uint8(255 * d / fade)
		}
	}
	e.src, e.mask, e.id = src, mask, ""
	return true
}

func (e *localEdit) stage(base string, g map[string]imageNode) bool {
	if g["5"].ClassType != "KSampler" || g["5"].Inputs == nil || g["1"].ClassType != "CheckpointLoaderSimple" {
		return false
	}
	dir := filepath.Join(base, "input")
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	for name, im := range map[string]image.Image{"source.png": e.src, "mask.png": e.mask} {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return false
		}
		err = png.Encode(f, im)
		if f.Close() != nil || err != nil {
			return false
		}
	}
	g["editSource"] = imageNode{"LoadImage", map[string]any{"image": "source.png"}}
	g["editMask"] = imageNode{"LoadImageMask", map[string]any{"image": "mask.png", "channel": "red"}}
	g["editEncode"] = imageNode{"VAEEncode", map[string]any{"pixels": []any{"editSource", 0}, "vae": []any{"1", 2}}}
	g["editNoise"] = imageNode{"SetLatentNoiseMask", map[string]any{"samples": []any{"editEncode", 0}, "mask": []any{"editMask", 0}}}
	g["5"].Inputs["latent_image"] = []any{"editNoise", 0}
	g["5"].Inputs["denoise"] = e.strength
	return true
}

func (e *localEdit) merge(data []byte) []byte {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	r := e.src.Rect
	if err != nil || cfg.Width != r.Dx() || cfg.Height != r.Dy() {
		return nil
	}
	im, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	dst := image.NewRGBA(r)
	copy(dst.Pix, e.src.Pix)
	mask := &image.Alpha{Pix: e.mask.Pix, Stride: e.mask.Stride, Rect: r}
	draw.DrawMask(dst, r, im, image.Point{}, mask, image.Point{}, draw.Over)
	var buf bytes.Buffer
	if png.Encode(&buf, dst) != nil {
		return nil
	}
	return buf.Bytes()
}
