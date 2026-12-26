"""Local Strata and Basalt HTTP server lifecycle CLI."""

import argparse
from contextlib import contextmanager, ExitStack
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import math
import ntpath
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import stat
import subprocess
import sys
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parent))
from game_watch import GameWatch, exe_path

if sys.platform == "win32":
    from winjob import Job, enable_console_interrupts, try_lock


sys.modules.setdefault('launcher', sys.modules[__name__])
SCRIPT = Path(__file__).resolve()
STATE = SCRIPT.parent / ".state"
PACKAGE_ROOT = SCRIPT.parent.parent
BUNDLED_PYTHON = PACKAGE_ROOT / "python" / "python.exe"
HOST = "127.0.0.1"
GATEWAY_PORT = 47833
SHARE_EXE = SCRIPT.parent / "share" / "launcher-share.exe"
SHARE_GRACE = 7
STOP_GRACE = 10
CONFIG_FIELDS = {
    "exe", "args", "tokenizer", "model_name", "arch", "lib_dirs",
    "drafting", "effort", "thinking", "qwen4_mtp_mode", "qwen4_mtp_spec", "gpu",
}
WEIGHT_FLAGS = {"--pack", "--native", "--native-dense-gguf", "--ple-gguf"}
PATH_FLAGS = WEIGHT_FLAGS | {"--expert-profile", "--mtp"}


class LauncherError(Exception):
    pass


def read_json(path):
    return json.loads(path.read_text(encoding="utf-8-sig"))


def write_bytes(path, data):
    temporary = path.with_suffix(path.suffix + ".tmp")
    try:
        temporary.write_bytes(data)
        # Windows readers can briefly prevent a rename over an open file.
        for attempt in range(20):
            try:
                temporary.replace(path)
                return
            except PermissionError:
                if attempt == 19:
                    raise
                time.sleep(0.025)
    finally:
        temporary.unlink(missing_ok=True)


def write_json(path, data):
    write_bytes(path, json.dumps(data, indent=2).encode("utf-8"))


def import_config(source, engine_override):
    original = read_json(source)
    if not isinstance(original, dict):
        raise LauncherError("Strata config must be a JSON object.")

    def path_value(value, base):
        if not isinstance(value, str) or not value.strip() or "\0" in value:
            raise LauncherError("Invalid path in Strata config.")
        path = Path(value)
        if not path.is_absolute() and (path.drive or path.root):
            raise LauncherError("Use full paths instead of drive- or root-relative paths.")
        return str(path if path.is_absolute() else base / path)

    config = {field: original[field] for field in CONFIG_FIELDS if field in original}
    model = config.get("model_name")
    args = config.get("args")
    if not isinstance(model, str) or not model.strip():
        raise LauncherError("Strata config needs a model_name.")
    if not isinstance(args, list) or any(not isinstance(arg, str) or "\0" in arg for arg in args):
        raise LauncherError("Strata config needs args as a list of strings.")
    engine_cwd = Path(path_value(original.get("cwd", "."), source.parent))
    if engine_override is None:
        config["exe"] = path_value(config.get("exe"), engine_cwd)
    else:
        config["exe"] = path_value(engine_override, Path.cwd())
    if config.get("tokenizer") is not None:
        config["tokenizer"] = path_value(config["tokenizer"], engine_cwd)
    if "lib_dirs" in config:
        if not isinstance(config["lib_dirs"], list):
            raise LauncherError("lib_dirs must be a list.")
        config["lib_dirs"] = [path_value(path, engine_cwd) for path in config["lib_dirs"]]
    normalized = []
    remaining = iter(args)
    for arg in remaining:
        flag, equals, value = arg.partition("=")
        if flag in PATH_FLAGS:
            value = value if equals else next(remaining, None)
            if value is None or value.startswith("--"):
                raise LauncherError(f"Missing path for {flag}.")
            path = path_value(value, engine_cwd)
            normalized.extend([flag + equals + path] if equals else [flag, path])
        else:
            normalized.append(arg)
    config["args"] = normalized
    return config


def import_basalt(source, install_root, engine_override):
    root = install_root.resolve() if install_root else source.parent
    exe = Path(engine_override).resolve() if engine_override else root / "bin" / "basalt.exe"
    if not source.is_file() or not root.is_dir() or not exe.is_file():
        raise LauncherError("Basalt import requires an existing config, install root, and executable.")
    return {"backend": "basalt", "source": str(source), "root": str(root), "exe": str(exe)}


def load_preset(source, backend, install_root, exe):
    source = source.resolve()
    if backend == "basalt":
        return import_basalt(source, install_root, exe)
    if install_root is not None:
        raise LauncherError("--install-root is only for Basalt.")
    return import_config(source, exe)


def basalt_name(key):
    return key.strip().lower().replace("_", "-").removeprefix("--")


def basalt_config(source):
    config = read_json(source)
    version = config.get("version", 2) if isinstance(config, dict) else None
    if type(version) is not int or version != 2:
        raise LauncherError("Basalt requires a version 2 JSON config.")
    if config.keys() - {"version", "models", "server", "engine"}:
        raise LauncherError("Unexpected top-level setting in Basalt config.")
    models = config.get("models")
    if not isinstance(models, list) or not models or any(
        not isinstance(model, dict) or not isinstance(model.get("model"), str)
        or not model["model"].strip() for model in models
    ):
        raise LauncherError("Basalt config needs at least one model entry, each with a model path.")

    def absolute(value):
        if not isinstance(value, str) or "\0" in value:
            raise LauncherError("Invalid path in Basalt config.")
        if not value:
            return value
        path = Path(os.path.expanduser(value))
        if not path.is_absolute() and (path.drive or path.root):
            raise LauncherError("Use full paths instead of drive- or root-relative paths.")
        return str(source.parent / path)

    server = config.setdefault("server", {})
    for section in (server, config.get("engine", {}), *models):
        if not isinstance(section, dict):
            raise LauncherError("Invalid section in Basalt config.")
        for key, value in section.items():
            name = basalt_name(key)
            if name.replace("-", "").startswith("apikey"):
                raise LauncherError("Basalt config must not contain API key settings.")
            # These are the paths Basalt 0.7 resolves against the config file.
            if name in {"model", "tokenizer", "image-dir"}:
                section[key] = [absolute(item) for item in value] if isinstance(value, list) else absolute(value)
    for model in models:
        if "alias" in model and (not isinstance(model["alias"], str) or not model["alias"].strip()):
            raise LauncherError("A Basalt alias must be a nonempty string.")
    config["server"] = {
        key: value for key, value in server.items() if basalt_name(key) not in {"host", "port", "open"}
    }
    return config


def key_for(path):
    key = path.read_text(encoding="ascii")
    if len(key) != 43 or any(
        char not in "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_" for char in key
    ):
        raise LauncherError("Launcher key file is invalid.")
    return key


def active_run():
    try:
        run_id = read_json(STATE / "active.json")["run"]
    except FileNotFoundError:
        return None
    if not isinstance(run_id, str) or len(run_id) != 32 or any(
        char not in "0123456789abcdef" for char in run_id
    ):
        raise LauncherError("Invalid launcher run record.")
    return STATE / run_id


