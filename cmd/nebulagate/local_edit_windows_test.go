package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalEdit(t *testing.T) {
	const raw = `{"prompt":"blue wall","mode":"single","edit_id":"0123456789abcdef0123456789abcdef","inpaint_region":"left"}`
	req, opt, ok := toolInput([]byte(raw))
	if !ok || req.edit == nil || opt.enabled != nil {
		t.Fatal(opt)
	}
	for _, bad := range []string{strings.Replace(raw, "single", "three_view", 1), strings.Replace(raw, "0123456789abcdef0123456789abcdef", "https://example.org", 1), strings.Replace(raw, "left", "../mask.png", 1), raw[:len(raw)-1] + `,"denoise":0.8}`, raw[:len(raw)-1] + `,"width":128}`} {
		if _, _, ok := toolInput([]byte(bad)); ok {
			t.Fatal(bad)
		}
	}
	enc := func(c color.RGBA) []byte {
		im := image.NewRGBA(image.Rect(0, 0, 128, 128))
		for i := 0; i < 128; i++ {
			for j := 0; j < 128; j++ {
				c.G = uint8(j)
				im.SetRGBA(i, j, c)
			}
		}
		var b bytes.Buffer
		if png.Encode(&b, im) != nil {
			t.Fatal("encode")
		}
		return b.Bytes()
	}
	e := req.edit
	if !e.prepare(enc(color.RGBA{R: 255, A: 255})) || e.id != "" {
		t.Fatal("source")
	}
	base := t.TempDir()
	if os.Mkdir(filepath.Join(base, "input"), 0700) != nil {
		t.Fatal("input")
	}
	g := map[string]imageNode{"1": {ClassType: "CheckpointLoaderSimple"}, "5": {"KSampler", map[string]any{}}}
	if !e.stage(base, g) || g["5"].Inputs["denoise"] != 0.45 || g["editNoise"].ClassType != "SetLatentNoiseMask" || e.stage(base, g) {
		t.Fatal("graph or exclusive file")
	}
	result, err := png.Decode(bytes.NewReader(e.merge(enc(color.RGBA{B: 255, A: 255}))))
	if err != nil {
		t.Fatal(err)
	}
	for y := 0; y < 128; y++ {
		for x := 0; x < 128; x++ {
			got := color.RGBAModel.Convert(result.At(x, y)).(color.RGBA)
			if x >= 69 && got != e.src.RGBAAt(x, y) || x < 32 && got.B != 255 {
				t.Fatal(x, y, got)
			}
		}
	}
	if e.merge([]byte("bad")) != nil {
		t.Fatal("invalid output accepted")
	}
}
