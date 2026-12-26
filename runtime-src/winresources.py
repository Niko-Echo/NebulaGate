"""Read-only Windows host, NVIDIA GPU and logical-volume resource samples."""

import atexit
import csv
import ctypes as C
from ctypes import wintypes as W
from datetime import datetime, timezone
from functools import cache
import json
import ntpath
import os
from pathlib import Path
import re
import subprocess
from threading import Lock
import time


def drive_letter(value):
    if re.fullmatch(r"[A-Za-z]:?", value):
        return value[0].upper() + ":"
    return None


def path_drive(path):
    if not isinstance(path, str):
        return None
    drive, tail = ntpath.splitdrive(path.removeprefix("\\\\?\\"))
    return drive_letter(drive) if tail.startswith(("\\", "/")) else None


class MemoryStatus(C.Structure):
    _fields_ = [
        ("length", W.DWORD), ("load", W.DWORD),
        ("total", C.c_ulonglong), ("available", C.c_ulonglong),
        ("total_page_file", C.c_ulonglong), ("available_page_file", C.c_ulonglong),
        ("total_virtual", C.c_ulonglong), ("available_virtual", C.c_ulonglong),
        ("available_extended_virtual", C.c_ulonglong),
    ]


def bind(dll, name, result, *arguments):
    function = getattr(dll, name)
    function.argtypes, function.restype = arguments, result
    return function


def cpu_percent(previous, current):
    if previous is None or current is None:
        return None
    idle, kernel, user = (new - old for old, new in zip(previous, current))
    total = kernel + user  # Kernel time includes idle time.
    if min(idle, kernel, user) < 0 or total <= 0 or idle > kernel:
        return None
    return 100 * (total - idle) / total


class HostStats:
    def __init__(self):
        kernel = C.WinDLL("kernel32")
        self.memory_status = bind(kernel, "GlobalMemoryStatusEx", W.BOOL, C.POINTER(MemoryStatus))
        self.system_times = bind(kernel, "GetSystemTimes", W.BOOL, *([C.POINTER(W.FILETIME)] * 3))
        self.previous = None

    def cpu(self):
        times = [W.FILETIME() for _ in range(3)]
        current = None
        if self.system_times(*(C.byref(value) for value in times)):
            current = tuple((value.dwHighDateTime << 32) | value.dwLowDateTime for value in times)
        percent = cpu_percent(self.previous, current)
        self.previous = current
        return percent

    def memory(self):
        status = MemoryStatus(length=C.sizeof(MemoryStatus))
        if self.memory_status(C.byref(status)):
            return {"total_bytes": status.total, "available_bytes": status.available}
        return {"total_bytes": None, "available_bytes": None}


class DiskPerformance(C.Structure):
    _fields_ = [
        ("bytes_read", C.c_longlong), ("bytes_written", C.c_longlong),
        ("read_time", C.c_longlong), ("write_time", C.c_longlong), ("idle_time", C.c_longlong),
        ("read_count", W.DWORD), ("write_count", W.DWORD),
        ("queue_depth", W.DWORD), ("split_count", W.DWORD),
        ("query_time", C.c_longlong), ("device_number", W.DWORD),
        ("manager", W.WCHAR * 8),
    ]