def is_live(run, *, read_only=False):
    if run is None:
        return False
    with try_lock(run / "live.lock", shared=True, read_only=read_only) as acquired:
        return not acquired


@contextmanager
def control_lock():
    deadline = time.monotonic() + 5
    while True:
        with try_lock(STATE / "control.lock") as locked:
            if locked:
                yield
                return
        if time.monotonic() >= deadline:
            raise LauncherError("Launcher is busy.")
        time.sleep(0.025)


def manual_activity():
    try:
        return read_json(STATE / "activity.json")
    except FileNotFoundError:
        return None


def mark_manual_activity():
    write_json(STATE / "activity.json", secrets.token_hex(16))


def request_stop(run):
    (run / "stop").touch()


def cancel_pending_resume():
    """Called with the control lock held; preempt only an automatic startup."""
    mark_manual_activity()
    run = active_run()
    if (is_live(run) and (run / "resume.json").exists()
            and read_json(run / "status.json")["phase"] == "starting"):
        request_stop(run)
        return run
    return None


@contextmanager
def manual_control():
    while True:
        with control_lock():
            run = cancel_pending_resume()
            if run is None:
                yield
                return
        wait_stopped(run)


def record(run, phase, **details):
    write_json(run / "status.json", {"phase": phase, **details})


def cache_auto_setting():
    try:
        enabled = read_json(STATE / "cache-auto.json")
    except FileNotFoundError:
        return False
    if type(enabled) is not bool:
        raise LauncherError("Invalid automatic cache cleanup setting.")
    return enabled


def cache_after_setting():
    try:
        enabled = read_json(STATE / "cache-after.json")
    except FileNotFoundError:
        return False
    if type(enabled) is not bool:
        raise LauncherError("Invalid cache cleanup after unload setting.")
    return enabled


def clean_cache():
    with control_lock():
        if is_live(active_run()):
            result = {"outcome": "skipped", "reason": "an owned model is active or starting"}
        else:
            result = measured_cleanup()
    print(json.dumps(result))
    return {"completed": 0, "partial": 1, "failed": 1, "skipped": 2, "cancelled": 3}[result["outcome"]]


# The native preview build requires explicit opt-in before prompting.
AUTO_CACHE_PROMPTS = False


# Every actual load cleans first, whatever happened before it: the setting
# being off, a stop request for this very run, and a completed after-unload
# cleanup of this same unload-to-load transition are the only skips.
def cleaned_after_unload(run):
    try:
        receipt = STATE / "cache-after-done.json"
        done = read_json(receipt)
        age = time.time() - receipt.stat().st_mtime
        receipt.unlink()
    except (OSError, ValueError):
        return False
    return (isinstance(done, dict) and isinstance(done.get("run"), str)
            and done.get("run") != run.name
            and 0 <= age < 90 and done.get("outcome") == "completed")


def automatic_cache_skip_reason(run):
    if not cache_auto_setting():
        return "automatic cleanup is turned off"
    if (run / "stop").exists():
        return "model stop requested"
    if cleaned_after_unload(run):
        return "already cleaned after unload"
    return None


def load_marker(run, name):
    # Exclusive creation preserves the first observation across probe retries.
    try:
        (run / name).touch(exist_ok=False)
    except OSError:
        pass


def measured_cleanup(run=None):
    from wincache import cleanup
    marker = run / "cache-cleaning" if run is not None else None
    if marker is not None:
        load_marker(run, "load-clean-start")
        try:
            marker.touch()
        except OSError:
            pass
    try:
        result = cleanup()
    finally:
        if marker is not None:
            try:
                marker.unlink(missing_ok=True)
            except OSError:
                pass
    if result.get("outcome") in ("completed", "partial") and result.get("observed_unix"):
        try:
            write_json(STATE / "cache-last.json", {k: result.get(k) for k in (
                "observed_unix", "outcome", "available_before_bytes",
                "available_after_bytes", "observed_delta_bytes")})
        except OSError:
            pass
    return result


def automatic_cache_cleanup(run, *, restoring, cache_consent=False):
    try:
        reason = automatic_cache_skip_reason(run)
        if reason is not None:
            if not cache_consent or restoring:
                return
            result = {"outcome": "skipped", "reason": reason}
        else:
            # Restores are unattended; don't open a consent dialog from the watcher.
            result = measured_cleanup(run)
    except (LauncherError, OSError, ValueError, KeyError, TypeError) as exc:
        result = {"outcome": "failed", "reason": f"automatic cache cleanup error ({type(exc).__name__})"}
    try:
        write_json(run / "cache-cleanup.json", result)
    except OSError:
        pass  # Reporting an optional cleanup must not prevent startup.


def report_automatic_cache(run):
    try:
        result = read_json(run / "cache-cleanup.json")
    except (OSError, ValueError):
        return
    print(f"Automatic Windows memory cleanup: {json.dumps(result)}", file=sys.stderr)


def report_cache_after(run):
    try:
        result = read_json(run / "cache-after.json")
    except (OSError, ValueError):
        return
    print(f"Automatic Windows memory cleanup after unload: {json.dumps(result)}", file=sys.stderr)


def automatic_cache_after(run):
    """Clean once after the model unloads; the helper enforces authorization."""
    try:
        if not cache_after_setting():
            return
        # The supervisor's model guard is already released here, so cleanup
        # runs without the model mutex and never needs a prompt.
        result = measured_cleanup()
    except (LauncherError, OSError, ValueError, KeyError, TypeError) as exc:
        result = {"outcome": "failed", "reason": f"automatic cache cleanup error ({type(exc).__name__})"}
    try:
        write_json(run / "cache-after.json", result)
        write_json(STATE / "cache-after-done.json", {"run": run.name, "outcome": result["outcome"]})
    except OSError:
        pass  # Reporting an optional cleanup must not prevent the exit.


@contextmanager
def model_cache_guard():
    from wincache import model_guard

    with model_guard() as locked:
        if not locked:
            raise LauncherError("Windows memory cleanup or another model is active; retry start.")
        yield


def model_list(port, key):
    if type(port) is not int or not 1 <= port <= 65535:
        raise LauncherError("Invalid port in server ready record.")

    def request(headers):
        connection = http.client.HTTPConnection(HOST, port, timeout=2)
        try:
            connection.request("GET", "/v1/models", headers=headers)
            response = connection.getresponse()
            body = response.read(1024 * 1024) if response.status == 200 and headers else b""
            return response.status, body
        finally:
            connection.close()

    status, _ = request({})
    if status != 401:
        raise LauncherError("Server did not reject an unauthenticated model request with HTTP 401.")
    status, body = request({"Authorization": "Bearer " + key})
    if status != 200:
        raise LauncherError("Authenticated model request failed.")
    data = json.loads(body)
    models = data.get("data") if isinstance(data, dict) else None
    if not isinstance(models, list):
        raise LauncherError("Server returned an invalid model list.")
    return models


