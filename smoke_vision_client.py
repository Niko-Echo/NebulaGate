"""Private OpenCode --standalone against a disposable loopback SSE fixture."""
import base64
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
from PIL import Image

HERE = Path(__file__).resolve().parent
seen = []


class Mock(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        if self.path != "/v1/chat/completions":
            return self.send_error(404)
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        for msg in request["messages"]:
            if isinstance(msg["content"], list):
                for part in msg["content"]:
                    if part.get("type") == "image_url":
                        seen.append(part["image_url"]["url"])
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for delta, reason in [({"role":"assistant","content":"MOCK_OK"}, None), ({}, "stop")]:
            event = {"object":"chat.completion.chunk","id":"fixture","model":request["model"],"created":1,
                     "choices":[{"index":0,"delta":delta,"finish_reason":reason}]}
            self.wfile.write(b"data: "+json.dumps(event).encode()+b"\n\n")
        self.wfile.write(b"data: [DONE]\n\n")


def smoke(root, port):
    cli = Path(os.environ["APPDATA"]) / "ai.opencode.desktop/cli/2.5.1-x64/opencode-cli.exe"
    env = {k:os.environ[k] for k in ("SYSTEMROOT","PATH","WINDIR","COMSPEC")}
    for key in ("APPDATA","LOCALAPPDATA","USERPROFILE","HOME","XDG_CACHE_HOME","XDG_CONFIG_HOME",
                "XDG_STATE_HOME","XDG_DATA_HOME","TEMP","TMP"):
        (root/key).mkdir()
        env[key] = str(root/key)
    cfg = json.loads((HERE/"vision-opencode.json").read_text())
    provider = cfg["providers"]["strata"]
    model = next(iter(provider["models"]))
    provider["models"][model].update(name="Miaomiao",limit={"context":131072,"output":4096})
    provider.update(name="Fixture", package="@opencode/ai/providers/openai-compatible",
                    settings={"baseURL":f"http://127.0.0.1:{port}/v1","apiKey":"fixture"})
    cfg.update(update="disable", share="disabled", model="strata/"+model)
    env.update(OPENCODE_CONFIG_CONTENT=json.dumps(cfg), OPENCODE_DISABLE_MODELS_FETCH="1",
               OPENCODE_DISABLE_AUTOUPDATE="1", OPENCODE_DISABLE_PROJECT_CONFIG="1",
               HTTPS_PROXY="http://127.0.0.1:1", NO_PROXY="127.0.0.1,localhost")
    image = root/"fixture.png"
    Image.new("RGB",(64,64),"blue").save(image)
    encoded = base64.b64encode(image.read_bytes()).decode()
    paseo = Path(os.environ["LOCALAPPDATA"])/"Temp/opencode/paseo-inline-src/server/dist/server/server/agent/providers/opencode/v2/prompt-input.js"
    # Stub only the unrelated text attachment renderer in the extracted bundle.
    js = paseo.read_text(encoding="utf8").split("\n",1)[1]
    js += f'\nconst out=await prepareOpenCodePrompt([{{type:"image",mimeType:"image/png",data:"{encoded}"}},{{type:"text",text:"Describe"}}]);console.log(out.files[0].uri);'
    uri = subprocess.check_output(["node","--input-type=module","-"], input=js.encode(),cwd=root,env=env).decode().strip()
    assert uri == "data:image/png;base64,"+encoded
    result = subprocess.run([cli,"--standalone","run","-m",cfg["model"],"-f",image,"Describe"],
                            cwd=root,env=env,capture_output=True,timeout=45,stdin=subprocess.DEVNULL)
    if result.returncode or uri not in seen or b"MOCK_OK" not in result.stdout+result.stderr:
        print("exit",result.returncode,"images",len(seen),result.stderr.decode(errors="replace")[-450:])
        raise SystemExit(1)
    print("Paseo v2 prompt + OpenCode 2.5.1 standalone: identical inline PNG, mock SSE OK")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(dir="E:/Strata/vision-env/cache") as tmp, ThreadingHTTPServer(("127.0.0.1",0),Mock) as server:
        threading.Thread(target=server.serve_forever,daemon=True).start()
        try:
            smoke(Path(tmp), server.server_port)
        finally:
            server.shutdown()
