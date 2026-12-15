"""Root-cause probe for the streaming check: which hop turns SSE into JSON?

The live check saw HTTP 200 application/json (no [DONE]) for a request whose
body carries "stream": true. This probe sends the same payload shape to each
hop of the chain in turn - the engine server directly, the loopback gateway
and the tailnet remote URL - and reports the Content-Type and whether the
SSE terminator arrived. Small max_tokens keeps the real requests cheap.

Run: python -X utf8 -B probe_stream.py
"""

import json
import os
import sys
from pathlib import Path
from urllib.request import ProxyHandler, Request, build_opener

STATE = Path(os.environ["LOCALAPPDATA"]) / "NativeLauncherPreview" / "backend" / ".state"


def read_json(path):
    return json.loads(Path(path).read_text(encoding="utf-8"))


def opener():
    return build_opener(ProxyHandler({}))


ACTIVE = read_json(STATE / "active.json")["run"]
STATUS = read_json(STATE / ACTIVE / "status.json")
ENGINE = "http://127.0.0.1:%d/v1" % STATUS["port"]
ENGINE_KEY = (STATE / "api.key").read_text(encoding="ascii").strip()
GATEWAY_RECORD = read_json(STATE / "gateway-47834.json")
GATEWAY = GATEWAY_RECORD["gateway"]["url"].rstrip("/")
GATEWAY_KEY = (STATE / "gateway.key").read_text(encoding="ascii").strip()
REMOTE = GATEWAY_RECORD["remote"]["url"].rstrip("/")

PROMPT = "Count upward from 1, one number per line, without stopping."


def model_id():
    with opener().open(Request(REMOTE + "/models", headers={"Authorization": "Bearer " + GATEWAY_KEY}),
                       timeout=15) as response:
        return json.load(response)["data"][0]["id"]


def probe(name, url, key, model, stream):
    body = {"model": model, "messages": [{"role": "user", "content": PROMPT}],
            "max_tokens": 24, "temperature": 0,
            "chat_template_kwargs": {"enable_thinking": False}}
    if stream:
        body["stream"] = True
    request = Request(url + "/chat/completions", data=json.dumps(body).encode(),
                      headers={"Authorization": "Bearer " + key, "Content-Type": "application/json"})
    with opener().open(request, timeout=180) as response:
        content_type = response.headers.get("Content-Type")
        # Keep-alive comments precede the first chunk; read until the SSE
        # terminator (or a generous line cap) instead of stopping early.
        done, head, seen = False, [], 0
        for line in response:
            seen += 1
            if len(head) < 4:
                head.append(line[:110].decode("utf-8", "replace").rstrip())
            if line.startswith(b"data: ") and line[6:].strip() == b"[DONE]":
                done = True
                break
            if seen > 4000:
                break
        print(f"{name}: HTTP {response.status} Content-Type={content_type!r} done={done} lines={seen}")
        for text in head:
            print("    " + text)
        return content_type, done


def main():
    model = model_id()
    print(f"run={ACTIVE} engine={ENGINE} gateway={GATEWAY} remote={REMOTE} model={model}")
    passed = True
    for name, url, key in (("engine-direct ", ENGINE, ENGINE_KEY),
                           ("gateway-local", GATEWAY, GATEWAY_KEY),
                           ("tailnet-remote", REMOTE, GATEWAY_KEY)):
        content_type, done = probe(name + " stream", url, key, model, True)
        passed &= "text/event-stream" in (content_type or "") and done
    content_type, done = probe("gateway-local non-stream", GATEWAY, GATEWAY_KEY, model, False)
    passed &= "application/json" in (content_type or "") and not done
    print("PASS: every hop streamed and terminated with [DONE]." if passed
          else "FAIL: a hop answered JSON where SSE was expected.")
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
