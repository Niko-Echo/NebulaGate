# Paseo / Qwen：NebulaGate 的 WAI 绘图工具

在 Paseo 使用的 MCP 客户端中，把工具服务器命名为 `launcher_image`，采用
stdio，命令是 `python`（Windows）或 `python3`（Mac），参数是
`runtime-src/launcher_image.py` 在**实际运行工具的主机**上的绝对路径。旧工具名
`generate_image` 和 `analyze_reference` 由网关原样提供。

工具进程的环境：

- `NATIVE_IMAGE_MCP_URL`：默认 `http://127.0.0.1:47834/mcp`。Mac 可使用已获授权的
  回环转发（把上述端口映射到 Windows 网关），或已有的 HTTPS `/mcp` 入口。
  NebulaGate 内置的 Tailscale 对话分享只开放已有的对话路由，不能当作 `/mcp` 入口。
- `NATIVE_IMAGE_MCP_KEY` 或 `NATIVE_IMAGE_MCP_KEY_FILE`：由客户端运行环境提供原有
  NebulaGate **网关** bearer 密钥；后一项是文件路径。不要写进提示词或共享配置。
- 网关绘图总预算和适配器的长调用超时均为 660 秒。若客户端另设单次 MCP 工具等待
  上限，也需允许至少 660 秒（可留传输余量）。网络或客户端更早断开时无法交付结果；
  工具不因超时重发请求。`/v1/images` 和 `--image-tool` 保持原接口。

## 可粘贴到 Paseo work 的指令

```text
用户明确要求出图时，调用已配置的 launcher_image / generate_image；不要改用其他绘图工具。先把原要求编成短的英文逗号标签，优先保留人数、身份、发色、眼睛、服装、道具，以及全部指定视角。
立绘按主体 → 外观和服装 → 姿势/全身 → 背景；三视图用 mode:"three_view"，省略尺寸和默认引导开关，requirements 照抄中文原话。除非用户明确要求开启或关闭审图，否则省略 review，沿用偏好。场景按主体和动作 → 空间关系 → 环境 → 镜头和光线。当单图含 2 名及以上角色、明确方位（左/中/右、前景/背景、四角）或易串色的对比色服装/物体时，主动传 regions（1–3 个不重复区域）：把共享环境、光线、镜头、总人数（如 2girls）与全局画风留在 prompt/scene/style_tags，把各区域角色/物体的专属外貌、颜色、服装和动作放进对应 regions[].tags，防止串色与方位漂移。当本轮对话附有参考图 ID 且用户要求按参考图画日常单图时，传 reference_id 与 reference_scope（style/subject/both）；默认仅走视觉标签补充，只有当用户明确要求更高参考还原度（如“按这张图的画风/人设来画”）时才额外显式传 reference_guidance:true，并把用户的改色/换装/改画风要求明写在 prompt 中优先覆盖，切勿传文件路径或 URL。
只在 negative 写不想要的视觉特征：例如 white hair；不要在 prompt 写 NOT white hair。三视图不要把 multiple characters 或 multiple views 放进负词，也不要省略视角。
用户要求自动审图时传 review:true 和 requirements（保留原话中的全部视觉要求和排除项）。只调用一次；工具自行限制重画。把返回的最佳 PNG 交给用户，并按实际状态报告审图：无视觉、无法判断、失败、仍有不符、或模型判断符合。看到图片内容块不等于模型具备视觉；不要把未审图写成验收通过。
```

可把这段文字直接贴到工作会话，或用 `paseo send <现有工作会话ID> '<上述指令>'`。

## 标签示例和审图行为

- **立绘**：`1girl, black hair, green eyes, red coat, standing, full body, simple background`。
- **三视图**：在 Paseo 说“画一张黑发红外套角色的白底全身三视图，柔和细线低饱和，检查侧身和脚部”。Qwen 只调用一次 `generate_image`，用 `mode:"three_view"`、`prompt:"1girl, black hair, red coat"`、`style:"soft_muted"`、`review:true`，原话放入 `requirements`。
- **场景**：`1girl, red coat, standing beside the lake, cabin in background, wide shot, dusk, rim lighting`。

### 三视图模式与验收

用户只需说“画黑长发、黑夹克红滚边、白衬衫的全身三视图，细线柔和，不要毛衣”。Qwen 一次调用示例：

