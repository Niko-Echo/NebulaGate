package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Read only an already-running LibreHardwareMonitor web server on loopback.
// The launcher neither starts the provider nor accesses hardware directly.
const (
	cpuSensorURL     = "http://127.0.0.1:8085/data.json"
	cpuSensorBackoff = 15 * time.Second
)

var (
	cpuSensorRetryUnix atomic.Int64
	cpuSensorClient    = &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 32 << 10}, // No proxy or persistent connection.
		Timeout:       250 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

func sampleCPUSensors() (temperature, power reading) {
	now := time.Now()
	if left := cpuSensorRetryUnix.Load() - now.UnixNano(); left > 0 && left <= int64(cpuSensorBackoff) {
		return
	}
	resp, err := cpuSensorClient.Get(cpuSensorURL)
	if err != nil {
		cpuSensorRetryUnix.Store(now.Add(cpuSensorBackoff).UnixNano())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cpuSensorRetryUnix.Store(now.Add(cpuSensorBackoff).UnixNano())
		return
	}
	temperature, power = readCPUSensors(resp.Body)
	if !temperature.valid && !power.valid {
		cpuSensorRetryUnix.Store(now.Add(cpuSensorBackoff).UnixNano())
	} else {
		cpuSensorRetryUnix.Store(0)
	}
	return
}

// Fallback to Windows built-in EMI PDH counters when available (e.g. Intel
// RAPL_Package0_PKG in milliwatts). Never estimate or fake unavailable power.
type energyMeter struct {
	mu             sync.Mutex
	query, counter uintptr
	at, retry      time.Time
	closed         bool
}

type cpuSnapshot struct {
	at          time.Time
	temp, power reading
	source      string
	generation  uint64
}

// The UI only requests work and consumes snapshots. A slow local web server
// must not delay token speed, game detection, or the next host sample.
type cpuSampler struct {
	meter      energyMeter
	busy       atomic.Bool
	last       atomic.Pointer[cpuSnapshot]
	next       time.Time // UI thread only
	generation atomic.Uint64
}

func (s *cpuSampler) invalidate() {
	s.generation.Add(1)
	s.last.Store(nil)
	s.next = time.Time{}
	cpuSensorRetryUnix.Store(0)
}

func (s *cpuSampler) request(now time.Time, visible bool) {
	now = now.Round(0)
	if !visible {
		if !s.next.IsZero() {
			s.invalidate()
		}
		return
	}
	if !s.next.IsZero() {
		left := s.next.Sub(now)
		if left > 100*time.Millisecond && left <= resourceInterval {
			return
		}
		if left > resourceInterval || left < resourceInterval-monitorGap {
			s.invalidate()
		}
	}
	if !s.busy.CompareAndSwap(false, true) {
		return
	}
	gen := s.generation.Load()
	reset := s.next.IsZero()
	s.next = now.Add(resourceInterval)
	go func() {
		defer s.busy.Store(false)
		if reset {
			s.meter.mu.Lock()
			s.meter.release()
			s.meter.retry = time.Time{}
			s.meter.mu.Unlock()
		}
		snap := s.collect(now)
		snap.generation = gen
		if gen == s.generation.Load() {
			s.last.Store(&snap)
		}
	}()
}

func (s *cpuSampler) collect(now time.Time) cpuSnapshot {
	temp, power := sharedCPU(now)
	source := ""
	if temp.valid || power.valid {
		source = "HWiNFO"
	}
	if !temp.valid || !power.valid {
		t, p := sampleCPUSensors()
		if (!temp.valid && t.valid) || (!power.valid && p.valid) {
			if source != "" {
				source += " + "
			}
			source += "LHM"
		}
		if !temp.valid {
			temp = t
		}
		if !power.valid {
			power = p
		}
	}
	if !power.valid {
		power = s.meter.power(now)
		if power.valid {
			if source != "" {
				source += " + "
			}
			source += "EMI"
		}
	}
	return cpuSnapshot{at: now, temp: temp, power: power, source: source}
}

func (s *cpuSampler) apply(sample *resourceSample, now time.Time) {
	sample.cpuTemperature, sample.cpuPower, sample.cpuSource = reading{}, reading{}, ""
	if v := s.last.Load(); v != nil && v.generation == s.generation.Load() {
		if age := now.Round(0).Sub(v.at); age >= 0 && age <= 2*resourceInterval {
			sample.cpuTemperature, sample.cpuPower, sample.cpuSource = v.temp, v.power, v.source
		}
	}
}

