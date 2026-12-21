package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"native-launcher/internal/cacheauth"

	"golang.org/x/sys/windows"
)

// A single worker owns ComfyUI and any outstanding model recovery.
type imageSupervisor struct {
	app    *application
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	tick   time.Duration

	comfyAt        func(port int) *comfyClient
	spawn          func(cfg imageConfig) (func(), error)
	replay         func(item model, engine installation) error
	snapshotActive func() imageSnapshot
	stopModel      func(snap imageSnapshot) (bool, error)
	restoreModel   func(snap imageSnapshot, stopped bool, job *imageJob)
	resize         func(imageSnapshot, any) error
	free           func() int
	standby        func() (cacheauth.Result, error)
	handledGame    gameAction
	pending        *recovery
	recoveryHeld   atomic.Bool
	resetDeferred  bool
	ownedPID       uint32
	gameBusy       func() bool
	gameCleanup    func(imageSnapshot) string
	ramOK          func() bool
	activity       atomic.Pointer[imageCardActivity]
}

func startImageSupervisor(app *application) *imageSupervisor {
	sup := &imageSupervisor{app: app, done: make(chan struct{}), tick: imageTick}
	sup.ctx, sup.cancel = context.WithCancel(context.Background())
	sup.comfyAt = newComfyClient
	sup.spawn = sup.spawnComfy
	sup.replay = func(item model, engine installation) error {
		_, err := app.backend.modelAction("replay", item, engine)
		return err
	}
	sup.snapshotActive = sup.defaultSnapshot
	sup.stopModel = sup.defaultStop
	sup.restoreModel = sup.defaultRestore
	sup.resize = sup.reserve
	sup.free = actualFree
	sup.gameBusy = app.monitor.resourceGameBusy
	sup.gameCleanup = sup.cleanupForGame
	sup.ramOK = func() bool {
		ram := new(resourceSampler).hostSample(time.Now())
		return ram.ram.valid && ram.ramTotal-uint64(ram.ram.value) >= 9216<<20
	}
	sup.standby = cacheauth.RunCoResident
	go sup.loop()
	return sup
}

// shutdown cancels the worker and waits for the in-flight job to publish its
// terminal state, so the job file and the event file never disagree at exit.
func (s *imageSupervisor) shutdown() {
	s.cancel()
	<-s.done
}

func (s *imageSupervisor) stateDir() string { return s.app.backend.stateDir() }

func (s *imageSupervisor) canceled(id string) bool {
	current, err := readImageJob(s.stateDir(), id)
	return err == nil && current.Phase == "canceled"
}

func (s *imageSupervisor) loop() {
	defer close(s.done)
	defer func() {
		if p := s.pending; p != nil && !p.stopped && p.snap.epoch == slots.epoch.Load() && slots.requests.TryLock() {
			defer slots.requests.Unlock()
			_ = s.resize(p.snap, nil)
		}
	}()
	tick := s.tick
	if tick <= 0 {
		tick = imageTick
	}
	s.recoverInterrupted()
	for {
		if s.ctx.Err() != nil {
			return
		}
		s.schedule()
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(tick):
		}
	}
}

// recoverInterrupted fails jobs whose supervisor died mid-flight. Queued jobs
// survive the restart untouched.
func (s *imageSupervisor) recoverInterrupted() {
	jobMu.Lock()
	defer jobMu.Unlock()
	entries, err := os.ReadDir(imagesDirFor(s.stateDir()))
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || len(name) != 32+len(".json") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := name[:32]
		if !imageJobID.MatchString(id) {
			continue
		}
		job, err := readImageJob(s.stateDir(), id)
		if err != nil || job.Phase != "running" {
			continue
		}
		job.Phase, job.Error = "failed", "中断：启动器重启"
		job.Finished = time.Now().Format(time.RFC3339)
		_ = writeImageJob(s.stateDir(), job)
		_ = writeImageEvent(s.stateDir(), imageEvent{Job: job.ID, Event: job.Phase,
			At: job.Finished, Error: job.Error})
	}
}

