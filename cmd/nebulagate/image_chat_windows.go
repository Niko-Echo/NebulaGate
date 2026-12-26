package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const imageChatHeader = "X-Native-Image-Tool"
const chatLimit = 8 << 20

// Only inject for a fresh user turn. Any client tool contract or tool history
// belongs to the client, even when it uses a prefixed MCP tool name.
func chatCandidate(body []byte) (map[string]json.RawMessage, string, bool, bool) {
	var req map[string]json.RawMessage
	var model string
	var stream bool
	var turns []map[string]json.RawMessage
	if !uniqueJSON(body) || json.Unmarshal(body, &req) != nil ||
		json.Unmarshal(req["model"], &model) != nil || model == "" ||
		json.Unmarshal(req["messages"], &turns) != nil || len(turns) == 0 ||
		req["stream"] != nil && json.Unmarshal(req["stream"], &stream) != nil ||
		req["n"] != nil && string(req["n"]) != "1" {
		return nil, "", false, false
	}
	for _, k := range []string{"tools", "tool_choice", "parallel_tool_calls", "functions", "function_call", "response_format", "grammar"} {
		if req[k] != nil {
			return nil, "", false, false
		}
	}
	for _, turn := range turns {
		if turn["tool_calls"] != nil || turn["function_call"] != nil || turn["tool_call_id"] != nil ||
			string(turn["role"]) == `"tool"` || string(turn["role"]) == `"function"` {
			return nil, "", false, false
		}
	}
	return req, model, stream, string(turns[len(turns)-1]["role"]) == `"user"`
}

func (g *nativeGateway) imageChat(w http.ResponseWriter, r *http.Request, port int, key string, release func()) bool {
	opt := r.Header.Values(imageChatHeader)
	if len(opt) == 0 && g.imageModel == "" || len(opt) > 0 && (len(opt) != 1 || opt[0] != "1") ||
		r.ContentLength > chatLimit || r.Header.Get("Content-Encoding") != "" {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, chatLimit+1))
	if err != nil || int64(len(body)) != r.ContentLength {
		gatewayError(w, 400, "Invalid chat body.")
		return true
	}
	req, model, stream, ok := chatCandidate(body)
	if !ok || len(opt) == 0 && model != g.imageModel {
		r.Body = io.NopCloser(bytes.NewReader(body))
		return false
	}
	description, schema := g.imageContract()
	req["tools"], _ = json.Marshal([]any{map[string]any{"type": "function", "function": map[string]any{
		"name": imageFunction, "description": description, "parameters": schema,
	}}})
	req["tool_choice"] = json.RawMessage(`"auto"`)
	payload, _ := json.Marshal(req)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	up, _ := http.NewRequestWithContext(ctx, "POST", "http://"+loopback+":"+strconv.Itoa(port)+"/v1/chat/completions", bytes.NewReader(payload))
	up.Header.Set("Content-Type", "application/json")
	up.Header.Set("Authorization", "Bearer "+key)
	resp, err := g.transport.RoundTrip(up)
	if err != nil {
		recordThinking(r, http.StatusBadGateway)
		gatewayError(w, 502, "Chat backend unavailable.")
		return true
	}
	defer resp.Body.Close()
	recordThinking(r, resp.StatusCode)
	if resp.StatusCode != 200 {
		gatewayError(w, 502, "Chat backend rejected tool request.")
		return true
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	data, err := io.ReadAll(io.LimitReader(resp.Body, chatLimit+1))
	if err != nil || len(data) > chatLimit || stream && ct != "text/event-stream" || !stream && ct != "application/json" {
		gatewayError(w, 502, "Invalid chat response.")
		return true
	}
	// Never commit partial tool deltas. A truncated stream, extra choice or
	// ambiguous terminal frame must not cause a side effect.
	args, valid := chatToolCall(data, stream)
	if !valid {
		gatewayError(w, 502, "Invalid or incomplete chat completion.")
		return true
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", ct)
	if args == "" {
		_, _ = w.Write(data)
		return true
	}
	// The image supervisor may require exclusive access to the model.
	release()
	out := g.chatImageResult(w, r.Context(), stream, args)
	text := out.text()
	if len(out.png) != 0 {
		text += "\n\n![Generated image](data:image/png;base64," + base64.StdEncoding.EncodeToString(out.png) + ")"
	}
	writeChatResult(w, model, text, stream)
	return true
}

func (g *nativeGateway) chatImageResult(w http.ResponseWriter, ctx context.Context, stream bool, args string) generatedImage {
	if !stream {
		return g.generate(ctx, []byte(args))
	}
	// A model transition and Comfy startup can take longer than a client's
	// idle timeout. Comments carry no partial assistant content or tool calls.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan generatedImage, 1)
	go func() { result <- g.generate(ctx, []byte(args)) }()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case out := <-result:
			return out
		case <-tick.C:
			if _, err := io.WriteString(w, ": generating\n\n"); err != nil || http.NewResponseController(w).Flush() != nil {
				cancel()
				return <-result
			}
		}
	}
}

