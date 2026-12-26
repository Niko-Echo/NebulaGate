"""Exercise the installed sandbox only. Interact exclusively with windows of our child."""
import ctypes as c
from ctypes import wintypes as w
import hashlib
import os
from pathlib import Path
import subprocess as sp
import sys
import time

root = Path(__file__).resolve().parents[1]
app = root / ".native-tmp/test-editions41/app"
assert Path(sys.argv[1]).resolve() == app
edition = sys.argv[2]
home = app.parent / ("user-" + edition)
home.mkdir()
env = dict(os.environ, USERPROFILE=str(home), LOCALAPPDATA=str(home), APPDATA=str(home),
           NEBULAGATE_MODELS_DIR=str(home / "models"), NATIVE_PREVIEW_STRATA_CONTROL=str(home / "control"),
           PATH=os.environ["SystemRoot"] + r"\System32", GOTELEMETRY="off",
           POWERSHELL_TELEMETRY_OPTOUT="1", POWERSHELL_UPDATECHECK="Off")
env.pop("NATIVE_PREVIEW_PYTHON", None)
if edition == "Lite":
    env["NATIVE_PREVIEW_PYTHON"] = str(home / "absent.exe")
payload = root / "dist" / edition
count = 0
for path in payload.rglob("*"):
    if path.is_file():
        installed = app / path.relative_to(payload)
        assert hashlib.sha256(path.read_bytes()).digest() == hashlib.sha256(installed.read_bytes()).digest(), path
        count += 1
print(edition, count, "payload files matched", flush=True)

user = c.WinDLL("user32")
callback = c.WINFUNCTYPE(w.BOOL, w.HWND, w.LPARAM)
seen = set()


@callback
def dialog_text(hwnd, _):
    text = c.create_unicode_buffer(1024)
    user.SendMessageW(hwnd, 0x000D, len(text), text)
    if "Python 3.12" in text.value and "NATIVE_PREVIEW_PYTHON" in text.value:
        seen.add("warning")
    return True


@callback
def inspect(hwnd, _):
    pid = w.DWORD()
    user.GetWindowThreadProcessId(hwnd, c.byref(pid))
    if pid.value != process.pid or not user.IsWindowVisible(hwnd):
        return True
    name = c.create_unicode_buffer(1024)
    user.GetClassNameW(hwnd, name, len(name))
    if name.value == "#32770":
        user.EnumChildWindows(hwnd, dialog_text, 0)
        if "warning" in seen:
            user.PostMessageW(hwnd, 0x0010, 0, 0)  # WM_CLOSE on this child's warning only
    elif name.value == "NativeStrataBasaltPreview":
        seen.add("UI")
    return True


process = sp.Popen([app / "NebulaGate.exe"], env=env, cwd=app)
try:
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline and process.poll() is None and "UI" not in seen:
        user.EnumWindows(inspect, 0)
        time.sleep(.1)
    print(edition, seen, flush=True)
    # The current launcher validates Python on first bridge use, not at startup.
    assert seen == {"UI"}
    if edition == "Lite":
        assert not (app / "python").exists() and not Path(env["NATIVE_PREVIEW_PYTHON"]).exists()
finally:
    process.terminate()
    process.wait()
if edition == "Full":
    def run(*args):
        return sp.check_output(args, env=env, cwd=home, timeout=40).decode().strip()

    py = app / "python/python.exe"
    print(run(py, "-V"))
    print(run(app / "tools/pwsh/pwsh.exe", "-NoProfile", "-Version"))
    print(run(app / "tools/go/bin/go.exe", "version"))
    print(run(py, "-I", "-B", "-c", "import ssl,sqlite3,ctypes,msvcrt,http.server,sys;print(sys.maxsize,ssl.OPENSSL_VERSION)"))
    for script in ("launcher.py", "preview_bridge.py"):
        assert "usage:" in run(py, "-E", "-s", "-X", "utf8", "-B", root / "cmd/nebulagate/bridge" / script, "--help")
    for command in ("python -V", "go version", "pwsh -Version"):
        output = run(os.environ["COMSPEC"], "/d", "/c", app / "Tools.cmd", "-Command", command)
        print("Tools:", output)
        assert any(v in output for v in ("3.12.10", "1.26.11", "7.6.11"))
