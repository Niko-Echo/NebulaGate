package main

import "regexp"

var panelOrdinal = regexp.MustCompile(`(?i)(?:\b(?:panel|column)\s*#?\s*([123])\b|第\s*([123一二三])\s*列)`)

// Only use unambiguous numbered evidence, never infer from hair or a pose.
func explicitPanel(reason string) int {
	n := 0
	for _, m := range panelOrdinal.FindAllStringSubmatch(reason, -1) {
		k := map[string]int{"1": 1, "2": 2, "3": 3, "一": 1, "二": 2, "三": 3}[m[1]+m[2]]
		if n != 0 && k != n {
			return 0
		}
		n = k
	}
	return n
}