class VolumeRates:
    def __init__(self):
        kernel = C.WinDLL("kernel32")
        self.open_volume = bind(kernel, "CreateFileW", W.HANDLE,
                                W.LPCWSTR, W.DWORD, W.DWORD, C.c_void_p, W.DWORD, W.DWORD, W.HANDLE)
        self.device_control = bind(kernel, "DeviceIoControl", W.BOOL, W.HANDLE, W.DWORD,
                                   C.c_void_p, W.DWORD, C.c_void_p, W.DWORD,
                                   C.POINTER(W.DWORD), C.c_void_p)
        self.close_volume = bind(kernel, "CloseHandle", W.BOOL, W.HANDLE)
        self.drive = None
        self.previous = None

    def totals(self, drive):
        # Metadata access only, sharing reads and writes, OPEN_EXISTING.
        handle = self.open_volume(fr"\\.\{drive}", 0, 3, None, 3, 0, None)
        if handle == C.c_void_p(-1).value:
            return None
        try:
            stats = DiskPerformance()
            size = W.DWORD()
            if (self.device_control(handle, 0x70020, None, 0, C.byref(stats),  # IOCTL_DISK_PERFORMANCE
                                    C.sizeof(stats), C.byref(size), None)
                    and size.value == C.sizeof(stats)):
                device = (stats.manager, stats.device_number)
                return device, time.monotonic(), stats.bytes_read, stats.bytes_written
        finally:
            self.close_volume(handle)
        return None

    def sample(self, drive):
        previous = self.previous if drive == self.drive else None
        current = self.totals(drive) if drive is not None else None
        self.drive, self.previous = drive, current
        if previous is None or current is None or previous[0] != current[0]:
            return None, None
        elapsed = current[1] - previous[1]
        if elapsed <= 0:
            return None, None
        read, write = (new - old for old, new in zip(previous[2:], current[2:]))
        scale = elapsed * 1_000_000  # Decimal MB.
        return (read / scale if read >= 0 else None, write / scale if write >= 0 else None)


def find_nvidia_smi():
    for variable, relative in (
        ("SystemRoot", r"System32\nvidia-smi.exe"),
        ("ProgramFiles", r"NVIDIA Corporation\NVSMI\nvidia-smi.exe"),
    ):
        if os.environ.get(variable):
            candidate = Path(os.environ[variable]) / relative
            if candidate.is_absolute() and candidate.is_file():
                return str(candidate)
    return None


