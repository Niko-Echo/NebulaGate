package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageCheckpointPaths(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct{ dir, name string }{
		{"loose", "custom.safetensors"},
		{"models/checkpoints", "illustrious/Anima Mix.safetensors"},
		{"models/checkpoints", "SDXL/custom.safetensors"},
	} {
		dir := filepath.Join(root, tc.dir)
		cfg := portableConfig()
		cfg.checkpoint = fixtureFile(t, dir, tc.name, "fixture")
		tpl, err := cfg.template("local-sdxl")
		if err != nil || tpl.Workflow["1"].ClassType != "CheckpointLoaderSimple" ||
			tpl.Workflow["1"].Inputs["ckpt_name"] != filepath.FromSlash(tc.name) ||
			locateImageModel(cfg.checkpoint).paths()["checkpoints"] != dir {
			t.Fatalf("wrong checkpoint binding for %s: %v, %v", tc.name, tpl.Workflow["1"], err)
		}
		if _, err := cfg.template(waiID); err == nil {
			t.Fatal("explicit workflow silently rebound")
		}
	}
}

func TestAnimaSelectionAndCompanions(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "ComfyUI", "models")
	path := fixtureFile(t, root, "diffusion_models/ANIMA/v2.safetensors", "fixture")
	g := nativeGateway{backend: backend{script: filepath.Join(dir, "launcher.py")}}
	c := homeChoices{Schema: 1, Mode: autoMode}
	c.selectImage(path, true)
	if err := c.save(g.stateDir()); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadImageConfig(g.stateDir())
	if err != nil || cfg.workflowID() != animaID {
		t.Fatal(cfg.workflowID(), err)
	}
	description, schema := g.imageContract()
	if !strings.Contains(description, "Anima") || !json.Valid(schema) || strings.Contains(string(schema), "controlnet") {
		t.Fatal("wrong Anima tool contract")
	}
	out := g.generate(t.Context(), []byte(`{"prompt":"rain"}`))
	app := application{imageAssets: portableImageAssets{engine: true}}
	row := app.modelRow(imageModel(path))
	if row.status != "缺文件" {
		t.Fatal("model library reports incomplete model as ready")
	}
	for _, msg := range []string{out.problem, cfg.entryProblem(), homeImageStatus(c, c.assets(), nil).Model, row.detail} {
		if !strings.Contains(msg, animaEncoder) || !strings.Contains(msg, animaVAE) || strings.Contains(msg, dir) {
			t.Fatalf("bad missing component diagnostic: %q", msg)
		}
	}
	fixtureFile(t, root, "text_encoders/qwen_3_01b.safetensors", "test")
	if _, err := cfg.template(animaID); err == nil || !strings.Contains(err.Error(), animaVAE) || strings.Contains(err.Error(), animaEncoder) {
		t.Fatalf("expected only VAE missing: %v", err)
	}
	fixtureFile(t, root, "vae/"+animaVAE, "test")
	tpl, err := cfg.template(animaID)
	if err != nil || tpl.Workflow["clip"].Inputs["clip_name"] != "qwen_3_01b.safetensors" {
		t.Fatal("fallback encoder not selected", err)
	}
	fixtureFile(t, root, "text_encoders/"+animaEncoder, "test")
	tpl, err = cfg.template(animaID)
	if err != nil {
		t.Fatal(err)
	}
	req, _, ok := modelToolInput([]byte(`{"prompt":"雨后，A train passes. NOT red, blue","scene":"warm light","negative":"blue","seed":81}`), true)
	if !ok {
		t.Fatal("natural language rejected")
	}
	cfg.advanced = settings{"positive": "masterpiece", "steps": "12"}
	job, err := queueToolImage(g.stateDir(), cfg, req)
	if err != nil || job.Workflow != animaID || job.Checkpoint != path || job.Advanced != nil {
		t.Fatal(job, err)
	}
	graph := applyImageFields(tpl, job)
	if graph["1"].ClassType != "UNETLoader" || graph["1"].Inputs["unet_name"] != filepath.FromSlash("ANIMA/v2.safetensors") ||
		graph["clip"].ClassType != "CLIPLoader" || graph["clip"].Inputs["type"] != "qwen_image" || graph["clip"].Inputs["clip_name"] != animaEncoder ||
		graph["vae"].ClassType != "VAELoader" || graph["vae"].Inputs["vae_name"] != animaVAE || !linksToNodeZero(graph["6"].Inputs["vae"], "vae") ||
		!linksToNodeZero(graph["2"].Inputs["clip"], "clip") || !linksToNodeZero(graph["3"].Inputs["clip"], "clip") ||
		graph["2"].Inputs["text"] != "雨后，A train passes. NOT red, blue, warm light" || graph["3"].Inputs["text"] != "blue" ||
		graph["5"].Inputs["seed"] != int64(81) || graph["5"].Inputs["scheduler"] != "simple" {
		t.Fatalf("wrong Anima graph: %+v", graph)
	}
	for _, node := range graph {
		if node.ClassType == "CLIPSetLastLayer" || node.ClassType == "CheckpointLoaderSimple" {
			t.Fatal("SDXL node leaked")
		}
	}
	for _, field := range []string{`"mode":"three_view"`, `"controlnet":"canny"`, `"reference_guidance":true`, `"style":"soft_muted"`, `"edit_id":"abc"`} {
		if out := g.generate(t.Context(), []byte(`{"prompt":"train",`+field+`}`)); !strings.Contains(out.problem, "Anima") {
			t.Fatalf("missing unsupported feature notice: %s", out.problem)
		}
	}
}

func TestAnimaComfyDiscovery(t *testing.T) {
	root := filepath.Join(t.TempDir(), "models")
	cfg := portableConfig()
	cfg.checkpoint = fixtureFile(t, root, "diffusion_models/pack/anima-v1.safetensors", "test")
	fixtureFile(t, root, "text_encoders/pack/"+animaEncoder, "test")
	fixtureFile(t, root, "vae/"+animaVAE, "test")
	paths := locateImageModel(cfg.checkpoint).paths()
	for _, key := range []string{"diffusion_models", "text_encoders", "vae"} {
		if paths[key] != filepath.Join(root, key) {
			t.Fatalf("bad extra model paths: %v", paths)
		}
	}
	tpl, err := cfg.template(animaID)
	if err != nil {
		t.Fatal(err)
	}
	for _, missing := range []string{"", "CLIPLoader", "VAELoader", "UNETLoader"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			class := strings.TrimPrefix(r.URL.Path, "/object_info/")
			spec, ok := map[string][2]string{
				"UNETLoader": {"unet_name", "pack/anima-v1.safetensors"},
				"CLIPLoader": {"clip_name", "pack/" + animaEncoder},
				"VAELoader":  {"vae_name", animaVAE},
			}[class]
			if !ok {
				t.Errorf("unexpected loader %q", class)
			}
			if class == missing {
				spec[1] = "other.safetensors"
			}
			json.NewEncoder(w).Encode(map[string]any{class: map[string]any{"input": map[string]any{"required": map[string]any{spec[0]: [][]string{{spec[1]}}}}}})
		}))
		graph := applyImageFields(tpl, imageJob{})
		err := cfg.checkLoaders(t.Context(), &comfyClient{base: server.URL, client: server.Client()}, graph)
		server.Close()
		if missing == "" {
			if err != nil || graph["1"].Inputs["unet_name"] != "pack/anima-v1.safetensors" {
				t.Fatal("runtime did not bind exact names", err)
			}
		} else if err == nil || !strings.Contains(err.Error(), missing) {
			t.Fatalf("missing %s not detected: %v", missing, err)
		}
	}
}