// claimAndRun claims the oldest queued job under the exclusive images lock,
// marks it running, then executes it. The lock keeps a second launcher or a
// future worker from claiming the same job; execution itself is already
// single-slot because this runs on the worker goroutine.
func (s *imageSupervisor) claimAndRun(jobs []imageSummary) {
	if len(jobs) == 0 {
		return
	}
	dir := imagesDirFor(s.stateDir())
	lock, err := tryStateLock(filepath.Join(dir, "lock"), true)
	if err != nil || lock == nil {
		return
	}
	var job imageJob
	jobMu.Lock()
	found := false
	for i := len(jobs) - 1; i >= 0; i-- { // listImageJobs is newest-first
		if jobs[i].Phase != "queued" {
			continue
		}
		job, err = readImageJob(s.stateDir(), jobs[i].ID)
		if err == nil && job.Phase == "queued" {
			found = true
			break
		}
	}
	if found && slots.waiting.Load() != 0 {
		found = false
	} else if found && !slots.requests.TryLock() {
		found = false
		if job.Portable && job.Mode != soleMode {
			jobMu.Unlock()
			id := job.ID
			acquired := s.snapshotActive().elastic() && slots.drain(s.ctx, func() bool { return s.canceled(id) })
			jobMu.Lock()
			if acquired {
				job, err = readImageJob(s.stateDir(), id)
				found = err == nil && job.Phase == "queued"
				if !found {
					slots.requests.Unlock()
				}
			}
		}
	}
	if found {
		job.Phase, job.Started, job.Cleanup = "running", time.Now().Format(time.RFC3339), ""
		found = writeImageJob(s.stateDir(), job) == nil
		if !found {
			slots.requests.Unlock()
		}
	}
	jobMu.Unlock()
	_ = lock.Close()
	if !found {
		return
	}
	s.resetDeferred = false
	defer slots.activity.begin()()
	defer func() {
		if !s.resetDeferred {
			slots.requests.Unlock()
		}
	}()
	cfg, err := loadImageConfig(s.stateDir())
	if job.Portable {
		cfg = portableConfig()
		cfg.checkpoint = job.Checkpoint
		cfg.advanced = job.Advanced
	} else if err != nil || cfg.portable {
		cfg = imageConfig{}
	}
	s.execute(cfg, job)
	s.scanImageActivity()
}

// execute runs one claimed job end to end and always publishes a terminal
// phase, so the job record and the event file agree on every path.
func (s *imageSupervisor) execute(cfg imageConfig, job imageJob) imageJob {
	s.setImageActivity("loading", job.Portable)
	publish := func(err error) imageJob {
		jobMu.Lock()
		defer jobMu.Unlock()
		if s.canceled(job.ID) {
			err = errImageComfyCanceled
		}
		if errors.Is(err, errYieldSlot) {
			job.Phase, job.Started = "queued", ""
			job.Strategy, job.RestoreNote, job.Cleanup = "", "", ""
			job.Restored, job.ModelStopped = false, false
			if writeImageJob(s.stateDir(), job) == nil {
				return job
			}
		}
		switch {
		case err == nil:
			job.Phase = "completed"
		case errors.Is(err, errImageComfyCanceled):
			job.Phase, job.Error = "canceled", ""
		default:
			job.Phase, job.Error = "failed", err.Error()
		}
		job.Finished = time.Now().Format(time.RFC3339)
		if writeImageJob(s.stateDir(), job) != nil {
			return job
		}
		_ = writeImageEvent(s.stateDir(), imageEvent{Job: job.ID, Event: job.Phase,
			At: job.Finished, Error: job.Error})
		return job
	}

	// Validate the user-prepared assets before unloading anything: a missing
	// E-side directory must not cost a model reload cycle.
	if job.Advanced != nil && (!job.Portable || job.Advanced.validate(true) != nil) {
		return publish(errors.New("图片参数无效"))
	}
	if problem := cfg.entryProblem(); problem != "" {
		return publish(errors.New(problem))
	}
	tpl, err := cfg.template(job.Workflow)
	if err != nil {
		return publish(err)
	}

	if cfg.portable {
		cfg.Port = 0
	}
	listener, e := net.Listen("tcp4", net.JoinHostPort(loopback, strconv.Itoa(cfg.Port)))
	if e != nil {
		return publish(errors.New("ComfyUI 端口已被占用"))
	}
	cfg.Port = listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	graph := applyImageFields(tpl, job)
	canceled := func() bool { return s.canceled(job.ID) }
	err = s.dispatch(cfg, &job, canceled, func(snap *imageSnapshot) error {
		return s.runComfySlot(cfg, s.comfyAt(cfg.Port), graph, &job, canceled, snap)
	})
	if err == nil && canceled() {
		err = errImageComfyCanceled
	}
	return publish(err)
}

