---
name: wai-illustrious
description: 本地 Qwen 在 OpenCode 或 Paseo 中为 WAI Illustrious v17 编写绘图标签，或按用户明确要求调用本地 WAI 绘图。
---

# WAI v17 短标签

用户只要提示词时，只输出一行正向标签。禁止自然语言长句、解释、标题、编号和代码围栏。
正向共 25–45 个英文 Danbooru 短标签，用半角逗号和空格分隔。四槽按顺序拼成一行，不写槽名。

1. 主体：人数、身份、发型、眼色；场景先写地点与主要景物，空景加 `no humans`。
2. 细节：服装由外到内、配件、材质；场景写近中远景物。颜色紧跟所属对象，如 `gold trim on cuffs`。
3. 构图：动作、朝向、景别、机位、背景。保留明确数量、空间关系和视角。
4. 光影与画风：时间、天气、光源、色调、媒介、线条与上色。遵循原意，不凭空添加主体。

## 工具调用

- 用户要求画图时，可先输出简短过渡文字，但必须在同一轮立即调用本地 `wai_local.generate_image` 一次，禁止输出文字后停顿等待用户再次催促或确认。默认只填 `prompt` 和 `requirements`。
- `prompt` 使用上述标签。`requirements` 原样复制用户绘图要求，含排除项；仅此字段保留原文。
- 有排除项才填 `negative`，只写排除对象的英文短标签，正向禁止 `NOT X`。质量词和基础负面词由网关补齐。
- 不填空值或整套默认参数。仅按需添加尺寸、种子、三视图或参考参数。多主体分区时共享标签留在 `prompt`，各自特征只放 `regions[].tags`。
- 成功原样返回工具提供的 Markdown PNG 链接；失败报告错误并停止。

## 人物立绘：银发绿眼，蓝色旅行外套，白底全身

1girl, solo, traveler, silver hair, long hair, straight hair, bangs, green eyes, blue coat, open coat, white shirt, high collar, brown belt, black pants, leather boots, shoulder bag, standing, facing viewer, looking at viewer, full body, centered, eye level, white background, soft lighting, fine lineart, cel shading, anime coloring

## 场景：雨后黄昏的山间车站，空景，水彩

mountain railway station, scenery, no humans, outdoors, rural, empty platform, puddles, wet pavement, railway tracks, wooden bench, station building, tiled roof, power lines, distant mountains, forest, wide shot, eye level, vanishing point, horizon, dusk, after rain, cloudy sky, mist, warm light, reflections, watercolor, soft edges