```json
{
  "requirements": "画黑长发、黑夹克红滚边、白衬衫的全身三视图，细线柔和，不要毛衣",
  "mode": "three_view",
  "prompt": "solo, black hair",
  "subject": "long hair",
  "outfit": "black jacket, red trim on jacket, white shirt",
  "style_tags": "fine lineart, soft shading",
  "negative": "sweater"
}
```

`prompt` 仍必填，优先放明确修改。`subject`、`outfit`、`style_tags`、`composition` 是可选英文逗号短标签，各 ≤320 字符，合并去重后 ≤56 项、≤1280 字符，超限报错。旧式只传 `prompt` 仍按原上限。相同完整正词优先于负词；对可识别的发色、发长、瞳色、衣物主色、兜帽和画风，`prompt` 优先于补充字段。规则不能识别所有同义词，别把旧设定和新设定一起传。原话用于识别模式和视觉比对，改色、动作和排除项仍须译成标签。

默认直立、平视，抑制前倾、歪身。指定动作或镜头时写入 `composition`，例如 `sitting, leaning forward, from above`，识别后让出相应默认约束。白衬衫未搭配针织层时抑制额外毛衣、背心；深发与红饰件分开约束。用 seed 23 复测时重点看侧面耳肩胯是否对齐、白衬衫是否被红毛衣遮盖、红边是否串到发尾。提示词和模拟测试不代表实图已通过。

未指定 `mode` 时，明确的 `requirements`（三视图、正侧背、front/side/back 等）可自动选中。识别为关键词规则；只做一张普通图或描述反例时指定 `mode:"single"`。仅支持 WAI。尺寸指单列竖图，默认 768×1280；单列上限 1 Mi 像素。沿用普通队列、显存让路和鉴权。三次串行采样共用首列实际 seed 和设置，Go 将像素按正、左向侧、背顺序铺到白色画布，只回传一个合成 PNG 和状态。各列和合成结果都有本地任务记录。`launcher_image.py` 透传工具定义，保持 16 MiB 响应限制和 660 秒总超时；内部预留约 20 秒合成和传输。

三视图收到合法横版整图尺寸（宽 ≥1024、高 ≥512、宽大于高，如 1536×832 或 1344×768）时，在面积检查前换成默认单列尺寸并报告。单边仍须 64–1536、8 的倍数。普通单图不纠正。标签分开写头发底色、长度、外套主色、兜帽状态和装饰，如 `dark grey hair, waist-length straight hair, charcoal hooded jacket, hood down, silver zipper pulls, thin red cords attached to jacket hem, chain on belt`。避免单写 `chains` 等游离物件。兜帽未指定时连帽衣默认放下；光环非明确要求时抑制。风格按用户原话选取。

启用审图后，逐列按原话、本列视角及可见标签检查，再跨列检查站姿、发色发长、衣物层次与装饰、兜帽、头脚高度、白底和朝向。不要求单列展示另外两面。重画可加强最多三个已有正词，拒绝模型新增词。全单最多一次补画，出图失败也占预算。跨列不符需能定位一列，复审通过或评分提高才替换；已用作视觉条件的正面不能单独换掉。没有视觉、判断不明或未定位则如实报告。合成不抠图、不裁切、不拉伸、不替换不透明背景。三列身份、头脚对齐和纯白背景仍需人工验收。

#### Windows / Mac 返回状态

服务端保留首段 `Job <id>.` 文本和一个 PNG，另在 `result.structuredContent` 返回 `job` 和 `status`（引导结果、审图、重画和不确定点）。仓库的 `runtime-src/launcher_image.py` 直接透传。**旧版落盘桥接会把整个 content 替换成一条 Markdown 指令**，保留 structuredContent，但只读正文的客户端看不到状态。不能从图片链接推断引导或审图成功。

需让旧版正文也显示状态时，在 Windows 和 Mac 各自的落盘脚本源码中合并 [launcher_image-status.patch](../runtime-src/launcher_image-status.patch)，不要套到仓库透传脚本。补丁只为匹配当前任务的报告追加说明，保留单独一行的原 PNG 链接；无报告时沿用旧输出。模拟验证：用环境变量 `WAI_TEST_FILE_BRIDGES` 指定可信脚本路径（Windows 用分号分隔），运行 `python -B -m unittest discover -s tests -p test_launcher_image_mcp.py -v`。测试在内存应用补丁、模拟 HTTP、写临时 PNG，未验证真实 Paseo 渲染。

