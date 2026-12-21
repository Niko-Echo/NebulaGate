package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"testing"
)

func TestThreeViewGuidanceLimits(t *testing.T) {
	const base = `{"prompt":"x","requirements":"三视图","front_guidance":true`
	req, opt, ok := toolInput([]byte(base + "}"))
	if !ok || !opt.frontGuidance || req.guidance != (frontTuning{0.55, 0.42, 0, 0.75, ""}) {
		t.Fatal(req.guidance, opt)
	}
	for _, extra := range []string{
		`"front_side_weight":0.09`, `"front_back_weight":0.81`, `"front_side_weight":"0.5"`, `"front_start":null`,
		`"front_start":-0.1`, `"front_start":0.51`, `"front_end":1.01`, `"front_end":0.39`,
		`"front_start":0.5,"front_end":0.5`, `"front_start":0.3,"front_end":0.49`,
		`"front_end":1e999`, `"front_start":0.2,"front_start":0.1`,
	} {
		if _, _, ok := toolInput([]byte(base + "," + extra + "}")); ok {
			t.Error("accepted", extra)
		}
	}
	for _, raw := range []string{`{"prompt":"x","front_side_weight":0.5}`, `{"prompt":"x","mode":"three_view","front_guidance":false,"front_end":0.9}`} {
		if _, _, ok := toolInput([]byte(raw)); ok {
			t.Error(raw)
		}
	}
	if _, _, ok := toolInput([]byte(base + `,"front_side_weight":0.1,"front_back_weight":0.8,"front_start":0.5,"front_end":0.7}`)); !ok {
		t.Error("boundary rejected")
	}
	if (frontTuning{math.NaN(), 0.4, 0, 0.8, ""}).invalid() == "" {
		t.Error("non-finite internal tuning")
	}
	var schema struct{ Properties map[string]json.RawMessage }
	if json.Unmarshal(imageSchema, &schema) != nil {
		t.Fatal("invalid MCP schema")
	}
	for _, key := range []string{"front_side_weight", "front_back_weight", "front_start", "front_end"} {
		if schema.Properties[key] == nil {
			t.Error(key)
		}
	}
}

func TestThreeViewFullFront(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 768, 1280))
	top, bottom := color.RGBA{R: 150, A: 255}, color.RGBA{B: 120, A: 255}
	img.Set(0, 0, top)
	img.Set(767, 1279, bottom)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	got, err := png.Decode(bytes.NewReader(squareFront(b.Bytes())))
	if err != nil || got.Bounds() != image.Rect(0, 0, 1280, 1280) {
		t.Fatal("incorrect CLIP copy", err)
	}
	for pt, want := range map[image.Point]color.RGBA{{256, 0}: top, {1023, 1279}: bottom, {0, 0}: {255, 255, 255, 255}, {1279, 1279}: {255, 255, 255, 255}} {
		if color.RGBAModel.Convert(got.At(pt.X, pt.Y)) != want {
			t.Error("crop or stretch", pt)
		}
	}
	if squareFront(b.Bytes()[:30]) != nil {
		t.Fatal("accepted incomplete image")
	}
}

