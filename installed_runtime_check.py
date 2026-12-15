from smoke_window import *
import sys
from threading import Thread

def wait(check, seconds, label):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if result := check():
            return result
        time.sleep(.2)
    raise RuntimeError(label)

exe = Path(sys.argv[1])
real = Path(os.environ["LOCALAPPDATA"])
source = next((real / "Strata/install").glob("*miaomiao*.json"))
assert not user.FindWindowW("NativeStrataBasaltPreview", None)
with tempfile.TemporaryDirectory(prefix="installed-native-") as temp:
    home = Path(temp) / "NativeLauncherPreview"
    home.mkdir()
    (home / "models.json").write_text(json.dumps({"Models": [{"Name":"Miaomiao","Source":str(source),"Engine":"strata","Version":"0.1.74"}]}), encoding="utf-8")
    env = dict(os.environ, LOCALAPPDATA=temp, NATIVE_PREVIEW_STRATA_ROOTS=str(real / "Strata/components/shapes/q4_lite/engine"))
    p = subprocess.Popen([str(exe)], env=env)
    try:
        hwnd = wait(lambda: user.FindWindowW("NativeStrataBasaltPreview", None), 15, "window")
        assert owner_pid(hwnd) == p.pid
        def ctrl(i): return user.GetDlgItem(hwnd,i)
        def click(i): user.SendMessageW(ctrl(i), 0xF5, 0, 0)
        def confirm(i):
            thread = Thread(target=click,args=(i,),daemon=True)
            thread.start()
            def dialog():
                matches = []
                @ctypes.WINFUNCTYPE(wintypes.BOOL,wintypes.HWND,wintypes.LPARAM)
                def callback(w,_):
                    if w != hwnd and owner_pid(w) == p.pid and user.GetDlgItem(w,6):
                        matches.append(w)
                    return True
                user.EnumWindows(callback,0)
                return next(iter(matches),None)
            w = wait(dialog,10,"confirmation dialog")
            user.PostMessageW(w,0x111,6,0)
            thread.join(10)
        click(110)
        wait(lambda: gateway_status() == 401,20,"gateway")
        state = home / "backend/.state"
        key = (state / "gateway.key").read_text(encoding="ascii").strip()
        click(101)
        user.SendMessageW(ctrl(116),0x186,0,0)
        user.SendMessageW(hwnd,0x111,116 | (1 << 16),ctrl(116))
        wait(lambda: user.IsWindowEnabled(ctrl(123)),20,"engine selection")
        confirm(123)
        click(100)
        def ready(): return gateway_status(key) == 200
        try:
            wait(ready,155,"model readiness")
            request = Request("http://127.0.0.1:47834/v1/chat/completions",data=json.dumps({"model":"qwen4-35b-a3b","messages":[{"role":"user","content":"Reply with exactly OK."}],"max_tokens":512,"temperature":0,"chat_template_kwargs":{"enable_thinking":False}}).encode(), headers={"Authorization":f"Bearer {key}","Content-Type":"application/json"})
            with build_opener(ProxyHandler({})).open(request,timeout=80) as r:
                body = json.load(r)
                print("Inference HTTP",r.status,"model",body.get("model"),"response",repr(body["choices"][0]["message"].get("content")),flush=True)
        finally:
            if user.IsWindowEnabled(ctrl(107)):
                click(107)
                wait(lambda: gateway_status(key)==503,30,"unload")
                print("Unload returned HTTP 503",flush=True)
    finally:
        click(103)
        p.wait(timeout=15)


