package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type ratePoint struct {
	at    time.Time
	value float64
	start bool // never join across idle, missing telemetry or a different node/turn
}
type rateTrace struct {
	points []ratePoint
	active bool
}

const staleRate = 4 * time.Second

func (r *rateTrace) add(at time.Time, v float64) {
	p := r.points
	for len(p) > 0 && (at.Sub(p[0].at) > time.Minute || len(p) >= 2048) {
		p = p[1:]
	}
	start := !r.active || len(p) == 0 || at.Sub(p[len(p)-1].at) > staleRate
	r.points = append(p, ratePoint{at, v, start})
	r.active = true
}

type textTrace struct {
	rateTrace
	round string
	last  time.Time
	rates []ratePoint
}

func (t *textTrace) observe(s resourceSample) {
	if s.tokenAt.IsZero() {
		t.active = false
		return
	}
	if s.round != t.round || s.round == "" || s.tokenAt.Before(t.last) {
		t.round, t.rates, t.active = s.round, nil, false
	}
	if !s.live.valid {
		t.active = false
		return // freeze the last output window through idle
	}
	t.last = s.tokenAt
	if !s.output.valid || s.output.value <= 0 || s.round == "" {
		t.active = false
		return
	}
	t.add(s.tokenAt, s.output.value)
	for len(t.rates) > 0 && s.tokenAt.Sub(t.rates[0].at) > 10*time.Second {
		t.rates = t.rates[1:]
	}
	t.rates = append(t.rates, t.points[len(t.points)-1])
}
func (t *textTrace) extrema(seconds int) (lo, hi reading) {
	for _, p := range t.rates {
		if t.last.Sub(p.at) > time.Duration(seconds)*time.Second {
			continue
		}
		if !lo.valid || p.value < lo.value {
			lo = measured(p.value)
		}
		if !hi.valid || p.value > hi.value {
			hi = measured(p.value)
		}
	}
	return
}

// The supervisor serializes image jobs. Only the websocket reader writes this
// trace; the UI takes a bounded copy and releases the lock before painting.
type samplingTrace struct {
	mu sync.Mutex
	rateTrace
}

func (r *samplingTrace) snapshot(now time.Time) ([]ratePoint, reading) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ratePoint(nil), r.points...), r.latestLocked(now)
}

func (r *samplingTrace) latest(now time.Time) reading {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.latestLocked(now)
}

func (r *samplingTrace) latestLocked(now time.Time) reading {
	if r.active && len(r.points) > 0 {
		p := r.points[len(r.points)-1]
		if age := now.Round(0).Sub(p.at); age >= 0 && age <= staleRate {
			return measured(p.value)
		}
	}
	return reading{}
}

type progressEvent struct {
	Type string
	Data struct {
		Prompt     string `json:"prompt_id"`
		Node       string
		Value, Max int
	}
	at time.Time
}
type progressWatch struct {
	trace        *samplingTrace
	graph        map[string]imageNode
	prompt       string
	previous     progressEvent
	pending      []progressEvent
	disconnected bool
	cancel       context.CancelFunc
	done         chan struct{}
}

func (w *progressWatch) bind(id string) {
	w.trace.mu.Lock()
	defer w.trace.mu.Unlock()
	w.prompt = id
	for _, e := range w.pending {
		w.apply(e)
	}
	w.pending = nil
	if w.disconnected {
		w.trace.active = false
	}
}
func (w *progressWatch) apply(e progressEvent) {
	d := e.Data
	if d.Prompt == "" {
		return
	}
	if w.prompt == "" {
		if len(w.pending) < 128 {
			w.pending = append(w.pending, e)
		}
		return
	}
	if d.Prompt != w.prompt {
		return
	}
	switch e.Type {
	case "executing", "execution_error", "execution_success", "execution_interrupted":
		w.previous = progressEvent{}
		w.trace.active = false
	case "progress":
		switch w.graph[d.Node].ClassType {
		case "KSampler", "KSamplerAdvanced", "SamplerCustom", "SamplerCustomAdvanced":
		default:
			return
		}
		if d.Max <= 0 || d.Value < 0 || d.Value > d.Max {
			return
		}
		prev := w.previous
		if prev.Data.Node == d.Node && prev.Data.Max == d.Max && prev.Data.Value == d.Value {
			return
		}
		w.previous = e
		dt := e.at.Sub(prev.at)
		if prev.Data.Node != d.Node || prev.Data.Max != d.Max || d.Value <= prev.Data.Value || dt <= 0 || dt > staleRate {
			w.trace.active = false
			return
		}
		w.trace.add(e.at, float64(d.Value-prev.Data.Value)/dt.Seconds())
		if d.Value == d.Max {
			w.trace.active = false
		}
	}
}

func (r *samplingTrace) watch(ctx context.Context, c *comfyClient, clientID string, graph map[string]imageNode) *progressWatch {
	w := &progressWatch{trace: r, graph: graph}
	// Subscribe before submission. Keep receipt timestamps even if the first
	// events race the HTTP response containing the server-assigned prompt ID.
	dial, stop := context.WithTimeout(ctx, 400*time.Millisecond)
	defer stop()
	address := "ws" + strings.TrimPrefix(c.base, "http") + "/ws?clientId=" + url.QueryEscape(clientID)
	conn, _, err := websocket.Dial(dial, address, &websocket.DialOptions{HTTPClient: &http.Client{CheckRedirect: noRedirect}})
	if err != nil {
		return w
	}
	conn.SetReadLimit(16 << 20)
	ctx, w.cancel = context.WithCancel(ctx)
	w.done = make(chan struct{})
	go func() {
		defer close(w.done)
		defer conn.CloseNow()
		defer func() { r.mu.Lock(); w.disconnected = true; r.active = false; r.mu.Unlock() }()
		for {
			kind, reader, err := conn.Reader(ctx)
			if err != nil {
				return
			}
			var e progressEvent
			if kind == websocket.MessageText {
				data, err := io.ReadAll(io.LimitReader(reader, 64<<10))
				e.at = time.Now()
				if err != nil {
					return
				}
				if json.Unmarshal(data, &e) == nil {
					r.mu.Lock()
					w.apply(e)
					r.mu.Unlock()
				}
			}
			if _, err = io.Copy(io.Discard, reader); err != nil {
				return
			}
		}
	}()
	return w
}
func (w *progressWatch) close() {
	if w.cancel != nil {
		w.cancel()
		<-w.done
		w.cancel = nil
	}
}
