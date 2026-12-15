# NebulaGate · Windows x64 管理员安装

## 产品安装与升级

将 `NebulaGate-Installed.zip` 导入既有的管理员软件分发系统。正常产品安装或升级中，
在完成下述发行验证后，从普通用户无法写入的解包目录运行机器安装命令
`"<管理员专用解包目录>\CacheStage.exe" install-product`（SYSTEM/管理员令牌）。
将退出码 `0` 设为发布新版启动器和快捷方式的前置条件。此后按产品原有位置安装
`NebulaGate.exe` 和包内可选的 `preview-share.exe`；快捷方式以普通权限启动。

从 `NativeLauncher.exe` 升级时，保留 `%LOCALAPPDATA%\NativeLauncherPreview`
及 `NativeLauncherPreviewShare`。先完成组件安装验证，再将现有快捷方式重定向到
`NebulaGate.exe`。若曾为旧版启用开机自启，由部署流程仅在 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
中的 `NativeLauncherPreview` 值确实指向本次替换的旧 EXE 时更新它的带引号路径；
回退时恢复原目标。值名及启动参数沿用旧版。

`install-product` 在 `%SystemRoot%\NativeLauncherCacheAdminV1` 安装单次清理入口
`CacheManual.exe` 和固定用途的部署入口 `CacheProvisionV1.exe`。发布新文件时检查固定路径、
所有者、ACL、链接及嵌入文件的 SHA-256。已有同路径且通过保护检查的 `CacheManual.exe`
会保留，不要求它与新版字节一致。此步骤不发布 `CacheDeployV2.exe`、不注册任务、不清理内存。
首页或设置中点击一次「立即清理」会以 Windows `runas` 请求单次授权；批准后同一操作
返回清理结果，拒绝则取消。是否显示 UAC 或管理员凭据提示由 Windows 的 UAC 策略决定。

## 可选的持久授权部署

普通账户在设置中点击「部署组件」会直接发起 Windows `runas`。批准后，固定入口安装
同目录的 `CacheDeployV2.exe`（内嵌固定清理程序）；启动器重新核验路径、ACL 和发行 SHA-256，
在原位显示「持久授权」。批准和部署共用 60 秒时限；取消、失败和超时会显示在设置页。
只有再点击「持久授权」并完成确认，才会安装任务运行文件和注册任务。已有任务照常使用。

受管分发也可在可信管理员上下文运行 `CacheComponent-Release.zip` 中的 `CacheStage.exe`
**不带参数**，只发布 `CacheDeployV2.exe`；旧的 `install-manual` 参数仍可用于只安装
单次清理入口。

## 发行与信任

**组织渠道**：在组织受信任的构建机上由已批准的代码签名证书生成发行包。
构建机应从可信 SDK 提供 `signtool.exe`，批准的签名证书应在构建账户的 `CurrentUser\My` 中：

```powershell
.\build.ps1 -CacheSigningThumbprint <组织代码签名证书指纹> -CacheTimestampServer <组织批准的时间戳服务器>
```

构建在嵌入前签名两个原生清理程序和管理员组件，并签名最终安装程序和启动器。
分发端应在管理员专用目录解包，部署前用
`Get-AuthenticodeSignature -LiteralPath <管理员专用目录>\CacheStage.exe` 验证 `Status` 为 `Valid`，
并将 `SignerCertificate.Thumbprint` 与独立维护的批准签名者指纹核对。也可用 SDK 的
`signtool verify /pa` 验证签名，再通过 Windows 文件属性中的「数字签名」核对签名者证书指纹。
在同一受控目录按批准的发布者核验应用产物。部署命令使用绝对路径，
按安装目的选择参数，并检查退出码 `0`。启动器和 `CacheStage.exe` 应来自同一发行包。
预先批准的发布者和机器信任策略由组织维护。

**离线管理员渠道**：管理员可从经过独立审核的源代码和工具链，在可信机器的管理员专用工作区
自行构建。由该可信构建端审批产物并通过受控的只读介质交付，或通过独立认证的发布渠道
传递批准的安装器摘要。部署端把批准的安装器放入普通账户不能写入或替换的管理员专用目录，
独立核验交付来源（使用审批摘要时应核验该目录中最终将执行的文件），再从已建立的管理员
安装上下文运行上述固定命令。工作区 ZIP、同目录 SHA-256、UAC 对话框或
启动器显示的文件名都不能作为发布信任根。不要直接从下载目录、用户可写工作区或临时目录
提升运行程序，也不要为了安装导入未经组织批准的新根证书。

管理部署的退出码：`0` 安装且校验成功；`1` 未完成；`2` 参数无效。重复安装相同组件成功。
已有 `CacheManual.exe` 的旧安装不必卸载；先在原受控安装流程运行新版 `install-product`，再更新
启动器。单独复制新版启动器不会补齐缺失的受保护入口。

升级前保留上一批准发行包及应用版本。若同名 `CacheProvisionV1.exe` 与新版不同，安装器
拒绝覆盖。在维护窗口退出应用并确认管理员操作已结束，由管理员将旧入口移入普通用户
不可写的备份目录，从可信发行包重跑 `install-product`，成功后再切换应用。若升级失败，继续
使用旧启动器；若已切换则恢复旧启动器，并在需要时用上一批准发行包恢复配套入口。
首次从仅有 `CacheManual.exe` 的版本回退时，旧应用忽略新增入口，可由管理员移除该入口。
保留现有 `CacheManual.exe`、`CacheDeployV2.exe`、任务数据与计划任务；旧授权仍可使用和撤销。

## 普通账户使用

1. 安装版直接点击首页或设置的「立即清理」。单次操作结束后权限随进程结束，不需要 Python。
2. 若需要持久权限，点击「部署组件」并批准 Windows 请求。部署完成后，点击「持久授权」，
   核对管理员组件窗口中的目标普通账户 SID 后确认。
   有效授权下手动清理与符合条件的自动清理使用同一个按需任务；设置显示「撤销授权」。
   自动清理始终不会请求 UAC。

单独复制 `NebulaGate.exe` 到尚无受保护入口的机器时，清理按钮会报告缺少单次清理入口。
程序不会提升散装目录中的 EXE 或临时文件；相邻 `CacheManual.exe` 或 `CacheStage.exe`
不会被使用。有旧版受保护 `CacheDeployV2.exe` 的机器可继续用该入口执行单次清理。