def check_models(port, model, key):
    if not any(
        isinstance(row, dict) and row.get("id") == model for row in model_list(port, key)
    ):
        raise LauncherError("Configured model was absent from the server's model list.")


def check_basalt_models(port, config, key, *, startup, report_states=False):
    rows = model_list(port, key)
    models = config["models"]
    ids = set()
    states = []
    for row in rows:
        model = row.get("id") if isinstance(row, dict) else None
        if not isinstance(model, str) or not model.strip() or model in ids:
            raise LauncherError("Basalt returned an invalid model ID.")
        ids.add(model)
        status = row.get("status")
        value = status.get("value") if isinstance(status, dict) else None
        if value == "failed":
            raise LauncherError("A configured Basalt model failed its checks.")
        if value not in ("starting", "loading", "loaded", "unloaded"):
            raise LauncherError("Basalt returned an invalid model status.")
        states.append(value)
    if startup and "starting" in states:
        # Without an alias Basalt uses the filename until it registers the pack's ID.
        return False
    aliases = {model["alias"] for model in models if "alias" in model}
    if len(rows) != len(models) or not aliases.issubset(ids):
        raise LauncherError("Configured models were absent from Basalt's model list.")
    if startup:
        lazy = any(basalt_name(key) == "lazy" and value is True
                   for key, value in config["server"].items())
        # Basalt lists rows in config order and preloads the first model unless lazy.
        return lazy or states[0] == "loaded"
    if "starting" in states:
        raise LauncherError("Basalt is still checking its models.")
    return states if report_states else True


def await_ready(run, worker, config, key, timeout, port):
    deadline = time.monotonic() + timeout
    while not (run / "stop").exists():
        if worker.poll() is not None:
            raise LauncherError("HTTP server exited before readiness.")
        if time.monotonic() >= deadline:
            raise LauncherError("Timed out waiting for server readiness.")
        try:
            if port is None:
                try:
                    ready = read_json(run / "ready.json")
                except (FileNotFoundError, ValueError):
                    time.sleep(0.1)
                    continue
                if not isinstance(ready, dict):
                    raise LauncherError("Invalid server ready record.")
                bound_port = ready.get("port") or ready.get("bound_port")
                if type(bound_port) is int and 0 < bound_port <= 65535:
                    load_marker(run, "load-verify")
                check_models(bound_port, config["model_name"], key)
                if config.get("vision"):
                    from preview_bridge import verify_vision
                    verify_vision(model_list(bound_port, key), config["model_name"])
            else:
                bound_port = port
                if not check_basalt_models(port, config, key, startup=True):
                    time.sleep(0.1)
                    continue
                load_marker(run, "load-verify")
        except (OSError, http.client.HTTPException):
            time.sleep(0.1)
            continue
        if worker.poll() is not None:
            raise LauncherError("HTTP server exited during readiness checks.")
        return bound_port
    return None


def serve(run, server_root):
    # Do not import or start the server until the supervisor has assigned this
    # process to its job. EOF before the gate opens also prevents an orphan.
    if sys.stdin.buffer.read(1) != b"S":
        return 1
    import _thread

    if not server_root and BUNDLED_PYTHON.is_file():
        server_root = str(PACKAGE_ROOT / "control")
        os.environ["STRATA_COMPONENTS_DIR"] = str(PACKAGE_ROOT / "components")
        os.environ["LOCALAPPDATA"] = str(STATE / "strata-user")
    if server_root:
        sys.path.insert(0, server_root)
    os.environ["STRATA_API_KEY"] = (STATE / "api.key").read_text(encoding="ascii")
    try:
        from serve import server
        from preview_bridge import install_effective_metrics
        install_effective_metrics(server)

        def interrupt_on_close():
            sys.stdin.buffer.read(1)
            _thread.interrupt_main()

        sys.argv = [
            "serve.server", "--engine", "strata", "--config", str(run / "config.json"),
            "--host", HOST, "--port", "0", "--ready-file", str(run / "ready.json"),
            "--shutdown-timeout", "5", "--offline",
        ]
        threading.Thread(target=interrupt_on_close, daemon=True).start()
        return server.main() or 0
    except KeyboardInterrupt:
        return 0


def serve_basalt(run, root, exe):
    if sys.stdin.buffer.read(1) != b"S":
        return 1
    # This worker has a private console. Ctrl+C reaches the Basalt server
    # without reaching the launcher terminal or another installation.
    enable_console_interrupts()
    signal.signal(signal.SIGINT, lambda *_: None)
    command = [exe, "serve", "--config", str(run / "config.json")]
    preview_python = os.getenv("NATIVE_PREVIEW_BASALT_PYTHON")
    if preview_python:
        command += ["--python", preview_python]
    if BUNDLED_PYTHON.is_file() and Path(root).resolve() == PACKAGE_ROOT / "basalt":
        command += ["--python", str(BUNDLED_PYTHON)]
    command += ["--api-key-file", str(run / "api.key")]
    with (run / "engine.log").open("wb") as log:
        backend = subprocess.Popen(
            command,
            cwd=root, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT,
            env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"},
        )

        def interrupt_on_close():
            sys.stdin.buffer.read(1)
            os.kill(0, signal.CTRL_C_EVENT)

        threading.Thread(target=interrupt_on_close, daemon=True).start()
        return backend.wait()


def idle_shutdown(run):
    try:
        with (run / "stop").open("rb") as f:
            return f.read(14) == b"idle-grace-v1"
    except OSError:
        return False


