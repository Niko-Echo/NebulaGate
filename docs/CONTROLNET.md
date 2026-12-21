# ControlNet Union SDXL：单图轮廓引导

仅在用户明确要求跟随附件轮廓或构图时，对受管 WAI Illustrious SDXL v17 的 `generate_image` 单图调用启用。省略 `controlnet` 即关闭。无需安装自定义节点。

## 权重

[xinsir 官方模型卡](https://huggingface.co/xinsir/controlnet-union-sdxl-1.0/blob/801a4a3fa3d4c936f4feea95b98607bc6726f80c/README.md) 标注 Apache-2.0。使用 [标准版 safetensors](https://huggingface.co/xinsir/controlnet-union-sdxl-1.0/resolve/801a4a3fa3d4c936f4feea95b98607bc6726f80c/diffusion_pytorch_model.safetensors)，不需要 ProMax。

- 版本 `801a4a3fa3d4c936f4feea95b98607bc6726f80c`，大小 `2512030408` 字节。
- SHA256 `a9e13fd61f3193887791c8a0dd07a07202174dc47d5ddaea94ea1344f07c7467`。
- 在模型根目录下放置 `NativeLauncherPreview/models/controlnet/xinsir-union-sdxl-1.0-a9e13fd6.safetensors`。本机根目录为 `E:\Strata\Modles`。权重不随程序分发；每次启用前校验，不接受调用方指定文件。

## MCP 参数示例

先经鉴权附图，将示例 ID 替换为当前聊天有效的 32 位小写十六进制附件 ID（有效期 5 分钟）。路径、网址、已生成任务 ID 和过期附件不能代替附件。客户端须刷新工具定义。

人物：只跟随外轮廓，服装颜色由文本指定。

```json
{"mode":"single","prompt":"adult traveler, blue coat, standing, full body, forest trail","reference_id":"0123456789abcdef0123456789abcdef","controlnet":"canny"}
```

场景：固定种子，按参考图约束山脊与湖岸。

```json
{"mode":"single","prompt":"mountain lake, alpine mountains, sunset, sun, pine forest, reflections, landscape, scenery, no humans, anime background","width":1024,"height":704,"seed":371028,"reference_id":"0123456789abcdef0123456789abcdef","controlnet":"canny","controlnet_strength":0.85,"controlnet_end":0.85}
```

`controlnet_strength` 为 0.1–1，默认 0.65；`controlnet_end` 为 0.4–0.95，默认 0.8，从采样起点开始。两项只在 `controlnet:"canny"` 时有效。仅需轮廓则省略 `reference_scope`；明确要求额外提取特征时才传 `subject`、`style` 或 `both`。不与 `reference_guidance:true`、三视图或局部重绘组合。Canny 提取可见边缘，不保证姿态、身份或色彩一致。

输入仅使用解码、白底合成并重编码后的 PNG/JPEG 像素，在隔离输入目录暂存。`LoadImage → ImageScale` 居中裁剪到目标比例，`Canny` 阈值 0.25/0.55；`ControlNetLoader → SetUnionControlNetType` 固定 `canny/lineart/anime_lineart/mlsd`，`ControlNetApplyAdvanced` 接入已有正负条件（含分区），再交给采样器。尽量提供与目标同宽高比的参考图。

## 结果与限制

成功时核对所选图片的“已启用 ControlNet Union SDXL · Canny”及强度和区间。权重、节点、工作流、暂存或资源条件不满足时会报告原因；引导要求提交前可用显存至少 10240 MiB，共存模式可能只够普通出图。无效参数、失效附件、普通出图资源不足或实际执行错误可直接失败；不要把失败或无法确认当成启用，也不要自行循环重试。

RTX 5070 Ti 16 GB 隔离回环实测：以上场景，25 步，A 删除附件和控制参数，B 使用原创几何山湖图。生产模板、队列及 `runPrompt` 执行成功，B 日志确认加载 ControlNet。就绪后 A/B 耗时 10.53/13.10 秒，100 ms 采样的整卡占用峰值约 10564/13138 MiB。B 更贴近左侧主峰、右侧山谷和湖岸高度，太阳位置仍有偏差。单例结果不代表所有构图。测试夹具在内存输入层注入净化后的附件，未通过已安装客户端发起新 MCP 调用。