func (s *imageSupervisor) runComfySlot(cfg imageConfig, comp *comfyClient, graph map[string]imageNode,
	job *imageJob, canceled func() bool, snap *imageSnapshot) error {
	started := time.Now()
	recordComfy := func(err error) {
		if !cfg.portable || cfg.checkpoint != "" || canceled() || s.ctx.Err() != nil {
			return
		}
		reserve := job.advancedValue("comfy")
		f := fieldObservation{Target: reserve, Note: "最近通过就绪检查的 ComfyUI 进程启动值"}
		if err == nil {
			f.Actual, f.Known = (imageJob{Advanced: cfg.advanced}).advancedValue("comfy"), true
		} else {
			f.Failure = "带此预留值启动的 ComfyUI 未就绪：" + err.Error()
		}
		recordEvidence(s.stateDir(), "comfy", "", started, map[string]fieldObservation{"comfy": f})
	}
	_, hasFront := frontInputs.Load(job.ID)
	rawRef, hasRef := referenceInputs.Load(job.ID)
	ref, _ := rawRef.(referenceInput)
	if job.LocalEdit {
		if _, ok := editInputs.Load(job.ID); !ok || hasFront || hasRef || !cfg.portable || job.Workflow != waiID || cfg.checkpoint != "" {
			return errLocalEdit
		}
		if !editEnvironment(cfg) {
			return errLocalEdit
		}
		dir, err := os.MkdirTemp(filepath.Dir(cfg.Output), "ng-inpaint-")
		if err != nil {
			return errLocalEdit
		}
		cfg.editBase = dir
		defer os.RemoveAll(dir)
	}
	if ref.control != nil {
		job.GuidanceStatus = cannyFallback + "仅支持独占的原生 WAI 工作流"
		if !hasFront && cfg.portable && job.Workflow == waiID && cfg.checkpoint == "" && editEnvironment(cfg) && ref.control.valid() {
			root := filepath.Dir(cfg.Output)
			job.GuidanceStatus = cannyFallback + "权重缺失或校验失败"
			if pinned := openUnion(root); pinned != nil {
				defer pinned.Close()
				job.GuidanceStatus = cannyFallback + "无法隔离输入"
				if dir, e := os.MkdirTemp(root, "ng-canny-"); e == nil {
					cfg.editBase = dir
					defer func() {
						if os.RemoveAll(dir) != nil {
							job.GuidanceStatus += "；临时目录清理失败"
						}
					}()
				}
			}
		}
	} else if hasFront || hasRef {
		job.GuidanceStatus = "降级为文本：需要受管 WAI"
		if cfg.portable && job.Workflow == waiID && cfg.checkpoint == "" {
			cfg.ipBase, job.GuidanceStatus = stageAdapter(cfg)
			if cfg.ipBase != "" {
				defer func() {
					if os.RemoveAll(cfg.ipBase) != nil {
						job.GuidanceStatus += "；临时目录清理失败"
					}
				}()
			}
		}
	}
	kill, err := s.spawn(cfg)
	if err != nil {
		recordComfy(err)
		return err
	}
	defer func() {
		s.setImageActivity("releasing", job.Portable)
		kill()
	}()
	if s.ownedPID != 0 {
		transport := ownedTransport(s.ownedPID, cfg.Port)
		defer transport.CloseIdleConnections()
		comp.client.Transport = transport
	}
	ready := time.Duration(cfg.ReadyTimeout) * time.Second
	jobCtx, endWatch := watchJob(s.ctx, canceled)
	defer endWatch()
	readyCtx, readyCancel := context.WithTimeout(jobCtx, ready)
	err = comp.waitReady(readyCtx, ready, canceled)
	readyCancel()
	if err != nil {
		recordComfy(err)
		return s.comfyError(err)
	}
	recordComfy(nil)
	defer func() {
		s.setImageActivity("releasing", job.Portable)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = comp.do(ctx, "POST", "/free", map[string]bool{"unload_models": true, "free_memory": true}, nil)
		// /free only queues work. kill + Wait above is the release barrier.
	}()
	if canceled() {
		return errImageComfyCanceled
	}
	if cfg.portable {
		var info struct {
			Loader struct {
				Input struct {
					Required struct {
						Names []json.RawMessage `json:"ckpt_name"`
					} `json:"required"`
				} `json:"input"`
			} `json:"CheckpointLoaderSimple"`
		}
		var names []string
		if comp.do(jobCtx, "GET", "/object_info/CheckpointLoaderSimple", nil, &info) != nil || len(info.Loader.Input.Required.Names) == 0 || json.Unmarshal(info.Loader.Input.Required.Names[0], &names) != nil || !slices.Contains(names, filepath.Base(cfg.weight())) {
			return errors.New("ComfyUI 未识别所选检查点")
		}
	}
	if jobCtx.Err() != nil {
		return errImageComfyCanceled
	}
	s.setImageActivity("ready", job.Portable)
	if s.gameBusy() || slots.waiting.Load() != 0 {
		return errYieldSlot
	}
	if err := s.beforeImage(jobCtx, job, snap, canceled); err != nil {
		return err
	}
	if cfg.portable {
		if !s.ramOK() {
			return errors.New("可用物理内存不足 9 GiB")
		}
		if s.free() < 8192 {
			return errors.New("实际可用显存不足 8 GiB")
		}
	}
	if canceled() || jobCtx.Err() != nil {
		return errImageComfyCanceled
	}
	if s.gameBusy() || slots.waiting.Load() != 0 {
		return errYieldSlot
	}
	return s.runPrompt(jobCtx, cfg, comp, graph, job, canceled)
}

