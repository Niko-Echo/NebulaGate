<div align="center">
  <img src="./docs/icon.png" width="112" alt="NebulaGate">
  <h1>NebulaGate</h1>
  <p>在 Windows 上管理本地文字模型、按需绘图、实时监控、自动唤醒与远程控制。</p>
  <p><strong>Windows 10 x64</strong> · Go / Win32 · 中文界面</p>
  <a href="#图文教程导航">图文教程</a> · <a href="#开始使用">开始使用</a> · <a href="#从源码构建">从源码构建</a> · <a href="./CHANGELOG.md">变更摘要</a> · <a href="./docs/REMOTE-WAKE.md">首问唤醒</a> · <a href="./docs/PASEO-WAI.md">WAI 绘图</a> · <a href="./plugins/README.md">Mac 进度插件</a>
</div>

## 图文教程导航

新手建议按顺序阅读，每篇均配有流程与界面示意图：

| 教程 | 适合场景 |
| --- | --- |
| [① 5 分钟快速上手（本机聊天）](./docs/guides/01-quickstart.md) | 首次安装：准备引擎 → 导入模型 → 一键加载并接入客户端 |
| [② 按需绘图与视觉配置（ComfyUI + WAI）](./docs/guides/02-image-generation.md) | 目录放置、自动/共存/独占显存模式、区域控制与参考图 |
| [③ 手机远程控制与首问自动唤醒](./docs/guides/03-remote-wake.md) | Tailscale 授权、自动唤醒三档、阶段进度条与 Mac 插件 |
| [④ 游戏让路、实时监控与常见排障](./docs/guides/04-game-monitor-faq.md) | 游戏 EXE 规则、独立 HUD、内存清理与报错速查表 |

## 功能亮点

| 场景 | 能力说明 |
| --- | --- |
| 本地推理与解耦管理 | 独立管理模型库与引擎库（Strata / Basalt），支持自定义存储路径、配置导入、配套校验、按需切换与卸载 |
| 首问自动唤醒 | 设置支持「常关 / 自定义 / 常开」三档；支持空闲自动卸载、手动卸载暂停与恢复、游戏暂停开关、2 秒流式心跳与阶段进度条（百分比为阶段刻度，非已读字节） |
| 按需绘图与视觉 | 接入本机 ComfyUI（WAI SDXL）及 MCP 工具；支持 WD 标签提取、日常人物/场景区域控制、参考图 IP-Adapter 引导、审图纠错、三视图与局部重绘（ControlNet 缺权重未启用） |
| 实时监控与 HUD | 30 分钟 5 秒环形内存历史、异常前后 30 秒事件定位、显存与磁盘读写上下文标记、数字防抖、独立 HUD 与托盘摘要 |
| 游戏让路与内存清理 | 按游戏 EXE 规则自动释放显存并退游恢复；提供授权管理员内存清理并记录清理前后可用物理 RAM 读数 |
| 远程控制与多端进度 | 集成 Tailscale 共享网关、手机/桌面远程控制面板（`internal/remote/`）、Mac 主机接口（`cmd/mac-host/`）及 Mac 端 Paseo / OpenCode Desktop GUI 冷启动进度插件（测试版 37） |

## 托盘状态预览

系统托盘通过四种图标状态直观区分当前运行情况：待机、就绪、游戏让路与异常。

![系统托盘四态图标预览](./docs/preview.png)

## 开始使用

1. 运行构建产物 `dist\NebulaGate.exe`。模型权重、推理引擎、ComfyUI 与 Python 运行环境需单独准备。
2. 在「引擎库」扫描或导入本机组件，在「模型库」导入模型配置或权重。部分 GGUF 需要配套的 Strata 原生包、分词器或 PLE 分片。
3. 在首页选择模型和引擎，点击「一键加载」。就绪后从首页复制本机 API 地址和密钥到客户端。密钥仅保存在本机。
4. 需要远程调用或首问唤醒时，在设置中开启共享、完成 Tailscale 授权并选择自动唤醒档位（详见 [首问唤醒说明](./docs/REMOTE-WAKE.md)）。单独部署时请将 `preview-share.exe` 保留在主程序旁。
5. 如需在 Mac 端 OpenCode Desktop GUI 或 Paseo（含 iPhone 端）查看冷启动阶段进度，请参阅 [Mac 进度插件说明](./plugins/README.md)（未在 Mac/iOS 真机验收）。

