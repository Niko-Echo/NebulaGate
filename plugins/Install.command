#!/bin/bash
set -euo pipefail
umask 077
cd "$(dirname "$0")"
export PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$HOME/.bun/bin:$PATH"
oc=/Applications/OpenCode.app/Contents/Resources/opencode-cli
command -v paseo >/dev/null
test -x "$oc"
"$oc" --version | grep -F '2.4.4' || { echo '请先核对 OpenCode GUI SDK 版本'; exit 1; }
python3 - <<'PY'
import json,pathlib,shutil,tempfile,os
root=pathlib.Path.home()/'.config/opencode'
p=root/'opencode.json'
c=json.loads(p.read_text())
d=root/'plugins/nebulagate-wake'
if d.exists() or d.is_symlink():raise SystemExit('已存在同名目录。请按 README 手动更新。')
assert c['providers']['launcher']['settings']['baseURL'].rstrip('/').endswith('.ts.net/v1')
b=pathlib.Path(tempfile.mkdtemp(dir=root,prefix='before-nebulagate.'))
for f in [p,pathlib.Path.home()/'.paseo/config.json',pathlib.Path.home()/'.paseo/plugins/sources.json']:
 if f.is_file():shutil.copy2(f,b/f.name)
print('Backup:',b)
d.mkdir(parents=True)
for f in ('server.js','gui-experimental.cjs','package.json'):shutil.copy2(pathlib.Path('opencode-wake')/f,d/f)
if str(d) not in c.setdefault('plugins',[]):c['plugins'].append(str(d))
with tempfile.NamedTemporaryFile(mode='w',dir=root,delete=False) as t:json.dump(c,t,ensure_ascii=False,indent=2)
os.replace(t.name,p)
PY
"$oc" reload
paseo plugin install "$PWD/paseo-wake-progress"
echo '请在 Paseo 核对并允许该插件，保留本目录。'