def run_server(run, server_root, preset, key, timeout, backend, restored_config=None):
    command = [sys.executable, "-B", str(SCRIPT)]
    options = {"creationflags": subprocess.CREATE_NO_WINDOW}
    port = None
    if backend == "basalt":
        config = restored_config
        if config is None:
            config = preset.get("_native_basalt_config")
        if config is None:
            config = basalt_config(Path(preset["source"]))
        # Basalt 0.7 does not report the OS-assigned port for --port 0.
        # Select an ephemeral port; a per-run key guards the subsequent probe.
        with socket.socket() as probe:
            probe.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
            probe.bind((HOST, 0))
            port = probe.getsockname()[1]
        config["server"].update(host=HOST, port=port)
        command += ["_serve_basalt", str(run), preset["root"], preset["exe"]]
        startup = subprocess.STARTUPINFO()
        startup.dwFlags |= subprocess.STARTF_USESHOWWINDOW
        startup.wShowWindow = subprocess.SW_HIDE
        options.update(creationflags=subprocess.CREATE_NEW_CONSOLE, startupinfo=startup)
        details = {"backend": backend}
    else:
        config = {key: value for key, value in preset.items() if key != "_native_launch"}
        config.update(cwd=str(run), log=str(run / "engine.log"), port=0)
        command += ["_serve", str(run), server_root]
        details = {"model": config["model_name"], "vision": bool(config.get("vision"))}
    write_json(run / "config.json", config)
    forced = False
    worker = None
    try:
        from preview_bridge import emergency_watch
        with Job() as job, emergency_watch(run, job):
            if (run / "stop").exists():
                return False
            worker = subprocess.Popen(
                command, cwd=run, stdin=subprocess.PIPE, stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL, **options,
            )
            assigned = False
            try:
                job.add(worker)
                assigned = True
                if (run / "stop").exists():
                    return False
                worker.stdin.write(b"S")
                worker.stdin.flush()
                port = await_ready(run, worker, config, key, timeout, port)
                if port is not None:
                    with control_lock():
                        if not (run / "stop").exists():
                            if worker.poll() is not None:
                                raise LauncherError("HTTP server exited during readiness checks.")
                            native = preset.get("_native_launch")
                            if native is not None:
                                from preview_bridge import remember_ready
                                remember_ready(run, native, config)
                            try:
                                (run / "idle-grace-v1").touch()
                            except OSError:
                                pass
                            record(run, "ready", port=port, **details)
                while not (run / "stop").exists():
                    if worker.poll() is not None:
                        raise LauncherError("HTTP server exited unexpectedly.")
                    time.sleep(0.2)
            finally:
                try:
                    worker.stdin.close()
                except BrokenPipeError:
                    pass
                if assigned and idle_shutdown(run):
                    # Never escalate an idle request by timing out and closing
                    # the kill-on-close job. Explicit emergency_watch stays live.
                    worker.wait()
                    while job.has_processes():
                        time.sleep(0.1)
                elif assigned:
                    try:
                        forced = worker.wait(timeout=STOP_GRACE) != 0
                    except subprocess.TimeoutExpired:
                        forced = True
                    if not forced:
                        # Job accounting can lag behind a process handle becoming signalled.
                        deadline = time.monotonic() + 1
                        while job.has_processes():
                            if time.monotonic() >= deadline:
                                forced = True
                                break
                            time.sleep(0.025)
    finally:
        if worker is not None:
            # The job has closed. This also reaps a never-assigned worker,
            # which received EOF without ever being allowed to start.
            worker.wait(timeout=5)
    return forced


def supervise(run, server_root, timeout, *, cache_consent=False):
    with try_lock(run / "live.lock") as live:
        if not live:
            return 1
        try:
            restored_config = None
            restoring = (run / "resume.json").exists()
            with control_lock():
                active = active_run()
                if restoring:
                    resume = read_json(run / "resume.json")
                    if (active is None or active.name != resume["run"]
                            or manual_activity() != resume["activity"] or is_live(active)):
                        raise LauncherError("Automatic restore was superseded.")
                    launch = read_json(active / "launch.json")
                    config = launch["preset"]
                    server_root, timeout = launch["server_root"], launch["timeout"]
                    if config.get("backend") == "basalt":
                        restored_config = read_json(active / "config.json")
                elif is_live(active):
                    raise LauncherError("Launcher is already running or busy.")
                elif (run / "preset.json").is_file():
                    config = read_json(run / "preset.json")
                else:
                    if not (STATE / "config.json").exists():
                        raise LauncherError("Import a Strata or Basalt config before starting.")
                    config = read_json(STATE / "config.json")
                backend = config.get("backend", "strata")
                if backend == "basalt" and server_root:
                    raise LauncherError("--server-root is only for Strata.")
                key_path = (run if backend == "basalt" else STATE) / "api.key"
                if not key_path.exists():
                    write_bytes(key_path, secrets.token_urlsafe(32).encode("ascii"))
                key = key_for(key_path)
                write_json(run / "launch.json", {
                    "preset": config, "server_root": server_root, "timeout": timeout,
                })
                from preview_bridge import claim_run
                claim_run(run)
                record(run, "starting")
                write_json(STATE / "active.json", {"run": run.name})
            if (run / "stop").exists():
                record(run, "stopped", forced=False)
                return 0
            if config.get("vision"):
                from preview_bridge import vision_cleanup
                vision_cleanup(run, config)
            else:
                automatic_cache_cleanup(run, restoring=restoring, cache_consent=cache_consent)
            with model_cache_guard():
                try:
                    forced = run_server(run, server_root, config, key, timeout, backend, restored_config)
                except (LauncherError, OSError):
                    if not (run / "force-accepted").exists():
                        raise
                    forced = True
            record(run, "stopped", forced=forced)
            automatic_cache_after(run)
        except LauncherError as exc:
            record(run, "failed", reason=str(exc))
            return 1
        except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
            record(run, "failed", reason=f"Supervisor error ({type(exc).__name__}).")
            return 1
    return 0


def spawn_supervisor(server_root, timeout, *, resume=None, preset=None, cache_consent=False):
    from preview_bridge import allocate_run
    run = allocate_run(preset)
    run.mkdir()
    if resume is not None:
        write_json(run / "resume.json", resume)
    if preset is not None:
        write_json(run / "preset.json", preset)
    command = [sys.executable, "-B", str(SCRIPT), "_supervise", str(run), server_root, str(timeout)]
    # Run-scoped consent travels only on this supervisor's command line.
    if cache_consent and resume is None:
        command.append("--cache-consent")
    supervisor = subprocess.Popen(
        command,
        cwd=run, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL, creationflags=subprocess.DETACHED_PROCESS,
    )
    return run, supervisor


def start(server_root, timeout, *, preset=None, cache_consent=False):
    with manual_control():
        if server_root and not (Path(server_root) / "serve" / "server.py").is_file():
            raise LauncherError("--server-root must contain serve/server.py.")
        if is_live(active_run()):
            raise LauncherError("Launcher is already running or busy.")
        options = {}
        if preset is not None:
            options["preset"] = preset
        if cache_consent:
            options["cache_consent"] = True
        run, supervisor = spawn_supervisor(server_root, timeout, **options)
    while True:
        try:
            state = read_json(run / "status.json")
        except FileNotFoundError:
            state = {"phase": "starting"}
        if state["phase"] == "ready" and supervisor.poll() is None:
            report_automatic_cache(run)
            print_endpoint(state)
            return 0
        if supervisor.poll() is not None:
            report_automatic_cache(run)
            # Read again in case it published a final record just before exit.
            try:
                state = read_json(run / "status.json")
            except FileNotFoundError:
                raise LauncherError("Supervisor exited without a status record.") from None
            raise LauncherError(state.get("reason", "Server stopped before start completed."))
        time.sleep(0.1)


def print_endpoint(state):
    detail = "backend=basalt" if state.get("backend") == "basalt" else f"model={state['model']!r}"
    print(f"ready http://{HOST}:{state['port']}/v1 {detail}")


def probe_ready(run, state, *, report_states=False):
    if state.get("backend") == "basalt":
        return check_basalt_models(state["port"], read_json(run / "config.json"),
                                  key_for(run / "api.key"), startup=False,
                                  report_states=report_states)
    check_models(state["port"], state["model"], key_for(STATE / "api.key"))


