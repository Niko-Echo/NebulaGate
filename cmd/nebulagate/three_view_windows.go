package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const threePhrase = `三视图|三視圖|正面?[、，,/和与及+\s]*侧面?[、，,/和与及+\s]*(背|后)|\b(three|3)[ -]?views?\b|\bfront( view)?[, /-]+side( view)?[, /-]+(and )?(back|rear)\b`

var threeRequest = regexp.MustCompile(threePhrase)
var noThreeRequest = regexp.MustCompile(`(不要|不用|不是|无需|别画|不画|取消|no |not |without )\s*(做|画|生成|a )?(` + threePhrase + `)`)

func wantsThreeViews(text string) bool {
	text = strings.ToLower(text)
	return threeRequest.MatchString(text) && !noThreeRequest.MatchString(text)
}

var angles = [...]struct{ name, pose, avoid string }{
	{"正面", "front view, facing viewer", "profile, from behind, facing away"},
	{"侧面", "strict side view, (profile:1.3), facing left, one eye visible, shoulders and feet in profile", "front view, from behind, looking at viewer, both eyes visible"},
	{"背面", "back view, (from behind:1.3), facing away, back of head, face hidden", "front view, profile, looking back, visible face, visible eyes"},
}

var poseTag = regexp.MustCompile(`\b(frontal|from (the )?(front|back|side|behind|above|below)|side by side|profile|three quarter|3/4|facing|looking (at|back|away|to)|gaze|turnaround|views?|character sheet|reference sheet|columns?|triptych|three panels|split screen|multiple (characters|girls|boys|people)|[2-9](girls|boys|people)|close up|portrait|upper body|cowboy shot|sitting|kneeling|crouching|lying|dynamic pose|background|scenery)\b|三视图|^(正面|侧面|背面|rear)$`)
var cordTag = regexp.MustCompile(`\b(chains?|ropes?|cords?|wires?|cables?|strings?|tethers?|drawstrings?|lanyards?)\b|链条|锁链|绳`)
var attachedTag = regexp.MustCompile(`\b(attached|stitched|sewn|trim|edging|embroidery|drawstrings?|zip(per)?s?|pulls?|necklace|choker|bracelet|earrings?|pendant|waist|waistband|belts?|hips?|legs?|thighs?|boots?|shoes?|laces?|ankles?|wrists?|cuffs?|sleeves?|shoulders?|pockets?|hood|hem|collar|straps?|jacket|coat|skirt|pants|garment|clothes|clothing|outfit|hair ties?|hair ornaments?)\b|衣|腰|领|腿|袖|拉链|裙|靴`)
var floatingTag = regexp.MustCompile(`\b(floating|suspended|ceiling|scenery|background|in (the )?air|behind (her|him|subject)|unattached|free hanging)\b|悬空|背景`)
var fragmentTag = regexp.MustCompile(`^(and |around |on |at |along )?(the )?(waist|legs?|hips?|sleeves?|hem)( (and |& )?(legs?|waist|hips?|sleeves?|hem))*$`)
var anchorTag = regexp.MustCompile(`\b(hair|hairstyle|jacket|coat|parka|hoodie|outerwear|blazer|trenchcoat|hood up|hood down|lowered hood|raised hood)\b`)
var detailTag = regexp.MustCompile(`\b(trim|lining|highlights?|streaks?|tips|accents?|buttons?|zipper|embroidery|accessor(y|ies)|ornaments?|pins?|clips?|ribbons?|decoration|patches|logo|pattern|print)\b`)
var hoodTag = regexp.MustCompile(`\b(hood (up|down|off|on|lowered|raised)|lowered hood|raised hood|hood over|hoodless|no hood)\b`)
var faceTag = regexp.MustCompile(`\b(eyes?|eyelashes|eyebrows|irises|iris|pupils?|heterochromia|face|smile|mouth|lips|blush|expression|eyepatch)\b`)
var eyeColor = regexp.MustCompile(`\b(red|blue|green|grey|gray|black|white|yellow|amber|gold|golden|purple|pink|brown|cyan|violet) (eyes?|iris|irises)\b`)
var longHairTag = regexp.MustCompile(`\b(long|waist length|hip length|thigh length|knee length)\b[^,]*\bhair\b`)
var shortHairTag = regexp.MustCompile(`\b(short|bob cut|pixie cut)\b[^,]*\bhair\b|\b(bob cut|pixie cut)\b`)
var lightHairTag = regexp.MustCompile(`\b(white|silver|platinum|pale|light|two tone|multicolored|gradient|split|ombre|streaks?|highlights?)\b[^,]*\bhair\b|\bhair\b[^,]*\b(streaks?|highlights?|tips|ombre)\b`)
var darkHairTag = regexp.MustCompile(`\b(dark|black|charcoal|raven|jet black)\b[^,]*\bhair\b`)

