"""Private-desktop cache smoke with build-time replacements for all privileged calls."""

import ctypes
from ctypes import wintypes
from contextlib import ExitStack
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

from smoke_window import eventually, launcher_control, owner_pid, smoke_on_private_desktop, user, window_text


FIXTURE = r'''
func fixtureState() string {
    data, _ := os.ReadFile(os.Getenv("CACHE_SMOKE_STATE"))
    return string(data)
}

func fixtureInspect() cacheauth.Status {
    switch fixtureState() {
    case "staged": return cacheauth.Status{Staged: true}
    case "authorized": return cacheauth.Status{Staged: true, Authorized: true, CanRevoke: true}
    case "damaged": return cacheauth.Status{Staged: true, Damaged: true, CanRevoke: true}
    default: return cacheauth.Status{}
    }
}

func fixtureTask() (cacheauth.Result, error) {
    switch fixtureState() {
    case "authorized":
        time.Sleep(500 * time.Millisecond)
        return cacheauth.Completed, nil
    case "damaged":
        return cacheauth.Unverified, errors.New("fixture task damaged")
    default:
        return cacheauth.Unverified, cacheauth.ErrUnavailable
    }
}

func fixtureAdmin(_ uintptr, action string) error {
    var next string
    switch {
    case action == "grant" && fixtureState() == "staged": next = "authorized"
    case action == "revoke" && fixtureState() == "authorized": next = "staged"
    default: panic("unexpected administrator action")
    }
    return os.WriteFile(os.Getenv("CACHE_SMOKE_STATE"), []byte(next), 0600)
}
'''


MANUAL_FIXTURE = r'''
func fixtureOpen(s *systemPath, name string) (*os.File, error) {
    state, _ := os.ReadFile(os.Getenv("CACHE_SMOKE_STATE"))
    if string(state) == "portable" || string(state) == "staged" && name == manualEntry {
        return nil, os.ErrNotExist
    }
    f, err := os.Open(filepath.Join(filepath.Dir(os.Getenv("CACHE_SMOKE_STATE")), name))
    if err == nil {
        s.handles = append(s.handles, f)
    }
    return f, err
}

func fixtureTrace(event string) {
    f, err := os.OpenFile(os.Getenv("CACHE_SMOKE_TRACE"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
    if err != nil { panic(err) }
    defer f.Close()
    if _, err := fmt.Fprintln(f, event); err != nil { panic(err) }
}

func fixtureLaunch(window uintptr, entry *os.File, params string) (windows.Handle, error) {
    return fixtureConsent(window, entry, params, "clean-once ")
}

func fixtureProvisionLaunch(window uintptr, entry *os.File, params string) (windows.Handle, error) {
    if filepath.Base(entry.Name()) != provisioner { panic("wrong deployment entry") }
    return fixtureConsent(window, entry, params, "deploy ")
}

func fixtureConsent(window uintptr, entry *os.File, params, prefix string) (windows.Handle, error) {
    console, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow").Call()
    permit, ok := strings.CutPrefix(params, prefix)
    if window == 0 || console != 0 || !ok || permitRemaining(permit, ticks()) == 0 {
        panic("elevation called outside the expected ordinary GUI route")
    }
    fixtureTrace("prompt " + filepath.Base(entry.Name()))
    // Wait for the simulated consent response while the real UI is busy.
    for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
        response, _ := os.ReadFile(os.Getenv("CACHE_SMOKE_RESPONSE"))
        switch string(response) {
        case "":
            continue
        case "cancel":
            return 0, windows.ERROR_CANCELLED
        default:
            return windows.CreateEvent(nil, 0, 0, nil)
        }
    }
    panic("no simulated consent decision")
}

func fixtureProvisionWait(_ windows.Handle, budget uint32) (uint32, error) {
    if budget == 0 || budget > uint32(approvalBudget.Milliseconds()) { panic("unbounded deployment") }
    response, _ := os.ReadFile(os.Getenv("CACHE_SMOKE_RESPONSE"))
    switch string(response) {
    case "deploy-ok":
        if err := os.WriteFile(os.Getenv("CACHE_SMOKE_STATE"), []byte("staged"), 0600); err != nil {
            panic(err)
        }
        return 0, nil
    case "deploy-bad-hash":
        return 0, nil
    case "deploy-fail":
        return 1, nil
    case "deploy-timeout":
        return 0, os.ErrDeadlineExceeded
    case "deploy-expired":
        return uint32(windows.ERROR_TIMEOUT), nil
    default:
        panic("unexpected deployment response")
    }
}

func fixtureWait(_ windows.Handle, _ uint32) (uint32, error) {
    response, _ := os.ReadFile(os.Getenv("CACHE_SMOKE_RESPONSE"))
    switch string(response) {
    case "complete":
        result := executeWithinPermit(0, time.Now, time.Now().Add(time.Second), func() bool { return true },
            func() (func(), bool) { return func() {}, true },
            func(class uintptr, _ unsafe.Pointer, _ uintptr) int32 {
                fixtureTrace(fmt.Sprintf("policy %d", class))
                return 0
            })
        return uint32(result), nil
    case "busy": return uint32(GuardBusy), nil
    case "timeout": return 0, os.ErrDeadlineExceeded
    default: panic("unexpected smoke response")
    }
}
'''


