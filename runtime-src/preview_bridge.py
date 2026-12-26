"""Prepare a bound model for the existing supervisor, without editing its source."""

import argparse
from contextlib import contextmanager
import ctypes
import json
import os
import re
import secrets
import stat
from pathlib import Path
import subprocess
import sys
import threading

# The portable interpreter's ._pth can point at an installed launcher.
sys.path.insert(0, str(Path(__file__).resolve().parent))
import launcher
from vision_assets import asset, ROOT

MIAOMIAO = "qwen4-35b-a3b-custom-qwen4-uncensored-xl-miaomiao-neural-mtp"


def allocate_run(preset):
    # Called under control.lock. Never let a model configuration choose a path.
    token = os.environ.pop("NATIVE_PREVIEW_RUN", "") if preset is not None else ""
    if not token:
        token = secrets.token_hex(16)
    if not re.fullmatch("[0-9a-f]{32}", token):
        raise launcher.LauncherError("Invalid model operation.")
    run = launcher.STATE / token
    check_pending(run)
    return run


def check_pending(run):
    if (launcher.STATE / ("cancel-" + run.name)).exists():
        raise launcher.LauncherError("Model load canceled.")


def identity(run):
    times = (ctypes.c_ulonglong * 4)()
    if not ctypes.windll.kernel32.GetProcessTimes(
            ctypes.c_void_p(-1), *(ctypes.byref(times, i * 8) for i in range(4))):
        raise ctypes.WinError()
    return {"run": run.name, "pid": os.getpid(), "created": times[0]}


def claim_run(run):
    # Recheck after the detached process has acquired the control lock.
    check_pending(run)
    launcher.write_json(run / "owner.json", identity(run))


@contextmanager
def emergency_watch(run, job):
    # Only the supervisor can act on the request. Keep the unnamed handle
    # alive through join, even during a concurrent normal stop / job close.
    done = threading.Event()
    owner = identity(run)

    def watch():
        request = run / "force.json"
        while not done.wait(.05):
            if not request.exists():
                continue
            try:
                with launcher.control_lock():
                    if (done.is_set() or launcher.active_run() != run
                            or not (run / "stop").exists()
                            or launcher.read_json(request) != owner
                            or launcher.read_json(run / "owner.json") != owner):
                        return
                    terminate = ctypes.windll.kernel32.TerminateJobObject
                    if not terminate(ctypes.c_void_p(job.handle), 1):
                        raise ctypes.WinError()
                    (run / "force-accepted").touch()
            except (OSError, ValueError, launcher.LauncherError) as exc:
                launcher.write_json(run / "force-error.json", {"error": str(exc)})
            return

    thread = threading.Thread(target=watch, daemon=True)
    thread.start()
    try:
        yield
    finally:
        done.set()
        thread.join()


def option(argv, flag):
    matches = [arg.split("=", 1)[1] if "=" in arg else argv[i + 1]
               for i, arg in enumerate(argv) if arg.startswith(flag + "=")
               or (arg == flag and i + 1 < len(argv))]
    return str(matches[0]) if len(matches) == 1 else None


def configure_vision(config, version, advanced=None):
    args = config["args"]
    if advanced and advanced["vision"] == "关":
        config.pop("vision", None)
        config["args"] = [x for x in args if x != "--vision"]
        return
    reader = Path(config["exe"]).with_name("strata-vision.exe")
    trunk = option(args, "--native")
    vision = config.get("vision")
    if not vision:
        # The bundled projector is pinned to this exact trunk. Never attach
        # it to another checkpoint just because it has MTP/PLE flags.
        if not trunk or Path(trunk) != ROOT / "Qwen4-35B-A3B-Uncensored-XL-Miaomiao" / "trunk40.gguf":
            return
        vision = {"model": trunk, "mmproj": str(asset("mmproj-BF16.gguf"))}
    check_paths([vision["model"], vision["mmproj"], reader])
    config["vision"] = {"exe": str(reader), "model": vision["model"], "mmproj": vision["mmproj"],
                        "gpu": vision.get("gpu", False), "threads": vision.get("threads", 4),
                        "max_tokens": vision.get("max_tokens", 300)}
    if advanced:
        config["vision"].update(gpu=advanced["device"] == "GPU", max_tokens=int(advanced["tokens"]))
    if "--vision" not in args:
        args.append("--vision")


