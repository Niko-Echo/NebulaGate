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
		Transport:     &http.Transport{DisableKeepAlives: true}, // No proxy or persistent connection.
		Timeout:       250 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

func sampleCPUSensors() (temperature, power reading) {
	now := time.Now()
	if now.UnixNano() < cpuSensorRetryUnix.Load() {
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
	if !strings.EqualFold(strings.TrimSpace(name), "RAPL_Package0_PKG") {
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
			strings.HasPrefix(node.SensorID, "/amdcpu/0/temperature/") && (node.Text == "Core (Tdie)" || node.Text == "Core (Tctl/Tdie)"):
			if value := lhmReading(node.RawValue, "°C"); value.valid {
				temperature = value
			}
		case strings.HasPrefix(node.SensorID, "/intelcpu/0/power/") && node.Text == "CPU Package",
			strings.HasPrefix(node.SensorID, "/amdcpu/0/power/") && node.Text == "Package":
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
