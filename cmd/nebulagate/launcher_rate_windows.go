package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"
)

type dragRate string

const (
	dragAuto dragRate = "auto"
	drag125  dragRate = "125"
	drag250  dragRate = "250"
	drag500  dragRate = "500"
)

var dragRateItems = []struct {
	id    uintptr
	rate  dragRate
	label string
}{
	{0x7001, dragAuto, "拖动频率：自动（屏幕刷新率）"},
	{0x7002, drag125, "拖动频率：125 Hz（默认）"},
	{0x7003, drag250, "拖动频率：250 Hz"},
	{0x7004, drag500, "拖动频率：500 Hz"},
}

func (r dragRate) valid() bool {
	return r == dragAuto || r == drag125 || r == drag250 || r == drag500
}

func readDragRate(home string) dragRate {
	data, err := os.ReadFile(filepath.Join(home, "drag-rate.txt"))
	if rate := dragRate(strings.TrimSpace(string(data))); err == nil && rate.valid() {
		return rate
	}
	return drag125
}

func (a *application) setDragRate(rate dragRate) error {
	if !rate.valid() {
		return os.ErrInvalid
	}
	if rate == a.dragRate || a.inSizeMove || a.captionDrag.captured || a.closing {
		return nil
	}
	if err := atomicWrite(filepath.Join(a.home, "drag-rate.txt"), []byte(rate+"\n")); err != nil {
		return err
	}
	a.dragRate = rate
	return nil
}

// Resolve once per press. A monitor crossing changes the release work area,
// never the cadence of an in-progress drag.
func (r dragRate) period(press point) time.Duration {
	hz := uint32(125)
	switch r {
	case dragAuto:
		if refresh := captionRefresh(press); refresh > 1 { // 0 and 1 mean hardware default.
			hz = refresh
		}
	case drag250:
		hz = 250
	case drag500:
		hz = 500
	}
	return (time.Second + time.Duration(hz) - 1) / time.Duration(hz)
}

var enumDisplaySettings = user.NewProc("EnumDisplaySettingsW")

var captionRefresh = func(press point) uint32 {
	monitor := captionMonitor(press)
	var info struct { // MONITORINFOEXW
		screenInfo
		device [32]uint16
	}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, _ := getMonitorInfo.Call(monitor, pointer(&info)); ok == 0 || info.device[0] == 0 {
		return 0
	}
	var mode struct { // DEVMODEW: dmSize at byte 68, dmDisplayFrequency at 184.
		_         [68]byte
		size      uint16
		_         [114]byte
		frequency uint32
		_         [32]byte
	}
	mode.size = uint16(unsafe.Sizeof(mode))
	const currentSettings = 0xffffffff
	if ok, _, _ := enumDisplaySettings.Call(pointer(&info.device[0]), currentSettings, pointer(&mode)); ok == 0 {
		return 0
	}
	return mode.frequency
}
