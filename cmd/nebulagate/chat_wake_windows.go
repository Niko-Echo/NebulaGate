package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"

	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"
)

const wakeSwitch = 6210
const wakeFile = "remote-wake-v1"
const wakeLimit = 120 * time.Second

type wakeMode uint32

const (
	wakeOff wakeMode = iota
	wakeAuto
	wakeOn
	wakePaused // in-memory auto substate; never persisted
)

func parseWakeMode(s string) wakeMode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "on":
		return wakeOn
	case "auto", "custom":
		return wakeAuto
	default:
		return wakeOff
	}
}
func (m wakeMode) title() string {
	switch m {
	case wakeOn:
		return "常开"
	case wakeAuto:
		return "自定义"
	case wakePaused:
		return "自定义（暂停）"
	default:
		return "常关"
	}
}
func (m wakeMode) allowed() bool { return m == wakeOn || m == wakeAuto }

func (b *wakeBatch) stage() int {
	d := b.run.Load()
	if d == nil {
		return 0
	}
	if regular(filepath.Join(*d, "ready.json")) {
		return 75
	}
	if regular(filepath.Join(*d, "config.json")) {
		return 50
	}
	return 25
}

type wakeBatch struct {
	timeout time.Duration
	run     atomic.Pointer[string]
	name    string
	since   time.Time
	done    chan struct{}
	failure string
	waiting int
}
type chatWake struct {
	settings atomic.Pointer[wakePolicy]
	last     atomic.Pointer[wakeResult]
	state    atomic.Uint32
	// Published only by the UI for its currently owned, shared listener.
	listener atomic.Pointer[nativeGateway]
	mu       sync.Mutex
	active   *wakeBatch
	cooldown time.Time
}

// Only fixed categories and timings cross the diagnostic boundary.
type wakeReason uint8

const (
	wakeReady wakeReason = iota
	wakeLength
	wakeEncoding
	wakeBody
	wakeJSON
	wakeModel
	wakeMessage
	wakeDisabled
	wakeManual
	wakeGame
	wakeMissing
	wakeBusy
	wakeStopped
	wakeTimeout
	wakeDisconnected
	wakeFailed
	wakeEngine
	wakeCooling
)

var wakeReasons = [...]string{"就绪 100%", "长度不合规", "不支持压缩", "读取不完整", "格式不合规", "模型不匹配", "缺用户文本", "常关", "手动暂停", "游戏让路", "无就绪配置", "忙或受保护", "共享已停", "等待超时", "连接中断", "加载中断", "引擎不可用", "冷却中"}

type wakeResult struct {
	at      time.Time
	elapsed time.Duration
	reason  wakeReason
	stream  bool
}

func (w *chatWake) record(start time.Time, reason wakeReason, stream bool) {
	now := time.Now()
	w.last.Store(&wakeResult{now, now.Sub(start), reason, stream})
}
func (r *wakeResult) label() string {
	if r == nil {
		return ""
	}
	mode := ""
	if r.stream {
		mode = "流式 "
	}
	return fmt.Sprintf("%s %s%s %.1fs", r.at.Format("15:04:05"), mode, wakeReasons[r.reason], r.elapsed.Seconds())
}
func (b *wakeBatch) step() (string, int) {
	stage := b.stage()
	label := map[int]string{0: "排队", 25: "启动准备", 50: "加载模型", 75: "验证就绪"}[stage]
	if stage == 25 {
		if d := b.run.Load(); d != nil {
			switch {
			case regular(filepath.Join(*d, "cache-cleanup.json")):
				label = "清理已回报"
			case regular(filepath.Join(*d, "cache-cleaning")):
				label = "清理系统 RAM"
			}
		}
	}
	return label, max(10, stage)
}
func (b *wakeBatch) progress() string {
	label, stage := b.step()
	return fmt.Sprintf("%s %d%% · %d 秒 · %d 个等待", label, stage, int(time.Since(b.since).Seconds()), b.waiting)
}

