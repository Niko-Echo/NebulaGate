package main

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The native gateway serves local and shared callers. Jobs and events live
// under <state>/images. Only local choices or image.json can select assets.

const (
	imageTick            = 2 * time.Second
	imageMaxPrompt       = 4000
	imageMaxNegative     = 2000
	imageMaxSession      = 128
	imageMinDimension    = 64
	imageMaxDimension    = 2048
	imageMaxPixels       = 4194304
	imageMaxSeed         = 1<<48 - 1
	imageMaxRequestBody  = 64 << 10
	imageMaxViewBytes    = 32 << 20
	imageListLimit       = 100
	imageStopBudget      = 55 * time.Second
	imageComfyPollPeriod = 500 * time.Millisecond
)

var imageJobID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var imageWorkflowID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var imageJobRoute = regexp.MustCompile(`^/v1/images/([0-9a-f]{32})(/(?:output|cancel))?$`)

var (
	errImageUnconfigured  = errors.New("画图后端未配置")
	errImageNotFound      = errors.New("任务不存在")
	errImageFinished      = errors.New("任务已结束")
	errImageComfyCanceled = errors.New("canceled")
)

var imageContentTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp",
}

// ---------- configuration ----------

type imageConfig struct {
	ipBase       string
	editBase string
	checkpoint   string
	advanced     settings
	portable     bool
	mode         string
	Schema       int    `json:"schema"`
	Python       string `json:"python"`
	Root         string `json:"root"`
	Workflows    string `json:"workflows"`
	Output       string `json:"output"`
	Port         int    `json:"port"`
	ReadyTimeout int    `json:"ready_timeout"`
	JobTimeout   int    `json:"job_timeout"`
}

func loadImageConfig(stateDir string) (imageConfig, error) {
	var cfg imageConfig
	c, e := readChoices(stateDir)
	if e != nil {
		return cfg, e
	}
	if c.WAI {
		if !c.Portable {
			return cfg, errImageUnconfigured
		}
		cfg = portableConfig()
		cfg.mode = c.Mode
		cfg.checkpoint = c.Checkpoint
		if cfg.checkpoint != "" {
			return cfg, nil
		}
		p, err := loadProfile(stateDir, waiBinding)
		if err != nil {
			return cfg, err
		}
		cfg.advanced = p.Applied
		return cfg, nil
	}
	cfg.mode = c.Mode
	err := readJSON(filepath.Join(stateDir, "image.json"), &cfg)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, errImageUnconfigured
	}
	if err != nil {
		return cfg, fmt.Errorf("画图配置无法读取")
	}
	if problem := cfg.problem(); problem != "" {
		return cfg, fmt.Errorf("画图配置无效：%s", problem)
	}
	return cfg, nil
}

// problem checks the shape of the config; entryProblem checks the
// user-prepared assets at use time so a missing E-side directory surfaces as
// a job failure instead of a startup error.
func (c imageConfig) problem() string {
	if c.Schema != 1 {
		return "schema 必须为 1"
	}
	for _, item := range [][2]string{{"python", c.Python}, {"root", c.Root}, {"workflows", c.Workflows}, {"output", c.Output}} {
		if !filepath.IsAbs(item[1]) || strings.ContainsRune(item[1], 0) {
			return item[0] + " 必须是完整绝对路径"
		}
	}
	if c.Port < 1 || c.Port > 65535 {
		return "port 必须在 1–65535 之间"
	}
	if c.ReadyTimeout <= 0 || c.JobTimeout <= 0 {
		return "ready_timeout 与 job_timeout 必须为正数"
	}
	return ""
}

func (c imageConfig) entryProblem() string {
	if c.portable && (!validCheckpoint(c.weight()) || !regular(c.weight())) {
		return "绘图权重缺失或路径无效"
	}
	if c.portable && c.workflowID() == animaID {
		if _, _, err := locateImageModel(c.checkpoint).companions(); err != nil {
			return err.Error()
		}
	}
	if !regular(c.Python) {
		return "ComfyUI Python 不存在：" + c.Python
	}
	if !regular(filepath.Join(c.Root, "main.py")) {
		return "ComfyUI 入口缺失：" + filepath.Join(c.Root, "main.py")
	}
	if info, err := os.Stat(c.Workflows); err != nil || !info.IsDir() {
		return "工作流目录不存在：" + c.Workflows
	}
	if err := os.MkdirAll(c.Output, 0700); err != nil {
		return "出图目录不可用：" + c.Output
	}
	return ""
}

