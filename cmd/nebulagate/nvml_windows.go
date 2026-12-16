package main

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

var nvidia = sync.OnceValue(loadNVML)

type nvml struct {
	count, handle, utilization, memory   uintptr
	name, temperature, power, clock, fan uintptr
}

func loadNVML() nvml {
	paths := []string{"nvml.dll"}
	if root := os.Getenv("ProgramFiles"); filepath.IsAbs(root) {
		paths = append(paths, filepath.Join(root, "NVIDIA Corporation", "NVSMI", "nvml.dll"))
	}
	for _, path := range paths {
		// LOAD_LIBRARY_SEARCH_SYSTEM32: never search the app directory, cwd or PATH.
		dll, _, _ := kernel.NewProc("LoadLibraryExW").Call(str(path), 0, 0x800)
		if dll == 0 {
			continue
		}
		count, _ := syscall.GetProcAddress(syscall.Handle(dll), "nvmlDeviceGetCount_v2")
		handle, _ := syscall.GetProcAddress(syscall.Handle(dll), "nvmlDeviceGetHandleByIndex_v2")
		utilization, _ := syscall.GetProcAddress(syscall.Handle(dll), "nvmlDeviceGetUtilizationRates")
		memory, _ := syscall.GetProcAddress(syscall.Handle(dll), "nvmlDeviceGetMemoryInfo")
		init, _ := syscall.GetProcAddress(syscall.Handle(dll), "nvmlInit_v2")
		if count != 0 && handle != 0 && (utilization != 0 || memory != 0) && init != 0 {
			if code, _, _ := syscall.SyscallN(init); uint32(code) == 0 {
				// Keep the initialized driver for the life of the GUI process.
				proc := func(s string) uintptr {
					p, _ := syscall.GetProcAddress(syscall.Handle(dll), "nvmlDeviceGet"+s)
					return p
				}
				return nvml{count, handle, utilization, memory, proc("Name"), proc("Temperature"), proc("PowerUsage"), proc("ClockInfo"), proc("FanSpeed")}
			}
		}
		syscall.FreeLibrary(syscall.Handle(dll))
	}
	return nvml{}
}

func (n nvml) sample(result *resourceSample) {
	result.gpuState = "NVML失败"
	if n.count == 0 {
		return
	}
	var count uint32
	if code, _, _ := syscall.SyscallN(n.count, uintptr(unsafe.Pointer(&count))); uint32(code) != 0 {
		return
	}
	if count == 0 {
		result.gpuState = "无 NVIDIA"
		return
	}
	result.gpuState = "读取失败"
	var device uintptr
	if code, _, _ := syscall.SyscallN(n.handle, 0, uintptr(unsafe.Pointer(&device))); uint32(code) != 0 {
		return
	}
	if n.utilization != 0 {
		var utilization struct{ gpu, memory uint32 }
		code, _, _ := syscall.SyscallN(n.utilization, device, uintptr(unsafe.Pointer(&utilization)))
		if uint32(code) == 0 && utilization.gpu <= 100 {
			result.gpu = measured(float64(utilization.gpu))
		}
	}
	if n.memory != 0 {
		var memory struct{ total, free, used uint64 }
		code, _, _ := syscall.SyscallN(n.memory, device, uintptr(unsafe.Pointer(&memory)))
		if uint32(code) == 0 && memory.total > 0 && memory.used <= memory.total && memory.free <= memory.total {
			result.vram, result.vramTotal = measured(float64(memory.used)), memory.total
			result.vramFree = memory.free
		}
	}
	if result.gpu.valid || result.vram.valid {
		result.gpuState = "部分不可读"
	}
	if n.name != 0 {
		var buf [128]byte
		if code, _, _ := syscall.SyscallN(n.name, device, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); uint32(code) == 0 {
			for i, c := range buf {
				if c == 0 {
					result.gpuName = string(buf[:i])
					break
				}
			}
		}
	}
	read := func(proc uintptr, indexed bool, divisor float64) reading {
		if proc == 0 {
			return reading{}
		}
		var value uint32
		var code uintptr
		if indexed {
			code, _, _ = syscall.SyscallN(proc, device, 0, uintptr(unsafe.Pointer(&value)))
		} else {
			code, _, _ = syscall.SyscallN(proc, device, uintptr(unsafe.Pointer(&value)))
		}
		if uint32(code) != 0 {
			return reading{}
		}
		return measured(float64(value) / divisor)
	}
	result.temperature = read(n.temperature, true, 1)
	result.clock = read(n.clock, true, 1)
	result.power = read(n.power, false, 1000)
	result.fan = read(n.fan, false, 1)
}
