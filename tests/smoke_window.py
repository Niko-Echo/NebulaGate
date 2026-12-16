"""Interactive Windows smoke using an isolated preview directory and an empty gateway."""

import ctypes
from ctypes import wintypes
import errno
import hashlib
import json
import msvcrt
import os
from pathlib import Path
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError
from urllib.request import ProxyHandler, Request, build_opener


user = ctypes.WinDLL("user32", use_last_error=True)
user.FindWindowW.argtypes = (wintypes.LPCWSTR, wintypes.LPCWSTR)
user.FindWindowW.restype = wintypes.HWND
user.GetDlgItem.argtypes = (wintypes.HWND, ctypes.c_int)
user.GetDlgItem.restype = wintypes.HWND
user.SendMessageW.argtypes = (wintypes.HWND, wintypes.UINT, wintypes.WPARAM, wintypes.LPARAM)
user.SendMessageW.restype = wintypes.LPARAM
user.GetWindowTextW.argtypes = (wintypes.HWND, wintypes.LPWSTR, ctypes.c_int)
user.GetWindowThreadProcessId.argtypes = (wintypes.HWND, ctypes.POINTER(wintypes.DWORD))
user.IsWindowVisible.argtypes = (wintypes.HWND,)
user.IsWindow.argtypes = (wintypes.HWND,)
user.IsWindowEnabled.argtypes = (wintypes.HWND,)
user.PostMessageW.argtypes = user.SendMessageW.argtypes
user.EnumWindows.argtypes = (ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HWND, wintypes.LPARAM), wintypes.LPARAM)
user.GetWindowRect.argtypes = (wintypes.HWND, ctypes.POINTER(wintypes.RECT))
user.GetDpiForWindow.argtypes = (wintypes.HWND,)
user.GetDC.argtypes = (wintypes.HWND,)
user.GetDC.restype = wintypes.HDC
user.ReleaseDC.argtypes = (wintypes.HWND, wintypes.HDC)
gdi = ctypes.WinDLL("gdi32", use_last_error=True)
gdi.SelectObject.argtypes = (wintypes.HDC, wintypes.HGDIOBJ)
gdi.SelectObject.restype = wintypes.HGDIOBJ
gdi.GetTextExtentPoint32W.argtypes = (wintypes.HDC, wintypes.LPCWSTR, ctypes.c_int, ctypes.POINTER(wintypes.SIZE))


def eventually(check, label, *, timeout=12):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if result := check():
            return result
        time.sleep(0.05)
    raise AssertionError(label)


def owner_pid(hwnd):
    pid = wintypes.DWORD()
    user.GetWindowThreadProcessId(hwnd, ctypes.byref(pid))
    return pid.value


def list_text(hwnd, row):
    length = user.SendMessageW(hwnd, 0x018A, row, 0)
    assert length >= 0
    text = ctypes.create_unicode_buffer(length + 1)
    user.SendMessageW(hwnd, 0x0189, row, ctypes.addressof(text))
    return text.value


def gateway_status(key=None):
    headers = {} if key is None else {"Authorization": f"Bearer {key}"}
    request = Request("http://127.0.0.1:47834/v1/models", headers=headers)
    try:
        with build_opener(ProxyHandler({})).open(request, timeout=0.5) as response:
            return response.status
    except HTTPError as exc:
        with exc:
            return exc.code
    except OSError:
        return None


def window_text(hwnd):
    text = ctypes.create_unicode_buffer(256)
    user.SendMessageW(hwnd, 0x000D, len(text), ctypes.addressof(text))
    return text.value


def launcher_control(hwnd, control):
    item = user.GetDlgItem(hwnd, control)
    if item:
        return item
    viewport = user.GetDlgItem(hwnd, 240)
    return user.GetDlgItem(viewport, control) if viewport else None