def build_fixture(root, temp):
    original = root / "cache_windows.go"
    source = original.read_text(encoding="utf-8")
    for old, new in (
        ("cacheauth.Inspect()", "fixtureInspect()"),
        ("cacheauth.Run", "fixtureTask"),
        ("cacheauth.RequestAdmin(hwnd, action)", "fixtureAdmin(hwnd, action)"),
    ):
        assert old in source
        source = source.replace(old, new)
    replacement = temp / original.name
    replacement.write_text(source + FIXTURE, encoding="utf-8")
    manual = root / "internal/cacheauth/manual_windows.go"
    source = manual.read_text(encoding="utf-8")
    for old, new in (
        ('"os"', '"os"\n"path/filepath"\n"strings"\n"unsafe"'),
        ("s, err := systemPaths()\n\t\tif err != nil {\n\t\t\treturn 0, err\n\t\t}", "s := &systemPath{}"),
        ("trustedManualEntry(s, trustedAdminEntry)", "trustedManualEntry(s, fixtureOpen)"),
        ("return launchTrusted(window, staged,", "return fixtureLaunch(window, staged,"),
        ("code, err := waitAdmin(process,", "code, err := fixtureWait(process,"),
    ):
        assert source.count(old) == 1
        source = source.replace(old, new)
    manual_replacement = temp / manual.name
    manual_replacement.write_text(source + MANUAL_FIXTURE, encoding="utf-8")
    provision = root / "internal/cacheauth/provision_windows.go"
    source = provision.read_text(encoding="utf-8")
    for old, new, count in (
        ("s, err := systemPaths()\n\t\tif err != nil {\n\t\t\treturn 0, err\n\t\t}", "s := &systemPath{}", 1),
        ("s, err := systemPaths()\n\tif err != nil {\n\t\treturn err\n\t}", "s := &systemPath{}", 1),
        ("trustedAdminEntry(s,", "fixtureOpen(s,", 2),
        ("return launchTrusted(window, entry,", "return fixtureProvisionLaunch(window, entry,", 1),
        ("code, err := waitAdmin(process,", "code, err := fixtureProvisionWait(process,", 1),
    ):
        assert source.count(old) == count
        source = source.replace(old, new)
    provision_replacement = temp / provision.name
    provision_replacement.write_text(source, encoding="utf-8")
    overlay = temp / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(original): str(replacement), str(manual): str(manual_replacement),
                                               str(provision): str(provision_replacement)}}), encoding="utf-8")
    exe = temp / "NativeLauncher.exe"
    flags = "-H windowsgui"
    for symbol in ("provisionerSHA256", "provisionedSHA256"):
        flags += f" -X native-launcher/internal/cacheauth.{symbol}={hashlib.sha256(b'').hexdigest()}"
    subprocess.run([root.parent / "toolchain/go/bin/go.exe", "build", "-overlay", overlay,
                    "-ldflags", flags, "-o", exe, "./cmd/nebulagate"], cwd=root, check=True,
                   env={**os.environ, "GOPROXY": "off", "GOTOOLCHAIN": "local"},
                   creationflags=subprocess.CREATE_NO_WINDOW)
    return exe


