# NebulaGate 0.1.0-preview.1 · Windows 安装版

两版择一，适用 Windows 10 22H2 x64 或 Windows 11 x64。安装前检查 Windows 版本和原生 AMD64 架构；系统本身不随包提供。NSIS 引导程序为 32 位，主程序、共享助手与随附工具为 64 位。未做 Authenticode 签名。请从私库下载，使用 `Get-FileHash .\文件名.exe -Algorithm SHA256` 与可信渠道取得的 `SHA256SUMS-Editions.txt` 比对，不要关闭系统防护或提升运行。

* **NebulaGate-Lite-Setup-x64.exe**：主程序和自有共享助手，无外部运行时。界面可单独运行；启动检查 Python 3.12 x64 和桥接所需标准库，缺失时提示。可指定 `NATIVE_PREVIEW_PYTHON` 为解释器绝对路径，然后重新打开；不准备 Python 可直接改装 Full。
* **NebulaGate-Full-Setup-x64.exe**：离线安装上述程序、私有 Python 3.12.10 嵌入版（含标准库、VC 运行库）、PowerShell 7.6.11（含 .NET 10.0.16）及 Go 1.26.11。后两者是附加构建工具，启动应用不需要它们。建议预留 2 GB 空间。嵌入版用于桥接，不含 pip，不代替引擎环境；该 Python 二进制版本不包含后续源码安全更新。

退出主程序、助手及工具后双击安装，当前用户目录 `%LOCALAPPDATA%\Programs\NebulaGate\app`，开始菜单 → NebulaGate。Full 的 `NebulaGate Tools` 或 `Tools.cmd` 打开私有工具终端，可运行 `python -V`、`pwsh -Version`、`go version`。仅当前终端临时调整 PATH；不改系统设置。手动设置的 Python 覆盖变量仍然优先。构建其他工程可能需要另备模块、SDK 和网络。

同版可修复，Lite 可直接升级 Full。Full 或旧含 Python 版转 Lite 先卸载；拒绝未知版本。卸载保留 `%LOCALAPPDATA%\NativeLauncherPreview`、`NativeLauncherPreviewShare` 和外部模型。勿把私人文件放在程序目录。若升级中断先备份，确认 `app` 缺失且 `previous` 完整时才将后者改回 `app`。

首次可为空模型库。模型、GPU 驱动、推理引擎、Strata control、Basalt、ComfyUI 和视觉环境另备；在线共享需自行联网授权。两版均不安装服务、任务或受保护清理组件，管理员部署另见源码 `docs/CACHE-INSTALL.md`。验证范围为构建机隔离目录、模拟开始菜单和空用户目录，不代表干净 Win10 实机、真实 HKCU、GPU、管理员清理或在线服务验收。

旧 `NebulaGate-Setup-x64.exe` 和 `NebulaGate-Windows-x64.zip` 是首轮含嵌入式 Python 的安装版和便携版，无附加构建工具，仅供回归；对应 `Windows-preview.md` 和 `SHA256SUMS`。

## 官方来源与许可

Full 使用以下官方 ZIP 原样解包，保留许可与第三方声明。以下为原包 SHA-256，并非安装器校验值。

* [CPython 3.12.10 x64](https://www.python.org/ftp/python/3.12.10/python-3.12.10-embed-amd64.zip)，PSF 及附带许可 `python\LICENSE.txt`，`4acbed6dd1c744b0376e3b1cf57ce906f9dc9e95e68824584c8099a63025a3c3`。
* [PowerShell 7.6.11 x64](https://github.com/PowerShell/PowerShell/releases/download/v7.6.11/PowerShell-7.6.11-win-x64.zip)，MIT 等，`tools\pwsh\LICENSE.txt`、`ThirdPartyNotices.txt`，`6be9b24d7675e053209e4c7a388f01524d95c8eb083523b45ee40523d91a463a`。
* [Go 1.26.11 windows-amd64](https://go.dev/dl/go1.26.11.windows-amd64.zip)，BSD 三条款及随附许可 `tools\go\LICENSE`，`71ae086f0137e665f855a811cc119152b6a783e0bbc1b906e709f46d80141eb0`。
* 两版均附 Go 运行库许可和 NSIS 3.11 声明 `Go-LICENSE.txt`、`NSIS-LICENSE.txt`。