func anchoredTags(pos []string) []string {
	var tags []string
	for i := 0; i < len(pos); i++ {
		tag := pos[i]
		key := waiStyleSeparator.Replace(strings.ToLower(tag))
		if cordTag.MatchString(key) && !floatingTag.MatchString(key) && i+1 < len(pos) && fragmentTag.MatchString(strings.ToLower(pos[i+1])) {
			// Recover comma-separated location fragments without leaving a
			// standalone "waist and legs" tag or inventing a new accessory.
			i++
			loc := strings.TrimPrefix(strings.ToLower(pos[i]), "and ")
			loc = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(loc, "at "), "on "), "around ")
			tag += " attached to " + loc
		}
		if main, detail, ok := strings.Cut(tag, " with "); ok && waiPlainTag.MatchString(strings.ToLower(main)) && anchorTag.MatchString(strings.ToLower(main)) && !detailTag.MatchString(strings.ToLower(main)) && (detailTag.MatchString(strings.ToLower(detail)) || cordTag.MatchString(strings.ToLower(detail))) {
			tags = append(tags, main)
		}
		tags = append(tags, tag)
	}
	return tags
}

// Run after the advanced profile is merged so its view tags cannot leak back in.
var explicitSketch = regexp.MustCompile(`\b(sketch|uncolored|colouring book|coloring book|monochrome|grayscale|greyscale|line art only|lineart only|ink drawing)\b`)

