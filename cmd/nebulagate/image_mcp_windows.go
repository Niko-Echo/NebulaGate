package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const imageFunction = "generate_image"
const imageDescription = "Generate one image only when the user explicitly requests it. Omit dimensions for launcher defaults (normally 832x1216); at most 1048576 pixels."

var imageSchema = json.RawMessage(`{
 "type":"object","additionalProperties":false,"required":["prompt"],"properties":{
 "prompt":{"type":"string","minLength":1,"maxLength":4000},
 "negative":{"type":"string","maxLength":2000},
 "width":{"type":"integer","minimum":64,"maximum":1536,"multipleOf":8},
 "height":{"type":"integer","minimum":64,"maximum":1536,"multipleOf":8},
 "seed":{"type":"integer","minimum":-1,"maximum":281474976710655}
}}`)

// Reject ambiguous JSON before interpreting a message as an instruction.
func uniqueJSON(raw []byte) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 64 {
			return false
		}
		t, err := d.Token()
		if err != nil {
			return false
		}
		if t != json.Delim('{') && t != json.Delim('[') {
			return true
		}
		seen := map[string]bool{}
		for d.More() {
			if t == json.Delim('{') {
				k, _ := d.Token()
				key := k.(string)
				if seen[key] {
					return false
				}
				seen[key] = true
			}
			if !value(depth + 1) {
				return false
			}
		}
		_, err = d.Token()
		return err == nil
	}
	return value(0)
}

func toolInput(raw []byte) (imageRequest, bool) {
	req := imageRequest{Workflow: waiID}
	var fields map[string]json.RawMessage
	if len(raw) > imageMaxRequestBody || !uniqueJSON(raw) || json.Unmarshal(raw, &fields) != nil {
		return req, false
	}
	allowed := map[string]any{"prompt": &req.Prompt, "negative": &req.Negative, "width": &req.Width, "height": &req.Height, "seed": &req.Seed}
	for name, v := range fields {
		if allowed[name] == nil || string(v) == "null" || json.Unmarshal(v, allowed[name]) != nil {
			return req, false
		}
	}
	return req, strings.TrimSpace(req.Prompt) != "" && utf8.RuneCountInString(req.Prompt) <= imageMaxPrompt &&
		utf8.RuneCountInString(req.Negative) <= imageMaxNegative && (fields["width"] == nil || imageDimensionOK(req.Width)) && (fields["height"] == nil || imageDimensionOK(req.Height)) &&
		req.Width <= 1536 && req.Height <= 1536 && req.Width*req.Height <= 1<<20 &&
		(req.Seed == nil || *req.Seed >= -1 && *req.Seed <= imageMaxSeed)
}

type generatedImage struct {
	review      string
	id, problem string
	png         []byte
}

func (out generatedImage) text() string {
	if out.problem != "" {
		return out.problem
	}
	return fmt.Sprintf("Generated PNG. Job %s. Authenticated output: /v1/images/%s/output", out.id, out.id) + out.review
}

func (g *nativeGateway) generate(ctx context.Context, args []byte) generatedImage {
	req, ok := toolInput(args)
	if !ok {
		return generatedImage{problem: "Invalid generate_image arguments. Check prompt, dimensions and seed."}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if ctx.Err() != nil {
		return generatedImage{problem: "Image request canceled."}
	}
	job, err := createImageJob(g.stateDir(), req)
	if err != nil {
		return generatedImage{problem: "Cannot queue image. Check the selected checkpoint and ComfyUI configuration."}
	}
	out := generatedImage{id: job.ID}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_, _ = cancelImageJob(g.stateDir(), job.ID)
			out.problem = "Image request canceled or timed out."
			return out
		case <-ticker.C:
			current, err := readImageJob(g.stateDir(), job.ID)
			if err != nil {
				continue
			} // transient replacement during a state change
			switch current.Phase {
			case "queued", "running":
				continue
			case "completed":
				data, kind := g.outputBytes(job.ID)
				if kind == "image/png" {
					out.png = cleanPNG(data)
				}
				if len(out.png) == 0 {
					out.problem = "No valid PNG output."
				} else {
					out.review = g.autoReview(ctx, job)
				}
			case "canceled":
				out.problem = "Image job canceled."
			default:
				out.problem = "Image job failed. Check local job status."
			}
			return out
		}
	}
}

func (g *nativeGateway) autoReview(ctx context.Context, job imageJob) string {
	started := time.Now()
	record := func(err error) {
		if !job.Portable || job.Workflow != waiID || ctx.Err() != nil {
			return
		}
		mode := job.advancedValue("review")
		f := fieldObservation{Actual: mode, Target: mode, Known: err == nil, Note: "最近的 MCP／对话绘图任务"}
		if err != nil {
			f.Failure = "自动审图失败：" + err.Error()
		}
		recordEvidence(g.stateDir(), "review", "", started, map[string]fieldObservation{"review": f})
	}
	if job.Advanced["review"] != "开" {
		record(nil)
		return ""
	}
	raw, _ := json.Marshal(map[string]string{"id": job.ID, "mode": "review", "prompt": job.Prompt})
	text, e := g.analyze(ctx, raw)
	record(e)
	if e != nil {
		text = "视觉模型未就绪或审图失败"
	}
	return "\n自动审图：" + text
}

