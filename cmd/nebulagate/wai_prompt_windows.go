package main

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	waiPlainTag       = regexp.MustCompile(`^[a-z0-9][a-z0-9 _-]*$`)
	waiWeightedTag    = regexp.MustCompile(`^\(([^():]+):[0-9]+(?:\.[0-9]+)?\)$`)
	waiStyleSeparator = strings.NewReplacer("_", " ", "-", " ")
)

// Defaults fill unspecified axes only. Inspect both sides, including weighted
// and grouped tags, without rewriting, relocating or negating any user tag.
var waiSoftAxes = []struct {
	tag       string
	specified *regexp.Regexp
}{
	{"fine lineart", regexp.MustCompile(`\b(line ?art|linework|lines?|outlines?|lineless|inking|contours?|strokes?)\b`)},
	{"soft shading", regexp.MustCompile(`\b(shading|shaded|shadows?|cel|flat|hard edges?|high contrast|posterized|unshaded)\b`)},
	{"muted colors", regexp.MustCompile(`\b((over|de)?saturat(ed|ion)|muted|vivid|vibrant|neon|colou?rful|bright colou?rs?|monochrome|gr[ae]yscale|pastel|palette)\b`)},
}

func softMutedWAITags(prompt, negative string) string {
	if strings.TrimSpace(prompt) == "" || splitWAITags(prompt) == nil || splitWAITags(negative) == nil {
		return prompt
	}
	context := waiStyleSeparator.Replace(strings.ToLower(prompt + ", " + negative))
	for _, axis := range waiSoftAxes {
		if !axis.specified.MatchString(context) && utf8.RuneCountInString(prompt)+2+len(axis.tag) <= imageMaxPrompt {
			prompt += ", " + axis.tag
		}
	}
	return prompt
}

// Leave nesting, weights, escapes and custom syntax intact. Only interpret
// standalone tags at the top level of the comma-separated prompt.
func splitWAITags(text string) []string {
	var tags []string
	var closing []rune
	start, escaped := 0, false
	for i, c := range text {
		if escaped {
			escaped = false
			continue
		}
		switch c {
		case '\\':
			escaped = true
		case '(':
			closing = append(closing, ')')
		case '[':
			closing = append(closing, ']')
		case '{':
			closing = append(closing, '}')
		case '<':
			closing = append(closing, '>')
		case ')', ']', '}', '>':
			if len(closing) == 0 || closing[len(closing)-1] != c {
				return nil
			}
			closing = closing[:len(closing)-1]
		case ',', '，':
			if len(closing) == 0 {
				tags = append(tags, strings.TrimSpace(text[start:i]))
				start = i + utf8.RuneLen(c)
			}
		}
	}
	if escaped || len(closing) != 0 {
		return nil
	}
	return append(tags, strings.TrimSpace(text[start:]))
}

func waiTagKey(tag string) string {
	if weighted := waiWeightedTag.FindStringSubmatch(tag); weighted != nil {
		tag = weighted[1]
	}
	tag = strings.ToLower(tag)
	if !waiPlainTag.MatchString(tag) {
		return ""
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(tag, "_", " ")), " ")
}

// A preset is a default. A standalone exclusion from this call takes
// precedence over the same standalone positive tag in the preset.
func filterWAIPreset(preset, negative string) string {
	tags, exclusions := splitWAITags(preset), splitWAITags(negative)
	if tags == nil || exclusions == nil {
		return preset
	}
	block := map[string]bool{}
	for _, tag := range exclusions {
		if key := waiTagKey(tag); key != "" {
			block[key] = true
		}
	}
	kept := slices.DeleteFunc(tags, func(tag string) bool { return block[waiTagKey(tag)] })
	if len(kept) == len(tags) {
		return preset
	}
	return strings.Join(slices.DeleteFunc(kept, func(tag string) bool { return tag == "" }), ", ")
}

