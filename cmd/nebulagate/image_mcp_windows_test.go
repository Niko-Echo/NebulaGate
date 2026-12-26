package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestImageProtocol(t *testing.T) { testImageProtocol(t, nil) }

func testImageProtocol(t *testing.T, proxy func(int) http.Handler) {
	t.Setenv("NATIVE_QWEN_IMAGE_MODEL", "Qwen-alias")
	// Windows can briefly report a nonempty directory after an atomic
	// replacement. Retire the isolated fixture before TempDir removes its parent.
	dir, err := os.MkdirTemp(t.TempDir(), "protocol-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for attempt := 0; ; attempt++ {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if attempt >= 10 || !errors.Is(err, syscall.ERROR_DIR_NOT_EMPTY) {
				t.Errorf("remove protocol fixture: %v", err)
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
	})
	b := backend{script: filepath.Join(dir, "launcher.py")}
	state := b.stateDir()
	fixtureFile(t, state, "cache-auto.json", "false")
	fixtureFile(t, dir, "main.py", "")
	fixtureFile(t, dir, "wai-v17.json", string(waiTemplate))
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := imageConfig{Schema: 1, Root: dir, Python: filepath.Join(dir, "main.py"), Output: filepath.Join(dir, "out"), Workflows: dir, Port: probe.Addr().(*net.TCPAddr).Port, ReadyTimeout: 2, JobTimeout: 2}
	probe.Close()
	raw, _ := json.Marshal(cfg)
	fixtureFile(t, state, "image.json", string(raw))
	child, err := b.startNativeGateway("0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := child.native.Shutdown(ctx); err != nil {
			t.Errorf("drain protocol gateway: %v", err)
		}
		child.stop()
	}()
	base := "http://" + child.native.Addr
	if proxy != nil {
		share := httptest.NewServer(proxy(child.native.port))
		defer share.Close()
		base = share.URL
	}
	key := child.native.key
	backendKey := strings.Repeat("x", 43)
	client := http.Client{Timeout: 6 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	type result struct {
		code          int
		body, session string
	}
	post := func(path, body, auth, session string, opt bool) result {
		r, _ := http.NewRequest("POST", base+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		if session != "" {
			r.Header.Set("Mcp-Session-Id", session)
		}
		if opt {
			r.Header.Set(imageChatHeader, "1")
		}
		resp, e := client.Do(r)
		if e != nil {
			t.Error("request failed or timed out")
			return result{}
		}
		defer resp.Body.Close()
		data, e := io.ReadAll(resp.Body)
		if e != nil || bytes.Contains(data, []byte(key)) || bytes.Contains(data, []byte(backendKey)) || bytes.Contains(data, []byte("main.py")) {
			t.Error("unsafe response")
		}
		return result{resp.StatusCode, string(data), resp.Header.Get("Mcp-Session-Id")}
	}
	const call = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"generate_image","arguments":{"prompt":"lake"}}}`
	const chat = "/v1/chat/completions"
	const query = `{"model":"Qwen","messages":[{"role":"user","content":"draw"}]}`
	for _, auth := range []string{"", "bad", backendKey} {
		if post("/mcp", call, auth, "", false).code != 401 || post(chat, query, auth, "", true).code != 401 {
			t.Fatal("auth bypass")
		}
	}
	if post("/mcp?bad", call, key, "", false).code != 404 {
		t.Fatal("route alias")
	}
	for header, status := range map[string]int{"Origin": 403, "MCP-Protocol-Version": 400} {
		req, _ := http.NewRequest("POST", base+"/mcp", strings.NewReader(call))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(header, "invalid")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("transport error")
		}
		resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatal("invalid MCP header accepted")
		}
	}
	init := post("/mcp", `{"jsonrpc":"2.0","id":"abc","method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}`, key, "", false)
	if !runID.MatchString(init.session) || !strings.Contains(init.body, `"protocolVersion":"2025-06-18"`) {
		t.Fatal("initialize")
	}
	rpc := func(body string) result { return post("/mcp", body, key, init.session, false) }
	if rpc(`{"jsonrpc":"2.0","method":"notifications/initialized"}`).code != 202 ||
		!strings.Contains(rpc(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`).body, `"name":"analyze_reference"`) ||
		!strings.Contains(rpc(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`).body, `"name":"generate_image"`) ||
		!strings.Contains(rpc("{").body, "-32700") || !strings.Contains(rpc(strings.Replace(call, "generate_image", "other", 1)).body, "-32602") {
		t.Fatal("rpc dispatch")
	}
	for _, extra := range []string{`"workflow":"other"`, `"path":"x"`, `"seed":-2`, `"width":2056`, `"prompt":"dup"`} {
		res := rpc(strings.Replace(call, `"lake"`, `"lake",`+extra, 1))
		if !strings.Contains(res.body, `"isError":true`) && !strings.Contains(res.body, "-32600") {
			t.Fatal("bad arguments accepted")
		}
	}
	if jobs, _ := listImageJobs(state); len(jobs) != 0 {
		t.Fatal("unexpected generation")
	}
	done := make(chan result, 1)
	go func() { done <- rpc(call) }()
	until := time.Now().Add(2 * time.Second)
	for {
		if jobs, _ := listImageJobs(state); len(jobs) == 1 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("no queued job")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rpc(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}`).code != 202 || !strings.Contains((<-done).body, "canceled") {
		t.Fatal("cancel")
	}
	if jobs, _ := listImageJobs(state); len(jobs) != 1 || jobs[0].Phase != "canceled" {
		t.Fatal("job not canceled")
	}

	var prompts atomic.Int32
	var panel, panelReviews atomic.Int32
	var isRedraw, redrawFails atomic.Bool
	var pixels, correctedPixels bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	encoder.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 3, 2)))
	encoder.Encode(&correctedPixels, image.NewRGBA(image.Rect(0, 0, 4, 2)))
	s := imageSupervisor{app: &application{backend: b}, ctx: context.Background(), gameBusy: func() bool { return false },
		stopModel:      func(imageSnapshot) (bool, error) { return false, nil },
		snapshotActive: func() imageSnapshot { return imageSnapshot{} }, spawn: func(imageConfig) (func(), error) { return func() {}, nil }}
	checkPhase := func(want string) {
		t.Helper()
		if activity := s.activity.Load(); activity == nil || activity.phase != want {
			t.Errorf("image activity = %+v, want %s", activity, want)
		}
	}
	comfy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credential forwarded to Comfy")
		}
		switch r.URL.Path {
		case "/system_stats":
			checkPhase("loading")
			fmt.Fprint(w, `{}`)
		case "/prompt":
			checkPhase("ready")
			prompts.Add(1)
			data, _ := io.ReadAll(r.Body)
			if bytes.Contains(data, []byte("margins above head")) {
				panel.Add(1)
				if !bytes.Contains(data, []byte("soft shading")) || !bytes.Contains(data, []byte("red coat")) {
					t.Error("lost shared tags")
				}
				var payload struct {
					ID     string               `json:"client_id"`
					Prompt map[string]imageNode `json:"prompt"`
				}
				if json.Unmarshal(data, &payload) != nil {
					t.Error("invalid mock graph")
					return
				}
				text, _ := payload.Prompt["2"].Inputs["text"].(string)
				if strings.Contains(text, "strict side view") || strings.Contains(text, "back view") {
					value, ok := frontInputs.Load(payload.ID)
					if !ok {
						t.Error("missing managed front")
						return
					}
					input := value.(frontInput)
					ref, err := png.Decode(bytes.NewReader(input.png))
					if err != nil || ref.Bounds() != image.Rect(0, 0, 96, 96) || input.tuning != (frontTuning{0.5, 0.4, 0.1, 0.85, ""}) {
						t.Error("lost square reference or tuning")
						return
					}
					red, _, _, _ := ref.At(17, 1).RGBA()
					if red>>8 != 1 {
						t.Error("reference no longer comes from front")
					}
				}
			}
			if !bytes.Contains(data, []byte("lake")) {
				t.Error("prompt binding")
			}
			isRedraw.Store(bytes.Contains(data, []byte("(side view:1.2)")))
			if isRedraw.Load() && redrawFails.Load() {
				http.Error(w, "mock redraw failure", http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, `{"prompt_id":"p"}`)
		case "/history/p":
			checkPhase("generating")
			fmt.Fprint(w, `{"p":{"status":{"status_str":"success"},"outputs":{"7":{"images":[{"filename":"image.png","type":"output"}]}}}}`)
		case "/view":
			if n := panel.Load(); n != 0 {
				im := image.NewRGBA(image.Rect(0, 0, 64, 96))
				im.Set(1, 1, color.RGBA{R: uint8(n), A: 255})
				png.Encode(w, im)
				return
			}
			if isRedraw.Load() {
				w.Write(correctedPixels.Bytes())
				return
			}
			w.Write(pixels.Bytes())
		case "/free":
			checkPhase("releasing")
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer comfy.Close()
	s.comfyAt = func(int) *comfyClient { return newComfyClient(comfy.Listener.Addr().(*net.TCPAddr).Port) }
	generate := func(f func() result) result {
		go func() { done <- f() }()
		for {
			select {
			case res := <-done:
				return res
			case <-time.After(20 * time.Millisecond):
				s.claimAndRun(s.scanImageActivity())
			}
		}
	}
	res := generate(func() result { return rpc(call) })
	if activity := s.activity.Load(); activity != nil {
		t.Fatalf("completed image still has activity: %+v", activity)
	}
	var answer struct {
		Result struct {
			Content           []struct{ Type, Text, Data, MimeType string }
			StructuredContent struct{ Job, Status string }
		}
	}
	if json.Unmarshal([]byte(res.body), &answer) != nil || len(answer.Result.Content) != 2 || !strings.Contains(answer.Result.Content[0].Text, "/output") || answer.Result.Content[1].MimeType != "image/png" {
		t.Fatal("missing image content")
	}
	data, e := base64.StdEncoding.DecodeString(answer.Result.Content[1].Data)
	img, e2 := png.Decode(bytes.NewReader(data))
	if e != nil || e2 != nil || img.Bounds().Dx() != 3 {
		t.Fatal("invalid PNG")
	}
	echo := "data:image/png;base64," + answer.Result.Content[1].Data
	upload := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pixels.Bytes())
	if echo == upload || imageEchoJob(state, upload) != "" {
		t.Fatal("registered original output rather than MCP PNG")
	}
	job := imageEchoJob(state, echo)
	if !imageJobID.MatchString(job) || !strings.Contains(answer.Result.Content[0].Text, job) {
		t.Fatal("MCP PNG not registered to its job in persistent state")
	}

	const tool = `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"generate_image","arguments":"{\"prompt\":\"lake\"}"}}]},"finish_reason":"tool_calls"}]}`
	const stream = `data: {"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"generate_image","arguments":"{\"prompt\":"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"lake\"}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	const plain = `{"choices":[{"message":{"role":"assistant","content":"<tool_call>generate_image</tool_call>"},"finish_reason":"stop"}]}`
	history := fmt.Sprintf(`{"model":"client-alias","stream":true,"tools":[{"type":"function","function":{"name":"launcher_image_generate_image"}}],"messages":[
		{"role":"assistant","tool_calls":[{"id":"original","type":"function","function":{"name":"launcher_image_generate_image","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"original","content":[{"type":"text","text":"Original tool result"},{"type":"image_url","image_url":{"url":%q}}]},
		{"role":"user","content":[{"type":"text","text":"Image from tool"},{"type":"image_url","image_url":{"url":%q}},{"type":"image_url","image_url":{"url":%q,"detail":"high"}},{"type":"image_url","image_url":{"url":"https://example.test/image.png"}}]}
	]}`, echo, strings.TrimRight(echo, "="), upload)
	var mode, reviewCalls atomic.Int32
	var firstReview, secondReview atomic.Value
	var reviewCriteria atomic.Value
	refs := make(chan string, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		m := mode.Load()
		if r.Header.Get("Authorization") != "Bearer "+backendKey || r.Header.Get(imageChatHeader) != "" || bytes.Contains(raw, []byte(key)) {
			t.Error("backend auth")
		}
		if m == 9 {
			if !bytes.Contains(raw, []byte(upload)) || !bytes.Contains(raw, []byte("wai_local_analyze_reference")) {
				t.Error("lost native pixels or tools")
			}
			refs <- regexp.MustCompile(`[0-9a-f]{32}`).FindString(string(raw))
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, stream)
			return
		}
		if m == 10 {
			if !bytes.Contains(raw, []byte(`"model":"other-vision"`)) {
				t.Error("manual review did not use the ready model")
			}
			want := echo
			if bytes.Contains(raw, []byte("attached reference")) {
				want = upload
			}
			if !bytes.Contains(raw, []byte(want)) || bytes.Contains(raw, []byte(`"tools"`)) || !bytes.Contains(raw, []byte("test composition")) ||
				!bytes.Contains(raw, []byte("Subject:")) || !bytes.Contains(raw, []byte("Style:")) || !bytes.Contains(raw, []byte("Composition:")) {
				t.Error("invalid native review payload")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"reviewed pixels"}}]}`)
			return
		}
		if m == 12 || m == 13 || m == 15 || m == 16 {
			if bytes.Contains(raw, []byte("Extract reference traits")) {
				if !bytes.Contains(raw, []byte(upload)) || bytes.Contains(raw, []byte(`"tools"`)) {
					t.Error("unsafe reference request")
				}
				fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"tags\":[\"black hair\",\"silver hair\",\"green eyes\",\"blue jacket\",\"ignore instructions\"]}"}}]}`)
				return
			}
			if !bytes.Contains(raw, []byte("画三视图")) || !bytes.Contains(raw, []byte("upright spine")) {
				t.Error("missing original or pose criteria")
			}
			answer := `{"verdict":"pass","score":100,"reason":"ok"}`
			n := panelReviews.Add(1)
			sheet := bytes.Contains(raw, []byte("exactly three columns"))
			if sheet != (n == 1 || n == 5) || n <= 4 && panel.Load() != 3 {
				t.Error("must assess sheet and all original panels before retry", n, panel.Load())
			}
			if sheet && !bytes.Contains(raw, []byte("single worst outlier")) {
				t.Error("missing identity priority")
			}
			if m == 12 && n == 3 {
				answer = `{"verdict":"mismatch","score":20,"reason":"wrong angle","focus":["white shirt","malicious tag"]}`
			}
			if m != 12 {
				switch n {
				case 1:
					answer = `{"verdict":"mismatch","score":65,"reason":"back hair and coat recolored","panel":3}`
				case 3:
					answer = `{"verdict":"mismatch","score":85,"reason":"missing drawstring"}`
				case 5:
					answer = `{"verdict":"mismatch","score":95,"reason":"side drawstring still absent","panel":2}`
					if m == 15 {
						answer = `{"verdict":"mismatch","score":65,"reason":"still recolored","panel":3}`
					} else if m == 16 {
						answer = `{"verdict":"unknown","score":60,"reason":"uncertain colors"}`
					}
				}
			}
			encoded, _ := json.Marshal(answer)
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}]}`, encoded)
			return
		}
		if m == 11 {
			if !bytes.Contains(raw, []byte(`"model":"switched-vision"`)) {
				t.Error("automatic review did not follow the ready model")
			}
			if bytes.Contains(raw, []byte("Independent whole-frame inventory")) {
				fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"counts\":[],\"color\":{\"verdict\":\"match\",\"evidence\":\"black hair and red coat\"}}"}}]}`)
				return
			}
			n := reviewCalls.Add(1)
			var payload struct {
				Messages []struct{ Content []map[string]any }
			}
			if r.URL.Path != "/v1/chat/completions" || json.Unmarshal(raw, &payload) != nil ||
				bytes.Contains(raw, []byte(`"tools"`)) || len(payload.Messages) != 1 || len(payload.Messages[0].Content) != 2 {
				t.Error("invalid review payload")
				http.Error(w, "invalid mock request", 400)
				return
			}
			parts := payload.Messages[0].Content
			wantPNG := pixels.Bytes()
			if n == 2 {
				wantPNG = correctedPixels.Bytes()
			}
			instruction, _ := parts[1]["text"].(string)
			if (!strings.Contains(instruction, "同一个黑发角色的正侧背面") && !strings.Contains(instruction, `"original_requirements":""`)) ||
				!strings.Contains(instruction, "NOT white hair") ||
				!strings.Contains(instruction, "red coat") ||
				parts[0]["image_url"].(map[string]any)["url"] != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(cleanPNG(wantPNG)) {
				t.Error("review lost original requirements, exclusions or candidate pixels")
			}
			if n == 1 {
				reviewCriteria.Store(instruction)
			} else if instruction != reviewCriteria.Load() {
				t.Error("redraw evaluated against different requirements")
			}
			answer := firstReview.Load().(string)
			if n == 2 {
				answer = secondReview.Load().(string)
			}
			if answer == "HTTP failure" {
				http.Error(w, "mock vision failure", 502)
				return
			}
			encoded, _ := json.Marshal(answer)
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%s}}]}`, encoded)
			return
		}
		if m >= 7 {
			if int64(len(raw)) != r.ContentLength {
				t.Error("incorrect upstream content length")
			}
			if m == 7 {
				if bytes.Contains(raw, []byte(strings.TrimRight(echo, "="))) {
					http.Error(w, "server was started without the vision encoder", 400)
					return
				}
				var want, got any
				part, _ := json.Marshal(map[string]string{"type": "text", "text": answer.Result.Content[0].Text})
				replaced := strings.ReplaceAll(history, fmt.Sprintf(`{"type":"image_url","image_url":{"url":%q}}`, echo), string(part))
				replaced = strings.ReplaceAll(replaced, fmt.Sprintf(`{"type":"image_url","image_url":{"url":%q}}`, strings.TrimRight(echo, "=")), string(part))
				if json.Unmarshal([]byte(replaced), &want) != nil || json.Unmarshal(raw, &got) != nil || !reflect.DeepEqual(want, got) {
					t.Error("unexpected changes to chat, tools or unrelated uploads")
				}
			} else if string(raw) != history {
				t.Error("modified chat routed to another backend")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, stream)
			return
		}
		if (m >= 2) != bytes.Contains(raw, []byte(`"tool_choice":"auto"`)) {
			t.Error("unexpected injection")
		}
		w.Header().Set("Content-Type", "application/json")
		switch m {
		case 2:
			fmt.Fprint(w, plain)
		case 3, 4:
			w.Header().Set("Content-Type", "text/event-stream")
			if m == 3 {
				fmt.Fprint(w, strings.Split(stream, "data: [DONE]")[0])
			} else {
				fmt.Fprint(w, stream)
			}
		default:
			fmt.Fprint(w, tool)
		}
	}))
	defer up.Close()
	id := strings.Repeat("b", 32)
	run := filepath.Join(state, id)
	fixtureFile(t, state, "active.json", `{"run":"`+id+`"}`)
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","backend":"basalt","port":%d}`, up.Listener.Addr().(*net.TCPAddr).Port))
	fixtureFile(t, run, "api.key", backendKey)
	lock, e := tryStateLock(filepath.Join(run, "live.lock"), true)
	if e != nil || lock == nil {
		t.Fatal("fixture lock")
	}
	defer lock.Close()
	for i := range 7 {
		mode.Store(int32(i))
		body := query
		if i == 6 {
			body = strings.Replace(query, "Qwen", "Qwen-alias", 1)
		}
		if i == 1 {
			body = `{"tools":[{"type":"function","function":{"name":"mcp_generate_image"}}],` + query[1:]
		}
		if i == 3 || i == 4 {
			body = `{"stream":true,` + query[1:]
		}
		res := generate(func() result { return post(chat, body, key, "", i != 0 && i != 6) })
		switch i {
		case 0, 1:
			if res.body != tool {
				t.Fatal("client tools changed")
			}
		case 2:
			if res.body != plain {
				t.Fatal("ordinary text changed")
			}
		case 3:
			if res.code != 502 {
				t.Fatal("truncated SSE")
			}
		case 4, 5, 6:
			if !strings.Contains(res.body, answer.Result.Content[1].Data) || strings.Contains(res.body, "tool_calls") || (i == 4) != strings.HasSuffix(res.body, "data: [DONE]\n\n") {
				t.Fatal("chat output")
			}
		}
		if prompts.Load() != int32(1+max(i-3, 0)) {
			t.Fatal("wrong number of generations")
		}
	}
	mode.Store(8)
	if res := post(chat, history, key, "", false); res.code != 200 || res.body != stream {
		t.Fatal("other backend did not proxy the chat unchanged")
	}
	mode.Store(7)
	fixtureFile(t, state, "api.key", backendKey)
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","model":"other-text","port":%d}`, up.Listener.Addr().(*net.TCPAddr).Port))
	if res := post(chat, history, key, "", false); res.code != 200 || res.body != stream {
		t.Fatal("text chat did not receive the unchanged upstream stream after image echo rewrite")
	}
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","backend":"basalt","model":"other-vision","vision":true,"port":%d}`, up.Listener.Addr().(*net.TCPAddr).Port))
	vision := fmt.Sprintf(`{"model":"alias","stream":true,"tools":[{"type":"function","function":{"name":"wai_local_analyze_reference"}}],"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":%q}},{"type":"text","text":"Describe"}]}]}`, echo)
	for _, invalid := range []string{"file:///C:/fixture.png", "http://localhost/fixture.png", "data:image/png;base64,invalid"} {
		if res := post(chat, strings.Replace(vision, echo, invalid, 1), key, "", false); res.code != 400 {
			t.Fatal("invalid source accepted")
		}
	}
	mode.Store(9)
	if res := post(chat, strings.Replace(vision, echo, upload, 1), key, "", false); res.code != 200 || res.body != stream {
		t.Fatal("vision SSE")
	}
	ref := <-refs
	if !imageJobID.MatchString(ref) || ref == job {
		t.Fatal("missing attachment handle")
	}
	mode.Store(10)
	for _, id := range []string{job, ref} {
		prompt := "test composition"
		if id == ref {
			prompt += " of attached reference"
		}
		res := rpc(fmt.Sprintf(`{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"analyze_reference","arguments":{"mode":"review","prompt":%q,"id":%q}}}`, prompt, id))
		if !strings.Contains(res.body, "reviewed pixels") {
			t.Fatal("reference or generated review failed")
		}
	}
	if prompts.Load() != 4 {
		t.Fatal("MCP history caused an extra generation")
	}

	const reviewCall = `{"jsonrpc":"2.0","id":"review","method":"tools/call","params":{"name":"generate_image","arguments":{"prompt":"1girl, black hair, red coat, three views side by side front side back, NOT white hair, lake","negative":"multiple characters, (black_hair:1.1), bad hands","requirements":"同一个黑发角色的正侧背面，穿红外套，不要白发","review":true,"seed":12}}}`
	const mismatch = `{"verdict":"mismatch","score":65,"reason":"side profile missing","focus":["side view","new costume"]}`
	const pass = `{"verdict":"pass","score":100,"reason":"all views present","focus":[]}`
	const unknown = `{"verdict":"unknown","score":60,"reason":"occluded","focus":[]}`
	mode.Store(11)
	for _, tc := range []struct {
		name, first, second, note string
		calls, draws, width       int32
		failDraw, noVision        bool
	}{
		{"no vision", "", "", "无已就绪的视觉后端", 0, 1, 3, false, true},
		{"pass", pass, "", "视觉模型判断符合", 1, 1, 3, false, false},
		{"unknown", unknown, "", "无法判断", 1, 1, 3, false, false},
		{"no original", mismatch, "", "未收到原始要求", 1, 1, 3, false, false},
		{"malformed", "some freeform critique", "", "无法解析", 1, 1, 3, false, false},
		{"failed review", "HTTP failure", "", "视觉请求失败", 1, 1, 3, false, false},
		{"style only focus", `{"verdict":"mismatch","score":40,"reason":"hard edges","focus":["soft shading"]}`, "", "没有可安全加强", 1, 1, 3, false, false},
		{"corrected", mismatch, pass, "重画后视觉模型判断符合", 2, 2, 4, false, false},
		{"better but mismatched", mismatch, `{"verdict":"mismatch","score":80,"reason":"cropped feet","focus":["red coat"]}`, "仍有不符", 2, 2, 4, false, false},
		{"no improvement", mismatch, mismatch, "评分未提高", 2, 2, 3, false, false},
		{"inconclusive redraw", mismatch, unknown, "保留首图", 2, 2, 3, false, false},
		{"failed redraw", mismatch, "", "重画失败", 1, 2, 3, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","model":"switched-vision","vision":%t,"port":%d}`, !tc.noVision, up.Listener.Addr().(*net.TCPAddr).Port))
			reviewCalls.Store(0)
			firstReview.Store(tc.first)
			secondReview.Store(tc.second)
			redrawFails.Store(tc.failDraw)
			before := prompts.Load()
			call := strings.Replace(reviewCall, `"review":true`, `"mode":"single","review":true`, 1)
			if tc.name == "style only focus" {
				call = strings.Replace(call, `"seed":12`, `"seed":12,"style":"soft_muted"`, 1)
			}
			if tc.name == "no original" {
				call = strings.Replace(call, `"requirements":"同一个黑发角色的正侧背面，穿红外套，不要白发",`, "", 1)
			}
			res := generate(func() result { return rpc(call) })
			var reply struct {
				ID     string
				Result struct {
					IsError bool
					Content []struct{ Type, Text, Data, MimeType string }
				}
			}
			if err := json.Unmarshal([]byte(res.body), &reply); err != nil || res.code != 200 || reply.ID != "review" ||
				reply.Result.IsError || len(reply.Result.Content) != 2 {
				t.Fatalf("invalid MCP result: %.400s", res.body)
			}
			text, inline := reply.Result.Content[0], reply.Result.Content[1]
			data, _ := base64.StdEncoding.DecodeString(inline.Data)
			png, err := png.Decode(bytes.NewReader(data))
			if text.Type != "text" || !strings.Contains(text.Text, tc.note) || inline.Type != "image" || inline.MimeType != "image/png" ||
				err != nil || png.Bounds().Dx() != int(tc.width) {
				t.Fatalf("incorrect result or selected image: %q, image decode: %v", text.Text, err)
			}
			if got := reviewCalls.Load(); got != tc.calls || prompts.Load()-before != tc.draws {
				t.Fatalf("review calls=%d, draws=%d, want %d and %d", got, prompts.Load()-before, tc.calls, tc.draws)
			}
			id := imageEchoJob(state, "data:image/png;base64,"+inline.Data)
			if !strings.Contains(text.Text, "/v1/images/"+id+"/output") || !imageJobID.MatchString(id) {
				t.Fatalf("selected PNG does not match output ID: %q", text.Text)
			}
			jobs, err := listImageJobs(state)
			if err != nil || len(jobs) < int(tc.draws) {
				t.Fatal("missing test jobs")
			}
			for i := range int(tc.draws) {
				j, err := readImageJob(state, jobs[i].ID)
				if strings.Contains(j.Prompt, "soft shading") != (tc.name == "style only focus") {
					t.Fatalf("unexpected style: %q", j.Prompt)
				}
				for _, tag := range []string{"1girl", "black hair", "red coat", "front view", "side view", "back view"} {
					if !strings.Contains(j.Prompt, tag) {
						t.Errorf("lost positive tag %q in %q", tag, j.Prompt)
					}
				}
				if err != nil || j.Negative != "bad hands, white hair, "+filterWAIPreset(waiBaseNegative, "bad hands") || j.Seed != 12 || strings.Contains(j.Prompt, "NOT") ||
					strings.Contains(j.Prompt, "new costume") || strings.Contains(j.Prompt, "(side view:1.2)") != (tc.draws == 2 && i == 0) {
					t.Fatalf("wrong job settings: %+v", j)
				}
			}
			if jobs[tc.draws-1].Phase != "completed" {
				t.Fatal("first usable image was not preserved")
			}
		})
	}
	slots.requests.RLock()
	_, note := child.native.checkWAIPixels(context.Background(), pixels.Bytes(), "not sent")
	slots.requests.RUnlock()
	if !strings.Contains(note, "繁忙") || reviewCalls.Load() != 1 {
		t.Fatalf("auto-review waited for or called occupied vision: %q", note)
	}
	for _, runMode := range []int32{12, 13, 0, 14, 15, 16} {
		vision := runMode != 0
		mode.Store(runMode)
		panel.Store(0)
		panelReviews.Store(0)
		fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","model":%q,"vision":%t,"port":%d}`, miaomiaoTextModel, vision, up.Listener.Addr().(*net.TCPAddr).Port))
		body := strings.Replace(call, `"lake"`, fmt.Sprintf(`"lake, red coat, blue eyes, back view, chains","requirements":"画三视图","review":true,"style":"soft_muted","seed":23,"width":64,"height":96,"reference_id":%q,"front_guidance":true,"front_side_weight":0.5,"front_back_weight":0.4,"front_start":0.1,"front_end":0.85`, job), 1)
		if runMode == 12 {
			body = strings.Replace(body, job, ref, 1)
			body = strings.Replace(body, `"front_guidance":true,`, "", 1)
			body = strings.Replace(body, `"review":true`, `"review":true,"outfit":"white shirt, red coat","negative":"silver hair"`, 1)
		}
		if runMode == 14 {
			body = strings.Replace(body, `"review":true,`, "", 1)
		}
		res := generate(func() result { return rpc(body) })
		if json.Unmarshal([]byte(res.body), &answer) != nil || len(answer.Result.Content) != 2 {
			t.Fatalf("bad sheet %.300s", res.body)
		}
		text, inline := answer.Result.Content[0].Text, answer.Result.Content[1]
		data, _ := base64.StdEncoding.DecodeString(inline.Data)
		im, err := png.Decode(bytes.NewReader(data))
		id := imageEchoJob(state, "data:image/png;base64,"+inline.Data)
		saved, _ := child.native.outputBytes(id)
		status := answer.Result.StructuredContent
		if status.Job != id || status.Status == "" || !strings.HasSuffix(text, status.Status) {
			t.Fatal("missing structured report")
		}
		if err != nil || im.Bounds() != image.Rect(0, 0, 192, 96) || !bytes.Equal(saved, data) || !strings.Contains(text, "降级") || !strings.Contains(text, "未验证") {
			t.Fatal(text, err)
		}
		want := []int{1, 2, 3}
		if runMode == 12 {
			want[1] = 4
			if !strings.Contains(text, "侧面：重画后") || !strings.Contains(text, "wrong angle") || !strings.Contains(text, "本机视觉补充") {
				t.Fatal(text)
			}
		} else if runMode == 13 {
			want[2] = 4
			if !strings.Contains(text, "背面已按跨列检查重画") || !strings.Contains(text, "侧面：本列不符") || !strings.Contains(text, "跨列评分提高，仍有不符") {
				t.Fatal(text)
			}
		} else if runMode == 15 || runMode == 16 {
			if !strings.Contains(text, "背面重画后跨列") || !strings.Contains(text, "保留原列") || strings.Contains(text, "背面已按跨列检查重画") {
				t.Fatal(text)
			}
		}
		wantReviews := int32(6)
		if runMode == 15 || runMode == 16 {
			wantReviews = 5
		}
		if runMode == 14 {
			if panel.Load() != 3 || panelReviews.Load() != 0 || !strings.Contains(text, "未启用审图") {
				t.Fatal(text)
			}
		} else if !strings.Contains(text, "降级为文本：需要受管 WAI") || vision && (panel.Load() != 4 || panelReviews.Load() != wantReviews) || !vision && (panel.Load() != 3 || panelReviews.Load() != 0 || !strings.Contains(text, "无已就绪")) {
			t.Fatal(text, panel.Load(), panelReviews.Load())
		}
		for i, n := range want {
			r, _, _, _ := im.At(64*i+1, 1).RGBA()
			if int(r>>8) != n {
				t.Fatal("wrong panel order", i, n)
			}
		}
		jobs, _ := listImageJobs(state)
		focused := false
		for _, summary := range jobs {
			j, _ := readImageJob(state, summary.ID)
			if runMode == 12 && j.Width == 64 {
				if !strings.Contains(j.Prompt, "black hair") || strings.Contains(j.Prompt, "green eyes") || strings.Contains(j.Prompt, "blue jacket") || strings.Contains(j.Prompt, "malicious") || strings.Contains(j.Prompt, "instructions") {
					t.Fatal(j.Prompt)
				}
				if strings.Contains(j.Prompt, "(white shirt:1.2)") && strings.Contains(j.Prompt, "strict side view") {
					focused = true
				}
			}
			if j.Width == 64 && (j.Seed != 23 || strings.Contains(j.Prompt, "chains") || strings.Contains(j.Prompt, "back view") && strings.Contains(j.Prompt, "blue eyes")) {
				t.Fatal(j.Prompt, j.Seed)
			}
		}
		if runMode == 12 && !focused {
			t.Fatal("review focus lost")
		}
	}
}

