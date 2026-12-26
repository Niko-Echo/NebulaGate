package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const resourceInterval = 2 * time.Second

// A missing reading has no numeric value, even if the device is idle.
type reading struct {
	value float64
	valid bool
}

func measured(value float64) reading {
	return reading{value, value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)}
}

type resourceSample struct {
	tokenAt                                      time.Time
	output                                       reading
	gpuName, weight                              string
	temperature, power, clock, fan               reading
	cpuTemperature, cpuPower                     reading
	cpuSource                                    string
	cpu, ram, gpu, vram, read, write, live, mean reading
	diskIO                                       diskMetrics
	ramTotal, vramTotal                          uint64
	vramFree                                     uint64
	gpuState, diskState, volume, diskKey, round  string
}

type resourceSampler struct {
	sensors  cpuSampler
	hostTime time.Time
	host     cpuTicks
	disk     diskSample
	diskKey  string
	tokens   tokenSampler
}

func (s *resourceSampler) sample(b backend, selected model) resourceSample {
	return s.sampleParts(b, selected, true, true)
}

func (s *resourceSampler) sampleParts(b backend, selected model, host, tokens bool) resourceSample {
	var result resourceSample
	if host {
		result = s.hostSample(time.Now())
		nvidia().sample(&result)
	}
	run, state := b.resourceRun()
	var engineModel string
	if tokens {
		engineModel, result.round, result.live, result.mean = s.tokens.sample(b, run, state)
		result.tokenAt, result.output = s.tokens.at, s.tokens.output
	} else if run == s.tokens.run && state.Phase == "ready" {
		engineModel = s.tokens.model
	}
	if !host {
		return result
	}
	path, binding := resourceWeight(run, selected, engineModel)
	if path != "" {
		result.weight = filepath.Base(path)
	}
	result.diskKey = binding
	result.diskState = "未选"
	if binding == "" {
		s.disk, s.diskKey = diskSample{}, ""
		return result
	}
	volume, label := weightVolume(path)
	result.volume = label
	result.diskState = "卷不可用"
	if volume != "" {
		current := volumeSample(volume)
		result.diskState = "计数不可用"
		if !current.at.IsZero() {
			result.diskState = ""
			if s.diskKey == binding+"\x00"+volume {
				result.read, result.write, result.diskIO = diskInterval(s.disk, current)
			}
		}
		s.disk, s.diskKey = current, binding+"\x00"+volume
		result.diskKey = s.diskKey
	} else {
		s.disk, s.diskKey = diskSample{}, ""
	}
	return result
}

type cpuTicks struct{ idle, kernel, user uint64 }

func cpuRate(old, current cpuTicks) reading {
	if current.idle < old.idle || current.kernel < old.kernel || current.user < old.user {
		return reading{}
	}
	idle, kernel, user := current.idle-old.idle, current.kernel-old.kernel, current.user-old.user
	if idle > kernel || kernel+user == 0 {
		return reading{}
	}
	return measured(100 * float64(kernel+user-idle) / float64(kernel+user))
}

func physicalMemory() (total, available uint64) {
	var memory struct {
		length, load                               uint32
		total, available, pageTotal, pageAvailable uint64
		virtualTotal, virtualAvailable, reserved   uint64
	}
	memory.length = uint32(unsafe.Sizeof(memory))
	if ok, _, _ := kernel.NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&memory))); ok != 0 &&
		memory.total > 0 && memory.available <= memory.total {
		return memory.total, memory.available
	}
	return 0, 0
}

func (s *resourceSampler) hostSample(now time.Time) resourceSample {
	var result resourceSample
	if total, available := physicalMemory(); total != 0 {
		result.ram, result.ramTotal = measured(float64(total-available)), total
	}
	var current cpuTicks // FILETIME is two consecutive DWORDs, little-endian.
	if ok, _, _ := kernel.NewProc("GetSystemTimes").Call(uintptr(unsafe.Pointer(&current.idle)),
		uintptr(unsafe.Pointer(&current.kernel)), uintptr(unsafe.Pointer(&current.user))); ok != 0 {
		if elapsed := now.Round(0).Sub(s.hostTime); !s.hostTime.IsZero() && elapsed > 0 && elapsed <= monitorGap {
			result.cpu = cpuRate(s.host, current)
		}
		s.hostTime, s.host = now, current
	} else {
		s.hostTime = time.Time{}
	}
	return result
}

type runResourceState struct {
	Phase, Backend string
	Port           int
}

func (b backend) resourceRun() (string, runResourceState) {
	run, err := b.activeRun()
	var state runResourceState
	if err != nil || run == "" || !supervisorLive(run) {
		return "", state
	}
	_ = readJSON(filepath.Join(run, "status.json"), &state)
	if state.Phase == "stopped" || state.Phase == "failed" {
		return "", state
	}
	if _, err := os.Stat(filepath.Join(run, "stop")); !os.IsNotExist(err) {
		state.Phase = "stopping"
	}
	return run, state
}