func viewTags(req imageRequest) (string, string) {
	a := angles[req.view-1]
	pos, neg := splitWAITags(req.Prompt), splitWAITags(req.Negative)
	if pos == nil || neg == nil {
		return "", ""
	}
	positive := []string{"solo"}
	var anchors, clothing, other, stylePos, styleNeg []string
	if req.waiStyle == "soft_muted" {
		pos, neg, stylePos, styleNeg = sheetStyle(pos, neg)
	}
	positive = append(positive, stylePos...)
	pose := a.pose
	if req.emphasize {
		first, rest, _ := strings.Cut(pose, ",")
		pose = "(" + first + ":1.35)," + rest
	}
	positive = append(positive, pose, "(full body:1.25), (pure white background:1.3)")
	all := waiStyleSeparator.Replace(strings.ToLower(req.Prompt))
	neutral := !customStance.MatchString(all)
	level := !customCamera.MatchString(all)
	if neutral {
		stance := "(standing upright:1.25), straight back, head level"
		if req.emphasize {
			stance = "(standing upright:1.35), (straight back:1.3), head level"
		}
		positive = append(positive, stance)
	}
	if level {
		positive = append(positive, "eye level")
	}
	pos = anchoredTags(pos)
	shapePos, shapeNeg := sheetConstraints(pos)
	if (strings.Contains(all, "hooded") || strings.Contains(all, "hoodie")) && !hoodTag.MatchString(all) && !strings.Contains(waiStyleSeparator.Replace(strings.ToLower(req.Negative)), "hood down") {
		anchors = append(anchors, "(hood down:1.18)")
	}
	negative := append(styleNeg, a.avoid)
	if neutral {
		negative = append(negative, "leaning forward, bent over, slouching, head tilt, leaning sideways")
	}
	if level {
		negative = append(negative, "dutch angle, from above, from below")
	}
	negative = append(negative, shapeNeg...)
	negative = append(negative, "three-quarter view, cropped, out of frame, multiple people, multiple views, extra limbs, scenery, floating chains in background, suspended ropes in background, dark background, grey background, gradient background, text, watermark")
	if longHairTag.MatchString(all) && !shortHairTag.MatchString(all) {
		negative = append(negative, "short hair, bob cut")
	}
	if darkHairTag.MatchString(all) && !lightHairTag.MatchString(all) && !strings.Contains(all, "silver hair") {
		negative = append(negative, "white hair, silver hair")
	}
	if !strings.Contains(all, "halo") && !strings.Contains(all, "光环") {
		negative = append(negative, "halo, glowing ring above head")
	}
	sideEye := false
	for i, tags := range [][]string{pos, neg} {
		for _, tag := range tags {
			key := waiStyleSeparator.Replace(strings.ToLower(tag))
			if plain := waiTagKey(tag); plain != "" {
				key = waiStyleSeparator.Replace(plain)
			}
			switch waiTagKey(tag) {
			case "front", "side", "back", "front side back", "face hidden", "both eyes visible", "one eye visible":
				continue
			}
			if tag == "" || fragmentTag.MatchString(key) {
				continue
			}
			if i == 1 {
				switch waiTagKey(tag) {
				case "solo", "standing", "full body", "feet visible", "one eye visible", "face hidden", "white background", "simple background", "plain white background", "pure white background":
					continue
				}
				if poseTag.MatchString(key) && !strings.Contains(key, "background") {
					continue
				}
				negative = append(negative, tag)
			} else if customStance.MatchString(key) || customCamera.MatchString(key) {
				positive = append(positive, tag)
			} else if poseTag.MatchString(key) || cordTag.MatchString(key) && (floatingTag.MatchString(key) || !attachedTag.MatchString(key)) {
				continue
			} else if req.view == 2 && (strings.Contains(key, "heterochromia") || strings.Contains(key, "both eyes") || strings.Contains(key, "right eye")) {
				continue
			} else if req.view != 3 || !faceTag.MatchString(key) {
				if req.view == 2 && eyeColor.MatchString(key) {
					if sideEye {
						continue
					}
					sideEye = true
				}
				if key == "adult woman" || key == "adult man" || key == "1girl" || key == "1boy" || key == "1woman" || key == "1man" {
					anchors = append(anchors, tag)
				} else if anchorTag.MatchString(key) && !detailTag.MatchString(key) && !cordTag.MatchString(key) {
					if len(shapePos) > 0 && (key == "long hair" || key == "very long hair") && !waiWeightedTag.MatchString(tag) {
						// Keep the specified endpoint more salient than a generic length.
						continue
					}
					if waiPlainTag.MatchString(strings.ToLower(tag)) {
						weight := "1.18"
						if req.emphasize {
							weight = "1.3"
						}
						tag = "(" + tag + ":" + weight + ")"
					}
					anchors = append(anchors, tag)
				} else if garmentTag.MatchString(key) && clothingColor.MatchString(key) && !detailTag.MatchString(key) && !cordTag.MatchString(key) {
					if whiteShirt.MatchString(key) && waiPlainTag.MatchString(strings.ToLower(tag)) {
						tag = "(" + tag + ":1.18)"
					}
					clothing = append(clothing, tag)
				} else {
					other = append(other, tag)
				}
			}
		}
	}
	// Keep the same character tokens before camera-dependent text in all panels.
	base := append([]string{"solo"}, stylePos...)
	base = append(base, anchors...)
	base = append(base, shapePos...)
	base = append(base, clothing...)

	if req.waiStyle == "soft_muted" && !explicitSketch.MatchString(all) {
		negative = append(negative, "unfinished sketch, uncolored lineart, coloring book, inconsistent shading")
	}
	positive = append(base, positive[1+len(stylePos):]...)
	positive = append(positive, "head to toe, feet visible, centered, simple background, equal small margins above head and below feet")
	if req.emphasize {
		positive = append(positive, "(feet in frame:1.2), uniform scale")
	}
	positive = append(positive, other...)
	return reconcileWAITags(compactWAI(strings.Join(positive, ", ")), compactWAI(strings.Join(negative, ", ")))
}

