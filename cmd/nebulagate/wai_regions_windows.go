package main

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxImageRegions       = 3
	maxRegionTagRunes     = 320
	maxRegionTagItems     = 24
	defaultRegionStrength = 0.8
	minRegionStrength     = 0.3
	maxRegionStrength     = 1.2
)

type imageRegion struct {
	Area     string  `json:"area"`
	Tags     string  `json:"tags"`
	Strength float64 `json:"strength,omitempty"`
	Prompt   string  `json:"prompt,omitempty"`
}

type regionBox struct {
	x, y, w, h float64
}

var validRegionAreas = []string{
	"left", "center", "right",
	"top", "bottom",
	"top_left", "top_right", "bottom_left", "bottom_right",
	"foreground", "background",
}

var globalCountOrFramingTag = regexp.MustCompile(`^([1-9](girls?|boys?|women|woman|men|man|people|characters?)|multiple (girls|boys|people|characters)|duo|trio|group|couple|wide shot|establishing shot|medium shot|full shot|cowboy shot|close up|portrait|indoors|outdoors|no humans)$`)

func validRegionArea(area string) bool {
	return slices.Contains(validRegionAreas, area)
}

func parseToolRegions(raw json.RawMessage) ([]imageRegion, string) {
	var items []json.RawMessage
	if string(raw) == "null" || json.Unmarshal(raw, &items) != nil {
		return nil, "regions"
	}
	if len(items) == 0 || len(items) > maxImageRegions {
		return nil, "regions (1..3 items)"
	}
	seenAreas := make(map[string]bool, len(items))
	out := make([]imageRegion, 0, len(items))
	for _, item := range items {
		var fields map[string]json.RawMessage
		if string(item) == "null" || json.Unmarshal(item, &fields) != nil || fields == nil {
			return nil, "regions"
		}
		r := imageRegion{Strength: defaultRegionStrength}
		allowed := map[string]any{
			"area":     &r.Area,
			"tags":     &r.Tags,
			"strength": &r.Strength,
		}
		for name, v := range fields {
			target := allowed[name]
			if target == nil {
				return nil, "regions: unknown field"
			}
			if string(v) == "null" || json.Unmarshal(v, target) != nil {
				return nil, "regions." + name
			}
		}
		if fields["area"] == nil || !validRegionArea(r.Area) {
			return nil, "regions.area"
		}
		if seenAreas[r.Area] {
			return nil, "regions: duplicate area"
		}
		seenAreas[r.Area] = true
		if fields["strength"] != nil && (math.IsNaN(r.Strength) || math.IsInf(r.Strength, 0) || r.Strength < minRegionStrength || r.Strength > maxRegionStrength) {
			return nil, "regions.strength"
		}
		if fields["tags"] == nil || strings.TrimSpace(r.Tags) == "" || utf8.RuneCountInString(r.Tags) > maxRegionTagRunes {
			return nil, "regions.tags"
		}
		parsed := splitWAITags(r.Tags)
		if parsed == nil {
			return nil, "regions.tags"
		}
		for _, tag := range parsed {
			if strings.HasPrefix(tag, "NOT ") {
				return nil, "regions.tags: put exclusions in negative"
			}
		}
		compacted := compactWAI(r.Tags)
		clean := slices.DeleteFunc(splitWAITags(compacted), func(s string) bool { return s == "" })
		if len(clean) == 0 || len(clean) > maxRegionTagItems {
			return nil, "regions.tags"
		}
		r.Tags = strings.Join(clean, ", ")
		out = append(out, r)
	}
	return out, ""
}

func isGlobalSharedStyleTag(key string) bool {
	if key == "" {
		return false
	}
	norm := waiStyleSeparator.Replace(key)
	for _, axis := range waiSoftAxes {
		if axis.specified.MatchString(norm) {
			return true
		}
	}
	return false
}

