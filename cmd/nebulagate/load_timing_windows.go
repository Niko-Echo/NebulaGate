package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Times are milliseconds. Zero cleanup means it was skipped. Only the launch
// owner commits samples; UI, mobile and gateway readers never train the model.
type loadTimes [4]int64
type loadGroup struct {
	Key   string
	Times []loadTimes
}

const timingFile = "load-timing-v1.json"

var timingMu sync.Mutex

func timingKey(dir string, clean bool) string {
	// launch.json precedes dynamic port, log, cwd and per-run credential setup.
	var launch struct {
		Preset struct {
			Native struct {
				Name, Source, Engine, Version, Executable string
				Advanced                                  settings
			} `json:"_native_launch"`
			Args        []string
			GPU, Vision any
			Models      any `json:"_native_basalt_config"`
		}
	}
	path := filepath.Join(dir, "launch.json")
	if f, e := os.Stat(path); e != nil || f.Size() > 1<<20 || readJSON(path, &launch) != nil {
		return ""
	}
	n := launch.Preset.Native
	if n.Name == "" || n.Engine == "" || n.Version == "" {
		return ""
	}
	raw, err := json.Marshal([]any{launch.Preset, clean})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s loadTimes) valid() bool {
	var total int64
	for i, v := range s {
		if v < 0 || v > 210000 || (i != 1 && v == 0) {
			return false
		}
		total += v
	}
	return total >= 250 && total <= 210000
}

func timingGroups(path string) []loadGroup {
	var groups []loadGroup
	if f, e := os.Stat(path); e != nil || f.Size() > 64<<10 || readJSON(path, &groups) != nil || len(groups) > 32 {
		return nil
	}
	for _, g := range groups {
		if _, e := hex.DecodeString(g.Key); e != nil || len(g.Key) != 64 || len(g.Times) > 10 {
			return nil
		}
		for _, s := range g.Times {
			if !s.valid() {
				return nil
			}
		}
	}
	return groups
}

func outlier(samples []loadTimes, s loadTimes) bool {
	if len(samples) < 3 {
		return false
	}
	for i, v := range s {
		values := make([]int64, len(samples))
		for j, row := range samples {
			values[j] = row[i]
		}
		slices.Sort(values)
		m := values[len(values)/2]
		if v > max(5000, 4*m) || m > max(5000, 4*v) {
			return true
		}
	}
	return false
}

func estimates(samples []loadTimes) loadTimes {
	result := loadTimes{4000, 8000, 60000, 5000}
	if len(samples) == 0 {
		return result
	}
	var sum loadTimes
	var weight int64
	for j, s := range samples {
		w := int64(j + 1)
		weight += w
		for i, v := range s {
			sum[i] += v * w
		}
	}
	for i, v := range sum {
		result[i] = max(250, v/weight)
	}
	return result
}

func readEstimate(dir string, clean bool) loadTimes {
	k := timingKey(dir, clean)
	if k != "" {
		timingMu.Lock()
		defer timingMu.Unlock()
		for _, g := range timingGroups(filepath.Join(filepath.Dir(dir), timingFile)) {
			if g.Key == k {
				return estimates(g.Times)
			}
		}
	}
	return estimates(nil)
}

func storeTiming(path, key string, s loadTimes) {
	if key == "" || !s.valid() {
		return
	}
	timingMu.Lock()
	defer timingMu.Unlock()
	groups := timingGroups(path)
	g := loadGroup{Key: key}
	for i, old := range groups {
		if old.Key == key {
			g = old
			groups = slices.Delete(groups, i, i+1)
			break
		}
	}
	if outlier(g.Times, s) {
		return
	}
	g.Times = append(g.Times, s)
	g.Times = g.Times[max(0, len(g.Times)-10):]
	groups = append(groups, g)
	data, _ := json.Marshal(groups[max(0, len(groups)-32):])
	_ = atomicWrite(path, data)
}

func markerTime(dir, name string) time.Time {
	if f, e := os.Stat(filepath.Join(dir, name)); e == nil && f.Mode().IsRegular() {
		return f.ModTime()
	}
	return time.Time{}
}

