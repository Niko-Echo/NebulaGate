package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"native-launcher/internal/remote"
	"net/http"
	"os"
	"slices"
	"time"
)

var client = &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 120 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

const endpoint = "http://127.0.0.1:11434/api/"

func call(ctx context.Context, path string, payload any, out any) error {
	method := "GET"
	var body io.Reader
	if payload != nil {
		method = "POST"
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	r, e := http.NewRequestWithContext(ctx, method, endpoint+path, body)
	if e != nil {
		return e
	}
	r.Header.Set("Content-Type", "application/json")
	resp, e := client.Do(r)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("backend unavailable")
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}
func handler(ctx context.Context, a remote.Action) (remote.State, error) {
	if a.Action != "status" && a.Action != "load" && a.Action != "unload" {
		return remote.State{}, errors.New("unsupported action")
	}
	s := remote.State{Host: "Mac · Ollama", Phase: "已连接", Models: []string{}}
	for _, p := range []string{"tags", "ps"} {
		var list struct {
			Models []struct {
				Name   string
				Remote string `json:"remote_host"`
			}
		}
		if e := call(ctx, p, nil, &list); e != nil {
			return s, e
		}
		for _, m := range list.Models {
			if m.Remote != "" || m.Name == "" {
				continue
			}
			if p == "tags" {
				s.Models = append(s.Models, m.Name)
			} else {
				s.Running = append(s.Running, m.Name)
			}
		}
	}
	if a.Action != "status" {
		if !slices.Contains(s.Models, a.Model) || a.Action == "unload" && !slices.Contains(s.Running, a.Model) {
			return s, errors.New("not installed")
		}
		var ttl any = "30m"
		if a.Action == "unload" {
			ttl = 0
		}
		var result struct{ Done bool }
		if e := call(ctx, "generate", map[string]any{"model": a.Model, "stream": false, "keep_alive": ttl}, &result); e != nil || !result.Done {
			return s, errors.New("failed")
		}
		return handler(ctx, remote.Action{Action: "status"})
	}
	s.CanLoad = len(s.Models) > 0
	s.CanUnload = len(s.Running) > 0
	return s, nil
}
func main() {
	k := os.Getenv("NEBULAGATE_CONTROL_TOKEN")
	if len(bytes.TrimSpace([]byte(k))) < 32 {
		fmt.Println("NEBULAGATE_CONTROL_TOKEN required")
		os.Exit(1)
	}
	stop, e := remote.Start(k, handler)
	if e != nil {
		panic(e)
	}
	defer stop()
	fmt.Println("NebulaGate · http://127.0.0.1:47836")
	for {
		time.Sleep(time.Hour)
	}
}
