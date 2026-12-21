<div align="center">

<img src="./docs/icon.png" width="88" alt="NebulaGate">

# NebulaGate

**本地显卡的安静闸门**

一键加载本地模型 · 按需出图 · 游戏自动让路 · 离开电脑也能远程唤醒

<a href="./docs/guides/01-quickstart.md"><img src="./docs/buttons/quickstart.svg" alt="5 分钟快速上手" height="38"></a>
<a href="#-图文教程"><img src="./docs/buttons/guides.svg" alt="图文教程" height="38"></a>
<a href="#-从源码构建"><img src="./docs/buttons/build.svg" alt="从源码构建" height="38"></a>

<sub>Windows 10 / 11 x64 · Go + Win32 原生界面 · 无 Electron · 关窗后常驻托盘</sub>

</div>

<br>

## ✦ 它能做什么

<table>
<tr>
<td width="50%" valign="top">

**🧠 本地推理，一键切换**<br>
<sub>模型库与引擎库分开管理，Strata / Basalt 多版本自由组合。只引用原路径，不复制大权重；缺分片会直接指出是哪个文件。</sub>

</td>
<td width="50%" valign="top">

**🎨 按需绘图，显存协同**<br>
<sub>接入本机 ComfyUI（WAI SDXL）。自动 / 共存 / 独占三种模式，支持区域控制、参考图 IP-Adapter、审图纠错、三视图与局部重绘。</sub>

</td>
</tr>
<tr>
<td valign="top">

**🎮 开游戏自动让路**<br>
<sub>只认你添加的游戏 EXE，打开 Steam 或加速器不会误触发。退出游戏后按原状态恢复；手动操作永远优先。</sub>

</td>
<td valign="top">

**📱 远程首问唤醒**<br>
<sub>平时卸载省电，手机或 Mac 发来第一条真实问题时自动加载。常关 / 自定义 / 常开三档，Tailscale 地址切换模型也不变。</sub>

</td>
</tr>
<tr>
<td valign="top">

**📊 看得见的资源**<br>
<sub>CPU、内存、GPU、显存、模型盘读写与生成速度。30 分钟历史，异常前后 30 秒可回看，另有独立桌面 HUD。</sub>

</td>
<td valign="top">

**🧹 内存清理有据可查**<br>
<sub>加载前 / 卸载后可自动清理，并如实记录前后可用内存读数——不夸大，也不把系统波动算作清理效果。</sub>

</td>
</tr>
</table>

<br>

## ✦ 离开电脑时（实机演示）

模型卸载待机时，在 Mac 或 iPhone 发出第一条真实提问即可自动唤醒 Windows 主机，实时显示阶段进度并在就绪后直接输出；模型已就绪时完全静默。

<div align="center">
<table>
<tr>
<td align="center" valign="bottom">
<img src="./docs/screenshots/remote-wake-mac.webp" width="480" alt="Mac 端 Paseo 远程首问唤醒实录"><br>
<sub><b>Mac · Paseo</b>（2× 加速实录）</sub>
</td>
<td align="center" valign="bottom">
<img src="./docs/screenshots/remote-wake-ios.webp" width="210" alt="iPhone 端 Paseo 远程首问唤醒实录"><br>
<sub><b>iPhone · Paseo</b>（2× 加速实录）</sub>
</td>
</tr>
</table>
<sub>注：冷启动百分比基于主机历史加载耗时动态估算并平滑插值（非模型文件已读字节）；Paseo 刚就绪时进度条会移到回答上方补满后自动收起。</sub>
</div>

<br>

## ✦ 界面一览

按软件左侧导航栏从上到下依次展示各功能页面：

### 首页
选模型和引擎，一键加载或卸载；资源监控、本机/远程 API 网关与自动唤醒状态一屏看全。

<div align="center">
<img src="./docs/screenshots/home.png" width="680" alt="NebulaGate 首页界面">
</div>

### 模型库
文字与绘图模型分类管理，只引用原路径、不复制大权重，支持校验文件与自定义显示名称。

