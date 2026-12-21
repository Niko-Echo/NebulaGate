[← 返回首页](../../README.md) · [① 快速上手](./01-quickstart.md) · **② 按需绘图** · [③ 远程唤醒](./03-remote-wake.md) · [④ 游戏监控与排障](./04-game-monitor-faq.md)

# ② 按需绘图与视觉配置（ComfyUI + WAI SDXL）

NebulaGate 可按需调度本机 ComfyUI（WAI SDXL 工作流），并与文字模型协同管理显存，支持日常人物/场景区域控制、参考图 IP-Adapter 引导、审图纠错、三视图与局部重绘。

![按需绘图模式示意图](./images/02-image-mode.svg)

## 目录准备

默认模型根目录按以下优先级解析：**`NEBULAGATE_MODELS_DIR` 环境变量** → 若本机已有 `E:\Strata\Modles` 则兼容沿用 → 否则回退到 **`%LOCALAPPDATA%\NebulaGate\models`**。

在模型根目录下按如下结构放置组件即可被自动识别：

```text
<模型根目录>/
├── ComfyUI_windows_portable/      # ComfyUI 便携包
└── WAI-illustrious-SDXL-v17/
    └── waiIllustriousSDXL_v170.safetensors
```

> [!NOTE]
> 如需使用本地 WD 图像标签提取（CPU 运行），可通过 `NEBULAGATE_WD_PYTHON` 指定独立 Python 路径，或放置在软件数据目录的 `vision-env\wd\Scripts\python.exe`；缓存目录会自动创建（也可用 `NEBULAGATE_WD_CACHE` 指定）。

## 三种图片调用模式怎么选？

```mermaid
flowchart TD
  Start["收到绘图请求"] --> Mode{"图片调用模式"}
  Mode -->|自动（推荐）| Auto["按显存余量决定共存或临时让路"]
  Mode -->|共存| Shared["保留文字模型常驻，直接出图"]
  Mode -->|独占| Sole["先卸载文字模型释放显存，出图后按需恢复"]
```

- **自动（推荐）**：16GB 显存日常图文混用首选，系统自动判断是否需要为绘图让出显存。
- **共存**：文字模型和绘图同时占用显存，响应最快，适合显存充裕时使用。
- **独占**：先卸载文字模型再出图，适合高分辨率、多图或参考图重绘。

## 进阶说明与当前边界
- 详细的 MCP 工具参数、区域控制、参考图 IP-Adapter 与三视图规范，请参阅 [WAI 绘图与 MCP 技术文档](../PASEO-WAI.md) 和 [WAI 画风指南](../WAI-STYLE-GUIDE.md)。
- **当前边界**：ControlNet 因缺少权重默认未启用；不同显卡上的真实显存峰值与出图画质需以你本机实测为准。

---
[← 上一篇：① 快速上手](./01-quickstart.md) · [下一篇：③ 手机远程与自动唤醒 →](./03-remote-wake.md)
