package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Read only an already-running LibreHardwareMonitor web server on loopback.
// The launcher neither starts the provider nor accesses hardware directly.
const cpuSensorURL = "http://127.0.0.1:8085/data.json"

var cpuSensorClient = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true}, // No proxy or persistent connection.
	Timeout:       300 * time.Millisecond,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func sampleCPUSensors() (temperature, power reading) {
	resp, err := cpuSensorClient.Get(cpuSensorURL)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	return readCPUSensors(resp.Body)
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
			if value := lhmReading(node.RawValue, "W"); value.valid {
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
