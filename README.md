<p align="center">
  <img src="./docs/icon.png" width="96" alt="NebulaGate 图标">
</p>

<h1 align="center">NebulaGate</h1>

<p align="center">
  <strong>给你的 Windows 显卡，装一扇安静的本地算力闸门。</strong><br>
  平时一键跑模型、按需画图，开游戏自动让出显存，离开电脑也能用手机唤醒。
</p>

<p align="center">
  <a href="./docs/guides/01-quickstart.md"><img src="./docs/buttons/quickstart.svg" alt="5 分钟快速上手" width="164" height="38"></a>
  <a href="#图文教程"><img src="./docs/buttons/guides.svg" alt="分主题图文教程" width="164" height="38"></a>
  <a href="#从源码构建"><img src="./docs/buttons/build.svg" alt="从源码构建" width="136" height="38"></a>
</p>

<p align="center">
  <strong>Windows 10 x64</strong> · Go / Win32 原生界面 · <a href="./CHANGELOG.md">变更摘要</a> · <a href="./docs/REMOTE-WAKE.md">首问唤醒</a> · <a href="./docs/PASEO-WAI.md">WAI 绘图</a> · <a href="./plugins/README.md">Mac 进度插件</a>
</p>

<p align="center">
  <img src="./docs/screenshots/home.png" alt="NebulaGate 主界面首页：文字与绘图模型调度、实时资源监控、本机与 Tailscale 远程网关、自动唤醒待命与内存清理读数" width="818"><br>
  <sub>NebulaGate 主界面 · 文字与绘图调度、实时监控、远程网关与自动唤醒待命（远程地址已脱敏）</sub>
</p>

本地模型放在你的 Windows 电脑上，NebulaGate 把加载、切换、绘图、监控、让路和远程调用收进一个轻量桌面程序里。你在桌前用得顺手，离开电脑也能放心交给它。

## 图文教程

刚接触的新手建议先看第一篇，3 步就能跑通本机聊天；其余功能按需点开即可。

| 教程 | 你会在这里学到 |
| --- | --- |
| [① 5 分钟快速上手（本机聊天）](./docs/guides/01-quickstart.md) | 准备引擎与模型、首页一键加载、复制本机 API 地址接入客户端 |
| [② 按需绘图与视觉配置](./docs/guides/02-image-generation.md) | 放置 ComfyUI 与 WAI 权重、选择自动/共存/独占显存模式 |
| [③ 手机远程与首问自动唤醒](./docs/guides/03-remote-wake.md) | Tailscale 授权、自动唤醒三档、阶段进度条与 Mac 进度插件 |
| [④ 游戏让路、实时监控与排障](./docs/guides/04-game-monitor-faq.md) | 添加游戏 EXE 规则、开启独立 HUD、内存清理与常见报错速查 |

## 在桌面上

**模型与引擎分开管，换模型不用折腾配置文件。** 导入本地权重或已有配置时只引用原路径，不复制大文件；缺配套分片会直接标出文件名。

- **一键切换**：独立管理 Strata / Basalt 多版本引擎，首页直接下拉组合、加载或卸载。
- **开箱少踩坑**：自动探测软件同级目录、用户目录与系统 `PATH`，不再强依赖固定盘符；首次空白状态会按「先引擎、后模型」直接提示。
- **实时看清资源**：30 分钟 5 秒环形监控历史、异常前后 30 秒上下文、模型盘实时读写（MB/s）与独立桌面 HUD。

<p align="center">
  <img src="./docs/screenshots/monitor.png" alt="NebulaGate 实时监控界面：CPU、内存、GPU、显存、磁盘读写延迟与推理速率" width="818"><br>
  <sub>实时监控详情页 · 实时 / 30 分钟历史 / 硬件信息 / 独立 HUD 与游戏监测入口</sub>
</p>

<details>
<summary>展开查看：模型库与引擎库界面（原尺寸高清）</summary>

<p align="center">
  <img src="./docs/screenshots/models.png" alt="NebulaGate 模型库界面" width="818"><br>
  <sub>模型库 · 文字与绘图模型分类管理、原路径校验与自定义名称</sub>
</p>

<p align="center">
  <img src="./docs/screenshots/engines.png" alt="NebulaGate 引擎库界面" width="818"><br>
  <sub>引擎库 · Strata / Basalt / ComfyUI 多版本扫描、导入与切换</sub>
</p>

</details>

## 画图与文字协同

