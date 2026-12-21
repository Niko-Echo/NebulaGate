package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestUnionArguments(t *testing.T) {
	const base = `{"prompt":"mountains","mode":"single","reference_id":"0123456789abcdef0123456789abcdef"`
	_, o, ok := toolInput([]byte(base + `,"controlnet":"canny"}`))
	if !ok || o.control == nil || *o.control != (cannyControl{.65, .8}) {
		t.Fatal(o.invalid)
	}
	for _, extra := range []string{`,"controlnet_strength":0`, `,"controlnet_strength":1.1`, `,"controlnet_end":0.99`, `,"controlnet_end":null`, `,"reference_guidance":true,"reference_scope":"both"`, `,"edit_id":"0123456789abcdef0123456789abcdef"`, `,"controlnet_id":"file"`, `,"controlnet":"canny"`} {
		if _, _, ok := toolInput([]byte(base + `,"controlnet":"canny"` + extra + `}`)); ok {
			t.Fatal(extra)
		}
	}
	for _, raw := range []string{base + `,"controlnet_end":0.7,"reference_scope":"both"}`, base + `,"controlnet":"depth"}`, `{"prompt":"lake","mode":"single","controlnet":"canny"}`, strings.Replace(base, "single", "three_view", 1) + `,"controlnet":"canny"}`} {
		if _, _, ok := toolInput([]byte(raw)); ok {
			t.Fatal(raw)
		}
	}
	if _, o, ok := toolInput([]byte(`{"prompt":"lake"}`)); !ok || o.control != nil {
		t.Fatal("must default off")
	}
}

func TestUnionConditioning(t *testing.T) {
	root := t.TempDir()
	if openUnion(root) != nil {
		t.Fatal("missing weight")
	}
	if err := os.Mkdir(filepath.Join(root, "input"), 0700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/object_info/")
		required := map[string]any{"image": []string{"IMAGE"}}
		if name == "ControlNetLoader" {
			required["control_net_name"] = []any{[]string{unionFile}}
		}
		if name == "SetUnionControlNetType" {
			required["type"] = []any{"COMBO", map[string]any{"options": []string{unionType}}}
		}
		json.NewEncoder(w).Encode(map[string]any{name: map[string]any{"input": map[string]any{"required": required}}})
	}))
	defer server.Close()
	c := &comfyClient{base: server.URL, client: server.Client()}
	job := imageJob{Portable: true, Workflow: waiID, Width: 832, Height: 1216}
	tpl, err := (imageConfig{portable: true}).template(waiID)
	if err != nil {
		t.Fatal(err)
	}
	graph := applyImageFields(tpl, job)
	in := graph["5"].Inputs
	in["positive"] = []any{"regionMerge", 0}
	neg := in["negative"]
	ref := referenceInput{png: []byte("fixture"), control: &cannyControl{.65, .8}}
	if status := applyCanny(context.Background(), c, root, ref, graph, &job); !strings.HasPrefix(status, cannyApplied) {
		t.Fatal(status)
	}
	applied := graph["cnApply"].Inputs
	if !reflect.DeepEqual(applied["positive"], []any{"regionMerge", 0}) || !reflect.DeepEqual(applied["negative"], neg) || !reflect.DeepEqual(in["negative"], []any{"cnApply", 1}) || graph["cnType"].Inputs["type"] != unionType {
		t.Fatal(graph)
	}
	server.Close()
	plain := applyImageFields(tpl, job)
	if status := applyCanny(context.Background(), c, root, ref, plain, &job); !strings.HasPrefix(status, cannyFallback) || plain["cnApply"].Inputs != nil {
		t.Fatal(status)
	}
}
