# NebulaGate Wake 39 · Paseo 冷启动进度

基于 Mac DSH 38 smooth-fix。本次只更新 Paseo。Mac 及 iPhone 目标版本为 Paseo 0.21.5，尚待真机验收。升级、实测和回滚见 [Mac Codex 交接](MAC-CODEX.md)。

首次探测已就绪时静默。首次探测到加载时，主机为该 agent 的本轮追加一条独立插件行。进度在左侧显示，不依赖输入框横滑；正文直接交给 Paseo，保留原生 Markdown、代码块、选择及复制。没有启动弹窗。滚离该行后可看辅助胶囊和侧栏徽标。

主机状态估算最高显示 99%。只在实际就绪后约 350 ms 补满，保持 1 秒，约 200 ms 收起。切换视图共享同一轮时钟。失败、取消和订阅关闭会清理进度；短回答先完成时最多等下一次原定探测确认就绪，正文无需等待。网关轮询设置沿用 38。

**兼容性与历史记录**：本地只读 `@getpaseo/plugin`、`@getpaseo/client` 均为 0.22.1。转换器只接受插件行作为返回值，不能在原生答案前直接插入并返回原文。因此本版移除答案转换器，改用 `timeline.append`。每轮冷启动增加一次 Paseo 时间线写入，内容仅为插件标识和随机轮次标识，不写入正文、进度或配置。行隐藏后底层记录可能保留。若主机缺少或拒绝追加接口，仅显示辅助提示。没有实际 0.21.5 SDK 可供比对，不能把本地检查视为旧版兼容证明。

随附的 OpenCode 2.4.4 插件仍为 38 版本，使用 `gui-experimental.cjs` 和 `server.js`；`init.ts` 和 `plugin.toml` 仅供对照。`Install.command` 是双插件安装器，不用于本次单独升级。

## OpenCode 38 与旧版回滚说明

### NebulaGate Wake 38 · Mac 适配版

适配 Mac OpenCode Desktop 2.4.4 和 Paseo 0.21.5。运行前审阅源码，将解压后的目录放在长期保留的位置，再执行 bash Install.command。安装器备份当前 JSON 配置，遇到已有同名 OpenCode 目录会停止。只用于已有 providers.launcher.settings.baseURL 与 apiKey 的标准 JSON 配置，OpenCode 版需要已有的直接密钥值。两端直接读取本机配置，不另存密钥，不使用控制接口。请勿分享本机配置、备份或密钥文件。

OpenCode 2.4.4 使用 gui-experimental.cjs 和 server.js（只读 RPC，固定读取 launcher，HTTPS ts.net /v1/wake/status，不跟随重定向），在窗口底部显示。原始 1.22 格式 init.ts 和 plugin.toml 只供源码对照，不安装。Paseo 选择 launcher，缺失时使用默认 provider，采用独立 HTTP 连接。Mac 与 iPhone 各自在 Paseo 里核对并允许此插件。加载中进度在聊天底部独立显示；模型刚就绪时进度条临时显示在回答文字上方，回答继续输出时把它往上顶，随后自动收起。另有胶囊和侧栏徽标。紧凑布局仅保留阶段、百分比和秒数，冷启动不弹窗，仅保留异常提醒。滚离底部时进度行可能不可见。百分比来自主机动态估算。客户端平滑插值，收到就绪后约 350 毫秒补满，在 100% 停留约 1.1 秒再收起，不延迟回答，多会话可能共享同一轮进度。无需对模型追加提示或工具。

从 37 版升级无需重装 iPhone 客户端。升级时先备份同名目录，再替换 OpenCode 目录中的 package.json、server.js 和 gui-experimental.cjs 并执行 opencode reload。Paseo 替换原安装源目录的文件并执行 paseo plugin reload nebulagate-wake-progress。卸载时用 paseo plugin remove nebulagate-wake-progress，删除 opencode.json 的 plugins 中对应路径并移出该插件目录，最后重载。切勿直接覆盖整个模型配置。

验收时在 Windows 允许自动唤醒，每端各从 standby 发问。检查进度、自动隐藏、原回答、已加载时静默。iPhone 还要检查键盘弹出、胶囊滚至末端和窄屏。Mac 端测试结果不代表 iPhone 实机通过。