def desktop_status():
    """Structured live status without credentials, including lazy Basalt state."""
    run = active_run()
    if run is None:
        return {"phase": "stopped"}
    live = is_live(run)
    state = read_json(run / "status.json")
    phase = state["phase"]
    if phase in {"failed", "stopped"}:
        return state
    if not live:
        return {"phase": "failed", "reason": "Supervisor exited without a final status."}
    preset = read_json(run / "launch.json")["preset"] if (run / "launch.json").exists() else {}
    backend = state.get("backend", preset.get("backend", "strata"))
    info = {"run": run.name, "backend": backend, "model": state.get("model", preset.get("model_name"))}
    if (run / "stop").exists():
        return dict(info, phase="stopping")
    if phase != "ready":
        return dict(info, phase="starting")
    try:
        states = probe_ready(run, state, report_states=True)
    except (LauncherError, OSError, ValueError, http.client.HTTPException):
        return dict(info, phase="unhealthy", reason="Running, but model health check failed.")
    if run != active_run() or not is_live(run) or (run / "stop").exists():
        return dict(info, phase="stopping")
    if backend == "basalt":
        models = read_json(run / "config.json")["models"]
        info["model"] = models[0].get("alias") or Path(models[0]["model"]).stem
        if states[0] != "loaded":
            phase = "loading" if states[0] == "loading" else "standby"
    return dict(info, phase=phase, url=f"http://{HOST}:{state['port']}/v1")


def status():
    run = active_run()
    if run is None:
        print("stopped")
        return 0
    live = is_live(run)
    state = read_json(run / "status.json")
    report_automatic_cache(run)
    report_cache_after(run)
    phase = state["phase"]
    if phase == "failed":
        raise LauncherError(state["reason"])
    if phase == "stopped":
        print("stopped (forced shutdown)" if state["forced"] else "stopped")
        return 0
    if not live:
        raise LauncherError("Supervisor exited without a final status.")
    if (run / "stop").exists():
        print("stopping")
    elif phase == "ready":
        try:
            probe_ready(run, state)
        except (LauncherError, OSError, ValueError, http.client.HTTPException):
            raise LauncherError("Running, but model health check failed.") from None
        if not is_live(run) or (run / "stop").exists():
            raise LauncherError("Server stopped or is stopping.")
        print_endpoint(state)
    else:
        print("starting")
    return 0


def resource_model():
    """Read the supervisor's phase and the primary weight drive without probing HTTP."""
    from winresources import path_drive

    try:
        run = active_run()
        if run is None:
            return "stopped", None
        phase = read_json(run / "status.json")["phase"]
        if phase in ("stopped", "failed"):
            return phase, None
        if phase not in ("starting", "ready") or not is_live(run, read_only=True):
            return None, None
        if (run / "stop").exists():
            phase = "stopping"
    except (LauncherError, OSError, ValueError, KeyError, TypeError):
        return None, None

    try:
        config = read_json(run / "config.json")
        if "models" in config:
            return phase, path_drive(config["models"][0]["model"])
        args = iter(config["args"])
        for arg in args:
            flag, equals, value = arg.partition("=")
            if flag in PATH_FLAGS:
                path = value if equals else next(args, None)
                if flag in WEIGHT_FLAGS:
                    return phase, path_drive(path)
    except (OSError, ValueError, KeyError, TypeError, IndexError, AttributeError):
        pass  # The run config may not have been written yet.
    return phase, None


def wait_stopped(run):
    deadline = time.monotonic() + STOP_GRACE + 12
    while is_live(run):
        if time.monotonic() >= deadline:
            raise LauncherError("Timed out waiting for the supervisor to stop.")
        time.sleep(0.1)


def stop():
    with control_lock():
        mark_manual_activity()
        run = active_run()
        if not is_live(run):
            print("stopped")
            return 0
        request_stop(run)
    wait_stopped(run)
    state = read_json(run / "status.json")
    if state["phase"] == "stopped":
        print("stopped (forced shutdown)" if state["forced"] else "stopped")
        return 0 if not state["forced"] else 1
    raise LauncherError(state.get("reason", "Supervisor exited without a final status."))


def pause_for_game():
    with try_lock(STATE / "control.lock") as locked:
        if not locked:
            return None
        run = active_run()
        if (not is_live(run) or (run / "stop").exists() or not (run / "launch.json").exists()
                or read_json(run / "status.json")["phase"] != "ready"):
            return None
        paused = {"run": run.name, "activity": manual_activity()}
        request_stop(run)
        return paused


def resume_after_game(paused):
    with control_lock():
        run = STATE / paused["run"]
        if manual_activity() == paused["activity"] and active_run() == run and not is_live(run):
            # The supervisor rechecks the guard when it claims the slot.
            return spawn_supervisor("", 0, resume=paused)
    return None


def resume_phase(attempt):
    run, supervisor = attempt
    if supervisor.poll() is not None:
        return "failed"
    try:
        return read_json(run / "status.json")["phase"]
    except FileNotFoundError:
        return "starting"


def game_watch_status():
    try:
        with try_lock(STATE / "game-watch.lock", shared=True, read_only=True) as locked:
            if not locked:
                try:
                    return read_json(STATE / "game-watch.json")
                except FileNotFoundError:
                    return {"phase": "idle"}
    except FileNotFoundError:
        pass  # No watcher has created a lock file yet.
    return {"phase": "stopped"}


def desktop_stop_event():
    """Only the process holding the desktop child's stdin can request EOF."""
    stopped = threading.Event()

    def wait_for_eof():
        try:
            while os.read(sys.stdin.fileno(), 1):
                pass
        except OSError:
            pass
        finally:
            stopped.set()

    threading.Thread(target=wait_for_eof, daemon=True).start()
    return stopped


def watch_games(paths, interval, debounce, stopped=None):
    from winprocess import process_paths

    owner = {} if stopped is None else {"desktop_pid": os.getpid()}
    if stopped is None:
        stopped = threading.Event()
    names = {ntpath.basename(path) for path in paths}
    watcher = GameWatch(
        paths, debounce, pause=pause_for_game, activity=manual_activity,
        is_live=lambda paused: is_live(STATE / paused["run"]),
        resume=resume_after_game, resume_phase=resume_phase,
    )
    with try_lock(STATE / "game-watch.lock") as locked:
        if not locked:
            raise LauncherError("A game watcher is already running.")
        path = STATE / "game-watch.json"
        try:
            previous = {"phase": "idle"}
            write_json(path, {**previous, **owner})
            while not stopped.is_set():
                state = watcher.poll(set(process_paths(names)), time.monotonic())
                if state != previous:
                    write_json(path, {**state, **owner})
                    previous = state
                stopped.wait(interval)
        finally:
            write_json(path, {"phase": "stopped"})


def gateway_key():
    path = STATE / "gateway.key"
    with try_lock(STATE / "control.lock") as locked:
        if not locked:
            raise LauncherError("Launcher is busy; retry starting the gateway.")
        if not path.exists():
            write_bytes(path, secrets.token_urlsafe(32).encode("ascii"))
        return key_for(path)


