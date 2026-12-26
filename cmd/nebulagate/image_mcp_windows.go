package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const imageFunction = "generate_image"
const imageToolTimeout = 660 * time.Second
const imageDescription = `Generate only when the user asks to draw, generate, or edit an image; when asked, you may output a brief lead-in message, then call this tool immediately in the same turn without pausing to wait for another confirmation. Copy the original visual request verbatim (including Chinese and exclusions) into requirements. Use short comma-separated English/Danbooru tags, essentials first. Put explicit edits in prompt; optionally split remaining tags among subject, outfit, style_tags and composition without repeating. Bind colors and motifs to parts (gold trim on cuffs); separate iris from glow, base from highlights. Keep each subject's tags together. Only unwanted features in negative, never NOT X in prompt. Transfer only requested reference aspects, edits override guesses. Never invent unseen details.
Default to a single illustration. For scenes put the main place or action FIRST in prompt, then the framing and big shapes. Use scene for near/middle/far relationships and lighting. Use props for minor details last, specifying size, count, color and placement in one phrase. When a single illustration has 2+ distinct characters, explicit spatial placement (left/center/right, foreground/background, corners), or contrasting subject/object colors that could bleed, proactively pass regions (1–3 distinct areas): put ONLY shared setting, lighting, camera, total count (e.g. 2girls) and global style in prompt/scene/style_tags, and isolate each region's own character/object, colors, outfit and local action in regions[].tags. For a distant setting show an open sightline, e.g. wide establishing shot, outdoors, horizon. Keep tags short. Never lead with style boilerplate. Use no humans for an empty scene. Do not use style:soft_muted merely because the user provided a style reference; use it only for an explicit muted palette. Translate the request into compact scene-specific tags: subject and action, spatial relationships, setting, light, medium, camera. For scenery or objects do not invent people, outfits or white backgrounds. Use 1216x832 for a requested landscape, 832x1216 for portrait, 1024x1024 for square unless the user specifies otherwise. To borrow traits from an attached image use mode:"single", reference_id from this chat, reference_scope:"style" for rendering only, "subject" for appearance only, "both" for both; set reference_guidance:true ONLY when the user explicitly wants stronger visual fidelity from that attached reference via locally authorized IP-Adapter Plus SDXL (explicit prompt edits always take priority; omit or false for text-only trait extraction). Do not invent IDs, never pass paths or URLs.
Only when explicitly asked to follow an attachment's outlines or layout, use mode:"single", reference_id and controlnet:"canny" (contours only; omit reference_scope unless also borrowing traits). Never combine with IP-Adapter, repaint or three views. Report actual guidance or fallback.
For 三视图 / 正侧背 / front-side-back turnaround call once with mode:"three_view", shared tags, and any explicit pose in composition. Default upright, eye level. Automatic local side/back guidance from this call's front only. One ordered full-length white-background PNG. Omit review unless explicitly requested; report actual guidance, review and uncertainties from the result. Never claim verified consistency. For scenes preserve actions, spatial relations, camera and lighting.
Keep explicit counts attached to their objects; never invent an exact count. Preserve distant features as separate tags. Omit dimensions for launcher defaults (normally 832x1216); single: 64–2048 per side, multiples of 8, at most 4194304 pixels. Three-view panels: maximum 1536 per side and 1048576 pixels. Set review:true for requested review; compares candidate to text, not reference pixels. At most one targeted redraw. Stop on failure or unavailable review; don't call again automatically.`