def vision_cleanup(run, config):
    # Called inside the supervisor, including game restore. Never reuse a job
    # report or accept a skipped/partial result for a new vision launch.
    if not launcher.cache_auto_setting() or (run / "stop").exists():
        raise launcher.LauncherError("Vision needs authorized pre-load cleanup.")
    binding = config["_native_launch"]
    configure_vision(config, binding["version"], binding.get("advanced"))
    cache = Path("E:/Strata/vision-env/cache")
    cache.mkdir(parents=True, exist_ok=True)
    os.environ.update(TEMP=str(cache), TMP=str(cache), HF_HOME=str(cache / "hf"),
                      HF_HUB_OFFLINE="1", TRANSFORMERS_OFFLINE="1")
    result = launcher.measured_cleanup(run)
    launcher.write_json(run / "cache-cleanup.json", result)
    if result.get("outcome") != "completed":
        raise launcher.LauncherError("Vision pre-load cleanup was not confirmed.")


def verify_vision(models, name):
    if not any(isinstance(row, dict) and row.get("id") == name and
               "image" in row.get("architecture", {}).get("input_modalities", []) for row in models):
        raise launcher.LauncherError("Strata reader unavailable: image input not advertised.")


def check_paths(paths):
    missing = list(dict.fromkeys(str(path) for path in paths if path and not Path(path).exists()))
    if missing:
        raise launcher.LauncherError("缺少外部文件：\n" + "\n".join(missing))


def check_basalt_paths(config):
    paths = []
    for section in (config.get("engine", {}), config["server"], *config["models"]):
        for key, value in section.items():
            if launcher.basalt_name(key) in {"model", "tokenizer", "image-dir"}:
                paths.extend(value if isinstance(value, list) else [value])
    check_paths(paths)


STRATA_PATH_FLAGS = launcher.PATH_FLAGS | {"--model", "--draft-conf"}


def check_strata_paths(config):
    paths = [config["exe"], config.get("tokenizer"), *config.get("lib_dirs", [])]
    args = iter(config["args"])
    for arg in args:
        flag, equals, value = arg.partition("=")
        if flag in STRATA_PATH_FLAGS:
            paths.append(value if equals else next(args))
    check_paths(paths)


def prepare(source, engine, exe, install_root):
    if engine == "basalt":
        config = launcher.basalt_config(source)
        check_basalt_paths(config)
        preset = launcher.import_basalt(source, install_root, str(exe))
        preset["_native_basalt_config"] = config
        return preset

    original = launcher.read_json(source)
    if original.get("exe", "").startswith("component:"):
        old_root = None
    else:
        old_root = Path(launcher.import_config(source, None)["exe"]).parent
    config = launcher.import_config(source, str(exe))
    # Keep external libraries, but avoid mixing the old component's CUDA DLLs
    # into the selected engine. Its own directory takes precedence.
    dirs = [str(exe.parent)]
    for value in config.get("lib_dirs", []):
        path = Path(value)
        if path == old_root or path == exe.parent:
            continue
        try:
            manifest = launcher.read_json(path / "engine-component.json")
        except FileNotFoundError:
            manifest = None
        if not isinstance(manifest, dict) or manifest.get("id") != "strata-q4-lite":
            dirs.append(str(path))
    config["lib_dirs"] = dirs
    args = iter(config["args"])
    normalized = []
    for arg in args:
        flag, equals, value = arg.partition("=")
        if flag in launcher.PATH_FLAGS:
            value = value if equals else next(args)
            normalized.extend([arg] if equals else [arg, value])
        elif flag in {"--model", "--draft-conf"}:
            # These paths are also used by current Strata Control configs.
            value = value if equals else next(args, "")
            path = Path(value)
            if not value or value.startswith("--") or (
                    (path.drive or path.root) and not path.is_absolute()):
                raise launcher.LauncherError(f"Invalid path for {flag}.")
            path = source.parent / original.get("cwd", ".") / path
            normalized.extend([f"{flag}={path}"] if equals else [flag, str(path)])
        else:
            normalized.append(arg)
    config["args"] = normalized
    # Only import local weights, never an executable supplied by a model.
    vision = original.get("vision")
    if isinstance(vision, dict) and vision.get("mmproj"):
        base = source.parent / original.get("cwd", ".")
        trunk = vision.get("model") or option(normalized, "--native")
        if not trunk:
            raise launcher.LauncherError("Vision needs a model or --native weight.")
        config["vision"] = {"model": str(base / trunk), "mmproj": str(base / vision["mmproj"])}
    check_strata_paths(config)
    return config


