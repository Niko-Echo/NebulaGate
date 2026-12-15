package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestImageProtocol(t *testing.T) { testImageProtocol(t, nil) }

func testImageProtocol(t *testing.T, proxy func(int) http.Handler) {
	t.Setenv("NATIVE_QWEN_IMAGE_MODEL", "Qwen-alias")
	dir := t.TempDir()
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
	defer child.stop()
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
	for _, extra := range []string{`"workflow":"other"`, `"path":"x"`, `"seed":-2`, `"width":1536`, `"prompt":"dup"`} {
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
	var pixels bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	encoder.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 3, 2)))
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
			if !bytes.Contains(data, []byte("lake")) {
				t.Error("prompt binding")
			}
			fmt.Fprint(w, `{"prompt_id":"p"}`)
		case "/history/p":
			checkPhase("generating")
			fmt.Fprint(w, `{"p":{"status":{"status_str":"success"},"outputs":{"7":{"images":[{"filename":"image.png","type":"output"}]}}}}`)
		case "/view":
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
			Content []struct{ Type, Text, Data, MimeType string }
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
	var mode atomic.Int32
	refs := make(chan string, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		m := mode.Load()
		if r.Header.Get("Authorization") != "Bearer "+backendKey || r.Header.Get(imageChatHeader) != "" || bytes.Contains(raw, []byte(key)) {
			t.Error("backend auth")
		}
		if m == 9 {
			if !bytes.Contains(raw, []byte(echo)) || !bytes.Contains(raw, []byte("wai_local_analyze_reference")) {
				t.Error("lost native pixels or tools")
			}
			refs <- regexp.MustCompile(`[0-9a-f]{32}`).FindString(string(raw))
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, stream)
			return
		}
		if m == 10 {
			if !bytes.Contains(raw, []byte(echo)) || bytes.Contains(raw, []byte(`"tools"`)) || !bytes.Contains(raw, []byte("test composition")) {
				t.Error("invalid native review payload")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"reviewed pixels"}}]}`)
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
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","model":%q,"port":%d}`, miaomiaoTextModel, up.Listener.Addr().(*net.TCPAddr).Port))
	if res := post(chat, history, key, "", false); res.code != 200 || res.body != stream {
		t.Fatal("Miaomiao chat did not receive the unchanged upstream stream after image echo rewrite")
	}
	fixtureFile(t, run, "status.json", fmt.Sprintf(`{"phase":"ready","model":%q,"vision":true,"port":%d}`, miaomiaoTextModel, up.Listener.Addr().(*net.TCPAddr).Port))
	vision := fmt.Sprintf(`{"model":"alias","stream":true,"tools":[{"type":"function","function":{"name":"wai_local_analyze_reference"}}],"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":%q}},{"type":"text","text":"Describe"}]}]}`, echo)
	for _, invalid := range []string{"file:///C:/fixture.png", "http://localhost/fixture.png", "data:image/png;base64,invalid"} {
		if res := post(chat, strings.Replace(vision, echo, invalid, 1), key, "", false); res.code != 400 {
			t.Fatal("invalid source accepted")
		}
	}
	mode.Store(9)
	if res := post(chat, vision, key, "", false); res.code != 200 || res.body != stream {
		t.Fatal("vision SSE")
	}
	ref := <-refs
	if !imageJobID.MatchString(ref) || ref == job {
		t.Fatal("missing attachment handle")
	}
	mode.Store(10)
	auto := imageJob{ID: job, Prompt: "test composition"}
	if child.native.autoReview(context.Background(), auto) != "" {
		t.Fatal("unexpected review")
	}
	auto.Advanced = settings{"review": "开"}
	if !strings.Contains(child.native.autoReview(context.Background(), auto), "reviewed pixels") {
		t.Fatal("automatic review")
	}
	for _, id := range []string{job, ref} {
		res := rpc(fmt.Sprintf(`{"jsonrpc":"2.0","id":99,"method":"tools/call","params":{"name":"analyze_reference","arguments":{"mode":"review","prompt":"test composition","id":%q}}}`, id))
		if !strings.Contains(res.body, "reviewed pixels") {
			t.Fatal("reference or generated review failed")
		}
	}
	if prompts.Load() != 4 {
		t.Fatal("MCP history caused an extra generation")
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
