package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func TestDailyIndependentEvidence(t *testing.T) {
	c := requestedChecks("雨夜空车站，右边一台红色售货机，远山隐约可见")
	if !c.Depth || !c.Color || len(c.Counts) != 1 || c.Counts[0] != 1 {
		t.Fatal(c)
	}
	score := 100
	pass := waiReviewResult{Score: &score, Verdict: "pass"}
	const station = `{"counts":[{"observed":2,"evidence":"two red machines on right"}],"color":{"verdict":"match","evidence":"red cabinets"},"depth":{"verdict":"unknown","evidence":"only a dark horizon"},"focus":["one red vending machine"]}`
	v, why := c.assess(station, pass)
	if why != "" || v.Verdict != "mismatch" || v.Score != nil || !strings.Contains(v.Reason, "可见2") || !strings.Contains(v.Reason, "未确认") {
		t.Fatal(v, why)
	}
	one := strings.Replace(station, `"observed":2`, `"observed":1`, 1)
	if _, why := c.assess(one, pass); !strings.Contains(why, "无法确认") {
		t.Fatal(why)
	}
	if _, why := c.assess(strings.Replace(strings.Replace(one, `"unknown"`, `"match"`, 1), "only a dark horizon", "远山无法确认", 1), pass); why == "" {
		t.Fatal("contradictory evidence accepted")
	}
	if _, why := c.assess(`{"counts":[]}`, pass); why == "" {
		t.Fatal("missing evidence accepted")
	}
	for _, s := range []string{"画一张雨夜车站，红色售货机", "a red vending machine", "single illustration of a forest", "同一个黑发女孩"} {
		if len(requestedChecks(s).Counts) > 0 {
			t.Fatal("invented count", s)
		}
	}
	c = requestedChecks("左边红裙，右边蓝裙")
	v, why = c.assess(`{"color":{"verdict":"mismatch","evidence":"red dress on right"}}`, pass)
	if why != "" || v.Verdict != "mismatch" {
		t.Fatal(v, why)
	}
	c = requestedChecks("two people and three dogs")
	if len(c.Counts) != 2 || c.Counts[0] != 2 || c.Counts[1] != 3 {
		t.Fatal(c)
	}
}

func TestDailyLayoutHalf(t *testing.T) {
	for s, w := range map[string]string{"右边一台红色机器": "right", "on the left": "left", "左侧眼睛": "", "左边红右边蓝": "", "right hand": "", "a forest": ""} {
		if layoutHalf(s) != w {
			t.Fatal(s)
		}
	}
	im := image.NewRGBA(image.Rect(0, 0, 10, 6))
	im.Set(6, 2, color.White)
	var b bytes.Buffer
	png.Encode(&b, im)
	for _, side := range []string{"left", "right"} {
		p, e := png.Decode(bytes.NewReader(halfPreview(b.Bytes(), side)))
		if e != nil || p.Bounds().Dx() != 5 {
			t.Fatal(e)
		}
		_, _, _, a := p.At(1, 2).RGBA()
		if (a != 0) != (side == "right") {
			t.Fatal(side)
		}
	}
}