// Query only fixed node names on the supervisor's managed connection. Never
// persist filenames, provider responses, reference pixels or attachment IDs.
func probeGuidance(parent context.Context, c *comfyClient) string {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	var missing []string
	for _, spec := range []struct{ node, field, match string }{
		{"IPAdapterAdvanced", "", ""}, {"IPAdapterModelLoader", "ipadapter_file", "plus.*sdxl|sdxl.*plus"},
		{"CLIPVisionLoader", "clip_name", "vit.h|vit.big.g"},
		{"ControlNetApplyAdvanced", "", ""}, {"ControlNetLoader", "control_net_name", "(xl.*(pose|canny|lineart|softedge)|(pose|canny|lineart|softedge).*xl)"},
	} {
		req, err := http.NewRequestWithContext(ctx, "GET", c.base+"/object_info/"+spec.node, nil)
		if err != nil {
			return "探测不可用"
		}
		resp, err := c.client.Do(req)
		if err != nil {
			return "探测不可用"
		}
		var nodes map[string]struct {
			Input struct{ Required map[string][]json.RawMessage }
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&nodes)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			return "探测不可用"
		}
		node, ok := nodes[spec.node]
		if ok && spec.field != "" {
			ok = false
			var names []string
			values := node.Input.Required[spec.field]
			if len(values) > 0 && json.Unmarshal(values[0], &names) == nil {
				match := regexp.MustCompile("(?i)" + spec.match)
				for _, name := range names {
					if match.MatchString(name) {
						ok = true
						break
					}
				}
			}
		}
		if !ok {
			missing = append(missing, spec.node)
		}
	}
	if len(missing) > 0 {
		return "未检出节点或匹配权重：" + strings.Join(missing, ", ")
	}
	return "发现候选节点和权重，兼容性未验证"
}

type viewCandidate struct {
	job       imageJob
	pixels    []byte
	retryable bool
}

func (g *nativeGateway) renderView(ctx context.Context, config imageConfig, req imageRequest) (viewCandidate, string) {
	if ctx.Err() != nil {
		return viewCandidate{}, "请求取消或超时"
	}
	job, err := queueToolImage(g.stateDir(), config, req)
	if err != nil {
		switch {
		case strings.HasPrefix(err.Error(), "prompt "):
			return viewCandidate{}, "prompt 语法错误或合并视角标签后超长"
		case strings.HasPrefix(err.Error(), "negative "):
			return viewCandidate{}, "negative 合并视角标签后超长"
		case strings.HasPrefix(err.Error(), "three_view requires"):
			return viewCandidate{}, "mode: three_view 需要 WAI 竖图"
		}
		return viewCandidate{}, "无法排队，请检查 WAI、竖图尺寸和标签长度"
	}
	defer frontInputs.Delete(job.ID)
	out := g.awaitImage(ctx, job.ID)
	if out.problem != "" {
		record, _ := readImageJob(g.stateDir(), job.ID)
		return viewCandidate{job: job, retryable: record.Phase == "failed" || record.Phase == "completed"}, out.problem
	}
	if job.ProbeGuidance || len(req.front) > 0 {
		record, _ := readImageJob(g.stateDir(), job.ID)
		job.GuidanceStatus = record.GuidanceStatus
		if job.GuidanceStatus == "" {
			job.GuidanceStatus = "未获得引导执行记录，按文本回退处理"
		}
	}
	cfg, e := png.DecodeConfig(bytes.NewReader(out.png))
	if e != nil || cfg.Width != req.Width || cfg.Height != req.Height {
		return viewCandidate{job: job, retryable: true}, "输出尺寸不符"
	}
	return viewCandidate{job: job, pixels: out.png}, ""
}

