"""Pinned Strata GGUF projector and WD EVA02 v3. No hub cache or tokens."""
import hashlib
from pathlib import Path
import urllib.request

ROOT = Path("E:/Strata/Modles")
WD = "SmilingWolf/wd-eva02-large-tagger-v3/resolve/b25b82a03f7282e41aa2f257a52c7583b710bd1c"
Q4 = "unsloth/Qwen4-35B-A3B-GGUF/resolve/85a51187d937d87d799be9a10fa30732ee31432c"
FILES = {
    "mmproj-BF16.gguf": (Q4, 902822144, "db3ccef727493272bd338ca87a3e186caaf5fe442118de1c561f7e07ac15a70e"),
    "model.onnx": (WD, 1260435999, "9e768793060c7939b277ccb382783e8670e8a042d29d77aa736be0c8cc898bfc"),
    "selected_tags.csv": (WD, 308468, "298633d94d0031d2081c0893f29c82eab7f0df00b08483ba8f29d1e979441217"),
}


def asset(name, fetch=False):
    repo, size, digest = FILES[name]
    path = ROOT / repo.split("/")[1] / name
    if not path.resolve().is_relative_to(ROOT) or path.resolve().drive != "E:":
        raise ValueError("unexpected weight location")
    source = path
    if fetch and not path.exists():
        path.parent.mkdir(parents=True, exist_ok=True)
        source = path.with_suffix(path.suffix + ".part")
        offset = source.stat().st_size if source.exists() else 0
        if offset < size:
            req = urllib.request.Request(f"https://huggingface.co/{repo}/{name}",
                                         headers={"Range": f"bytes={offset}-"} if offset else {})
            with urllib.request.urlopen(req, timeout=90) as response:
                if offset and response.headers.get("Content-Range") != f"bytes {offset}-{size-1}/{size}":
                    raise ValueError("resume refused")
                with source.open("ab" if offset else "xb") as out:
                    while chunk := response.read(1024 * 1024):
                        if out.tell() + len(chunk) > size:
                            raise ValueError("oversize")
                        out.write(chunk)
    with source.open("rb") as f:
        if source.stat().st_size != size or hashlib.file_digest(f, "sha256").hexdigest() != digest:
            raise ValueError("integrity failure: " + name)
    if source != path:
        source.rename(path)
    return path


if __name__ == "__main__":
    import concurrent.futures
    with concurrent.futures.ThreadPoolExecutor(2) as pool:
        jobs = [pool.submit(asset, name, True) for name in FILES]
        for job in concurrent.futures.as_completed(jobs):
            print(job.result(), "SHA256 OK", flush=True)