func reconcileWAITags(prompt, negative string) (string, string) {
	pos, neg := splitWAITags(prompt), splitWAITags(negative)
	if pos == nil || neg == nil {
		return prompt, negative
	}
	positive := map[string]bool{}
	var wanted, exclusions []string
	changedPos := false
	turnaround := false
	for _, tag := range pos {
		key := waiTagKey(tag)
		if strings.EqualFold(tag, "three views side by side front side back") {
			for _, view := range []string{"three views side by side", "front view", "side view", "back view"} {
				wanted = append(wanted, view)
				positive[view] = true
			}
			turnaround, changedPos = true, true
			continue
		}
		// Uppercase NOT is explicitly a negation, not a visual concept.
		if rest, ok := strings.CutPrefix(tag, "NOT "); ok && waiPlainTag.MatchString(strings.ToLower(strings.TrimSpace(rest))) {
			exclusions = append(exclusions, strings.TrimSpace(rest))
			changedPos = true
			continue
		}
		wanted = append(wanted, tag)
		if key != "" {
			positive[key] = true
		}
	}
	if strings.Trim(strings.Join(wanted, ""), " \t\r\n") == "" {
		// No usable positive anchor. Keep the input instead of constructing
		// a subject the caller didn't request.
		return prompt, negative
	}
	turnaround = turnaround || positive["three views side by side"] || positive["three views"] ||
		positive["character turnaround"] || positive["turnaround sheet"]
	if turnaround {
		for i, tag := range wanted {
			switch strings.ToLower(tag) {
			case "front", "side", "back":
				wanted[i] = tag + " view"
				positive[waiTagKey(wanted[i])] = true
				changedPos = true
			case "front side back":
				wanted[i] = "front view, side view, back view"
				positive["front view"], positive["side view"], positive["back view"] = true, true, true
				changedPos = true
			}
		}
	}
	var unwanted []string
	kept := map[string]bool{}
	changedNeg := false
	for _, tag := range neg {
		key := waiTagKey(tag)
		if key != "" && positive[key] || turnaround && slices.Contains([]string{"multiple characters", "multiple views"}, key) {
			changedNeg = true
			continue
		}
		unwanted = append(unwanted, tag)
		kept[key] = true
	}
	for _, tag := range exclusions {
		key := waiTagKey(tag)
		if !positive[key] && !kept[key] {
			unwanted = append(unwanted, tag)
			kept[key], changedNeg = true, true
		}
	}
	// Apply both sides together, or keep the original legacy inputs at the
	// length boundary. In particular, never drop an exclusion to make it fit.
	newPrompt, newNegative := prompt, negative
	if changedPos {
		newPrompt = strings.Join(slices.DeleteFunc(wanted, func(tag string) bool { return tag == "" }), ", ")
	}
	if changedNeg {
		newNegative = strings.Join(slices.DeleteFunc(unwanted, func(tag string) bool { return tag == "" }), ", ")
	}
	if utf8.RuneCountInString(newPrompt) <= imageMaxPrompt && utf8.RuneCountInString(newNegative) <= imageMaxNegative {
		return newPrompt, newNegative
	}
	return prompt, negative
}

const (
	waiQualityPrefix = "masterpiece, best quality, amazing quality, absurdres"
	waiBaseNegative  = "worst quality, bad quality, bad anatomy, bad hands, extra digits, fewer digits, sketch, blurry, watermark, text"
)

// Run after presets, views and regions. Regional positives also constrain the
// shared negative, but must never leak into another region's conditioning.
func waiQualityDefaults(prompt, negative string, regions []imageRegion) (string, string) {
	if strings.TrimSpace(prompt) == "" || splitWAITags(negative) == nil {
		return prompt, negative
	}
	positive := prompt
	for _, r := range regions {
		positive += ", " + r.Prompt
	}
	tags := splitWAITags(positive)
	if tags == nil {
		return prompt, negative
	}
	quality := false
	for _, tag := range tags {
		// Unresolved NOT means reconciliation deliberately kept legacy input.
		if strings.HasPrefix(tag, "NOT ") {
			return prompt, negative
		}
		key := waiTagKey(tag)
		if key == "masterpiece" || key == "absurdres" || key == "highres" || key == "lowres" || strings.HasSuffix(key, " quality") {
			quality = true
		}
	}
	if !quality {
		prefix := filterWAIPreset(waiQualityPrefix, negative)
		if prefix != "" && utf8.RuneCountInString(prompt)+len(prefix)+2 <= imageMaxPrompt {
			prompt = prefix + ", " + prompt
		}
	}
	block := positive + ", " + negative
	if explicitSketch.MatchString(waiStyleSeparator.Replace(strings.ToLower(positive))) {
		block += ", sketch"
	}
	if extra := filterWAIPreset(waiBaseNegative, block); extra != "" {
		next := extra
		if negative != "" {
			next = negative + ", " + extra
		}
		if utf8.RuneCountInString(next) <= imageMaxNegative {
			negative = next
		}
	}
	return prompt, negative
}

// A review can emphasize existing tags only. It cannot replace the subject,
// add arbitrary wording, remove the requested views, or change negatives.
func focusWAITags(prompt string, focus []string) string {
	tags := splitWAITags(prompt)
	changed := 0
	for i, tag := range tags {
		if changed == 3 {
			break
		}
		if waiPlainTag.MatchString(strings.ToLower(tag)) && slices.Contains(focus, waiTagKey(tag)) {
			// Keep the original position in a multi-subject prompt.
			tags[i] = "(" + tag + ":1.2)"
			changed++
		}
	}
	if changed == 0 {
		return ""
	}
	revised := strings.Join(tags, ", ")
	if utf8.RuneCountInString(revised) > imageMaxPrompt {
		return ""
	}
	return revised
}