func (g *nativeGateway) threeViews(parent context.Context, req imageRequest, opt imageReviewOptions) generatedImage {
	// Reserve time for PNG encoding, base64 and the stdio bridge.
	ctx, cancel := context.WithTimeout(parent, 640*time.Second)
	defer cancel()
	refNote := ""
	if opt.reference != "" {
		if pixels := g.refs.get(opt.reference); len(pixels) > 0 {
			refNote = g.referenceTraits(ctx, pixels, &req, opt.requirements)
		} else if g.completedImage(opt.reference).problem != "" {
			return generatedImage{problem: "参考图 ID 不存在或已过期，请重新附图。"}
		} else {
			refNote = "PNG 任务 ID 仅探测，未识别。"
		}
	}
	config, err := loadImageConfig(g.stateDir())
	if err != nil {
		return generatedImage{problem: "无法加载 WAI 配置"}
	}
	var views [3]viewCandidate
	deadline, _ := ctx.Deadline()
	retryNote := ""
	for i, a := range angles {
		req.view = i + 1
		if i == 1 && opt.frontGuidance {
			// Prepare one shared copy. Never replace the front shown to the user.
			req.front = squareFront(views[0].pixels)
		}
		req.probeGuidance = i == 0 && opt.reference != ""
		v, problem := g.renderView(ctx, config, req)
		if problem != "" && v.retryable && retryNote == "" && time.Until(deadline) > time.Duration(3-i)*waiRedrawTimeout {
			req.Seed = &v.job.Seed
			sub, stop := context.WithTimeout(ctx, waiRedrawTimeout)
			retry := req
			retry.front = nil
			v, problem = g.renderView(sub, config, retry)
			if len(req.front) > 0 {
				v.job.GuidanceStatus = "引导任务失败，重试降级为文本"
			}
			stop()
			retryNote = a.name + "首次出图失败，已单独重试。"
		}
		if problem != "" {
			return generatedImage{problem: a.name + "：" + problem}
		}
		views[i] = v
		req.Seed = &views[0].job.Seed
	}
	notes := []string{fmt.Sprintf("正／侧／背三列，seed %d；未验证身份一致性。", *req.Seed)}
	if opt.correctedSize {
		notes = append(notes, "横版整图尺寸已转换为每列 768×1280。")
	}
	if retryNote != "" {
		notes = append(notes, retryNote)
	}
	if opt.reference != "" {
		notes = append(notes, refNote+" 外部像素未传入绘图器。"+views[0].job.GuidanceStatus)
	}
	enabled := views[0].job.advancedValue("review") == "开"
	if opt.enabled != nil {
		enabled = *opt.enabled
	}
	if !enabled {
		notes = append(notes, "未启用审图。")
	} else {
		notes = append(notes, g.reviewViews(ctx, config, req, &views, retryNote != "", opt.requirements)...)
	}
	if parent.Err() != nil {
		return generatedImage{problem: "请求取消或超时"}
	}
	if opt.frontGuidance {
		for i := 1; i < 3; i++ {
			if len(req.front) == 0 {
				views[i].job.GuidanceStatus = "正面引导副本准备失败，降级为文本"
			} else if views[i].job.GuidanceStatus == "" {
				views[i].job.GuidanceStatus = "未收到引导状态，是否生效未知"
			}
			notes = append(notes, angles[i].name+"："+views[i].job.GuidanceStatus)
		}
	} else {
		notes = append(notes, "正面引导已关闭，侧背使用文字。")
	}
	return g.publishViews(parent, config.Output, views, strings.Join(notes, "\n"))
}

