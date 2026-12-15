"""Polling and session state for the foreground game watcher."""

import ntpath
from pathlib import PureWindowsPath


def exe_path(value):
    # Treat Win32 extended-length prefixes as alternate spellings of DOS/UNC paths.
    value = ntpath.normcase(value)
    if value.startswith("\\\\?\\unc\\"):
        value = "\\\\" + value[8:]
    elif value.startswith("\\\\?\\"):
        value = value[4:]
    normalized = ntpath.normpath(value)
    path = PureWindowsPath(normalized)
    if (not path.is_absolute() or path.suffix != ".exe"
            or any(char in value for char in "\0*?") or value.endswith("\\")):
        raise ValueError("Use a full Windows EXE path.")
    return normalized


class GameWatch:
    def __init__(self, paths, debounce, *, pause, activity, is_live, resume, resume_phase):
        self.paths = paths
        self.debounce = debounce
        self.pause = pause
        self.activity = activity
        self.is_live = is_live
        self.resume = resume
        self.resume_phase = resume_phase
        self.session = False
        self.clear_since = None
        self.paused = None
        self.resuming = None
        self.failed = False

    def poll(self, process_paths, now):
        matches = self.paths.intersection(process_paths)
        if self.paused is not None and self.paused["activity"] != self.activity():
            self.paused = None
        if self.resuming is not None:
            attempt, activity = self.resuming
            phase = self.resume_phase(attempt)
            superseded = activity != self.activity()
            if superseded or phase != "starting":
                self.failed = phase == "failed" and not superseded
                self.resuming = None

        if matches:
            if not self.session:
                self.session = True
                self.failed = False
                # Decide once, at entry. A run started later belongs to the user.
                self.paused = self.pause()
            self.clear_since = None
        elif self.session:
            if self.clear_since is None:
                self.clear_since = now
            if now - self.clear_since >= self.debounce and (
                self.paused is None or not self.is_live(self.paused)
            ):
                self.session = False
                if self.paused is not None:
                    attempt = self.resume(self.paused)
                    if attempt is not None:
                        self.resuming = attempt, self.paused["activity"]
                    self.paused = None

        if self.session:
            return {"phase": "waiting", "restore_pending": self.paused is not None,
                    "debouncing": self.clear_since is not None}
        if self.resuming is not None:
            return {"phase": "resuming"}
        return {"phase": "failed" if self.failed else "idle"}
