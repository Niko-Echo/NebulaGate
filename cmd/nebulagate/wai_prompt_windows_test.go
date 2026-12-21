package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWAIPromptConflicts(t *testing.T) {
	for _, tc := range []struct{ prompt, negative, wantPrompt, wantNegative string }{
		{"1girl, black hair, red coat, three views side by side front side back, NOT white hair", "multiple characters, (black_hair:1.1), bad hands",
			"1girl, black hair, red coat, three views side by side, front view, side view, back view", "bad hands, white hair"},
		{"1boy, character turnaround, front, side, back, (silver hair:1.2), green eyes", "(multiple characters:1.2), blue eyes, silver_hair, multiple views",
			"1boy, character turnaround, front view, side view, back view, (silver hair:1.2), green eyes", "blue eyes"},
		{"1girl, white hair, dark coat, NOT white hair", "white hair, long hair", "1girl, white hair, dark coat", "long hair"},
		{"1girl, silver hair, <lora:dress:1>, (red, blue)", "multiple characters, white hair, red", "1girl, silver hair, <lora:dress:1>, (red, blue)", "multiple characters, white hair, red"},
		{"2girls, black hair, sitting beside a white horse, forest, from below", "multiple views, white hair, horse", "2girls, black hair, sitting beside a white horse, forest, from below", "multiple views, white hair, horse"},
		{"NOT white hair", "bad hands", "NOT white hair", "bad hands"},
		{"black hair, (custom, NOT white hair", "black hair", "black hair, (custom, NOT white hair", "black hair"},
	} {
		p, n := reconcileWAITags(tc.prompt, tc.negative)
		if p != tc.wantPrompt || n != tc.wantNegative {
			t.Errorf("reconcile(%q, %q) = %q, %q; want %q, %q", tc.prompt, tc.negative, p, n, tc.wantPrompt, tc.wantNegative)
		}
	}
}

func TestWAIOnlyToolJobsNormalize(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{waiID, "other"} {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), waiTemplate, 0600); err != nil {
			t.Fatal(err)
		}
	}
	req := imageRequest{Workflow: waiID, Prompt: "lake, NOT white hair", Negative: "lake", Width: 800, Height: 800}
	cfg := imageConfig{Workflows: dir}
	for _, name := range []string{waiID, "other"} {
		for _, tool := range []bool{true, false} {
			req.Workflow, req.waiTool = name, tool
			job, err := validateImageRequest(cfg, req)
			if err != nil {
				t.Fatal(err)
			}
			if name == waiID && tool {
				if job.Prompt != "lake" || job.Negative != "white hair" {
					t.Fatal("WAI tool did not reconcile")
				}
			} else if job.Prompt != req.Prompt || job.Negative != req.Negative {
				t.Fatal("legacy HTTP input or other workflow altered")
			}
		}
	}
	cfg = portableConfig()
	cfg.advanced = presetValues(true, "长篇创作")
	cfg.advanced["positive"] = "best quality, (white_hair:1.1)"
	cfg.advanced["negative"] = "lake, blur"
	req.Workflow, req.waiTool, req.Negative = waiID, true, "bad hands"
	job, err := validateImageRequest(cfg, req)
	if err != nil || job.Prompt != "best quality, lake" || job.Negative != "blur, bad hands, white hair" {
		t.Fatalf("call tags should override only matching preset tags: %q / %q (%v)", job.Prompt, job.Negative, err)
	}
}

func TestWAIReviewArguments(t *testing.T) {
	for _, opt := range []string{`"review":"true"`, `"review":null`, `"requirements":" "`, `"requirements":null`, `"requirements":5`,
		`"requirements":"` + strings.Repeat("甲", imageMaxPrompt+1) + `"`, `"workflow":"other"`, `"redraws":100`} {
		if _, _, ok := toolInput([]byte(`{"prompt":"lake",` + opt + `}`)); ok {
			t.Errorf("accepted invalid option: %.100s", opt)
		}
	}
	good := json.RawMessage(`{"prompt":"lake","review":false,"requirements":"rainy lake"}`)
	if _, opt, ok := toolInput(good); !ok || opt.enabled == nil || *opt.enabled || opt.requirements != "rainy lake" {
		t.Fatal("explicit opt-out lost")
	}
}

func TestWAIStyleSameSeed(t *testing.T) {
	cfg := portableConfig()
	const args = `{"prompt":"solo, (green_hair:1.1), amber eyes, gold trim on cuffs, front view","negative":"glowing eyes","seed":123,"requirements":"  正面，袖口金边，不要发光眼。  "`
	makeJob := func(extra string) imageJob {
		t.Helper()
		req, opt, ok := toolInput([]byte(args + extra + "}"))
		if !ok || opt.requirements != "  正面，袖口金边，不要发光眼。  " {
			t.Fatal("tool input or original requirements lost")
		}
		req.waiTool = true
		job, err := validateImageRequest(cfg, req)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	a, b := makeJob(""), makeJob(`,"style":"soft_muted"`)
	if a.Seed != 123 || a.Seed != b.Seed || a.Width != b.Width || a.Height != b.Height || a.Checkpoint != b.Checkpoint ||
		a.Negative != "glowing eyes" || a.Negative != b.Negative ||
		a.Prompt != "solo, (green_hair:1.1), amber eyes, gold trim on cuffs, front view" ||
		b.Prompt != a.Prompt+", fine lineart, soft shading, muted colors" {
		t.Fatalf("unexpected A/B: %+v / %+v", a, b)
	}
	for _, bad := range []string{`""`, `null`, `true`, `"unknown"`} {
		if _, _, ok := toolInput([]byte(args + `,"style":` + bad + `}`)); ok {
			t.Errorf("invalid style accepted: %s", bad)
		}
	}
}

func TestWAIStyleRespectsTags(t *testing.T) {
	for _, tc := range []struct{ prompt, negative, suffix string }{
		{"(bold_lines:1.3), cel-shading, vivid colors", "", ""},
		{"solo, (thick outlines, neon hair)", "flat color", ""},
		{"lake", "fine_lineart, (soft shading:1.2), muted colors", ""},
		{"portrait, high saturation", "", ", fine lineart, soft shading"},
		{"portrait, soft shading", "muted colors", ", fine lineart"},
		{"portrait, (unclosed", "", ""},
		{strings.Repeat("甲", imageMaxPrompt), "", ""},
	} {
		got := softMutedWAITags(tc.prompt, tc.negative)
		if got != tc.prompt+tc.suffix || softMutedWAITags(got, tc.negative) != got {
			t.Errorf("style conflict or duplicate: %.150s", got)
		}
	}
}
