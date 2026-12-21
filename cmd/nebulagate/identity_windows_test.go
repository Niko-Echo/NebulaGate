package main

import (
	"strings"
	"testing"
)

func TestIdentityPrefix(t *testing.T) {
	for i := 1; i <= 3; i++ {
		p, n := viewTags(imageRequest{view: i, Prompt: "adult woman, black jacket, waist-length black hair, charcoal pleated skirt", waiStyle: "soft_muted"})
		if !strings.Contains(n, "uncolored lineart") || !strings.Contains(p, "black jacket") || strings.Index(p, "black jacket") > strings.Index(p, "full body") {
			t.Fatal(p, n)
		}
		_, n = viewTags(imageRequest{view: i, Prompt: "monochrome, sketch", waiStyle: "soft_muted"})
		if strings.Contains(n, "uncolored lineart") {
			t.Fatal(n)
		}
	}
}
