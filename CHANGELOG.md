# NebulaGate 变更摘要（截至 2026-12-21）

本文档汇总自发布基线 `7dde028` 以来同步至源码仓库的主要更新，并明确区分已实现/离线测试范围与尚未真机实证的边界。

## 2026-12-26 · 通用模型适配、Anima 支持与五项开源限制解除
- **WAI v17 P0 优化与 Qwen Skill**：`wai-v17.json` 新增 `CLIPSetLastLayer (-2)`、同步 `karras` / 28 步；网关自动补齐可覆盖的质量前置词与基础防崩负面词；新增 `docs/skills/wai-illustrious/SKILL.md`，并将生图工具描述改为允许简短过渡文字且须同轮立即调用。
- **通用 ComfyUI 绘图模型与 Anima 支持**：新增 `anima.json`、`image_models_windows.go/_test.go`，解除单一文件名硬编码，自动识别整合包检查点与 `models/diffusion_models/` 下 Anima 三件套（Qwen3 编码器 + Qwen Image VAE）。
- **文字模型去硬编码**：Strata 高级面板、网关视觉状态与审图后端解除模型名/版本绑定，改为按运行参数与当前就绪快照动态读取。
- **五项开源通用适配**：WD 识图无管理员清理授权时可跳过清理（仍检查 RAM）；支持非弹性显存图文共存（显式 8192 MiB / 自动 8448 MiB 空闲显存）；单图分辨率上限放宽至 `2048×2048`；Strata 高级面板支持任意非负 GPU 编号；支持 `NEBULAGATE_PORT` 覆盖默认端口及任意命名的便携 ComfyUI 目录。

## 2026-12-21 · 预览版 40、MPL-2.0 许可与双版发布准备
- **许可证与致谢**：根目录新增 `LICENSE`（MPL-2.0），在 `README.md` 补充第三方项目致谢与 Lite / Full 双版安装说明。
- **ControlNet Union（单图显式 Canny）**：新增 `controlnet_windows.go`、`controlnet_windows_test.go` 与 `docs/CONTROLNET.md`，完成 WAI SDXL 单图显式 Canny 单机实出图验证（非全客户端验收）。
- **Mac / iOS 进度插件**：Paseo 39 标为实验功能；保留 OpenCode Desktop 2.4.4 适配说明。

## 2026-12-21 · 动态加载估算、平滑进度与 Mac 38 插件（第一批）
- **主机动态加载历史预测与平滑进度**：新增 `load_timing_windows.go`、`load_motion_windows.go` 及配套单测，基于历史加载耗时动态估算进度并平滑推进；修复 `advanced_panel_windows.go` 重载就绪后的状态同步。
- **手机远程面板平滑动画**：更新 `internal/remote/panel.html` 并新增 `internal/remote/panel_motion_test.mjs`。
- **Mac 端 Wake 38 smooth-fix 插件**：适配 Mac OpenCode Desktop 2.4.4（`package.json`、`server.js`、`gui-experimental.cjs`）与 Paseo 0.21.5（加载中在聊天底部独立显示，刚就绪时移至回答上方、约 350ms 补满并在 100% 停留约 1.1s 自动收起）；更新 `plugins/Install.command`、`plugins/README.md` 与 `plugins/test-wake.mjs`。
- **离线桥接测试复现验证**：核实 `cmd/nebulagate/bridge/wincache.py` 由 `./build.ps1 -BridgeOnly` 从 `runtime-src/preview_cache.py` 生成；先执行 `./build.ps1 -BridgeOnly` 后，`TestForceOwnedInferenceTree` 与 `tests/test_cache_bridge.py` 均可在发布树完整离线通过。

## 1. Windows 桌面主程序、监控与存储
- **模型与引擎解耦、托盘与状态视觉**：完善模型库/引擎库管理、自定义存储路径、品牌托盘摘要及状态行视觉区分（就绪、待命、加载、暂停、异常与进度条）。
- **实时监控与 HUD 增强**：新增 30 分钟 5 秒环形内存历史（`monitor_history_windows.go`）、异常事件前后 30 秒上下文追踪（`monitor_events_windows.go`）、模型盘读写异常与上下文标记（`monitor_disk_windows.go`、`monitor_disk_context_windows.go`）及 HUD 数字防抖与降频隐藏。
- **内存清理读数**：在授权清理调用前后读取可用物理 RAM（MiB 差值）并供首页与手机端对照显示。

## 2. 首问自动唤醒、远程控制与共享代理
- **三档自动唤醒策略**：新增 `常关 / 自定义 / 常开` 三档（`wake_policy_windows.go`、`chat_wake_windows.go`），支持空闲自动卸载（`wake_idle_windows.go`）、手动卸载暂停与恢复、游戏暂停开关、流式冷启动 2 秒 SSE 心跳与阶段进度（`0/25/50/75/100` 阶段刻度，非字节进度）。
- **只读唤醒状态接口与代理白名单**：新增脱敏只读鉴权接口 `GET /v1/wake/status`（`wake_status_windows.go`，不触发唤醒、不续期空闲计时）并在 `scripts/share-overlay.ps1` 同步共享代理白名单。
- **远程控制面板与主机接口**：新增 `internal/remote/`（手机/桌面远程控制面板与状态刷新）、`cmd/nebulagate/control_host_windows.go` 与 `cmd/mac-host/`。

## 3. Qwen / WAI SDXL 绘图与视觉链路
- **日常人物/场景与区域控制**：新增 `wai_regions_windows.go`、`single_layout_windows.go`、`wai_prompt_windows.go`、`wai_fields_windows.go`，接入 ComfyUI 区域条件组合与提示词隔离。
- **参考图 IP-Adapter、审图纠错与三视图/局部重绘**：新增 `reference_adapter_windows.go`、`front_adapter_windows.go`、`wai_review_windows.go`、`three_view_windows.go`、`three_view_quality_windows.go`、`view_outlier_windows.go`、`local_edit_windows.go`，并同步 Python MCP 桥接 `runtime-src/launcher_image.py` 与离线测试 `tests/test_launcher_image_mcp.py`。

## 4. Mac 端冷启动进度插件（测试版 37）
- 新增 `plugins/paseo-wake-progress/`（Paseo daemon + iPhone 客户端，对话底部进度行 + 紧凑屏开始/终态通知）与 `plugins/opencode-wake/`（OpenCode Desktop GUI 契约 1.22，左侧优先进度胶囊）。
- 新增无密钥安装入口 `plugins/Install.command`、使用与回滚说明 `plugins/README.md` 及 Node 模拟测试 `plugins/test-wake.mjs`。

## 5. 文档、实验登记与验收边界
- 新增 `docs/REMOTE-WAKE.md`、`docs/PASEO-WAI.md`、`docs/WAI-STYLE-GUIDE.md`、`docs/IP-ADAPTER-DEPLOYMENT-20261218.md`、`docs/EXPERIMENTS.md`。
- **暂缓项**：Ledger 长上下文 KV 缓存优化仅在 `docs/EXPERIMENTS.md` 登记为暂缓，未实施。
- **未实证边界**：ControlNet 因缺少权重未启用；真实显存占用与出图画质、Mac/iOS 真机冷启动进度均未完成真机验收；进度百分比仅为阶段刻度。
