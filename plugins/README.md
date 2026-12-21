# NebulaGate 加载进度 · Mac 测试版 37
面向 Mac 的 OpenCode Desktop GUI（插件契约 1.22）和 Paseo daemon（按 SDK 0.22.1 检查）。解压后在本机运行 bash Install.command。也可以单独执行 paseo plugin install "$PWD/paseo-wake-progress" 或仅将 opencode-wake 复制到 ~/.config/opencode/plugins/nebulagate-wake。先检查已有安装，旧版同名插件请先备份。无需在 iPhone 另装插件。

OpenCode 首次启用时核对网络和钥匙串权限。在命令面板搜索 NebulaGate，选择配置加载进度，输入可信 Tailscale HTTPS 网关 /v1 地址、实际提供商 ID（例如 launcher）和对应的网关 API 密钥。不要用控制密钥。只在本机密钥输入框填写，保存在系统钥匙串。
Paseo 由 Mac 服务端读取 ~/.config/opencode/opencode.json 的首个 Tailscale 或本机 47834 提供商（标准 JSON，支持 apiKey、{file:...}、{env:...}）。多地址时先确认顺序。仅识别 opencode 提供商和对应的 provider/model。手机仅接收阶段数据。

验收：先将 Windows 自动唤醒设为常开，模型卸载后，在 Mac 和 iPhone 分别发送真实首问，每项分开冷启动。Paseo 在输入框上方的对话底部有独立进度行，紧凑界面另有一次开始通知；请在键盘展开、胶囊滑到最右、320pt 窄屏测试。滚离消息底部可能只见临时通知。OpenCode 为左侧优先的进度胶囊。就绪后再次提问应保持静默。百分比是阶段刻度。状态属于主机，多个同提供商会话同时等待时可能显示同一轮加载。未在 Mac/iOS 真机验证。
卸载：先在 OpenCode 命令面板执行 NebulaGate 移除进度连接，再禁用并移出上述插件目录。在 Paseo 插件管理中停用并卸载 nebulagate-wake-progress。安装不会改模型配置。
