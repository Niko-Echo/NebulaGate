"""Windows process-tree ownership for the detached supervisor."""

import ctypes as C
from ctypes import wintypes as W
from contextlib import contextmanager
import msvcrt


kernel = C.WinDLL("kernel32", use_last_error=True)


def enable_console_interrupts():
    # A parent's ignore-Ctrl+C attribute can survive into a new console.
    set_handler = kernel.SetConsoleCtrlHandler
    set_handler.argtypes = [C.c_void_p, W.BOOL]
    set_handler.restype = W.BOOL
    if not set_handler(None, False):
        raise C.WinError(C.get_last_error())


class Overlapped(C.Structure):
    _fields_ = [
        ("Internal", C.c_size_t), ("InternalHigh", C.c_size_t),
        ("Offset", W.DWORD), ("OffsetHigh", W.DWORD), ("hEvent", W.HANDLE),
    ]


lock_file = kernel.LockFileEx
lock_file.argtypes = [W.HANDLE, W.DWORD, W.DWORD, W.DWORD, W.DWORD, C.POINTER(Overlapped)]
lock_file.restype = W.BOOL


@contextmanager
def try_lock(path, *, shared=False, read_only=False):
    with path.open("rb" if read_only else "a+b") as file:
        flags = 1 if shared else 3  # FAIL_IMMEDIATELY | optional EXCLUSIVE_LOCK
        acquired = lock_file(msvcrt.get_osfhandle(file.fileno()), flags, 0, 1, 0, C.byref(Overlapped()))
        if not acquired and C.get_last_error() != 33:  # ERROR_LOCK_VIOLATION
            raise C.WinError(C.get_last_error())
        # Windows releases the byte-range lock when the file handle closes.
        yield bool(acquired)


class BasicLimits(C.Structure):
    _fields_ = [
        ("PerProcessUserTimeLimit", C.c_longlong),
        ("PerJobUserTimeLimit", C.c_longlong),
        ("LimitFlags", W.DWORD),
        ("MinimumWorkingSetSize", C.c_size_t),
        ("MaximumWorkingSetSize", C.c_size_t),
        ("ActiveProcessLimit", W.DWORD),
        ("Affinity", C.c_size_t),
        ("PriorityClass", W.DWORD),
        ("SchedulingClass", W.DWORD),
    ]


class ExtendedLimits(C.Structure):
    _fields_ = [
        ("BasicLimitInformation", BasicLimits),
        ("IoInfo", C.c_ulonglong * 6),
        ("ProcessMemoryLimit", C.c_size_t),
        ("JobMemoryLimit", C.c_size_t),
        ("PeakProcessMemoryUsed", C.c_size_t),
        ("PeakJobMemoryUsed", C.c_size_t),
    ]


class Accounting(C.Structure):
    _fields_ = [
        ("Times", C.c_longlong * 4),
        ("TotalPageFaultCount", W.DWORD),
        ("TotalProcesses", W.DWORD),
        ("ActiveProcesses", W.DWORD),
        ("TotalTerminatedProcesses", W.DWORD),
    ]


class Job:
    def __enter__(self):
        create = kernel.CreateJobObjectW
        create.argtypes, create.restype = [C.c_void_p, W.LPCWSTR], W.HANDLE
        self.close = kernel.CloseHandle
        self.close.argtypes, self.close.restype = [W.HANDLE], W.BOOL
        configure = kernel.SetInformationJobObject
        configure.argtypes = [W.HANDLE, C.c_int, C.c_void_p, W.DWORD]
        configure.restype = W.BOOL
        self.assign = kernel.AssignProcessToJobObject
        self.assign.argtypes, self.assign.restype = [W.HANDLE, W.HANDLE], W.BOOL
        self.query = kernel.QueryInformationJobObject
        self.query.argtypes = [W.HANDLE, C.c_int, C.c_void_p, W.DWORD, C.c_void_p]
        self.query.restype = W.BOOL

        self.handle = create(None, None)
        if not self.handle:
            raise C.WinError(C.get_last_error())
        limits = ExtendedLimits()
        limits.BasicLimitInformation.LimitFlags = 0x2000  # KILL_ON_JOB_CLOSE
        if not configure(self.handle, 9, C.byref(limits), C.sizeof(limits)):
            error = C.WinError(C.get_last_error())
            self.close(self.handle)
            raise error
        return self

    def add(self, process):
        # CPython's Windows Popen keeps the original process handle open.
        if not self.assign(self.handle, int(process._handle)):
            raise C.WinError(C.get_last_error())

    def has_processes(self):
        accounting = Accounting()
        if not self.query(self.handle, 1, C.byref(accounting), C.sizeof(accounting), None):
            raise C.WinError(C.get_last_error())
        return accounting.ActiveProcesses != 0

    def __exit__(self, *exc):
        self.close(self.handle)