def remember_ready(run, binding, config):
    """Publish under the supervisor's control lock, after authenticated readiness."""
    if binding["engine"] == "basalt":
        config = {**config, "server": {key: val for key, val in config["server"].items()
                                       if key not in {"host", "port"}}}
    else:
        config = {key: val for key, val in config.items() if key in launcher.CONFIG_FIELDS}
    launcher.write_json(run.parent / "last-ready.json", {
        "schema": 1, "run": run.name, **binding, "config": config,
    })


def effective_text(service):
    """Values from the live Control objects, after argument shaping and retries."""
    engine = service.engine
    if not isinstance(getattr(engine, "spawn", None), tuple) or not engine.alive():
        return {}
    proc = engine.proc

    args = engine.spawn[1]
    observed = {"context": str(engine.max_context),
                "kv": engine.info.get("kv") or option(args, "--kv"),
                "resident": option(args, "--kv-resident"),
                "experts": option(args, "--expert-cache"),
                "reserve": option(args, "--vram-reserve-mib"),
                "elastic": "开" if "--vram-elastic" in args else "关",
                "vision": "开" if service.has_vision() else "关"}
    if option(args, "--mtp") is not None:
        observed.update(method="MTP", depth=option(args, "--spec"))
    elif not any(x == "--draft" or x.startswith("--draft-") for x in args):
        observed["method"] = "关闭"
    reader = service.vision
    if reader is not None and reader.alive():
        reader_proc, reader_args = reader.proc, reader.spawn[0]
        if reader.proc is reader_proc and reader.alive():
            observed.update(device="GPU" if "--gpu" in reader_args else "CPU",
                            tokens=option(reader_args, "--max-tokens"))
    if engine.proc is not proc or not engine.alive():
        return {}
    return {key: str(value) for key, value in observed.items() if value is not None}


def install_effective_metrics(server):
    # The launcher probes Control directly with its private bearer; this route
    # is not forwarded by the native gateway. Keep older Control builds usable.
    service = getattr(server, "Service", None)
    metrics = getattr(service, "metrics", None)
    if metrics is None:
        return

    def with_effective(self, *args, **kwargs):
        result = metrics(self, *args, **kwargs)
        try:
            result["native_effective"] = effective_text(self)
        except (AttributeError, IndexError, TypeError, ValueError):
            pass
        return result

    service.metrics = with_effective


def prepare_replay(source, engine, exe, install_root, version):
    record = launcher.read_json(launcher.STATE / "last-ready.json")
    if (record.get("schema"), record.get("source"), record.get("engine"),
            record.get("version"), record.get("executable")) != (1, str(source), engine, version, exe.name.lower()):
        raise launcher.LauncherError("上次就绪记录已更改，请重试。")
    if not source.is_file():
        raise launcher.LauncherError("上次的配置已移动或不可用；请在模型库重新导入并加载。")
    config = record["config"]
    if engine == "basalt":
        check_basalt_paths(config)
        preset = launcher.import_basalt(source, install_root, str(exe))
        preset["_native_basalt_config"] = config
        return preset
    # Replace only the engine executable and its own DLL directory. External
    # arguments and paths are the ones that actually passed readiness.
    old_root = Path(config["exe"]).parent
    config["exe"] = str(exe)
    config["lib_dirs"] = [str(exe.parent), *(value for value in config.get("lib_dirs", [])
                                              if Path(value) not in (old_root, exe.parent))]
    check_strata_paths(config)
    if record.get("advanced"):
        config["_replay_advanced"] = record["advanced"]
    return config


