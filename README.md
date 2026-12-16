<div align="center">
  <img src="./docs/icon.png" width="112" alt="NebulaGate">
  <h1>NebulaGate</h1>
  <p>在 Windows 上管理本地文字模型、绘图任务和远程调用。</p>
  <p><strong>Windows 10 x64</strong> · Go / Win32 · 中文界面</p>
  <a href="#开始使用">开始使用</a> · <a href="#从源码构建">从源码构建</a> · <a href="./docs/CACHE-INSTALL.md">清理组件部署</a>
</div>

## 功能亮点

| 场景 | 操作 |
| --- | --- |
| 本地推理 | 导入模型，选择 Strata 或 Basalt 版本，检查配套文件后加载 |
| 按需绘图 | 连接本机 ComfyUI，使用 SDXL 工作流，选择共存或独占模式 |
| 游戏让路 | 按规则释放模型资源，退出游戏后按原状态恢复 |
| 实时监控 | 查看 CPU、GPU、内存、显存、模型盘读写及 token 速度，可开启 HUD |
| 多端接入 | 从首页复制本机 API 地址，按需开启 Tailscale 远程共享 |

## 图标预览

下图为应用图标与系统托盘四态图标预览：上方展示应用主图标的多尺寸渲染（16 / 24 / 32 / 48 / 256 px），下方展示系统托盘在待机、就绪、游戏让路和异常四种状态下（16 / 32 px 实际尺寸与放大视图）在深浅背景中的对比效果。

![应用主图标与四态托盘预览](./docs/preview.png)

## 开始使用

1. 运行构建产物 `dist\NebulaGate.exe`。模型权重、推理引擎和 Python 运行环境需单独准备。
2. 在「引擎库」扫描或导入本机组件，在「模型库」导入模型配置或权重。部分 GGUF 需要配套的 Strata 原生包、分词器或 PLE 分片。
3. 在首页选择模型和引擎，点击「一键加载」。就绪后从首页复制地址和密钥到客户端。密钥仅保存在本机。
4. 需要远程调用时再开启共享并完成 Tailscale 授权。单独部署时请将 `preview-share.exe` 保留在主程序旁。

原生界面不依赖 Python。模型管理等功能使用 Python 桥接，可通过 `NATIVE_PREVIEW_PYTHON`、`NATIVE_PREVIEW_STRATA_CONTROL`、`NATIVE_PREVIEW_BASALT_PYTHON`、`NATIVE_PREVIEW_STRATA_ROOTS` 和 `NATIVE_PREVIEW_BASALT_ROOTS` 指定或补充运行环境与引擎路径。

**本机路径与 E 盘限制**：当前代码仍包含面向开发机 E 盘的固定路径假设，在无对应目录的机器或盘符上使用相关功能时需注意：
- 首页默认模型库根目录（`cmd/nebulagate/home_choices_windows.go` 中的 `modelsRoot`）及部分默认引擎探测路径硬编码为 `E:\Strata\Modles`、`E:\Strata\control`（其中 `modelsRoot` 无环境变量覆盖）。
- 本地 WD 图像标签推理（`cmd/nebulagate/vision_windows.go`）固定调用 `E:\Strata\vision-env\wd\Scripts\python.exe`，并将临时缓存目录设为 `E:\Strata\vision-env\cache`；部分附属脚本与测试同样引用了 `E:\Strata\...` 路径。

## 从源码构建

在 Windows x64 上准备 PowerShell 7、Go 1.26.2 或兼容的新版本、Python 3.12。将 go.exe 和 python.exe 加入 PATH。首次构建需要下载 Go 依赖。

```powershell
$env:GOPROXY = 'https://proxy.golang.org,direct'
python -B assets/generate_brand.py
./build.ps1
go test -count=1 ./...
```

构建脚本从 `runtime-src/` 生成桥接代码到 `cmd/nebulagate/bridge/`，输出可执行产物到 `dist/`。完整安装包为 `NebulaGate-Installed.zip`。涉及管理员权限的清理组件请按[部署与验证说明](./docs/CACHE-INSTALL.md)单独检查。默认构建未签名。

## 目录

- `cmd/nebulagate/`：主程序 Go 源码与单元测试（窗口、托盘、模型调度、网关、绘图与监控）及内置工作流模板。
- `cmd/cache-*` 与 `internal/cacheauth/`：管理员清理辅助工具与授权校验代码。
- `runtime-src/`：Python 桥接源文件与独立的 Tailscale 共享服务模块（`share/`）。
- `assets/` 与 `docs/`：品牌资源生成脚本、展示图片与管理员部署说明。
- `scripts/` 与 `tests/`：构建覆盖脚本、离线桥接单元测试与界面冒烟脚本。

提交前请检查暂存清单。请勿提交模型、密钥、运行状态、设备地址或含真实连接信息的截图。

