package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReferenceGuidanceInputValidation(t *testing.T) {
	refID := "0123456789abcdef0123456789abcdef"

	// Default omitted or false keeps referenceGuidance off while preserving implicit single mode.
	_, optDefault, ok := toolInput([]byte(`{"prompt":"1girl, forest","reference_id":"` + refID + `","reference_scope":"subject"}`))
	if !ok || optDefault.mode != "single" || optDefault.referenceGuidance {
		t.Fatalf("unexpected default option: ok=%v opt=%+v", ok, optDefault)
	}

	// Explicit opt-in with omitted mode + reference_scope auto-selects single mode (compatible with Codex fix).
	_, optImplicit, ok := toolInput([]byte(`{"prompt":"1girl, forest","reference_id":"` + refID + `","reference_scope":"both","reference_guidance":true}`))
	if !ok || optImplicit.mode != "single" || !optImplicit.referenceGuidance || optImplicit.scope != "both" {
		t.Fatalf("implicit single opt-in failed: ok=%v opt=%+v", ok, optImplicit)
	}

	// Invalid combinations, paths, URLs, three_view conflict, missing scope/id.
	for _, tc := range [][2]string{
		{`"reference_guidance":true`, "reference_guidance"},
		{`"reference_id":"` + refID + `","reference_guidance":true`, "reference_id"},
		{`"mode":"three_view","reference_id":"` + refID + `","reference_guidance":true`, "reference_guidance requires single"},
		{`"requirements":"角色三视图","reference_id":"` + refID + `","reference_guidance":true`, "reference_guidance requires single"},
		{`"reference_id":"C:/secret/ref.png","reference_scope":"subject","reference_guidance":true`, "reference_id"},
		{`"reference_id":"https://example.com/a.png","reference_scope":"style","reference_guidance":true`, "reference_id"},
		{`"reference_id":"` + refID + `","reference_scope":"style","reference_guidance":"true"`, "reference_guidance"},
	} {
		_, opt, ok := toolInput([]byte(`{"prompt":"1girl",` + tc[0] + `}`))
		if ok || !strings.Contains(opt.invalid, tc[1]) {
			t.Errorf("case %s expected error containing %q, got ok=%v invalid=%q", tc[0], tc[1], ok, opt.invalid)
		}
	}
}

