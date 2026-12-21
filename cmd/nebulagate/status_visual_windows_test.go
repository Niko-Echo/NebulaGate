package main

import "testing"

func TestVisualReadyExclusive(t *testing.T) {
	for _, c := range []struct {
		phase, state, glyph string
		progress            int
	}{
		{"ready", "", "dot", 100}, {"ready", "", "dot", 0}, {"stopped", "standby", "ring", 0}, {"stopped", "paused_manual", "pause", 0}, {"stopped", "paused_game", "pause", 0}, {"stopped", "cooling", "pause", 0}, {"stopped", "off", "ring", 0}, {"on_demand", "", "ring", 0}, {"failed", "standby", "dot", 0}, {"generating", "", "dot", 0}, {"stopped", "standby", "dot", 25},
	} {
		v := modelVisual(c.phase, c.state, c.progress)
		if v.glyph != c.glyph || (v.mainFG == greenColor) != (c.phase == "ready") || (v.dotColor == greenColor) != (c.phase == "ready") {
			t.Fatalf("%+v: %+v", c, v)
		}
		if c.state == "standby" && c.phase == "stopped" && c.progress == 0 && (v.mainFG != secondaryColor || v.subFG != rgb(147, 197, 253)) {
			t.Fatal(v)
		}
	}
}
