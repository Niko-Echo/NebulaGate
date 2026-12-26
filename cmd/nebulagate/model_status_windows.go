package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Mirror launcher.desktop_status without extracting the bridge or launching
// an interpreter on every timer tick. Never use the system proxy or follow
// redirects with the model's bearer. One connection per check, as in the CLI.
var modelProbeClient = &http.Client{
	Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 64 << 10},
	Timeout:   2 * time.Second, CheckRedirect: noRedirect,
}

type probeRow struct {
	ID     string `json:"id"`
	Status struct {
		Value string `json:"value"`
	} `json:"status"`
}

func probeModelList(url, key string, current func() bool) []json.RawMessage {
	for _, auth := range []bool{false, true} {
		if !current() {
			return nil
		}
		req, err := http.NewRequest(http.MethodGet, url+"/models", nil)
		if err != nil {
			return nil
		}
		if auth {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := modelProbeClient.Do(req)
		if err != nil {
			return nil
		}
		if !auth {
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				return nil
			}
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil
		}
		const limit = 1 << 20
		raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		var list struct {
			Data []json.RawMessage `json:"data"`
		}
		if err != nil || len(raw) > limit || json.Unmarshal(raw, &list) != nil {
			return nil
		}
		return list.Data
	}
	return nil
}

func basaltPhase(run string, rows []json.RawMessage) (string, string) {
	var cfg struct {
		Models []struct{ Model, Alias string }
	}
	if len(rows) == 0 || readJSON(filepath.Join(run, "config.json"), &cfg) != nil || len(rows) != len(cfg.Models) {
		return "", ""
	}
	ids := make(map[string]bool, len(rows))
	first := ""
	for i, raw := range rows {
		var row probeRow
		if json.Unmarshal(raw, &row) != nil || strings.TrimSpace(row.ID) == "" || ids[row.ID] {
			return "", ""
		}
		ids[row.ID] = true
		switch row.Status.Value {
		case "loaded", "loading", "unloaded":
		default:
			return "", ""
		}
		if i == 0 {
			first = row.Status.Value
		}
	}
	for _, m := range cfg.Models {
		if m.Alias != "" && !ids[m.Alias] {
			return "", ""
		}
	}
	m := cfg.Models[0]
	name := m.Alias
	if name == "" && m.Model != "" {
		name = strings.TrimSuffix(filepath.Base(m.Model), filepath.Ext(m.Model))
	}
	switch first {
	case "loaded":
		return name, "ready"
	case "loading":
		return name, "loading"
	default:
		return name, "standby"
	}
}

type modelRecord struct {
	serviceStatus
	Backend string
	Port    int
}

func (b backend) liveModelStatus(run string, m serviceStatus, state modelRecord) (serviceStatus, error) {
	current := func() bool {
		r, err := b.activeRun()
		_, stopErr := os.Stat(filepath.Join(run, "stop"))
		return err == nil && r == run && os.IsNotExist(stopErr) && supervisorLive(run)
	}
	m.URL = ""
	if state.Model == "" {
		var launch struct {
			Preset struct {
				Backend   string
				ModelName string `json:"model_name"`
			}
		}
		if err := readJSON(filepath.Join(run, "launch.json"), &launch); err != nil && !os.IsNotExist(err) {
			return serviceStatus{}, err
		}
		if state.Backend == "" {
			state.Backend = launch.Preset.Backend
		}
		if state.Model == "" {
			state.Model = launch.Preset.ModelName
		}
	}
	m.Model = state.Model
	if !current() {
		m.Phase = "stopping"
		return m, nil
	}
	if state.Phase != "ready" {
		m.Phase = "starting"
		return m, nil
	}
	m.Phase = "unhealthy"
	if state.Port < 1 || state.Port > 65535 {
		return m, nil
	}
	dir := b.stateDir()
	switch state.Backend {
	case "basalt":
		dir = run
	case "", "strata":
	default:
		return m, nil
	}
	key, err := readBearer(filepath.Join(dir, "api.key"))
	if err != nil {
		return m, nil
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/v1", state.Port)
	rows := probeModelList(url, key, current)
	if !current() {
		m.Phase = "stopping"
		return m, nil
	}
	if state.Backend == "basalt" {
		if name, phase := basaltPhase(run, rows); name != "" && phase != "" {
			m.Model, m.Phase, m.URL = name, phase, url
		}
	} else if state.Model != "" {
		for _, row := range rows {
			var id struct{ ID string }
			if json.Unmarshal(row, &id) == nil && id.ID == state.Model {
				m.Phase, m.URL = "ready", url
				break
			}
		}
	}
	return m, nil
}
