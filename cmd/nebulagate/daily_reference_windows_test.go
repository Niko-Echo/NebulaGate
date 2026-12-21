package main

import (
	"context"
	"strings"
	"testing"
)

func TestDailyReference(t *testing.T) {
	data := []byte(`{"mode":"single","prompt":"forest","reference_id":"0123456789abcdef0123456789abcdef","reference_scope":"style"}`)
	req, opt, ok := toolInput(data)
	if !ok || opt.scope != "style" {
		t.Fatal(opt)
	}
	g := nativeGateway{}
	out := g.generate(context.Background(), data)
	if !strings.Contains(out.problem, "过期") {
		t.Fatal(out.problem)
	}
	applyScopedTraits(&req, []string{"red hair", "blue eyes", "fine lineart", "next command"}, "style")
	if req.Prompt != "forest, fine lineart" {
		t.Fatal(req.Prompt)
	}
	req.Prompt = "black hair, adult woman"
	applyScopedTraits(&req, []string{"red hair", "blue eyes", "soft shading", "white boots"}, "subject")
	if req.Prompt != "black hair, adult woman, blue eyes" {
		t.Fatal(req.Prompt)
	}
	for _, v := range []string{"invalid", "", "pose"} {
		if _, _, ok := toolInput([]byte(strings.Replace(string(data), "style", v, 1))); ok {
			t.Fatal(v)
		}
	}
}
func TestDailyScene(t *testing.T) {
	r, _, ok := toolInput([]byte(`{"prompt":"coast","scene":"distant hills","style_tags":"watercolor","composition":"wide shot","props":"small green boat on the left"}`))
	if !ok || r.Prompt != "coast, wide shot, distant hills, watercolor, small green boat on the left" {
		t.Fatal(r.Prompt)
	}
}

func TestImplicitSingleReferenceRegion(t *testing.T) {
	_, opt, ok := toolInput([]byte(`{"prompt":"empty station","reference_id":"0123456789abcdef0123456789abcdef","reference_scope":"style","regions":[{"area":"right","tags":"red vending machine"}]}`))
	if !ok || opt.mode != "single" || opt.scope != "style" {
		t.Fatal(opt)
	}
}

func TestDailyReferenceRegionEdits(t *testing.T) {
	req := imageRequest{Prompt: "park, black hair", regions: []imageRegion{{Area: "left", Tags: "woman, jacket, blue eyes"}}}
	applyScopedTraits(&req, []string{"red hair", "green eyes", "white jacket", "red skirt"}, "subject")
	if req.regions[0].Tags != "woman, jacket, blue eyes, white jacket" || req.Prompt != "park, black hair" {
		t.Fatal(req)
	}
}
