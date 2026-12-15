<div align="center">
  <img src="./docs/icon.png" width="112" alt="NebulaGate">
  <h1>NebulaGate</h1>
  <p>在 Windows 上管理本地文字模型、绘图任务和远程调用。</p>
  <p><strong>Windows 10 x64</strong> · Go / Win32 · 中文界面</p>
  <a href="#开始使用">开始使用</a> · <a href="#从源码构建">从源码构建</a> · <a href="./CACHE-INSTALL.md">清理组件部署</a>
</div>

## 功能亮点

| 场景 | 操作 |
| --- | --- |
| 本地推理 | 导入模型，选择 Strata 或 Basalt 版本，检查配套文件后加载 |
| 按需绘图 | 连接本机 ComfyUI，使用 SDXL 工作流，选择共存或独占模式 |
| 游戏让路 | 按规则释放模型资源，退出游戏后按原状态恢复 |
| 实时监控 | 查看 CPU、GPU、内存、显存、模型盘读写及 token 速度，可开启 HUD |
| 多端接入 | 从首页复制本机 API 地址，按需开启 Tailscale 远程共享 |

## 界面预览

首页、模型库、引擎库与实时监控截图待补。下图展示应用图标和系统托盘的待机、就绪、游戏让路及异常状态。

![应用与四态托盘](./docs/preview.png)

## 开始使用

1. 运行构建产物 `dist\NebulaGate.exe`。模型权重、推理引擎和 Python 运行环境需单独准备。
2. 在「引擎库」扫描或导入本机组件，在「模型库」导入模型配置或权重。部分 GGUF 需要配套的 Strata 原生包、分词器或 PLE 分片。
3. 在首页选择模型和引擎，点击「一键加载」。就绪后从首页复制地址和密钥到客户端。密钥仅保存在本机。
4. 需要远程调用时再开启共享并完成 Tailscale 授权。单独部署时请将 `preview-share.exe` 保留在主程序旁。

原生界面不依赖 Python。模型管理等功能使用 Python 桥接，可通过 `NATIVE_PREVIEW_PYTHON`、`NATIVE_PREVIEW_STRATA_CONTROL` 和 `NATIVE_PREVIEW_BASALT_PYTHON` 指定环境。部分模型及绘图默认路径仍针对本机布局，迁移时需检查路径。

## 从源码构建

在 Windows x64 上准备 PowerShell 7、Go 1.26.2 或兼容的新版本、Python 3.12。将 go.exe 和 python.exe 加入 PATH。首次构建需要下载 Go 依赖。

```powershell
$env:GOPROXY = 'https://proxy.golang.org,direct'
python -B assets/generate_brand.py
./build.ps1
go test -count=1 ./...
```

构建脚本从 `runtime-src/` 生成桥接代码，输出到 `dist/`。完整安装包为 `NebulaGate-Installed.zip`。涉及管理员权限的清理组件请按[部署与验证说明](./CACHE-INSTALL.md)单独检查。默认构建未签名。

## 目录

- 根目录的 Go 文件实现窗口、托盘、模型调度、网关和监控。
- `assets/` 包含品牌资源生成脚本，`docs/` 存放展示图片。
- `runtime-src/` 包含 Python 桥接源文件和独立的共享服务模块。
- `cmd/` 和 `internal/` 包含清理工具和授权验证代码。

提交前请检查暂存清单。请勿提交模型、密钥、运行状态、设备地址或含真实连接信息的截图。

