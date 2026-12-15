"""Ordinary-token bridge to the fixed native cache client and model guard."""

import ctypes as C
from ctypes import wintypes as W
from contextlib import contextmanager
import json
import os
from pathlib import Path
import subprocess

from winjob import lock_file, Overlapped


kernel = C.WinDLL("kernel32", use_last_error=True)
advapi = C.WinDLL("advapi32", use_last_error=True)


class SecurityAttributes(C.Structure):
    _fields_ = [("length", W.DWORD), ("descriptor", W.LPVOID), ("inherit", W.BOOL)]


def api(dll, name, result, *args):
    function = getattr(dll, name)
    function.argtypes, function.restype = args, result
    return function


to_descriptor = api(advapi, "ConvertStringSecurityDescriptorToSecurityDescriptorW", W.BOOL,
                    W.LPCWSTR, W.DWORD, C.POINTER(W.LPVOID), C.POINTER(W.DWORD))
create_mutex = api(kernel, "CreateMutexExW", W.HANDLE, C.POINTER(SecurityAttributes),
                   W.LPCWSTR, W.DWORD, W.DWORD)
wait = api(kernel, "WaitForSingleObject", W.DWORD, W.HANDLE, W.DWORD)
release_mutex = api(kernel, "ReleaseMutex", W.BOOL, W.HANDLE)
close = api(kernel, "CloseHandle", W.BOOL, W.HANDLE)
free = api(kernel, "LocalFree", W.HANDLE, W.HANDLE)
windows_directory = api(kernel, "GetSystemWindowsDirectoryW", W.UINT, W.LPWSTR, W.UINT)
file_attributes = api(kernel, "GetFileAttributesW", W.DWORD, W.LPCWSTR)
create_file = api(kernel, "CreateFileW", W.HANDLE, W.LPCWSTR, W.DWORD, W.DWORD,
                  W.LPVOID, W.DWORD, W.DWORD, W.HANDLE)
invalid_handle = C.c_void_p(-1).value
MODEL_MUTEX_NAME = r"Global\NativeLauncher.Cache.Model.V1"


@contextmanager
def model_guard():
    # This mutex also covers a model that started before the first grant, or
    # a model started while the deployment is being revoked. Ownership cannot
    # be released by another process, even if an untrusted process precreates
    # the name; the SYSTEM helper additionally verifies its DACL.
    sd = W.LPVOID()
    if not to_descriptor("D:P(A;;0x120001;;;AU)(A;;0x1f0001;;;SY)(A;;0x1f0001;;;BA)(A;;RC;;;OW)",
                         1, C.byref(sd), None):
        raise C.WinError(C.get_last_error())
    try:
        sa = SecurityAttributes(C.sizeof(SecurityAttributes), sd, False)
        mutex = create_mutex(C.byref(sa), MODEL_MUTEX_NAME, 0, 0x120001)
        if not mutex:
            raise C.WinError(C.get_last_error())
    finally:
        free(sd)
    try:
        status = wait(mutex, 6000)
        if status == 258:
            yield False
            return
        if status not in (0, 0x80):
            raise C.WinError(C.get_last_error())
        try:
            with protected_model_guard() as acquired:
                yield acquired
        finally:
            release_mutex(mutex)
    finally:
        close(mutex)


@contextmanager
def protected_model_guard():
    buffer = C.create_unicode_buffer(32768)
    size = windows_directory(buffer, len(buffer))
    if not 0 < size < len(buffer):
        raise C.WinError(C.get_last_error())
    directory = Path(buffer.value) / "NativeLauncherCacheV1"
    flags = file_attributes(str(directory))
    if flags == 0xFFFFFFFF:
        error = C.get_last_error()
        if error not in (2, 3):
            raise C.WinError(error)
        yield True  # The bootstrap mutex still protects a model started here.
        return
    if flags & 0x400 or not flags & 0x10:
        raise OSError("Unexpected cache deployment directory type.")
    path = str(directory / "model.guard")
    handle = create_file(path, 0x80000000, 1, None, 3, 0x00200000, None)
    if handle == invalid_handle:
        error = C.get_last_error()
        if error not in (2, 3):
            raise C.WinError(error)
        yield True  # The administrator may be creating or removing the guard.
        return
    try:
        info = (W.DWORD * 13)()  # BY_HANDLE_FILE_INFORMATION
        get_info = api(kernel, "GetFileInformationByHandle", W.BOOL, W.HANDLE, W.LPVOID)
        if not get_info(handle, C.byref(info)):
            raise C.WinError(C.get_last_error())
        if info[0] & (0x400 | 0x10) or info[10] != 1:
            raise OSError("Unexpected cache guard file type.")
        acquired = lock_file(handle, 1, 0, 1, 0, C.byref(Overlapped()))
        if not acquired and C.get_last_error() != 33:
            raise C.WinError(C.get_last_error())
        yield bool(acquired)
    finally:
        close(handle)


def cleanup():
    client = os.getenv("NATIVE_PREVIEW_CACHE_CLIENT")
    if not client or not Path(client).is_absolute():
        return {"outcome": "skipped", "reason": "protected cache authorization is unavailable"}
    try:
        output = subprocess.run([client, "--cache-client-v1"], stdin=subprocess.DEVNULL,
                                capture_output=True, timeout=10, check=True,
                                creationflags=subprocess.CREATE_NO_WINDOW)
        report = json.loads(output.stdout)
        if (type(report) is not dict or report.get("outcome") not in ("completed", "partial", "failed", "skipped")
                or not isinstance(report.get("reason"), str)):
            raise ValueError("invalid native cache report")
        return report
    except subprocess.TimeoutExpired:
        return {"outcome": "failed", "reason": "elevated cleanup did not finish in time"}
    except (OSError, ValueError, subprocess.CalledProcessError):
        return {"outcome": "failed", "reason": "protected cache authorization could not be verified"}