// isolateWAIRegions keeps global setting/camera/style/count in req.Prompt while
// stripping region-exclusive character/object/color tags from req.Prompt so
// colors and traits do not bleed across regions. Also ensures req.Negative does
// not negate a feature positively requested in any region.
func isolateWAIRegions(req *imageRequest) string {
	if len(req.regions) == 0 {
		return ""
	}
	anyRegion := map[string]bool{}
	regionCounts := map[string]int{}
	totalRegionRunes := 0
	for _, r := range req.regions {
		totalRegionRunes += utf8.RuneCountInString(r.Tags)
		seenInRegion := map[string]bool{}
		for _, tag := range splitWAITags(r.Tags) {
			key := waiStyleSeparator.Replace(waiTagKey(tag))
			if key != "" && !seenInRegion[key] {
				seenInRegion[key] = true
				anyRegion[key] = true
				regionCounts[key]++
			}
		}
	}
	globalTags := splitWAITags(req.Prompt)
	negTags := splitWAITags(req.Negative)
	if globalTags == nil || negTags == nil {
		return "prompt"
	}
	var isolatedGlobal []string
	for _, tag := range globalTags {
		if tag == "" {
			continue
		}
		key := waiStyleSeparator.Replace(waiTagKey(tag))
		if key != "" && anyRegion[key] && !isGlobalSharedStyleTag(key) && !globalCountOrFramingTag.MatchString(key) {
			// If multiple regions ALL share the exact same tag, or if it belongs
			// only to specific region(s), strip region-owned traits from global.
			if len(req.regions) == 1 || regionCounts[key] < len(req.regions) || basePart.MatchString(key) || clothingColor.MatchString(key) {
				continue
			}
		}
		isolatedGlobal = append(isolatedGlobal, tag)
	}
	if len(isolatedGlobal) > 0 {
		req.Prompt = strings.Join(isolatedGlobal, ", ")
	}
	if len(negTags) > 0 {
		keptNeg := make([]string, 0, len(negTags))
		changedNeg := false
		for _, tag := range negTags {
			key := waiStyleSeparator.Replace(waiTagKey(tag))
			if key != "" && anyRegion[key] {
				changedNeg = true
				continue
			}
			keptNeg = append(keptNeg, tag)
		}
		if changedNeg {
			req.Negative = strings.Join(slices.DeleteFunc(keptNeg, func(s string) bool { return s == "" }), ", ")
		}
	}
	if utf8.RuneCountInString(req.Prompt)+totalRegionRunes > imageMaxPrompt {
		return "regions: combined prompt and regional tags exceed limit"
	}
	return ""
}

func prepareJobRegions(regions []imageRegion, presetPositive, globalPrompt, negative, waiStyle string, waiTool bool) ([]imageRegion, error) {
	if len(regions) == 0 {
		return nil, nil
	}
	var sharedStyle []string
	for _, tag := range splitWAITags(globalPrompt) {
		key := waiStyleSeparator.Replace(waiTagKey(tag))
		if isGlobalSharedStyleTag(key) {
			sharedStyle = append(sharedStyle, tag)
		}
	}
	stylePrefix := strings.Join(sharedStyle, ", ")
	out := make([]imageRegion, len(regions))
	for i, r := range regions {
		strength := r.Strength
		if strength == 0 {
			strength = defaultRegionStrength
		}
		if math.IsNaN(strength) || math.IsInf(strength, 0) || strength < minRegionStrength || strength > maxRegionStrength {
			return nil, fmt.Errorf("region %d strength 超出范围", i)
		}
		if !validRegionArea(r.Area) {
			return nil, fmt.Errorf("region %d area 无效", i)
		}
		tags := r.Tags
		if waiTool {
			tags, _ = reconcileWAITags(tags, negative)
		}
		var parts []string
		if presetPositive != "" {
			parts = append(parts, presetPositive)
		}
		if stylePrefix != "" {
			parts = append(parts, stylePrefix)
		}
		if tags != "" {
			parts = append(parts, tags)
		}
		prompt := compactWAI(strings.Join(parts, ", "))
		if waiTool {
			prompt, _ = reconcileWAITags(prompt, negative)
			if waiStyle == "soft_muted" {
				prompt = softMutedWAITags(prompt, negative)
			}
		}
		if n := utf8.RuneCountInString(prompt); n < 1 || n > imageMaxPrompt {
			return nil, fmt.Errorf("region %d prompt 长度无效", i)
		}
		out[i] = imageRegion{
			Area:     r.Area,
			Tags:     tags,
			Strength: strength,
			Prompt:   prompt,
		}
	}
	return out, nil
}