#### 三视图质量与正面图引导（本机已部署授权）

三视图的 `style:"soft_muted"` 把细线、柔和明暗和低饱和放在三列提示前部，同时前置对应的粗轮廓、硬边赛璐珞及过饱和负词。已有权重、显式风格或排除项优先；例如负词 `thick outlines` 不会阻止补 `fine lineart`，正词 `bold lines` 则不会被反向压制。普通单图仍用原来的风格补全规则。

尽量把具体长度写成 `waist-length straight hair`，比只写 `long hair` 更明确。明确发尾位置时会补相应的长度限制，明确要求拖地发时不补。衣服主色和局部装饰分开写，例如 `black hooded jacket, silver zipper pulls, white shirt, black pleated skirt, dark grey thighhighs, black boots`。引导与审图都不能保证颜色完全一致；检查时对比各列线宽、明暗过渡、发尾对应的身体位置及衣身与饰件各自的颜色。

`three_view` 省略 `front_guidance` 时自动尝试已授权引导，显式 `false` 走文本，`single` 不自动引导。引导的唯一来源是**同一次工具调用已成功生成并重编码的正面图**。不得传路径、URL、节点名、代码或模型名。

三视图传入 `reference_id`（32 位小写十六进制）时，5 分钟内的附件从内存取出，仅经已就绪、空闲的本机视觉后端识别一次，最多 25 秒，计入总预算。仅允许有限的英文发色、发长、瞳色、已有衣物颜色与画风候选；不传外部像素给渲染器。忙碌、游戏让路或识别失败时沿用文字，不等待递归锁。普通 PNG 任务 ID 仍只探测，过期或无效 ID 报错。附件识别与生成后审图分别控制。

四个可选数字参数只在启用引导时有效（含自动启用）。只覆盖传入的项，越界或类型错误会拒绝调用并指出字段。成功引导时每列状态回显有效权重和区间；降级时以返回的原因判断，不能用请求参数证明引导生效。

- `front_side_weight`、`front_back_weight`：分别控制侧、背列，范围 0.10–0.80，默认 0.55、0.42。
- `front_start`、`front_end`：两列共用的采样比例，前者 0–0.50，后者 0.40–1，默认 0、0.75，区间跨度至少 0.20。

CLIP Vision 的中心裁方会裁掉 768×1280 正面图上下各约 256 像素。现在只对引导副本左右补白到 1280×1280，在内存中准备一次，供侧、背和对应重画复用；不改变交付 PNG 的尺寸或人物比例。三列共享配置和 seed。每列仍走独立调度与清缓存检查。现有弹性共存模式在资源允许时可保留文字模型；独占模式仍可能每列卸载、恢复一次。跨列持有模型会延长占用并影响游戏、手动操作、取消恢复与审图，当前没有跨任务保留进程。

本机已核实 `ComfyUI/comfy/cli_args.py`、`main.py` 和 `nodes.py` 同时支持 `--disable-all-custom-nodes` 与 `--whitelist-custom-nodes`，预启动与节点导入均过滤。见[来源、摘要与隔离 CPU 验证报告](IP-ADAPTER-DEPLOYMENT-20261218.md)。便携版 `--base-directory` 在 `E:\Strata\Modles\NativeLauncherPreview`，以下为部署相对位置：

- `models\ipadapter\ip-adapter-plus_sdxl_vit-h.safetensors`：IP-Adapter Plus SDXL ViT-H。
- `models\clip_vision\CLIP-ViT-H-14-laion2B-s32B-b79K.safetensors`：匹配的 CLIP Vision ViT-H/14。
- `trusted\ComfyUI_IPAdapter_plus.zip`：经本机管理员审查的兼容节点代码包，需提供 `IPAdapterModelLoader` 和 `IPAdapterAdvanced`，依赖须预先具备。ZIP 根目录直接放 `__init__.py` 及所需 `.py` 模块，不接受仓库目录、子目录、符号链接、二进制或额外文件。压缩包 ≤8 MiB、解压 ≤16 MiB、≤128 项。仅对经过审查的固定版本，将其 ZIP 的小写 SHA256 作为启动器进程环境变量 `NEBULAGATE_TRUSTED_IPADAPTER_SHA256`；缺省拒绝加载。哈希是本机授权，不是从 MCP 自动取得。节点运行 Python 代码，离线参数不是网络沙箱，受信包须不含联网或外传行为。

