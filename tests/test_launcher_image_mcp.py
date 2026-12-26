"""Offline stdio MCP -> authenticated HTTP JSON-RPC bridge test."""

import base64
import io
import json
import os
import runpy
from pathlib import Path
import subprocess
import sys
import threading
import tempfile
import unittest
from unittest.mock import patch
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


SCRIPT = Path(__file__).resolve().parents[1] / "runtime-src" / "launcher_image.py"
PNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/l1sAAAAASUVORK5CYII="


class BridgeTest(unittest.TestCase):
    def test_gateway_port(self):
        for raw, expected in (("1", 1), ("65535", 65535), ("08080", 8080), ("65536", 47834),
                              ("0", 47834), ("+80", 47834), ("80\n", 47834), ("８０", 47834)):
            with patch.dict(os.environ, NEBULAGATE_PORT=raw):
                self.assertEqual(runpy.run_path(str(SCRIPT))["DEFAULT_URL"], f"http://127.0.0.1:{expected}/mcp")

    def test_file_bridge_status(self):
        # Optional read-only compatibility test. Execute the original forward()
        # against an in-memory HTTP response, never the installed client process.
        clients = [Path(p) for p in os.environ.get("WAI_TEST_FILE_BRIDGES", "").split(os.pathsep) if p]
        if not clients:
            self.skipTest("legacy file bridge sources unavailable")
        diff = SCRIPT.with_name("launcher_image-status.patch").read_text(encoding="utf-8").splitlines()[3:]
        before, after = ["\n".join(s[1:] for s in diff if s.startswith((" ", sign))) for sign in "-+"]
        job = "f" * 32
        report = {"job": job, "status": "侧面：降级为文本\n审图无法判断：鞋子被遮挡"}
        with tempfile.TemporaryDirectory() as tmp:
            key = Path(tmp) / "test.key"
            key.write_text("fixture")
            for path in clients:
                source = path.read_text(encoding="utf-8")
                legacy = before in source
                cases = [(True, True), (True, False)]
                if legacy:
                    cases.append((False, True))
                for merged, metadata in cases:
                    with self.subTest(path=path.name, merged=merged, metadata=metadata):
                        code = source.replace(before, after) if merged else source
                        output = Path(tmp) / f"{clients.index(path)}-{merged}-{metadata}"
                        result = {"content": [{"type": "text", "text": f"Job {job}. discarded"},
                                              {"type": "image", "data": PNG, "mimeType": "image/png"}]}
                        if metadata:
                            result["structuredContent"] = report
                        response = io.BytesIO(json.dumps({"result": result}).encode())
                        ns = {}
                        with patch.object(sys, "argv", ["fixture", "http://127.0.0.1:47834/mcp", str(key), str(output)]), \
                                patch.dict(os.environ, WAI_PASEO_INLINE="1"), \
                                patch("urllib.request.build_opener") as opener:
                            opener.return_value.open.return_value = response
                            exec(code.split("for line in sys.stdin.buffer:")[0], ns)
                            got = ns["forward"]({"method": "tools/call", "id": 1})["result"]
                        target = output / (job + ".png")
                        self.assertEqual(target.read_bytes(), base64.b64decode(PNG))
                        text = got["content"][0]["text"]
                        self.assertIn(f"\n\n![PNG]({target.as_uri()})\n\n", text)
                        self.assertNotIn("discarded", text)
                        if metadata:
                            self.assertEqual(got["structuredContent"], report)
                        self.assertEqual("鞋子被遮挡" in text, merged and metadata)
                        self.assertEqual("only this standalone" in text, not (merged and metadata))

    def test_round_trip(self):
        calls = []
        entered = threading.Event()
        canceled = threading.Event()
        session = "c" * 32

        class Mock(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                method = request["method"]
                calls.append((self.path, self.headers, request))
                if method.startswith("notifications/"):
                    if method == "notifications/cancelled":
                        canceled.set()
                    self.send_response(202)
                    self.end_headers()
                    return
                result = {}
                if method == "initialize":
                    result = {"protocolVersion": "2025-06-18", "capabilities": {"tools": {}},
                              "serverInfo": {"name": "fixture", "version": "1"}}
                elif method == "tools/list":
                    result = {"tools": [{"name": "generate_image", "inputSchema": {"type": "object"}}]}
                elif method == "tools/call":
                    if request["id"] == "hold":
                        entered.set()
                        canceled.wait(5)
                        result = {"isError": True, "content": [{"type": "text", "text": "canceled"}]}
                    else:
                        result = {"isError": False, "content": [
                            {"type": "text", "text": "视觉模型无法判断；返回首图"},
                            {"type": "image", "mimeType": "image/png", "data": PNG},
                        ]}
                payload = json.dumps({"jsonrpc": "2.0", "id": request["id"], "result": result}).encode()
                self.send_response(200)
                if method == "initialize":
                    self.send_header("Mcp-Session-Id", session)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

        with ThreadingHTTPServer(("127.0.0.1", 0), Mock) as server:
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                env = os.environ.copy()
                env.update(
                    NATIVE_IMAGE_MCP_URL=f"http://127.0.0.1:{server.server_port}/mcp",
                    NATIVE_IMAGE_MCP_KEY="fixture-key",
                    HTTP_PROXY="http://127.0.0.1:1",
                    NO_PROXY="",
                )
                with subprocess.Popen([sys.executable, "-B", str(SCRIPT)], env=env,
                                      stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
                    def send(method, request_id=None, **params):
                        request = {"jsonrpc": "2.0", "method": method, "params": params}
                        if request_id is not None:
                            request["id"] = request_id
                        proc.stdin.write(json.dumps(request).encode() + b"\n")
                        proc.stdin.flush()

                    # Kill a stuck fixture rather than letting readline hang the suite.
                    timer = threading.Timer(12, proc.kill)
                    timer.start()
                    try:
                        send("initialize", 1, protocolVersion="2025-06-18", capabilities={},
                             clientInfo={"name": "fixture", "version": "1"})
                        self.assertEqual(json.loads(proc.stdout.readline())["result"]["protocolVersion"], "2025-06-18")
                        send("notifications/initialized")
                        send("tools/list", 2)
                        self.assertEqual(json.loads(proc.stdout.readline())["result"]["tools"][0]["name"], "generate_image")
                        send("tools/call", "image", name="generate_image",
                             arguments={"prompt": "lake", "review": True, "requirements": "原要求"})
                        answer = json.loads(proc.stdout.readline())
                        self.assertEqual(answer["id"], "image")
                        self.assertFalse(answer["result"]["isError"])
                        text, image = answer["result"]["content"]
                        self.assertIn("无法判断", text["text"])
                        self.assertEqual(base64.b64decode(image["data"]), base64.b64decode(PNG))
                        self.assertEqual(image["mimeType"], "image/png")
                        self.assertEqual(calls[-1][2]["params"]["arguments"]["requirements"], "原要求")

                        send("tools/call", "hold", name="generate_image", arguments={"prompt": "fixture"})
                        self.assertTrue(entered.wait(4))
                        send("tools/call", "extra", name="generate_image", arguments={"prompt": "fixture"})
                        self.assertEqual(json.loads(proc.stdout.readline())["id"], "extra")
                        send("notifications/cancelled", requestId="hold", reason="fixture")
                        self.assertTrue(json.loads(proc.stdout.readline())["result"]["isError"])
                        proc.stdin.close()
                        self.assertEqual(proc.wait(timeout=4), 0)
                        self.assertEqual(proc.stderr.read(), b"")
                    finally:
                        timer.cancel()
                        if proc.poll() is None:
                            proc.kill()
            finally:
                server.shutdown()
                thread.join()

        self.assertEqual([req["method"] for _, _, req in calls], [
            "initialize", "notifications/initialized", "tools/list", "tools/call", "tools/call",
            "notifications/cancelled",
        ])
        for i, (path, headers, _) in enumerate(calls):
            self.assertEqual(path, "/mcp")
            self.assertEqual(headers["Authorization"], "Bearer fixture-key")
            self.assertEqual(headers.get("Mcp-Session-Id"), session if i else None)
            self.assertEqual(headers.get("MCP-Protocol-Version"), "2025-06-18" if i else None)


if __name__ == "__main__":
    unittest.main()
