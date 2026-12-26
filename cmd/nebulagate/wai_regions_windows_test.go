package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWAIRegionsValidationAndIsolation(t *testing.T) {
	// Default without regions stays completely unchanged.
	plainReq, _, ok := toolInput([]byte(`{"prompt":"2girls, sunset beach"}`))
	if !ok || len(plainReq.regions) != 0 {
		t.Fatalf("unexpected regions on plain request: %+v", plainReq.regions)
	}
	cfg := portableConfig()
	cfg.advanced = presetValues(true, "长篇创作")
	cfg.advanced["positive"] = "masterpiece, best quality"
	plainReq.waiTool = true
	plainJob, err := validateImageRequest(cfg, plainReq)
	if err != nil || len(plainJob.Regions) != 0 {
		t.Fatalf("plain job altered: %+v, %v", plainJob, err)
	}
	tpl, err := cfg.template(waiID)
	if err != nil {
		t.Fatal(err)
	}
	plainGraph := applyImageFields(tpl, plainJob)
	if len(plainGraph) != len(tpl.Workflow) || !linksToNodeZero(plainGraph["5"].Inputs["positive"], "2") {
		t.Fatalf("default no-region graph changed: %+v", plainGraph)
	}

	// Reject invalid region shapes, counts, areas, tags, NOT, strengths and three_view.
	invalids := []string{
		`{"prompt":"beach","regions":null}`,
		`{"prompt":"beach","regions":[]}`,
		`{"prompt":"beach","regions":[null]}`,
		`{"prompt":"beach","regions":[{"area":"left"}]}`,
		`{"prompt":"beach","regions":[{"tags":"1girl"}]}`,
		`{"prompt":"beach","regions":[{"area":"middle","tags":"1girl"}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"1girl"},{"area":"left","tags":"1boy"}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"1girl"},{"area":"center","tags":"1boy"},{"area":"right","tags":"cat"},{"area":"top","tags":"bird"}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"   "}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"1girl, (unclosed"}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"1girl, NOT hat"}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"` + strings.Repeat("a", 321) + `"}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"a1,a2,a3,a4,a5,a6,a7,a8,a9,a10,a11,a12,a13,a14,a15,a16,a17,a18,a19,a20,a21,a22,a23,a24,a25"}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"1girl","strength":0.2}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"1girl","strength":1.3}]}`,
		`{"prompt":"beach","regions":[{"area":"left","tags":"1girl","extra":1}]}`,
		`{"prompt":"1girl, black hair","mode":"three_view","regions":[{"area":"left","tags":"red coat"}]}`,
		`{"prompt":"1girl, black hair","requirements":"画角色正侧背三视图","regions":[{"area":"left","tags":"red coat"}]}`,
	}
	for _, raw := range invalids {
		if _, _, ok := toolInput([]byte(raw)); ok {
			t.Errorf("accepted invalid regions payload: %s", raw)
		}
	}

	// Global vs regional isolation + negative reconciliation + ComfyUI native graph wiring.
	validCall := `{
		"prompt": "2girls, sunset beach, blonde hair, red dress, blue hair, white sundress",
		"scene": "ocean horizon, warm dusk lighting",
		"style_tags": "soft shading",
		"negative": "blurry, red dress, bad hands",
		"style": "soft_muted",
		"width": 1216,
		"height": 832,
		"seed": 42,
		"regions": [
			{"area": "left", "tags": "1girl, blonde hair, red dress"},
			{"area": "center", "tags": "wooden signpost", "strength": 0.65},
			{"area": "right", "tags": "1girl, blue hair, white sundress"}
		]
	}`
	req, _, ok := toolInput([]byte(validCall))
	if !ok || len(req.regions) != 3 {
		t.Fatalf("valid regional toolInput failed: ok=%v regions=%+v", ok, req.regions)
	}
	for _, leaked := range []string{"blonde hair", "red dress", "blue hair", "white sundress"} {
		if strings.Contains(req.Prompt, leaked) {
			t.Fatalf("regional tag %q leaked into isolated global prompt %q", leaked, req.Prompt)
		}
	}
	if !strings.Contains(req.Prompt, "2girls") || !strings.Contains(req.Prompt, "sunset beach") || !strings.Contains(req.Prompt, "ocean horizon") {
		t.Fatalf("global context lost from prompt: %q", req.Prompt)
	}
	if strings.Contains(req.Negative, "red dress") || !strings.Contains(req.Negative, "bad hands") {
		t.Fatalf("negative should drop regionally requested positive tag only: %q", req.Negative)
	}

	// Multi-region reference trait extraction: allow global style (when waiStyle unset), block global subject broadcast.
	refProbe := req
	refProbe.waiStyle = ""
	applyScopedTraits(&refProbe, []string{"green hair", "fine lineart"}, "both")
	if strings.Contains(refProbe.Prompt, "green hair") || !strings.Contains(refProbe.Prompt, "fine lineart") {
		t.Fatalf("multi-region reference broadcast subject color globally: %q", refProbe.Prompt)
	}

	req.waiTool = true
	job, err := validateImageRequest(cfg, req)
	if err != nil || len(job.Regions) != 3 {
		t.Fatalf("validateImageRequest with regions failed: %v, %+v", err, job.Regions)
	}
	if strings.Contains(job.Regions[0].Prompt, "blue hair") || strings.Contains(job.Regions[2].Prompt, "red dress") {
		t.Fatalf("cross-region bleed in prepared prompts: %+v", job.Regions)
	}
	for i, r := range job.Regions {
		if !strings.Contains(r.Prompt, "masterpiece") || !strings.Contains(r.Prompt, "soft shading") || !strings.Contains(r.Prompt, "muted colors") {
			t.Fatalf("region %d missing shared preset/style foundation: %q", i, r.Prompt)
		}
	}
	pub := publicJob(job)
	for _, r := range pub.Regions {
		if r.Prompt != "" {
			t.Fatalf("publicJob leaked internal preset prompt in region: %+v", r)
		}
	}

	graph := applyImageFields(tpl, job)
	if want := len(tpl.Workflow) + 3*len(job.Regions); len(graph) != want {
		t.Fatalf("graph node count = %d, want %d", len(graph), want)
	}
	// Verify 3-column layout boxes (left 0..0.38, center 0.31..0.69, right 0.62..1.00) and final Combine wiring.
	if !linksToNodeZero(graph["5"].Inputs["positive"], "28") {
		t.Fatalf("KSampler positive = %+v, want [28 0]", graph["5"].Inputs["positive"])
	}
	wantAreas := []struct {
		enc, area, comb        string
		x, y, w, h, strength   float64
		mustContain, mustAvoid string
	}{
		{"20", "21", "22", 0.00, 0.00, 0.38, 1.00, 0.8, "red dress", "blue hair"},
		{"23", "24", "25", 0.31, 0.00, 0.38, 1.00, 0.65, "wooden signpost", "red dress"},
		{"26", "27", "28", 0.62, 0.00, 0.38, 1.00, 0.8, "blue hair", "red dress"},
	}
	for _, w := range wantAreas {
		enc, area, comb := graph[w.enc], graph[w.area], graph[w.comb]
		if !linksToNodeZero(enc.Inputs["clip"], "clipLast") {
			t.Fatalf("region %s bypassed CLIPSetLastLayer", w.enc)
		}
		if enc.ClassType != "CLIPTextEncode" || area.ClassType != "ConditioningSetAreaPercentage" || comb.ClassType != "ConditioningCombine" {
			t.Fatalf("unexpected node classes: %s / %s / %s", enc.ClassType, area.ClassType, comb.ClassType)
		}
		text, _ := enc.Inputs["text"].(string)
		if !strings.Contains(text, w.mustContain) || strings.Contains(text, w.mustAvoid) {
			t.Fatalf("node %s text = %q", w.enc, text)
		}
		if area.Inputs["x"] != w.x || area.Inputs["y"] != w.y || area.Inputs["width"] != w.w || area.Inputs["height"] != w.h || area.Inputs["strength"] != w.strength {
			t.Fatalf("node %s inputs = %+v", w.area, area.Inputs)
		}
		if _, ok := comb.Inputs["conditioning_1"]; !ok {
			t.Fatalf("node %s missing conditioning_1", w.comb)
		}
		if !linksToNodeZero(comb.Inputs["conditioning_2"], w.area) {
			t.Fatalf("node %s conditioning_2 = %+v, want [%s 0]", w.comb, comb.Inputs["conditioning_2"], w.area)
		}
	}
}