def nvidia_sample(exe):
    if exe is None:
        return None
    fields = ("index", "utilization_percent", "temperature_c", "vram_used_mib", "vram_total_mib")
    try:
        result = subprocess.run(
            [exe, "--query-gpu=index,utilization.gpu,temperature.gpu,memory.used,memory.total",
             "--format=csv,noheader,nounits"],
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            encoding="utf-8", errors="replace", timeout=1, check=True,
            creationflags=subprocess.CREATE_NO_WINDOW,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    gpus = []
    for row in csv.reader(result.stdout.splitlines(), skipinitialspace=True):
        if len(row) != len(fields):
            continue
        values = [int(value.strip()) if re.fullmatch(r"[0-9]+", value.strip()) else None
                  for value in row]
        if values[0] is not None:
            gpus.append(dict(zip(fields, values)))
    return gpus or None


class NvmlMemory(C.Structure):
    _fields_ = [(field, C.c_ulonglong) for field in ("total", "free", "used")]


class NvmlMemoryV2(C.Structure):
    # Unlike v1, v2 separates driver-reserved memory from usage (nvidia-smi).
    _fields_ = [("version", C.c_uint)] + [
        (field, C.c_ulonglong) for field in ("total", "reserved", "free", "used")]


class NvmlUtilization(C.Structure):
    _fields_ = [("gpu", C.c_uint), ("memory", C.c_uint)]


class Nvml:
    def __init__(self, dll):
        self.count = bind(dll, "nvmlDeviceGetCount_v2", C.c_int, C.POINTER(C.c_uint))
        self.handle = bind(dll, "nvmlDeviceGetHandleByIndex_v2", C.c_int,
                           C.c_uint, C.POINTER(C.c_void_p))
        self.utilization = bind(dll, "nvmlDeviceGetUtilizationRates", C.c_int,
                                C.c_void_p, C.POINTER(NvmlUtilization))
        self.temperature = bind(dll, "nvmlDeviceGetTemperature", C.c_int,
                                C.c_void_p, C.c_uint, C.POINTER(C.c_uint))
        self.memory = bind(dll, "nvmlDeviceGetMemoryInfo", C.c_int,
                           C.c_void_p, C.POINTER(NvmlMemory))
        self.memory_v2 = (bind(dll, "nvmlDeviceGetMemoryInfo_v2", C.c_int,
                               C.c_void_p, C.POINTER(NvmlMemoryV2))
                          if hasattr(dll, "nvmlDeviceGetMemoryInfo_v2") else None)
        shutdown = bind(dll, "nvmlShutdown", C.c_int)
        if bind(dll, "nvmlInit_v2", C.c_int)() != 0:
            raise OSError("NVML initialization failed")
        atexit.register(shutdown)

    def sample(self):
        count = C.c_uint()
        if self.count(C.byref(count)) != 0:
            return None
        gpus = []
        for index in range(count.value):
            handle = C.c_void_p()
            if self.handle(index, C.byref(handle)) != 0:
                continue
            utilization, temperature, memory = NvmlUtilization(), C.c_uint(), NvmlMemory()
            has_utilization = self.utilization(handle, C.byref(utilization)) == 0
            has_temperature = self.temperature(handle, 0, C.byref(temperature)) == 0  # GPU sensor
            has_memory = False
            if self.memory_v2:
                v2 = NvmlMemoryV2(C.sizeof(NvmlMemoryV2) | (2 << 24))
                if self.memory_v2(handle, C.byref(v2)) == 0:
                    memory, has_memory = v2, True
            if not has_memory:
                has_memory = self.memory(handle, C.byref(memory)) == 0
            gpus.append({
                "index": index,
                "utilization_percent": utilization.gpu if has_utilization else None,
                "temperature_c": temperature.value if has_temperature else None,
                "vram_used_mib": memory.used // (1 << 20) if has_memory else None,
                "vram_total_mib": memory.total // (1 << 20) if has_memory else None,
            })
        return gpus or None


@cache
def nvml_driver():
    # Use trusted driver locations only; do not search the working directory or PATH.
    candidates = ["nvml.dll"]
    if os.environ.get("ProgramFiles") and Path(os.environ["ProgramFiles"]).is_absolute():
        candidates.append(str(Path(os.environ["ProgramFiles"]) / r"NVIDIA Corporation\NVSMI\nvml.dll"))
    for path in candidates:
        try:
            return Nvml(C.CDLL(path, winmode=0x800))  # LOAD_LIBRARY_SEARCH_SYSTEM32
        except (OSError, AttributeError):
            continue
    return None


def nvml_sample():
    driver = nvml_driver()
    return driver.sample() if driver is not None else None


class ResourceSampler:
    def __init__(self, model, override, gpu_sample):
        self.model = model
        self.override = override
        self.gpu_sample = gpu_sample
        self.host = HostStats()
        self.volume = VolumeRates()
        self.lock = Lock()

    def sample(self, *, include_gpu=True):
        with self.lock:
            phase, drive = self.model()
            drive = self.override or drive
            read, write = self.volume.sample(drive)
            return {
                "timestamp_utc": datetime.now(timezone.utc).isoformat(),
                "model_phase": phase,
                "cpu_percent": self.host.cpu(),
                "memory": self.host.memory(),
                "model_volume": {"drive": drive, "read_mb_s": read, "write_mb_s": write},
                "nvidia_gpus": self.gpu_sample() if include_gpu else None,
            }


class MonitorGPU:
    """Prefer the cached driver. Never spawn a CLI on every failed tick."""
    def __init__(self):
        self.next_fallback = 0

    def __call__(self):
        rows = nvml_sample()
        if rows:
            return rows
        now = time.monotonic()
        if now < self.next_fallback:
            return None
        self.next_fallback = now + 30
        return nvidia_sample(find_nvidia_smi())


def monitor(model, interval, watch, override):
    sampler = ResourceSampler(model, override, MonitorGPU())
    sampler.sample(include_gpu=False)  # Prime the CPU and volume counters before the first report.
    deadline = time.monotonic() + interval
    while True:
        time.sleep(max(0, deadline - time.monotonic()))
        deadline = time.monotonic() + interval
        print(json.dumps(sampler.sample(), allow_nan=False), flush=True)
        if not watch:
            return 0