func TestReferenceSanitizeAndScopeTuning(t *testing.T) {
	// Non-square JPEG should decode, strip non-pixel data, and square-pad onto white PNG.
	src := image.NewRGBA(image.Rect(0, 0, 60, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 60; x++ {
			src.SetRGBA(x, y, color.RGBA{R: 30, G: 90, B: 180, A: 255})
		}
	}
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, src, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	clean, why := sanitizeReferencePNG(jpgBuf.Bytes())
	if why != "" || len(clean) == 0 {
		t.Fatalf("sanitize jpeg failed: %s", why)
	}
	decoded, err := png.Decode(bytes.NewReader(clean))
	if err != nil || decoded.Bounds() != image.Rect(0, 0, 100, 100) {
		t.Fatalf("expected 100x100 square png, got err=%v bounds=%v", err, decoded.Bounds())
	}
	// Left padded margin should be white.
	r, g, b, _ := decoded.At(5, 50).RGBA()
	if r>>8 != 255 || g>>8 != 255 || b>>8 != 255 {
		t.Fatalf("expected white pad, got %d %d %d", r>>8, g>>8, b>>8)
	}

	// WebP header without external decoder degrades cleanly instead of failing.
	webpHeader := append([]byte("RIFF\x24\x00\x00\x00WEBP"), make([]byte, 32)...)
	if out, why := sanitizeReferencePNG(webpHeader); out != nil || !strings.Contains(why, "降级为文本") {
		t.Fatalf("expected explicit webp fallback, got %v %q", out, why)
	}

	// Scope differentiation & user-edit priority attenuation.
	plainReq := imageRequest{Prompt: "1girl, standing in park"}
	tStyle, noteStyle, okStyle := selectReferenceTuning(plainReq, "style", "")
	tSubj, noteSubj, okSubj := selectReferenceTuning(plainReq, "subject", "")
	tBoth, noteBoth, okBoth := selectReferenceTuning(plainReq, "both", "")
	if !okStyle || !okSubj || !okBoth || noteStyle != "" || noteSubj != "" || noteBoth != "" {
		t.Fatal("plain tuning failed")
	}
	if tStyle.weightType != "style transfer" || tSubj.weightType != "ease out" || tBoth.weightType != "linear" {
		t.Fatalf("unexpected weight types: style=%s subject=%s both=%s", tStyle.weightType, tSubj.weightType, tBoth.weightType)
	}

	// Explicit user appearance/color edits lower subject & both weights and tighten end_at.
	editedReq := imageRequest{Prompt: "1girl, blonde hair, red jacket", Negative: "blue hair"}
	tSubjEdit, noteEdit, okEdit := selectReferenceTuning(editedReq, "subject", "把头发改成金色，换穿红夹克")
	if !okEdit || tSubjEdit.weight >= tSubj.weight || tSubjEdit.end >= tSubj.end || !strings.Contains(noteEdit, "优先用户") {
		t.Fatalf("expected attenuated tuning on user edit: %+v note=%q", tSubjEdit, noteEdit)
	}

	// Multi-region interaction: subject degrades to text; both narrows to style transfer; style stays enabled.
	multiReq := imageRequest{
		Prompt:  "2girls, classroom",
		regions: []imageRegion{{Area: "left", Tags: "1girl, blonde hair"}, {Area: "right", Tags: "1girl, black hair"}},
	}
	if _, why, ok := selectReferenceTuning(multiReq, "subject", ""); ok || !strings.Contains(why, "降级为文本") {
		t.Fatalf("expected multi-region subject degradation, got ok=%v why=%q", ok, why)
	}
	tMultiBoth, noteMultiBoth, okMultiBoth := selectReferenceTuning(multiReq, "both", "")
	if !okMultiBoth || tMultiBoth.weightType != "style transfer" || !strings.Contains(noteMultiBoth, "多区域") {
		t.Fatalf("expected multi-region both->style transfer, got ok=%v tuning=%+v note=%q", okMultiBoth, tMultiBoth, noteMultiBoth)
	}
}

func TestReferenceAdapterWithRegionsNoConflict(t *testing.T) {
	dir := t.TempDir()
	var tpl imageTemplate
	if err := json.Unmarshal(waiTemplate, &tpl); err != nil {
		t.Fatal(err)
	}
	job := imageJob{
		Seed:     42,
		Prompt:   "1girl, sunset street",
		Negative: "lowres",
		Width:    832,
		Height:   1216,
		Regions: []imageRegion{
			{Area: "left", Tags: "1girl, silver hair", Prompt: "1girl, silver hair", Strength: 0.8},
		},
	}
	graph := applyImageFields(tpl, job)
	// Confirm regional nodes exist before applying reference adapter.
	if graph["20"].ClassType != "CLIPTextEncode" || graph["21"].ClassType != "ConditioningSetAreaPercentage" {
		t.Fatalf("missing regional nodes: %+v", graph)
	}
	posLink := fmt.Sprint(graph["5"].Inputs["positive"])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := strings.TrimPrefix(r.URL.Path, "/object_info/")
		fmt.Fprintf(w, `{%q:{"input":{"required":{"ipadapter_file":[[%q]],"clip_name":[[%q]],"weight_type":[["linear","ease out","style transfer"]]}}}}`, node, adapterWeight, visionWeight)
	}))
	defer server.Close()
	comp := newComfyClient(server.Listener.Addr().(*net.TCPAddr).Port)

	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	_ = png.Encode(&pngBuf, img)
	ref := referenceInput{
		png: pngBuf.Bytes(),
		tuning: referenceTuning{
			scope:      "subject",
			weightType: "ease out",
			weight:     0.38,
			start:      0.0,
			end:        0.60,
		},
		note: "优先用户显式外观/服装改动已收紧参考权重",
	}

	status := applyReferenceAdapter(t.Context(), comp, dir, ref, graph)
	if !strings.HasPrefix(status, referenceApplied) || !strings.Contains(status, "ease out") || !strings.Contains(status, "优先用户") {
		t.Fatalf("unexpected status: %s", status)
	}
	// Verify KSampler.positive still points to the regional ConditioningCombine node,
	// while KSampler.model points to IPAdapterAdvanced ("11") with zero node ID collision.
	if fmt.Sprint(graph["5"].Inputs["positive"]) != posLink {
		t.Fatalf("regional positive conditioning overwritten: got %v want %s", graph["5"].Inputs["positive"], posLink)
	}
	if fmt.Sprint(graph["5"].Inputs["model"]) != "[11 0]" || graph["11"].ClassType != "IPAdapterAdvanced" {
		t.Fatalf("expected IPAdapterAdvanced on node 11 wired to KSampler.model: %+v", graph["5"])
	}
	if graph["20"].ClassType != "CLIPTextEncode" || graph["21"].ClassType != "ConditioningSetAreaPercentage" {
		t.Fatalf("regional nodes corrupted: %+v", graph)
	}
	stagedName, _ := graph["8"].Inputs["image"].(string)
	if !imageJobID.MatchString(strings.TrimSuffix(stagedName, ".png")) {
		t.Fatalf("unexpected staged filename: %q", stagedName)
	}
	if _, err := os.Stat(filepath.Join(dir, "input", stagedName)); err != nil {
		t.Fatalf("expected staged input png: %v", err)
	}
}