func resolveRegionBoxes(regions []imageRegion) []regionBox {
	hasLeft, hasCenter, hasRight := false, false, false
	for _, r := range regions {
		switch r.Area {
		case "left":
			hasLeft = true
		case "center":
			hasCenter = true
		case "right":
			hasRight = true
		}
	}
	threeCols := hasLeft && hasCenter && hasRight
	boxes := make([]regionBox, len(regions))
	for i, r := range regions {
		switch r.Area {
		case "left":
			if threeCols {
				boxes[i] = regionBox{0.00, 0.00, 0.38, 1.00}
			} else {
				boxes[i] = regionBox{0.00, 0.00, 0.54, 1.00}
			}
		case "center":
			if threeCols {
				boxes[i] = regionBox{0.31, 0.00, 0.38, 1.00}
			} else {
				boxes[i] = regionBox{0.22, 0.00, 0.56, 1.00}
			}
		case "right":
			if threeCols {
				boxes[i] = regionBox{0.62, 0.00, 0.38, 1.00}
			} else {
				boxes[i] = regionBox{0.46, 0.00, 0.54, 1.00}
			}
		case "top":
			boxes[i] = regionBox{0.00, 0.00, 1.00, 0.54}
		case "bottom":
			boxes[i] = regionBox{0.00, 0.46, 1.00, 0.54}
		case "top_left":
			boxes[i] = regionBox{0.00, 0.00, 0.54, 0.54}
		case "top_right":
			boxes[i] = regionBox{0.46, 0.00, 0.54, 0.54}
		case "bottom_left":
			boxes[i] = regionBox{0.00, 0.46, 0.54, 0.54}
		case "bottom_right":
			boxes[i] = regionBox{0.46, 0.46, 0.54, 0.54}
		case "background":
			boxes[i] = regionBox{0.00, 0.00, 1.00, 0.62}
		case "foreground":
			boxes[i] = regionBox{0.00, 0.38, 1.00, 0.62}
		default:
			boxes[i] = regionBox{0.00, 0.00, 1.00, 1.00}
		}
	}
	return boxes
}

func linksToNodeZero(value any, nodeID string) bool {
	link, ok := value.([]any)
	if !ok || len(link) != 2 {
		return false
	}
	id, ok := link[0].(string)
	if !ok || id != nodeID {
		return false
	}
	switch slot := link[1].(type) {
	case int:
		return slot == 0
	case float64:
		return slot == 0
	}
	return false
}

func nextGraphNodeID(graph map[string]imageNode, cursor *int) string {
	for {
		id := strconv.Itoa(*cursor)
		*cursor++
		if _, exists := graph[id]; !exists {
			return id
		}
	}
}