// Re-encode only pixels: Comfy PNG ancillary chunks can contain workflow details.
func cleanPNG(data []byte) []byte {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > 1536 || cfg.Height > 1536 || cfg.Width*cfg.Height > 1<<20 {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	var buf bytes.Buffer
	if png.Encode(&buf, img) != nil {
		return nil
	}
	return buf.Bytes()
}

func supportedMCP(v string) bool {
	switch v {
	case "2025-03-26", "2025-06-18", "2025-11-25":
		return true
	}
	return false
}

func rpcID(raw json.RawMessage) string {
	var n int64
	var s string
	if len(raw) == 0 || len(raw) > 256 || string(raw) == "null" {
		return ""
	}
	if json.Unmarshal(raw, &n) == nil {
		return fmt.Sprint(n)
	}
	if json.Unmarshal(raw, &s) == nil {
		return ":" + s
	}
	return ""
}

func (g *nativeGateway) serveMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if len(r.Header.Values("Origin")) != 0 {
		gatewayError(w, 403, "Browser origins are not allowed.")
		return
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "application/json" {
		gatewayError(w, 415, "Expected application/json.")
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); len(r.Header.Values("MCP-Protocol-Version")) > 1 || v != "" && !supportedMCP(v) {
		gatewayError(w, 400, "Unsupported MCP protocol version.")
		return
	}
	session := r.Header.Get("Mcp-Session-Id")
	if len(r.Header.Values("Mcp-Session-Id")) > 1 || session != "" && !runID.MatchString(session) {
		gatewayError(w, 400, "Invalid session.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, imageMaxRequestBody))
	if err != nil {
		gatewayError(w, 413, "Invalid or oversized request.")
		return
	}
	var msg map[string]json.RawMessage
	var method string
	var id json.RawMessage
	fail := func(code int, message string) {
		imageJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
	}
	reply := func(result any) { imageJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "result": result}) }
	if !json.Valid(body) {
		fail(-32700, "Parse error")
		return
	}
	if !uniqueJSON(body) || json.Unmarshal(body, &msg) != nil || string(msg["jsonrpc"]) != `"2.0"` ||
		json.Unmarshal(msg["method"], &method) != nil || method == "" || msg["result"] != nil || msg["error"] != nil ||
		msg["id"] != nil && rpcID(msg["id"]) == "" {
		fail(-32600, "Invalid request")
		return
	}
	id = msg["id"]
	var params map[string]json.RawMessage
	valid := msg["params"] == nil || json.Unmarshal(msg["params"], &params) == nil && params != nil
	if id == nil {
		if request := rpcID(params["requestId"]); valid && method == "notifications/cancelled" && request != "" {
			if cancel, ok := g.mcpCalls.Load(session + "/" + request); ok {
				cancel.(context.CancelFunc)()
			}
		}
		w.WriteHeader(202)
		return
	}
	if !valid {
		fail(-32602, "Invalid params")
		return
	}
	switch method {
	case "initialize":
		var v string
		if json.Unmarshal(params["protocolVersion"], &v) != nil || v == "" {
			fail(-32602, "Missing protocolVersion")
			return
		}
		if !supportedMCP(v) {
			v = "2025-11-25"
		}
		sid, err := newImageID()
		if err != nil {
			fail(-32603, "Initialization failed")
			return
		}
		w.Header().Set("Mcp-Session-Id", sid)
		reply(map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": struct{}{}}, "serverInfo": map[string]string{"name": "native-images", "version": "1.0"}})
	case "ping":
		reply(struct{}{})
	case "tools/list":
		reply(map[string]any{"tools": []any{
			map[string]any{"name": imageFunction, "description": imageDescription, "inputSchema": imageSchema},
			map[string]any{"name": analyzeFunction, "description": analyzeDescription, "inputSchema": analyzeSchema},
		}})
	case "tools/call":
		var name string
		if json.Unmarshal(params["name"], &name) != nil || name != imageFunction && name != analyzeFunction {
			fail(-32602, "Unknown tool")
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		key := session + "/" + rpcID(id)
		if _, busy := g.mcpCalls.LoadOrStore(key, cancel); busy {
			fail(-32600, "Request already active")
			return
		}
		defer g.mcpCalls.Delete(key)
		if name == analyzeFunction {
			text, err := g.analyze(ctx, params["arguments"])
			if err != nil {
				text = err.Error()
			}
			reply(map[string]any{"isError": err != nil, "content": []any{map[string]string{"type": "text", "text": text}}})
			return
		}
		out := g.generate(ctx, params["arguments"])
		content := []any{map[string]string{"type": "text", "text": out.text()}}
		if out.problem == "" {
			if err := registerImageEcho(g.stateDir(), out.id, out.png); err != nil {
				content = append(content, map[string]string{"type": "text", "text": "Could not register the inline PNG. The authenticated output is still available."})
				reply(map[string]any{"isError": true, "content": content})
				return
			}
			content = append(content, map[string]string{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(out.png)})
		}
		reply(map[string]any{"isError": out.problem != "", "content": content})
	default:
		fail(-32601, "Method not found")
	}
}