func TestThreeViewStructured(t *testing.T) {
	r, o, ok := toolInput([]byte(`{"requirements":"画三视图，白衬衫，不要毛衣","prompt":"1girl, black hair","subject":"silver hair, black_hair, blue eyes","outfit":"white shirt, black jacket, red trim","style_tags":"fine lineart","negative":"blue_eyes, sweater"}`))
	if !ok || !o.frontGuidance || o.enabled != nil || strings.Contains(r.Prompt, "silver hair") || strings.Contains(r.Negative, "eyes") {
		t.Fatal(r, o)
	}
	for i := 1; i <= 3; i++ {
		r.view = i
		p, n := viewTags(r)
		for _, tag := range []string{"standing upright", "eye level", "white shirt", "fine lineart"} {
			if !strings.Contains(p, tag) {
				t.Error(p)
			}
		}
		for _, tag := range []string{"leaning forward", "sweater", "red hair", "red shirt"} {
			if !strings.Contains(n, tag) {
				t.Error(n)
			}
		}
		if strings.Count(p, "black hair") != 1 || strings.Count(n, "sweater,") != 1 {
			t.Error(p, n)
		}
	}
	r, o, ok = toolInput([]byte(`{"mode":"three_view","prompt":"white shirt, red sweater, black hair, red hair tips","composition":"sitting, leaning forward, from above","front_guidance":false,"review":false}`))
	r.view = 2
	p, n := viewTags(r)
	if !ok || o.frontGuidance || o.enabled == nil || *o.enabled || strings.Contains(p, "standing upright") || strings.Contains(p, "eye level") || !strings.Contains(p, "sitting") || !strings.Contains(p, "from above") || strings.Contains(n, "leaning") || strings.Contains(n, "sweater") || strings.Contains(n, "red hair") {
		t.Fatal(p, n, o)
	}
	for _, field := range []string{`"subject":1`, `"outfit":"("`, `"style_tags":"` + strings.Repeat("a", 321) + `"`} {
		if _, _, ok := toolInput([]byte(`{"prompt":"x",` + field + `}`)); ok {
			t.Fatal(field)
		}
	}
}

func TestThreeViewSoftConsistency(t *testing.T) {
	const shared = "1girl, black hair, long hair, waist-length straight hair, black hooded jacket with silver zipper, red cords attached to hem, white shirt, black pleated skirt, dark grey thighhighs, black boots, blue eyes, (fine_lineart:1.2)"
	for i := 1; i <= 3; i++ {
		for _, redo := range []bool{false, true} {
			p, n := viewTags(imageRequest{Prompt: shared, Negative: "bad hands, thick outlines, cel shading, vivid colors", waiStyle: "soft_muted", view: i, emphasize: redo})
			for _, tag := range []string{"(fine_lineart:1.2)", "soft shading", "muted colors", "hair ends at waist", "black hooded jacket", "white shirt", "black pleated skirt", "dark grey thighhighs", "black boots", "silver zipper", "red cords attached to hem"} {
				if !strings.Contains(p, tag) {
					t.Errorf("missing %q: %s", tag, p)
				}
			}
			if !strings.HasPrefix(p, "solo, (fine_lineart:1.2), (soft shading:1.12), (muted colors:1.12)") || strings.Contains(p, "(long hair:") || strings.Contains(p, "blue eyes") != (i != 3) {
				t.Fatal(p)
			}
			if !strings.HasPrefix(n, "thick outlines, cel shading, vivid colors,") || !strings.Contains(n, "floor-length hair") || !strings.Contains(n, "silver jacket") || strings.Contains(n, "silver zipper") || strings.Contains(n, "white shirt") {
				t.Fatal(n)
			}
		}
	}
	for _, tc := range []struct{ p, n string }{
		{"bold lines, cel shading, vivid colors", ""},
		{"", "fine lineart, (soft_shading:1.1), muted colors"},
		{"lineless, flat color, high saturation", ""},
	} {
		p, n := viewTags(imageRequest{Prompt: "1girl, " + tc.p, Negative: tc.n, waiStyle: "soft_muted", view: 2})
		for _, tag := range []string{"fine lineart", "soft shading", "muted colors"} {
			if strings.Contains(p, tag) {
				t.Error("style override", p)
			}
		}
		for _, tag := range []string{"thick outlines", "hard cel shading", "oversaturated colors"} {
			if strings.Contains(n, tag) {
				t.Error("negated user style", n)
			}
		}
	}
	p, n := viewTags(imageRequest{Prompt: "floor-length hair, black and white coat, silver jacket, white boots", view: 3})
	if !strings.Contains(p, "floor-length hair") || strings.Contains(n, "floor-length hair") || strings.Contains(n, "white coat") || strings.Contains(n, "silver jacket") || strings.Contains(p, "soft shading") {
		t.Fatal(p, n)
	}
}
