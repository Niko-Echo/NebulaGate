package main

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"time"
)

var resourceHTTP = &http.Client{
	Timeout: 600 * time.Millisecond,
	Transport: &http.Transport{
		MaxIdleConns: 1, IdleConnTimeout: 10 * time.Second, DisableCompression: true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func readEngineMetrics(port int, key, path string, target any) int {
	req, err := http.NewRequest(http.MethodGet, "http://"+net.JoinHostPort(loopback, strconv.Itoa(port))+path, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := resourceHTTP.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, target) != nil {
		return 0
	}
	return http.StatusOK
}

type finishedTurn struct {
	ID     string
	Time   float64
	Output *int64   `json:"output_tokens"`
	MS     *float64 `json:"decode_ms"`
	Rate   *float64 `json:"decode_tok_s"`
}

func (t finishedTurn) mean() reading {
	if t.Output != nil && t.MS != nil && *t.MS > 0 {
		return measured(float64(*t.Output) / (*t.MS / 1000))
	}
	if t.Rate != nil {
		return measured(*t.Rate)
	}
	return reading{}
}

type liveTurn struct {
	id      string
	started float64
	tokens  int64
	mean    reading
	serial  bool
}

type tokenSnapshot struct {
	model     string
	at        time.Time
	busy      bool
	turns     []liveTurn
	completed []finishedTurn
}

type turnWindow struct {
	start, last  time.Time
	first, count int64
	live         reading
	serial       bool
}

type tokenSampler struct {
	at           time.Time
	output       reading
	run, model   string
	retainedID   string
	retainedMean reading
	recentID     string
	recentTime   float64
	ignoreRecent bool
	legacyStrata bool
	windows      map[string]turnWindow
}

func (s *tokenSampler) sample(b backend, run string, state runResourceState) (model, round string, live, mean reading) {
	s.at, s.output = time.Time{}, reading{}
	if s.run != run {
		*s = tokenSampler{run: run}
	}
	if run == "" || state.Phase != "ready" || state.Port < 1 || state.Port > 65535 {
		s.windows = nil
		return
	}
	keyDir := b.stateDir()
	if state.Backend == "basalt" {
		keyDir = run
	} else if state.Backend != "" && state.Backend != "strata" {
		return
	}
	key, err := readBearer(filepath.Join(keyDir, "api.key"))
	if err != nil {
		s.windows = nil
		return
	}
	snapshot := s.read(state.Port, key, state.Backend == "basalt")
	if snapshot.at.IsZero() || !supervisorLive(run) {
		s.windows = nil
		return
	}
	if s.model != snapshot.model {
		s.model, s.windows = snapshot.model, nil
		s.retainedID, s.retainedMean = "", reading{}
		s.recentID, s.recentTime, s.ignoreRecent = "", 0, false
	}
	round, live, mean = s.update(snapshot)
	if round != "" {
		round = run + "\x00" + s.model + "\x00" + round
	}
	return s.model, round, live, mean
}

func (s *tokenSampler) read(port int, key string, basalt bool) tokenSnapshot {
	if !basalt && !s.legacyStrata {
		snapshot, status := readStrataTelemetry(port, key)
		if status == http.StatusOK {
			return snapshot
		}
		if status != http.StatusNotFound && status != http.StatusNotImplemented &&
			status != http.StatusUnauthorized && status != http.StatusForbidden {
			return tokenSnapshot{}
		}
		s.legacyStrata = true
	}
	var metrics struct {
		Engine struct{ Model string }
		Live   struct {
			State  string
			Queued int
		}
		Requests []finishedTurn
	}
	if readEngineMetrics(port, key, "/metrics", &metrics) != http.StatusOK {
		return tokenSnapshot{}
	}
	snapshot := tokenSnapshot{model: metrics.Engine.Model, at: time.Now(), completed: metrics.Requests,
		busy: metrics.Live.State == "generating" || metrics.Live.State == "reading" || metrics.Live.Queued > 0}
	if !basalt {
		return snapshot
	}
	for i := range snapshot.completed {
		snapshot.completed[i].ID = basaltTurnID(snapshot.completed[i].Time)
	}
	if metrics.Live.State != "generating" {
		return snapshot
	}
	var slots []struct {
		State     string
		Started   float64
		Generated *int64
		TTFT      *float64 `json:"ttft_s"`
	}
	if readEngineMetrics(port, key, "/slots", &slots) == http.StatusOK {
		snapshot.at = time.Now()
		for _, slot := range slots {
			if slot.State == "decoding" && slot.Started > 0 && slot.Generated != nil && *slot.Generated >= 0 {
				turn := liveTurn{id: basaltTurnID(slot.Started), started: slot.Started, tokens: *slot.Generated}
				if slot.TTFT != nil && *slot.TTFT >= 0 {
					turn.mean = meanSinceFirst(turn.tokens, wallSeconds(snapshot.at), slot.Started+*slot.TTFT)
				}
				snapshot.turns = append(snapshot.turns, turn)
			}
		}
	}
	return snapshot
}

func basaltTurnID(started float64) string {
	if started <= 0 {
		return ""
	}
	return strconv.FormatFloat(started, 'g', -1, 64)
}

func wallSeconds(at time.Time) float64 {
	return float64(at.UnixMicro()) / 1e6
}

func meanSinceFirst(tokens int64, at, first float64) reading {
	// The first token is already present at the start of this interval.
	if tokens > 0 && first > 0 && at-first >= 0.1 {
		return measured(float64(tokens-1) / (at - first))
	}
	return reading{}
}

func readStrataTelemetry(port int, key string) (tokenSnapshot, int) {
	var telemetry struct {
		SampledAt float64 `json:"sampled_at"`
		Model     struct{ ID string }
		Activity  struct {
			Events []struct {
				ID    string `json:"request_id"`
				At    float64
				Event string
			}
		}
		Work struct {
			Active         int
			SlotsEffective int `json:"slots_effective"`
			Requests       []struct {
				ID, State  string
				QueuedAt   float64  `json:"queued_at"`
				FirstToken *float64 `json:"first_engine_token_s"`
				Generated  *int64
			}
		}
		Rates struct {
			OutputCounter *int64 `json:"output_tokens_server_counter"`
		}
		Totals struct {
			Output *int64 `json:"output_tokens"`
		}
		Recent []finishedTurn
	}
	status := readEngineMetrics(port, key, "/v1/telemetry", &telemetry)
	if status != http.StatusOK {
		return tokenSnapshot{}, status
	}
	work := telemetry.Work
	snapshot := tokenSnapshot{model: telemetry.Model.ID, at: time.Now(), busy: work.Active > 0, completed: telemetry.Recent}
	for _, row := range work.Requests {
		snapshot.busy = true
		count := row.Generated
		serial := count == nil && row.FirstToken != nil && work.SlotsEffective == 1 && work.Active == 1 &&
			len(work.Requests) == 1 && telemetry.Rates.OutputCounter != nil && telemetry.Totals.Output != nil
		if serial {
			// In serial mode this is the sole active request's engine counter.
			inFlight := *telemetry.Rates.OutputCounter - *telemetry.Totals.Output
			count = &inFlight
		}
		if row.ID != "" && row.QueuedAt > 0 && count != nil && *count >= 0 &&
			(row.State == "decoding" || row.State == "generating" || row.FirstToken != nil) {
			turn := liveTurn{id: row.ID, started: row.QueuedAt, tokens: *count, serial: serial}
			for _, event := range telemetry.Activity.Events {
				if event.Event == "first_token" && event.ID == row.ID {
					turn.mean = meanSinceFirst(turn.tokens, telemetry.SampledAt, event.At)
					break
				}
			}
			snapshot.turns = append(snapshot.turns, turn)
		}
	}
	return snapshot, status
}

// update keeps one sampling window per in-flight turn and reports the newest
// turn's window rate (live) and mean, so both readings belong to one round.
// A busy engine without an attributable turn means the task has no output yet.
// Idle shows the newest completed round's final mean and no live rate.
func (s *tokenSampler) update(snapshot tokenSnapshot) (id string, live, mean reading) {
	s.at, s.output = snapshot.at, reading{}
	windows := make(map[string]turnWindow, len(snapshot.turns))
	var newest float64
	for _, turn := range snapshot.turns {
		window := s.windows[turn.id]
		span := snapshot.at.Sub(window.last)
		if window.last.IsZero() || window.count == 0 || span < time.Second || span > 3*resourceInterval ||
			turn.tokens < window.count || window.serial != turn.serial {
			window = turnWindow{start: snapshot.at, first: turn.tokens, serial: turn.serial}
		} else {
			window.live = measured(float64(turn.tokens-window.count) / span.Seconds())
		}
		window.last, window.count = snapshot.at, turn.tokens
		windows[turn.id] = window
		if turn.started > newest {
			newest, id = turn.started, turn.id
			mean = turn.mean
			if elapsed := window.last.Sub(window.start).Seconds(); !mean.valid && elapsed > 0 {
				mean = measured(float64(window.count-window.first) / elapsed)
			}
			switch {
			case window.live.valid:
				live = window.live
			case mean.valid:
				live = mean
			case turn.tokens == 0:
				live = measured(0)
			default:
				live = reading{}
			}
			s.output = reading{}
			if turn.tokens > 0 && live.valid && live.value > 0 {
				s.output = live
			}
		}
	}
	s.windows = windows
	// A recent completion already present during work must not reappear as
	// the next idle mean if the new round never reports a completion.
	if snapshot.busy || id != "" {
		if len(snapshot.completed) > 0 {
			t := snapshot.completed[0]
			s.recentID, s.recentTime = t.ID, t.Time
		}
		s.ignoreRecent = s.recentID != "" || s.recentTime != 0
	}
	// An empty recent list on a successful idle poll can just mean the
	// completed request aged out. Never carry it into another task or run.
	if id != "" {
		s.retainedID, s.retainedMean = id, mean
		return
	}
	if snapshot.busy {
		s.retainedID, s.retainedMean = "", reading{}
		return "", measured(0), reading{}
	}
	if len(snapshot.completed) > 0 {
		t := snapshot.completed[0]
		if s.ignoreRecent && t.ID == s.recentID && t.Time == s.recentTime &&
			(t.ID == "" || t.ID != s.retainedID) {
			return s.retainedID, reading{}, s.retainedMean
		}
		if final := t.mean(); final.valid || t.ID != s.retainedID {
			s.retainedID, s.retainedMean = t.ID, final
		}
		s.recentID, s.recentTime, s.ignoreRecent = t.ID, t.Time, false
	}
	return s.retainedID, reading{}, s.retainedMean
}
