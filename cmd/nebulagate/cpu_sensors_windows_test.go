package main

import (
	"strings"
	"testing"
	"time"
)

func TestCPUPackageEnergyPower(t *testing.T) {
	for _, tc := range []struct {
		name string
		mw   float64
		want reading
	}{
		{"RAPL_Package0_PKG", 65400, measured(65.4)},
		{" rapl_package0_pkg ", 0, measured(0)},
		{"RAPL_Package0_PP0", 45000, reading{}},
		{"RAPL_Package0_DRAM", 8000, reading{}},
		{"RAPL_Package1_PKG", 55000, reading{}},
		{"_Total", 80000, reading{}},
		{"RAPL_Package0_PKG", -1, reading{}},
		{"RAPL_Package0_PKG", 2500_000, reading{}},
	} {
		if got := cpuPackageEnergyPower(tc.name, tc.mw); got != tc.want {
			t.Fatalf("cpuPackageEnergyPower(%q, %v) = %+v, want %+v", tc.name, tc.mw, got, tc.want)
		}
	}
	now := time.Now()
	m := energyMeter{at: now}
	m.backoff(now)
	if !m.at.IsZero() || !m.retry.Equal(now.Add(time.Minute)) || m.power(now.Add(time.Second)).valid {
		t.Fatal("failed counter did not discard its baseline and back off")
	}
	m.close()
	if m.power(now.Add(time.Hour)).valid || m.query != 0 {
		t.Fatal("late sample reopened the closed query")
	}
}

func TestCPUPackageSensors(t *testing.T) {
	for _, test := range []struct {
		name, nodes string
		temp, power reading
	}{
		{"Ryzen", `[
			{"SensorId":"/amdcpu/0/temperature/2","Text":"Core (Tctl/Tdie)","RawValue":"48,5 °C","Value":"119.3 °F"},
			{"SensorId":"/amdcpu/0/temperature/0","Text":"Core (Tctl)","RawValue":60},
			{"SensorId":"/amdcpu/0/power/0","Text":"Package","RawValue":0},
			{"SensorId":"/amdcpu/0/power/1","Text":"Core #1","RawValue":99}
		]`, measured(48.5), measured(0)},
		{"Intel with unavailable power", `[
			{"SensorId":"/intelcpu/0/temperature/6","Text":"CPU Package","RawValue":56},
			{"SensorId":"/intelcpu/0/power/0","Text":"CPU Package","RawValue":null},
			{"SensorId":"/intelcpu/1/power/0","Text":"CPU Package","RawValue":32}
		]`, measured(56), reading{}},
		{"Ignore zones and unsupported units", `[
			{"SensorId":"/lpc/chip/temperature/0","Text":"CPU Package","RawValue":42},
			{"SensorId":"/amdcpu/0/temperature/1","Text":"Core (Tdie)","RawValue":"120 °F"},
			{"SensorId":"/amdcpu/0/power/0","Text":"Package","RawValue":"120 mW"}
		]`, reading{}, reading{}},
		{"Reject implausible package power", `[
			{"SensorId":"/intelcpu/0/power/0","Text":"CPU Package","RawValue":65535}
		]`, reading{}, reading{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := `{"Children":[{"Children":` + test.nodes + `}]}`
			temp, power := readCPUSensors(strings.NewReader(body))
			if temp != test.temp || power != test.power {
				t.Fatalf("temperature=%+v power=%+v; want %+v, %+v", temp, power, test.temp, test.power)
			}
		})
	}
}
