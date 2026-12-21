"""Test the generated native bridge without cleanup, elevation or a model."""

import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest.mock import patch
from uuid import uuid4

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "cmd" / "nebulagate" / "bridge"))
import launcher
import preview_bridge
import wincache


UNAVAILABLE = {"outcome": "skipped", "reason": "protected cache authorization is unavailable"}


class PreviewCacheTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.remove_fixture, tmp)
        self.state = Path(tmp.name)
        self.enterContext(patch.object(launcher, "STATE", self.state))
        self.enterContext(patch.dict(os.environ, {"NATIVE_PREVIEW_CACHE_CLIENT": ""}))
        self.previous = self.state / ("a" * 32)
        self.run = self.state / ("b" * 32)
        self.previous.mkdir()
        self.run.mkdir()
        launcher.write_json(self.state / "active.json", {"run": self.previous.name})
        launcher.record(self.previous, "stopped", forced=False)

    @staticmethod
    def remove_fixture(tmp):
        # Windows may keep a just-deleted file pending briefly after the
        # supervisor's atomic rename. Retry without hiding persistent errors.
        for attempt in range(10):
            try:
                tmp.cleanup()
                return
            except OSError as exc:
                if exc.winerror != 145 or attempt == 9:  # ERROR_DIR_NOT_EMPTY
                    raise
                time.sleep(0.05)

    def test_manual_cli_model_guard_and_unavailable(self):
        def cli():
            output = io.StringIO()
            with patch.object(sys, "argv", ["launcher.py", "cache-cleanup"]), patch.object(sys, "stdout", output):
                code = launcher.main()
            return code, json.loads(output.getvalue())

        with launcher.try_lock(self.previous / "live.lock"):
            self.assertEqual(cli(), (2, {"outcome": "skipped", "reason": "an owned model is active or starting"}))
        self.assertEqual(cli(), (2, UNAVAILABLE))

    def test_wake_and_idle_markers(self):
        old = self.state / "remote-wake-v1"
        new = self.state / "remote-wake-v2.json"
        for name in ("auto", "on"):
            old.write_text(name)
            self.assertTrue(launcher.desktop_wake_enabled())
        new.write_text('{"mode":"on"}')
        self.assertFalse(launcher.desktop_wake_enabled())
        for mode in ("off", "custom", "on"):
            launcher.write_json(new, dict(schema=2, mode=mode, idle_unload_min=10,
                                pause_on_game=True, pause_on_manual_unload=True,
                                wake_timeout_sec=120, cooldown_sec=10))
            self.assertEqual(launcher.desktop_wake_enabled(), mode != "off")
        for data in (b"", b"idle-grace-v1", b"idle-grace-v1x"):
            (self.run / "stop").write_bytes(data)
            self.assertEqual(launcher.idle_shutdown(self.run), data == b"idle-grace-v1")

    def test_automatic_cleanup_respects_eligibility(self):
        report = self.run / "cache-cleanup.json"
        with patch.object(wincache, "cleanup", wraps=wincache.cleanup) as cleanup:
            # The setting off skips the cleanup; a consented run still
            # reports the skip so the interface can say why.
            launcher.automatic_cache_cleanup(self.run, restoring=False)
            cleanup.assert_not_called()
            self.assertFalse(report.exists())
            launcher.automatic_cache_cleanup(self.run, restoring=False, cache_consent=True)
            self.assertEqual(launcher.read_json(report),
                             {"outcome": "skipped", "reason": "automatic cleanup is turned off"})
            launcher.write_json(self.state / "cache-auto.json", True)
            # Every actual load cleans first: the first run without any
            # previous model run, a force-stopped or crashed predecessor,
            # and an unattended game restore alike.
            launcher.automatic_cache_cleanup(self.run, restoring=False)
            launcher.record(self.previous, "stopped", forced=True)
            launcher.automatic_cache_cleanup(self.run, restoring=False)
            launcher.record(self.previous, "failed", reason="crash")
            launcher.automatic_cache_cleanup(self.run, restoring=True)
            self.assertEqual(cleanup.call_count, 3)
            self.assertEqual(launcher.read_json(report), UNAVAILABLE)
            # A stop request for this run is the other skip.
            (self.run / "stop").touch()
            cleanup.reset_mock()
            launcher.automatic_cache_cleanup(self.run, restoring=False, cache_consent=True)
            cleanup.assert_not_called()
            self.assertEqual(launcher.read_json(report),
                             {"outcome": "skipped", "reason": "model stop requested"})

    def test_latest_measurement_and_marker(self):
        launcher.write_json(self.state / "cache-auto.json", True)
        marker = self.run / "cache-cleaning"
        def fake():
            self.assertTrue(marker.exists())
            return dict(outcome="completed", reason="private", observed_unix=123,
                        available_before_bytes=10, available_after_bytes=7, observed_delta_bytes=-3)
        with patch.object(wincache, "cleanup", side_effect=fake) as cleanup:
            launcher.automatic_cache_cleanup(self.run, restoring=False)
            cleanup.assert_called_once_with()
        self.assertFalse(marker.exists())
        self.assertTrue((self.run / "load-clean-start").exists())
        last = launcher.read_json(self.state / "cache-last.json")
        self.assertEqual(last["observed_delta_bytes"], -3)
        self.assertNotIn("reason", last)
        with patch.object(wincache, "cleanup", side_effect=OSError):
            launcher.automatic_cache_cleanup(self.run, restoring=False)
        self.assertFalse(marker.exists())
        self.assertEqual(launcher.read_json(self.state / "cache-last.json"), last)

    def test_cache_after_cli_roundtrip(self):
        def cli(*setting):
            output = io.StringIO()
            with patch.object(sys, "argv", ["launcher.py", "cache-after", *setting]), \
                    patch.object(sys, "stdout", output):
                self.assertEqual(launcher.main(), 0)
            return output.getvalue().strip()

        # A missing setting reads as off, and the echo confirms every write.
        self.assertEqual(cli(), "off")
        self.assertEqual(cli("on"), "on")
        self.assertIs(launcher.read_json(self.state / "cache-after.json"), True)
        self.assertEqual(cli(), "on")
        self.assertEqual(cli("off"), "off")
        self.assertIs(launcher.read_json(self.state / "cache-after.json"), False)

    def test_automatic_after_cleanup_reports_and_marks(self):
        report, marker = self.run / "cache-after.json", self.state / "cache-after-done.json"
        with patch.object(wincache, "cleanup", wraps=wincache.cleanup) as cleanup:
            # The independent switch off writes neither a report nor a marker.
            launcher.automatic_cache_after(self.run)
            cleanup.assert_not_called()
            self.assertFalse(report.exists())
            self.assertFalse(marker.exists())
            # With no client deployed, the helper's skip reason is reported
            # as-is and marked for the next pre-load pass to coordinate with.
            launcher.write_json(self.state / "cache-after.json", True)
            launcher.automatic_cache_after(self.run)
            cleanup.assert_called_once_with()
            self.assertEqual(launcher.read_json(report), UNAVAILABLE)
            self.assertEqual(launcher.read_json(marker), {"run": self.run.name, "outcome": "skipped"})

    def test_preload_skips_completed_after_cleanup(self):
        launcher.write_json(self.state / "cache-auto.json", True)
        report = self.run / "cache-cleanup.json"
        with patch.object(wincache, "cleanup", wraps=wincache.cleanup) as cleanup:
            # A completed after-unload cleanup of the unload this load follows
            # means the pre-load pass skips, and says why under consent.
            receipt = self.state / "cache-after-done.json"
            launcher.write_json(receipt, {"run": self.previous.name, "outcome": "completed"})
            # Windows filesystem and Python wall clocks can round differently
            # at age zero. Exercise the interior of the fresh receipt window.
            fresh = time.time() - 1
            os.utime(receipt, (fresh, fresh))
            launcher.automatic_cache_cleanup(self.run, restoring=False, cache_consent=True)
            cleanup.assert_not_called()
            self.assertEqual(launcher.read_json(report),
                             {"outcome": "skipped", "reason": "already cleaned after unload"})
            self.assertFalse((self.state / "cache-after-done.json").exists())
            # Only fresh, complete receipts can cover the next load.
            launcher.write_json(receipt, {"run": self.previous.name, "outcome": "completed"})
            os.utime(receipt, (1, 1))
            launcher.automatic_cache_cleanup(self.run, restoring=False, cache_consent=True)
            cleanup.assert_called_once_with()
            for outcome in ("failed", "skipped", "partial"):
                launcher.write_json(self.state / "cache-after-done.json",
                                    {"run": self.previous.name, "outcome": outcome})
                cleanup.reset_mock()
                launcher.automatic_cache_cleanup(self.run, restoring=False, cache_consent=True)
                cleanup.assert_called_once_with()
                self.assertEqual(launcher.read_json(report), UNAVAILABLE)
            # The marker of this very run does not exempt its own load.
            launcher.write_json(self.state / "cache-after-done.json",
                                {"run": self.run.name, "outcome": "completed"})
            cleanup.reset_mock()
            launcher.automatic_cache_cleanup(self.run, restoring=False, cache_consent=True)
            cleanup.assert_called_once_with()

    def test_local_files_and_legacy_supervisor_consent_do_not_authorize(self):
        launcher.write_json(self.state / "cache-auto.json", True)
        launcher.write_json(self.state / "cache-authorization.json", {"enabled": True, "task": "fixture"})
        for restoring in (False, True):
            launcher.automatic_cache_cleanup(self.run, restoring=restoring, cache_consent=True)
            self.assertEqual(launcher.read_json(self.run / "cache-cleanup.json"), UNAVAILABLE)

    def test_native_manual_cli_does_not_accept_legacy_consent(self):
        for action in ("start", "replay", "check"):
            with patch.object(sys, "argv", ["preview_bridge.py", action, "fixture", "strata",
                                           "fixture", "fixture", "version", "--cache-consent"]), \
                    patch.object(launcher, "start") as start, patch("sys.stderr", new_callable=io.StringIO):
                with self.assertRaises(SystemExit) as exit:
                    preview_bridge.main()
                self.assertEqual(exit.exception.code, 2)
                start.assert_not_called()

    def isolate_guard(self):
        # Keep the Win32 lock protocol but isolate the object and disk path
        # from an installed launcher or a model that is already running.
        name = rf"Global\NativeLauncher.Cache.Test.{uuid4().hex}"
        self.enterContext(patch.object(wincache, "MODEL_MUTEX_NAME", name))

        def fixture_windows_directory(buffer, size):
            buffer.value = str(self.state)
            return len(buffer.value)

        self.enterContext(patch.object(wincache, "windows_directory", side_effect=fixture_windows_directory))
        return name

    def test_supervisor_continues_loading_with_existing_model_guard(self):
        launcher.write_json(self.state / "cache-auto.json", True)
        launcher.write_json(self.run / "preset.json", {"model_name": "fixture"})
        name = self.isolate_guard()

        def server(*args):
            self.assertEqual(launcher.read_json(self.run / "cache-cleanup.json"), UNAVAILABLE)
            # The bootstrap mutex must block a different process even before
            # the protected deployment and its model.guard file exist.
            check = r"""
import ctypes as c
from ctypes import wintypes as w
import sys
k = c.WinDLL("kernel32", use_last_error=True)
k.OpenMutexW.argtypes = (w.DWORD, w.BOOL, w.LPCWSTR)
k.OpenMutexW.restype = w.HANDLE
k.WaitForSingleObject.argtypes = (w.HANDLE, w.DWORD)
k.WaitForSingleObject.restype = w.DWORD
k.CloseHandle.argtypes = (w.HANDLE,)
h = k.OpenMutexW(0x100000, False, sys.argv[1])
if not h:
    raise c.WinError(c.get_last_error())
try:
    sys.exit(0 if k.WaitForSingleObject(h, 0) == 258 else 1)
finally:
    k.CloseHandle(h)
"""
            result = subprocess.run([sys.executable, "-B", "-c", check, name],
                                    capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 0, result.stderr)
            return False
        with patch.object(launcher, "run_server", side_effect=server) as worker:
            self.assertEqual(launcher.supervise(self.run, "", 150), 0)
        worker.assert_called_once()

    def test_supervisor_reports_after_unload_cleanup(self):
        launcher.write_json(self.state / "cache-auto.json", True)
        launcher.write_json(self.state / "cache-after.json", True)
        launcher.write_json(self.run / "preset.json", {"model_name": "fixture"})
        self.isolate_guard()
        # The after-unload pass runs once the model guard is released, and
        # its report plus marker survive the supervisor's exit.
        with patch.object(launcher, "run_server", return_value=False) as worker:
            self.assertEqual(launcher.supervise(self.run, "", 150), 0)
        worker.assert_called_once()
        self.assertEqual(launcher.read_json(self.run / "cache-cleanup.json"), UNAVAILABLE)
        self.assertEqual(launcher.read_json(self.run / "cache-after.json"), UNAVAILABLE)
        self.assertEqual(launcher.read_json(self.state / "cache-after-done.json"),
                         {"run": self.run.name, "outcome": "skipped"})


if __name__ == "__main__":
    unittest.main()
