# NebulaGate · Windows x64 0.1.0-preview.1

适用 Windows 10 x64 22H2、Windows 11 x64。预览版未做 Authenticode 签名，Windows 可能提示未知发行者。仅从授权私库取得，通过可信渠道比对 `Get-FileHash .\NebulaGate-Setup-x64.exe -Algorithm SHA256`；不要关闭系统防护或以管理员身份启动。

1. 退出 NebulaGate、共享助手和模型进程，双击 `NebulaGate-Setup-x64.exe`，确认后从开始菜单 → NebulaGate 启动。安装在 `%LOCALAPPDATA%\Programs\NebulaGate\app`。也可把 Windows ZIP 完整解压到空目录，双击 `NebulaGate.exe`，无需同时安装。
2. 首次启动可使用空模型库。按需导入自己的模型和匹配的推理引擎；包含 Python 3.12.10 x64 嵌入式标准库和 `preview-share.exe`，无需另装 Go、Python 或 WebView2。嵌入版仅用于桥接，非通用推理环境。模型、引擎、显卡驱动、Strata control、Basalt 环境、ComfyUI、视觉依赖和账户均需另备。共享需联网及自行授权。旧版 Python 分支的嵌入包不含后续源码安全更新，仅用于受控预览。
3. 同版可再次运行安装器修复。拒绝替换未知或更新版本；旧版 NativeLauncher 不自动迁移快捷方式和自启项。不要往程序目录放个人文件。若安装中断，先退出所有相关进程并备份目录，核对 `previous`、`stage`，仅在 `app` 缺失时将完整的 `previous` 改名为 `app`。开始菜单或 Windows 应用列表卸载；ZIP 版删除解压目录。保留 `%LOCALAPPDATA%\NativeLauncherPreview`、`NativeLauncherPreviewShare` 和外部模型。
4. 普通安装不部署受保护清理入口，不注册任务或服务。干净系统上管理员清理不可用。需要该功能的组织请按源码 `docs/CACHE-INSTALL.md` 独立审核、构建及受控部署，勿提升下载目录或临时目录中的程序。

验证范围：构建机隔离目录验证文件安装、同版修复、版本保护和卸载；不代表干净 Win10 实机、真实注册表、在线共享、GPU 推理或管理员部署验收。