func redrawView(req imageRequest, panel int, focus []string) imageRequest {
	req.view, req.emphasize, req.probeGuidance = panel, true, false
	if panel == 1 {
		req.front = nil
	}
	if revised := focusWAITags(req.Prompt, focus); revised != "" {
		req.Prompt = revised
	}
	return req
}

func (g *nativeGateway) reviewViews(ctx context.Context, config imageConfig, req imageRequest, views *[3]viewCandidate, retried bool, requirements string) []string {
	notes := make([]string, 4)
	deadline, _ := ctx.Deadline()
	frontLocked := strings.HasPrefix(views[1].job.GuidanceStatus, frontApplied) || strings.HasPrefix(views[2].job.GuidanceStatus, frontApplied)
	data, _ := json.Marshal(map[string]string{"original_requirements": requirements, "positive_tags": req.Prompt, "negative_tags": req.Negative})
	check := func(v [3]viewCandidate) (waiReviewResult, string) {
		pixels := sheetPNG(ctx, v)
		if len(pixels) == 0 {
			return waiReviewResult{}, "无法准备三列预览"
		}
		return g.checkWAIView(ctx, pixels, string(data), true)
	}
	// Judge the original sheet before spending the single shared retry. Panel
	// scores rank local defects only; they cannot overrule an identity outlier.
	sheet, sheetWhy := check(*views)
	var panels [3]waiReviewResult
	var criteria [3]string
	target := -1
	for i, a := range angles {
		v := views[i]
		raw, _ := json.Marshal(map[string]string{"original_requirements": requirements, "panel_view": a.pose, "positive_tags": v.job.Prompt, "negative_tags": v.job.Negative})
		criteria[i] = string(raw)
		p, why := g.checkWAIPixels(ctx, v.pixels, criteria[i])
		status := "本列可见要求审图通过"
		if why != "" {
			status = why
		} else {
			panels[i] = p
			if p.Verdict == "mismatch" {
				status = "本列不符：" + p.Reason
				if i == 0 && frontLocked {
					status += "（已作视觉条件，未单独替换）"
				} else if target < 0 || *p.Score < *panels[target].Score {
					target = i
				}
			}
		}
		notes[i] = a.name + "：" + status
	}
	if sheetWhy != "" {
		notes[3] = "未完成跨列检查：" + sheetWhy + "，保留原图"
		return notes
	}
	cross := sheet.Verdict == "mismatch"
	notes[3] = "跨列检查未发现可见偏差"
	if cross {
		notes[3] = "跨列不符：" + sheet.Reason
		if sheet.Panel == 0 {
			sheet.Panel = explicitPanel(sheet.Reason)
		}
		if sheet.Panel < 1 || sheet.Panel > len(angles) {
			notes[3] += "（未定位单列，保留原图）"
			return notes
		}
		target = sheet.Panel - 1
		notes[3] += "（最差列：" + angles[target].name + "）"
		if target == 0 && frontLocked {
			notes[3] += "正面已作视觉条件，未单独替换"
			return notes
		}
	}
	if target < 0 {
		return notes
	}
	name := angles[target].name
	if retried || ctx.Err() != nil || time.Until(deadline) <= waiRedrawTimeout+2*waiReviewTimeout {
		return append(notes, name+"未重画：次数或时间预算不足")
	}
	before := panels[target]
	focus := before.Focus
	if cross && len(sheet.Focus) > 0 {
		focus = sheet.Focus
	}
	sub, stop := context.WithTimeout(ctx, waiRedrawTimeout)
	redo, problem := g.renderView(sub, config, redrawView(req, target+1, focus))
	stop()
	if problem != "" {
		return append(notes, name+"重画失败，保留原列")
	}
	trial := *views
	trial[target] = redo
	next, why := check(trial)
	if why != "" {
		return append(notes, name+"重画后跨列复审失败，保留原列："+why)
	}
	// Cross-column repairs must improve the sheet. A local repair may keep
	// a passing sheet unchanged, but must improve the affected panel.
	if *next.Score < *sheet.Score || cross && *next.Score == *sheet.Score {
		return append(notes, name+"重画后跨列未改善，保留原列："+next.Reason)
	}
	local, why := g.checkWAIPixels(ctx, redo.pixels, criteria[target])
	if why != "" {
		return append(notes, name+"重画后单列复审失败，保留原列："+why)
	}
	if before.Score == nil && local.Verdict != "pass" || before.Score != nil && (*local.Score < *before.Score || !cross && *local.Score == *before.Score) {
		return append(notes, name+"重画后单列未改善或退步，保留原列："+local.Reason)
	}
	*views = trial
	notes[target] = name + "：重画后本列可见要求审图通过"
	if local.Verdict != "pass" {
		notes[target] = name + "：重画后本列仍有不符：" + local.Reason
	}
	if before.Verdict == "mismatch" {
		notes[target] += "（初审：" + before.Reason + "）"
	}
	if cross {
		notes[3] = name + "已按跨列检查重画（初审：" + sheet.Reason + "）；"
	} else {
		notes[3] = ""
	}
	if next.Verdict == "pass" {
		notes[3] += "跨列复审未发现可见偏差"
	} else {
		notes[3] += "跨列评分提高，仍有不符：" + next.Reason
	}
	return notes
}

