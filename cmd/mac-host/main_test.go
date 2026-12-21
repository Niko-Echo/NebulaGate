package main

import (
	"context"
	"io"
	"native-launcher/internal/remote"
	"net/http"
	"strings"
	"testing"
)

type mock func(*http.Request) (*http.Response, error)

func (m mock) RoundTrip(r *http.Request) (*http.Response, error) { return m(r) }
func TestMac(t *testing.T) {
	old := client
	defer func() { client = old }()
	n := 0
	client = &http.Client{Transport: mock(func(r *http.Request) (*http.Response, error) {
		b := `{"models":[{"name":"local"},{"name":"other","remote_host":"remote"}]}`
		if r.URL.Path == "/api/generate" {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), []string{`"keep_alive":"30m"`, `"keep_alive":0`}[n]) {
				t.Fatal(string(raw))
			}
			n++
			b = `{"done":true}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b))}, nil
	})}
	for _, a := range []string{"load", "unload"} {
		if _, e := handler(context.Background(), remote.Action{Action: a, Model: "local"}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := handler(context.Background(), remote.Action{Action: "load", Model: "other"}); e == nil || n != 2 {
		t.Fatal(n)
	}
	if _, e := handler(context.Background(), remote.Action{Action: "resume_wake", Model: "local"}); e == nil || n != 2 {
		t.Fatal("Windows-only action reached Mac")
	}
}