func applyRegionNodes(tpl imageTemplate, graph map[string]imageNode, regions []imageRegion) {
	if len(regions) == 0 {
		return
	}
	posTarget, ok := tpl.Fields["positive"]
	if !ok {
		return
	}
	posNode, ok := graph[posTarget.Node]
	if !ok {
		return
	}
	clipRef := posNode.Inputs["clip"]
	if clipRef == nil {
		return
	}
	var consumers []string
	for id, node := range graph {
		if linksToNodeZero(node.Inputs["positive"], posTarget.Node) {
			consumers = append(consumers, id)
		}
	}
	if len(consumers) == 0 {
		return
	}
	slices.Sort(consumers)
	boxes := resolveRegionBoxes(regions)
	current := []any{posTarget.Node, 0}
	nextID := 20
	for i, r := range regions {
		text := r.Prompt
		if text == "" {
			text = r.Tags
		}
		strength := r.Strength
		if strength <= 0 {
			strength = defaultRegionStrength
		}
		encID := nextGraphNodeID(graph, &nextID)
		graph[encID] = imageNode{
			ClassType: "CLIPTextEncode",
			Inputs: map[string]any{
				"clip": clipRef,
				"text": text,
			},
		}
		areaID := nextGraphNodeID(graph, &nextID)
		graph[areaID] = imageNode{
			ClassType: "ConditioningSetAreaPercentage",
			Inputs: map[string]any{
				"conditioning": []any{encID, 0},
				"width":        boxes[i].w,
				"height":       boxes[i].h,
				"x":            boxes[i].x,
				"y":            boxes[i].y,
				"strength":     strength,
			},
		}
		combID := nextGraphNodeID(graph, &nextID)
		graph[combID] = imageNode{
			ClassType: "ConditioningCombine",
			Inputs: map[string]any{
				"conditioning_1": current,
				"conditioning_2": []any{areaID, 0},
			},
		}
		current = []any{combID, 0}
	}
	for _, id := range consumers {
		graph[id].Inputs["positive"] = current
	}
}

func formatRegionCriteria(regions []imageRegion) string {
	parts := make([]string, 0, len(regions))
	for _, r := range regions {
		parts = append(parts, r.Area+": "+r.Tags)
	}
	return strings.Join(parts, " | ")
}

func focusWAIJob(globalPrompt string, regions []imageRegion, focus []string) (string, []imageRegion, bool) {
	if len(regions) == 0 {
		revised := focusWAITags(globalPrompt, focus)
		return revised, nil, revised != ""
	}
	remaining := 3
	emphasize := func(prompt string) (string, int) {
		if remaining <= 0 {
			return prompt, 0
		}
		tags := splitWAITags(prompt)
		if tags == nil {
			return prompt, 0
		}
		changed := 0
		for i, tag := range tags {
			if remaining == 0 {
				break
			}
			if waiPlainTag.MatchString(strings.ToLower(tag)) && slices.Contains(focus, waiTagKey(tag)) {
				tags[i] = "(" + tag + ":1.2)"
				changed++
				remaining--
			}
		}
		if changed == 0 {
			return prompt, 0
		}
		revised := strings.Join(tags, ", ")
		if utf8.RuneCountInString(revised) > imageMaxPrompt {
			return prompt, 0
		}
		return revised, changed
	}
	totalChanged := 0
	cloned := slices.Clone(regions)
	for i := range cloned {
		target := cloned[i].Prompt
		if target == "" {
			target = cloned[i].Tags
		}
		rev, n := emphasize(target)
		if n > 0 {
			cloned[i].Prompt = rev
			if revs, m := emphasizeSameTags(cloned[i].Tags, focus); m > 0 {
				cloned[i].Tags = revs
			}
			totalChanged += n
		}
	}
	revGlobal, n := emphasize(globalPrompt)
	totalChanged += n
	if totalChanged == 0 {
		return "", nil, false
	}
	return revGlobal, cloned, true
}

func emphasizeSameTags(text string, focus []string) (string, int) {
	tags := splitWAITags(text)
	if tags == nil {
		return text, 0
	}
	changed := 0
	for i, tag := range tags {
		if changed == 3 {
			break
		}
		if waiPlainTag.MatchString(strings.ToLower(tag)) && slices.Contains(focus, waiTagKey(tag)) {
			tags[i] = "(" + tag + ":1.2)"
			changed++
		}
	}
	if changed == 0 {
		return text, 0
	}
	revised := strings.Join(tags, ", ")
	if utf8.RuneCountInString(revised) > maxRegionTagRunes {
		return text, 0
	}
	return revised, changed
}
