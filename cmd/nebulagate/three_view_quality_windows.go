package main

import (
	"regexp"
	"strings"
)

// Polarity matters: excluding thick outlines should encourage fine linework,
// not suppress it. Only promote entire style tags, never part of a garment.
var sheetStyleAxes = [...]struct {
	avoid      string
	soft, hard *regexp.Regexp
}{
	{"thick outlines",
		regexp.MustCompile(`\b(fine|thin|delicate|light|soft) (line ?art|lines?|linework|outlines?|strokes?)\b`),
		regexp.MustCompile(`\b(bold|thick|heavy|rough|chunky|hard)( black)? (line ?art|lines?|linework|outlines?|strokes?|inking)\b|\blineless\b`)},
	{"hard cel shading",
		regexp.MustCompile(`\b(soft|subtle|smooth|gentle|delicate|gradient) (shading|shadows?|gradients?|tonal transitions)\b`),
		regexp.MustCompile(`\b(cel|cell shading|hard edges?|hard edged|hard shading|sharp shadows?|high contrast|flat (colors?|shading)|posterized|unshaded)\b`)},
	{"oversaturated colors",
		regexp.MustCompile(`\b(muted|desaturated|low saturation|subdued|restrained|pastel)\b`),
		regexp.MustCompile(`\b(vibrant|neon|vivid|oversaturated|saturated|high saturation|bright colors?|colorful|monochrome|gr[ae]yscale)\b`)},
}

func sheetStyle(pos, neg []string) ([]string, []string, []string, []string) {
	normalize := func(tags []string) string {
		return waiStyleSeparator.Replace(strings.ToLower(strings.Join(tags, ", ")))
	}
	p, n := normalize(pos), normalize(neg)
	var earlyPos, earlyNeg []string
	take := func(tags []string, early *[]string) []string {
		var keep []string
		for _, tag := range tags {
			key := waiStyleSeparator.Replace(waiTagKey(tag))
			if key != "" && !anchorTag.MatchString(key) && !garmentTag.MatchString(key) && !faceTag.MatchString(key) && !detailTag.MatchString(key) && !cordTag.MatchString(key) && !poseTag.MatchString(key) {
				matched := false
				for _, axis := range sheetStyleAxes {
					if axis.soft.MatchString(key) || axis.hard.MatchString(key) {
						matched = true
						break
					}
				}
				if matched {
					*early = append(*early, tag)
					continue
				}
			}
			keep = append(keep, tag)
		}
		return keep
	}
	pos = take(pos, &earlyPos)
	neg = take(neg, &earlyNeg)
	for i, axis := range sheetStyleAxes {
		style := waiSoftAxes[i]
		softRequested := axis.soft.MatchString(p)
		if axis.hard.MatchString(p) || axis.soft.MatchString(n) || (!softRequested && style.specified.MatchString(p)) {
			continue
		}
		if !softRequested {
			earlyPos = append(earlyPos, "("+style.tag+":1.12)")
		}
		if !axis.hard.MatchString(n) {
			earlyNeg = append(earlyNeg, axis.avoid)
		}
	}
	return pos, neg, earlyPos, earlyNeg
}

var garmentTag = regexp.MustCompile(`\b(skirt|dress|shirt|blouse|necktie|tie|shorts|pants|trousers|leggings|stockings|thighhighs|socks|boots|shoes|sneakers|gloves|vest|cardigan|sweater|uniform|suit|cape)\b`)
var clothingColor = regexp.MustCompile(`\b(black|charcoal|white|gr[ae]y|red|brown|blue|navy|green|yellow|orange|purple|pink|tan|beige|silver|gold|teal|maroon|cream|ivory|burgundy)\b`)
var hairStop = regexp.MustCompile(`\b(shoulder|chest|mid back|waist|hip|thigh|knee) length\b[^,]*\bhair\b|\bhair (?:reaching|ending at|ends at|down to|to) (?:the |her |his )?(shoulders?|chest|mid back|waist|hips?|thighs?|knees?)\b`)
var trailingHair = regexp.MustCompile(`\b(floor|ankle|ground|calf|feet|foot) length\b[^,]*\bhair\b|\bhair\b[^,]*\b(floor|ground|ankles?|feet|calves)\b`)
var darkOuter = regexp.MustCompile(`\b(black|charcoal)\b[^,]*\b(jacket|coat|hoodie|parka|blazer)\b`)
var mixedOuter = regexp.MustCompile(`\b(two tone|bicolor|multicolor(ed)?|gradient|split|patchwork|color block(ed)?|white|silver|light gr[ae]y)\b`)