受管 WAI 进程还校验当前仅添加 WAI 检查点的 `extra_model_paths.yaml` 原始字节哈希，变更后须重新审查。引导时只在随机 `ng-ip-*` 基目录展开受信代码，仅白名单 `ComfyUI_IPAdapter_plus`，用 `--models-directory` 指向上述模型目录。受管连接确认节点、准确权重名及可用显存 ≥10 GiB 后，临时 `input` 内放随机命名的正面引导 PNG，`LoadImage`、两项加载器 → `IPAdapterAdvanced` → `KSampler.model`。进程退出后删除整个临时目录，常规任务记录照旧。缺能力时说明原因并降级文本；执行失败在剩余预算内最多一次无引导重试。启动器被强制终止时清理可能无法执行。ControlNet 未接入。

**建议对照参数（仅离线校验过参数传递，未验证画质）**：先保留旧权重和区间，观察补白与提示词改动。再固定 `seed:23`、同一模型与提示、`review:false`，只把区间改成 `front_start:0.10, front_end:0.85`，减少早期姿态干扰并延长后期参考。如果出现回头或侧脸变正，再试 `front_side_weight:0.50, front_back_weight:0.40`。每次核对两列的实际引导状态。最后再开审图检查是否只补一列。

**同 seed 人工验收（待授权后执行）**：固定 WAI checkpoint、采样器、步数、CFG 和预设，用 [案例 B](WAI-STYLE-GUIDE.md) 的 seed 23。先关闭引导，再只改 `front_guidance:true`，记录两列是否实际接入、审图状态、补画列、峰值显存和总用时。检查仅一张 2304×1280 内联 PNG，侧面肩胯鞋尖同向且只露一眼，背面无脸，头脚齐全；逐列对比黑灰长发、炭黑外套、兜帽状态、红绳位置和白底，排除银色漂移、光环和悬链。缺依赖时应看到回退，不能算引导验收通过。模拟测试仅验证流程。

### 普通单图

服务端仅在 `wai-v17` 的 MCP / 对话绘图作业上做保守纠正。它识别已知的三视图短语，
去掉会压掉这种构图的 `multiple characters` / `multiple views` 负词，并解决完整标签
的正负重复；明确的独立 `NOT white hair` 移到负词，若同一个标签也明确要求为正词，
则以本次调用明写的正词为准；预设中的同名正词可以被本次负词覆盖。复杂语法和没有把握的同义词不做全局替换；外部自定义工作流和旧 HTTP
作业不做这些修正。

审图默认随已有 WAI 高级设置；单次调用可用 `review:true` / `review:false` 覆盖。
提供 `requirements` 时两轮都按同一份原始要求评估；缺省时只按工具收到的标签检查，
并在结果中明示。只有提供原始要求时才允许纠错重画。审图只调用已运行且空闲、声明了图像输入能力的本机 Miaomiao 视觉
后端。WD 标签、文本回复和图片可下载状态均不构成视觉验收。

明确不符且有可安全加强的已有标签时，最多重画一次：保持角色、视角和生成设置，最多
给三个已有标签加权。第二张经视觉模型判断更符合才替换首图；否则工具仍回传首图。
首次和第二次审图各至多 25 秒，额外绘图至多 150 秒，全部受 660 秒总预算约束。
审图是模型判断；涉及精确姿态或跨视角一致性时仍可能误判。

### 三视图的正面参考方式
启用正面引导时，省略 front_profile 或设为 "linear" 使用常规引导。实验选项 "style" 使用 IPAdapterAdvanced 的 style transfer，让侧面和背面参考本次正面的画风，人物与服装的一致性仍需核对。单图或 front_guidance 为 false 时请省略此字段。请以返回状态确认引导是否实际启用。

### Paseo / Mac / iOS 日常单图