func (w *chatWake) mode() wakeMode { return wakeMode(w.state.Load()) }
func (w *chatWake) change(mode wakeMode) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state.Store(uint32(mode))
	if b := w.active; b != nil {
		w.active = nil
		b.failure = "Remote wake interrupted by manual operation."
		close(b.done)
	}
}
func (w *chatWake) manualUnload() {
	m := w.mode()
	if m == wakeAuto && w.policy().Manual {
		m = wakePaused
	}
	w.change(m)
}
func (w *chatWake) resumeAuto() bool {
	return w.state.CompareAndSwap(uint32(wakePaused), uint32(wakeAuto))
}
func (a *application) wakeLabel() string {
	w := &a.wake
	w.mu.Lock()
	if w.active != nil {
		msg := w.active.progress()
		w.mu.Unlock()
		return msg
	}
	w.mu.Unlock()
	if last := w.last.Load(); last != nil {
		return "最近唤醒 · " + last.label()
	}
	if modelLive(a.model.Phase) {
		return "自动唤醒：" + w.mode().title()
	}
	_, hint := a.wakeStandby()
	return hint
}
func (a *application) wakeUI() {
	if a.controls[wakeSwitch].handle == 0 {
		return
	}
	m := a.wake.mode()
	button := "自动唤醒：" + m.title()
	if m == wakePaused {
		button = "自定义暂停 · 恢复唤醒"
	}
	a.textIfChanged(wakeSwitch, button)
	a.enabled(wakeSwitch, a.modelActionsAvailable() && !a.confirming)
	if a.page == settingsPage {
		a.syncWakeSettings()
	}
	if a.page == homePage {
		a.renderTextStatus()
		a.textIfChanged(212, a.wakeLabel())
	}
}
func (w *chatWake) join(name string) (*wakeBatch, bool) {
	return w.joinFrom(name, nil)
}
func (w *chatWake) joinFrom(name string, source *nativeGateway) (*wakeBatch, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if source != nil && w.listener.Load() != source || !w.mode().allowed() || time.Now().Before(w.cooldown) {
		return nil, false
	}
	if b := w.active; b != nil {
		if b.name != name || b.waiting >= 8 || time.Since(b.since) >= b.limit() {
			return nil, false
		}
		b.waiting++
		return b, false
	}
	limit, _ := w.limits()
	b := &wakeBatch{name: name, since: time.Now(), waiting: 1, done: make(chan struct{}), timeout: limit}
	w.active = b
	return b, true
}
func (w *chatWake) finish(b *wakeBatch, err string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active != b {
		return
	}
	w.active = nil
	b.failure = err
	if err != "" {
		_, cool := w.limits()
		w.cooldown = time.Now().Add(cool)
	}
	close(b.done)
}
func (a *application) launchWake(b *wakeBatch) {
	w := &a.wake
	w.mu.Lock()
	valid := w.active == b && b.waiting > 0 && time.Since(b.since) < b.limit()
	w.mu.Unlock()
	if !valid || !w.mode().allowed() || w.listener.Load() == nil || !a.gatewayIntent.Running || !a.gatewayIntent.Share || !a.modelActionsAvailable() || a.confirming || a.wakeGameBlock() != "" || slots.waiting.Load() != 0 {
		w.finish(b, "Remote wake paused or busy.")
		return
	}
	if modelLive(a.model.Phase) {
		if a.model.Phase == "ready" && a.model.Model == b.name {
			w.finish(b, "")
		} else {
			w.finish(b, "Model already busy.")
		}
		return
	}
	record, err := a.backend.lastReady()
	if err != nil || record.Name != b.name || !regular(record.Source) {
		w.finish(b, "Last ready model not available.")
		return
	}
	eng, ok := resolveEngine(a.engines, record.model)
	if !ok {
		w.finish(b, "Configured engine unavailable.")
		return
	}
	a.wakeOp = b
	a.runBoundModel("replay", record.model, eng)
	if a.modelOp != nil {
		dir := filepath.Join(a.backend.stateDir(), a.modelOp.next)
		b.run.Store(&dir)
	}
}
func (g *nativeGateway) remotePeer(addr string) bool {
	host, s, e := net.SplitHostPort(addr)
	if e != nil || host != loopback || g.share == "" {
		return false
	}
	port, e := strconv.Atoi(s)
	if e != nil {
		return false
	}
	pid := loopbackOwner(port, g.port)
	if pid == 0 {
		return false
	}
	h, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var path [32768]uint16
	n := uint32(len(path))
	return windows.QueryFullProcessImageName(h, 0, &path[0], &n) == nil && strings.EqualFold(filepath.Clean(g.share), windows.UTF16ToString(path[:n]))
}
func wakeQuestion(raw []byte, name string) (bool, bool) {
	stream, reason := checkWakeQuestion(raw, name)
	return stream, reason == wakeReady
}
func checkWakeQuestion(raw []byte, name string) (bool, wakeReason) {
	var input struct {
		Model    string
		Stream   bool
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if !uniqueJSON(raw) || json.Unmarshal(raw, &input) != nil {
		return false, wakeJSON
	}
	if input.Model != name || name == "" {
		return input.Stream, wakeModel
	}
	if len(input.Messages) == 0 {
		return input.Stream, wakeMessage
	}
	last := input.Messages[len(input.Messages)-1]
	if last.Role != "user" {
		return input.Stream, wakeMessage
	}
	var text string
	if json.Unmarshal(last.Content, &text) == nil {
		if strings.TrimSpace(text) != "" {
			return input.Stream, wakeReady
		}
		return input.Stream, wakeMessage
	}
	var parts []struct{ Type, Text string }
	if json.Unmarshal(last.Content, &parts) == nil {
		for _, p := range parts {
			if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
				return input.Stream, wakeReady
			}
		}
	}
	return input.Stream, wakeMessage
}

