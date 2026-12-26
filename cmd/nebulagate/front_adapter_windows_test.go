package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestThreeViewArguments(t *testing.T) {
	for _, size := range []string{`"width":1536,"height":832`, `"width":1344,"height":768`, `"width":1216,"height":832`} {
		r, opt, ok := toolInput([]byte(`{"prompt":"x","requirements":"角色三视图",` + size + `}`))
		if !ok || !opt.correctedSize || r.Width != 768 || r.Height != 1280 {
			t.Fatal(size, opt)
		}
	}
	for _, tc := range [][2]string{
		{`"width":2056,"height":832`, "width"},
		{`"mode":"three_view","width":1544,"height":832`, "width"},
		{`"mode":"three_view","width":1344,"height":769`, "height"},
		{`"mode":"three_view","width":1024,"height":1280`, "width * height"},
		{`"front_guidance":true`, "front_guidance"},
		{`"mode":"three_view","front_guidance":"http://localhost"`, "front_guidance"},
		{`"style":"bad"`, "style"},
	} {
		_, opt, ok := toolInput([]byte(`{"prompt":"x",` + tc[0] + `}`))
		if ok || !strings.Contains(opt.invalid, tc[1]) {
			t.Error(tc, opt.invalid)
		}
	}
	r, opt, ok := toolInput([]byte(`{"prompt":"x","mode":"single","requirements":"三视图","width":1344,"height":768}`))
	if !ok || opt.correctedSize || r.Width != 1344 || r.Height != 768 {
		t.Fatal("single changed")
	}
}

func TestThreeViewAnchors(t *testing.T) {
	for i := 1; i <= 3; i++ {
		p, n := viewTags(imageRequest{view: i, Prompt: "waist-length straight hair, dark grey hair, charcoal hooded jacket with silver zipper, thin red cords, waist and legs, chain on belt, red drawstrings on hood, hanging chains, flying ropes in background, saturated colors"})
		for _, want := range []string{"(dark grey hair:", "(waist-length straight hair:", "(charcoal hooded jacket:", "silver zipper", "thin red cords attached to waist and legs", "chain on belt", "red drawstrings on hood", "hood down", "saturated colors", "pure white background"} {
			if !strings.Contains(p, want) {
				t.Errorf("missing %s: %s", want, p)
			}
		}
		if strings.Contains(p, "hanging chains") || strings.Contains(p, "flying ropes") || strings.Contains(p, ", waist and legs") || strings.Contains(n, ", ropes,") || !strings.Contains(n, "short hair") || !strings.Contains(n, "halo") {
			t.Fatal(p, n)
		}
		p, n = viewTags(imageRequest{view: i, Prompt: "short silver hair, gold halo, hooded coat, hood up, red zipper pulls, waist and legs"})
		if strings.Contains(p, "hood down") || strings.Contains(p, "waist and legs") || strings.Contains(n, "halo") || strings.Contains(n, "silver hair") || strings.Contains(n, "short hair") {
			t.Fatal(p, n)
		}
	}
}

