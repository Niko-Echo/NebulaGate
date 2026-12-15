package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Identify the installed text-only Strata preset from the managed run, not
// from the client-supplied model alias.
const miaomiaoTextModel = "qwen4-35b-a3b-custom-qwen4-uncensored-xl-miaomiao-neural-mtp"

const imageEchoChatLimit = 32 << 20

func imageEchoDir(state string) string {
	return filepath.Join(imagesDirFor(state), "mcp-echoes")
}

// Index the PNG sent by MCP (after re-encoding), never the original Comfy
// file. Direct lookup survives restarts without loading or scanning history.
func registerImageEcho(state, job string, png []byte) error {
	sum := sha256.Sum256(png)
	dir := imageEchoDir(state)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, hex.EncodeToString(sum[:])), []byte(job))
}

func imageEchoJob(state, uri string) string {
	prefix, encoded, ok := strings.Cut(uri, ",")
	if !ok || !strings.EqualFold(prefix, "data:image/png;base64") {
		return ""
	}
	encoding := base64.RawStdEncoding.Strict()
	if pad := strings.IndexByte(encoded, '='); pad >= 0 {
		if len(encoded)-pad > 2 {
			return ""
		}
		encoding = base64.StdEncoding.Strict()
	}
	decoded := base64.NewDecoder(encoding, strings.NewReader(encoded))
	var sig [8]byte
	if _, err := io.ReadFull(decoded, sig[:]); err != nil || string(sig[:]) != "\x89PNG\r\n\x1a\n" {
		return ""
	}
	h := sha256.New()
	h.Write(sig[:])
	if _, err := io.Copy(h, decoded); err != nil {
		return ""
	}
	f, err := os.Open(filepath.Join(imageEchoDir(state), hex.EncodeToString(h.Sum(nil))))
	if err != nil {
		return ""
	}
	defer f.Close()
	job, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || !imageJobID.Match(job) {
		return ""
	}
	return string(job)
}

// Rewrite only OpenAI image_url content parts and keep the rest of the chat
// envelope, including tool data and future fields.
func replaceImageEchoes(state string, body []byte) []byte {
	var req map[string]json.RawMessage
	var messages []json.RawMessage
	if json.Unmarshal(body, &req) != nil || json.Unmarshal(req["messages"], &messages) != nil {
		return body
	}
	changed := false
	for i, raw := range messages {
		var message map[string]json.RawMessage
		var parts []json.RawMessage
		if json.Unmarshal(raw, &message) != nil || json.Unmarshal(message["content"], &parts) != nil {
			continue
		}
		messageChanged := false
		for j, raw := range parts {
			var part map[string]json.RawMessage
			var kind, uri string
			if json.Unmarshal(raw, &part) != nil || json.Unmarshal(part["type"], &kind) != nil || kind != "image_url" {
				continue
			}
			if json.Unmarshal(part["image_url"], &uri) != nil {
				var image struct{ URL string }
				if json.Unmarshal(part["image_url"], &image) != nil {
					continue
				}
				uri = image.URL
			}
			if id := imageEchoJob(state, uri); id != "" {
				parts[j], _ = json.Marshal(map[string]string{"type": "text", "text": (generatedImage{id: id}).text()})
				messageChanged = true
			}
		}
		if messageChanged {
			message["content"], _ = json.Marshal(parts)
			messages[i], _ = json.Marshal(message)
			changed = true
		}
	}
	// Never normalize ambiguous objects as a side effect of an image match.
	if !changed || !uniqueJSON(body) {
		return body
	}
	req["messages"], _ = json.Marshal(messages)
	rewritten, _ := json.Marshal(req)
	return rewritten
}

func (g *nativeGateway) rewriteImageEchoes(w http.ResponseWriter, r *http.Request) bool {
	// Keep large/encoded requests on the ordinary proxy path. The decoded
	// PNG is hashed incrementally; chat inspection is bounded per request.
	if r.ContentLength > imageEchoChatLimit || r.ContentLength == 0 || r.Header.Get("Content-Encoding") != "" {
		return true
	}
	body := make([]byte, int(r.ContentLength))
	if _, err := io.ReadFull(r.Body, body); err != nil {
		gatewayError(w, http.StatusBadRequest, "Invalid chat body.")
		return false
	}
	r.Body.Close()
	body = replaceImageEchoes(g.stateDir(), body)
	body = g.thinkingDefault(r, body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return true
}