type chatCall struct {
	id, name, kind, finish string
	args                   strings.Builder
}

func (c *chatCall) frame(raw []byte, stream bool) bool {
	var frame map[string]json.RawMessage
	var choices []map[string]json.RawMessage
	if !uniqueJSON(raw) || json.Unmarshal(raw, &frame) != nil || frame["error"] != nil ||
		json.Unmarshal(frame["choices"], &choices) != nil {
		return false
	}
	if len(choices) == 0 {
		return stream && frame["usage"] != nil
	}
	if len(choices) != 1 || c.finish != "" {
		return false
	}
	choice := choices[0]
	if idx := choice["index"]; idx != nil && string(idx) != "0" {
		return false
	}
	if finish := choice["finish_reason"]; finish != nil && json.Unmarshal(finish, &c.finish) != nil {
		return false
	}
	field := "message"
	if stream {
		field = "delta"
	}
	var msg map[string]json.RawMessage
	if json.Unmarshal(choice[field], &msg) != nil || msg == nil || msg["function_call"] != nil && string(msg["function_call"]) != "null" {
		return false
	}
	if role := msg["role"]; role != nil && string(role) != `"assistant"` || !stream && role == nil {
		return false
	}
	if msg["tool_calls"] == nil || string(msg["tool_calls"]) == "null" {
		return true
	}
	var calls []map[string]json.RawMessage
	if json.Unmarshal(msg["tool_calls"], &calls) != nil || len(calls) > 1 {
		return false
	}
	if len(calls) == 0 {
		return true
	}
	call := calls[0]
	if idx := call["index"]; (stream || idx != nil) && string(idx) != "0" {
		return false
	}
	var fn map[string]json.RawMessage
	if json.Unmarshal(call["function"], &fn) != nil || fn == nil {
		return false
	}
	for _, v := range []struct {
		raw json.RawMessage
		dst *string
		max int
	}{
		{call["id"], &c.id, 256}, {call["type"], &c.kind, 32}, {fn["name"], &c.name, 128},
	} {
		if v.raw == nil {
			continue
		}
		var part string
		if json.Unmarshal(v.raw, &part) != nil || len(*v.dst)+len(part) > v.max || v.dst == &c.id && c.id != "" && part != "" {
			return false
		}
		*v.dst += part
	}
	if raw := fn["arguments"]; raw != nil {
		var part string
		if json.Unmarshal(raw, &part) != nil || c.args.Len()+len(part) > imageMaxRequestBody {
			return false
		}
		c.args.WriteString(part)
	}
	return true
}

func chatToolCall(data []byte, stream bool) (string, bool) {
	var c chatCall
	if !stream {
		if !c.frame(data, false) {
			return "", false
		}
	} else {
		done, pending := false, false
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			line = bytes.TrimSuffix(line, []byte("\r"))
			if len(line) == 0 {
				pending = false
				continue
			}
			if line[0] == ':' {
				continue
			}
			if pending || done || !bytes.HasPrefix(line, []byte("data:")) {
				return "", false
			}
			pending = true
			raw := bytes.TrimSpace(line[5:])
			if string(raw) == "[DONE]" {
				done = true
				continue
			}
			if !c.frame(raw, true) {
				return "", false
			}
		}
		if !done || pending {
			return "", false
		}
	}
	if c.finish == "tool_calls" {
		return c.args.String(), c.name == imageFunction && c.kind == "function" && c.id != "" && c.args.Len() != 0
	}
	return "", c.finish != "" && c.name == "" && c.id == "" && c.kind == "" && c.args.Len() == 0
}

func writeChatResult(w http.ResponseWriter, model, text string, stream bool) {
	id, _ := newImageID()
	created := time.Now().Unix()
	send := func(message map[string]string, finish any) {
		obj, field := "chat.completion", "message"
		if stream {
			obj, field = "chat.completion.chunk", "delta"
		}
		data, _ := json.Marshal(map[string]any{"id": "chatcmpl-" + id, "model": model, "created": created, "object": obj,
			"choices": []any{map[string]any{"index": 0, field: message, "finish_reason": finish}}})
		if stream {
			fmt.Fprintf(w, "data: %s\n\n", data)
		} else {
			_, _ = w.Write(data)
		}
	}
	if !stream {
		send(map[string]string{"role": "assistant", "content": text}, "stop")
		return
	}
	send(map[string]string{"role": "assistant"}, nil)
	for len(text) > 0 {
		n := min(len(text), 16384)
		send(map[string]string{"content": text[:n]}, nil)
		text = text[n:]
	}
	send(map[string]string{}, "stop")
	io.WriteString(w, "data: [DONE]\n\n")
}
