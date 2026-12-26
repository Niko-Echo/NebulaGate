"""Offline: exercise the actual CLI parser, Control argv and ready replay, never start a server."""
import os
import json
from pathlib import Path
import sys
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import patch

root = Path(__file__).resolve().parent.parent
sys.path[:0] = [str(root / "cmd" / "nebulagate" / "bridge"), "E:/Strata/control"]
import preview_bridge as bridge
import launcher
from serve import server

local = Path(os.environ["LOCALAPPDATA"]) / "Strata"
src = local / "install" / ("strata-" + bridge.MIAOMIAO + ".json")
exe = local / "components/shapes/q4_lite/engine/0.1.74-windows-x86_64-cuda-cuda13/strata.exe"
values = dict(context="65536", kv="fp16", resident="32768", method="MTP", depth="4",
              experts="512", reserve="2048", elastic="开", vision="开", device="GPU",
              tokens="512", thinking="关")


class Advanced(unittest.TestCase):
    def launch(self, tmp, v, action="start"):
        argv = ["bridge", action, str(src), "strata", str(exe), "E:/Strata/control", "0.1.74"]
        if v:
            argv += ["--advanced", json.dumps(v, ensure_ascii=False), "--elastic"]
        with patch.object(launcher, "STATE", tmp), patch.object(launcher, "start") as start, \
                patch.object(sys, "argv", argv):
            bridge.main()
            cfg = start.call_args.kwargs["preset"]
            binding = cfg.pop("_native_launch")
            launcher.write_json(tmp / "run.json", cfg)
            bridge.remember_ready(tmp / "run", binding, cfg)
            return cfg

    def test_args(self):
        with tempfile.TemporaryDirectory() as td:
            tmp = Path(td)
            for on in (True, False):
                v = values if on else dict(values, vision="关", method="关闭", elastic="关",
                                           resident="20480", kv="int8", experts="auto")
                cfg = self.launch(tmp, v)
                self.assertEqual(cfg, self.launch(tmp, None, "replay"))
                args = server.engine_args(cfg, str(exe), announce=False)
                print(args)
                for flag, val in (("--spec", "4" if on else "2"), ("--expert-cache", v["experts"]),
                                  ("--max-context", "65536"), ("--kv", v["kv"]),
                                  ("--kv-resident", v["resident"]), ("--vram-reserve-mib", "2048")):
                    self.assertEqual(args.count(flag), 1, flag)
                    self.assertEqual(args[args.index(flag)+1], val, flag)
                for flag in ("--mtp", "--spec-min-p", "--vision", "--vram-elastic"):
                    self.assertEqual(flag in args, on, flag)
                if on:
                    reader = server.Vision.reader_args(cfg["vision"])
                    self.assertIn("--gpu", reader)
                    self.assertEqual(reader[reader.index("--max-tokens")+1], "512")
                else:
                    self.assertNotIn("vision", cfg)

    def test_invalid(self):
        cfg = bridge.prepare(src, "strata", exe, None)
        for v in (dict(values, depth="8"), dict(values, resident="8192"), dict(values, experts="1 --bad")):
            with self.assertRaises(ValueError):
                bridge.apply_advanced(cfg, "0.1.74", v, True)
        with self.assertRaises(launcher.LauncherError):
            bridge.apply_advanced(dict(cfg, gpu=-1), "0.1.75", values, True)
        other = dict(cfg, gpu=1)
        bridge.apply_advanced(other, "0.1.75", values, True)
        self.assertEqual(other["gpu"], 1)
        self.assertNotIn("--vram-elastic", other["args"])

    def test_custom_binding(self):
        with tempfile.TemporaryDirectory() as td:
            base = Path(td)
            for name in ("strata.exe", "strata-vision.exe", "model.gguf", "ple.gguf", "draft.gguf", "proj.gguf"):
                (base / name).touch()
            source = base / "source.json"
            doc = dict(model_name="custom", exe="strata.exe", gpu=0,
                       args=["--native=model.gguf", "--ple-gguf=ple.gguf", "--mtp=draft.gguf"])
            for visual in (False, True):
                if visual:
                    doc["vision"] = {"mmproj": "proj.gguf", "exe": "ignored.exe"}
                source.write_text(json.dumps(doc))
                cfg = bridge.prepare(source, "strata", base / "strata.exe", None)
                bridge.apply_advanced(cfg, "0.1.77", dict(values, vision="开" if visual else "关"), True)
                self.assertEqual(bridge.option(cfg["args"], "--mtp"), str(base / "draft.gguf"))
                self.assertEqual("--vision" in cfg["args"], visual)
                if visual:
                    self.assertEqual(cfg["vision"]["exe"], str(base / "strata-vision.exe"))
                    self.assertEqual(cfg["vision"]["mmproj"], str(base / "proj.gguf"))
                    self.assertEqual(cfg["vision"]["model"], str(base / "model.gguf"))

    def test_effective_runtime(self):
        with tempfile.TemporaryDirectory() as td:
            cfg = self.launch(Path(td), values)
        args = server.engine_args(cfg, str(exe), announce=False)
        # Pretend Control relaunched without the drafter and the image reader
        # fell back to CPU. The saved settings still say MTP/GPU.
        idx = args.index("--mtp")
        del args[idx:idx + 2]
        args[args.index("--vram-reserve-mib") + 1] = "3072"
        engine = SimpleNamespace(spawn=(str(exe), args), proc=object(),
                                 max_context=32768, info={"kv": "int8"}, alive=lambda: True)
        reader = SimpleNamespace(
            spawn=(server.Vision.reader_args(dict(cfg["vision"], gpu=False)),),
            proc=object(), alive=lambda: True)

        class Service:
            model = "custom"
            vision = reader

            def has_vision(self):
                return True

            def metrics(self):
                return {"unchanged": True}

        svc = Service()
        svc.engine = engine
        bridge.install_effective_metrics(SimpleNamespace(Service=Service))
        self.assertEqual(svc.metrics(), {"unchanged": True, "native_effective": {
            "context": "32768", "kv": "int8", "resident": "32768", "experts": "512",
            "reserve": "3072", "elastic": "开", "vision": "开", "method": "关闭",
            "device": "CPU", "tokens": "512",
        }})
        reader.alive = lambda: False
        self.assertNotIn("device", svc.metrics()["native_effective"])
        self.assertNotIn("tokens", svc.metrics()["native_effective"])
        engine.alive = lambda: False
        self.assertEqual(svc.metrics()["native_effective"], {})


if __name__ == "__main__":
    unittest.main()