<div align="center">
<img src="./docs/screenshots/models.png" width="680" alt="NebulaGate 模型库界面">
</div>

### 引擎库
Strata、Basalt、ComfyUI 每个引擎一张卡片，下拉切换已装版本或导入本地组件。

<div align="center">
<img src="./docs/screenshots/engines.png" width="680" alt="NebulaGate 引擎库界面">
</div>

### 实时监控
CPU、内存、GPU、显存与模型盘读写曲线，支持 30 分钟历史回看、游戏监测与一键开启桌面 HUD。

<div align="center">
<img src="./docs/screenshots/monitor.png" width="680" alt="NebulaGate 实时监控界面">
</div>

### 设置
内存清理、游戏联动、Tailscale 远程共享与自动唤醒、HUD 常规选项集中在一页。

<div align="center">
<img src="./docs/screenshots/settings.png" width="680" alt="NebulaGate 设置界面">
</div>

<div align="center">
<br>
<img src="./docs/preview.png" width="560" alt="NebulaGate 系统托盘四态图标预览"><br>
<sub>关闭主窗口后常驻系统托盘，四态图标对应待机、就绪、游戏让路与异常。</sub>
</div>

<br>

## ✦ 图文教程

| | 教程 | 内容 |
|:-:|---|---|
| ① | [**5 分钟快速上手**](./docs/guides/01-quickstart.md) | 准备引擎 → 导入模型 → 一键加载 → 接入客户端 |
| ② | [**按需绘图**](./docs/guides/02-image-generation.md) | ComfyUI 与 WAI 放置、三种显存模式 |
| ③ | [**远程与自动唤醒**](./docs/guides/03-remote-wake.md) | Tailscale 授权、唤醒三档、Mac 进度插件 |
| ④ | [**游戏、监控与排障**](./docs/guides/04-game-monitor-faq.md) | 游戏规则、HUD、内存清理、常见报错 |

<sub>技术文档：[首问唤醒](./docs/REMOTE-WAKE.md) · [WAI 绘图 / MCP](./docs/PASEO-WAI.md) · [画风指南](./docs/WAI-STYLE-GUIDE.md) · [IP-Adapter 部署](./docs/IP-ADAPTER-DEPLOYMENT-20261218.md) · [清理组件](./docs/CACHE-INSTALL.md) · [Mac 插件](./plugins/README.md) · [变更摘要](./CHANGELOG.md)</sub>

<br>

## ✦ 从源码构建

需要 Windows x64、PowerShell 7、Go 1.26.2+、Python 3.12。

```powershell
$env:GOPROXY = 'https://proxy.golang.org,direct'
python -B assets/generate_brand.py
./build.ps1
go test -count=1 ./...
```

产物输出到 `dist/`：`NebulaGate.exe`、`preview-share.exe` 与完整安装包 `NebulaGate-Installed.zip`（默认未签名）。

<details>
<summary><b>目录结构</b></summary>

```text
cmd/nebulagate/     主程序：界面、托盘、调度、唤醒、绘图、监控
cmd/mac-host/       Mac 主机接口
cmd/cache-*/        管理员内存清理辅助工具
internal/remote/    手机 / 浏览器远程控制面板
internal/cacheauth/ 清理授权校验
plugins/            Mac 端 OpenCode / Paseo 冷启动进度插件
runtime-src/        Python 桥接、绘图 MCP、Tailscale 共享服务
docs/               图文教程、截图与技术文档
```
</details>

<br>

> [!NOTE]
> **当前边界** · 唤醒进度为主机动态估算与客户端平滑插值（非已读字节） · ControlNet 缺权重默认不启用 · Paseo Mac/iOS 冷启动进度已完成实录，OpenCode Desktop 2.4.4（38 版）与真实显存画质仍待进一步实机验收 · Ledger 仅登记为暂缓实验

<div align="center"><sub>NebulaGate · 为一台常开的 Windows 显卡而写</sub></div>
