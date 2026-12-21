#!/bin/bash
set -eu
umask 077
cd "$(dirname "$0")"
export PATH="/opt/homebrew/bin:/usr/local/bin:$HOME/.local/bin:$HOME/.bun/bin:$PATH"
if ! command -v paseo >/dev/null; then
 echo "找不到 paseo，请从能运行 paseo 的终端启动本脚本。"; exit 1
fi
dest="$HOME/.config/opencode/plugins/nebulagate-wake"
if [[ -e "$dest" || -L "$dest" ]]; then
 echo "已有同名 OpenCode 插件，已停止以免覆盖。"; exit 1
fi
mkdir -p "$(dirname "$dest")"
paseo plugin install "$PWD/paseo-wake-progress"
mkdir "$dest"
cp opencode-wake/init.ts opencode-wake/plugin.toml "$dest/"
echo '安装文件已就位。请在 OpenCode Desktop 启用插件，在命令面板选择 NebulaGate: 配置加载进度。'
echo '若 Paseo 提示授权，请核对本机插件路径后确认。参见 README.md。'