在已有 Paseo 工作会话发一句话即可。iOS 负责发送文字和附件、查看返回图；工具运行在这条会话连接的 Windows 或 Mac 主机上。Mac 用上面的 `python3` 和已授权 MCP 通道，不把手机相册路径、Mac 路径、分享链接或密钥写入提示词。传图后需要工具收到本轮附件 ID；若只显示文件名或没有 ID，重新附图，不能声称已参考。旧版落盘桥接只显示图片时，见上文 Windows / Mac 返回状态。

人物例：“按附件的人物外观做单图，明确启用本地参考图像素引导，把头发改成黑色，穿白外套，站在河边。请审图。”使用本轮 `reference_id`、`reference_scope:"subject"`、`reference_guidance:true`，在 `prompt` 明写 `black hair, white coat, standing by river`，中文原话放 `requirements`。若只借画风则选 `style`；只要文字参考时省略像素开关。

场景例：“画横版雨夜空车站，右边只有一台红色售货机，远山轮廓清晰。请审图。”调用一次：

```json
{
  "requirements":"画横版雨夜空车站，右边只有一台红色售货机，远山轮廓清晰。请审图。",
  "prompt":"empty railway station, no humans, wide establishing shot, rainy night",
  "scene":"wet platform, open sightline, distant mountain silhouettes",
  "regions":[{"area":"right","tags":"one red vending machine"}],
  "width":1216,"height":832,"review":true
}
```

未指定数量时不要补 `one`。审图沿用原设置，示例因明确要求检查才传 `review:true`。初审判断通过后，按原话识别常见中英文数词、颜色和远近景，另做整图核对：逐项数可见实例、确认颜色属于哪个人或物、指出远景的实际轮廓。明确左右方位时还可裁半图检查。缺证据、超时或冲突应报告未确认；独立检查发现明确不符可加强原有标签，只有复审通过才替换被独立检查否决的首图。复杂数量表达和遮挡仍可能误判。区域条件和引导不保证精确计数。

### 日常绘图与参考图（含显式参考像素引导）
普通插画优先使用 `single`（未传 `mode` 但传了 `reference_scope` 时自动按 `single` 处理）。按用户的画面主体、动作、场景关系、构图、光线和媒介写短标签，原话放入 `requirements`。风景、静物、建筑不要擅加人物或白底。保留用户明确的颜色、位置与画幅。

若本轮对话收到内存附件 ID（5 分钟有效），可在单图调用时同时传入 `reference_id` 与 `reference_scope`（`style` 只取画风，`subject` 只取外观，`both` 兼顾两者）：

- **默认轻量标签模式（省略 `reference_guidance` 或 `false`）**：附件仅通过本机空闲视觉模型提取受控短标签补充缺失项，不向绘图后端传递参考图像素，与既有调用完全兼容。
- **显式参考像素引导（`reference_guidance: true`）**：仅在用户明确选择参考像素引导且模式为单图时启用，复用本机管理员已授权的 `NEBULAGATE_TRUSTED_IPADAPTER_SHA256`、`ip-adapter-plus_sdxl_vit-h.safetensors` 与 `CLIP-ViT-H-14-laion2B-s32B-b79K.safetensors`，并按 `reference_scope` 区分注入曲线：
  - `style`：`weight_type: "style transfer"`（默认权重 `0.55`，区间 `0–0.80`），仅迁移线条、明暗与色调，兼容单主体及多区域 `regions`。
  - `subject`：`weight_type: "ease out"`（默认权重 `0.52`，区间 `0–0.72`），引导人物外观特征并在采样后期让出细节自由度；若单图含 `2` 个及以上 `regions`，为防止单人特征跨区克隆，自动明确降级为文本。
  - `both`：单主体或单区域使用 `weight_type: "linear"`（默认权重 `0.54`，区间 `0.05–0.75`）；多区域（`regions ≥ 2`）自动收敛为 `style transfer` 仅共享画风并明示说明。