def gateway_target():
    # Only hold the control lock while taking a snapshot, never during inference.
    with try_lock(STATE / "control.lock", shared=True) as locked:
        if not locked:
            return None
        run = active_run()
        if not is_live(run):
            return None
        state = read_json(run / "status.json")
        if state["phase"] != "ready":
            return None
        port = state["port"]
        backend = state.get("backend", "strata")
        if type(port) is not int or not 1 <= port <= 65535 or backend not in ("strata", "basalt"):
            return None
        key = key_for((run if backend == "basalt" else STATE) / "api.key")
        if not (run / "stop").exists() and is_live(run):
            return port, key
    return None


class DesktopGatewayStopped(Exception):
    pass


class GatewayServer(ThreadingHTTPServer):
    allow_reuse_address = False
    allow_reuse_port = False
    share = None
    desktop_stop = None

    def __init__(self, port, key):
        self.key = key
        super().__init__((HOST, port), GatewayHandler)

    def server_bind(self):
        if sys.platform == "win32":
            self.socket.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
        super().server_bind()

    def handle_error(self, request, client_address):
        pass  # Never dump request details or exception traces to the console.

    def service_actions(self):
        if self.desktop_stop is not None and self.desktop_stop.is_set():
            raise DesktopGatewayStopped
        if self.share is not None:
            self.share.poll()


class GatewayHandler(BaseHTTPRequestHandler):
    timeout = 30

    def log_message(self, format, *args):
        pass

    def error(self, status, message):
        body = json.dumps({"error": {"message": message}}).encode("utf-8")
        self.send_response(status)
        if status == 401:
            self.send_header("WWW-Authenticate", "Bearer")
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def request_body(self, remaining):
        while remaining:
            chunk = self.rfile.read(min(remaining, 64 * 1024))
            if not chunk:
                raise EOFError
            remaining -= len(chunk)
            yield chunk

    def forward(self):
        hosts = self.headers.get_all("Host", [])
        port = self.server.server_port
        if self.client_address[0] != HOST or len(hosts) != 1 or hosts[0].lower() not in (
            HOST, f"{HOST}:{port}", "localhost", f"localhost:{port}",
        ):
            return self.error(400, "A loopback host is required.")
        authorization = self.headers.get_all("Authorization", [])
        parts = authorization[0].split() if len(authorization) == 1 else []
        if (len(parts) != 2 or parts[0].lower() != "bearer" or not parts[1].isascii()
                or not secrets.compare_digest(parts[1], self.server.key)):
            return self.error(401, "Invalid gateway bearer key.")

        # Use the original target; BaseHTTPRequestHandler normalizes leading slashes.
        path = self.requestline.split()[1]
        if (self.command, path) not in (("GET", "/v1/models"), ("POST", "/v1/chat/completions")):
            return self.error(404, "Gateway route not found.")
        headers = {}
        body = None
        if self.command == "POST":
            lengths = self.headers.get_all("Content-Length", [])
            if (self.headers.get("Transfer-Encoding") is not None or len(lengths) != 1
                    or not lengths[0].isascii() or not lengths[0].isdecimal()
                    or len(lengths[0]) > 19):
                return self.error(400, "A valid Content-Length is required.")
            headers["Content-Length"] = lengths[0]
            headers["Content-Type"] = self.headers.get("Content-Type", "application/json")
            body = self.request_body(int(lengths[0]))

        try:
            target = gateway_target()
        except (LauncherError, OSError, ValueError, KeyError, TypeError):
            target = None
        if target is None or target[0] == port:
            return self.error(503, "No ready managed backend.")
        upstream_port, key = target
        headers["Authorization"] = "Bearer " + key
        connection = http.client.HTTPConnection(HOST, upstream_port, timeout=300)
        try:
            try:
                connection.request(self.command, path, body=body, headers=headers)
                response = connection.getresponse()
            except EOFError:
                return self.error(400, "Incomplete request body.")
            except (OSError, http.client.HTTPException, ValueError):
                return self.error(502, "Managed backend request failed.")
            with response:
                self.send_response(response.status)
                for name in ("Content-Type", "Content-Encoding"):
                    value = response.getheader(name)
                    if value is not None and "\r" not in value and "\n" not in value:
                        self.send_header(name, value)
                if response.length is not None and response.status not in (204, 304):
                    self.send_header("Content-Length", str(response.length))
                self.send_header("Cache-Control", "no-store")
                self.end_headers()
                # HTTP/1.0 closes the downstream connection after the body.
                # read1 forwards available data without waiting to fill the buffer.
                try:
                    while chunk := response.read1(64 * 1024):
                        self.wfile.write(chunk)
                except (OSError, http.client.HTTPException):
                    pass  # Headers are already sent; close an interrupted response.
        finally:
            connection.close()

    do_GET = do_POST = forward


def gateway_record(port, phase, remote):
    return {"gateway": {"phase": phase, "url": f"http://{HOST}:{port}/v1"}
            if phase == "running" else {"phase": phase}, "remote": remote}


def gateway_status(port):
    try:
        with try_lock(STATE / f"gateway-{port}.lock", shared=True, read_only=True) as idle:
            if not idle:
                status_path = STATE / f"gateway-{port}.json"
                for attempt in range(8):
                    try:
                        return read_json(status_path)
                    except FileNotFoundError:
                        return gateway_record(port, "starting", {"phase": "stopped"})
                    except PermissionError:
                        if attempt == 7:
                            raise
                        time.sleep(0.025)
    except FileNotFoundError:
        pass  # No gateway has created a lock file yet.
    return gateway_record(port, "stopped", {"phase": "stopped"})


def is_login_url(url):
    return (isinstance(url, str) and len(url) <= 2048
            and re.fullmatch(r"https://login\.tailscale\.com/a/[A-Za-z0-9_-]+", url) is not None)


class ShareEvents:
    """Read bounded JSON lines into a single snapshot; raw output is never relayed."""

    def __init__(self, pipe, *, private):
        self.snapshot = ("starting", None, None, False)
        threading.Thread(target=self.read, args=(pipe, private), daemon=True).start()

    def read(self, pipe, private):
        phase, url, authorization = "starting", None, None
        with pipe:
            try:
                while line := pipe.readline(4096):
                    if not line.endswith(b"\n"):
                        raise ValueError
                    event = json.loads(line)
                    if not isinstance(event, dict):
                        raise ValueError
                    value = event.get("phase")
                    if event == {"phase": "awaiting_authorization"} and phase == "starting":
                        phase = value
                    elif (private and event.keys() == {"authorization"}
                          and phase == "awaiting_authorization" and is_login_url(event["authorization"])):
                        authorization = event["authorization"]
                    elif (event.keys() == {"phase", "url"} and value == "running"
                          and phase in {"starting", "awaiting_authorization"}
                          and isinstance(event["url"], str)
                          and re.fullmatch(r"https://(?:[a-z0-9-]+\.)+ts\.net/v1", event["url"])):
                        phase, url, authorization = value, event["url"], None
                    elif event == {"phase": "failed"}:
                        phase, url, authorization = "failed", None, None
                    else:
                        raise ValueError
                    self.snapshot = (phase, url, authorization, False)
                    if phase == "failed":
                        break
            except (OSError, ValueError, RecursionError):
                phase, url = "failed", None
                self.snapshot = (phase, url, None, False)
            finally:
                if phase == "failed":
                    # Keep draining until the supervisor stops the helper.
                    try:
                        while pipe.read(4096):
                            pass
                    except OSError:
                        pass
                self.snapshot = (phase, url, None, True)


