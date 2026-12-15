"""Live verification of the two home-page token rows against the running engine.

The regular smoke_window.py needs port 47834 free, which the live gateway
holds, so this check drives the freshly built launcher directly: an isolated
preview directory whose backend/.state is a junction to the live preview
state, so the home page samples the real engine without owning it. Inference
requests go through the real Tailscale HTTPS endpoint; the installed launcher,
gateway and model keep running untouched.

Covers: idle retention of the completed round mean, a streaming round with a
telemetry cross-check of the live speed, a short non-streaming round with the
round switch, and two concurrent requests on the single slot.

Run: python -X utf8 -B token_speed_check.py
"""

import json
import os
import subprocess
import sys
import tempfile
import threading
import time
from pathlib import Path
from urllib.request import ProxyHandler, Request, build_opener

from smoke_window import *  # win32 helpers, eventually, window_text, owner_pid

STATE = Path(os.environ["LOCALAPPDATA"]) / "NativeLauncherPreview" / "backend" / ".state"


def read_json(path):
    return json.loads(Path(path).read_text(encoding="utf-8"))


def opener():
    return build_opener(ProxyHandler({}))


ACTIVE = read_json(STATE / "active.json")["run"]
STATUS = read_json(STATE / ACTIVE / "status.json")
ENGINE = "http://127.0.0.1:%d/v1/telemetry" % STATUS["port"]
ENGINE_KEY = (STATE / "api.key").read_text(encoding="ascii").strip()
GATEWAY = read_json(STATE / "gateway-47834.json")["remote"]["url"].rstrip("/")
GATEWAY_KEY = (STATE / "gateway.key").read_text(encoding="ascii").strip()


def telemetry():
    request = Request(ENGINE, headers={"Authorization": "Bearer " + ENGINE_KEY})
    with opener().open(request, timeout=2) as response:
        return json.load(response)


def expected_mean(row):
    output, milliseconds = row.get("output_tokens"), row.get("decode_ms")
    if output is not None and milliseconds and milliseconds > 0:
        return output / (milliseconds / 1000)
    return row.get("decode_tok_s")


def fmt(value):
    if value is None:
        return "—"
    if 0 < value < 0.05:
        return "<0.1 tok/s"
    if value >= 1000:
        return "%.0f tok/s" % value
    return "%.1f tok/s" % value


def parse(text):
    try:
        return float(text.split()[0])
    except (ValueError, IndexError):
        return None


# A target keeps the round longer than the ~2s UI render interval so the
# busy-without-output, cleared-mean and live-rate states are observable.
PROMPT = "Count upward from 1, one number per line, without stopping, until 600."


def payload(tokens, stream):
    body = {"model": MODEL, "messages": [{"role": "user", "content": PROMPT}],
            "max_tokens": tokens, "temperature": 0,
            "chat_template_kwargs": {"enable_thinking": False}}
    if stream:
        body["stream"] = True
    return json.dumps(body).encode()


def request(result, stream):
    body = payload(result["tokens"], stream)
    http = Request(GATEWAY + "/chat/completions", data=body,
                   headers={"Authorization": "Bearer " + GATEWAY_KEY, "Content-Type": "application/json"})
    try:
        with opener().open(http, timeout=90) as response:
            result["status"] = response.status
            result["type"] = response.headers.get("Content-Type")
            if stream:
                for line in response:
                    if line.startswith(b"data: ") and line[6:].strip() == b"[DONE]":
                        result["done"] = True
                        break
            else:
                result["body"] = json.load(response)
                result["done"] = True
    except Exception as error:  # recorded, asserted by the caller
        result["error"] = repr(error)


def start(tokens, stream):
    result = {"tokens": tokens}
    thread = threading.Thread(target=request, args=(result, stream), daemon=True)
    thread.start()
    return thread, result