- **优先用户改动**：将改色、换装、发型或画风修改写入 `prompt` 或对应区域标签。对识别出的冲突不补同类参考标签；按范围降低相应参考权重并提前结束引导。画风和人物引导都是全图条件，不能保证完全隔离。多区域 `both` 实际按 `style` 报告。一次审图重画沿用参考副本、区域、模型和 seed；引导执行失败后的文本回退也占这一次预算。以最终交付图的引导记录为准。
- **安全边界、区域兼容与降级**：严禁传入文件路径或 URL，不将参考图像素或 `reference_id` 持久化写入任务 JSON 或图库；内存附件（PNG/JPEG）在重编码剥离元数据并正方补白后，仅暂存于单次受管 ComfyUI 隔离目录 `ng-ip-*/input/<随机ID>.png`，进程退出或启动失败即刻整目录清理。引导节点按冲突检测分配 ID（挂载 `KSampler.model`），与 `regions` 区域节点（挂载 `KSampler.positive`）互不冲突。未授权、缺权重、显存不足 10 GiB、WebP 未解码或执行异常时明确报告降级原因并在预算内自动回退文本生成。ID 过期请重新附图；未收到 ID 不要猜造。

### 日常多主体与方位区域控制（regions）
当普通单图（`mode:"single"` 或默认单图）涉及**双人/三人同框、明确的左右/前后/角落方位、或极易互相污染的对比色配置**（如“左边女孩金发红裙，右边女孩蓝发白裙”）时，Qwen 应主动传入可选的 `regions` 数组（`1–3` 个不重复语义区域；未传时工作流与默认行为完全不变，`three_view` 不可使用 `regions`）：

```json
{
  "requirements": "夕阳海边，左边女孩金发穿红裙，右边女孩蓝发穿白连衣裙，水彩柔和光影",
  "prompt": "2girls, sunset beach, ocean horizon",
  "scene": "warm dusk lighting, gentle waves",
  "style_tags": "watercolor, soft shading",
  "width": 1216,
  "height": 832,
  "regions": [
    {"area": "left", "tags": "1girl, blonde hair, red dress, smiling"},
    {"area": "right", "tags": "1girl, blue hair, white sundress, looking at viewer"}
  ]
}
```

- **语义区域（`area`）**：支持 `left`、`center`、`right`、`top`、`bottom`、`top_left`、`top_right`、`bottom_left`、`bottom_right`、`foreground`、`background`；单次调用最多 3 个区域且 `area` 不可重复。`left + center + right` 同时出现时自动按三列比例切分并留柔和过渡带。
- **短标签与全局/局部隔离（`tags`）**：每区 `tags` 必填（英文逗号短标签，≤320 字符、≤24 项，禁止在局部写 `NOT ` 排除词，排除项统一放顶层 `negative`）。服务端自动将局部专属的人物/服装/颜色标签从全局 `prompt` 中隔离剥离（保留全局人数、场景、镜头和共享画风），并确保顶层 `negative` 不会误删任一区域明确请求的正词。
- **ComfyUI 原生节点接入**：已核对本机 ComfyUI `nodes.py`，局部区域仅在存在 `regions` 时按序生成 `CLIPTextEncode` → `ConditioningSetAreaPercentage`（默认 `strength: 0.8`，可选范围 `0.3–1.2`，零额外大模型显存开销）→ `ConditioningCombine` 汇入采样器正向条件；无 `regions` 时保持原 7 节点图不变。
- **审图与重画兼容**：开启审图时会将 `regional_tags` 一并纳入比对；触发单次纠错重画时，最多加强 3 个调用方原有正词（局部标签仅在所属区域内就地加权，不会跨区泄漏）。
### 单图局部重绘（受管 WAI）

仅在明确要求局部修改时使用，例如 `{"mode":"single","edit_id":"<当前附件的32位ID>","inpaint_region":"top_left","prompt":"blue ceramic vase","denoise":0.45}`。附件五分钟内有效，不接受路径、URL、图库任务 ID 或缩放；不与参考引导叠加。支持不透明 8 位 PNG/JPEG，每边 64–1536 且为 8 的倍数，总像素不超过 1048576。只并行处理一个编辑请求。

区域为 left、center、right、top、bottom 或四角 top_left、top_right、bottom_left、bottom_right，沿用区域提示几何范围（左右各约 54%，中心约 56%），不是物体分割。向内羽化最多 32 px，选区外保留解码后的原像素。denoise 0.25–0.70。临时输入与原始生成结果在隔离目录，正常退出时清理；图库保存合成图，包含未修改的原图部分。缺附件或条件不满足则报错，不改成整图重抽。审图沿用原偏好，最多重画一次。未部署受信 SDXL ControlNet 权重，不提供 ControlNet 参数。