def resource_layout(hwnd):
    def bounds(control):
        item = launcher_control(hwnd, control)
        rect = wintypes.RECT()
        assert item and user.IsWindowVisible(item) and user.GetWindowRect(item, ctypes.byref(rect))
        return rect

    graphs = [bounds(300 + i) for i in range(8)]
    assert max(r.right - r.left for r in graphs) - min(r.right - r.left for r in graphs) <= 1
    assert len({r.top for r in graphs[::2]}) == len({r.top for r in graphs[1::2]}) == 1
    assert len({b.left - a.left for a, b in zip(graphs[::2], graphs[2::2])}) <= 2
    for i, graph in enumerate(graphs):
        label, value = bounds(310 + i), bounds(320 + i)
        assert graph.right < label.left == value.left and label.bottom <= value.top
        if i < 6:
            assert value.right < graphs[i + 2].left
        for control, rect in ((310 + i, label), (320 + i, value)):
            item = launcher_control(hwnd, control)
            text = window_text(item)
            dc = user.GetDC(item)
            old = gdi.SelectObject(dc, user.SendMessageW(item, 0x0031, 0, 0))
            size = wintypes.SIZE()
            assert gdi.GetTextExtentPoint32W(dc, text, len(text), ctypes.byref(size))
            gdi.SelectObject(dc, old)
            user.ReleaseDC(item, dc)
            assert size.cx <= rect.right - rect.left, (text, size.cx, rect.right - rect.left)
            assert size.cy <= rect.bottom - rect.top, (text, size.cy, rect.bottom - rect.top)


def smoke_on_private_desktop(script=__file__):
    """Run the smoke and its children on a desktop separate from any installed launcher."""
    class Startup(ctypes.Structure):
        _fields_ = [
            ("cb", wintypes.DWORD), ("reserved", wintypes.LPWSTR), ("desktop", wintypes.LPWSTR),
            ("title", wintypes.LPWSTR), ("geometry", wintypes.DWORD * 7),
            ("show", wintypes.WORD), ("reserved_size", wintypes.WORD), ("reserved_bytes", wintypes.LPBYTE),
            ("stdin", wintypes.HANDLE), ("stdout", wintypes.HANDLE), ("stderr", wintypes.HANDLE),
        ]

    class Process(ctypes.Structure):
        _fields_ = [("process", wintypes.HANDLE), ("thread", wintypes.HANDLE),
                    ("pid", wintypes.DWORD), ("tid", wintypes.DWORD)]

    user.CreateDesktopW.argtypes = (wintypes.LPCWSTR, wintypes.LPCWSTR, ctypes.c_void_p,
                                    wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p)
    user.CreateDesktopW.restype = wintypes.HANDLE
    user.CloseDesktop.argtypes = (wintypes.HANDLE,)
    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel.CreateProcessW.argtypes = (wintypes.LPCWSTR, wintypes.LPWSTR, ctypes.c_void_p, ctypes.c_void_p,
                                     wintypes.BOOL, wintypes.DWORD, ctypes.c_void_p, wintypes.LPCWSTR,
                                     ctypes.POINTER(Startup), ctypes.POINTER(Process))
    kernel.CloseHandle.argtypes = (wintypes.HANDLE,)
    kernel.WaitForSingleObject.argtypes = (wintypes.HANDLE, wintypes.DWORD)
    kernel.GetExitCodeProcess.argtypes = (wintypes.HANDLE, ctypes.POINTER(wintypes.DWORD))
    name = f"NativeLauncherSmoke-{os.getpid()}"
    desktop = user.CreateDesktopW(name, None, None, 0, 0x1FF, None)
    if not desktop:
        raise ctypes.WinError(ctypes.get_last_error())
    process = Process()
    try:
        with open(os.devnull, "rb") as null:
            files = [os.dup(f.fileno()) for f in (null, sys.stdout, sys.stderr)]
            try:
                for fd in files:
                    os.set_inheritable(fd, True)
                startup = Startup(cb=ctypes.sizeof(Startup), desktop=name)
                startup.geometry[6] = 0x100  # STARTF_USESTDHANDLES
                startup.stdin, startup.stdout, startup.stderr = map(msvcrt.get_osfhandle, files)
                command = ctypes.create_unicode_buffer(subprocess.list2cmdline(
                    [sys.executable, "-B", "-X", "utf8", str(Path(script).resolve())]))
                if not kernel.CreateProcessW(sys.executable, command, None, None, True, 0, None, None,
                                              ctypes.byref(startup), ctypes.byref(process)):
                    raise ctypes.WinError(ctypes.get_last_error())
            finally:
                for fd in files:
                    os.close(fd)
        kernel.WaitForSingleObject(process.process, 0xFFFFFFFF)
        code = wintypes.DWORD()
        if not kernel.GetExitCodeProcess(process.process, ctypes.byref(code)):
            raise ctypes.WinError(ctypes.get_last_error())
        return code.value
    finally:
        if process.thread:
            kernel.CloseHandle(process.thread)
            kernel.CloseHandle(process.process)
        user.CloseDesktop(desktop)