func cpuText(s resourceSample, compact bool) string {
	part := func(v reading, unit string) string {
		if !v.valid {
			return "--"
		}
		if compact {
			return stripNumber(v, unit != "W") + unit
		}
		return decimal(v, unit)
	}
	return part(s.cpu, "%") + "(" + part(s.cpuTemperature, "°C") + ") " + part(s.cpuPower, "W")
}

func (m *energyMeter) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	m.release()
}

func (m *energyMeter) release() {
	if m.query != 0 {
		pdh.NewProc("PdhCloseQuery").Call(m.query)
	}
	m.query, m.counter, m.at = 0, 0, time.Time{}
}

func (m *energyMeter) backoff(now time.Time) reading {
	m.release()
	m.retry = now.Add(time.Minute)
	return reading{}
}

func cpuPackageEnergyPower(name string, milliwatts float64) reading {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "rapl_package0_pkg", "rapl_package_0_pkg", "amd_rapl_package0_pkg", "cpu_package_0", "cpu_package0", "cpu package 0":
	default:
		return reading{}
	}
	r := measured(milliwatts / 1000)
	if !r.valid || r.value > 2000 {
		return reading{}
	}
	return r
}

func (m *energyMeter) power(now time.Time) reading {
	m.mu.Lock()
	defer m.mu.Unlock()
	now = now.Round(0)
	if m.closed || now.Before(m.retry) && m.retry.Sub(now) <= time.Minute {
		return reading{}
	}
	if m.query == 0 {
		if rc, _, _ := pdh.NewProc("PdhOpenQueryW").Call(0, 0, pointer(&m.query)); rc != 0 {
			return m.backoff(now)
		}
		if rc, _, _ := pdh.NewProc("PdhAddEnglishCounterW").Call(m.query, str(`\Energy Meter(*)\Power`), 0, pointer(&m.counter)); rc != 0 || m.counter == 0 {
			return m.backoff(now)
		}
	}
	if rc, _, _ := pdh.NewProc("PdhCollectQueryData").Call(m.query); rc != 0 {
		return m.backoff(now)
	}
	prev := m.at
	m.at = now
	if prev.IsZero() || now.Sub(prev) <= 0 || now.Sub(prev) > monitorGap {
		return reading{}
	}
	var out reading
	counterArray(m.counter, func(name string, v float64) {
		if p := cpuPackageEnergyPower(name, v); p.valid {
			out = p
		}
	})
	if !out.valid {
		return m.backoff(now)
	}
	return out
}

// LibreHardwareMonitor's HttpServer.cs emits RawValue in Celsius and watts
// regardless of display units. Releases 0.9.5–0.9.6 format it as text.
type lhmSensorNode struct {
	Text, SensorID string
	RawValue       json.RawMessage
	Children       []lhmSensorNode
}

func lhmReading(raw json.RawMessage, unit string) reading {
	var value *float64
	if err := json.Unmarshal(raw, &value); err == nil && value != nil {
		return measured(*value)
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return reading{}
	}
	number, ok := strings.CutSuffix(text, " "+unit)
	if !ok {
		return reading{}
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(number), ",", "."), 64)
	if err != nil {
		return reading{}
	}
	return measured(v)
}

func readCPUSensors(r io.Reader) (temperature, power reading) {
	const maxBytes = 1 << 20
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	var root lhmSensorNode
	if err != nil || len(data) > maxBytes || json.Unmarshal(data, &root) != nil {
		return
	}
	// Report the primary CPU package. Ignore cores, other sockets, motherboard
	// zones and component power. On Ryzen use the die reading, not offset Tctl.
	var visit func(lhmSensorNode)
	visit = func(node lhmSensorNode) {
		switch {
		case strings.HasPrefix(node.SensorID, "/intelcpu/0/temperature/") && node.Text == "CPU Package",
			strings.HasPrefix(node.SensorID, "/amdcpu/0/temperature/") && (node.Text == "Core (Tdie)" || node.Text == "Core (Tctl/Tdie)" || node.Text == "CPU (Tctl/Tdie)"):
			if value := lhmReading(node.RawValue, "°C"); value.valid && value.value <= 150 {
				temperature = value
			}
		case strings.HasPrefix(node.SensorID, "/intelcpu/0/power/") && node.Text == "CPU Package",
			strings.HasPrefix(node.SensorID, "/amdcpu/0/power/") && (node.Text == "Package" || node.Text == "CPU Package"):
			if value := lhmReading(node.RawValue, "W"); value.valid && value.value <= 2000 {
				power = value
			}
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)
	return
}
