"""Exercise the GUI and real supervisor with an authenticated fake Strata server."""

import ctypes
from ctypes import wintypes
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

from smoke_window import eventually, launcher_control, owner_pid, resource_layout, smoke_on_private_desktop, user, window_text


FAKE_SERVER = '''
import argparse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import time


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", type=Path)
    parser.add_argument("--ready-file", type=Path)
    args, _ = parser.parse_known_args()
    config = json.loads(args.config.read_text(encoding="utf-8"))
    with open(os.environ["HOME_SMOKE_STARTS"], "a", encoding="utf-8") as log:
        log.write(json.dumps(config) + "\\n")
    if "--fixture-cancel" in config["args"]:
        while True:
            time.sleep(0.1)
    time.sleep(0.6)

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            expected = "Bearer " + os.environ["STRATA_API_KEY"]
            if self.path != "/v1/models" or self.headers.get("Authorization") != expected:
                self.send_error(401)
                return
            name = "wrong-name" if "--fixture-fail" in config["args"] else config["model_name"]
            body = json.dumps({"data": [{"id": name}]}).encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        args.ready_file.write_text(json.dumps({"port": server.server_port}), encoding="utf-8")
        server.serve_forever()
'''


def smoke(temp, exe, env, state, sources, engines, starts):
    def launch():
        process = subprocess.Popen([str(exe)], env=env)
        children.append(process)

        def find_window():
            hwnd = user.FindWindowW("NativeStrataBasaltPreview", None)
            return hwnd if hwnd and owner_pid(hwnd) == process.pid and user.IsWindowVisible(hwnd) else None

        hwnd = eventually(find_window, "Launcher did not appear")
        eventually(lambda: enabled(hwnd, 134) and "已扫描本机组件" in text(hwnd, 129), "Initial scan did not finish")
        return process, hwnd

    def ctrl(hwnd, id):
        return launcher_control(hwnd, id)

    def text(hwnd, id):
        return window_text(ctrl(hwnd, id))

    def enabled(hwnd, id):
        return user.IsWindowEnabled(ctrl(hwnd, id))

    def click(hwnd, id):
        assert enabled(hwnd, id)
        user.PostMessageW(hwnd, 0x0111, id, ctrl(hwnd, id))

    def modal(hwnd, reply, expected):
        def find():
            matches = []

            @ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HWND, wintypes.LPARAM)
            def callback(window, unused):
                if window != hwnd and user.IsWindowVisible(window) and owner_pid(window) == owner_pid(hwnd):
                    matches.append(window)
                return True

            user.EnumWindows(callback, 0)
            return matches[0] if matches else None

        dialog = eventually(find, f"Expected dialog: {expected}")
        labels = []
        child_callback = ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HWND, wintypes.LPARAM)

        @child_callback
        def label(child, unused):
            labels.append(window_text(child))
            return True

        user.EnumChildWindows.argtypes = (wintypes.HWND, child_callback, wintypes.LPARAM)
        user.EnumChildWindows(dialog, label, 0)
        assert any(expected in value for value in labels), labels
        if reply == 1:
            user.PostMessageW(dialog, 0x0010, 0, 0)  # Dismiss the one-button error message.
        else:
            user.PostMessageW(ctrl(dialog, reply), 0x00F5, 0, 0)
        eventually(lambda: not user.IsWindowVisible(dialog), f"Dialog did not close: {expected}")

    def select(hwnd, row):
        click(hwnd, 101)
        models = ctrl(hwnd, 116)
        eventually(lambda: user.IsWindowVisible(models), "Model library did not open")
        user.SendMessageW(models, 0x0186, row, 0)
        user.SendMessageW(hwnd, 0x0111, (1 << 16) | 116, models)
        assert enabled(hwnd, 123)

    def start(hwnd, row, reply=6):
        select(hwnd, row)
        click(hwnd, 123)
        modal(hwnd, reply, "加载 ")

    def stop(hwnd):
        click(hwnd, 107)
        eventually(lambda: enabled(hwnd, 134), "Model did not unload")

    def exit_app(process, hwnd):
        click(hwnd, 103)
        assert process.wait(timeout=15) == 0

    def read_starts():
        return [json.loads(line) for line in starts.read_text(encoding="utf-8").splitlines()] if starts.exists() else []

    def current_run():
        return state / json.loads((state / "active.json").read_text())["run"]

    ready = state / "last-ready.json"
    weights = temp / "fake.gguf"
    library = state.parents[1] / "models.json"
    originals = {p: hashlib.sha256(p.read_bytes()).digest() for p in [*sources, weights, library]}
    children = []
    try:
        process, hwnd = launch()
        resource_layout(hwnd)
        assert text(hwnd, 134) == "一键加载"
        click(hwnd, 134)
        eventually(lambda: user.IsWindowVisible(ctrl(hwnd, 116)), "First load did not guide to library")
        assert not starts.exists() and not ready.exists()
        start(hwnd, 0, reply=7)
        assert not starts.exists() and not ready.exists()
        start(hwnd, 0)
        try:
            eventually(lambda: ready.exists() and enabled(hwnd, 107), "Ready snapshot was not published")
        except AssertionError:
            # A model that is already running holds the guard mutex for its
            # whole lifetime, so this instance cannot start a second model.
            # Report each run's recorded reason instead of failing silently.
            for status in sorted(state.glob("*/status.json")):
                print("run status:", status.parent.name, status.read_text(encoding="utf-8"))
            raise
        original_snapshot = ready.read_bytes()
        record = json.loads(original_snapshot)
        assert record["name"] == "Success fixture" and record["version"] == "0.1.74"
        assert record["config"]["args"] == [f"--model={weights}", "--fixture-original"]
        assert not {"cwd", "log", "port", "_native_launch"} & record["config"].keys()
        click(hwnd, 100)
        eventually(lambda: "Success fixture" in text(hwnd, 136), "Home did not show last ready")
        assert not enabled(hwnd, 134)
        stop(hwnd)

        start(hwnd, 1)
        modal(hwnd, 1, "Configured model was absent")
        assert ready.read_bytes() == original_snapshot and len(read_starts()) == 2
        start(hwnd, 2)
        eventually(lambda: len(read_starts()) == 3, "Cancel fixture never reached the supervisor worker")
        subprocess.run([sys.executable, "-B", state.parent / "launcher.py", "stop"],
                       check=True, env=env, capture_output=True, timeout=25)
        modal(hwnd, 1, "Server stopped before start completed")
        assert ready.read_bytes() == original_snapshot
        exit_app(process, hwnd)
        assert all(hashlib.sha256(p.read_bytes()).digest() == value for p, value in originals.items())

        # Simulate a user edit, and keep the library selection on a different version.
        source_bytes = sources[0].read_bytes()
        sources[0].write_text('{"changed":"do not read this instead of the snapshot"}', encoding="utf-8")
        process, hwnd = launch()
        select(hwnd, 1)
        click(hwnd, 100)
        eventually(lambda: "0.1.74" in text(hwnd, 136), "Restart did not restore the default")
        click(hwnd, 134)
        eventually(lambda: not enabled(hwnd, 135), "Quick load did not enter busy state")
        for _ in range(4):
            user.PostMessageW(hwnd, 0x0111, 134, ctrl(hwnd, 134))
        eventually(lambda: len(read_starts()) == 4 and enabled(hwnd, 107), "Quick load did not finish without confirmation")
        assert not enabled(hwnd, 134)
        assert read_starts()[0]["args"] == read_starts()[-1]["args"]
        assert read_starts()[-1]["exe"] == str(engines[0] / "strata.exe")
        assert json.loads(ready.read_bytes())["run"] == current_run().name
        stop(hwnd)

        sources[0].rename(sources[0].with_suffix(".moved"))
        click(hwnd, 134)
        modal(hwnd, 1, "上次的配置已移动或不可用")
        sources[0].write_bytes(source_bytes)
        click(hwnd, 100)
        engines[0].rename(temp / "missing-engine")
        click(hwnd, 102)
        eventually(lambda: user.IsWindowVisible(ctrl(hwnd, 126)), "Settings did not open")
        click(hwnd, 126)
        eventually(lambda: "已重新扫描" in text(hwnd, 129), "Engine scan did not finish")
        click(hwnd, 100)
        click(hwnd, 134)
        eventually(lambda: "缺少上次使用的 Strata q4-lite 0.1.74" in text(hwnd, 129), "Missing exact version not reported")
        assert user.IsWindowVisible(ctrl(hwnd, 126)) and len(read_starts()) == 4
        exit_app(process, hwnd)
        assert all(hashlib.sha256(p.read_bytes()).digest() == value for p, value in originals.items())
    finally:
        # Only stop a supervisor in this smoke's unique temporary directory.
        if (state / "active.json").exists():
            subprocess.run([sys.executable, "-B", state.parent / "launcher.py", "stop"],
                           env=env, capture_output=True, timeout=25)
        for process in children:
            if process.poll() is None:
                process.kill()
                process.wait(timeout=5)


