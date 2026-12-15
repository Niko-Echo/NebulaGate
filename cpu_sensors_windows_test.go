package main

import (
	"strings"
	"testing"
)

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
