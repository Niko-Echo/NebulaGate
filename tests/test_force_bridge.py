"""No engine, model or external state. Exercise both sides of supervisor spawn."""
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "cmd" / "nebulagate" / "bridge"))
import launcher
import preview_bridge as bridge


class PendingRunTests(unittest.TestCase):
    def test_canceled_before_and_after_spawn(self):
        token = "c" * 32
        with tempfile.TemporaryDirectory() as tmp, patch.object(launcher, "STATE", Path(tmp)), \
                patch.dict(os.environ, NATIVE_PREVIEW_RUN=token):
            run = bridge.allocate_run({})
            self.assertEqual(run, Path(tmp) / token)
            self.assertNotIn("NATIVE_PREVIEW_RUN", os.environ)
            run.mkdir()
            launcher.write_json(run / "preset.json", {"model_name": "fixture"})
            (Path(tmp) / ("cancel-" + token)).touch()
            os.environ["NATIVE_PREVIEW_RUN"] = token
            with self.assertRaises(launcher.LauncherError):
                bridge.allocate_run({})
            with patch.object(launcher, "run_server") as server, \
                    patch.object(launcher, "automatic_cache_cleanup") as cleanup:
                self.assertEqual(launcher.supervise(run, "", 1), 1)
                self.assertIsNone(launcher.active_run())
                server.assert_not_called()
                cleanup.assert_not_called()

    def test_normal_stop_cannot_follow_switch(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(launcher, "STATE", Path(tmp)), \
                patch.object(sys, "argv", ["fixture", "stop-owned", "a" * 32]):
            run = Path(tmp) / ("b" * 32)
            run.mkdir()
            launcher.write_json(Path(tmp) / "active.json", {"run": run.name})
            with self.assertRaises(launcher.LauncherError):
                bridge.main()
            self.assertFalse((run / "stop").exists())