def main():
    root = Path(__file__).resolve().parent.parent
    user.SetProcessDPIAware()
    with tempfile.TemporaryDirectory(prefix="native-cache-smoke-") as directory:
        temp = Path(directory)
        exe = build_fixture(root, temp)
        response = temp / "response.txt"
        state = temp / "state.txt"
        trace = temp / "trace.txt"
        (temp / "CacheManual.exe").touch()  # markers only; neither file can run
        deployer = temp / "CacheDeployV2.exe"
        provisioner = temp / "CacheProvisionV1.exe"
        deployer.touch()
        provisioner.touch()
        trace.touch()
        fixture_env = {**os.environ, "LOCALAPPDATA": directory, "CACHE_SMOKE_TRACE": str(trace),
                       "CACHE_SMOKE_RESPONSE": str(response), "CACHE_SMOKE_STATE": str(state)}
        home = temp / "NativeLauncherPreview"
        bridge = home / "backend"
        setting = bridge / ".state/cache-auto.json"
        after_setting = bridge / ".state/cache-after.json"
        cls = "NativeStrataBasaltPreview"
        assert not user.FindWindowW(cls, None)

        def open_window(python, children):
            process = subprocess.Popen([exe], env={
                **fixture_env, "NATIVE_PREVIEW_PYTHON": str(python),
            })

            def cleanup():
                if process.poll() is None:
                    process.kill()
                    process.wait(timeout=5)

            children.callback(cleanup)

            def find():
                hwnd = user.FindWindowW(cls, None)
                return hwnd if hwnd and owner_pid(hwnd) == process.pid and user.IsWindowVisible(hwnd) else None

            hwnd = eventually(find, "Launcher window did not open")

            def control(id):
                return launcher_control(hwnd, id)

            def click(id):
                user.SendMessageW(control(id), 0x00F5, 0, 0)

            def text(id):
                return window_text(control(id))

            def enabled(id):
                return user.IsWindowEnabled(control(id))

            click(102)
            eventually(lambda: enabled(130) and user.IsWindowVisible(control(130)), "Settings actions not ready")
            assert text(130) == "立即清理"
            return process, hwnd, click, text, enabled

        def close_window(process, hwnd, click):
            assert owner_pid(hwnd) == process.pid
            click(103)
            assert process.wait(timeout=10) == 0

        def assert_unavailable(text, enabled):
            assert text(138) == "部署组件" and enabled(138)
            assert "未部署持久授权组件" in text(234)

        user.GetLastActivePopup.argtypes = (wintypes.HWND,)
        user.GetLastActivePopup.restype = wintypes.HWND
        def events():
            return trace.read_text(encoding="ascii").splitlines()

        def decide(hwnd, click, text, enabled, button, sample, expected, entry):
            response.unlink(missing_ok=True)
            before = events()
            click(button)
            prompt = before + [f"prompt {entry}"]
            eventually(lambda: events() == prompt, "Expected exactly one simulated UAC")
            assert user.GetLastActivePopup(hwnd) == hwnd, "Cleanup opened an application dialog"
            assert "正在检查内存清理条件" in text(133) and text(137) == text(133)
            assert not any(enabled(id) for id in (130, 131, 132, 134, 135))
            response.write_text(sample, encoding="ascii")
            eventually(lambda: enabled(button), "Cleanup did not finish")
            assert all(part in text(133) for part in expected), text(133)
            assert text(137) == text(133)
            policy = ["policy 80", "policy 81", "policy 80"] if sample == "complete" else []
            assert events() == prompt + policy

        def automatic(outcome):
            before = events()
            result = subprocess.run([exe, "--cache-client-v1"], env=fixture_env,
                                    capture_output=True, text=True, check=True, timeout=10)
            assert json.loads(result.stdout)["outcome"] == outcome
            assert events() == before, "Automatic client entered the UAC path"

        # A real Python interpreter is used only for the settings protocol.
        with ExitStack() as children:
            process, hwnd, click, text, enabled = open_window(sys.executable, children)
            assert text(131) == "加载前清理：关" and text(132) == "卸载后清理：关" and not bridge.exists()
            assert_unavailable(text, enabled)
            click(131)
            eventually(lambda: enabled(131) and text(131) == "加载前清理：开", f"Setting not saved: {text(133)}")
            assert setting.read_text(encoding="utf-8").strip() == "true"
            assert_unavailable(text, enabled)
            assert events() == []
            # The after-unload switch is independent: same bridge protocol and
            # echo, its own setting file, and its own saved-status wording.
            click(132)
            eventually(lambda: enabled(132) and text(132) == "卸载后清理：开", f"After setting not saved: {text(133)}")
            assert "卸载后清理由监督进程执行" in text(133)
            assert after_setting.read_text(encoding="utf-8").strip() == "true"
            click(132)
            eventually(lambda: enabled(132) and text(132) == "卸载后清理：关", f"After setting not cleared: {text(133)}")
            assert after_setting.read_text(encoding="utf-8").strip() == "false"
            assert_unavailable(text, enabled)
            assert events() == []
            automatic("skipped")
            for button, other_page in ((130, None), (135, 100)):
                if other_page:
                    click(other_page)
                    assert text(button) == "立即清理"
                decide(hwnd, click, text, enabled, button, "complete", ("内存清理完成",), "CacheManual.exe")
                decide(hwnd, click, text, enabled, button, "cancel", ("已取消清理",), "CacheManual.exe")
                assert_unavailable(text, enabled)
                assert not state.exists(), "One-time cleanup changed persistent state"
            click(102)
            state.write_text("portable", encoding="ascii")
            before = events()
            click(130)
            eventually(lambda: enabled(130), "Portable cleanup did not return")
            assert "缺少单次清理入口" in text(133) and events() == before
            assert user.GetLastActivePopup(hwnd) == hwnd
            click(138)
            eventually(lambda: enabled(138), "Missing deployment entry did not return")
            assert "缺少受保护的部署入口" in text(133) and events() == before
            state.unlink()
            close_window(process, hwnd, click)

            run = "a" * 32
            (setting.parent / run).mkdir()
            (setting.parent / "active.json").write_text(json.dumps({"run": run}), encoding="utf-8")
            (setting.parent / run / "cache-cleanup.json").write_text(json.dumps({
                "outcome": "skipped", "reason": "protected cache authorization is unavailable",
                "available_before_bytes": 1048576, "available_after_bytes": 2097152, "observed_delta_bytes": 1048576,
            }), encoding="utf-8")
            process, hwnd, click, text, enabled = open_window(sys.executable, children)
            assert text(131) == "加载前清理：开"
            assert_unavailable(text, enabled)
            eventually(lambda: "尚无持久授权" in text(133), "Persisted skip was not shown")
            assert "MiB" not in text(133) and text(137) == text(133)
            # The supervisor's after-unload report is shown once per run, next
            # to the pre-load report, with the mapped reason text.
            (setting.parent / run / "cache-after.json").write_text(json.dumps({
                "outcome": "skipped", "reason": "already cleaned after unload",
            }), encoding="utf-8")
            eventually(lambda: "卸载后 · 未执行清理 · 卸载后已清理" in text(133), "After report was not shown")
            assert "MiB" not in text(133) and text(137) == text(133)
            click(131)
            eventually(lambda: enabled(131) and text(131) == "加载前清理：关", f"Setting not cleared: {text(133)}")
            assert setting.read_text(encoding="utf-8").strip() == "false"
            assert_unavailable(text, enabled)
            close_window(process, hwnd, click)
            (setting.parent / "active.json").unlink()

            process, hwnd, click, text, enabled = open_window(temp / "missing-python.exe", children)
            assert_unavailable(text, enabled)
            before = events()
            provisioner.write_bytes(b"wrong entry")
            click(138)
            eventually(lambda: enabled(138), "Entry hash failure did not return")
            assert "组件部署失败" in text(133) and "SHA-256" in text(133) and events() == before
            provisioner.write_bytes(b"")
            for sample, expected in (
                ("cancel", "部署已取消"),
                ("deploy-fail", "组件部署失败"),
                ("deploy-timeout", "部署超时"),
                ("deploy-expired", "部署超时"),
                ("deploy-bad-hash", "SHA-256"),
                ("deploy-ok", "组件部署完成"),
            ):
                if sample == "deploy-bad-hash":
                    deployer.write_bytes(b"wrong payload")
                response.unlink(missing_ok=True)
                prompt = events() + ["prompt CacheProvisionV1.exe"]
                click(138)
                eventually(lambda: events() == prompt, "Expected exactly one deployment UAC request")
                assert "等待 Windows 管理员确认" in text(133) and not enabled(138)
                assert user.GetLastActivePopup(hwnd) == hwnd
                response.write_text(sample, encoding="ascii")
                eventually(lambda: enabled(138), "Deployment did not return")
                assert expected in text(133), text(133)
                assert events() == prompt
                if sample != "deploy-ok":
                    assert_unavailable(text, enabled)
                    assert not state.exists()
                if sample == "deploy-bad-hash":
                    deployer.write_bytes(b"")
            assert text(138) == "持久授权" and enabled(138)
            assert state.read_text(encoding="ascii") == "staged"
            automatic("skipped")
            cases = [
                ("complete", ("内存清理完成", "未取得完整")),
                ("cancel", ("已取消清理", "未同意 Windows 管理员权限请求")),
                ("busy", ("未执行清理", "托管模型正在运行或启动")),
                ("timeout", ("管理员清理未及时返回", "无法确认完成")),
            ]
            for sample, expected in cases:
                decide(hwnd, click, text, enabled, 130, sample, expected, "CacheDeployV2.exe")
            click(138)
            eventually(lambda: enabled(138) and text(138) == "撤销授权", "Grant was not rendered")
            before = events()
            automatic("completed")
            click(130)
            eventually(lambda: enabled(130) and "内存清理完成" in text(133), "Task route did not return")
            assert events() == before, "Valid authorization entered the UAC path"
            click(138)
            eventually(lambda: enabled(138) and text(138) == "持久授权", "Revoke was not rendered")
            state.write_text("damaged", encoding="ascii")
            click(100)
            click(102)
            assert "损坏或无法验证" in text(234)
            click(130)
            eventually(lambda: enabled(130), "Damaged authorization did not return")
            assert "损坏或无法验证" in text(133)
            close_window(process, hwnd, click)
    print("PASS: private desktop; one-click deployment success, denial, errors, expiry, hash checks, and separate grant; single-use, automatic, persistent, portable and legacy cleanup routes verified.")


if __name__ == "__main__":
    if sys.argv[1:] == ["--isolated-desktop"]:
        sys.exit(smoke_on_private_desktop(__file__))
    # Avoid using the default desktop when invoked without the private-desktop launcher.
    user.GetThreadDesktop.argtypes = (wintypes.DWORD,)
    user.GetThreadDesktop.restype = wintypes.HANDLE
    user.GetUserObjectInformationW.argtypes = (wintypes.HANDLE, ctypes.c_int, ctypes.c_void_p,
                                               wintypes.DWORD, ctypes.POINTER(wintypes.DWORD))
    desktop = user.GetThreadDesktop(ctypes.windll.kernel32.GetCurrentThreadId())
    name = ctypes.create_unicode_buffer(256)
    if not user.GetUserObjectInformationW(desktop, 2, name, ctypes.sizeof(name), None) or not name.value.startswith("NativeLauncherSmoke-"):
        sys.exit("Use --isolated-desktop")
    main()