// Keep garment colors attached to their owners. A metal zipper, motif or
// colored lining is not evidence of the base color of the entire garment.
var customStance = regexp.MustCompile(`\b(sitting|seated|kneeling|crouching|squatting|lying|reclining|dynamic pose|lean(ing)?|bent|bend(ing)?|bowing|slouch(ing)?|tilt(ed|ing)?|contrapposto|arched|twist(ing)?|jumping|walking|running|dancing|one leg raised|looking down|looking up|crossed legs)\b`)
var customCamera = regexp.MustCompile(`\b(from (above|below)|high angle|low angle|dutch angle|overhead|worm.s eye|bird.s eye)\b`)
var whiteShirt = regexp.MustCompile(`\bwhite (?:[a-z]+ ){0,3}(shirt|blouse)\b`)
var knitLayer = regexp.MustCompile(`\b(sweaters?|cardigans?|vests?|pullovers?|jumpers?|knitwear|knitted|knit|waistcoats?)\b`)
var coloredHair = regexp.MustCompile(`\b(red|pink|blue|green|purple|dyed|multicolored|two tone|ombre|split|gradient|streaked)\b[^,]*\bhair\b|\bhair\b[^,]*\b(streaks?|tips|highlights?|gradient|ombre|inner color)\b`)

func sheetConstraints(tags []string) ([]string, []string) {
	var pos, neg []string
	var stop, outer string
	var trailing, mixed bool
	for _, tag := range tags {
		key := waiStyleSeparator.Replace(strings.ToLower(tag))
		if trailingHair.MatchString(key) {
			trailing = true
		}
		if match := hairStop.FindStringSubmatch(key); match != nil {
			stop = match[1] + match[2]
		}
		if !detailTag.MatchString(key) && !cordTag.MatchString(key) {
			if m := darkOuter.FindStringSubmatch(key); m != nil {
				outer = m[2]
			}
			if anchorTag.MatchString(key) && !strings.Contains(key, "hair") && mixedOuter.MatchString(key) {
				mixed = true
			}
		}
	}
	if stop != "" && !trailing {
		switch stop {
		case "shoulder", "hip", "thigh", "knee":
			stop += "s"
		}
		pos = append(pos, "hair ends at "+stop)
		neg = append(neg, "floor-length hair, hair dragging on ground")
		if stop == "waist" || stop == "chest" || stop == "mid back" || stop == "shoulders" {
			neg = append(neg, "knee-length hair, ankle-length hair")
		}
	}
	if outer != "" && !mixed {
		neg = append(neg, "silver "+outer+", white "+outer)
	}
	all := waiStyleSeparator.Replace(strings.ToLower(strings.Join(tags, ", ")))
	if whiteShirt.MatchString(all) && !knitLayer.MatchString(all) {
		neg = append(neg, "sweater, cardigan, sweater vest, extra clothing layers")
		if !strings.Contains(all, "red shirt") && !strings.Contains(all, "red blouse") && !strings.Contains(all, "red and white") {
			neg = append(neg, "red shirt")
		}
	}
	if darkHairTag.MatchString(all) && !lightHairTag.MatchString(all) && !coloredHair.MatchString(all) && strings.Contains(all, "red ") {
		neg = append(neg, "red hair, red hair tips")
	}
	return pos, neg
}
