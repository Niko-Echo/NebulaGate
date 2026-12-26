package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"native-launcher/internal/cacheauth"
)

// The preview is single-instance. Both gateway modes and even a replacement
// listener share this admission gate. Never wait for an image inside a stream.
type modelSlots struct {
	activity taskClock
	owner    sync.Mutex
	requests sync.RWMutex
	draining atomic.Bool
	waiting  atomic.Int32
	epoch    atomic.Uint64
}

var slots modelSlots
var errYieldSlot = errors.New("waiting for manual operation or game")

func (m *modelSlots) manual() func() {
	m.waiting.Add(1)
	m.epoch.Add(1)
	m.owner.Lock()
	m.requests.Lock()
	return func() { m.requests.Unlock(); m.owner.Unlock(); m.waiting.Add(-1) }
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func actualFree() int {
	var sample resourceSample
	nvidia().sample(&sample)
	if !sample.vram.valid {
		return -1
	}
	return int(sample.vramFree >> 20)
}

// Called only by the slot owner. Bound the wait: an existing stream may
// itself be polling for its image tool result.
func (m *modelSlots) drain(ctx context.Context, canceled func() bool) bool {
	m.draining.Store(true)
	defer m.draining.Store(false)
	until := time.Now().Add(5 * time.Second)
	for ctx.Err() == nil && m.waiting.Load() == 0 && !canceled() && time.Now().Before(until) {
		if m.requests.TryLock() {
			return true
		}
		time.Sleep(40 * time.Millisecond)
	}
	return false
}

func fullImageCleanup(b backend) (string, error) {
	// Consume only a fresh, completed receipt for this exact unload. The
	// following text replay is a distinct load and must clean again.
	path := filepath.Join(b.stateDir(), "cache-after-done.json")
	var receipt struct{ Run, Outcome string }
	if run, err := b.activeRun(); err == nil && run != "" && !supervisorLive(run) && readJSON(path, &receipt) == nil && receipt.Run == filepath.Base(run) && receipt.Outcome == "completed" {
		if f, err := os.Stat(path); err == nil && time.Since(f.ModTime()) >= 0 && time.Since(f.ModTime()) < 90*time.Second && os.Remove(path) == nil {
			return "completed after unload", nil
		}
	}
	result, err := cacheauth.Run()
	return imageReceipt(false, result, err)
}

func imageReceipt(standby bool, result cacheauth.Result, err error) (string, error) {
	outcome, reason := cacheauth.ResultReport(result, err)
	if standby {
		outcome += " standby"
	}
	if err == nil && result == cacheauth.Completed {
		return outcome, nil
	}
	text := outcome + ": " + reason
	if errors.Is(err, cacheauth.ErrUnavailable) {
		return text, nil // confirmed absent/revoked grant; no interactive fallback
	}
	return text, errors.New("未确认加载前清理完成 · " + text)
}

func (snap imageSnapshot) shareable() bool {
	return !snap.invalid && snap.live && snap.resolved &&
		(snap.record.Engine == "strata" || snap.record.Engine == "basalt")
}

func (s *imageSupervisor) stillCurrent(snap imageSnapshot) bool {
	now := s.snapshotActive()
	if now.invalid || now.run != snap.run || now.epoch != snap.epoch || now.live != snap.live {
		return false
	}
	if !now.live {
		return true
	}
	if !now.shareable() || now.record.Engine != snap.record.Engine || now.record.Run != snap.record.Run {
		return false
	}
	var state struct{ Phase, Backend string }
	_, stopErr := os.Stat(filepath.Join(now.run, "stop"))
	return errors.Is(stopErr, os.ErrNotExist) && readJSON(filepath.Join(now.run, "status.json"), &state) == nil &&
		state.Phase == "ready" && (state.Backend == now.record.Engine || state.Backend == "")
}

func (s *imageSupervisor) beforeImage(ctx context.Context, job *imageJob, snap *imageSnapshot, canceled func() bool) error {
	if snap != nil {
		if !s.stillCurrent(*snap) {
			return errors.New("managed model changed")
		}
		if !snap.elastic() {
			job.Cleanup = "skipped standby: non-elastic profile"
			return nil
		}
	}
	b := s.app.backend
	on, err := b.cacheAutoSetting()
	if err != nil {
		job.Cleanup = "setting unavailable"
		return err
	}
	if !on {
		job.Cleanup = "disabled"
		return nil
	}
	if snap == nil {
		job.Cleanup, err = fullImageCleanup(b)
		if job.Portable {
			return err
		}
		return nil
	}
	job.Cleanup = "failed standby: text drain interrupted or timed out"
	if !slots.drain(ctx, canceled) {
		if canceled() || ctx.Err() != nil {
			return errImageComfyCanceled
		}
		if slots.waiting.Load() != 0 {
			return errYieldSlot
		}
		return errors.New(job.Cleanup)
	}
	defer slots.requests.Unlock()
	current := func() bool {
		return s.stillCurrent(*snap) && snap.elastic()
	}
	if !current() {
		job.Cleanup = "failed standby: managed model changed"
		return errors.New(job.Cleanup)
	}
	if canceled() || ctx.Err() != nil {
		return errImageComfyCanceled
	}
	if slots.waiting.Load() != 0 || s.gameBusy() {
		return errYieldSlot
	}
	result, callErr := s.standby()
	job.Cleanup, err = imageReceipt(true, result, callErr)
	if err == nil && !current() {
		return errors.New("清理期间托管模型已变更")
	}
	return err
}

func (snap imageSnapshot) elastic() bool {
	if !snap.live || !snap.resolved || snap.record.Engine != "strata" || snap.record.Run != filepath.Base(snap.run) {
		return false
	}
	var config struct {
		Args []string
		GPU  int
	}
	if readJSON(filepath.Join(snap.run, "config.json"), &config) != nil || config.GPU != 0 || !slices.Contains(config.Args, "--vram-elastic") {
		return false
	}
	for i, v := range config.Args {
		if v == "--kv-resident=32768" || v == "--kv-resident" && i+1 < len(config.Args) && config.Args[i+1] == "32768" {
			return true
		}
	}
	return false
}

func (s *imageSupervisor) reserve(snap imageSnapshot, target any) error {
	b := s.app.backend
	port, key := b.gatewayTarget()
	run, err := b.activeRun()
	if port == 0 || err != nil || run != snap.run {
		return errors.New("活动模型已变更")
	}
	return postReserve(port, key, target)
}

func postReserve(port int, key string, target any) error {
	body, err := json.Marshal(map[string]any{"reserve_mib": target})
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/vram", port), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 90 * time.Second, CheckRedirect: noRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result map[string]any
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil || result["status"] != "ok" || result["error"] != nil {
		return fmt.Errorf("Strata 显存调整失败 (%d)", resp.StatusCode)
	}
	return nil
}

type recovery struct {
	snap    imageSnapshot
	stopped bool
	retries int
}

func (s *imageSupervisor) gameNote(text string) {
	s.app.monitor.status.Store(&text)
}

// The bridge finishes after-unload cleanup before pause-owned returns. Even
// a partial/failed receipt represents an attempt, never a reason to repeat it.
func (s *imageSupervisor) cleanupForGame(snap imageSnapshot) string {
	b := s.app.backend
	if run, e := b.activeRun(); e != nil || run != snap.run || supervisorLive(run) {
		return "运行已变更，跳过清理"
	}
	report := filepath.Join(snap.run, "cache-after.json")
	if data, e := os.ReadFile(report); e == nil {
		return cacheReportText(decodeCacheReport(data))
	} else if !os.IsNotExist(e) {
		return "清理结果不可读"
	}
	if on, e := b.cacheAfterSetting(); e != nil || on {
		return "等待卸载清理回执"
	}
	if slots.waiting.Load() != 0 || slots.epoch.Load() != snap.epoch {
		return "手动操作优先"
	}
	result, err := cacheauth.Run()
	outcome, reason := cacheauth.ResultReport(result, err)
	return "清理：" + outcome + " " + reason
}

type gameAction struct {
	since time.Time
	mode  int
}

// Called only by the single slot owner. A manual action during detection
// supersedes this session, even when the request lease was still busy.
func (s *imageSupervisor) enterGame(g *gameDetection, mode int) {
	action := gameAction{g.since, mode}
	if mode == gameOff || action == s.handledGame {
		return
	}
	if g.epoch != slots.epoch.Load() {
		s.handledGame = action
		s.gameNote("手动操作优先")
		return
	}
	if s.pending != nil && (s.pending.stopped || mode != gamePerformance) {
		s.handledGame = action
		s.gameNote("已有延迟恢复")
		return
	}
	if !slots.requests.TryLock() {
		s.gameNote("等待文字请求结束")
		return
	}
	defer slots.requests.Unlock()
	snap := s.snapshotActive()
	if slots.waiting.Load() != 0 || snap.epoch != g.epoch || slots.epoch.Load() != g.epoch {
		return
	}
	if snap.invalid || !snap.live || !snap.resolved {
		s.handledGame = action
		s.gameNote(g.name + " · 无可恢复模型")
		return
	}
	var state struct{ Phase string }
	if readJSON(filepath.Join(snap.run, "status.json"), &state) != nil || state.Phase != "ready" {
		return
	}
	if _, e := os.Stat(filepath.Join(snap.run, "stop")); !os.IsNotExist(e) {
		return
	}
	if s.pending != nil && s.pending.snap.run != snap.run {
		return
	}
	s.handledGame = action
	if mode == gamePerformance {
		stopped, err := s.stopModel(snap)
		if stopped {
			s.pending = &recovery{snap: snap, stopped: true}
		}
		if !stopped || err != nil {
			s.gameNote("卸载未确认，跳过清理")
			return
		}
		s.gameNote(g.name + " · 已卸载 · " + s.gameCleanup(snap))
		return
	}
	if !snap.elastic() {
		s.gameNote(g.name + " · 模型不支持弹性调整")
		return
	}
	// Retain a reset even on a lost HTTP reply: the engine may have applied it.
	s.pending = &recovery{snap: snap}
	if err := s.resize(snap, 10240); err != nil {
		s.gameNote("显存调整未确认")
		return
	}
	s.gameNote(g.name + " · 已预留 10 GiB")
}

func (s *imageSupervisor) schedule() {
	jobs := s.scanImageActivity()
	if slots.waiting.Load() != 0 || !slots.owner.TryLock() {
		return
	}
	defer slots.owner.Unlock()
	defer func() { s.recoveryHeld.Store(s.pending != nil) }()
	gaming := s.gameBusy()
	if s.pending != nil && s.pending.snap.epoch != slots.epoch.Load() {
		s.pending = nil
		s.gameNote("手动操作已取消恢复")
	}
	if activity := s.activity.Load(); activity != nil && activity.phase == "unavailable" {
		return
	}
	for _, job := range jobs {
		if job.Phase == "running" {
			return
		}
	}
	if gaming {
		if g := s.app.monitor.game.Load(); g != nil && !g.since.IsZero() {
			s.enterGame(g, s.app.monitor.config().Mode)
		} else {
			s.gameNote("冷却中")
		}
		return
	}
	s.handledGame = gameAction{}
	if s.pending != nil {
		if !slots.requests.TryLock() {
			return
		}
		defer slots.requests.Unlock()
		p := s.pending
		if slots.waiting.Load() != 0 || p.snap.epoch != slots.epoch.Load() {
			return
		}
		s.pending = nil
		if p.stopped {
			defer slots.activity.begin()()
			job := &imageJob{}
			s.restoreModel(p.snap, true, job)
			if job.Restored {
				s.gameNote("模型已恢复")
			} else {
				s.gameNote(job.RestoreNote)
			}
		} else if err := s.resize(p.snap, nil); err != nil {
			if p.retries < 3 {
				p.retries++
				s.pending = p
				s.gameNote("显存恢复待重试")
			} else {
				s.gameNote("显存恢复失败")
			}
		} else {
			s.gameNote("显存已恢复")
		}
		return
	}
	s.claimAndRun(jobs)
}

// Explicit coexistence still needs the Comfy floor. Auto keeps a 256 MiB margin.
func directRoom(mode string, free int) bool {
	return mode == sharedMode && free >= 8192 || (mode == autoMode || mode == "") && free >= 8448
}

// A shared request lease can only run directly; transitions need the writer.
func (s *imageSupervisor) dispatch(cfg imageConfig, job *imageJob, canceled func() bool, run func(*imageSnapshot) error) error {
	snap := s.snapshotActive()
	if snap.invalid || snap.live && !snap.resolved {
		return errors.New("无法确认托管模型状态")
	}
	interruption := func() error {
		if canceled() || s.ctx.Err() != nil {
			return errImageComfyCanceled
		}
		if slots.waiting.Load() != 0 || s.gameBusy() {
			return errYieldSlot
		}
		return nil
	}
	if err := interruption(); err != nil {
		return err
	}
	shared := cfg.portable && snap.elastic() && job.Mode != soleMode
	if job.sharedLease && (!cfg.portable || shared || !snap.shareable() || job.Mode == soleMode) {
		return errYieldSlot
	}
	if cfg.portable && !shared && job.Mode != soleMode && snap.shareable() {
		if !s.stillCurrent(snap) || !s.ramOK() {
			return errors.New("managed model changed or insufficient RAM")
		}
		if directRoom(job.Mode, s.free()) {
			if err := interruption(); err != nil {
				return err
			}
			job.Strategy = sharedMode
			if job.sharedLease {
				return run(&snap)
			}
			slots.requests.Unlock()
			err := run(&snap)
			// A text stream may be waiting for this image. No resize to undo.
			s.resetDeferred = !slots.requests.TryLock()
			return err
		}
		if job.Mode == sharedMode {
			return errors.New("insufficient free VRAM for coexistence")
		}
		if job.sharedLease {
			return errYieldSlot
		}
	}
	reset := func() error {
		if slots.waiting.Load() != 0 {
			return nil
		}
		if s.gameBusy() {
			s.pending = &recovery{snap: snap}
			job.RestoreNote = "游戏结束后恢复显存"
			return nil
		}
		if err := s.resize(snap, nil); err != nil {
			s.pending = &recovery{snap: snap}
			job.RestoreNote = "显存恢复待重试"
			return err
		}
		job.Restored = true
		return nil
	}
	if shared {
		err := s.resize(snap, 10240)
		if err == nil {
			for i := 0; i < 12 && s.free() < 8448 && interruption() == nil; i++ {
				time.Sleep(200 * time.Millisecond)
			}
			if s.free() < 8448 {
				err = errors.New("实际显存未达到共存要求")
			}
		}
		if err == nil && interruption() == nil {
			job.Strategy = sharedMode
			slots.requests.Unlock()
			err = run(&snap)
			// Never withhold an image while a text stream might itself be
			// waiting for its tool result. Reset on the first idle tick.
			if !slots.requests.TryLock() {
				s.resetDeferred = true
				s.pending = &recovery{snap: snap}
				job.RestoreNote = "文字请求结束后恢复显存"
				return err
			}
			resetErr := reset()
			if err == nil && resetErr != nil {
				job.RestoreNote = "图像已保存，显存恢复待重试"
			}
			return err
		}
		if resetErr := reset(); resetErr != nil {
			return errors.Join(err, resetErr, errors.New("显存恢复未完成"))
		}
		if s.pending != nil {
			return errYieldSlot
		}
		job.Restored = false
		if reason := interruption(); reason != nil {
			return reason
		}
		if job.Mode == sharedMode {
			return err
		}
	}
	if snap.live && job.Mode == sharedMode {
		return errors.New("当前模型或绘图配置不支持共存")
	}
	if reason := interruption(); reason != nil {
		return reason
	}
	job.Strategy = soleMode
	stopped, err := s.stopModel(snap)
	job.ModelStopped = stopped
	if err == nil && snap.live && !stopped {
		err = errors.New("文字模型未释放")
	}
	if err == nil {
		if err = interruption(); err == nil {
			err = run(nil)
		}
	}
	if stopped && slots.waiting.Load() == 0 {
		if s.gameBusy() {
			s.pending = &recovery{snap: snap, stopped: true}
			job.RestoreNote = "游戏结束后恢复模型"
		} else {
			s.restoreModel(snap, true, job)
		}
	}
	return err
}

// Check task cancellation even if a Comfy request is stuck waiting for I/O.
func watchJob(ctx context.Context, canceled func() bool) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(350 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if canceled() {
					cancel()
					return
				}
			}
		}
	}()
	// A tick may already be reading the job on disk when cancellation wins.
	return ctx, func() {
		cancel()
		<-done
	}
}