var imageSchema = json.RawMessage(`{
 "type":"object","additionalProperties":false,"required":["prompt"],"properties":{
 "scene":{"type":"string","maxLength":320,"description":"Single illustration setting, depth, background, weather and lighting. Main subject stays in prompt."},
 "props":{"type":"string","maxLength":320,"description":"Single illustration secondary objects only. One compact count-color-object-location phrase per prop."},
 "regions":{"type":"array","minItems":1,"maxItems":3,"description":"Single illustration regional conditioning (1–3 distinct areas). Use proactively for 2+ characters, explicit left/center/right or foreground/background placement, or contrasting colors. Keep shared setting/lighting/camera/count/style in prompt/scene/style_tags; isolate each region's own appearance, color, outfit and action in tags.","items":{"type":"object","additionalProperties":false,"required":["area","tags"],"properties":{"area":{"type":"string","enum":["left","center","right","top","bottom","top_left","top_right","bottom_left","bottom_right","foreground","background"],"description":"Semantic canvas position."},"tags":{"type":"string","minLength":1,"maxLength":320,"description":"Short comma-separated English positive tags exclusive to this region. No NOT tags."},"strength":{"type":"number","minimum":0.3,"maximum":1.2,"description":"Optional regional conditioning strength (default 0.8)."}}}},
 "subject":{"type":"string","maxLength":320,"description":"Short count, identity, hair, iris and prop tags."},
 "outfit":{"type":"string","maxLength":320,"description":"Only requested layers, each color attached to its garment or trim."},
 "style_tags":{"type":"string","maxLength":320,"description":"Linework, shading, palette, materials."},
 "composition":{"type":"string","maxLength":320,"description":"Explicit pose, camera and framing tags. Omit sheet layout."},
 "prompt":{"type":"string","minLength":1,"maxLength":4000,"description":"Short positive tags. For three_view use shared identity, clothing and style; no angle/layout tags. Separate hair base color, length, outer garment base color, hood up/down, accents and attached details, e.g. thin red cords attached to jacket hem. Preserve explicit style."},
 "negative":{"type":"string","maxLength":2000,"description":"Short unwanted tags only. No features requested in prompt."},
 "style":{"type":"string","enum":["soft_muted"],"description":"Optional WAI fine linework, soft shading, muted colors. Use only for a requested matching look, never for conflicting styles. Omit for normal generation."},
 "review":{"type":"boolean","description":"Override the WAI automatic review profile for this call. At most one redraw."},
 "edit_id":{"type":"string","pattern":"^[0-9a-f]{32}$","description":"Only for explicitly requested local repaint of an attached image. Requires mode single and inpaint_region. Omit dimensions and reference options. Original size, opaque 8-bit PNG/JPEG only."},
 "inpaint_region":{"type":"string","enum":["left","center","right","top","bottom","top_left","top_right","bottom_left","bottom_right"],"description":"Single geometric edit area with inward feather. Requires edit_id."},
 "denoise":{"type":"number","minimum":0.25,"maximum":0.7,"description":"Local repaint only, default 0.45."},
 "requirements":{"type":"string","minLength":1,"maxLength":4000,"description":"Verbatim user visual requirements including exclusions. Explicit three-view requests select three_view when mode omitted."},
 "mode":{"type":"string","enum":["single","three_view"],"description":"Use three_view for 三视图. Width/height are per portrait. single forces one ordinary render."},
 "controlnet":{"type":"string","enum":["canny"],"description":"Explicit opt-in only. Single WAI SDXL contour guidance from a current attached reference_id. Omit for off. No IP-Adapter, repaint or three views. Uses native Union Canny, reports fallback."},
 "controlnet_strength":{"type":"number","minimum":0.1,"maximum":1,"description":"Canny only, default 0.65."},
 "controlnet_end":{"type":"number","minimum":0.4,"maximum":0.95,"description":"Canny only, end of conditioning as a fraction of sampling, default 0.8."},
 "reference_scope":{"type":"string","enum":["style","subject","both"],"description":"Required with an attached image in single mode except contour-only Canny. Selects traits to borrow and the optional IP-Adapter profile."},
 "reference_id":{"type":"string","pattern":"^[0-9a-f]{32}$","description":"For single (with reference_scope) or three_view, attached in-memory ID from this chat (5 minutes; never a path or URL) authorizes idle local vision to fill missing tags, and when reference_guidance:true in single mode authorizes sanitized temporary IP-Adapter Plus SDXL conditioning. PNG job IDs retain probe only."},
 "reference_guidance":{"type":"boolean","description":"Explicit opt-in for single mode only (requires reference_id and reference_scope). Conditions on the sanitized in-memory attached reference via locally authorized IP-Adapter Plus SDXL (style/subject/both) while prioritizing explicit user edits, with automatic text fallback. Omit or false for text-only trait extraction."},
 "front_guidance":{"type":"boolean","description":"Automatic for three_view; false disables. Uses this call's generated front via locally authorized IP-Adapter Plus SDXL, text fallback."},
 "front_profile":{"type":"string","enum":["linear","style"],"description":"Three views only. Omit for normal identity guidance. Use style to transfer rendering style with more pose freedom."},
 "front_side_weight":{"type":"number","minimum":0.1,"maximum":0.8,"description":"Optional side guidance weight. Default 0.55."},
 "front_back_weight":{"type":"number","minimum":0.1,"maximum":0.8,"description":"Optional back guidance weight. Default 0.42."},
 "front_start":{"type":"number","minimum":0,"maximum":0.5,"description":"Optional guidance start fraction. Default 0."},
 "front_end":{"type":"number","minimum":0.4,"maximum":1,"description":"Optional guidance end fraction. Default 0.75. Must exceed front_start by at least 0.2."},
 "width":{"type":"integer","minimum":64,"maximum":2048,"multipleOf":8},
 "height":{"type":"integer","minimum":64,"maximum":2048,"multipleOf":8},
 "seed":{"type":"integer","minimum":-1,"maximum":281474976710655}
}}`)