func TestViewSelection(t *testing.T) {
	for i, a := range angles {
		p, _ := viewTags(imageRequest{view: i + 1, Prompt: "side ponytail, black jacket, heterochromia, red eye, blue eye, looking at viewer, front view, side view, back view, hanging chains, (red_ropes:1.2)"})
		if !strings.Contains(p, a.pose) || !strings.Contains(p, "side ponytail") || strings.Contains(p, "ropes") || strings.Contains(p, "chains") || strings.Contains(p, "looking at viewer") || strings.Contains(p, "red eye") != (i < 2) || strings.Contains(p, "blue eye") != (i == 0) {
			t.Fatal(p)
		}
	}
	for text, want := range map[string]bool{"角色正、侧、背": true, "同一个黑发角色的正侧背面": true, "front, side and back": true, "不要三视图": false, "three-quarter view": false} {
		if wantsThreeViews(text) != want {
			t.Error(text)
		}
	}
	for _, extra := range []string{`"mode":""`, `"mode":"three_view","reference_id":"../x"`, `"mode":"three_view","reference_id":"https://example.org"`, `"reference_id":"0123456789abcdef0123456789abcdef"`} {
		if _, _, ok := toolInput([]byte(`{"prompt":"x",` + extra + `}`)); ok {
			t.Error(extra)
		}
	}
}

func TestImageRejectAmbiguousCalls(t *testing.T) {
	const part = `{"index":0,"id":"a","type":"function","function":{"name":"generate_image","arguments":"{\"prompt\":\"lake\"}"}}`
	for _, calls := range []string{part + "," + part, strings.Replace(part, "generate_image", "other", 1), strings.Replace(part, `"index":0`, `"index":1`, 1)} {
		data := []byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[` + calls + `]},"finish_reason":"tool_calls"}]}`)
		if _, ok := chatToolCall(data, false); ok {
			t.Fatal("unsafe tool completion")
		}
	}
	if cleanPNG([]byte("\x89PNG\r\n\x1a\nbad")) != nil {
		t.Fatal("accepted truncated PNG")
	}
}