def desktop_wake_enabled():
    def unique(items):
        if len(dict(items)) != len(items):
            raise ValueError("Duplicate setting")
        return dict(items)

    try:
        raw = (STATE / "remote-wake-v2.json").read_bytes()
    except FileNotFoundError:
        try:
            return (STATE / "remote-wake-v1").read_bytes().strip().lower() in (b"on", b"auto")
        except OSError:
            return False
    except OSError:
        return False
    try:
        p = json.loads(raw.decode("utf-8"), object_pairs_hook=unique)
        return (type(p) is dict and len(p) == 7 and type(p["schema"]) is int and p["schema"] == 2
                and p["mode"] in ("on", "custom")
                and type(p["pause_on_manual_unload"]) is bool and type(p["pause_on_game"]) is bool
                and type(p["idle_unload_min"]) is int and p["idle_unload_min"] in (0, 1, 5, 10, 15, 30, 60, 120)
                and type(p["wake_timeout_sec"]) is int and p["wake_timeout_sec"] in (90, 120, 180)
                and type(p["cooldown_sec"]) is int and p["cooldown_sec"] in (10, 30, 60))
    except (ValueError, KeyError, RecursionError):
        return False


class GatewayShare:
    def __init__(self, port, exe, hostname, publish, private_output):
        self.port = port
        self.command = [str(exe), "-managed", f"-gateway-port={port}"]
        if hostname is not None:
            self.command.append(f"-hostname={hostname}")
        if private_output is not None:
            self.command.append("-private-authorization")
        self.private_output = private_output
        self.authorization = None
        self.publish = publish
        self.phase = "waiting_for_model"
        self.resources = ExitStack()
        self.worker = None

    def send_private(self, event):
        if self.private_output is not None:
            try:
                self.private_output.write(json.dumps(event).encode("ascii") + b"\n")
                self.private_output.flush()
            except OSError:
                self.private_output = None  # Parent is gone; stdin EOF handles shutdown.

    def record(self, phase, **details):
        self.phase = phase
        if phase != "starting":
            frame = {"phase": phase}
            if phase == "running":
                frame["url"] = details["url"]
            self.send_private(frame)
        self.publish({"phase": phase, **details})

    def poll(self):
        if self.phase == "waiting_for_model":
            try:
                wake = self.private_output is not None and desktop_wake_enabled()
                if not wake:
                    target = gateway_target()
                    if target is None or target[0] == self.port:
                        return
            except (LauncherError, OSError, ValueError, KeyError, TypeError):
                return
            self.record("starting")
            try:
                job = self.resources.enter_context(Job())
                private = self.private_output is not None
                self.worker = subprocess.Popen(
                    self.command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                    stderr=subprocess.DEVNULL,
                    creationflags=subprocess.CREATE_NO_WINDOW if private else subprocess.CREATE_NEW_PROCESS_GROUP,
                )
                self.events = ShareEvents(self.worker.stdout, private=private)
                job.add(self.worker)
                self.worker.stdin.write(b"S")
                self.worker.stdin.flush()
            except (OSError, subprocess.SubprocessError):
                self.close()
                self.record("failed", reason="Could not start the share helper.")
            return
        if self.worker is None:
            return
        worker = self.worker
        phase, url, authorization, closed = self.events.snapshot
        if phase == "failed":
            self.record("failed", reason="Share helper failed or sent invalid status.")
            self.close()
        elif worker.poll() is not None or closed:
            self.phase = "failed"
            self.send_private({"phase": "failed"})
            self.close()
            self.publish({"phase": "failed", "reason": "Share helper exited unexpectedly.",
                          "exit_code": worker.returncode})
        else:
            if phase != self.phase:
                self.record(phase, **({"url": url} if url else {}))
            if authorization is not None and authorization != self.authorization:
                self.send_private({"authorization": authorization})
            self.authorization = authorization

    def close(self):
        worker, self.worker = self.worker, None
        self.authorization = None
        try:
            if worker is not None:
                try:
                    worker.stdin.close()
                except OSError:
                    pass
                try:
                    worker.wait(timeout=SHARE_GRACE)
                except subprocess.TimeoutExpired:
                    worker.kill()
        finally:
            self.resources.close()
        if worker is not None:
            worker.wait(timeout=2)


