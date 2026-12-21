[← 返回首页](../../README.md) · **① 快速上手** · [② 按需绘图](./02-image-generation.md) · [③ 远程唤醒](./03-remote-wake.md) · [④ 游戏监控与排障](./04-game-monitor-faq.md)

# ① 5 分钟快速上手（本机聊天）

本教程带你用最短路径跑通 **Windows 10 本机文字模型推理**。绘图、手机远程控制与自动唤醒均为可选功能，跑通本机聊天后再按需开启即可。

![NebulaGate 5 分钟快速上手三步图](./images/01-quickstart-steps.svg)

## 准备清单

- **操作系统**：Windows 10 x64（兼容 Windows 11）
- **主程序**：`NebulaGate.exe`
- **运行环境与组件**：
  - Python 3.12（已加入系统 `PATH`，或放在主程序同级 `python\python.exe`）
  - 至少一个推理引擎（Strata 或 Basalt）
  - 至少一个本地模型权重（或已有 Strata/Basalt 配置文件）

> [!TIP]
> 无需强制放在 `E:` 盘。程序会自动探测同级 `engines\`、`%LOCALAPPDATA%\NebulaGate\` 与系统 `PATH`；也可通过环境变量 `NEBULAGATE_MODELS_DIR`、`NATIVE_PREVIEW_PYTHON`、`NATIVE_PREVIEW_STRATA_ROOTS`、`NATIVE_PREVIEW_BASALT_ROOTS` 指定自定义目录。

## 操作流程

```mermaid
flowchart LR
  A["1. 引擎库<br/>扫描或导入引擎"] --> B["2. 模型库<br/>导入权重或配置"]
  B --> C["3. 首页<br/>选模型与引擎并一键加载"]
  C --> D["4. 复制本机 API 与密钥<br/>接入任意兼容客户端"]
```

### 第 1 步：在「引擎库」准备推理引擎
1. 打开 `NebulaGate.exe`，点击左侧 **引擎库**。
2. 点击 **重新扫描**（或 **导入本地引擎** 选择你的 Strata / Basalt 目录）。
3. 列表状态显示 **已就绪** 即表示可用。

### 第 2 步：在「模型库」导入模型
1. 点击左侧 **模型库**，导入已有配置文件或选择本地模型权重。
2. NebulaGate **只引用原路径，不复制大权重文件**。
3. 若模型缺少配套文件（如 Strata 原生包、分词器或 PLE 分片），界面会标出缺失项，补齐后可点击检查。

### 第 3 步：回「首页」一键加载并接入客户端
1. 回到 **首页**，在顶部下拉框选择刚导入的 **模型** 与 **引擎版本**。
2. 点击 **一键加载**，等待状态变为绿色 **已就绪**。
3. 在下方「API 网关与远程共享」区域：
   - 点击本机地址旁的 **复制地址**（默认 `http://127.0.0.1:47834/v1`）。
   - 点击 **复制网关密钥**（密钥仅保存在本机）。
4. 将地址和密钥填入任意 OpenAI 兼容客户端（如 OpenCode、Cherry Studio 等），模型名填写首页就绪的模型 ID 即可开始对话。

---
**下一步**：需要本机 AI 绘图？前往 [② 按需绘图与视觉配置 →](./02-image-generation.md)