// ---------- workflow templates ----------

type imageNode struct {
	ClassType string         `json:"class_type"`
	Inputs    map[string]any `json:"inputs"`
}

type imageFieldTarget struct {
	Node  string `json:"node"`
	Input string `json:"input"`
}

type imageTemplate struct {
	Schema   int                         `json:"schema"`
	Workflow map[string]imageNode        `json:"workflow"`
	Fields   map[string]imageFieldTarget `json:"fields"`
}

var imageFieldNames = []string{"positive", "negative", "width", "height", "seed"}

// validateImageTemplate enforces the template contract: every structured
// client field maps to an existing input of an existing node, so a job can
// only ever override pre-wired values. Templates with an invalid ID filename
// are rejected by the caller (imageWorkflowID).
func validateImageTemplate(tpl imageTemplate) error {
	if tpl.Schema != 1 {
		return errors.New("模板 schema 必须为 1")
	}
	if len(tpl.Workflow) == 0 {
		return errors.New("workflow 不能为空")
	}
	for id, node := range tpl.Workflow {
		if node.ClassType == "" {
			return fmt.Errorf("节点 %s 缺少 class_type", id)
		}
		if node.Inputs == nil {
			return fmt.Errorf("节点 %s 缺少 inputs", id)
		}
	}
	if len(tpl.Fields) == 0 {
		return errors.New("fields 不能为空")
	}
	for name, target := range tpl.Fields {
		if !slices.Contains(imageFieldNames, name) {
			return fmt.Errorf("未知字段 %s", name)
		}
		node, ok := tpl.Workflow[target.Node]
		if !ok {
			return fmt.Errorf("字段 %s 指向不存在的节点 %s", name, target.Node)
		}
		if _, ok := node.Inputs[target.Input]; !ok {
			return fmt.Errorf("节点 %s 缺少输入 %s", target.Node, target.Input)
		}
	}
	if _, ok := tpl.Fields["positive"]; !ok {
		return errors.New("fields 缺少 positive")
	}
	return nil
}

type imageWorkflowInfo struct {
	ID    string `json:"id"`
	Valid bool   `json:"valid"`
	Error string `json:"error,omitempty"`
}