// Once a stream has emitted an SSE comment, HTTP status is committed.
type wakeStream struct {
	http.ResponseWriter
	failed bool
}

func (s *wakeStream) Unwrap() http.ResponseWriter { return s.ResponseWriter }
func (s *wakeStream) Flush()                      { http.NewResponseController(s.ResponseWriter).Flush() }
func (s *wakeStream) WriteHeader(code int) {
	if code >= 400 && !s.failed {
		s.failed = true
		fmt.Fprintf(s.ResponseWriter, "data: {\"error\":{\"message\":\"Remote model unavailable\",\"code\":%d}}\n\ndata: [DONE]\n\n", code)
		s.Flush()
	}
}
func (s *wakeStream) Write(p []byte) (int, error) {
	if s.failed {
		return len(p), nil
	}
	return s.ResponseWriter.Write(p)
}
func wakeWait(ctx context.Context, w http.ResponseWriter, b *wakeBatch, stream bool, interval time.Duration) (http.ResponseWriter, bool) {
	timer := time.NewTimer(time.Until(b.since.Add(b.limit())))
	defer timer.Stop()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return w, false
		case <-timer.C:
			gatewayError(w, 504, "Model loading timed out.")
			return w, false
		case <-b.done:
			if b.failure != "" {
				gatewayError(w, 503, b.failure)
				return w, false
			}
			if s, ok := w.(*wakeStream); ok && ctx.Err() == nil {
				if _, err := io.WriteString(s, ": nebulagate ready stage_percent=100\n\n"); err != nil {
					return w, false
				}
				s.Flush()
			}
			return w, ctx.Err() == nil
		case <-t.C:
			if stream {
				if _, ok := w.(*wakeStream); !ok {
					w.Header().Set("Content-Type", "text/event-stream")
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("X-Accel-Buffering", "no")
					w = &wakeStream{ResponseWriter: w}
				}
				if _, err := fmt.Fprintf(w, ": nebulagate loading stage_percent=%d elapsed=%ds\n\n", b.stage(), int(time.Since(b.since).Seconds())); err != nil {
					return w, false
				}
				if http.NewResponseController(w).Flush() != nil {
					return w, false
				}
			}
		}
	}
}
func (g *nativeGateway) coldChat(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, bool) {
	a := g.wakeApp
	if a == nil || a.wake.listener.Load() != g {
		return w, true
	}
	if p, _, _, _ := g.gatewayChatTarget(); p != 0 {
		return w, true
	}
	if !g.remotePeer(r.RemoteAddr) {
		return w, true
	}
	start := time.Now()
	reason := wakeDisabled
	stream := false
	if r.Method == http.MethodPost {
		defer func() { a.wake.record(start, reason, stream) }()
	}
	if a.wake.mode() == wakeOff {
		return w, true
	}
	if a.wake.mode() == wakePaused {
		reason = wakeManual
		gatewayError(w, 503, "Remote wake paused after manual unload.")
		return w, false
	}
	if a.wakeGameBlock() != "" {
		reason = wakeGame
		gatewayError(w, 503, "Remote wake paused for game.")
		return w, false
	}
	m, e := g.lastReady()
	if e != nil || m.Name == "" {
		reason = wakeMissing
		gatewayError(w, 503, "Last ready model not available.")
		return w, false
	}
	if r.Method == "GET" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{map[string]any{"id": m.Name, "object": "model", "owned_by": "NebulaGate", "status": "standby"}}})
		return w, false
	}
	if r.ContentLength <= 0 || r.ContentLength > imageEchoChatLimit || r.Header.Get("Content-Encoding") != "" {
		reason = wakeLength
		if r.Header.Get("Content-Encoding") != "" {
			reason = wakeEncoding
		}
		gatewayError(w, 400, "Expected a bounded chat request.")
		return w, false
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(20 * time.Second))
	data, e := io.ReadAll(io.LimitReader(r.Body, r.ContentLength+1))
	rc.SetReadDeadline(time.Time{})
	if e != nil || int64(len(data)) != r.ContentLength {
		reason = wakeBody
	} else {
		stream, reason = checkWakeQuestion(data, m.Name)
	}
	if reason != wakeReady {
		gatewayError(w, 400, "Wake requires a user question for the configured model.")
		return w, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	if r.Context().Err() != nil || a.wake.listener.Load() != g {
		reason = wakeStopped
		gatewayError(w, 503, "Remote sharing stopped.")
		return w, false
	}
	b, first := a.wake.joinFrom(m.Name, g)
	if b == nil {
		reason = wakeBusy
		a.wake.mu.Lock()
		if time.Now().Before(a.wake.cooldown) {
			reason = wakeCooling
		}
		a.wake.mu.Unlock()
		gatewayError(w, 503, "Remote wake busy or paused.")
		return w, false
	}
	defer func() { a.wake.mu.Lock(); b.waiting--; a.wake.mu.Unlock() }()
	if first {
		a.queue(func() { a.launchWake(b) })
	}
	writer, ok := wakeWait(r.Context(), w, b, stream, 2*time.Second)
	if !ok {
		reason = wakeDisconnected
		select {
		case <-b.done:
			switch b.failure {
			case "Remote wake paused or busy.", "Model already busy.":
				reason = wakeBusy
			case "Last ready model not available.":
				reason = wakeMissing
			case "Configured engine unavailable.":
				reason = wakeEngine
			case "Remote wake interrupted by manual operation.":
				reason = wakeManual
			case "": // Connection lost after readiness.
			default:
				reason = wakeFailed
			}
		default:
			if time.Since(b.since) >= b.limit() {
				reason = wakeTimeout
			}
		}
	}
	return writer, ok
}
