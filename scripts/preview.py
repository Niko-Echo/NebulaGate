"""After full build: python -B scripts/preview.py makensis.exe python.zip pwsh.zip go.zip
Use NSIS 3.11 (official ZIP SHA256 c7d27f780ddb6cffb4730138cd1591e841f4b7edb155856901cdf5f214394fa1).
Requires clean dist/Lite and dist/Full staging paths. No network downloads.
"""
from pathlib import Path
import hashlib
import shutil
import subprocess
import sys
import zipfile

root = Path(__file__).resolve().parents[1]
dist = root / "dist"
nsis, python_zip, pwsh_zip, go_zip = (Path(p).resolve() for p in sys.argv[1:])
archives = [
    (python_zip, "python", "4acbed6dd1c744b0376e3b1cf57ce906f9dc9e95e68824584c8099a63025a3c3"),
    (pwsh_zip, "tools/pwsh", "6be9b24d7675e053209e4c7a388f01524d95c8eb083523b45ee40523d91a463a"),
    (go_zip, "tools", "71ae086f0137e665f855a811cc119152b6a783e0bbc1b906e709f46d80141eb0"),
]


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


for path, _, expected in archives:
    if digest(path) != expected:
        raise ValueError(f"Unexpected archive: {path.name}")
exe = (dist / "NebulaGate.exe").read_bytes()
for name in ("CacheProvisionV1", "CacheDeployV2", "CacheCleanup"):
    if digest(dist / (name + ".exe")).encode() not in exe:
        raise ValueError("Missing pin: " + name)

guide = dist / "Windows-Editions.md"
shutil.copyfile(root / "docs" / guide.name, guide)
release = [guide]
for edition in ("Lite", "Full"):
    payload = dist / edition
    payload.mkdir()
    for name in ("NebulaGate.exe", "preview-share.exe", guide.name):
        shutil.copyfile(dist / name, payload / name)
    shutil.copyfile(nsis.parent / "COPYING", payload / "NSIS-LICENSE.txt")
    with zipfile.ZipFile(go_zip) as archive:
        (payload / "Go-LICENSE.txt").write_bytes(archive.read("go/LICENSE"))
    if edition == "Full":
        for path, dest, _ in archives:
            with zipfile.ZipFile(path) as archive:
                archive.extractall(payload / dest)
        (payload / "Tools.cmd").write_text(
            (root / "scripts/Tools.cmd").read_text(encoding="ascii"), encoding="ascii", newline="\r\n")
    # Only remove exact paths shipped by this build, never a recursive user directory.
    files = sorted(p.relative_to(payload) for p in payload.rglob("*") if p.is_file())
    dirs = sorted({d for path in files for d in path.parents if d != Path(".")},
                  key=lambda d: (-len(d.parts), str(d)))
    with (dist / f"remove-{edition}.nsh").open("w", encoding="utf-8-sig") as out:
        for path in [*files, "Uninstall.exe", "release.ini", "Windows-preview.md"]:
            print(f'Delete "$3\\{path}"', file=out)
        for path in dirs:
            print(f'RMDir "$3\\{path}"', file=out)
        print('RMDir "$3"', file=out)
    for flags in [[f"/DSANDBOX={root / '.native-tmp' / 'test-editions'}"], []]:
        subprocess.run([nsis, "/V2", "/INPUTCHARSET", "UTF8", f"/DEDITION={edition}",
                        *flags, root / "scripts" / "preview.nsi"], check=True)
    release.append(dist / f"NebulaGate-{edition}-Setup-x64.exe")
with (dist / "SHA256SUMS-Editions.txt").open("w", encoding="ascii", newline="\n") as out:
    for path in release:
        print(digest(path), " " + path.name, file=out)
        print(path.name, path.stat().st_size)
