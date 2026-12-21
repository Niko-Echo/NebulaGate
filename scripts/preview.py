"""From a clean checkout: generate branding, run build.ps1 (no switches), then
python -B scripts/preview.py <nsis-3.11/makensis.exe> <python-3.12.10-embed-amd64.zip>
Official nsis-3.11.zip SHA256: c7d27f780ddb6cffb4730138cd1591e841f4b7edb155856901cdf5f214394fa1
Only distribute files named in SHA256SUMS and SHA256SUMS itself.
"""
from pathlib import Path
import hashlib
import shutil
import subprocess
import sys
import zipfile

root = Path(__file__).resolve().parents[1]
dist = root / "dist"
payload = dist / "payload"
nsis, python_zip = map(Path, sys.argv[1:])


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


if digest(python_zip) != "4acbed6dd1c744b0376e3b1cf57ce906f9dc9e95e68824584c8099a63025a3c3":
    raise ValueError("Expected python-3.12.10-embed-amd64.zip")
exe = (dist / "NebulaGate.exe").read_bytes()
for name in ("CacheProvisionV1", "CacheDeployV2", "CacheCleanup"):
    if digest(dist / (name + ".exe")).encode() not in exe:
        raise ValueError("Missing pin: " + name)
payload.mkdir()  # require a clean staging directory
for name in ("NebulaGate.exe", "preview-share.exe"):
    shutil.copyfile(dist / name, payload / name)
guide = dist / "Windows-preview.md"
shutil.copyfile(root / "docs" / guide.name, guide)
shutil.copyfile(guide, payload / guide.name)
with zipfile.ZipFile(python_zip) as archive:
    archive.extractall(payload / "python")
files = sorted(p.relative_to(payload) for p in payload.rglob("*") if p.is_file())
with (dist / "remove.nsh").open("w", encoding="utf-8") as out:
    for path in [*files, "Uninstall.exe", "release.ini"]:
        print(f'Delete "$3\\{path}"', file=out)
    print('RMDir "$3\\python"\nRMDir "$3"', file=out)
portable = dist / "NebulaGate-Windows-x64.zip"
with zipfile.ZipFile(portable, "w", zipfile.ZIP_DEFLATED) as archive:
    for path in files:
        archive.writestr(zipfile.ZipInfo(path.as_posix()), (payload / path).read_bytes(),
                         compress_type=zipfile.ZIP_DEFLATED)
for flags in [[f"/DSANDBOX={root / '.native-tmp' / 'fixture'}"], []]:
    subprocess.run([nsis.resolve(), "/V2", "/INPUTCHARSET", "UTF8", *flags,
                    root / "scripts" / "preview.nsi"], check=True)
with (dist / "SHA256SUMS").open("w", encoding="ascii", newline="\n") as out:
    for path in [dist / "NebulaGate-Setup-x64.exe", portable, guide]:
        print(digest(path), " " + path.name, file=out)