func weightPath(base, value string) string {
	if value == "" || strings.ContainsRune(value, 0) {
		return ""
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	if filepath.VolumeName(value) != "" || strings.ContainsAny(value[:1], `\/`) {
		return ""
	}
	return filepath.Join(base, value)
}

func resourceWeight(run string, selected model, engineModel string) (path, binding string) {
	if run != "" {
		source := filepath.Join(run, "config.json")
		if _, err := os.Stat(source); os.IsNotExist(err) {
			source = filepath.Join(run, "preset.json")
			var preset struct{ Backend, Source string }
			if readJSON(source, &preset) == nil && preset.Backend == "basalt" && filepath.IsAbs(preset.Source) {
				source = preset.Source
			}
		}
		path = configWeight(source, engineModel, true)
		return path, run + "\x00" + path
	}
	if selected.Source != "" {
		path = configWeight(selected.Source, "", false)
		return path, selected.Source + "\x00" + path
	}
	return "", ""
}

func configWeight(source, engineModel string, running bool) string {
	var config struct {
		Cwd    string
		Args   []string
		Models []struct{ Model, Alias string }
	}
	if readJSON(source, &config) != nil {
		return ""
	}
	base := filepath.Dir(source)
	if len(config.Models) != 0 {
		for _, entry := range config.Models {
			name := entry.Alias
			if name == "" {
				name = filepath.Base(entry.Model)
			}
			if !running || len(config.Models) == 1 || engineModel == name {
				path := entry.Model
				if strings.HasPrefix(path, `~/`) || strings.HasPrefix(path, `~\`) {
					if home, err := os.UserHomeDir(); err == nil {
						path = filepath.Join(home, path[2:])
					}
				}
				return weightPath(base, path)
			}
		}
		return ""
	}
	if config.Cwd != "" {
		base = weightPath(base, config.Cwd)
		if base == "" {
			return ""
		}
	}
	for i, arg := range config.Args {
		flag, value, joined := strings.Cut(arg, "=")
		switch flag {
		case "--pack", "--native", "--native-dense-gguf", "--ple-gguf", "--model":
			if !joined && i+1 < len(config.Args) {
				value = config.Args[i+1]
			}
			if !strings.HasPrefix(value, "--") {
				return weightPath(base, value)
			}
		}
	}
	return ""
}

func weightVolume(path string) (device, label string) {
	if path == "" {
		return "", ""
	}
	// Resolve symlinks/junctions before looking up the local volume, including
	// volumes mounted in directories. Never substitute the config/system drive.
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", ""
	}
	var mount [32768]uint16
	if ok, _, _ := kernel.NewProc("GetVolumePathNameW").Call(str(path),
		uintptr(unsafe.Pointer(&mount[0])), uintptr(len(mount))); ok == 0 {
		return "", ""
	}
	var guid [64]uint16
	if ok, _, _ := kernel.NewProc("GetVolumeNameForVolumeMountPointW").Call(
		uintptr(unsafe.Pointer(&mount[0])), uintptr(unsafe.Pointer(&guid[0])), uintptr(len(guid))); ok == 0 {
		return "", ""
	}
	device = strings.TrimSuffix(syscall.UTF16ToString(guid[:]), `\`)
	label = strings.TrimSuffix(syscall.UTF16ToString(mount[:]), `\`)
	if len(label) != 2 || label[1] != ':' {
		label = "挂载卷"
	}
	return device, label
}

type diskSample struct {
	at                                time.Time
	read, write                       int64
	readTime, writeTime               int64
	readCount, writeCount, queueDepth uint32
	device                            uint32
	manager                           [8]uint16
}

func volumeSample(volume string) diskSample {
	handle, err := syscall.CreateFile(utf16(volume), 0, 3, nil, 3, 0, 0)
	if err != nil {
		return diskSample{}
	}
	defer syscall.CloseHandle(handle)
	var data struct {
		read, write, readTime, writeTime, idleTime int64
		readCount, writeCount, queueDepth, split   uint32
		queryTime                                  int64
		device                                     uint32
		manager                                    [8]uint16
	}
	var size uint32
	if err := syscall.DeviceIoControl(handle, 0x70020, nil, 0, (*byte)(unsafe.Pointer(&data)),
		uint32(unsafe.Sizeof(data)), &size, nil); err != nil ||
		uintptr(size) < unsafe.Offsetof(data.manager)+unsafe.Sizeof(data.manager) {
		return diskSample{}
	}
	return diskSample{
		at: time.Now(), read: data.read, write: data.write, device: data.device, manager: data.manager,
		readTime: data.readTime, writeTime: data.writeTime, readCount: data.readCount,
		writeCount: data.writeCount, queueDepth: data.queueDepth,
	}
}

func diskRates(old, current diskSample) (read, write reading) {
	read, write, _ = diskInterval(old, current)
	return
}

func diskInterval(old, current diskSample) (read, write reading, io diskMetrics) {
	elapsed := current.at.Round(0).Sub(old.at)
	if old.at.IsZero() || current.at.IsZero() || elapsed <= 0 || elapsed > monitorGap ||
		old.device != current.device || old.manager != current.manager {
		return
	}
	scale := elapsed.Seconds() * 1e6
	direction := func(bytes0, bytes1, t0, t1 int64, n0, n1 uint32) (rate, ms reading) {
		// DISK_PERFORMANCE: cumulative bytes and 100 ns ticks. Do not
		// interpret counter wrap/reset as a very large interval.
		if bytes0 < 0 || bytes1 < bytes0 || t0 < 0 || t1 < t0 || n1 < n0 {
			return
		}
		rate = measured(float64(bytes1-bytes0) / scale)
		// A device may expose counts but leave the timer frozen.
		if n1 > n0 && t1 > t0 {
			ms = measured(float64(t1-t0) / 10000 / float64(n1-n0))
		}
		return
	}
	read, io.readMS = direction(old.read, current.read, old.readTime, current.readTime, old.readCount, current.readCount)
	write, io.writeMS = direction(old.write, current.write, old.writeTime, current.writeTime, old.writeCount, current.writeCount)
	// QueueDepth is a gauge for the whole volume, not a cumulative count.
	if read.valid && write.valid {
		io.queue = measured(float64(current.queueDepth))
	}
	return
}