**同一张显卡，聊天和画图轮流用或一起用。** 接入本机 ComfyUI（WAI SDXL）与 MCP 工具后，可以在自动、共存、独占三种模式间切换。

- **自动调度**：显存够就一起跑，显存紧就先让路再恢复。
- **可控出图**：支持 WD 标签提取、日常人物/场景区域控制、参考图 IP-Adapter 引导、审图纠错、三视图与局部重绘。

## 离开电脑与开游戏时

**平时卸载省电，发来第一条消息再自动唤醒；开游戏自动让路，退游后按原状态恢复。**

<p align="center">
  <img src="./docs/screenshots/settings.png" alt="NebulaGate 设置页：Windows 内存清理、游戏联动、Tailscale 远程共享与自动唤醒、HUD 常规设置" width="818"><br>
  <sub>设置页总览 · 授权内存清理、游戏联动、Tailscale 自动唤醒三档与 HUD 常规选项</sub>
</p>

- **三档自动唤醒**：支持常关、常开与自定义（空闲 `1 ~ 120` 分钟自动卸载、手动卸载暂停、游戏暂停开关）；Mac 端另提供 OpenCode Desktop GUI 与 Paseo（含 iPhone）冷启动进度插件（测试版 37）。
- **只认游戏本身**：按实际游戏 EXE 添加规则，启动 Steam 或加速器不会误触发；手动操作优先，退游后不会覆盖你的手动切换。
- **授权内存清理**：支持加载前/卸载后自动清理，并在首页与手机端记录清理前后可用物理 RAM 读数（MiB）。

<details>
<summary>展开查看：系统托盘四态图标预览</summary>

<p align="center">
  <img src="./docs/preview.png" alt="NebulaGate 系统托盘四态图标预览：待机、就绪、游戏让路与异常" width="760"><br>
  <sub>待机、就绪、游戏让路与异常 · 关闭主窗口后后台继续工作</sub>
</p>

</details>

## 从源码构建

在 Windows x64 上准备 PowerShell 7、Go 1.26.2（或兼容新版本）与 Python 3.12，并将 `go.exe`、`python.exe` 加入 `PATH`：

```powershell
$env:GOPROXY = 'https://proxy.golang.org,direct'
python -B assets/generate_brand.py
./build.ps1
go test -count=1 ./...
```

构建脚本会从 `runtime-src/` 生成桥接代码到 `cmd/nebulagate/bridge/`，并在 `dist/` 下输出 `NebulaGate.exe`、`preview-share.exe` 与完整安装包 `NebulaGate-Installed.zip`（默认未签名）。涉及管理员权限的清理组件请单独查阅 [清理组件部署说明](./docs/CACHE-INSTALL.md)。

## 目录与当前边界

- `cmd/nebulagate/`：主程序 Go 源码、Win32 界面、托盘、调度、唤醒、绘图与监控单测。
- `cmd/mac-host/` 与 `internal/remote/`：Mac 主机接口与手机/浏览器远程控制面板。
- `cmd/cache-*` 与 `internal/cacheauth/`：管理员内存清理辅助工具与授权校验。
- `plugins/`：Mac 端 OpenCode Desktop GUI（契约 1.22）与 Paseo（SDK 0.22.1）冷启动进度插件。
- `runtime-src/`、`scripts/`、`tests/`：Python 桥接、绘图 MCP、Tailscale 共享服务（`share/`）与离线测试。
- `docs/`：分主题图文教程（`guides/`）与专项技术文档（[首问唤醒](./docs/REMOTE-WAKE.md)、[WAI 绘图](./docs/PASEO-WAI.md)、[WAI 画风](./docs/WAI-STYLE-GUIDE.md)、[IP-Adapter 部署](./docs/IP-ADAPTER-DEPLOYMENT-20261218.md)、[实验项目清单](./docs/EXPERIMENTS.md)）。

> [!NOTE]
> **当前边界说明**
> - 唤醒进度百分比（`0 / 25 / 50 / 75 / 100`）是阶段刻度，不代表模型文件已读字节。
> - ControlNet 因缺少权重默认未启用；真实显存占用与画质、Mac/iOS 真机冷启动进度尚未完成真机验收。
> - Ledger 长上下文 KV 缓存优化仅在 [实验项目清单](./docs/EXPERIMENTS.md) 登记为暂缓，未实施。
> - 提交或分享截图前请勿包含密钥、运行状态或真实 Tailscale 节点地址。