// CLIP Vision scales the short edge to 224 and then center-crops. A plain
// 768x1280 panel would lose the top and bottom 256 pixels before encoding.
func squareFront(data []byte) []byte {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > cfg.Height || cfg.Height > 1536 || cfg.Width*cfg.Height > 1<<20 {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, cfg.Height, cfg.Height))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(dst, img.Bounds().Add(image.Pt((cfg.Height-cfg.Width)/2, 0)), img, image.Point{}, draw.Over)
	var buf bytes.Buffer
	if png.Encode(&buf, dst) != nil {
		return nil
	}
	return buf.Bytes()
}

func sheetPNG(ctx context.Context, views [3]viewCandidate) []byte {
	first := views[0].job
	canvas := image.NewRGBA(image.Rect(0, 0, 3*first.Width, first.Height))
	draw.Draw(canvas, canvas.Bounds(), image.White, image.Point{}, draw.Src)
	for i, v := range views {
		img, err := png.Decode(bytes.NewReader(v.pixels))
		if err != nil || ctx.Err() != nil {
			return nil
		}
		draw.Draw(canvas, img.Bounds().Add(image.Pt(i*first.Width, 0)), img, image.Point{}, draw.Over)
	}
	var buf bytes.Buffer
	if png.Encode(&buf, canvas) != nil || buf.Len() > 11<<20 || ctx.Err() != nil {
		return nil
	}
	return buf.Bytes()
}

func (g *nativeGateway) publishViews(ctx context.Context, output string, views [3]viewCandidate, note string) generatedImage {
	fail := generatedImage{problem: "三视图合成或保存失败。"}
	first := views[0].job
	pixels := sheetPNG(ctx, views)
	id, err := newImageID()
	if err != nil || len(pixels) == 0 || ctx.Err() != nil {
		return fail
	}
	path := filepath.Join(output, id+".png")
	job := imageJob{Schema: 1, ID: id, Workflow: first.Workflow, Portable: first.Portable, Created: first.Created, Finished: time.Now().UTC().Format(time.RFC3339Nano), Phase: "completed", Image: path, ContentType: "image/png", Width: first.Width * 3, Height: first.Height, Seed: first.Seed}
	if atomicWrite(path, pixels) != nil {
		return fail
	}
	if writeImageJob(g.stateDir(), job) != nil {
		os.Remove(path)
		return fail
	}
	return generatedImage{id: id, png: pixels, review: "\n" + note}
}