def share_only(port, exe, reauth=False):
    # Keep the existing private status pipe, job ownership and readiness gate.
    # The native gateway already owns the listener in both modes.
    if not stat.S_ISFIFO(os.fstat(sys.stdout.fileno()).st_mode):
        raise launcher.LauncherError("Desktop sharing requires a private stdout pipe.")
    stopped = launcher.desktop_stop_event()
    path = launcher.STATE / f"gateway-{port}.json"
    with launcher.try_lock(path.with_suffix(".lock")) as live:
        if not live:
            raise launcher.LauncherError("Gateway busy")
        def publish(remote):
            launcher.write_json(path, launcher.gateway_record(port, "running", remote))
        share = launcher.GatewayShare(port, exe, "native-launcher-preview", publish, sys.stdout.buffer)
        if reauth:
            share.command.append("-preview-reauth")
        try:
            publish({"phase": share.phase})
            while not stopped.wait(0.5):
                share.poll()
        finally:
            share.close()
            launcher.write_json(path, launcher.gateway_record(port, "stopped", {"phase": "stopped"}))


def elastic_args(args):
    result = []
    values = iter(args)
    for arg in values:
        flag, eq, _ = arg.partition("=")
        if flag in {"--kv-resident", "--vram-reserve-mib", "--ple-io", "--conversation-cache-mib",
                    "--conversation-spill", "--conversation-spill-mib", "--conversation-cache-dir"}:
            if not eq:
                next(values)
        elif flag != "--vram-elastic":
            result.append(arg)
    return result + ["--kv-resident", "32768", "--vram-reserve-mib", "512", "--vram-elastic",
                     "--ple-io", "mmap", "--conversation-cache-mib", "0"]


def apply_advanced(config, version, v, elastic, replay=False):
    gpu = config.get("gpu", 0)
    if (not config.get("model_name", "").strip() or type(gpu) is not int or gpu < 0
            or not option(config["args"], "--ple-gguf")):
        raise launcher.LauncherError("Unsupported advanced engine binding.")
    for key, choices in {"context": ("32768", "65536", "131072", "262144"),
                         "resident": ("20480", "32768", "65536"),
                         "kv": ("fp16", "int8"), "method": ("MTP", "关闭"), "depth": ("2", "3", "4"),
                         "elastic": ("开", "关", "自动"), "vision": ("开", "关"),
                         "device": ("CPU", "GPU"), "thinking": ("跟随", "开", "关")}.items():
        if v[key] not in choices:
            raise ValueError(key)
    for key, lo, hi in (("tokens", 64, 2048), ("reserve", 512, 8192), ("experts", 1, 8192)):
        if key == "experts" and v[key] == "auto":
            continue
        if not v[key].isascii() or not v[key].isdigit() or not lo <= int(v[key]) <= hi:
            raise ValueError(key)
    if int(v["resident"]) > int(v["context"]) or v["elastic"] == "开" and v["resident"] != "32768":
        raise ValueError("Invalid resident window")
    # A replay already has the exact engine argv that reached readiness.
    if not replay:
        args = config["args"]
        mtp = option(args, "--mtp")
        if not mtp or mtp.startswith("--") or any(a.partition("=")[0] in ("--draft", "--draft-model") for a in args):
            raise ValueError("Expected the original MTP profile")
        if gpu == 0 and (v["elastic"] == "开" or (v["elastic"] == "自动" and elastic and v["resident"] == "32768")):
            args = elastic_args(args)
        else:
            args = [a for a in args if a.partition("=")[0] != "--vram-elastic"]
        flags = {"--max-context": "context", "--kv": "kv", "--kv-resident": "resident",
                 "--expert-cache": "experts", "--vram-reserve-mib": "reserve"}
        out = []
        it = iter(args)
        for arg in it:
            flag, eq, _ = arg.partition("=")
            if flag in flags or flag in ("--mtp", "--spec", "--spec-min-p", "--max-ctx"):
                if not eq:
                    next(it)
            else:
                out.append(arg)
        for flag, key in flags.items():
            out.extend([flag, v[key]])
        on = v["method"] == "MTP"
        depth = v["depth"] if on else "2"
        if on:
            out.extend(["--mtp", mtp, "--spec-min-p", "0.5"])
        config.update(args=out+["--spec", depth], drafting="mtp" if on else "off",
                      qwen4_mtp_mode="on" if on else "off", qwen4_mtp_spec=int(depth))
    configure_vision(config, version, v)