// Reject ambiguous JSON before interpreting a message as an instruction.
func uniqueJSON(raw []byte) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 64 {
			return false
		}
		t, err := d.Token()
		if err != nil {
			return false
		}
		if t != json.Delim('{') && t != json.Delim('[') {
			return true
		}
		seen := map[string]bool{}
		for d.More() {
			if t == json.Delim('{') {
				k, _ := d.Token()
				key := k.(string)
				if seen[key] {
					return false
				}
				seen[key] = true
			}
			if !value(depth + 1) {
				return false
			}
		}
		_, err = d.Token()
		return err == nil
	}
	return value(0)
}

type imageReviewOptions struct {
	control                                         *cannyControl
	retrySpent                                      bool
	invalid                                         string
	frontGuidance, referenceGuidance, correctedSize bool
	mode, reference, scope                          string
	enabled                                         *bool
	requirements                                    string
}

func (g *nativeGateway) imageContract() (string, json.RawMessage) {
	c, err := readChoices(g.stateDir())
	if err != nil || !c.Portable || !locateImageModel(c.Checkpoint).anima {
		return imageDescription, imageSchema
	}
	return "Generate a single Anima image only when explicitly requested. Use natural language, tags or both. Preserve user wording. Put exclusions in negative. No SDXL adapters, repaint or turnaround.", json.RawMessage(`{
		"type":"object","additionalProperties":false,"required":["prompt"],"properties":{
		"prompt":{"type":"string","minLength":1,"maxLength":4000},
		"negative":{"type":"string","maxLength":2000},
		"requirements":{"type":"string","minLength":1,"maxLength":4000},
		"width":{"type":"integer","minimum":64,"maximum":2048,"multipleOf":8},
		"height":{"type":"integer","minimum":64,"maximum":2048,"multipleOf":8},
		"seed":{"type":"integer","minimum":-1,"maximum":281474976710655}}}`)
}

func toolInput(raw []byte) (imageRequest, imageReviewOptions, bool) {
	return modelToolInput(raw, false)
}

