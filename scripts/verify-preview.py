"""Offline preflight after preview.py. Run from the source tree with the build Go on PATH.

This checks the local inputs and payloads, not publisher identity or usage rights.
The official SDK ZIPs include upstream test fixtures; verify those against the
original archives instead of treating them as application-generated files.
"""
import hashlib
from pathlib import Path
import re
import struct
import subprocess
import zipfile
import sys

root = Path(__file__).resolve().parents[1]
dist = root / "dist"
cache = root / ".native-mod-cache"
notices = (dist / "THIRD-PARTY-NOTICES.txt").read_text(encoding="utf8")
modules = set()


def require(ok, message):
    if not ok:
        raise ValueError(message)


def sha(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def check_exe(path, machine):
    data = path.read_bytes()
    pe = struct.unpack_from("<I", data, 60)[0]
    require(data[pe:pe+4] == b"PE\0\0" and struct.unpack_from("<H", data, pe+4)[0] == machine, path.name)
    security = pe + (168 if machine == 0x8664 else 152)
    signed = struct.unpack_from("<II", data, security)[1] != 0
    print(path.name, "certificate table present" if signed else "unsigned")
    # Report filenames only; never echo a suspected credential.
    suspect = re.compile(rb"(?i)(?:[a-z]:[\\/](?:users|archive)[\\/]|/Users/|/home/[^/ ]+/|"
                         rb"gh[pousr]_[a-z0-9]{30}|github_pat_\w{25}|sk-(?:proj-)?[a-z0-9]{30}|"
                         rb"tskey-(?:auth|api)-[a-z0-9-]{20}|-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----)")
    require(not suspect.search(data) and not suspect.search(data.replace(b"\0", b"")),
            f"Inspect possible personal path or secret in {path.name}")


for name in ("NebulaGate", "preview-share", "CacheManual", "CacheCleanup",
             "CacheDeployV2", "CacheProvisionV1", "CacheStage"):
    path = dist / (name + ".exe")
    check_exe(path, 0x8664)
    info = subprocess.check_output(["go", "version", "-m", path], text=True)
    require("-trimpath=true" in info and "GOARCH=amd64" in info, name)
    modules.update(tuple(line.split()[1:4]) for line in info.splitlines() if line.startswith("\tdep\t"))

sums = "\n".join(p.read_text() for p in (root / "go.sum", root / "runtime-src/share/go.sum"))
for module, version, checksum in sorted(modules):
    require(f"{module} {version} {checksum}" in sums and f"{module} {version}" in notices, module)
    escaped = re.sub("[A-Z]", lambda m: "!" + m[0].lower(), module)
    folder = cache / (escaped + "@" + version)
    texts = [p for p in folder.iterdir() if p.is_file() and
             re.fullmatch(r"(?i)(license|licence|notice|copying)(?:\.(?:md|txt))?", p.name)]
    require(texts and all(p.read_text(encoding="utf8").strip() in notices for p in texts), module)
print(len(modules), "linked modules: go.sum and root license/notice texts matched")

base = {"NebulaGate.exe", "preview-share.exe", "Windows-Editions.md", "LICENSE",
        "Go-LICENSE.txt", "NSIS-LICENSE.txt", "THIRD-PARTY-NOTICES.txt"}
python_zip, pwsh_zip, go_zip = map(Path, sys.argv[1:])
for edition in ("Lite", "Full"):
    folder = dist / edition
    expected = set(base)
    for name in ("NebulaGate.exe", "preview-share.exe"):
        require(sha(folder / name) == sha(dist / name), name)
    require(sha(folder / "LICENSE") == sha(root / "LICENSE"), edition)
    require(sha(folder / "THIRD-PARTY-NOTICES.txt") == sha(dist / "THIRD-PARTY-NOTICES.txt"), edition)
    require(sha(folder / "Windows-Editions.md") == sha(root / "docs/Windows-Install.md"), edition)
    if edition == "Full":
        expected.add("Tools.cmd")
        require((folder / "Tools.cmd").read_text() == (root / "scripts/Tools.cmd").read_text(), edition)
        for archive, prefix in ((python_zip, "python/"), (pwsh_zip, "tools/pwsh/"), (go_zip, "tools/")):
            with zipfile.ZipFile(archive) as z:
                for entry in z.infolist():
                    if not entry.is_dir():
                        name = prefix + entry.filename
                        expected.add(name)
                        require((folder / name).read_bytes() == z.read(entry), name)
    require(expected == {p.relative_to(folder).as_posix() for p in folder.rglob("*") if p.is_file()}, edition)
    check_exe(dist / f"NebulaGate-{edition}-Setup-x64.exe", 0x14c)
    print(edition, len(expected), "payload files")
for line in (dist / "SHA256SUMS.txt").read_text().splitlines():
    digest, name = line.split("  ")
    require(sha(dist / name) == digest, name)
    print(digest, name)
