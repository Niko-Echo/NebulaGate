package remote

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

//go:embed panel.html
var page []byte

type State struct {
	WakeMode           string `json:"wake_mode,omitempty"`
	WakeState          string `json:"wake_state,omitempty"`
	WakeStage          string `json:"wake_stage,omitempty"`
	WakePercent        int    `json:"wake_percent,omitempty"`
	WakeElapsed        int    `json:"wake_elapsed,omitempty"`
	WakeWaiting        int    `json:"wake_waiting,omitempty"`
	CanResume          bool   `json:"can_resume,omitempty"`
	Host               string
	Phase              string
	Models             []string
	Running            []string
	CanLoad, CanUnload bool
}
type Action struct{ Action, Model string }
type Handler func(context.Context, Action) (State, error)

func Router(key string, h Handler) http.Handler {
	var active atomic.Bool
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'")
		if r.URL.Path == "/" && r.Method == "GET" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(page)
			return
		}
		if r.Method != "POST" || r.URL.Path != "/control/v1" {
			w.WriteHeader(404)
			return
		}
		if len(key) < 32 || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
			w.WriteHeader(401)
			return
		}
		var a Action
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		d.DisallowUnknownFields()
		if d.Decode(&a) != nil || d.Decode(new(any)) != io.EOF || (a.Action != "load" && a.Action != "unload" && a.Action != "status" && a.Action != "resume_wake") || len(a.Model) > 256 {
			w.WriteHeader(400)
			return
		}
		if !active.CompareAndSwap(false, true) {
			w.WriteHeader(409)
			return
		}
		defer active.Store(false)
		s, e := h(r.Context(), a)
		if e != nil {
			w.WriteHeader(409)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(s)
	})
}
func Start(key string, h Handler) (func(), error) {
	key = strings.TrimSpace(key)
	if len(key) < 32 {
		return func() {}, nil
	}
	l, e := net.Listen("tcp4", "127.0.0.1:47836")
	if e != nil {
		return func() {}, e
	}
	srv := &http.Server{Handler: Router(key, h), ReadTimeout: 5 * time.Second, WriteTimeout: 150 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	go srv.Serve(l)
	return func() { srv.Close() }, nil
}