func modelToolInput(raw []byte, anima bool) (imageRequest, imageReviewOptions, bool) {
	req := imageRequest{Workflow: waiID, guidance: defaultFrontTuning()}
	var review imageReviewOptions
	var subject, outfit, styleTags, composition, scene, props string
	var rawRegions json.RawMessage
	var fields map[string]json.RawMessage
	if len(raw) > imageMaxRequestBody || !uniqueJSON(raw) || json.Unmarshal(raw, &fields) != nil {
		return req, review, false
	}
	allowed := map[string]any{"prompt": &req.Prompt, "negative": &req.Negative, "width": &req.Width, "height": &req.Height, "seed": &req.Seed,
		"scene": &scene, "props": &props, "regions": &rawRegions, "subject": &subject, "outfit": &outfit, "style_tags": &styleTags, "composition": &composition,
		"front_profile": &req.guidance.profile, "front_side_weight": &req.guidance.side, "front_back_weight": &req.guidance.back, "front_start": &req.guidance.start, "front_end": &req.guidance.end,
		"mode": &review.mode, "front_guidance": &review.frontGuidance, "reference_guidance": &review.referenceGuidance, "reference_id": &review.reference, "reference_scope": &review.scope, "review": &review.enabled, "requirements": &review.requirements, "style": &req.waiStyle}
	edit := &localEdit{strength: 0.45}
	cn := &cannyControl{strength: .65, end: .8}
	var control string
	allowed["controlnet"], allowed["controlnet_strength"], allowed["controlnet_end"] = &control, &cn.strength, &cn.end
	allowed["edit_id"], allowed["inpaint_region"], allowed["denoise"] = &edit.id, &edit.area, &edit.strength
	bad := func(field string) (imageRequest, imageReviewOptions, bool) {
		review.invalid = field
		return req, review, false
	}
	for name, v := range fields {
		if allowed[name] == nil {
			return bad("unknown field")
		}
		if string(v) == "null" || json.Unmarshal(v, allowed[name]) != nil {
			return bad(name)
		}
	}
	if fields["mode"] == nil && wantsThreeViews(review.requirements) {
		review.mode = "three_view"
	}
	if fields["mode"] == nil && review.mode == "" && fields["reference_scope"] != nil {
		review.mode = "single"
	}
	three := review.mode == "three_view"
	if anima && (three || fields["edit_id"] != nil || fields["controlnet"] != nil || review.referenceGuidance || fields["style"] != nil) {
		return bad(errAnimaFeature.Error())
	}
	if fields["controlnet"] != nil || fields["controlnet_strength"] != nil || fields["controlnet_end"] != nil {
		if control != "canny" || !cn.valid() || review.mode != "single" || !imageJobID.MatchString(review.reference) || review.referenceGuidance || review.frontGuidance || fields["edit_id"] != nil {
			return bad("controlnet:canny requires single, current reference_id, strength 0.1..1 and end 0.4..0.95; no IP-Adapter or repaint")
		}
		review.control = cn
	}
	if fields["edit_id"] != nil || fields["inpaint_region"] != nil || fields["denoise"] != nil {
		if review.mode != "single" || !imageJobID.MatchString(edit.id) || !validRegionArea(edit.area) || edit.area == "foreground" || edit.area == "background" || edit.strength < 0.25 || edit.strength > 0.7 || fields["reference_id"] != nil || fields["reference_guidance"] != nil || req.Width != 0 || req.Height != 0 {
			return bad("local repaint requires single, edit_id and inpaint_region, without resizing or reference options")
		}
		req.edit = edit
	}
	if fields["front_guidance"] == nil {
		review.frontGuidance = three
	}
	for _, name := range []string{"front_profile", "front_side_weight", "front_back_weight", "front_start", "front_end"} {
		if fields[name] != nil && !review.frontGuidance {
			return bad(name + " requires front_guidance:true")
		}
	}
	if fields["front_profile"] != nil && req.guidance.profile == "" {
		return bad("front_profile")
	}
	if field := req.guidance.invalid(); field != "" {
		return bad(field)
	}
	switch {
	case fields["mode"] != nil && !three && review.mode != "single":
		return bad("mode")
	case fields["reference_scope"] != nil && (review.mode != "single" || review.reference == "" || (review.scope != "style" && review.scope != "subject" && review.scope != "both")):
		return bad("reference_scope")
	case fields["reference_id"] != nil && ((!three && review.scope == "" && review.control == nil) || !imageJobID.MatchString(review.reference)):
		return bad("reference_id")
	case review.referenceGuidance && (three || review.reference == "" || (review.scope != "style" && review.scope != "subject" && review.scope != "both")):
		if three {
			return bad("reference_guidance requires single")
		}
		return bad("reference_guidance requires reference_id and reference_scope")
	case review.frontGuidance && !three:
		return bad("front_guidance requires three_view")
	case strings.TrimSpace(req.Prompt) == "" || utf8.RuneCountInString(req.Prompt) > imageMaxPrompt:
		return bad("prompt")
	case fields["style"] != nil && req.waiStyle != "soft_muted":
		return bad("style")
	case fields["requirements"] != nil && (strings.TrimSpace(review.requirements) == "" || utf8.RuneCountInString(review.requirements) > imageMaxPrompt):
		return bad("requirements")
	case utf8.RuneCountInString(req.Negative) > imageMaxNegative:
		return bad("negative")
	case fields["width"] != nil && !imageDimensionOK(req.Width):
		return bad("width (64..2048, multiple of 8)")
	case fields["height"] != nil && !imageDimensionOK(req.Height):
		return bad("height (64..2048, multiple of 8)")
	case req.Seed != nil && (*req.Seed < -1 || *req.Seed > imageMaxSeed):
		return bad("seed")
	}
	if three && (fields["scene"] != nil || fields["props"] != nil || fields["regions"] != nil) {
		if fields["regions"] != nil {
			return bad("regions requires single")
		}
		return bad("scene and props require single")
	}
	if fields["regions"] != nil {
		regions, problem := parseToolRegions(rawRegions)
		if problem != "" {
			return bad(problem)
		}
		req.regions = regions
	}
	if subject+outfit+styleTags+composition+scene+props != "" {
		for name, value := range map[string]string{"scene": scene, "props": props, "subject": subject, "outfit": outfit, "style_tags": styleTags, "composition": composition} {
			if utf8.RuneCountInString(value) > 320 {
				return bad(name)
			}
		}
		sections := []string{subject, outfit, styleTags, composition}
		if scene != "" || props != "" {
			sections = []string{subject, outfit, composition, scene, styleTags, props}
		}
		if anima {
			for _, section := range sections {
				if section != "" {
					req.Prompt += ", " + section
				}
			}
			if utf8.RuneCountInString(req.Prompt) > imageMaxPrompt {
				return bad("prompt")
			}
		} else if !mergeWAIFields(&req, sections...) {
			return bad("structured tags: use shorter, balanced tags")
		}
	}
	if problem := isolateWAIRegions(&req); problem != "" {
		return bad(problem)
	}
	if three {
		if req.Width > 1536 || req.Height > 1536 {
			return bad("three_view width/height exceeds 1536")
		}
		if req.Width >= 1024 && req.Height >= 512 && req.Width > req.Height {
			review.correctedSize = true
			req.Width, req.Height = 768, 1280
		}
		if req.Width == 0 {
			req.Width = 768
		}
		if req.Height == 0 {
			req.Height = 1280
		}
		if req.Width >= req.Height {
			return bad("width/height: expected portrait panels")
		}
	}
	if three && req.Width*req.Height > 1<<20 {
		return bad("width * height exceeds 1048576 pixels")
	}
	if req.Width*req.Height > imageMaxPixels {
		return bad("width * height exceeds 4194304 pixels")
	}
	return req, review, true
}

