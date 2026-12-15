package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testProxy(t *testing.T, gateway http.HandlerFunc) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(gateway)
	t.Cleanup(upstream.Close)
	port := upstream.Listener.Addr().(*net.TCPAddr).Port
	proxy := httptest.NewServer(gatewayProxy(port))
	t.Cleanup(proxy.Close)
	return proxy
}

func TestGatewayRoutes(t *testing.T) {
	var calls atomic.Int32
	proxy := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !strings.HasPrefix(r.Host, "127.0.0.1:") {
			t.Errorf("gateway got Host %q", r.Host)
		}
		fmt.Fprint(w, r.Method+" "+r.RequestURI)
	})
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/v1/models", 200},
		{"POST", "/v1/chat/completions", 200},
		{"HEAD", "/v1/models", 404},
		{"POST", "/v1/models", 404},
		{"GET", "/v1/chat/completions", 404},
		{"GET", "/v1/models?extra=true", 404},
		{"GET", "/v1/models?", 404},
		{"GET", "/v1/models/", 404},
		{"GET", "/v1/%6dodels", 404},
		{"GET", "//v1/models", 404},
		{"GET", "/v1/other/../models", 404},
		{"GET", "/health", 404},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, proxy.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer test-key")
			client := proxy.Client()
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != tc.status || (tc.status == 200 && string(body) != tc.method+" "+tc.path) {
				t.Fatalf("got %d %q, want status %d", res.StatusCode, body, tc.status)
			}
		})
	}
	res, err := proxy.Client().Get(proxy.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || calls.Load() != 3 {
		t.Fatalf("unauthenticated status %d, gateway calls %d", res.StatusCode, calls.Load())
	}
}

func TestGatewayRedirectBlocked(t *testing.T) {
	proxy := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/private", http.StatusTemporaryRedirect)
	})
	client := proxy.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Get(proxy.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadGateway || res.Header.Get("Location") != "" {
		t.Fatalf("got %d with Location %q", res.StatusCode, res.Header.Get("Location"))
	}
}

func TestGatewayStreamsSSE(t *testing.T) {
	const payload = `{"stream":true}`
	release := make(chan struct{})
	proxy := testProxy(t, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != payload || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("gateway got body %q, Content-Type %q, error %v", body, r.Header.Get("Content-Type"), err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			fmt.Fprint(w, "data: [DONE]\n\n")
		case <-r.Context().Done():
		}
	})
	client := proxy.Client()
	client.Timeout = 5 * time.Second
	req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	first, err := reader.ReadString('\n')
	if err != nil || first != "data: first\n" || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("first event %q, Content-Type %q, error %v", first, res.Header.Get("Content-Type"), err)
	}
	close(release)
	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != "\ndata: [DONE]\n\n" {
		t.Fatalf("remaining stream %q, error %v", rest, err)
	}
}