def main():
    user.SetProcessDPIAware()
    exe = Path(__file__).resolve().parent.parent / "dist" / "NebulaGate.exe"
    work = exe.parents[2]
    with exe.open("rb") as file:
        data = file.read(512)
    pe = struct.unpack_from("<I", data, 0x3C)[0]
    assert data[pe:pe + 4] == b"PE\0\0"
    assert struct.unpack_from("<H", data, pe + 4)[0] == 0x8664
    assert struct.unpack_from("<H", data, pe + 92)[0] == 2
    assert not user.FindWindowW("NativeStrataBasaltPreview", None), "Close any running preview before smoke"
    with socket.socket() as probe:
        probe.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
        probe.bind(("127.0.0.1", 47834))

    with tempfile.TemporaryDirectory(prefix="native-launcher-ui-") as temp:
        isolated = Path(temp)
        standalone = isolated / exe.name
        shutil.copyfile(exe, standalone)
        env = {
            **os.environ,
            "LOCALAPPDATA": temp,
            "NATIVE_PREVIEW_PYTHON": str(isolated / "missing-python.exe"),
            "NATIVE_PREVIEW_STRATA_ROOTS": os.pathsep.join(str(root) for root in (
                Path(os.environ["LOCALAPPDATA"]) / "Strata/components/shapes/q4_lite/engine",
                work / "strata-0177" / "engine",
            )),
            "NATIVE_PREVIEW_BASALT_ROOTS": str(work / "basalt-071-test" / "release"),
        }
        home = isolated / "NativeLauncherPreview"
        home.mkdir()
        config = isolated / "model.json"
        weights = isolated / "fixture.gguf"
        weights.write_bytes(b"not a real model")
        config.write_text('{"model_name":"UI fixture","exe":"component:strata-q4-lite",'
                          '"args":["--native-dense-gguf=fixture.gguf"]}', encoding="utf-8")
        library = home / "models.json"
        library.write_text(json.dumps({"Models": [{
            "Name": "UI fixture", "Source": str(config), "Engine": "strata", "Version": "0.1.74",
        }]}), encoding="utf-8")
        signatures = {p: hashlib.sha256(p.read_bytes()).digest() for p in (config, library, weights)}
        has_shell_tray = bool(user.FindWindowW("Shell_TrayWnd", None))
        process = subprocess.Popen([str(standalone)], env=env)
        try:
            hwnd = eventually(lambda: user.FindWindowW("NativeStrataBasaltPreview", None), "Window did not open")
            assert owner_pid(hwnd) == process.pid
            assert window_text(hwnd) == "NebulaGate"
            assert window_text(user.GetDlgItem(hwnd, 200)) == "NebulaGate"
            visible = []

            @ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HWND, wintypes.LPARAM)
            def count(window, unused):
                if owner_pid(window) == process.pid and user.IsWindowVisible(window):
                    visible.append(window)
                return True

            eventually(lambda: user.IsWindowVisible(hwnd), "Window never became visible")
            user.EnumWindows(count, 0)
            assert visible == [hwnd], "Expected one visible top-level window"

            def click(control):
                user.SendMessageW(launcher_control(hwnd, control), 0x00F5, 0, 0)

            def resource(row):
                return window_text(launcher_control(hwnd, 320 + row))

            eventually(lambda: resource(0).endswith("%"), "CPU sample did not arrive")
            assert resource(1).endswith(" GiB")
            assert resource(2).endswith("%") or resource(2).startswith("— "), resource(2)
            assert resource(3).endswith(" GiB") or resource(3).startswith("— "), resource(3)
            assert resource(4) == resource(5) == "— 未选"
            assert resource(6) == "--", resource(6)
            assert resource(7) == "—", resource(7)
            print(f"Resources at {user.GetDpiForWindow(hwnd)} DPI, cold:",
                  " / ".join(resource(row) for row in range(8)))
            resource_layout(hwnd)

            click(101)  # 模型库
            models = user.GetDlgItem(hwnd, 116)
            assert "UI fixture" in list_text(models, 0)
            assert "0.1.74" in list_text(models, 0)
            user.SendMessageW(models, 0x0186, 0, 0)  # Select the fixture without loading it.
            user.SendMessageW(hwnd, 0x0111, (1 << 16) | 116, models)
            click(102)  # 设置
            scan = user.GetDlgItem(hwnd, 126)
            eventually(lambda: user.IsWindowEnabled(scan), "Initial discovery did not finish")
            assert not (home / "backend").exists(), "Cold start staged a Python bridge"
            engine_rows = [list_text(user.GetDlgItem(hwnd, 124), i) for i in range(4)]
            print("Detected:", " / ".join(row.strip() for row in engine_rows))
            assert all("本机复用" in row for row in engine_rows)
            assert all("待准备运行环境" in row for row in engine_rows)
            click(100)  # 首页
            eventually(lambda: resource(4).endswith(" MB/s") and resource(5).endswith(" MB/s"),
                       "Selected model volume did not produce I/O rates")
            volume = window_text(launcher_control(hwnd, 314))
            assert volume.startswith(weights.drive), (volume, weights)
            resource_layout(hwnd)
            print(f"Selected volume: {volume} {resource(4)} / {resource(5)}")
            visible.clear()
            user.EnumWindows(count, 0)
            assert visible == [hwnd], "Resource sampling opened another visible window"
            assert not (home / "backend").exists(), "Resource sampling staged a Python bridge"
            click(110)  # 启动网关
            eventually(lambda: gateway_status() == 401, "Loopback gateway did not respond with HTTP 401")
            key = (home / "backend" / ".state" / "gateway.key").read_text(encoding="ascii")
            assert gateway_status(key) == 503
            assert not (home / "backend" / "launcher.py").exists(), "Gateway staged a Python bridge"

            user.SendMessageW(hwnd, 0x0010, 0, 0)
            assert user.IsWindow(hwnd) and process.poll() is None, "WM_CLOSE destroyed the window or exited"
            if has_shell_tray:
                assert not user.IsWindowVisible(hwnd), "Explorer tray present, but close did not hide the window"
                user.PostMessageW(hwnd, 0x8001, 0, 1 << 16 | 0x0400)  # v4 NIN_SELECT
                user.PostMessageW(hwnd, 0x8001, 1, 0x0202)  # legacy left mouse release
                eventually(lambda: user.IsWindowVisible(hwnd), "Tray callback did not reopen window")
                print("Tray: Explorer available; main window hidden and reopened")
            else:
                assert user.IsWindowVisible(hwnd), "Window was hidden on a desktop with no shell tray"
                assert "系统托盘不可用" in window_text(user.GetDlgItem(hwnd, 129))
                print("Tray: no Explorer tray on this desktop; window and explicit Exit remain available")
            assert gateway_status(key) == 503, "Gateway stopped after WM_CLOSE"
            second = subprocess.Popen([str(standalone)], env=env)
            assert second.wait(timeout=10) == 0
            assert user.FindWindowW("NativeStrataBasaltPreview", None) == hwnd
            click(103)  # 退出
            assert process.wait(timeout=15) == 0
            with socket.socket() as connection:
                result = connection.connect_ex(("127.0.0.1", 47834))
                assert result == errno.WSAECONNREFUSED, f"Expected gateway connection refused after exit, got {result}"
            assert all(hashlib.sha256(path.read_bytes()).digest() == data for path, data in signatures.items())
        finally:
            if process.poll() is None:
                process.kill()
                process.wait(timeout=5)
    print("PASS: AMD64 GUI, one window, exact binding, installed reuse, Python-free loopback and clean exit, single instance.")


if __name__ == "__main__":
    if sys.argv[1:] == ["--isolated-desktop"]:
        sys.exit(smoke_on_private_desktop())
    main()