type generatedImage struct {
	review      string
	id, problem string
	png         []byte
}

func (out generatedImage) text() string {
	if out.problem != "" {
		return out.problem
	}
	return fmt.Sprintf("Generated PNG. Job %s. Authenticated output: /v1/images/%s/output", out.id, out.id) + out.review
}

func (g *nativeGateway) generate(ctx context.Context, args []byte) generatedImage {
	cfg, configErr := loadImageConfig(g.stateDir())
	req, review, ok := modelToolInput(args, cfg.portable && cfg.workflowID() == animaID)
	if !ok {
		if review.invalid == "" {
			review.invalid = "JSON or request length"
		}
		return generatedImage{problem: "Invalid generate_image arguments: " + review.invalid}
	}
	ctx, cancel := context.WithTimeout(ctx, imageToolTimeout)
	defer cancel()
	if ctx.Err() != nil {
		return generatedImage{problem: "Image request canceled."}
	}
	if review.mode == "three_view" {
		return g.threeViews(ctx, req, review)
	}
	refNote := ""
	if e := req.edit; e != nil {
		select {
		case editSlot <- struct{}{}:
			defer func() { <-editSlot }()
		default:
			return generatedImage{problem: "Local repaint busy."}
		}
		if !e.prepare(g.refs.get(e.id)) {
			return generatedImage{problem: "Local repaint requires a current opaque 8-bit PNG/JPEG attachment, 64–1536 per side, multiples of 8, at most 1048576 pixels."}
		}
		req.Width, req.Height = e.src.Rect.Dx(), e.src.Rect.Dy()
		refNote = "局部重绘：" + e.area + "，选区外保留原图像素。"
	}
	guidePreNote := ""
	if review.reference != "" {
		pixels := g.refs.get(review.reference)
		if len(pixels) == 0 {
			return generatedImage{problem: "附件不存在或已过期，请重新附图。"}
		}
		var tuning referenceTuning
		var tuneNote string
		var useAdapter bool
		if review.referenceGuidance {
			// Measure explicit user edits BEFORE vision trait backfill so backfilled
			// reference colors are not mistaken for user overrides.
			tuning, tuneNote, useAdapter = selectReferenceTuning(req, review.scope, review.requirements)
			if !useAdapter {
				guidePreNote = tuneNote
			}
		}
		if review.referenceGuidance && useAdapter {
			cleanPixels, sanitizeWhy := sanitizeReferencePNG(pixels)
			if sanitizeWhy != "" {
				guidePreNote = sanitizeWhy
			} else {
				req.refInput = &referenceInput{png: cleanPixels, tuning: tuning, note: tuneNote}
			}
		}
		if review.control != nil {
			clean, why := sanitizeCannyPNG(pixels)
			if why != "" {
				guidePreNote = "ControlNet Canny · " + why
			} else {
				req.refInput = &referenceInput{png: clean, control: review.control}
			}
		}
		if review.scope != "" {
			refNote = g.scopedTraits(ctx, pixels, &req, review.requirements, review.scope)
		}
	}
	if ctx.Err() != nil {
		return generatedImage{problem: "Image request canceled."}
	}
	if configErr != nil {
		return generatedImage{problem: "Cannot queue image. Check the selected checkpoint and ComfyUI configuration."}
	}
	job, err := queueToolImage(g.stateDir(), cfg, req)
	if err != nil {
		var problem animaProblem
		if errors.As(err, &problem) {
			return generatedImage{problem: problem.Error()}
		}
		return generatedImage{problem: "Cannot queue image. Check the selected checkpoint and ComfyUI configuration."}
	}
	out := g.awaitImage(ctx, job.ID)
	editInputs.Delete(job.ID)
	referenceInputs.Delete(job.ID)
	guideStatus := guidePreNote
	if req.refInput != nil {
		if record, rerr := readImageJob(g.stateDir(), job.ID); rerr == nil {
			if out.problem != "" && record.Phase == "failed" && ctx.Err() == nil && strings.HasPrefix(record.GuidanceStatus, referenceApplied) {
				deadline, hasDeadline := ctx.Deadline()
				if !hasDeadline || time.Until(deadline) > 30*time.Second {
					// Clone the already validated job; a selection change must not
					// route a retry to another checkpoint or workflow.
					retryJob := job
					retryJob.ID, err = newImageID()
					retryJob.Created = time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
					if err == nil && writeImageJob(g.stateDir(), retryJob) == nil {
						review.retrySpent = true
						req.refInput = nil
						subCtx, stop := context.WithTimeout(ctx, waiRedrawTimeout)
						out = g.awaitImage(subCtx, retryJob.ID)
						stop()
						job = retryJob
						guideStatus = "参考像素引导任务失败，已自动重试并降级为文本"
					}
				}
			}
		}
	}
	if out.problem != "" {
		return out
	}
	out = g.reviewGeneratedImage(ctx, job, req, review, out)
	if req.refInput != nil {
		guideStatus = "未获得所选图片的参考引导执行记录，无法确认"
		if record, e := readImageJob(g.stateDir(), out.id); e == nil && record.GuidanceStatus != "" {
			guideStatus = record.GuidanceStatus
		}
	}
	if (strings.HasPrefix(guideStatus, referenceApplied) || strings.HasPrefix(guideStatus, cannyApplied)) && strings.HasSuffix(refNote, "，未直接使用参考图像素生成。") {
		refNote = strings.TrimSuffix(refNote, "，未直接使用参考图像素生成。") + "。"
	}
	if guideStatus != "" {
		if refNote != "" {
			refNote += "\n参考像素引导：" + guideStatus
		} else {
			refNote = "参考像素引导：" + guideStatus
		}
	}
	if refNote != "" {
		out.review = "\n" + refNote + out.review
	}
	return out
}

