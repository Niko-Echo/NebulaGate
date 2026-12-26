# NebulaGate 0.1.0-preview.2 · Windows x64 安装指南

面向 Windows 10 22H2 / Windows 11 原生 x64。两个版本只选一个，主程序和共享助手完全相同。安装器是 32 位 NSIS 引导程序，应用和私有工具为 x64。

- **Lite**：`NebulaGate-Lite-Setup-x64.exe`。已有 Python 3.12 x64 时选用。主界面可独立打开，模型控制桥需要 Python。
- **Full**：`NebulaGate-Full-Setup-x64.exe`。含私有 Python 3.12.10 嵌入版、PowerShell 7.6.11 和 Go 1.26.11。建议预留 2 GB，升级时额外保留旧版空间。开发工具只在开始菜单的 NebulaGate Tools 终端临时加入 PATH。嵌入版不含 pip。

## 安装与升级

1. 从[本版发布页](https://github.com/Niko-Echo/NebulaGate/releases/tag/v0.1.0-preview.2)下载一个安装包和 `SHA256SUMS.txt`。在下载目录运行 `Get-FileHash .\NebulaGate-*-Setup-x64.exe -Algorithm SHA256`，逐字比对对应文件的摘要。安装包未签名；来源或校验异常时停止。
2. 退出旧版主程序、共享助手、模型进程和工具终端。普通用户双击安装，位置为 `%LOCALAPPDATA%\Programs\NebulaGate\app`。从开始菜单打开 NebulaGate。
3. 同版可修复，支持从 preview.1 升级和 Lite 转 Full。Full 转 Lite 请先卸载。不要把个人文件放进 `app`。出现 `stage` 或 `previous` 残留时先备份，确认旧程序完整再处理，勿强行覆盖。

## 首次使用

- 首次模型库可以为空。先导入本地引擎及相应模型配置，选中后加载。驱动、Strata Control、推理引擎、ComfyUI、模型权重和 WD 环境需另备。受保护清理服务不随安装自动部署。
- 可用 `NATIVE_PREVIEW_PYTHON` 指定 Python 3.12 x64 的完整路径，优先于 Full 私有解释器。`NEBULAGATE_MODELS_DIR` 指向模型目录。便携包保留 `python_embeded\python.exe` 和含 `main.py`、`comfy\cli_args.py` 的引擎目录，支持改名。
- 单图默认 832×1216，宽高为 64–2048 的 8 倍数，总像素不超过 4194304。Anima 还需 `qwen_3_06b_base.safetensors` 和 `qwen_image_vae.safetensors`。三视图及局部重绘沿用原限制。
- 开启网关后，本机客户端使用 `http://127.0.0.1:47834/v1`；MCP 使用 `/mcp`。可通过 `NEBULAGATE_PORT` 指定 1–65535，重启并同步客户端端口。密钥仅在本机粘贴。

## 卸载与许可

从系统“已安装的应用”或开始菜单卸载。用户设置、共享状态及外部模型保留；备份时注意保护 `%LOCALAPPDATA%\NativeLauncherPreview` 和 `NativeLauncherPreviewShare` 中的凭据。

[对应源代码](https://github.com/Niko-Echo/NebulaGate/tree/v0.1.0-preview.2)采用 MPL-2.0。许可及第三方声明见安装目录的 `LICENSE`、`THIRD-PARTY-NOTICES.txt`、Go 和 NSIS 许可，以及 Full 的各工具目录。