func (s *imageSupervisor) runPrompt(parent context.Context, cfg imageConfig, comp *comfyClient, graph map[string]imageNode,
	job *imageJob, canceled func() bool) (resultErr error) {
	started := time.Now()
	completed := false
	defer func() {
		if cfg.portable && job.Workflow == waiID && !canceled() && parent.Err() == nil {
			graphErr := resultErr
			if completed {
				graphErr = nil
			}
			recordEvidence(s.stateDir(), "generation", "", started, imageGraphEvidence(*job, graph, graphErr))
		}
	}()
	ctx, cancel := context.WithTimeout(parent, time.Duration(cfg.JobTimeout)*time.Second)
	defer cancel()
	if job.ProbeGuidance {
		job.GuidanceStatus = probeGuidance(ctx, comp)
	}
	if cfg.editBase != "" && !job.LocalEdit {
		job.GuidanceStatus = cannyFallback + "受管进程、输入或可用显存不足"
		if value, ok := referenceInputs.Load(job.ID); ok && s.ownedPID != 0 && cfg.ipBase == "" && s.free() >= 10240 {
			job.GuidanceStatus = applyCanny(ctx, comp, cfg.editBase, value.(referenceInput), graph, job)
		}
		if ctx.Err() != nil || canceled() {
			return errImageComfyCanceled
		}
		if s.gameBusy() || slots.waiting.Load() != 0 {
			return errYieldSlot
		}
	}
	if cfg.ipBase != "" {
		job.GuidanceStatus = "降级为文本：引导输入或显存不足"
		if s.ownedPID != 0 && s.free() >= 10240 {
			if value, ok := frontInputs.Load(job.ID); ok {
				job.GuidanceStatus = applyFrontAdapter(ctx, comp, cfg.ipBase, value.(frontInput), graph)
			} else if value, ok := referenceInputs.Load(job.ID); ok {
				job.GuidanceStatus = applyReferenceAdapter(ctx, comp, cfg.ipBase, value.(referenceInput), graph)
			}
		}
		if canceled() || ctx.Err() != nil {
			return errImageComfyCanceled
		}
		if s.gameBusy() || slots.waiting.Load() != 0 {
			return errYieldSlot
		}
	}
	if job.LocalEdit {
		e, ok := editInputs.Load(job.ID)
		if !ok || s.ownedPID == 0 || cfg.editBase == "" || !e.(*localEdit).stage(cfg.editBase, graph) || canceled() || ctx.Err() != nil || s.gameBusy() || slots.waiting.Load() != 0 {
			return errLocalEdit
		}
	}
	watch := s.app.monitor.comfy.watch(ctx, comp, job.ID, graph)
	defer watch.close()
	promptID, err := comp.queue(ctx, graph, job.ID)
	if err != nil {
		return s.comfyError(err)
	}
	watch.bind(promptID)
	s.setImageActivity("generating", job.Portable)
	for {
		result, done, err := comp.historyOnce(ctx, promptID)
		if err != nil {
			return s.comfyError(err)
		}
		if done {
			watch.close()
			if result.Status == "error" {
				if job.LocalEdit {
					return errLocalEdit
				}
				if result.Detail != "" {
					return errors.New(result.Detail)
				}
				return errors.New("ComfyUI 执行出错")
			}
			if len(result.Images) == 0 {
				return errors.New("ComfyUI 未返回图像")
			}
			completed = true
			return s.storeImage(cfg, comp, ctx, result.Images[0], job)
		}
		if canceled() {
			return errImageComfyCanceled
		}
		select {
		case <-ctx.Done():
			return s.comfyError(ctx.Err())
		case <-time.After(imageComfyPollPeriod):
		}
	}
}