func listImageWorkflows(dir string) ([]imageWorkflowInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []imageWorkflowInfo
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		info := imageWorkflowInfo{ID: id, Valid: true}
		if !imageWorkflowID.MatchString(id) {
			info.Valid, info.Error = false, "工作流 ID 无效（仅允许小写字母、数字、下划线和连字符）"
		} else if _, err := loadImageTemplate(dir, id); err != nil {
			info.Valid, info.Error = false, err.Error()
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b imageWorkflowInfo) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

//go:embed wai-v17.json
var waiTemplate []byte

func (c imageConfig) template(id string) (imageTemplate, error) {
	if !c.portable {
		return loadImageTemplate(c.Workflows, id)
	}
	var tpl imageTemplate
	if id != c.workflowID() {
		return tpl, fmt.Errorf("请选择 %s", c.workflowID())
	}
	layout := locateImageModel(c.weight())
	raw := waiTemplate
	if layout.anima {
		raw = animaTemplate
	}
	if err := json.Unmarshal(raw, &tpl); err != nil {
		return tpl, err
	}
	if layout.anima {
		clip, vae, err := layout.companions()
		if err != nil {
			return tpl, err
		}
		tpl.Workflow["1"].Inputs["unet_name"] = layout.name
		tpl.Workflow["clip"].Inputs["clip_name"] = clip
		tpl.Workflow["vae"].Inputs["vae_name"] = vae
	} else {
		tpl.Workflow["1"].Inputs["ckpt_name"] = layout.name
	}
	return tpl, validateImageTemplate(tpl)
}

func loadImageTemplate(dir, id string) (imageTemplate, error) {
	var tpl imageTemplate
	if !imageWorkflowID.MatchString(id) {
		return tpl, errors.New("工作流 ID 无效（仅允许小写字母、数字、下划线和连字符）")
	}
	if err := readJSON(filepath.Join(dir, id+".json"), &tpl); err != nil {
		return tpl, errors.New("工作流模板无法读取")
	}
	if err := validateImageTemplate(tpl); err != nil {
		return tpl, err
	}
	// An exported built-in template has no portable selection in file mode.
	if n := tpl.Workflow["1"]; id == waiID && n.ClassType == "CheckpointLoaderSimple" && n.Inputs["ckpt_name"] == "" {
		n.Inputs["ckpt_name"] = waiFile
	}
	return tpl, nil
}

// applyImageFields clones the validated template graph and overrides the
// pre-wired inputs with the job's structured fields. A negative seed means
// "random" and is replaced here so the record and the graph agree.
func applyImageFields(tpl imageTemplate, job imageJob) map[string]imageNode {
	graph := make(map[string]imageNode, len(tpl.Workflow))
	for id, node := range tpl.Workflow {
		inputs := make(map[string]any, len(node.Inputs))
		for name, value := range node.Inputs {
			inputs[name] = value
		}
		graph[id] = imageNode{ClassType: node.ClassType, Inputs: inputs}
	}
	seed := job.Seed
	if seed < 0 {
		var raw [8]byte
		rand.Read(raw[:])
		seed = int64(binary.LittleEndian.Uint64(raw[:]) & imageMaxSeed)
	}
	set := func(field string, value any) {
		target, ok := tpl.Fields[field]
		if !ok {
			return
		}
		graph[target.Node].Inputs[target.Input] = value
	}
	set("positive", job.Prompt)
	set("negative", job.Negative)
	set("width", job.Width)
	set("height", job.Height)
	set("seed", seed)
	if v := job.Advanced; job.Portable && job.Workflow != animaID && v != nil {
		inputs := graph["5"].Inputs
		inputs["sampler_name"], inputs["scheduler"] = v["sampler"], v["scheduler"]
		inputs["steps"], inputs["cfg"] = v.number("steps"), v.decimal("cfg")
	}
	applyRegionNodes(tpl, graph, job.Regions)
	return graph
}

// ---------- job records ----------

type imageJob struct {
	sharedLease bool // In-memory only: claimed alongside an existing text stream.
	LocalEdit bool `json:"local_edit,omitempty"`
	ProbeGuidance  bool     `json:"probe_guidance,omitempty"`
	GuidanceStatus string   `json:"guidance_status,omitempty"`
	Checkpoint     string   `json:"checkpoint,omitempty"`
	Advanced       settings `json:"advanced,omitempty"`
	DefaultInputs  uint8    `json:"default_inputs,omitempty"`
	Mode           string   `json:"mode,omitempty"`
	Portable       bool     `json:"portable,omitempty"`
	Cleanup        string   `json:"cleanup,omitempty"`
	Strategy       string   `json:"strategy,omitempty"`
	ID             string   `json:"id"`
	Schema         int      `json:"schema"`
	Session        string   `json:"session,omitempty"`
	Workflow       string        `json:"workflow"`
	Prompt         string        `json:"prompt"`
	Regions        []imageRegion `json:"regions,omitempty"`
	Negative       string        `json:"negative,omitempty"`
	Width          int      `json:"width"`
	Height         int      `json:"height"`
	Seed           int64    `json:"seed"`
	Phase          string   `json:"phase"`
	Created        string   `json:"created"`
	Started        string   `json:"started,omitempty"`
	Finished       string   `json:"finished,omitempty"`
	Error          string   `json:"error,omitempty"`
	Image          string   `json:"image,omitempty"`
	ContentType    string   `json:"content_type,omitempty"`
	ModelStopped   bool     `json:"model_stopped"`
	Restored       bool     `json:"restored"`
	RestoreNote    string   `json:"restore_note,omitempty"`
}

const (
	defaultWidth uint8 = 1 << iota
	defaultHeight
	defaultSeed
	knownImageInputs
)

// imageRequest is the complete client surface: structured fields only. No
// workflow path, URL, command, or arbitrary node graph is accepted; the
// gateway decoder rejects unknown members.
type imageRequest struct {
	edit *localEdit
	front         []byte
	guidance      frontTuning
	refInput      *referenceInput
	regions       []imageRegion
	Workflow      string `json:"workflow"`
	Prompt        string `json:"prompt"`
	Negative      string `json:"negative,omitempty"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Seed          *int64 `json:"seed"`
	Session       string `json:"session,omitempty"`
	waiTool       bool
	waiStyle      string
	view          int
	emphasize     bool
	probeGuidance bool
}

type imageSummary struct {
	ID       string `json:"id"`
	Workflow string `json:"workflow"`
	Phase    string `json:"phase"`
	Created  string `json:"created"`
	Finished string `json:"finished,omitempty"`
	Error    string `json:"error,omitempty"`
	portable bool
}

type imageEvent struct {
	Job   string `json:"job"`
	Event string `json:"event"`
	At    string `json:"at"`
	Error string `json:"error,omitempty"`
}

func imagesDirFor(stateDir string) string { return filepath.Join(stateDir, "images") }

func imageJobPath(stateDir, id string) string {
	return filepath.Join(imagesDirFor(stateDir), id+".json")
}

func readImageJob(stateDir, id string) (imageJob, error) {
	var job imageJob
	if !imageJobID.MatchString(id) {
		return job, errImageNotFound
	}
	err := readJSON(imageJobPath(stateDir, id), &job)
	if errors.Is(err, os.ErrNotExist) {
		return job, errImageNotFound
	}
	if err != nil || job.ID != id || job.Schema != 1 {
		return imageJob{}, errors.New("任务记录无法读取")
	}
	return job, nil
}

func writeImageJob(stateDir string, job imageJob) error {
	if err := os.MkdirAll(imagesDirFor(stateDir), 0700); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(job, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(imageJobPath(stateDir, job.ID), append(payload, '\n'))
}

func writeImageEvent(stateDir string, event imageEvent) error {
	payload, err := json.MarshalIndent(event, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(imagesDirFor(stateDir), 0700); err != nil {
		return err
	}
	return atomicWrite(filepath.Join(imagesDirFor(stateDir), "last-event.json"), append(payload, '\n'))
}

func newImageID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func imageDimensionOK(value int) bool {
	return value >= imageMinDimension && value <= imageMaxDimension && value%8 == 0
}

func validateImageRequest(cfg imageConfig, req imageRequest) (imageJob, error) {
	if cfg.portable && cfg.workflowID() == animaID {
		cfg.advanced = nil
		if req.view != 0 || req.edit != nil || req.refInput != nil || len(req.front) != 0 || req.probeGuidance || req.waiStyle != "" {
			return imageJob{}, errAnimaFeature
		}
	}
	var defaults uint8
	var presetPositive string
	waiTool := req.waiTool && req.Workflow == waiID
	if waiTool {
		req.Prompt, req.Negative = reconcileWAITags(req.Prompt, req.Negative)
	}
	globalRaw := req.Prompt
	if cfg.portable {
		defaults = knownImageInputs
		if req.Width == 0 {
			defaults |= defaultWidth
		}
		if req.Height == 0 {
			defaults |= defaultHeight
		}
		if req.Seed == nil {
			defaults |= defaultSeed
		}
		if v := cfg.advanced; v != nil {
			if err := v.validate(true); err != nil {
				return imageJob{}, err
			}
			if req.Width == 0 {
				req.Width = v.number("width")
			}
			if req.Height == 0 {
				req.Height = v.number("height")
			}
			if req.Seed == nil {
				seed := int64(v.number("seed"))
				req.Seed = &seed
			}
			presetPositive = v["positive"]
			if waiTool && presetPositive != "" && req.Negative != "" {
				presetPositive = filterWAIPreset(presetPositive, req.Negative)
			}
			if req.Prompt != "" && presetPositive != "" {
				req.Prompt = presetPositive + ", " + req.Prompt
			}
			if v["negative"] != "" {
				req.Negative = strings.TrimSuffix(v["negative"]+", "+req.Negative, ", ")
			}
		}
		if req.Workflow == "" {
			req.Workflow = cfg.workflowID()
		}
		if req.Width == 0 {
			req.Width = 832
		}
		if req.Height == 0 {
			req.Height = 1216
		}
	}
	if !imageWorkflowID.MatchString(req.Workflow) {
		return imageJob{}, errors.New("工作流 ID 无效（仅允许小写字母、数字、下划线和连字符）")
	}
	if _, err := cfg.template(req.Workflow); err != nil {
		return imageJob{}, err
	}
	if waiTool && cfg.advanced != nil {
		req.Prompt, req.Negative = reconcileWAITags(req.Prompt, req.Negative)
	}
	if req.view != 0 {
		if !waiTool || req.Width >= req.Height {
			return imageJob{}, errors.New("three_view requires WAI and portrait dimensions")
		}
		req.Prompt, req.Negative = viewTags(req)
	}
	if req.view == 0 && waiTool && req.waiStyle == "soft_muted" {
		req.Prompt = softMutedWAITags(req.Prompt, req.Negative)
	}
	var jobRegions []imageRegion
	if len(req.regions) > 0 {
		if req.view != 0 {
			return imageJob{}, errors.New("three_view does not support regions")
		}
		var err error
		jobRegions, err = prepareJobRegions(req.regions, presetPositive, globalRaw, req.Negative, req.waiStyle, waiTool)
		if err != nil {
			return imageJob{}, err
		}
	}
	if waiTool {
		req.Prompt, req.Negative = waiQualityDefaults(req.Prompt, req.Negative, jobRegions)
	}
	if prompt := utf8.RuneCountInString(req.Prompt); prompt < 1 || prompt > imageMaxPrompt {
		return imageJob{}, fmt.Errorf("prompt 长度需在 1–%d 之间", imageMaxPrompt)
	}
	if negative := utf8.RuneCountInString(req.Negative); negative > imageMaxNegative {
		return imageJob{}, fmt.Errorf("negative 长度不能超过 %d", imageMaxNegative)
	}
	if !imageDimensionOK(req.Width) {
		return imageJob{}, fmt.Errorf("width 需在 %d–%d 之间且为 8 的倍数", imageMinDimension, imageMaxDimension)
	}
	if !imageDimensionOK(req.Height) {
		return imageJob{}, fmt.Errorf("height 需在 %d–%d 之间且为 8 的倍数", imageMinDimension, imageMaxDimension)
	}
	if req.Width*req.Height > imageMaxPixels || (req.view != 0 || req.edit != nil) &&
		(req.Width > 1536 || req.Height > 1536 || req.Width*req.Height > 1<<20) {
		return imageJob{}, errors.New("出图尺寸超过限制")
	}
	seed := int64(-1)
	if req.Seed != nil {
		seed = *req.Seed
	}
	if seed < -1 || seed > imageMaxSeed {
		return imageJob{}, fmt.Errorf("seed 需为 -1（随机）或 0–%d", imageMaxSeed)
	}
	if session := utf8.RuneCountInString(req.Session); session > imageMaxSession {
		return imageJob{}, fmt.Errorf("session 长度不能超过 %d", imageMaxSession)
	}
	id, err := newImageID()
	if err != nil {
		return imageJob{}, err
	}
	if seed < 0 {
		var raw [8]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return imageJob{}, err
		}
		seed = int64(binary.LittleEndian.Uint64(raw[:]) & imageMaxSeed)
	}
	return imageJob{ID: id, Schema: 1, Session: req.Session, Workflow: req.Workflow, Mode: cfg.mode, Portable: cfg.portable, Checkpoint: cfg.checkpoint, Advanced: cfg.advanced, DefaultInputs: defaults,
		Prompt: req.Prompt, Regions: jobRegions, Negative: req.Negative, Width: req.Width, Height: req.Height,
		Seed: seed, Phase: "queued", Created: time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")}, nil
}

func createImageJob(stateDir string, req imageRequest) (imageJob, error) {
	cfg, err := loadImageConfig(stateDir)
	if err != nil {
		return imageJob{}, err
	}
	return queueToolImage(stateDir, cfg, req)
}

func queueToolImage(stateDir string, cfg imageConfig, req imageRequest) (imageJob, error) {
	// Chat and MCP take the selected portable model. Explicit workflow IDs
	// submitted to the HTTP endpoint are checked separately, without remapping.
	if cfg.portable && req.Workflow == waiID {
		req.Workflow = cfg.workflowID()
	}
	req.waiTool = true
	if !cfg.portable {
		if req.Width == 0 {
			req.Width = 832
		}
		if req.Height == 0 {
			req.Height = 1216
		}
	}
	job, err := validateImageRequest(cfg, req)
	if err != nil {
		return imageJob{}, err
	}
	job.ProbeGuidance = req.probeGuidance
	if e:=req.edit;e!=nil {
		if !cfg.portable || job.Workflow!=waiID || cfg.checkpoint!="" || e.src==nil || e.src.Rect.Dx()!=job.Width || e.src.Rect.Dy()!=job.Height{return imageJob{},errLocalEdit}
		job.LocalEdit=true
		editInputs.Store(job.ID,e)
	}
	if len(req.front) > 0 && req.view >= 2 && req.view <= 3 {
		frontInputs.Store(job.ID, frontInput{png: req.front, view: req.view, tuning: req.guidance})
	} else if req.refInput != nil && len(req.refInput.png) > 0 && req.view == 0 {
		referenceInputs.Store(job.ID, *req.refInput)
	}
	if err := writeImageJob(stateDir, job); err != nil {
		frontInputs.Delete(job.ID)
		editInputs.Delete(job.ID)
		referenceInputs.Delete(job.ID)
		return job, err
	}
	return job, nil
}

var jobMu sync.Mutex

func cancelImageJob(stateDir, id string) (imageJob, error) {
	jobMu.Lock()
	defer jobMu.Unlock()
	job, err := readImageJob(stateDir, id)
	if err != nil {
		return job, err
	}
	if job.Phase != "queued" && job.Phase != "running" {
		return job, errImageFinished
	}
	job.Phase, job.Finished = "canceled", time.Now().Format(time.RFC3339)
	if err := writeImageJob(stateDir, job); err != nil {
		return job, err
	}
	return job, writeImageEvent(stateDir, imageEvent{Job: id, Event: job.Phase, At: job.Finished})
}

func listImageJobs(stateDir string) ([]imageSummary, error) {
	entries, err := os.ReadDir(imagesDirFor(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var jobs []imageJob
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || len(name) != 32+len(".json") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := name[:32]
		if !imageJobID.MatchString(id) {
			continue
		}
		job, err := readImageJob(stateDir, id)
		if err != nil {
			continue // Skip unreadable records; the list stays available.
		}
		jobs = append(jobs, job)
	}
	slices.SortFunc(jobs, func(a, b imageJob) int {
		if order := strings.Compare(b.Created, a.Created); order != 0 {
			return order
		}
		return strings.Compare(b.ID, a.ID)
	})
	var out []imageSummary
	for _, job := range jobs {
		out = append(out, imageSummary{ID: job.ID, Workflow: job.Workflow, Phase: job.Phase,
			Created: job.Created, Finished: job.Finished, Error: job.Error, portable: job.Portable})
	}
	return out, nil
}

// ---------- ComfyUI client ----------

type comfyImage struct {
	Filename  string `json:"filename"`
	Subfolder string `json:"subfolder"`
	Type      string `json:"type"`
}

type comfyResult struct {
	Status string
	Images []comfyImage
	Detail string
}

type comfyClient struct {
	base   string
	client *http.Client
}

func newComfyClient(port int) *comfyClient {
	return &comfyClient{base: "http://" + net.JoinHostPort(loopback, strconv.Itoa(port)),
		client: &http.Client{Timeout: 60 * time.Second, CheckRedirect: noRedirect}}
}

func (c *comfyClient) do(ctx context.Context, method, path string, body any, target any) error {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		text := strings.TrimSpace(string(detail))
		if text == "" {
			return fmt.Errorf("ComfyUI 返回 %d", resp.StatusCode)
		}
		if len(text) > 300 {
			text = text[:300]
		}
		return fmt.Errorf("ComfyUI 返回 %d：%s", resp.StatusCode, text)
	}
	if target != nil {
		return json.NewDecoder(resp.Body).Decode(target)
	}
	return nil
}

func (c *comfyClient) waitReady(ctx context.Context, timeout time.Duration, canceled func() bool) error {
	deadline := time.Now().Add(timeout)
	for {
		var probe map[string]any
		err := c.do(ctx, http.MethodGet, "/system_stats", nil, &probe)
		if err == nil {
			return nil
		}
		if canceled() {
			return errImageComfyCanceled
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("ComfyUI 启动超时：%w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(imageComfyPollPeriod):
		}
	}
}

func (c *comfyClient) queue(ctx context.Context, graph map[string]imageNode, clientID string) (string, error) {
	var out struct {
		PromptID string `json:"prompt_id"`
	}
	err := c.do(ctx, http.MethodPost, "/prompt", map[string]any{"prompt": graph, "client_id": clientID}, &out)
	if err != nil {
		return "", err
	}
	if out.PromptID == "" {
		return "", errors.New("ComfyUI 未返回 prompt_id")
	}
	return out.PromptID, nil
}

// historyOnce reports whether the prompt finished. A finished entry carries
// either the produced images or an error detail from execution_error messages.
func (c *comfyClient) historyOnce(ctx context.Context, promptID string) (comfyResult, bool, error) {
	var out map[string]struct {
		Status struct {
			StatusStr string  `json:"status_str"`
			Messages  [][]any `json:"messages"`
		} `json:"status"`
		Outputs map[string]struct {
			Images []comfyImage `json:"images"`
		} `json:"outputs"`
	}
	if err := c.do(ctx, http.MethodGet, "/history/"+url.PathEscape(promptID), nil, &out); err != nil {
		return comfyResult{}, false, err
	}
	entry, ok := out[promptID]
	if !ok {
		return comfyResult{}, false, nil
	}
	result := comfyResult{Status: entry.Status.StatusStr}
	nodeIDs := make([]string, 0, len(entry.Outputs))
	for nodeID := range entry.Outputs {
		nodeIDs = append(nodeIDs, nodeID)
	}
	slices.Sort(nodeIDs)
	for _, nodeID := range nodeIDs {
		result.Images = append(result.Images, entry.Outputs[nodeID].Images...)
	}
	if result.Status == "error" {
		for _, message := range entry.Status.Messages {
			if len(message) >= 2 {
				if name, ok := message[0].(string); ok && name == "execution_error" {
					if payload, ok := message[1].(map[string]any); ok {
						if text, ok := payload["exception_message"].(string); ok && text != "" {
							result.Detail = text
							break
						}
					}
				}
			}
		}
	}
	return result, true, nil
}

func (c *comfyClient) view(ctx context.Context, img comfyImage) ([]byte, string, error) {
	query := url.Values{"filename": {img.Filename}, "subfolder": {img.Subfolder}, "type": {img.Type}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/view?"+query.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("ComfyUI 取图返回 %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, imageMaxViewBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > imageMaxViewBytes {
		return nil, "", fmt.Errorf("图像超过 %d MiB", imageMaxViewBytes>>20)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// ---------- gateway routes ----------

// serveImages dispatches the /v1/images family on the native gateway. It
// reports whether the request was an image route at all; anything else falls
// through to the existing model routes. Bearer auth and the loopback host
// check already ran in forward().
func (g *nativeGateway) serveImages(w http.ResponseWriter, r *http.Request) bool {
	path := r.RequestURI
	if path != "/v1/images" && !strings.HasPrefix(path, "/v1/images/") {
		return false
	}
	notFound := func() { gatewayError(w, http.StatusNotFound, "Gateway route not found.") }
	if path == "/v1/images" {
		switch r.Method {
		case http.MethodPost:
			g.imageCreate(w, r)
		case http.MethodGet:
			g.imageList(w)
		default:
			notFound()
		}
		return true
	}
	parts := strings.Split(strings.TrimPrefix(path, "/v1/images/"), "/")
	if len(parts) != 1 && len(parts) != 2 {
		notFound()
		return true
	}
	if !imageJobID.MatchString(parts[0]) {
		notFound()
		return true
	}
	id := parts[0]
	if len(parts) == 1 {
		if r.Method == http.MethodGet {
			g.imageGet(w, id)
		} else {
			notFound()
		}
		return true
	}
	switch parts[1] {
	case "cancel":
		if r.Method == http.MethodPost {
			g.imageCancel(w, id)
		} else {
			notFound()
		}
	case "output":
		if r.Method == http.MethodGet {
			g.imageOutput(w, id)
		} else {
			notFound()
		}
	default:
		notFound()
	}
	return true
}

func imageJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

func (g *nativeGateway) imageCreate(w http.ResponseWriter, r *http.Request) {
	defer slots.activity.begin()()
	if len(r.TransferEncoding) != 0 && r.ContentLength < 0 {
		gatewayError(w, http.StatusBadRequest, "A valid Content-Length is required.")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, imageMaxRequestBody+1))
	if err != nil {
		gatewayError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	if len(body) > imageMaxRequestBody {
		gatewayError(w, http.StatusRequestEntityTooLarge, "Request body too large.")
		return
	}
	var req imageRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(new(any)) != io.EOF {
		gatewayError(w, http.StatusBadRequest, "Invalid image request fields.")
		return
	}
	cfg, err := loadImageConfig(g.stateDir())
	if err != nil {
		message := "Image backend is not configured."
		if !errors.Is(err, errImageUnconfigured) {
			message = err.Error()
		}
		gatewayError(w, http.StatusServiceUnavailable, message)
		return
	}
	job, err := validateImageRequest(cfg, req)
	if err != nil {
		gatewayError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := writeImageJob(g.stateDir(), job); err != nil {
		gatewayError(w, http.StatusInternalServerError, "Failed to persist the image job.")
		return
	}
	imageJSON(w, http.StatusAccepted, map[string]any{"id": job.ID, "status": job.Phase})
}

func (g *nativeGateway) imageList(w http.ResponseWriter) {
	items, err := listImageJobs(g.stateDir())
	if err != nil {
		gatewayError(w, http.StatusInternalServerError, "Failed to list image jobs.")
		return
	}
	if items == nil {
		items = []imageSummary{}
	}
	items = items[:min(len(items), imageListLimit)]
	for i := range items {
		items[i].Error = ""
	}
	imageJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (g *nativeGateway) imageGet(w http.ResponseWriter, id string) {
	job, err := readImageJob(g.stateDir(), id)
	if err != nil {
		gatewayError(w, http.StatusNotFound, "Image job not found.")
		return
	}
	imageJSON(w, http.StatusOK, publicJob(job))
}

func publicJob(j imageJob) imageJob {
	j.Checkpoint = ""
	j.Advanced = nil
	j.DefaultInputs = 0
	if len(j.Regions) > 0 {
		j.Regions = slices.Clone(j.Regions)
		for i := range j.Regions {
			j.Regions[i].Prompt = ""
		}
	}
	if i := strings.IndexByte(j.Cleanup, ':'); i >= 0 {
		j.Cleanup = j.Cleanup[:i]
	}
	j.Image = ""
	if j.Phase == "completed" {
		j.Image = "/v1/images/" + j.ID + "/output"
	}
	if j.Error != "" {
		j.Error = "Image job failed; see local job record."
	}
	if j.RestoreNote != "" {
		j.RestoreNote = "See local restore status."
	}
	return j
}

func (g *nativeGateway) imageCancel(w http.ResponseWriter, id string) {
	job, err := cancelImageJob(g.stateDir(), id)
	switch {
	case errors.Is(err, errImageNotFound):
		gatewayError(w, http.StatusNotFound, "Image job not found.")
	case errors.Is(err, errImageFinished):
		gatewayError(w, http.StatusConflict, "Image job already finished.")
	case err != nil:
		gatewayError(w, http.StatusInternalServerError, "Failed to persist the cancellation.")
	default:
		imageJSON(w, http.StatusOK, publicJob(job))
	}
}

func (g *nativeGateway) imageOutput(w http.ResponseWriter, id string) {
	data, contentType := g.outputBytes(id)
	if data == nil {
		gatewayError(w, 404, "Image output is not available.")
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (g *nativeGateway) outputBytes(id string) ([]byte, string) {
	job, err := readImageJob(g.stateDir(), id)
	if err != nil {
		return nil, ""
	}
	ext := strings.ToLower(filepath.Ext(job.Image))
	cfg, e := loadImageConfig(g.stateDir())
	if job.Portable {
		cfg, e = portableConfig(), nil
	}
	if job.Phase != "completed" || e != nil || imageContentTypes[ext] == "" || !strings.EqualFold(filepath.Join(cfg.Output, id+ext), job.Image) {
		return nil, ""
	}
	info, err := os.Lstat(job.Image)
	if err != nil || !info.Mode().IsRegular() || info.Size() > imageMaxViewBytes {
		return nil, ""
	}
	f, err := os.Open(job.Image)
	if err != nil {
		return nil, ""
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, ""
	}
	data, err := io.ReadAll(io.LimitReader(f, imageMaxViewBytes+1))
	if err != nil || len(data) > imageMaxViewBytes {
		return nil, ""
	}
	return data, imageContentTypes[ext]
}
