"""Paseo stdio MCP adapter for NebulaGate's authenticated HTTP /mcp."""

import concurrent.futures
import http.client
import json
import os
import sys
import threading
from pathlib import Path
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


TOOL_TIMEOUT = 660
CONTROL_TIMEOUT = 10
MAX_REQUEST = 64 << 10
MAX_RESPONSE = 16 << 20
_port = os.getenv("NEBULAGATE_PORT", "")
if not (1 <= len(_port) <= 5 and _port.isascii() and _port.isdigit() and 1 <= int(_port) <= 65535):
    _port = "47834"
DEFAULT_URL = f"http://127.0.0.1:{int(_port)}/mcp"


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def load_config():
    url = os.environ.get("NATIVE_IMAGE_MCP_URL", DEFAULT_URL)
    target = urlsplit(url)
    if (
        target.path != "/mcp"
        or "?" in url
        or "#" in url
        or target.username is not None
        or not target.hostname
        or target.scheme != "https"
        and (target.scheme != "http" or target.hostname not in {"localhost", "127.0.0.1", "::1"})
    ):
        raise ValueError("Expected an exact loopback HTTP or HTTPS /mcp URL.")
    key = os.environ.get("NATIVE_IMAGE_MCP_KEY")
    if key is None and (key_file := os.environ.get("NATIVE_IMAGE_MCP_KEY_FILE")):
        with Path(key_file).open("rb") as stream:
            key = stream.read(513).decode("ascii").strip()
    if not key or len(key) > 512 or any(not 33 <= ord(c) <= 126 for c in key):
        raise ValueError("Configure a gateway bearer key in the adapter's environment.")
    return url, key


class Bridge:
    def __init__(self, url, key):
        self.url = url
        self.key = key
        self.session = ""
        self.protocol = ""
        self.stdout_lock = threading.Lock()

    def send(self, message):
        with self.stdout_lock:
            print(json.dumps(message, ensure_ascii=True, separators=(",", ":")), flush=True)

    def error(self, msg, code, text):
        if "id" in msg:
            self.send({"jsonrpc": "2.0", "id": msg["id"], "error": {"code": code, "message": text}})

    def forward(self, msg, body, timeout):
        headers = {
            "Authorization": "Bearer " + self.key,
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
        }
        if self.session:
            headers["Mcp-Session-Id"] = self.session
        if self.protocol:
            headers["MCP-Protocol-Version"] = self.protocol
        try:
            # Never send the bearer through a system proxy or follow a Location.
            opener = build_opener(ProxyHandler({}), NoRedirect())
            request = Request(self.url, data=body, headers=headers, method="POST")
            with opener.open(request, timeout=timeout) as response:
                if "id" not in msg:
                    return
                payload = response.read(MAX_RESPONSE + 1)
                if len(payload) > MAX_RESPONSE:
                    raise ValueError("Oversized response")
                reply = json.loads(payload)
                if not isinstance(reply, dict) or reply.get("jsonrpc") != "2.0" or reply.get("id") != msg["id"]:
                    raise ValueError("Invalid RPC response")
                if msg.get("method") == "initialize" and "result" in reply:
                    self.session = response.headers.get("Mcp-Session-Id", "")
                    self.protocol = reply["result"]["protocolVersion"]
                self.send(reply)
        except HTTPError as err:
            err.close()
            self.error(msg, -32000, f"NebulaGate /mcp HTTP {err.code}.")
        except (OSError, http.client.HTTPException, ValueError, KeyError, TypeError):
            self.error(msg, -32000, "NebulaGate /mcp unavailable or timed out.")

    def run(self):
        # Leave the reader free to forward cancellation and ping during a
        # long tools/call. No unbounded queue and no automatic network retry.
        with concurrent.futures.ThreadPoolExecutor(max_workers=1) as worker:
            active = None
            while line := sys.stdin.buffer.readline(MAX_REQUEST + 1):
                try:
                    if len(line) > MAX_REQUEST:
                        while not line.endswith(b"\n") and line:
                            line = sys.stdin.buffer.readline(MAX_REQUEST + 1)
                        raise ValueError("Oversized request")
                    msg = json.loads(line)
                    if not isinstance(msg, dict):
                        raise ValueError("Expected a JSON-RPC object")
                except ValueError:
                    self.error({"id": None}, -32700, "Invalid or oversized JSON-RPC input.")
                    continue
                body = line.rstrip(b"\r\n")
                if msg.get("method") == "tools/call" and "id" in msg:
                    if active is not None and not active.done():
                        self.error(msg, -32000, "Another image tool call is already active.")
                    else:
                        active = worker.submit(self.forward, msg, body, TOOL_TIMEOUT)
                else:
                    self.forward(msg, body, CONTROL_TIMEOUT)


def main():
    try:
        config = load_config()
    except (OSError, ValueError):
        print("launcher_image: configure the /mcp URL and gateway bearer environment.", file=sys.stderr)
        return 2
    Bridge(*config).run()
    return 0


if __name__ == "__main__":
    sys.exit(main())
