package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// HWiNFO Sensors Shared Memory v2, packed little-endian ABI. Open an
// existing mapping only; never create a section, start a provider or keep
// it alive between samples. The publisher can disappear at any time.
const hwHeader = 44

var openSensorMapping = kernel.NewProc("OpenFileMappingW")

func sharedCPU(now time.Time) (reading, reading) {
	h, _, _ := openSensorMapping.Call(windows.FILE_MAP_READ, 0, str(`Global\HWiNFO_SENS_SM2`))
	if h == 0 {
		return reading{}, reading{}
	}
	defer windows.CloseHandle(windows.Handle(h))
	// Copy a bounded snapshot from our own read-only view before decoding.
	copyView := func(dst []byte) bool {
		n := uintptr(len(dst))
		addr, err := windows.MapViewOfFile(windows.Handle(h), windows.FILE_MAP_READ, 0, 0, n)
		if err != nil {
			return false
		}
		defer windows.UnmapViewOfFile(addr)
		var copied uintptr
		return windows.ReadProcessMemory(windows.CurrentProcess(), addr, &dst[0], n, &copied) == nil && copied == n
	}
	var hdr [hwHeader]byte
	if copyView(hdr[:]) {
		if size := sensorSize(hdr[:], now); size != 0 {
			data := make([]byte, size)
			var after [hwHeader]byte
			if copyView(data) && bytes.Equal(data[:hwHeader], hdr[:]) && copyView(after[:]) && after == hdr {
				return decodeSharedCPU(data, now)
			}
		}
	}
	return reading{}, reading{}
}

func sensorSize(b []byte, now time.Time) int {
	u := binary.LittleEndian
	if len(b) < hwHeader || u.Uint32(b) != 0x53695748 || u.Uint32(b[4:]) != 2 {
		return 0
	}
	stamp := int64(u.Uint64(b[12:]))
	if stamp < now.Unix()-6 || stamp > now.Unix()+1 {
		return 0
	}
	end := uint64(hwHeader)
	for _, pos := range []int{20, 32} {
		offset, stride, count := uint64(u.Uint32(b[pos:])), uint64(u.Uint32(b[pos+4:])), uint64(u.Uint32(b[pos+8:]))
		if offset < end || stride < 136 || (pos == 32 && stride < 292) || stride > 4096 || count == 0 || count > 8192 {
			return 0
		}
		end = offset + stride*count
		if end > 4<<20 {
			return 0
		}
	}
	return int(end)
}

func decodeSharedCPU(b []byte, now time.Time) (temp, power reading) {
	if n := sensorSize(b, now); n == 0 || n != len(b) {
		return
	}
	u := binary.LittleEndian
	field := func(b []byte) string { v, _, _ := bytes.Cut(b, []byte{0}); return string(v) }
	section := func(pos int, i uint32) []byte {
		start := u.Uint32(b[pos:]) + i*u.Uint32(b[pos+4:])
		return b[start : start+u.Uint32(b[pos+4:])]
	}
	for i := uint32(0); i < u.Uint32(b[40:]); i++ {
		r := section(32, i)
		idx := u.Uint32(r[4:])
		if idx >= u.Uint32(b[28:]) {
			continue
		}
		kind := u.Uint32(r)
		if kind != 1 && kind != 5 {
			continue
		}
		// Original names only. A user-renamed motherboard/GPU sensor or
		// another socket must never masquerade as the processor package.
		group := field(section(20, idx)[8:136])
		amd := strings.HasPrefix(group, "CPU [#0]: AMD ")
		intel := strings.HasPrefix(group, "CPU [#0]: Intel")
		if !amd && !intel {
			continue
		}
		name, unit := field(r[12:140]), field(r[268:284])
		value := measured(math.Float64frombits(u.Uint64(r[284:])))
		if !value.valid {
			continue
		}
		switch {
		case kind == 1 && (unit == "°C" || unit == "\xb0C") && value.value <= 150 &&
			((amd && (name == "CPU (Tctl/Tdie)" || name == "CPU (Tdie)")) || (intel && name == "CPU Package")):
			temp = value
		case kind == 5 && unit == "W" && value.value <= 2000 &&
			(name == "CPU Package Power" || (amd && name == "CPU Package Power (SMU)")):
			power = value
		}
	}
	return
}