func (s *imageSupervisor) comfyError(err error) error {
	if errors.Is(err, context.Canceled) {
		return errors.New("中断：启动器退出")
	}
	return err
}

func (s *imageSupervisor) storeImage(cfg imageConfig, comp *comfyClient, ctx context.Context,
	img comfyImage, job *imageJob) error {
	data, _, err := comp.view(ctx, img)
	if err != nil {
		return err
	}
	ext := strings.ToLower(filepath.Ext(img.Filename))
	contentType, ok := imageContentTypes[ext]
	if !ok {
		ext, contentType = ".png", "image/png"
	}
	name := job.ID + ext
	if len(data) == 0 || http.DetectContentType(data) != imageContentTypes[ext] {
		return errors.New("无效的图像数据")
	}
	if job.LocalEdit {
		e, ok := editInputs.Load(job.ID)
		if !ok || ext != ".png" || ctx.Err() != nil {
			return errLocalEdit
		}
		data = e.(*localEdit).merge(data)
		if len(data) == 0 || ctx.Err() != nil {
			return errLocalEdit
		}
	}
	if err := atomicWrite(filepath.Join(cfg.Output, name), data); err != nil {
		return fmt.Errorf("写出图目录失败：%w", err)
	}
	job.Image = filepath.Join(cfg.Output, name)
	job.ContentType = contentType
	return nil
}

// ---------- default injection seams ----------

// imageSnapshot records what the supervisor needs to restore the model: the
// active run directory, whether it was live, and a replayable binding
// resolved through the pure catalog helpers (never the UI thread's cache).
type imageSnapshot struct {
	invalid  bool
	epoch    uint64
	run      string
	live     bool
	record   readyLaunch
	engine   installation
	resolved bool
}

func (s *imageSupervisor) defaultSnapshot() imageSnapshot {
	snap := imageSnapshot{epoch: slots.epoch.Load()}
	run, err := s.app.backend.activeRun()
	snap.invalid = err != nil
	if err != nil || run == "" {
		return snap
	}
	snap.run, snap.live = run, supervisorLive(run)
	record, err := s.app.backend.lastReady()
	if err != nil || record.Run != filepath.Base(run) {
		return snap
	}
	engine, found := resolveEngine(discover(s.app.home, s.app.roots), record.model)
	if !found {
		return snap
	}
	snap.record, snap.engine, snap.resolved = record, engine, true
	return snap
}

// The bridge rechecks the run identity under control.lock before pausing.
func (s *imageSupervisor) defaultStop(snap imageSnapshot) (bool, error) {
	if !snap.live {
		return false, nil
	}
	if !snap.resolved || !regular(snap.record.Source) {
		return false, errors.New("无法确认可恢复的运行记录")
	}
	b := s.app.backend.activeBridge()
	ctx, cancel := context.WithTimeout(context.Background(), imageStopBudget)
	defer cancel()
	cmd, err := b.command(ctx, filepath.Join(filepath.Dir(b.script), "preview_bridge.py"), "pause-owned", filepath.Base(snap.run))
	if err != nil {
		return false, err
	}
	if _, err := runCommand(cmd); err != nil {
		return false, err
	}
	live := snap.run != "" && supervisorLive(snap.run)
	if live {
		return false, errors.New("模型仍活动，已取消独占调用")
	}
	return snap.live && !live, nil
}

