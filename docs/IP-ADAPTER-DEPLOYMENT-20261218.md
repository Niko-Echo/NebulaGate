# NebulaGate 本机 IP-Adapter Plus SDXL 部署复核 · 2026-12-18

状态：文件已部署，真实 CPU 隔离验证通过；未持久化授权，未重启在线程序，未验证推理。根目录为 `E:\Strata\Modles\NativeLauncherPreview`。审计副本在 `trusted\review-a0f451a5113c`，不在 ComfyUI 的 custom_nodes 目录中。

## 来源与校验

- 官方插件 [cubiq/ComfyUI_IPAdapter_plus](https://github.com/cubiq/ComfyUI_IPAdapter_plus/tree/a0f451a5113cf9becb0847b92884cb10cbdec0ef)，提交 `a0f451a5113cf9becb0847b92884cb10cbdec0ef`，Git 树 `525f6f9c9a9804f178c13a81dd6e45dd3f7ceae3`，GPL-3.0。GitHub API 获取提交及树，重算 Git tree，以固定提交从 raw.githubusercontent.com 顺序获取源码，逐项复算 Git blob 与大小。原文、许可证、SHA256 和裁剪脚本见审计副本。未安装仓库或运行上游安装程序。
- 官方模型 [h94/IP-Adapter](https://huggingface.co/h94/IP-Adapter/tree/018e402774aeeddd60609b4ecdb7e298259dc729)，修订 `018e402774aeeddd60609b4ecdb7e298259dc729`。Python 默认 HTTPS 证书和主机名验证，顺序 Range 下载，下载与部署后两次核对 HF LFS 字节数和 SHA256。系统 curl 的 Schannel 吊销查询曾报 `0x80092013`；未使用忽略证书或禁用吊销检查的参数。未读取凭据，未下载 pickle。
- [SDXL Plus ViT-H](https://huggingface.co/h94/IP-Adapter/resolve/018e402774aeeddd60609b4ecdb7e298259dc729/sdxl_models/ip-adapter-plus_sdxl_vit-h.safetensors) → `models\ipadapter\ip-adapter-plus_sdxl_vit-h.safetensors`，847517512 字节，SHA256 `3f5062b8400c94b7159665b21ba5c62acdcd7682262743d7f2aefedef00e6581`。
- [ViT-H 图像编码器](https://huggingface.co/h94/IP-Adapter/resolve/018e402774aeeddd60609b4ecdb7e298259dc729/models/image_encoder/model.safetensors) → `models\clip_vision\CLIP-ViT-H-14-laion2B-s32B-b79K.safetensors`，2528373448 字节，SHA256 `6ca9667da1ca9e0b0f75e46bb030f7e011f44f86cbfb8d5a36590fcd7507b030`。上游 README 指向 `models/image_encoder`，不是 `sdxl_models/image_encoder` 的 bigG。只用 safetensors 读头：521 项、patch `[1280,3,14,14]`、投影 `[1024,1280]`；适配器 191 项，输入投影 `[1280,1280]`，输出 `[2048,1280]`。
- **本地最小化派生包** `trusted\ComfyUI_IPAdapter_plus.zip`，13937 字节，SHA256 `6931a960a454deebaa8c8e14475be615627b6ef41989195da6ad4c14f2070231`。这是本地 ZIP 的授权摘要，不是上游归档哈希。已逐项复核 ZIP 内五个文件与 `ip-reviewed.json` 一致。

## 导入链、执行面与限制

`__init__.py` 导入 `IPAdapterPlus.py`，后者导入 `image_proj_models.py`（torch、einops 投影）、`CrossAttentionPatch.py`（Comfy 优化注意力与张量尺寸工具）和 `utils.py`（CLIP 预处理、编码及权重映射）。注册 `folder_paths.models_dir/ipadapter`；`IPAdapterAdvanced` 克隆模型，使用视觉倒数第二层特征与投影，挂接交叉注意力替换。该分支在真实推理时会占显存，CPU 验证未执行它。

原仓库有 `IPAdapterLoadEmbeds` 的 `torch.load`、`IPAdapterSaveEmbeds` 的 `torch.save`、InsightFace 自动取模型可能性及通用 LoRA 加载。这些都不属于本工作流。派生包只修改 `IPAdapterPlus.py` 与 `utils.py`：删除上述节点、无关加载器和 FaceID 执行分支，显式拒绝 FaceID，限制适配器文件名和 `.safetensors`，仅导出 `IPAdapterModelLoader`、`IPAdapterAdvanced`；三个其他模块保留上游原文。审查包括源码导入、顶层注册、文件访问、动态执行、网络与进程调用检查及 AST 静态检查。未发现保留路径的外联、安装、pickle 或外部命令调用。Python 插件仍是本地可执行代码；离线开关不是操作系统沙箱。模型哈希为部署时核验，启动器不会每次重算两份模型哈希。

## 隔离验证

- 便携 Python 3.13.14，ComfyUI 0.48.0，torch 2.14.1+cu130，torchvision 0.29.1+cu130，einops 0.8.2，safetensors 0.8.0。没有新增依赖。用临时 Go overlay 调用现有 `stageAdapter` 与 `applyFrontAdapter`，未修改生产代码。保留原三项清理 pin、路径配置哈希和节点包校验。`NEBULAGATE_TRUSTED_IPADAPTER_SHA256` 只传给验证用 Go 子进程树，Python 子进程使用最小环境。
- `--cpu --offline --disable-all-custom-nodes --whitelist-custom-nodes ComfyUI_IPAdapter_plus`，随机隔离基目录，固定模型目录，禁用资源扫描、GPU 和队列工作线程。仅允许临时回环 HTTP GET `/object_info/*`；工作流走子进程标准输入直接调用 `execution.validate_prompt`，无 `/prompt`、无推理。测试夹具只用空白像素 PNG，非用户图。首次 PID 20500 被测试审计钩子阻止 Windows asyncio 内部 socketpair，退出 1；只为标准库回环 socketpair 细化验证钩子，生产边界不变。
- 复验 PID 33412，`127.0.0.1:65312`，Go 按 PID 核对连接归属。`IPAdapterAdvanced`、`IPAdapterModelLoader`、`CLIPVisionLoader`、`LoadImage` 均就绪，枚举含准确权重名，反查两模型路径与 `input/<随机ID>.png` 一致。侧面 0.55、背面 0.42，`linear / concat / V only / 0.0–0.75`，节点 11 输出连接 KSampler；两张图的图结构验证均返回输出节点 7，未初始化 CUDA。Go `TestLocalIPCPUOnly` 通过。PID 33412 正常退出 0；两个子进程句柄均已确认终止，端口无监听，临时 `ng-ip-*` 目录均已清理。

## 待验收

由用户验收后，再给启动器设置上述 ZIP 的小写 SHA256 环境变量并重启。使用 `mode:"three_view", front_guidance:true`，原有 WAI 引导要求可用显存至少 10 GiB。当前不启动采样。实际权重载入、注意力执行、峰值显存、耗时及跨视角画质仍待具备条件时同 seed 对照验证。