func TestLocalComfyUIConditioningNodeContract(t *testing.T) {
	nodesPath := filepath.Join(portableConfig().Root, "nodes.py")
	raw, err := os.ReadFile(nodesPath)
	if err != nil {
		t.Skip("local ComfyUI nodes.py absent")
	}
	src := string(raw)
	for _, token := range []string{
		"class ConditioningCombine:",
		`"conditioning_1": ("CONDITIONING"`,
		`"conditioning_2": ("CONDITIONING"`,
		"class ConditioningSetAreaPercentage:",
		`"conditioning": ("CONDITIONING"`,
		`"width": ("FLOAT"`,
		`"height": ("FLOAT"`,
		`"x": ("FLOAT"`,
		`"y": ("FLOAT"`,
		`"strength": ("FLOAT"`,
	} {
		if !strings.Contains(src, token) {
			t.Fatalf("local ComfyUI nodes.py missing expected contract %q", token)
		}
	}
}

func TestWAIRegionsReviewAndTargetedRedraw(t *testing.T) {
	dir := t.TempDir()
	b := backend{script: filepath.Join(dir, "launcher.py")}
	state := b.stateDir()
	fixtureFile(t, state, "cache-auto.json", "false")
	fixtureFile(t, dir, "main.py", "")
	fixtureFile(t, dir, "wai-v17.json", string(waiTemplate))

	var draws, reviews atomic.Int32
	var bound [2]atomic.Value
	var firstImg, secondImg bytes.Buffer
	img1 := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img1.Set(0, 0, color.RGBA{R: 10, A: 255})
	png.Encode(&firstImg, img1)
	img2 := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img2.Set(0, 0, color.RGBA{R: 200, A: 255})
	png.Encode(&secondImg, img2)

	var comfySrv *httptest.Server
	s := imageSupervisor{
		app:            &application{backend: b},
		ctx:            context.Background(),
		gameBusy:       func() bool { return false },
		stopModel:      func(imageSnapshot) (bool, error) { return false, nil },
		snapshotActive: func() imageSnapshot { return imageSnapshot{} },
		spawn:          func(imageConfig) (func(), error) { return func() {}, nil },
	}
	comfySrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/system_stats":
			fmt.Fprint(w, `{}`)
		case "/free":
			fmt.Fprint(w, `{}`)
		case "/prompt":
			n := draws.Add(1)
			body, _ := io.ReadAll(r.Body)
			var payload struct {
				ID     string               `json:"client_id"`
				Prompt map[string]imageNode `json:"prompt"`
			}
			if json.Unmarshal(body, &payload) != nil {
				t.Errorf("bad prompt JSON")
				return
			}
			if value, ok := referenceInputs.Load(payload.ID); !ok || value.(referenceInput).tuning.scope != "style" || len(value.(referenceInput).png) == 0 {
				t.Errorf("draw %d lost scoped reference", n)
			} else if n <= 2 {
				bound[n-1].Store(payload.ID)
			}
			if payload.Prompt["21"].ClassType != "ConditioningSetAreaPercentage" || payload.Prompt["24"].ClassType != "ConditioningSetAreaPercentage" {
				t.Errorf("draw %d lost regional nodes: %+v", n, payload.Prompt)
			}
			leftText, _ := payload.Prompt["20"].Inputs["text"].(string)
			rightText, _ := payload.Prompt["23"].Inputs["text"].(string)
			globalText, _ := payload.Prompt["2"].Inputs["text"].(string)
			if n == 2 {
				if !strings.Contains(leftText, "(red dress:1.2)") || strings.Contains(rightText, "red dress") || strings.Contains(globalText, "red dress") {
					t.Errorf("redraw did not isolate regional focus: global=%q left=%q right=%q", globalText, leftText, rightText)
				}
				if !strings.Contains(globalText, "(sunset beach:1.2)") {
					t.Errorf("redraw did not emphasize global tag: %q", globalText)
				}
			}
			fmt.Fprint(w, `{"prompt_id":"p"}`)
		case "/history/p":
			name := "first.png"
			if draws.Load() >= 2 {
				name = "second.png"
			}
			fmt.Fprintf(w, `{"p":{"status":{"status_str":"success"},"outputs":{"7":{"images":[{"filename":%q,"subfolder":"","type":"output"}]}}}}`, name)
		case "/view":
			if r.URL.Query().Get("filename") == "second.png" {
				w.Header().Set("Content-Type", "image/png")
				w.Write(secondImg.Bytes())
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(firstImg.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer comfySrv.Close()
	comfyPort := comfySrv.Listener.Addr().(*net.TCPAddr).Port
	s.comfyAt = func(int) *comfyClient { return newComfyClient(comfyPort) }

	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	cfg := imageConfig{Schema: 1, Root: dir, Python: filepath.Join(dir, "main.py"), Output: filepath.Join(dir, "out"), Workflows: dir, Port: freePort, ReadyTimeout: 2, JobTimeout: 5}
	rawCfg, _ := json.Marshal(cfg)
	fixtureFile(t, state, "image.json", string(rawCfg))

	backendKey := strings.Repeat("k", 43)
	visionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("Extract reference traits")) {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"tags\":[\"black hair\"]}"}}]}`)
			return
		}
		if !bytes.Contains(body, []byte("regional_tags")) || !bytes.Contains(body, []byte("left: 1girl, blonde hair, red dress")) {
			t.Errorf("vision review missing regional_tags criteria: %s", body)
		}
		callNum := reviews.Add(1)
		reply := `{"verdict":"mismatch","score":60,"reason":"left dress color weak","focus":["red dress","sunset beach","invented tag"]}`
		if callNum >= 2 {
			reply = `{"verdict":"pass","score":100,"reason":"both characters and colors match","focus":[]}`
		}
		if bytes.Contains(body, []byte("Independent whole-frame inventory")) {
			reply = `{"counts":[],"color":{"verdict":"match","evidence":"left blonde red dress; right blue hair white dress"}}`
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"content":%q}}]}`, reply)
	}))
	defer visionSrv.Close()

	runID := "0123456789abcdef0123456789abcdef"
	fixtureFile(t, state, "active.json", `{"run":"`+runID+`"}`)
	runDir := filepath.Join(state, runID)
	fixtureFile(t, state, "control.lock", "0")
	fixtureFile(t, state, "api.key", backendKey)
	fixtureFile(t, runDir, "status.json", fmt.Sprintf(`{"phase":"ready","model":%q,"vision":true,"port":%d}`,
		miaomiaoTextModel, visionSrv.Listener.Addr().(*net.TCPAddr).Port))
	lock, err := tryStateLock(filepath.Join(runDir, "live.lock"), true)
	if err != nil || lock == nil {
		t.Fatalf("live.lock: %v", err)
	}
	defer lock.Close()

	g := &nativeGateway{
		backend:   b,
		worker:    &s,
		transport: &http.Transport{},
	}
	defer g.transport.CloseIdleConnections()

	stopLoop := make(chan struct{})
	doneLoop := make(chan struct{})
	go func() {
		defer close(doneLoop)
		for {
			select {
			case <-stopLoop:
				return
			default:
				s.schedule()
			}
		}
	}()
	defer func() { close(stopLoop); <-doneLoop }()

	args := `{"requirements":"夕阳海边，左边金发红裙女孩，右边蓝发白裙女孩","prompt":"2girls, sunset beach","review":true,"width":64,"height":64,"seed":7,"regions":[{"area":"left","tags":"1girl, blonde hair, red dress"},{"area":"right","tags":"1girl, blue hair, white dress"}]}`
	args = strings.Replace(args, `"review":true`, fmt.Sprintf(`"review":true,"reference_id":%q,"reference_scope":"both","reference_guidance":true`, g.refs.put(firstImg.Bytes())), 1)
	out := g.generate(context.Background(), []byte(args))
	if out.problem != "" {
		t.Fatalf("generate failed: %s", out.problem)
	}
	if draws.Load() != 2 || reviews.Load() != 3 || !strings.Contains(out.review, "重画后视觉模型判断符合") {
		t.Fatalf("unexpected draws=%d reviews=%d review=%q", draws.Load(), reviews.Load(), out.review)
	}
	if bound[0].Load() == bound[1].Load() || bound[1].Load() != out.id {
		t.Fatal("wrong redraw binding")
	}
	for i := range bound {
		if _, ok := referenceInputs.Load(bound[i].Load()); ok {
			t.Fatal("retained reference binding")
		}
	}
	decoded, err := png.Decode(bytes.NewReader(out.png))
	if err != nil {
		t.Fatal(err)
	}
	r, _, _, _ := decoded.At(0, 0).RGBA()
	if r>>8 != 200 {
		t.Fatalf("expected replaced redraw PNG (R=200), got R=%d", r>>8)
	}
}