func (g *nativeGateway) awaitImage(ctx context.Context, id string) generatedImage {
	out := generatedImage{id: id}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_, _ = cancelImageJob(g.stateDir(), id)
			// A worker may have finished just as the deadline elapsed.
			if current, err := readImageJob(g.stateDir(), id); err == nil && current.Phase == "completed" {
				return g.completedImage(id)
			}
			out.problem = "Image request canceled or timed out."
			return out
		case <-ticker.C:
			current, err := readImageJob(g.stateDir(), id)
			if err != nil {
				continue
			} // transient replacement during a state change
			switch current.Phase {
			case "queued", "running":
				continue
			case "completed":
				return g.completedImage(id)
			case "canceled":
				out.problem = "Image job canceled."
			default:
				out.problem = "Image job failed. Check local job status."
			}
			return out
		}
	}
}

func (g *nativeGateway) completedImage(id string) generatedImage {
	out := generatedImage{id: id}
	if data, kind := g.outputBytes(id); kind == "image/png" {
		out.png = cleanPNG(data)
	}
	if len(out.png) == 0 {
		out.problem = "No valid PNG output."
	}
	return out
}

// Re-encode only pixels: Comfy PNG ancillary chunks can contain workflow details.
func cleanPNG(data []byte) []byte {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width > imageMaxDimension || cfg.Height > imageMaxDimension || cfg.Width*cfg.Height > imageMaxPixels {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	var buf bytes.Buffer
	if png.Encode(&buf, img) != nil {
		return nil
	}
	return buf.Bytes()
}

func supportedMCP(v string) bool {
	switch v {
	case "2025-03-26", "2025-06-18", "2025-11-25":
		return true
	}
	return false
}

func rpcID(raw json.RawMessage) string {
	var n int64
	var s string
	if len(raw) == 0 || len(raw) > 256 || string(raw) == "null" {
		return ""
	}
	if json.Unmarshal(raw, &n) == nil {
		return fmt.Sprint(n)
	}
	if json.Unmarshal(raw, &s) == nil {
		return ":" + s
	}
	return ""
}

func (g *nativeGateway) serveMCP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if len(r.Header.Values("Origin")) != 0 {
		gatewayError(w, 403, "Browser origins are not allowed.")
		return
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "application/json" {
		gatewayError(w, 415, "Expected application/json.")
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); len(r.Header.Values("MCP-Protocol-Version")) > 1 || v != "" && !supportedMCP(v) {
		gatewayError(w, 400, "Unsupported MCP protocol version.")
		return
	}
	session := r.Header.Get("Mcp-Session-Id")
	if len(r.Header.Values("Mcp-Session-Id")) > 1 || session != "" && !runID.MatchString(session) {
		gatewayError(w, 400, "Invalid session.")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, imageMaxRequestBody))
	if err != nil {
		gatewayError(w, 413, "Invalid or oversized request.")
		return
	}
	var msg map[string]json.RawMessage
	var method string
	var id json.RawMessage
	fail := func(code int, message string) {
		imageJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
	}
	reply := func(result any) { imageJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "result": result}) }
	if !json.Valid(body) {
		fail(-32700, "Parse error")
		return
	}
	if !uniqueJSON(body) || json.Unmarshal(body, &msg) != nil || string(msg["jsonrpc"]) != `"2.0"` ||
		json.Unmarshal(msg["method"], &method) != nil || method == "" || msg["result"] != nil || msg["error"] != nil ||
		msg["id"] != nil && rpcID(msg["id"]) == "" {
		fail(-32600, "Invalid request")
		return
	}
	id = msg["id"]
	var params map[string]json.RawMessage
	valid := msg["params"] == nil || json.Unmarshal(msg["params"], &params) == nil && params != nil
	if id == nil {
		if request := rpcID(params["requestId"]); valid && method == "notifications/cancelled" && request != "" {
			if cancel, ok := g.mcpCalls.Load(session + "/" + request); ok {
				cancel.(context.CancelFunc)()
			}
		}
		w.WriteHeader(202)
		return
	}
	if !valid {
		fail(-32602, "Invalid params")
		return
	}
	switch method {
	case "initialize":
		var v string
		if json.Unmarshal(params["protocolVersion"], &v) != nil || v == "" {
			fail(-32602, "Missing protocolVersion")
			return
		}
		if !supportedMCP(v) {
			v = "2025-11-25"
		}
		sid, err := newImageID()
		if err != nil {
			fail(-32603, "Initialization failed")
			return
		}
		w.Header().Set("Mcp-Session-Id", sid)
		reply(map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": struct{}{}}, "serverInfo": map[string]string{"name": "native-images", "version": "1.0"}})
	case "ping":
		reply(struct{}{})
	case "tools/list":
		description, schema := g.imageContract()
		reply(map[string]any{"tools": []any{
			map[string]any{"name": imageFunction, "description": description, "inputSchema": schema},
			map[string]any{"name": analyzeFunction, "description": analyzeDescription, "inputSchema": analyzeSchema},
		}})
	case "tools/call":
		var name string
		if json.Unmarshal(params["name"], &name) != nil || name != imageFunction && name != analyzeFunction {
			fail(-32602, "Unknown tool")
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		key := session + "/" + rpcID(id)
		if _, busy := g.mcpCalls.LoadOrStore(key, cancel); busy {
			fail(-32600, "Request already active")
			return
		}
		defer g.mcpCalls.Delete(key)
		defer slots.activity.begin()()
		if name == analyzeFunction {
			text, err := g.analyze(ctx, params["arguments"])
			if err != nil {
				text = err.Error()
			}
			reply(map[string]any{"isError": err != nil, "content": []any{map[string]string{"type": "text", "text": text}}})
			return
		}
		out := g.generate(ctx, params["arguments"])
		content := []any{map[string]string{"type": "text", "text": out.text()}}
		if out.problem == "" {
			if err := registerImageEcho(g.stateDir(), out.id, out.png); err != nil {
				content = append(content, map[string]string{"type": "text", "text": "PNG is available; text-only chat may not recognize it on reattachment."})
			}
			content = append(content, map[string]string{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(out.png)})
		}
		result := map[string]any{"isError": out.problem != "", "content": content}
		if out.problem == "" && out.review != "" {
			// Legacy file bridges replace content wholesale but preserve siblings.
			result["structuredContent"] = map[string]string{"job": out.id, "status": strings.TrimSpace(out.review)}
		}
		reply(result)
	default:
		fail(-32601, "Method not found")
	}
}
