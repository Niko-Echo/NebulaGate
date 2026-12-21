package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Exercise the real proxy through TLS without a tailnet, credentials or model.
func TestWakeTLSProxy(t *testing.T) {
	const chat = `{"model":"fixture","stream":true,"messages":[{"role":"user","content":"fixture"}]}`
	const beat = ": nebulagate loading stage_percent=25 elapsed=2s\n\n"
	const ready = ": nebulagate ready stage_percent=100\n\ndata: [DONE]\n\n"
	for _, which := range []string{"stream", "before", "after", "chunked", "cancel"} {
		t.Run(which, func(t *testing.T) {
			release, canceled := make(chan struct{}), make(chan struct{})
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != chat || r.RequestURI != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("request contract changed")
				}
				if which == "chunked" {
					if r.ContentLength != -1 || len(r.TransferEncoding) == 0 {
						t.Error("unexpected re-framing")
					}
					w.WriteHeader(400)
					return
				}
				if r.ContentLength != int64(len(chat)) {
					t.Error("lost content length")
				}
				if which == "before" {
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, beat)
				w.(http.Flusher).Flush()
				select {
				case <-release:
					if which == "after" {
						panic(http.ErrAbortHandler)
					}
					fmt.Fprint(w, ready)
				case <-r.Context().Done():
					close(canceled)
				}
			}))
			defer gateway.Close()
			share := httptest.NewUnstartedServer(gatewayProxy(gateway.Listener.Addr().(*net.TCPAddr).Port))
			share.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
			share.Config.ReadHeaderTimeout = 10 * time.Second
			share.Config.IdleTimeout = 2 * time.Minute
			share.StartTLS()
			defer share.Close()
			client := share.Client()
			client.Timeout = 5 * time.Second
			var body io.Reader = strings.NewReader(chat)
			if which == "chunked" {
				body = io.NopCloser(body)
			}
			req, err := http.NewRequest("POST", share.URL+"/v1/chat/completions", body)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer fixture")
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 {
				t.Fatal("TLS missing")
			}
			if which == "before" || which == "chunked" {
				want := 502
				if which == "chunked" {
					want = 400
				}
				if resp.StatusCode != want {
					t.Fatal(resp.StatusCode)
				}
				return
			}
			reader := bufio.NewReader(resp.Body)
			first := make([]byte, len(beat))
			if _, err := io.ReadFull(reader, first); err != nil || string(first) != beat || resp.StatusCode != 200 {
				t.Fatal("heartbeat not flushed", err)
			}
			if which == "cancel" {
				resp.Body.Close()
				select {
				case <-canceled:
				case <-time.After(3 * time.Second):
					t.Fatal("disconnect not propagated")
				}
				return
			}
			close(release)
			rest, err := io.ReadAll(reader)
			if which == "after" {
				if err == nil || len(rest) != 0 {
					t.Fatal("aborted response looked complete")
				}
				return
			}
			if err != nil || string(rest) != ready {
				t.Fatal("stream changed", err)
			}
		})
	}
}