def gateway(port, *, share_exe=None, share_hostname=None, stopped=None, private_output=None):
    if stopped is not None and stopped.is_set():
        return 0
    with GatewayServer(port, gateway_key()) as server:
        server.desktop_stop = stopped
        port = server.server_port
        path = STATE / f"gateway-{port}.json"
        with try_lock(STATE / f"gateway-{port}.lock") as live:
            if not live:
                raise LauncherError("Gateway is already running on this port.")

            def publish(remote):
                write_json(path, gateway_record(port, "running", remote))

            if share_exe is not None:
                server.share = GatewayShare(port, share_exe, share_hostname, publish, private_output)
            try:
                publish({"phase": server.share.phase if server.share else "disabled"})
                if private_output is None:
                    print(f"gateway http://{HOST}:{port}/v1", flush=True)
                server.serve_forever()
            except DesktopGatewayStopped:
                pass
            finally:
                try:
                    if server.share is not None:
                        server.share.close()
                finally:
                    write_json(path, gateway_record(port, "stopped", {"phase": "stopped"}))
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    importer = commands.add_parser("import", help="import engine settings from a local JSON config")
    importer.add_argument("source", type=Path)
    importer.add_argument("--backend", choices=("strata", "basalt"), default="strata")
    importer.add_argument("--exe", help="override the engine executable path")
    importer.add_argument("--install-root", type=Path, help="Basalt install root (default: config directory)")
    starter = commands.add_parser("start", help="start the detached localhost server")
    starter.add_argument("--server-root", type=Path, help="directory containing the serve package")
    starter.add_argument("--timeout", type=float, default=150, help="readiness timeout in seconds")
    starter.add_argument("--config", type=Path, help="start directly from an existing engine config")
    starter.add_argument("--backend", choices=("strata", "basalt"))
    starter.add_argument("--exe", help="override the engine executable path")
    starter.add_argument("--install-root", type=Path, help="override the Basalt install root")
    status_parser = commands.add_parser("status", help="show lifecycle state and check the loaded model")
    status_parser.add_argument("--json", action="store_true", help="report live model state as JSON")
    commands.add_parser("stop", help="gracefully stop the owned process tree")
    commands.add_parser("cache-cleanup", help="run Windows memory cleanup once")
    cache_auto = commands.add_parser("cache-auto", help="show or set cleanup before a subsequent model load")
    cache_auto.add_argument("setting", nargs="?", choices=("on", "off"))
    cache_after = commands.add_parser("cache-after", help="show or set cleanup after a model unloads")
    cache_after.add_argument("setting", nargs="?", choices=("on", "off"))
    watcher = commands.add_parser("game-watch", help="unload during configured Windows games")
    watcher.add_argument("--exe", action="append", default=[], metavar="PATH",
                         help="full game EXE path (repeat to watch multiple games)")
    watcher.add_argument("--interval", type=float, default=1, help="poll seconds (default: 1)")
    watcher.add_argument("--debounce", type=float, default=5, help="clear seconds (default: 5)")
    watcher.add_argument("--cancel", action="store_true", help="cancel a pending automatic restore")
    watcher.add_argument("--watcher-pid", type=int, help=argparse.SUPPRESS)
    commands.add_parser("game-watch-status", help="print game watcher status as JSON")
    resources = commands.add_parser("resources", help="sample host, NVIDIA GPU and model volume as JSON")
    resources.add_argument("--watch", action="store_true", help="stream JSON Lines until Ctrl+C")
    resources.add_argument("--interval", type=float, default=2,
                           help="seconds between samples (minimum: 1, default: 2)")
    resources.add_argument("--drive", metavar="LETTER", help="override the model volume, e.g. E:")
    proxy = commands.add_parser("gateway", help="run the loopback OpenAI API gateway in the foreground")
    proxy.add_argument("--share", action="store_true", help="share the gateway on your tailnet")
    proxy.add_argument("--share-exe", type=Path, help="override the managed share helper executable")
    proxy.add_argument("--share-hostname", help="override the tailnet node name")
    proxy_status = commands.add_parser("gateway-status", help="print gateway and share status as JSON")
    for command in (watcher, proxy):
        command.add_argument("--desktop-owned", action="store_true", help=argparse.SUPPRESS)
    for command in (proxy, proxy_status):
        command.add_argument("--port", type=int, default=GATEWAY_PORT,
                             help=f"gateway port (default: {GATEWAY_PORT})")
    args = parser.parse_args()
    if sys.platform != "win32":
        raise LauncherError("This launcher requires Windows.")
    if args.command == "resources":
        from winresources import drive_letter, monitor

        if not math.isfinite(args.interval) or args.interval < 1:
            resources.error("--interval must be finite and at least 1 second")
        drive = drive_letter(args.drive) if args.drive is not None else None
        if args.drive is not None and drive is None:
            resources.error("--drive must be a drive letter, e.g. E:")
        return monitor(resource_model, args.interval, args.watch, drive)
    STATE.mkdir(exist_ok=True)
    if args.command == "cache-cleanup":
        return clean_cache()
    if args.command == "cache-auto":
        if args.setting is not None:
            with control_lock():
                write_json(STATE / "cache-auto.json", args.setting == "on")
        print("on" if cache_auto_setting() else "off")
        return 0
    if args.command == "cache-after":
        if args.setting is not None:
            with control_lock():
                write_json(STATE / "cache-after.json", args.setting == "on")
        print("on" if cache_after_setting() else "off")
        return 0
    if args.command == "import":
        with manual_control():
            if is_live(active_run()):
                raise LauncherError("Stop the launcher before importing a config.")
            config = load_preset(args.source, args.backend, args.install_root, args.exe)
            write_json(STATE / "config.json", config)
        print("imported")
        return 0
    if args.command == "start":
        if not math.isfinite(args.timeout) or args.timeout <= 0:
            parser.error("--timeout must be a finite positive number")
        root = str(args.server_root.resolve()) if args.server_root else ""
        if args.config is not None:
            preset = load_preset(args.config, args.backend or "strata", args.install_root, args.exe)
            return start(root, args.timeout, preset=preset)
        if any(option is not None for option in (args.backend, args.install_root, args.exe)):
            starter.error("--backend, --install-root and --exe require --config")
        return start(root, args.timeout)
    if args.command == "game-watch-status":
        print(json.dumps(game_watch_status()))
        return 0
    if args.command == "game-watch":
        if args.cancel:
            if args.exe:
                watcher.error("--cancel does not take --exe")
            with control_lock():
                if args.watcher_pid is not None:
                    state = game_watch_status()
                    if (state.get("desktop_pid") != args.watcher_pid or
                            not (state.get("restore_pending") or state.get("phase") == "resuming")):
                        raise LauncherError("The desktop watcher has no pending restore to cancel.")
                cancel_pending_resume()
            return 0
        if args.watcher_pid is not None:
            watcher.error("--watcher-pid requires --cancel")
        if not args.exe:
            watcher.error("at least one --exe is required")
        if not math.isfinite(args.interval) or args.interval <= 0:
            watcher.error("--interval must be a finite positive number")
        if not math.isfinite(args.debounce) or args.debounce < 0:
            watcher.error("--debounce must be a finite nonnegative number")
        try:
            paths = {exe_path(value) for value in args.exe}
        except ValueError as exc:
            watcher.error(str(exc))
        return watch_games(paths, args.interval, args.debounce,
                           desktop_stop_event() if args.desktop_owned else None)
    if args.command in ("gateway", "gateway-status"):
        if not 1 <= args.port <= 65535:
            parser.error("--port must be between 1 and 65535")
        if args.command == "gateway-status":
            print(json.dumps(gateway_status(args.port)))
            return 0
        if not args.share and (args.share_exe is not None or args.share_hostname is not None):
            proxy.error("--share-exe and --share-hostname require --share")
        if args.share_hostname == "":
            proxy.error("--share-hostname must be nonempty")
        private_output = None
        if args.desktop_owned and args.share:
            if not stat.S_ISFIFO(os.fstat(sys.stdout.fileno()).st_mode):
                raise LauncherError("Desktop sharing requires a private stdout pipe.")
            private_output = sys.stdout.buffer
        return gateway(args.port, share_exe=(args.share_exe or SHARE_EXE).resolve() if args.share else None,
                       share_hostname=args.share_hostname,
                       stopped=desktop_stop_event() if args.desktop_owned else None,
                       private_output=private_output)
    if args.command == "status":
        if args.json:
            print(json.dumps(desktop_status()))
            return 0
        return status()
    return stop()


if __name__ == "__main__":
    try:
        if sys.argv[1:2] == ["_serve"]:
            code = serve(Path(sys.argv[2]), sys.argv[3])
        elif sys.argv[1:2] == ["_serve_basalt"]:
            code = serve_basalt(Path(sys.argv[2]), sys.argv[3], sys.argv[4])
        elif sys.argv[1:2] == ["_supervise"]:
            code = supervise(Path(sys.argv[2]), sys.argv[3], float(sys.argv[4]),
                             cache_consent=sys.argv[5:] == ["--cache-consent"])
        else:
            code = main()
    except (LauncherError, OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        print(str(exc) if isinstance(exc, LauncherError) else f"Launcher error ({type(exc).__name__}).",
              file=sys.stderr)
        code = 1
    except KeyboardInterrupt:
        print("Interrupted.", file=sys.stderr)
        code = 130
    raise SystemExit(code)