func TestFrontAdapterWorkflow(t *testing.T) {
	dir := t.TempDir()
	cfg := imageConfig{portable: true, Root: filepath.Join(dir, "comfyui"), Output: filepath.Join(dir, "output")}
	fixtureFile(t, cfg.Root, "extra_model_paths.yaml", "wai_sdxl:\n    base_path: 'E:/Strata/Modles'\n    checkpoints: 'WAI-illustrious-SDXL-v17'\r\n")
	fixtureFile(t, filepath.Join(cfg.Root, "comfy"), "cli_args.py", "--models-directory --disable-all-custom-nodes --whitelist-custom-nodes")
	archive := func(name string) []byte {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(entry, "# inert test fixture")
		if w.Close() != nil {
			t.Fatal("zip")
		}
		return buf.Bytes()
	}
	if extractAdapter(archive("../evil.py"), t.TempDir()) {
		t.Fatal("zip escape")
	}
	raw := archive("__init__.py")
	fixtureFile(t, filepath.Join(dir, "trusted"), adapterFolder+".zip", string(raw))
	t.Setenv(adapterPin, "")
	if d, _ := stageAdapter(cfg); d != "" || slices.Contains(comfyArgs(cfg), "--whitelist-custom-nodes") {
		t.Fatal("unguarded plugin")
	}
	t.Setenv(adapterPin, strings.Repeat("a", 64))
	if _, why := stageAdapter(cfg); !strings.Contains(why, adapterWeight) {
		t.Fatal(why)
	}
	fixtureFile(t, filepath.Join(dir, "models", "ipadapter"), adapterWeight, "test")
	fixtureFile(t, filepath.Join(dir, "models", "clip_vision"), visionWeight, "test")
	if d, why := stageAdapter(cfg); d != "" || !strings.Contains(why, "SHA256") {
		t.Fatal("wrong pin accepted", why)
	}
	t.Setenv(adapterPin, fmt.Sprintf("%x", sha256.Sum256(raw)))
	base, why := stageAdapter(cfg)
	if base == "" {
		t.Fatal(why)
	}
	defer os.RemoveAll(base)
	cfg.ipBase = base
	args := strings.Join(comfyArgs(cfg), " ")
	for _, flag := range []string{"--offline", "--disable-all-custom-nodes", "--whitelist-custom-nodes " + adapterFolder + " --models-directory", "--base-directory " + base} {
		if !strings.Contains(args, flag) {
			t.Fatal(args)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/prompt" {
			var payload struct{ Prompt map[string]imageNode }
			if r.Method != "POST" || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload.Prompt["9"].Inputs["ipadapter_file"] != adapterWeight || payload.Prompt["10"].Inputs["clip_name"] != visionWeight ||
				fmt.Sprint(payload.Prompt["11"].Inputs["clip_vision"]) != "[10 0]" || fmt.Sprint(payload.Prompt["11"].Inputs["ipadapter"]) != "[9 0]" ||
				fmt.Sprint(payload.Prompt["5"].Inputs["model"]) != "[11 0]" {
				t.Error("sampler bypassed visual inputs")
			}
			fmt.Fprint(w, `{"prompt_id":"ip-test"}`)
			return
		}
		if r.Header.Get("Authorization") != "" || r.Method != "GET" || !strings.HasPrefix(r.URL.Path, "/object_info/") {
			t.Error("unexpected request")
		}
		node := strings.TrimPrefix(r.URL.Path, "/object_info/")
		fmt.Fprintf(w, `{%q:{"input":{"required":{"ipadapter_file":[[%q]],"clip_name":[[%q]]}}}}`, node, adapterWeight, visionWeight)
	}))
	defer server.Close()
	comp := newComfyClient(server.Listener.Addr().(*net.TCPAddr).Port)
	var tpl imageTemplate
	if json.Unmarshal(waiTemplate, &tpl) != nil {
		t.Fatal("template")
	}
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 64, 96)))
	for _, view := range []int{2, 3} {
		graph := applyImageFields(tpl, imageJob{Seed: 23})
		req, _, ok := toolInput([]byte(`{"prompt":"black coat","mode":"three_view","front_guidance":true,"front_profile":"style","front_side_weight":0.5,"front_back_weight":0.4,"front_start":0.1,"front_end":0.85}`))
		if !ok {
			t.Fatal("custom guidance rejected")
		}
		front := frontInput{png: squareFront(buf.Bytes()), view: view, tuning: req.guidance}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if !strings.Contains(applyFrontAdapter(ctx, comp, base, front, graph), "降级") || len(graph) != len(tpl.Workflow) {
			t.Fatal("cancellation changed graph")
		}
		why := applyFrontAdapter(t.Context(), comp, base, front, graph)
		params := graph["11"].Inputs
		if params["weight_type"] != "style transfer" || params["weight"] != map[int]float64{2: 0.5, 3: 0.4}[view] || params["start_at"] != 0.1 || params["end_at"] != 0.85 || !strings.HasPrefix(why, frontApplied) || !strings.Contains(why, "0.1–0.85") {
			t.Fatal(why, params)
		}
		if len(graph) != len(tpl.Workflow)+4 || graph["11"].ClassType != "IPAdapterAdvanced" || fmt.Sprint(graph["5"].Inputs["model"]) != "[11 0]" || fmt.Sprint(graph["11"].Inputs["image"]) != "[8 0]" || graph["5"].Inputs["seed"] != int64(23) {
			t.Fatal(why, graph)
		}
		name := graph["8"].Inputs["image"].(string)
		data, err := os.ReadFile(filepath.Join(base, "input", name))
		if err != nil || !bytes.Equal(data, front.png) || !imageJobID.MatchString(strings.TrimSuffix(name, ".png")) {
			t.Fatal("front binding")
		}
		if _, err := comp.queue(t.Context(), graph, "mock"); err != nil {
			t.Fatal(err)
		}
	}
	cfg.ipBase = ""
	var staged string
	s := imageSupervisor{ctx: t.Context(), spawn: func(c imageConfig) (func(), error) {
		staged = c.ipBase
		return nil, fmt.Errorf("mock startup failure")
	}}
	job := imageJob{Workflow: waiID, ID: "test-front-input"}
	frontInputs.Store(job.ID, frontInput{png: buf.Bytes(), view: 2, tuning: defaultFrontTuning()})
	defer frontInputs.Delete(job.ID)
	if err := s.runComfySlot(cfg, comp, nil, &job, func() bool { return true }, nil); err == nil || staged == "" {
		t.Fatal("missing startup failure")
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatal("failed launch left adapter files")
	}
	fixtureFile(t, cfg.Root, "extra_model_paths.yaml", "custom_nodes: unsafe")
	if d, _ := stageAdapter(cfg); d != "" {
		t.Fatal("untrusted custom path")
	}
}

func TestProfileGuards(t *testing.T) {
	for _, raw := range []string{
		`{"prompt":"x","front_profile":"style"}`,
		`{"prompt":"x","mode":"three_view","front_profile":""}`,
		`{"prompt":"x","mode":"three_view","front_profile":"other"}`,
		`{"prompt":"x","mode":"three_view","front_profile":"style","front_guidance":false}`,
	} {
		if _, _, ok := toolInput([]byte(raw)); ok {
			t.Fatal(raw)
		}
	}
}
