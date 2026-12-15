"""Win32 process snapshots with limited-access image path queries."""

import ctypes as C
from ctypes import wintypes as W
import ntpath

from game_watch import exe_path
from winjob import kernel


class ProcessEntry(C.Structure):
    _fields_ = [
        ("size", W.DWORD), ("usage", W.DWORD), ("pid", W.DWORD),
        ("heap", C.c_size_t), ("module", W.DWORD), ("threads", W.DWORD),
        ("parent_pid", W.DWORD), ("priority", W.LONG), ("flags", W.DWORD),
        ("exe", W.WCHAR * 260),
    ]


snapshot = kernel.CreateToolhelp32Snapshot
snapshot.argtypes, snapshot.restype = [W.DWORD, W.DWORD], W.HANDLE
first = kernel.Process32FirstW
next_entry = kernel.Process32NextW
for function in (first, next_entry):
    function.argtypes, function.restype = [W.HANDLE, C.POINTER(ProcessEntry)], W.BOOL
open_process = kernel.OpenProcess
open_process.argtypes, open_process.restype = [W.DWORD, W.BOOL, W.DWORD], W.HANDLE
query_image = kernel.QueryFullProcessImageNameW
query_image.argtypes = [W.HANDLE, W.DWORD, W.LPWSTR, C.POINTER(W.DWORD)]
query_image.restype = W.BOOL
close = kernel.CloseHandle
close.argtypes, close.restype = [W.HANDLE], W.BOOL


def process_paths(names):
    handle = snapshot(0x00000002, 0)  # TH32CS_SNAPPROCESS
    if handle == C.c_void_p(-1).value:
        raise C.WinError(C.get_last_error())
    try:
        entry = ProcessEntry()
        entry.size = C.sizeof(entry)
        image = C.create_unicode_buffer(32768)
        found = first(handle, C.byref(entry))
        while found:
            # A basename is only a prefilter; never report it as a match.
            if ntpath.normcase(entry.exe) in names:
                process = open_process(0x1000, False, entry.pid)  # PROCESS_QUERY_LIMITED_INFORMATION
                if process:
                    try:
                        size = W.DWORD(len(image))
                        if query_image(process, 0, image, C.byref(size)):
                            try:
                                path = exe_path(image.value)
                            except ValueError:
                                pass  # The image can have changed since the snapshot.
                            else:
                                yield path
                    finally:
                        close(process)
            found = next_entry(handle, C.byref(entry))
        error = C.get_last_error()
        if error != 18:  # ERROR_NO_MORE_FILES
            raise C.WinError(error)
    finally:
        close(handle)
