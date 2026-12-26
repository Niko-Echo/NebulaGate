"""Offline guardrails for generated sources and optional GPU telemetry."""
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
BRIDGE = ROOT / "cmd" / "nebulagate" / "bridge"


class NativeDependencies(unittest.TestCase):
    def test_embedded_bridge_matches_sources(self):
        for generated in BRIDGE.glob("*.py"):
            name = "preview_cache.py" if generated.name == "wincache.py" else generated.name
            self.assertEqual(generated.read_text(encoding="utf-8"),
                             (ROOT / "runtime-src" / name).read_text(encoding="utf-8"), name)
        launcher = (BRIDGE / "launcher.py").read_text(encoding="utf-8")
        self.assertIn("desktop_wake_enabled()", launcher)
        self.assertIn('"cache-cleaning"', launcher)
        self.assertIn("launcher.measured_cleanup(run)",
                      (BRIDGE / "preview_bridge.py").read_text(encoding="utf-8"))

    @unittest.skipUnless(sys.platform == "win32", "Windows driver adapter")
    def test_nvml_first_and_bounded_fallback(self):
        with patch.object(sys, "path", [str(BRIDGE), *sys.path]):
            import winresources as wr
        sample = wr.MonitorGPU()
        native = [{"index": 0, "temperature_c": 0}]
        with patch.object(wr, "nvml_sample", side_effect=[native, None, None, native]), \
                patch.object(wr, "find_nvidia_smi", return_value="fixture"), \
                patch.object(wr, "nvidia_sample", return_value=None) as cli:
            self.assertEqual(sample(), native)
            cli.assert_not_called()
            self.assertIsNone(sample())
            self.assertIsNone(sample())
            self.assertEqual(sample(), native)
            cli.assert_called_once_with("fixture")
