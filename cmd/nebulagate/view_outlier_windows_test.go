package main

import "testing"

func TestPanelEvidence(t *testing.T) {
	for s, w := range map[string]int{"The back view in panel 3 displays a completely recolored grey outfit": 3, "Column 2": 2, "panel 1 vs panel 3": 0, "第三列": 3, "unrelated #3": 0, "column 34": 0} {
		if explicitPanel(s) != w {
			t.Fatal(s)
		}
	}
}