// Reconstruct even sub-poll phases from the supervisor's actual file times.
func (op *modelOperation) learn(dir string, since time.Time, success bool) {
	if !success || op.canceled.Load() || op.next == "" || filepath.Base(dir) != op.next {
		return
	}
	op.learnOnce.Do(func() {
		var status struct{ Phase string }
		if readJSON(filepath.Join(dir, "status.json"), &status) != nil || status.Phase != "ready" || regular(filepath.Join(dir, "stop")) {
			return
		}
		clean := markerTime(dir, "load-clean-start")
		load := markerTime(dir, "config.json")
		verify := markerTime(dir, "load-verify")
		ready := markerTime(dir, "status.json")
		if load.IsZero() || verify.IsZero() || ready.IsZero() || since.IsZero() {
			return
		}
		if !clean.IsZero() {
			var report struct{ Outcome string }
			if readJSON(filepath.Join(dir, "cache-cleanup.json"), &report) != nil || report.Outcome != "completed" {
				return
			}
		}
		bounds := [5]time.Time{since, clean, load, verify, ready}
		if clean.IsZero() {
			bounds[1] = load
		}
		var times loadTimes
		for i := range times {
			if i == 1 && clean.IsZero() {
				continue
			}
			d := bounds[i+1].Sub(bounds[i])
			if d < 0 {
				return
			}
			times[i] = max(1, d.Milliseconds())
		}
		storeTiming(filepath.Join(filepath.Dir(dir), timingFile), timingKey(dir, !clean.IsZero()), times)
	})
}

type loadCurve struct {
	mu             sync.Mutex
	dir            string
	start          time.Time
	phase, percent int
	clean          bool
	expected       loadTimes
}

func (c *loadCurve) view(dir string, since, now time.Time, waiting int) loadIndicator {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !since.Equal(c.start) || dir != c.dir && c.dir != "" {
		c.start, c.dir, c.phase, c.percent, c.clean, c.expected = since, dir, 0, 0, false, loadTimes{}
	}
	c.dir = dir
	phase := 0
	at := since
	label := "启动准备"
	if dir == "" {
		label = "排队"
	} else {
		clean := markerTime(dir, "load-clean-start")
		if clean.IsZero() {
			clean = markerTime(dir, "cache-cleaning")
		}
		if !clean.IsZero() {
			phase, at = 1, clean
		}
		if t := markerTime(dir, "config.json"); !t.IsZero() {
			phase, at = 2, t
		}
		if t := markerTime(dir, "load-verify"); !t.IsZero() {
			phase, at = 3, t
		} else if t := markerTime(dir, "ready.json"); !t.IsZero() {
			phase, at = 3, t
		}
		withCleanup := !clean.IsZero()
		if (c.expected[0] == 0 || c.clean != withCleanup) && regular(filepath.Join(dir, "launch.json")) {
			c.clean = withCleanup
			c.expected = readEstimate(dir, c.clean)
		}
	}
	if phase >= c.phase {
		c.phase = phase
		expected := c.expected
		if expected[0] == 0 {
			expected = estimates(nil)
		}
		bounds := [5]int{0, 5, 15, 90, 100}
		lo, hi := bounds[phase], bounds[phase+1]
		ratio := float64(max(0, now.Sub(at).Milliseconds())) / float64(expected[phase])
		// At the expected duration cover 80% of this band. Smoothly
		// approach its ceiling without predicting the next milestone.
		fraction := .8 * ratio
		if ratio > 1 {
			fraction = 1 - .2/(1+4*(ratio-1))
		}
		c.percent = max(1, c.percent, min(hi-1, lo+int(math.Floor(float64(hi-lo)*fraction))))
	}
	if c.phase > 0 {
		label = [4]string{"", "清理系统 RAM", "加载模型", "验证就绪"}[c.phase]
	}
	if c.phase == 1 && regular(filepath.Join(dir, "cache-cleanup.json")) {
		label = "清理已回报"
	}
	return loadIndicator{label, c.percent, max(0, int(now.Sub(since).Seconds())), waiting}
}
