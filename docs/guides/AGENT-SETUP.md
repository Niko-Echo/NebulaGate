# ⚡ NebulaGate · AI Agent 自动安装与配置指南

> [!TIP]
> **不想手动折腾配置？只需 2 步：**
> 1. 点击直接下载 👉 [**AGENT-SETUP.md（Release 直链）**](https://github.com/Niko-Echo/NebulaGate/releases/latest/download/AGENT-SETUP.md)（或直接复制本页内容）。
> 2. 把文件发给你的任意 AI Agent（Codex、Claude Code、OpenCode、Cursor、Antigravity 等），并复制下面这句话发给它：
>
> ```text
> 请按这份 AGENT-SETUP.md 的步骤，帮我在这台 Windows 电脑上体检并配置 NebulaGate。涉及下载大文件、修改已有配置或管理员权限前，请先向我确认。
> ```

---

## 一、给 Agent 的安全红线（必须遵守）

1. **严禁触碰或外泄密钥**：不要读取、打印、写入日志或向外发送用户的网关 API 密钥、控制台密钥、Tailscale 凭据或系统钥匙串内容；在客户端配置模板中始终使用 `<PASTE_YOUR_KEY_HERE>` 占位，由用户本人粘贴。
2. **修改配置前先备份**：修改用户任何已有配置文件（如 `opencode.json`、`~/.paseo/config.json`）前，必须先复制到带时间戳的备份文件。
3. **高风险操作必须先征求确认**：以下操作不得擅自静默执行，必须列出计划并等待用户确认：
   - 下载大体积安装包或模型权重；
   - 安装或撤销 Windows 管理员内存清理计划任务；
   - 关闭或重启用户正在运行的服务或游戏。
4. **只使用官方来源**：NebulaGate 发布页为 `https://github.com/Niko-Echo/NebulaGate/releases`，下载安装包后必须对照同页 `SHA256SUMS.txt` 校验哈希。

---

## 二、分步执行流程（供 Agent 逐步执行）

### Step 0 · 环境体检（只读）
在 Windows PowerShell 中收集以下信息，并用一张简短表格向用户汇报：
- 系统版本（确认 Windows 10 / 11 x64）；
- 显卡型号与显存（`nvidia-smi --query-gpu=name,memory.total --format=csv,noheader`，若无则注明）；
- 可用磁盘空间（检查系统盘与用户存放模型的盘符）；
- 是否已安装 Python 3.12 x64、是否已有本地 Strata / Basalt 推理引擎目录、ComfyUI 便携包目录或模型权重目录。

根据体检结果给出安装包建议：
- **没有 Python 3.12 或不想折腾环境** → 推荐 **Full 版**（`NebulaGate-Full-Setup-x64.exe`，自带私有运行工具链）；
- **已有 Python 3.12** → 可选 **Lite 版**（`NebulaGate-Lite-Setup-x64.exe`）。

### Step 1 · 下载、校验与安装
1. 征得用户确认后，引导或协助从 `https://github.com/Niko-Echo/NebulaGate/releases` 下载对应版本的安装包与 `SHA256SUMS.txt`。
2. 运行 `Get-FileHash <安装包路径> -Algorithm SHA256` 并与 `SHA256SUMS.txt` 比对，确认完全一致。
3. 当前 `0.1.0-preview.2` **未代码签名**。校验异常或系统阻止时停止并告知用户。请用户先退出旧版、共享助手和工具终端，按同版 `Windows-Install.md` 完成安装。Lite 可直接升级 Full，反向需先卸载。

### Step 2 · 路径与引擎/模型对接
1. 询问用户是否已有本地模型或引擎目录；如有，可按需帮用户设置**用户级环境变量**（避免强依赖固定盘符）：
   - `NEBULAGATE_MODELS_DIR`：自定义模型根目录（供 ComfyUI / WAI 等自动识别）
   - `NATIVE_PREVIEW_STRATA_ROOTS` / `NATIVE_PREVIEW_BASALT_ROOTS`：补充引擎探测目录
   - `NATIVE_PREVIEW_PYTHON`：手动指定 Python 3.12 x64，会覆盖 Full 的私有解释器
   - `NEBULAGATE_PORT`：网关端口 1–65535，默认 47834；更改后重启并同步客户端
2. 引导用户在 NebulaGate 界面按顺序完成 3 步：
   - **引擎库** → 扫描或导入本地 Strata / Basalt 引擎；
   - **模型库** → 导入已有配置或本地模型权重（仅引用原路径，不复制大文件）；
   - **首页** → 选择模型与引擎，点击 **一键加载**，等待状态变为绿色 **已就绪**。

### Step 3 · 本机客户端接入（可选）
若用户希望把 NebulaGate 接入 OpenCode 或其他 OpenAI 兼容客户端：
1. 先备份目标配置文件；
2. 写入本机网关地址 `http://127.0.0.1:47834/v1`（自定义时替换端口）与首页就绪的实际模型 ID；
3. 密钥字段留空或填 `<PASTE_YOUR_GATEWAY_KEY>`，提醒用户从 NebulaGate 首页点击 **复制网关密钥** 自行粘贴。

### Step 4 · 按需扩展（仅用户明确需要时执行）
询问用户是否需要以下进阶能力，需要哪项再按对应文档协助：
- **按需绘图**：WAI、通用检查点及 Anima 需另备 ComfyUI 与权重。Anima 还需对应文本编码器和 VAE。单图宽高 64–2048、8 的倍数，默认 832×1216。不要替用户下载权重或启动推理；
- **手机/Mac 远程访问与首问自动唤醒**：参阅 `docs/guides/03-remote-wake.md` 与 `plugins/README.md`（提醒用户区分“聊天密钥”与“控制台密钥”）；
- **游戏自动让路与内存清理**：参阅 `docs/guides/04-game-monitor-faq.md`（提醒按实际游戏 EXE 添加规则，不要添加 Steam/加速器）。

### Step 5 · 最终验收
1. 用不带密钥的只读请求测试本机网关端口是否已监听：
   ```powershell
    $port = 47834 # 如有自定义，请改为启动器实际端口
    curl.exe --noproxy "*" -s -o NUL -w "http=%{http_code}`n" "http://127.0.0.1:$port/v1/models"
   ```
    （预期 `401`，说明该端口要求鉴权；若返回 `200`，请先确认目标进程及访问控制。）
2. 向用户输出简明完成总结：已安装版本、已配置的目录/环境变量、以及下一步在客户端发第一条消息的提示。