func TestReferenceRejectMissingProfile(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"IPAdapterAdvanced":{"input":{"required":{"weight_type":[["linear"]]}}}}`)
	}))
	defer server.Close()
	var tpl imageTemplate
	if err := json.Unmarshal(waiTemplate, &tpl); err != nil {
		t.Fatal(err)
	}
	graph := applyImageFields(tpl, imageJob{Prompt: "forest", Width: 64, Height: 64})
	tune, _, _ := selectReferenceTuning(imageRequest{}, "style", "")
	status := applyReferenceAdapter(t.Context(), newComfyClient(server.Listener.Addr().(*net.TCPAddr).Port), dir, referenceInput{png: []byte("not staged"), tuning: tune}, graph)
	if !strings.Contains(status, "未就绪 IPAdapterAdvanced") || len(graph) != len(tpl.Workflow) {
		t.Fatal(status)
	}
	if entries, _ := os.ReadDir(dir); len(entries) > 0 {
		t.Fatal("reference staged before node verification")
	}
}

func TestReferenceGuidanceEndToEndCleanupAndFallback(t *testing.T) {
	stateRoot := t.TempDir()
	b := backend{script: filepath.Join(stateRoot, "launcher.py")}
	stateDir := b.stateDir()
	fixtureFile(t, stateDir, "cache-auto.json", "false")
	baseDir := t.TempDir()
	comfyRoot := filepath.Join(baseDir, "ComfyUI")
	outDir := filepath.Join(baseDir, "gallery")
	if err := os.MkdirAll(outDir, 0700); err != nil {
		t.Fatal(err)
	}
	ckptName := "waiIllustriousSDXL_v170.safetensors"
	fixtureFile(t, comfyRoot, "main.py", "# mock")
	fixtureFile(t, comfyRoot, "extra_model_paths.yaml", "wai_sdxl:\n    base_path: 'E:/Strata/Modles'\n    checkpoints: 'WAI-illustrious-SDXL-v17'\r\n")
	fixtureFile(t, filepath.Join(comfyRoot, "comfy"), "cli_args.py", "--models-directory --disable-all-custom-nodes --whitelist-custom-nodes")
	fixtureFile(t, filepath.Join(baseDir, "models", "ipadapter"), adapterWeight, "ip")
	fixtureFile(t, filepath.Join(baseDir, "models", "clip_vision"), visionWeight, "clip")

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	zf, _ := zw.Create("__init__.py")
	fmt.Fprintln(zf, "# trusted adapter fixture")
	_ = zw.Close()
	zipBytes := zipBuf.Bytes()
	fixtureFile(t, filepath.Join(baseDir, "trusted"), adapterFolder+".zip", string(zipBytes))
	pin := fmt.Sprintf("%x", sha256.Sum256(zipBytes))
	t.Setenv(adapterPin, pin)

	pythonExe := filepath.Join(baseDir, "python.exe")
	fixtureFile(t, baseDir, "python.exe", "py")
	fixtureFile(t, baseDir, waiID+".json", string(waiTemplate))

	// Configure image.json for gateway job queuing (non-portable fallback path tested first, then portable slot tested directly).
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	nonPortableCfg := imageConfig{
		Schema:       1,
		Root:         comfyRoot,
		Python:       pythonExe,
		Output:       outDir,
		Workflows:    baseDir,
		Port:         freePort,
		ReadyTimeout: 2,
		JobTimeout:   5,
	}
	rawCfg, _ := json.Marshal(nonPortableCfg)
	fixtureFile(t, stateDir, "image.json", string(rawCfg))
	fixtureFile(t, stateDir, "choices.json", `{"wai":false,"portable":false,"mode":"auto"}`)

	var outImgBuf bytes.Buffer
	outImg := image.NewRGBA(image.Rect(0, 0, 8, 8))
	outImg.Set(0, 0, color.RGBA{G: 220, A: 255})
	_ = png.Encode(&outImgBuf, outImg)

	var adapterCalls atomic.Int32
	var promptCalls atomic.Int32
	var failWithAdapter atomic.Bool

	comfySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/system_stats" || r.URL.Path == "/free":
			fmt.Fprint(w, `{}`)
		case strings.HasPrefix(r.URL.Path, "/object_info/"):
			node := strings.TrimPrefix(r.URL.Path, "/object_info/")
			fmt.Fprintf(w, `{%q:{"input":{"required":{"ckpt_name":[[%q]],"ipadapter_file":[[%q]],"clip_name":[[%q]],"weight_type":[["linear","ease out","style transfer"]]}}}}`,
				node, ckptName, adapterWeight, visionWeight)
		case r.URL.Path == "/prompt":
			promptCalls.Add(1)
			body, _ := io.ReadAll(r.Body)
			var payload struct {
				Prompt map[string]imageNode `json:"prompt"`
			}
			_ = json.Unmarshal(body, &payload)
			if payload.Prompt["11"].ClassType == "IPAdapterAdvanced" {
				adapterCalls.Add(1)
				if failWithAdapter.Load() {
					http.Error(w, "simulated ipadapter failure", http.StatusInternalServerError)
					return
				}
			}
			fmt.Fprint(w, `{"prompt_id":"p1"}`)
		case r.URL.Path == "/history/p1":
			fmt.Fprint(w, `{"p1":{"status":{"status_str":"success"},"outputs":{"7":{"images":[{"filename":"out.png","subfolder":"","type":"output"}]}}}}`)
		case r.URL.Path == "/view":
			w.Header().Set("Content-Type", "image/png")
			w.Write(outImgBuf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer comfySrv.Close()
	comfyPort := comfySrv.Listener.Addr().(*net.TCPAddr).Port

	var stagedDirs []string
	newSupervisor := func() *imageSupervisor {
		return &imageSupervisor{
			app:            &application{backend: b},
			ctx:            context.Background(),
			gameBusy:       func() bool { return false },
			ramOK:          func() bool { return true },
			free:           func() int { return 12288 },
			stopModel:      func(imageSnapshot) (bool, error) { return false, nil },
			snapshotActive: func() imageSnapshot { return imageSnapshot{} },
			comfyAt:        func(int) *comfyClient { return newComfyClient(comfyPort) },
			spawn: func(c imageConfig) (func(), error) {
				if c.ipBase != "" {
					stagedDirs = append(stagedDirs, c.ipBase)
				}
				return func() {}, nil
			},
		}
	}
	s := newSupervisor()

	// 1. Verify managed slot execution with stageAdapter + applyReferenceAdapter + immediate temp dir cleanup.
	portableCfg := imageConfig{
		portable:     true,
		Root:         comfyRoot,
		Python:       pythonExe,
		Output:       outDir,
		Workflows:    baseDir,
		Port:         comfyPort,
		ReadyTimeout: 2,
		JobTimeout:   5,
	}
	var tpl imageTemplate
	if err := json.Unmarshal(waiTemplate, &tpl); err != nil {
		t.Fatal(err)
	}
	tpl.Workflow["1"].Inputs["ckpt_name"] = ckptName

	var refRawBuf bytes.Buffer
	refImg := image.NewRGBA(image.Rect(0, 0, 48, 64))
	refImg.Set(10, 10, color.RGBA{R: 250, G: 80, B: 90, A: 255})
	_ = png.Encode(&refRawBuf, refImg)
	cleanRef, sanitizeWhy := sanitizeReferencePNG(refRawBuf.Bytes())
	if sanitizeWhy != "" {
		t.Fatal(sanitizeWhy)
	}

	slotJob := imageJob{
		ID:       "abcdef0123456789abcdef0123456789",
		Schema:   1,
		Workflow: waiID,
		Portable: true,
		Prompt:   "1girl, blonde hair, park",
		Width:    832,
		Height:   1216,
		Seed:     77,
		Phase:    "running",
	}
	tuning, note, ok := selectReferenceTuning(imageRequest{Prompt: slotJob.Prompt}, "subject", "把头发改成金色")
	if !ok {
		t.Fatal("tuning should succeed")
	}
	referenceInputs.Store(slotJob.ID, referenceInput{png: cleanRef, tuning: tuning, note: note})
	defer referenceInputs.Delete(slotJob.ID)

	// Step A: Verify stageAdapter & temp ng-ip-* cleanup on runComfySlot startup failure.
	failSup := newSupervisor()
	var capturedIPBase string
	failSup.spawn = func(c imageConfig) (func(), error) {
		capturedIPBase = c.ipBase
		if c.ipBase == "" {
			t.Error("expected ipBase staged")
		}
		return nil, fmt.Errorf("simulated spawn error")
	}
	if err := failSup.runComfySlot(portableCfg, newComfyClient(comfyPort), applyImageFields(tpl, slotJob), &slotJob, func() bool { return false }, &imageSnapshot{}); err == nil {
		t.Fatal("expected spawn error")
	}
	if capturedIPBase == "" {
		t.Fatal("expected staged ipBase path")
	}
	if _, err := os.Stat(capturedIPBase); !os.IsNotExist(err) {
		t.Fatalf("staged temp dir %s was not cleaned up", capturedIPBase)
	}

	// Step B: Verify runPrompt applies reference adapter when free VRAM >= 10 GiB and ownedPID != 0,
	// and degrades gracefully to text when free VRAM < 10 GiB.
	tempIPDir, stageStatus := stageAdapter(portableCfg)
	if tempIPDir == "" {
		t.Fatalf("stageAdapter failed: %s", stageStatus)
	}
	defer os.RemoveAll(tempIPDir)
	runCfg := portableCfg
	runCfg.ipBase = tempIPDir

	lowVRAMSup := newSupervisor()
	lowVRAMSup.ownedPID = 1234
	lowVRAMSup.free = func() int { return 8192 } // < 10240 MiB
	lowGraph := applyImageFields(tpl, slotJob)
	lowJob := slotJob
	if err := lowVRAMSup.runPrompt(context.Background(), runCfg, newComfyClient(comfyPort), lowGraph, &lowJob, func() bool { return false }); err != nil {
		t.Fatalf("low vram fallback runPrompt failed: %v", err)
	}
	if !strings.Contains(lowJob.GuidanceStatus, "显存不足") || adapterCalls.Load() != 0 {
		t.Fatalf("expected low VRAM text fallback, got status=%q adapterCalls=%d", lowJob.GuidanceStatus, adapterCalls.Load())
	}

	okSup := newSupervisor()
	okSup.ownedPID = 1234
	okSup.free = func() int { return 12288 } // >= 10240 MiB
	okGraph := applyImageFields(tpl, slotJob)
	okJob := slotJob
	if err := okSup.runPrompt(context.Background(), runCfg, newComfyClient(comfyPort), okGraph, &okJob, func() bool { return false }); err != nil {
		t.Fatalf("guided runPrompt failed: %v", err)
	}
	if !strings.HasPrefix(okJob.GuidanceStatus, referenceApplied) || adapterCalls.Load() != 1 {
		t.Fatalf("expected reference adapter applied, got status=%q adapterCalls=%d", okJob.GuidanceStatus, adapterCalls.Load())
	}

	// Step C: Gateway generate() end-to-end check:
	// - Non-portable config degrades cleanly with explicit status in out.review
	// - Job JSON on disk never contains reference_id or raw PNG bytes
	// - referenceInputs entry is deleted after generate() returns
	g := &nativeGateway{
		backend:   b,
		worker:    s,
		transport: &http.Transport{},
	}
	defer g.transport.CloseIdleConnections()

	liveRefID := g.refs.put(refRawBuf.Bytes())
	if liveRefID == "" {
		t.Fatal("failed to store in-memory reference")
	}
	doneCh := make(chan generatedImage, 1)
	reqJSON := fmt.Sprintf(`{"prompt":"1girl, blonde hair, park","reference_id":%q,"reference_scope":"subject","reference_guidance":true,"review":false}`, liveRefID)
	go func() {
		doneCh <- g.generate(context.Background(), []byte(reqJSON))
	}()
	var genOut generatedImage
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case genOut = <-doneCh:
			goto finished
		case <-time.After(20 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("gateway generate timed out")
			}
			s.claimAndRun(s.scanImageActivity())
		}
	}
finished:
	if genOut.problem != "" {
		t.Fatalf("generate failed: %s", genOut.problem)
	}
	if !strings.Contains(genOut.review, "参考像素引导：降级为文本：需要受管 WAI") {
		t.Fatalf("expected explicit non-portable fallback note in review, got %q", genOut.review)
	}
	if _, stillPresent := referenceInputs.Load(genOut.id); stillPresent {
		t.Fatal("referenceInputs leaked job entry after generate returned")
	}
	diskJobBytes, err := os.ReadFile(imageJobPath(stateDir, genOut.id))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(diskJobBytes, []byte(liveRefID)) || slices.Contains(strings.Fields(string(diskJobBytes)), "reference_id") {
		t.Fatalf("job JSON persisted reference_id on disk: %s", diskJobBytes)
	}

	// Simulate a managed execution failure after adapter attachment. The
	// fallback is an ordinary queued job without pixels, not another opt-in.
	go func() { doneCh <- g.generate(t.Context(), []byte(reqJSON)) }()
	deadline = time.Now().Add(5 * time.Second)
	var failed imageJob
	for time.Now().Before(deadline) {
		jobs, _ := listImageJobs(stateDir)
		for _, j := range jobs {
			if j.Phase != "queued" {
				continue
			}
			current, e := readImageJob(stateDir, j.ID)
			if e != nil {
				t.Fatal(e)
			}
			_, bound := referenceInputs.Load(j.ID)
			if failed.ID == "" {
				if !bound {
					t.Fatal("initial reference missing")
				}
				failed = current
				current.Phase, current.GuidanceStatus = "failed", referenceApplied
				if e := writeImageJob(stateDir, current); e != nil {
					t.Fatal(e)
				}
			} else {
				if bound || current.ID == failed.ID || current.Seed != failed.Seed || current.Prompt != failed.Prompt {
					t.Fatal("bad fallback job")
				}
				s.claimAndRun(s.scanImageActivity())
			}
		}
		select {
		case out := <-doneCh:
			if _, bound := referenceInputs.Load(failed.ID); bound || out.problem != "" || !strings.Contains(out.review, "自动重试并降级为文本") {
				t.Fatal(out.problem, out.review)
			}
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatal("reference fallback timed out")
}
