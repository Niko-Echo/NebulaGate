package main

import (
	"encoding/binary"
	"math"
	"os"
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
		{"AMD_RAPL_Package0_PKG", 42800, measured(42.8)},
		{"CPU Package 0", 41000, measured(41)},
		{"CPU Package 0 Core", 41000, reading{}},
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

func TestSharedCPU(t *testing.T) {
	now := time.Now()
	u := binary.LittleEndian
	b := make([]byte, 44+264+2*316)
	for off, v := range map[int]uint32{0: 0x53695748, 4: 2, 20: 44, 24: 264, 28: 1, 32: 308, 36: 316, 40: 2} {
		u.PutUint32(b[off:], v)
	}
	u.PutUint64(b[12:], uint64(now.Unix()))
	set := func(pos int, name string) { clear(b[pos : pos+128]); copy(b[pos:], name) }
	set(52, "CPU [#0]: AMD Ryzen 5 7500F: Enhanced")
	set(320, "CPU (Tctl/Tdie)")
	set(636, "CPU Package Power (SMU)")
	u.PutUint32(b[308:], 1)
	u.PutUint32(b[624:], 5)
	copy(b[576:], "\xb0C")
	copy(b[892:], "W")
	u.PutUint64(b[592:], math.Float64bits(51.5))
	check := func(temp, power reading) {
		t.Helper()
		a, p := decodeSharedCPU(b, now)
		if a != temp || p != power {
			t.Fatal(a, p)
		}
	}
	check(measured(51.5), measured(0))
	set(52, "CPU [#1]: AMD Ryzen")
	check(reading{}, reading{})
	set(52, "Motherboard")
	set(180, "CPU [#0]: Intel")
	check(reading{}, reading{})
	set(52, "CPU [#0]: Intel Core")
	set(320, "CPU Package")
	set(636, "CPU Package Power")
	check(measured(51.5), measured(0))
	u.PutUint64(b[592:], math.Float64bits(math.NaN()))
	set(636, "System Power")
	check(reading{}, reading{})
	for _, off := range []int{0, 4, 20, 24, 28, 32, 36, 40} {
		old := u.Uint32(b[off:])
		u.PutUint32(b[off:], 0xffffffff)
		if sensorSize(b, now) != 0 {
			t.Fatal("unsafe layout", off)
		}
		u.PutUint32(b[off:], old)
	}
	if sensorSize(b, now.Add(8*time.Second)) != 0 || sensorSize(b[:40], now) != 0 {
		t.Fatal("stale or short")
	}
}

func TestCPUSnapshotDemand(t *testing.T) {
	now := time.Now()
	var s cpuSampler
	s.request(now, false)
	if s.busy.Load() || !s.next.IsZero() {
		t.Fatal("hidden sampling")
	}
	v := cpuSnapshot{at: now, temp: measured(48), power: measured(0)}
	s.last.Store(&v)
	r := resourceSample{cpu: measured(0)}
	s.apply(&r, now)
	if cpuText(r, false) != "0.0%(48.0°C) 0.0W" {
		t.Fatal(cpuText(r, false))
	}
	m := monitorState{sample: r}
	cfg := defaultMonitor()
	cfg.Detail = 3
	if got := m.cells(cfg, reading{}, now)[6].number; got != "0%(48°C) 0W" {
		t.Fatal(got)
	}
	s.apply(&r, now.Add(monitorGap))
	if cpuText(r, false) != "0.0%(--) --" {
		t.Fatal("stale")
	}
	s.invalidate()
	s.last.Store(&v)
	s.apply(&r, now)
	if r.cpuPower.valid {
		t.Fatal("late pre-sleep result")
	}
}

func TestLocalCPUReadOnly(t *testing.T) {
	if os.Getenv("NEBULAGATE_SENSOR_PROBE") != "1" {
		t.Skip("explicit hardware probe only")
	}
	if f := os.Getenv("NEBULAGATE_SM2_FIXTURE"); f != "" {
		data, e := os.ReadFile(f)
		if e != nil || len(data) < hwHeader {
			t.Fatal("SM2 fixture", e)
		}
		at := time.Unix(int64(binary.LittleEndian.Uint64(data[12:])), 0)
		temp, power := decodeSharedCPU(data, at)
		if !temp.valid || !power.valid {
			t.Fatal("no recorded CPU data")
		}
		t.Logf("offline recorded fixture, not this computer: %+v %+v", temp, power)
	}
	var s cpuSampler
	defer s.meter.close()
	for i := 0; i < 3; i++ {
		if i > 0 {
			time.Sleep(resourceInterval)
		}
		now := time.Now()
		v := s.collect(now)
		t.Logf("sensor sample %d: %v temp=%+v power=%+v source=%q", i, time.Since(now), v.temp, v.power, v.source)
	}
	start := time.Now()
	for range 1000 {
		s.collect(time.Now())
	}
	t.Logf("1000 absent-provider samples (backoff): %v", time.Since(start))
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
