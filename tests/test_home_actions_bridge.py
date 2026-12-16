"""Basalt replay checks against the generated bridge, with no worker process."""

import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "cmd" / "nebulagate" / "bridge"))
import launcher
import preview_bridge


class BasaltSnapshotTests(unittest.TestCase):
    def test_elastic_profile(self):
        source = ["--native", "fixture", "--kv-resident=20480", "--vram-elastic",
                  "--conversation-cache-dir", "spill", "--conversation-cache-mib", "512"]
        args = preview_bridge.elastic_args(source)
        self.assertEqual(args[:2], source[:2])
        self.assertEqual(args.count("--vram-elastic"), 1)
        self.assertEqual(args[args.index("--kv-resident")+1], "32768")
        self.assertNotIn("spill", args)
        self.assertEqual(args, preview_bridge.elastic_args(args))

    def test_actual_normalized_basalt_config_round_trips(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(launcher, "STATE", Path(tmp)):
            state = Path(tmp)
            exe = state / "bin" / "basalt.exe"
            exe.parent.mkdir()
            exe.touch()
            weights = state / "fixture.pack"
            weights.touch()
            source = state / "model.json"
            source.write_text(json.dumps({
                "version": 2, "models": [{"model": weights.name, "alias": "first", "context": 1234}],
                "server": {"lazy": True, "host": "192.0.2.1", "port": 4321},
            }), encoding="utf-8")
            run = state / ("b" * 32)
            run.mkdir()
            preset = preview_bridge.prepare(source, "basalt", exe, state)
            preset["_native_launch"] = {"name": "first", "source": str(source), "engine": "basalt",
                                        "version": "0.7.2", "executable": exe.name}
            # This edit happens between validation and supervisor startup.
            source.write_text("{}", encoding="utf-8")
            original_record = launcher.record

            def mark_ready(run, phase, **details):
                original_record(run, phase, **details)
                (run / "stop").touch()

            worker = Mock()
            worker.poll.return_value = None
            worker.wait.return_value = 0
            with patch.object(launcher, "Job") as job, patch.object(launcher.subprocess, "Popen", return_value=worker), \
                    patch.object(launcher, "record", side_effect=mark_ready), \
                    patch.object(launcher, "await_ready", side_effect=lambda run, worker, config, key, timeout, port: port):
                job.return_value.__enter__.return_value.has_processes.return_value = False
                launcher.run_server(run, "", preset, "fixture-key", 1, "basalt")

            actual = launcher.read_json(run / "config.json")
            ready = launcher.read_json(state / "last-ready.json")
            self.assertEqual(ready["version"], "0.7.2")
            self.assertEqual(ready["config"]["server"], {"lazy": True})
            self.assertEqual(ready["config"]["models"], [{"model": str(weights), "alias": "first", "context": 1234}])
            self.assertEqual(actual["models"], ready["config"]["models"])
            self.assertEqual(actual["server"]["host"], "127.0.0.1")
            replay = preview_bridge.prepare_replay(source, "basalt", exe, state, "0.7.2")
            self.assertEqual(replay["_native_basalt_config"], ready["config"])
            with self.assertRaisesRegex(launcher.LauncherError, "记录已更改"):
                preview_bridge.prepare_replay(source, "basalt", exe, state, "0.7.1")
            weights.unlink()
            with self.assertRaisesRegex(launcher.LauncherError, "缺少外部文件"):
                preview_bridge.prepare_replay(source, "basalt", exe, state, "0.7.2")


if __name__ == "__main__":
    unittest.main()