原生界面不依赖 Python。模型管理与视觉/绘图桥接使用 Python，可通过 `NATIVE_PREVIEW_PYTHON`、`NATIVE_PREVIEW_STRATA_CONTROL`、`NATIVE_PREVIEW_BASALT_PYTHON`、`NATIVE_PREVIEW_STRATA_ROOTS` 和 `NATIVE_PREVIEW_BASALT_ROOTS` 指定或补充运行环境与引擎路径。

**本机路径与验收边界**：
- 模型根目录、WD 视觉环境与便携 Python/引擎探测现已优先支持环境变量（`NEBULAGATE_MODELS_DIR`、`NEBULAGATE_WD_PYTHON`、`NEBULAGATE_WD_CACHE`）、软件同级目录、用户目录与系统 `PATH`，仅在存在时兼容旧开发机 `E:\Strata\...` 路径。
- 唤醒进度百分比（`0 / 25 / 50 / 75 / 100`）代表阶段刻度，不表示模型文件已读字节。
- ControlNet 因本机缺少权重未启用；真实显存占用与出图画质、Mac/iOS 真机加载进度均未完成实机验收；Ledger 长上下文 KV 缓存优化仅在 [实验项目清单](./docs/EXPERIMENTS.md) 登记为暂缓，未实施。

## 从源码构建

在 Windows x64 上准备 PowerShell 7、Go 1.26.2 或兼容的新版本、Python 3.12。将 `go.exe` 和 `python.exe` 加入 PATH。首次构建需要下载 Go 依赖。

```powershell
$env:GOPROXY = 'https://proxy.golang.org,direct'
python -B assets/generate_brand.py
./build.ps1
go test -count=1 ./...
```

构建脚本从 `runtime-src/` 生成桥接代码到 `cmd/nebulagate/bridge/`，输出可执行产物到 `dist/`。完整安装包为 `NebulaGate-Installed.zip`。涉及管理员权限的清理组件请按 [清理组件部署说明](./docs/CACHE-INSTALL.md) 单独检查。默认构建未签名。

## 目录与文档

- `cmd/nebulagate/`：主程序 Go 源码与单元测试（窗口、托盘、模型与引擎调度、自动唤醒、网关、绘图与监控）及内置工作流模板。
- `cmd/mac-host/`：Mac 侧远程控制主机接口与测试。
- `cmd/cache-*` 与 `internal/cacheauth/`：管理员清理辅助工具与授权校验代码。
- `internal/remote/`：手机/浏览器远程控制面板与后端服务。
- `plugins/`：Mac 端 OpenCode Desktop GUI（契约 1.22）与 Paseo（SDK 0.22.1）冷启动进度插件、一键安装脚本与模拟测试。
- `runtime-src/`：Python 桥接源文件、绘图 MCP 脚本（`launcher_image.py`）与独立 Tailscale 共享服务模块（`share/`）。
- `assets/` 与 `docs/`：品牌资源生成脚本、展示图片及专项文档（[首问唤醒](./docs/REMOTE-WAKE.md)、[WAI 绘图与 MCP](./docs/PASEO-WAI.md)、[WAI 画风指南](./docs/WAI-STYLE-GUIDE.md)、[IP-Adapter 部署](./docs/IP-ADAPTER-DEPLOYMENT-20261218.md)、[清理组件部署](./docs/CACHE-INSTALL.md)、[实验项目清单](./docs/EXPERIMENTS.md)）。
- `scripts/` 与 `tests/`：共享代理覆盖脚本、离线桥接与 MCP 单元测试。

提交前请检查暂存清单。请勿提交模型、密钥、运行状态、设备地址或含真实连接信息的截图。