def main():
    root = Path(__file__).resolve().parent.parent
    user.SetProcessDPIAware()
    user.GetThreadDesktop.restype = wintypes.HANDLE
    user.GetUserObjectInformationW.argtypes = (wintypes.HANDLE, ctypes.c_int, ctypes.c_void_p,
                                               wintypes.DWORD, ctypes.POINTER(wintypes.DWORD))
    desktop = user.GetThreadDesktop(ctypes.windll.kernel32.GetCurrentThreadId())
    name = ctypes.create_unicode_buffer(256)
    if not user.GetUserObjectInformationW(desktop, 2, name, ctypes.sizeof(name), None) or not name.value.startswith("NativeLauncherSmoke-"):
        sys.exit("Use --isolated-desktop")
    with tempfile.TemporaryDirectory(prefix="native-home-actions-") as tmp:
        temp = Path(tmp)
        exe = temp / "NativeLauncher.exe"
        shutil.copyfile(root / "dist" / exe.name, exe)
        control = temp / "control"
        (control / "serve").mkdir(parents=True)
        (control / "serve" / "server.py").write_text(FAKE_SERVER, encoding="utf-8")
        home = temp / "NativeLauncherPreview"
        state = home / "backend" / ".state"
        state.mkdir(parents=True)
        # An older stopped/cancelled run has no durable proof of readiness or exact version.
        old = state / ("a" * 32)
        old.mkdir()
        (old / "status.json").write_text('{"phase":"stopped","forced":false}', encoding="utf-8")
        (old / "launch.json").write_text('{"preset":{"model_name":"Legacy"},"server_root":"","timeout":150}', encoding="utf-8")
        (state / "active.json").write_text(json.dumps({"run": old.name}), encoding="utf-8")
        (temp / "fake.gguf").write_bytes(b"not a model")
        engines = []
        for version in ("0.1.74", "0.1.77"):
            engine = temp / f"engine-{version}"
            engine.mkdir()
            manifest = {"id": "strata-q4-lite", "version": version, "platform": "windows-x86_64",
                        "backend": "cuda", "variant": "cuda13"}
            (engine / "engine-component.json").write_text(json.dumps(manifest), encoding="utf-8")
            for filename in ("strata.exe", "strata-q4-lite.exe", "cublas64_13.dll", "cublasLt64_13.dll"):
                (engine / filename).write_bytes(b"fixture metadata only; never executed")
            engines.append(engine)
        models, sources = [], []
        for index, (name, flag) in enumerate((("Success fixture", "--fixture-original"),
                                               ("Failure fixture", "--fixture-fail"),
                                               ("Cancel fixture", "--fixture-cancel"))):
            path = temp / f"model-{index}.json"
            path.write_text(json.dumps({"model_name": name, "exe": "component:strata-q4-lite",
                                        "args": ["--model=fake.gguf", flag]}), encoding="utf-8")
            models.append({"Name": name, "Source": str(path), "Engine": "strata",
                           "Version": "0.1.74" if index == 0 else "0.1.77"})
            sources.append(path)
        (home / "models.json").write_text(json.dumps({"Models": models}), encoding="utf-8")
        starts = temp / "starts.jsonl"
        env = {**os.environ, "LOCALAPPDATA": tmp, "NATIVE_PREVIEW_PYTHON": sys.executable,
               "NATIVE_PREVIEW_STRATA_CONTROL": str(control),
               "NATIVE_PREVIEW_STRATA_ROOTS": os.pathsep.join(map(str, engines)),
               "HOME_SMOKE_STARTS": str(starts)}
        smoke(temp, exe, env, state, sources, engines, starts)
    print("PASS: private desktop; first load, readiness, failure, cancellation, restart, exact replay and no duplicate worker.")


if __name__ == "__main__":
    if sys.argv[1:] == ["--isolated-desktop"]:
        sys.exit(smoke_on_private_desktop(__file__))
    main()