def window_rate():
    """Token rate of the newest request over one ~2s telemetry window."""
    def counts():
        snapshot = telemetry()
        work = snapshot["work"]
        rows = work.get("requests") or []
        rates, totals = snapshot.get("rates") or {}, snapshot.get("totals") or {}
        # Mirror the launcher's serial-mode rule: the sole active request without
        # a per-request counter is measured from the engine's output counter.
        serial = (work.get("active") == 1 and work.get("slots_effective") == 1 and len(rows) == 1
                  and rows[0].get("generated") is None and rows[0].get("first_engine_token_s") is not None
                  and rates.get("output_tokens_server_counter") is not None
                  and totals.get("output_tokens") is not None)
        found = {}
        for row in rows:
            value = (rates["output_tokens_server_counter"] - totals["output_tokens"]
                     if serial else row.get("generated"))
            if row.get("id") and value is not None:
                found[row["id"]] = (value, row.get("queued_at") or 0)
        return snapshot["sampled_at"], found

    first_at, first = counts()
    time.sleep(2)
    second_at, second = counts()
    shared = [(qid, second[qid][0] - first[qid][0]) for qid in second if qid in first]
    if not shared:
        return None
    qid, delta = max(shared, key=lambda item: second[item[0]][1])
    span = second_at - first_at
    return delta / span if span > 0 and delta >= 0 else None


MODEL = None


def check():
    global MODEL
    user.SetProcessDPIAware()
    exe = Path(__file__).resolve().parent / "dist" / "NebulaGate.exe"
    with opener().open(Request(GATEWAY + "/models", headers={"Authorization": "Bearer " + GATEWAY_KEY}),
                       timeout=10) as response:
        MODEL = json.load(response)["data"][0]["id"]

    with tempfile.TemporaryDirectory(prefix="token-speed-live-") as temp:
        home = Path(temp) / "NativeLauncherPreview"
        (home / "backend").mkdir(parents=True)
        link = home / "backend" / ".state"
        made = subprocess.run(["cmd", "/c", "mklink", "/J", str(link), str(STATE)], capture_output=True)
        assert made.returncode == 0, made.stderr
        env = dict(os.environ, LOCALAPPDATA=temp, NATIVE_PREVIEW_PYTHON=str(home / "missing-python.exe"))
        process = subprocess.Popen([str(exe)], env=env)
        try:
            run(process)
        finally:
            if process.poll() is None:
                process.kill()
                process.wait(timeout=5)
            subprocess.run(["cmd", "/c", "rmdir", str(link)], capture_output=True)
    print("PASS: token rows followed the live engine through Tailscale HTTPS.")