def main():
    if len(sys.argv) == 3 and sys.argv[1] == "stop-owned":
        with launcher.control_lock():
            run = launcher.active_run()
            if not run or run.name != sys.argv[2] or not launcher.is_live(run):
                raise launcher.LauncherError("Managed run changed; stop canceled.")
            launcher.mark_manual_activity()
            launcher.request_stop(run)
        launcher.wait_stopped(run)
        state = launcher.read_json(run / "status.json")
        if state["phase"] != "stopped" or state.get("forced"):
            raise launcher.LauncherError(state.get("reason", "Model did not stop gracefully."))
        return 0
    if len(sys.argv) == 3 and sys.argv[1] == "pause-owned":
        with launcher.control_lock():
            run = launcher.active_run()
            if (not run or run.name != sys.argv[2] or not launcher.is_live(run)
                    or launcher.read_json(run / "status.json")["phase"] != "ready"
                    or (run / "stop").exists()):
                raise launcher.LauncherError("Managed run changed; image pause canceled.")
            launcher.request_stop(run)
        launcher.wait_stopped(run)
        print("stopped")
        return 0
    if len(sys.argv) == 4 and sys.argv[1] in ("share-only", "share-reauth"):
        return share_only(int(sys.argv[2]), Path(sys.argv[3]), sys.argv[1] == "share-reauth")
    parser = argparse.ArgumentParser()
    parser.add_argument("action", choices=("check", "start", "replay"))
    parser.add_argument("source", type=Path)
    parser.add_argument("engine", choices=("strata", "basalt"))
    parser.add_argument("exe", type=Path)
    parser.add_argument("root", type=Path)
    parser.add_argument("version")
    parser.add_argument("--elastic", action="store_true")
    parser.add_argument("--advanced", type=json.loads)
    args = parser.parse_args()
    if args.action == "replay":
        preset = prepare_replay(args.source, args.engine, args.exe, args.root, args.version)
        advanced = preset.pop("_replay_advanced", None)
    else:
        preset = prepare(args.source, args.engine, args.exe, args.root)
        advanced = args.advanced
    if advanced:
        apply_advanced(preset, args.version, advanced, args.elastic, args.action == "replay")
    elif args.engine == "strata":
        configure_vision(preset, args.version)
    if args.action == "check":
        print("ok")
        return 0
    launcher.STATE.mkdir(exist_ok=True)
    if args.engine == "strata":
        name = preset["model_name"]
        if (not advanced and args.elastic and preset.get("gpu", 0) == 0
                and option(preset["args"], "--mtp") and option(preset["args"], "--ple-gguf")):
            preset["args"] = elastic_args(preset["args"])
    else:
        first = preset["_native_basalt_config"]["models"][0]
        name = first.get("alias") or Path(first["model"]).stem
    preset["_native_launch"] = {
        "name": name, "source": str(args.source), "engine": args.engine,
        "version": args.version, "executable": args.exe.name.lower(),
    }
    if advanced:
        preset["_native_launch"]["advanced"] = advanced
    return launcher.start(str(args.root) if args.engine == "strata" else "", 150, preset=preset)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (launcher.LauncherError, OSError, ValueError, TypeError, AttributeError,
            KeyError, StopIteration, subprocess.SubprocessError) as exc:
        print(str(exc), file=sys.stderr)
        sys.exit(1)