func (s *imageSupervisor) defaultRestore(snap imageSnapshot, stopped bool, job *imageJob) {
	if !stopped {
		job.RestoreNote = "无活动模型，未恢复"
		return
	}
	if run, e := s.app.backend.activeRun(); e != nil || run != snap.run || supervisorLive(run) || slots.epoch.Load() != snap.epoch {
		job.RestoreNote = "模型已重新活动，未恢复"
		return
	}
	if !snap.resolved {
		job.RestoreNote = "恢复失败：缺少可恢复的就绪记录"
		return
	}
	record, err := s.app.backend.lastReady()
	if err != nil || record.Run != snap.record.Run || record.model != snap.record.model || record.Executable != snap.record.Executable || !maps.Equal(record.Advanced, snap.record.Advanced) {
		job.RestoreNote = "就绪记录已变更，未恢复"
		return
	}
	if err := s.replay(snap.record.model, snap.engine); err != nil {
		job.RestoreNote = "恢复失败：" + err.Error()
		return
	}
	job.Restored = true
}

func comfyArgs(cfg imageConfig) []string {
	args := []string{"-s", "-B", filepath.Join(cfg.Root, "main.py"), "--listen", loopback, "--port", strconv.Itoa(cfg.Port), "--disable-auto-launch"}
	if cfg.portable {
		reserve := (imageJob{Advanced: cfg.advanced}).advancedValue("comfy")
		base := filepath.Dir(cfg.Output)
		if cfg.editBase != "" {
			args = append(args, "--models-directory", filepath.Join(base, "models"), "--disable-metadata")
			base = cfg.editBase
		}
		if cfg.ipBase != "" {
			args = append(args, "--whitelist-custom-nodes", adapterFolder, "--models-directory", filepath.Join(base, "models"))
			base = cfg.ipBase
		}
		args = append(args, "--base-directory", base, "--offline", "--disable-all-custom-nodes", "--enable-dynamic-vram", "--reserve-vram", reserve, "--vram-headroom", reserve, "--disable-async-offload", "--disable-pinned-memory", "--preview-method", "none")
	}
	return args
}

func (s *imageSupervisor) spawnComfy(cfg imageConfig) (func(), error) {
	args := comfyArgs(cfg)
	if cfg.portable && cfg.checkpoint != "" {
		// JSON is a YAML subset. Give this checkpoint directory precedence,
		// without copying weights or editing the installation.
		paths := filepath.Join(filepath.Dir(cfg.Output), "launcher-paths.yaml")
		data, err := json.Marshal(map[string]any{"launcher": map[string]any{"is_default": true, "checkpoints": filepath.Dir(cfg.checkpoint)}})
		if err != nil {
			return nil, err
		}
		if err = atomicWrite(paths, data); err != nil {
			return nil, err
		}
		args = append(args, "--extra-model-paths-config", paths)
	}
	cmd := exec.Command(cfg.Python, args...)
	if cfg.portable {
		cmd.Env = append(os.Environ(), "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1", "HF_HUB_DISABLE_TELEMETRY=1")
		for _, key := range []string{"TEMP", "TMP", "CUDA_CACHE_PATH", "HF_HOME", "TORCH_HOME", "TRITON_CACHE_DIR"} {
			dir := filepath.Join(filepath.Dir(cfg.Output), "sandbox", key)
			if err := os.MkdirAll(dir, 0700); err != nil {
				return nil, err
			}
			cmd.Env = append(cmd.Env, key+"="+dir)
		}
	}
	cmd.Dir = cfg.Root
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ComfyUI 启动失败：%w", err)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err == nil {
		err = bindComfyJob(job, uint32(cmd.Process.Pid))
	}
	if err != nil {
		if job != 0 {
			windows.CloseHandle(job)
		}
		cmd.Process.Kill()
		cmd.Wait()
		return nil, err
	}
	s.ownedPID = uint32(cmd.Process.Pid)
	return func() {
		s.ownedPID = 0
		windows.CloseHandle(job)
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}, nil
}
