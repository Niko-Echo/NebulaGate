# NebulaGate 40 依赖审计 · 2026-12-21

Windows 10 19045，Ryzen 5 7500F。桌面状态轮询、清理偏好和共享管理已移入 Go。模型启动仍需要相应运行时。本机没有可用的 CPU 封装传感器接口，温度与功率尚未完成硬件验收。

## CPU：数据来源与验收

参考 Argus [架构](https://github.com/Ray-lea/Argus/blob/main/docs/architecture/README.md)和[硬件说明](https://github.com/Ray-lea/Argus/blob/main/docs/guide/hardware-data.md)，独立实现只读适配。Windows 使用率不能推导 Ryzen SMU 温度或封装功率。未引入 Argus 代码、驱动或服务。

1. 优先读取 HWiNFO `Global\HWiNFO_SENS_SM2`，校验布局、原始名称、单位、时间和复制前后头部。AMD 看 CPU (Tctl/Tdie)，Intel 看 CPU Package；功率取 CPU Package Power。
2. 可用已运行的 LibreHardwareMonitor `http://127.0.0.1:8085/data.json`；无代理和重定向，超时 250 ms，失败退避 15 秒。Windows EMI/PDH 只补充封装功率，失败退避 60 秒。
3. 本机没有 SM2 映射或 8085 监听，EMI 两次返回 `0x800007d5`。GCCMbSensord、EasyTuneEngineService 和 MsIo64 签名有效，但 CPU_DUMP.XML 功率 N/A、无温度，`root/Hardware:NumericSensor` 返回 `0x80041001`。未直接访问驱动，未替用主板、热区或整机功耗。

实机下一步：用户在可信 HWiNFO 传感器窗口启用 Shared Memory Support，或启用仅回环可访问的 LHM Web Server。保持监控可见，对照封装读数；关闭提供方确认过期，休眠恢复后再核对。可设置 `NEBULAGATE_SENSOR_PROBE=1` 执行 `go test ./cmd/nebulagate -run TestLocalCPUReadOnly -v -count=1`。Intel 仅验证模拟数据。公开 [7900X SM2 录制样本](https://github.com/Seraksab/Hwinfo.SharedMemory.Net/blob/HEAD/Tests/TestData/hwinfo-sm2-snapshot.bin) 按录制时间解码为 53.125 °C、61.649 W，不能作为本机读数。

`cpu_shared_windows.go`、`cpu_sensors_windows.go` 与 `resource_view_windows.go`：按可见性独立异步采样，约 2 秒一次，快照 4 秒过期，SM2 时间容差 6 秒；睡眠前的迟到结果作废。HUD `使用率(温度) 功率`，缺值 `--`，零值保留。详情 3 在 96/120/144 DPI 下宽 670/857/1015 px，比较上限 700/875/1050 px。

## 模块与取舍

- Win32 窗口、托盘、悬浮条、游戏保护：Go 和系统进程、窗口、内存、磁盘、PDH 接口；`x/sys` v0.43.0 负责系统调用，`coder/websocket` v1.8.12 用于流式指标。主机 2/5 秒、令牌 2 秒分频。保留独立 CLI 的 game_watch 和 Job 管理，桌面采样不启动脚本。
- `model_status_windows.go`：3 秒状态定时器不再拉起 Python。回环 `/models` 先验 401 再带密钥，禁代理及跳转，检查运行实例、模型别名和加载状态。Strata/Basalt 启停、配置转换和监督仍保留 Python、对应引擎和权重；迁移前需复测卸载、取消和异常回收。
- `cache_windows.go`：只在字节锁内原子保存偏好并读回。执行清理仍由 `internal/cacheauth`、任务计划 COM（go-ole v1.3.0）、授权及三层固定摘要保护。安装包中清理组件 ZIP 实测 8,478,695 字节，不能用普通进程直接替代。见 [安装说明](CACHE-INSTALL.md)。
- 本地网关、唤醒与 `internal/remote` 控制面板使用 Go HTTP 和浏览器资源。`share_windows.go` 直接管理私有管道、Job、授权阶段及停止，省掉常驻 Python 中间进程；登录链接不写状态。共享才需要独立 tsnet 助手 `preview-share.exe`（23,989,760 字节），避免将网络栈并入主程序。只验证模拟子进程，未联网授权。
- `runtime-src` 为九个嵌入脚本的来源；`build.ps1 -BridgeOnly` 无需 Go，检查唤醒、空闲、清理标记，`preview_cache.py` 映射为 `wincache.py`。尊重显式解释器路径，优先便携或私有环境，过滤 WindowsApps；带版本说明的发行目录按需检查 Python 3.12 x64。已装私有 Python 目录 91,403,713 字节。Lite 不捆绑 Python、Go、PowerShell；Full 的开发工具仅供构建。后续可将工具包独立分发。
- 图像、视觉与 MCP：桌面队列和协议在 Go；ComfyUI、便携 Python、GPU 库、WAI 权重、Union、IP-Adapter、CLIP Vision、WD 标签环境及视觉模型按功能提供。保留现有工作流和隔离进程，避免把推理依赖塞进 Lite。未启动模型。
- `cmd/mac-host` 单独构建；Paseo/OpenCode 插件依赖各自宿主与 SDK。Node、TypeScript 用于开发验证，不是 Windows 监控前置。保留 39 的共享订阅与时钟，Mac 旧版宿主仍待实测。
- 构建用 Go 1.26、PowerShell、资源 `.syso`；仅重新生成品牌资源时需要 Python 脚本。独立 share 模块单测需其模块缓存。发布时应配套核对助手及授权组件，不能拿旧 dist 替代。

## 耗时与交付

临时目录和回环模拟服务，旧 CLI 各 10 次，比较调用中位数，非模型推理时间：

- 状态查询 92.0924 → 1.00535 ms；保存 cache-auto 92.58905 → 2.51335 ms。每次均减少一个 Python 子进程。
- Python 资源 CLI：旧 `nvidia-smi` 热调用 60.848 ms；缓存 NVML 首次 19.9677 ms，100 次热采样中位 0.0045 ms，未回退。优先显存 v2，避免本卡约 308 MiB 保留显存差异。失效时最多每 30 秒尝试一次 CLI。
- 无 CPU 提供方时旧首次 408.43 ms，新两次独立冷探测分别 135.55 ms、2.04 秒；冷启动波动大，收益是隔离等待。退避期新 1,000 次约 1.005 ms，旧低于计时分辨率。

E 盘隔离重建桥接并比对源码。`go test ./... -count=1`、`go vet ./...`、share 模块测试、Python 25 项、Node 面板 4 项、插件模拟及两套 `tsc --noEmit` 通过。中途两个图像测试清理临时目录遇到 Windows “目录非空”，同一源码整套复跑通过，偶发原因未确认。

`.native-tmp/NebulaGate-cpu-lite-40.exe` 为未安装的 Windows GUI 候选，10,592,256 字节，较 Union 38 增加 44,032 字节。已核对 GUI 子系统及三枚摘要与本机嵌套授权载荷。SHA-256：`B7FF4009F712BBEB57FF986AA37FD6474A90D9312B350D7CF8E3CCBCC2816031`。