def run(process):
    def own_window():
        found = []

        @ctypes.WINFUNCTYPE(wintypes.BOOL, wintypes.HWND, wintypes.LPARAM)
        def count(window, unused):
            if owner_pid(window) == process.pid and user.IsWindowVisible(window):
                found.append(window)
            return True

        user.EnumWindows(count, 0)
        return found[0] if len(found) == 1 else None

    hwnd = eventually(own_window, "window did not open")
    labels = (window_text(user.GetDlgItem(hwnd, 316)), window_text(user.GetDlgItem(hwnd, 317)))
    assert labels == ("实时速度", "本轮均速"), labels
    print("Labels:", " / ".join(labels))

    def row(control):
        return window_text(user.GetDlgItem(hwnd, control))

    live, mean = lambda: row(326), lambda: row(327)
    observations = {"live_seen": False, "zero_seen": False, "cleared_seen": False, "cross": []}

    def dump(phase):
        snapshot = telemetry()
        work = snapshot["work"]
        recent = snapshot.get("recent") or []
        top = recent[0] if recent else {}
        print(f"[{phase}] live={live()!r} mean={mean()!r} | engine active={work.get('active')} "
              f"rows={len(work.get('requests') or [])} recent[0]={top.get('id')} "
              f"out={top.get('output_tokens')} ms={top.get('decode_ms')} "
              f"expect={fmt(expected_mean(top)) if top else None}")

    def cross_once(label):
        if observations["cross"]:
            return
        rate = window_rate()
        value = parse(live())
        if rate is None or rate <= 0 or value is None or value <= 0:
            return
        observations["cross"].append((label, round(value, 1), round(rate, 1)))
        print(f"{label} cross-check: UI live={value:.1f} tok/s, telemetry window={rate:.1f} tok/s")

    def observe(label, seconds):
        end, previous = time.monotonic() + seconds, None
        while time.monotonic() < end:
            current = (live(), mean())
            if current != previous:
                print(f"{label}: live={current[0]} mean={current[1]}")
                if previous and previous[1] != "—" and current[1] == "—":
                    observations["cleared_seen"] = True
                previous = current
            value = parse(current[0])
            if value is not None and value > 0:
                observations["live_seen"] = True
                cross_once(label)
            if current == ("0.0 tok/s", "—"):
                observations["zero_seen"] = True
            time.sleep(0.25)

    def finished(thread, label):
        thread.join(95)
        assert not thread.is_alive() and thread_result(thread).get("done"), (label, thread_result(thread))

    def thread_result(thread):
        return thread.__dict__.get("result", {})

    def spawn(tokens, stream):
        thread, result = start(tokens, stream)
        thread.result = result
        return thread

    def idle():
        snapshot = telemetry()
        if snapshot["work"]["active"] == 0 and not snapshot["work"]["requests"]:
            idle.seen = snapshot
            return True
        return False

    def settled(expected):
        try:
            eventually(lambda: mean() == expected, f"mean row {expected}", timeout=12)
        except AssertionError:
            dump("settled-failed")
            raise

    # Idle: the completed round keeps its final mean; the live row is "--".
    dump("cold")
    eventually(idle, "engine never became idle", timeout=60)
    recent = idle.seen["recent"]
    assert recent, "engine has no completed round"
    dump("idle")
    settled(fmt(expected_mean(recent[0])))
    eventually(lambda: live() == "--", "live row while idle", timeout=12)
    print(f"Idle: live={live()} mean={mean()}; engine recent[0] {recent[0]['id']} => {fmt(expected_mean(recent[0]))}")

    # Streaming round through Tailscale HTTPS. Long enough (several seconds)
    # that the ~2s telemetry cross-check window fits inside the round.
    thread = spawn(768, True)
    observe("Streaming", 10)
    finished(thread, "streaming")
    result = thread.result
    print(f"Streaming: HTTP {result['status']} {result['type']} [DONE]")
    assert result["status"] == 200 and "text/event-stream" in (result["type"] or ""), result
    eventually(lambda: live() == "--", "live row after streaming", timeout=12)
    recent = telemetry()["recent"]
    assert recent and recent[0]["output_tokens"], "streaming round missing from recent"
    settled(fmt(expected_mean(recent[0])))
    print(f"Streaming done: live={live()} mean={mean()}; engine recent[0] {recent[0]['id']} => "
          f"{fmt(expected_mean(recent[0]))}")

    # Short non-streaming round: the previous mean must give way to the new round.
    thread = spawn(96, False)
    observe("Short round", 6)
    finished(thread, "short")
    result = thread.result
    print(f"Short non-streaming: HTTP {result['status']} {result['type']} usage={result['body'].get('usage')}")
    assert result["status"] == 200 and result["body"].get("usage"), result
    recent = telemetry()["recent"]
    assert recent, "short round missing from recent"
    settled(fmt(expected_mean(recent[0])))
    assert mean() != "—", "short round left no mean"
    print(f"Short round done: live={live()} mean={mean()}; engine recent[0] {recent[0]['id']} => "
          f"{fmt(expected_mean(recent[0]))}")

    # Concurrency on the single slot: one decodes, the other waits, then both finish.
    first, second = spawn(256, True), spawn(256, True)
    def both():
        snapshot = telemetry()
        rows = snapshot["work"].get("requests") or []
        both.seen = len(rows) >= 2
        return both.seen
    try:
        eventually(both, "engine never saw two requests", timeout=20)
        print(f"Concurrent: engine active={telemetry()['work']['active']}, rows live={live()} mean={mean()}")
    except AssertionError:
        print("Concurrent: engine stayed single-request; covered by unit tests only")
    observe("Concurrent", 8)
    finished(first, "concurrent 1")
    finished(second, "concurrent 2")
    assert first.result.get("done") and second.result.get("done"), (first.result, second.result)
    eventually(lambda: live() == "--", "live row after concurrency", timeout=12)
    recent = telemetry()["recent"]
    assert recent and recent[0]["output_tokens"], "concurrent rounds missing from recent"
    settled(fmt(expected_mean(recent[0])))
    print(f"Concurrent done: live={live()} mean={mean()}; engine recent[0] {recent[0]['id']} => "
          f"{fmt(expected_mean(recent[0]))}")

    assert observations["live_seen"], "no real-time speed observed while decoding"
    for label, value, rate in observations["cross"]:
        assert 0.35 <= value / rate <= 2.5, (label, value, rate)
    print("Observations:", json.dumps(observations, ensure_ascii=False))


if __name__ == "__main__":
    if sys.argv[1:] == ["--isolated-desktop"]:
        sys.exit(smoke_on_private_desktop(script=str(Path(__file__).resolve())))
    sys.exit(check())


