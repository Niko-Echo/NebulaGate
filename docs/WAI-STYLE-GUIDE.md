# WAI v17 绘图风格控制、识图转译与验收规范

本文档面向 NebulaGate 的 `Paseo → Qwen → WAI v17` 绘图链路，汇总模型先验特性、通用识图转短标签指令、标签绑定规则、典型失真修订案例、多题型验收基准、同 Seed A/B 评分量表以及画风隔离规范。

---

## 1. 链路分工与 WAI v17 模型先验

在 `Paseo → Qwen → WAI v17` 链路中，前端工作会话负责把用户自然语言或参考图观察结果收敛为短英文/Danbooru 逗号标签，并通过 `launcher_image`（`generate_image` / `analyze_reference`）提交给本地网关；网关仅做语法级安全对账、可选风格轴补全与最多一次局部加权重画，不替调用方改写主体或捏造细节。

**WAI v17（Illustrious-SDXL 系）默认先验与常见陷阱：**

1. **高对比赛璐珞倾向**：未指明线条与明暗风格时，模型默认偏向粗黑轮廓线（`thick outlines`）、硬边二分阴影（`cel shading`）、高饱和色块与纯黑死暗部。
2. **颜色跨部位泄漏**：SDXL 的 CLIP 注意力容易把未绑定宿主的色彩词广播到邻近高显著区域（例如左眼的冷蓝色泄漏为蓝发高光与蓝色内层发尾）。
3. **高显著度符号泛化**：`cross`、`logo`、`ribbon`、`straps` 等装饰词若脱离具体衣物部位与颜色单独出现，会被模型随机复制到领带、袖章、胸口等多个常见锚点。
4. **反光误读与发光过载**：深黑/炭灰发丝的冷色环境反光若被写成 `blue hair` 或 `blue highlights`，会被渲染为高饱和宝蓝染发；异瞳或亮色虹膜若混入 `glowing` 或高对比词汇，极易退化为无瞳孔结构的荧光色块。

---

## 2. 可直接粘贴到 Paseo work 的通用指令

将以下指令直接粘贴至 Paseo 工作会话（或通过 `paseo send <工作会话ID> '<指令>'` 下发），可同时覆盖**参考图看图转绘/局部改图**与**纯文本出图（立绘/三视图/场景）**：

```text
用户明确要求出图时，只调用已配置的 launcher_image / generate_image，不要改用其他绘图工具。需要参考图分析时，仅对网关提供的 32 位十六进制引用 ID 或已完成任务 ID 调用 analyze_reference（mode:"review" 做视觉结构分析并把用户原话传入 prompt；mode:"tags" 仅作 CPU WD 候选词参考，不能当作颜色、位置或画风的证据），绝不传入文件路径或 URL。若当前模型无视觉像素输入且无法完成视觉核验，必须如实说明限制，绝不凭文件名或猜测编造画面细节。

把视觉观察或用户需求转译为短英文/Danbooru 逗号标签前，必须先按三层解耦：
1. 主体（人数、身份、发色与发长、左右眼虹膜颜色、服装内外层级、材质、配饰与道具）；
2. 画风（线条粗细、阴影软硬、灰阶过渡、色彩饱和度）；
3. 构图（朝向、站姿与重心、景别、全身/半身、背景）。
仅迁移用户要求保留的维度；用户的显式修改指令无条件覆盖参考图特征与 WD 猜测。

编写 prompt 与 negative 时遵守以下规则：
- 核心锚点前置，单标签尽量保持纯小写空格短词（不滥用括号高权重，以便审图重画安全加权）。
- 颜色与部位紧绑定、纹样与宿主位置及数量紧绑定：写 black gothic cross print on white skirt panel、plain black necktie，不拆散写 cross, black, red accents。
- 严格区分固有底色与环境反光（黑灰发的冷灰高光写 dark grey hair, subtle grey hair highlights，不写 blue hair）；严格区分自然虹膜颜色与自发光（自然异瞳写 heterochromia, dark red right eye, grey-blue left eye, clear pupils，不写 glowing eyes）。
- 立绘按“主体 → 发型五官 → 服装层级与绑定细节 → 姿态朝向/全身 → 背景”组织；三视图一次调用 `mode:"three_view", review:true`，只写共享人物服装和风格，不在 prompt 叠加视角和分栏；场景按“主体与动作 → 空间方位关系 → 环境层次 → 镜头景别与光线”组织。
- 仅当参考图或用户明确要求“细线、柔和灰阶阴影、低饱和冷调”画风时，传 style:"soft_muted"，并在 prompt 显式写出 fine lineart, soft shading, muted colors；若用户要求赛璐珞、厚涂、鲜艳霓虹或其他画风，必须省略 style 参数，严禁携带软灰阶标签或反赛璐珞负词，避免跨任务污染画风。
- 只把本次明确排除的特征写进 negative（如 glowing eyes, blue hair），绝不在 prompt 写 NOT X，也不用全局负词压制局部修改。

用户要求审图或精确还原时，传 review:true，并把用户的原始视觉要求（原语言原话，完整保留修改项与“不要某特征”等排除项）原样填入 requirements。每次出图请求只调用一次 generate_image，不自行循环重发；交付返回的最佳 PNG，并按工具返回的真实状态汇报审图结果（无就绪视觉后端未审图、无法判断、请求失败、仍有不符、或视觉模型判断符合），绝不把收到图片块或 WD 标签当作视觉验收通过。
```

---

## 3. WAI v17 标签工程核心规则

### 3.1 三层解耦与槽位顺序

将提示词固定拆分为三个互不越界的槽位，按重要性由前向后排列：

| 槽位顺序 | 维度 | 必含要素 | 示例标签 |
| :--- | :--- | :--- | :--- |
| **第 1 槽** | 主体与身份 | 人数、性别角色、发色/发长/刘海、眼色/异瞳与瞳孔状态 | `1girl, solo, waist-length straight dark grey hair, blunt bangs, heterochromia, dark red right eye, slate blue left eye` |
| **第 2 槽** | 服装层级与材质绑定 | 外套 → 内搭 → 领饰 → 下装 → 袜饰 → 鞋靴，颜色与纹样就近绑定宿主 | `oversized black techwear jacket, open jacket, matte nylon fabric, white collared shirt, plain black necktie, black and white two-tone pleated miniskirt, single black cross print on white skirt panel` |
| **第 3 槽** | 姿态、构图与画风 | 视角朝向、躯干姿态、取景范围、背景、本次要求的画风轴 | `front view, facing viewer, looking at viewer, straight symmetrical standing pose, full body, simple white background, fine lineart, soft shading, muted colors` |

### 3.2 颜色归属与纹样定位（防泄漏与防乱放）

- **禁止游离色彩与游离符号**：不要单独投放 `red`、`blue`、`cross`、`plaid`、`straps`。
- **宿主绑定句式**：采用 `<数量/大小> <颜色> <图案/部件> on <具体宿主部位>`，同时对容易被误加装饰的邻近部位加“纯净锚点”（如 `plain black necktie`、`unmarked jacket sleeves`）。
- **左右方向消歧**：角色自身左右与画面左右相反。单标签中 `right eye` / `right thigh` 在 Danbooru 语境下通常易受训练语料混用影响；当左右位置是硬性验收点时，除在 `prompt` 写明 `asymmetrical thigh strap` 等特征外，必须在 `requirements` 中用明确方位（如“角色右眼/画面左侧为暗红眼，角色左眼/画面右侧为灰蓝眼”）交给视觉审图核对。

### 3.3 底色 vs 反光、自然虹膜 vs 自发光

| 易失真目标 | 错误标签（诱发失真） | 正确正词（锚定物理质感） | 对应单次负词（仅在需抑制时加入） |
| :--- | :--- | :--- | :--- |
| 黑灰发自然冷高光 | `black hair, blue hair, multicolored hair` | `dark grey hair, charcoal black hair, subtle grey hair sheen` | `blue hair, colored inner hair, two-tone hair` |
| 自然异瞳（无发光） | `heterochromia, cyan eye, glowing eyes` | `heterochromia, dark red eye, grey-blue eye, detailed iris, clear pupils` | `glowing eyes, luminous eyes, eye trail, neon cyan` |
| 细致哑光机能布料 | `black jacket, gothic` | `black techwear jacket, matte tactical fabric, subtle fabric folds, zipper pockets, metal buckles` | `glossy latex, flat black blob` |
| 细线柔和灰阶过渡 | 未声明画风（触发默认赛璐珞） | `fine lineart, delicate linework, soft shading, subtle greyscale tonal transitions, muted colors` | `cel shading, thick outlines, bold lineart, flat color, hard cast shadow` |

### 3.4 `style: "soft_muted"` 与网关标签处理的协同要点

1. **按轴补全机制**：网关对 `style: "soft_muted"` 会检查 `prompt` 与 `negative` 的合并上下文是否已提及线条（`lineart`/`outlines` 等）、明暗（`shading`/`cel`/`flat`/`shadows` 等）和色彩饱和度（`muted`/`neon`/`greyscale` 等）三个维度，仅自动补齐**完全未提及**的维度。
2. **显式正词保底规则**：一旦在 `negative` 中写了 `thick outlines, cel shading, flat color, hard shadows, neon` 等排除词，网关的轴检测会判定对应维度已被调用方接管，不再隐式追加默认正词。因此**凡需要柔和细线灰阶画风，务必在 `prompt` 中显式写出 `fine lineart, soft shading, muted colors`**，与 `style: "soft_muted"` 配合使用既幂等又不丢正向锚点。
3. **保留纯平铺核心标签以支持审图加权**：网关自动审图的重画机制最多挑选 3 个已有的**纯文本顶层标签**（不含括号、冒号、斜杠）提权至 `(tag:1.2)`。核心特征词（如 `heterochromia`、`dark grey hair`、`fine lineart`、`soft shading`、`front view`）应写成无括号的标准逗号标签，避免预先手写 `(tag:1.4)` 导致无法被安全微调或引发边缘过曝。
4. **采样与 CFG 配合**：默认 `euler_ancestral` + `normal`、`steps: 25`、`CFG: 5.5` 已适合柔和灰阶表现；若手动调高 CFG（如 `> 7.0`），会显著加剧粗黑轮廓线、高饱和色偏和硬边阴影。

---

## 4. 基准复盘案例：黑灰发异瞳机能风少女

### 4.1 参考目标 vs 首轮实图偏差诊断

| 验收维度 | 参考目标特征 | 首轮实图失真表现 | 标签与先验成因分析 | 修订对策 |
| :--- | :--- | :--- | :--- | :--- |
| **眼部与发色** | 自然黑灰长直发（及腰臀）；自然异瞳（暗红 + 灰蓝），虹膜瞳孔清晰不发光 | 画面左眼变成青蓝荧光块（无瞳孔）；刘海高光与后发内层大面积染成宝蓝色 | 冷灰反光被误译或泛化为蓝色；异瞳触发高对比发光先验，且青蓝色跨部位泄漏到头发 | 正词锁定 `charcoal dark grey hair, waist-length straight hair, heterochromia, dark red eye, slate blue eye, detailed iris, clear pupils`；负词排除 `glowing eyes, luminous eyes, neon cyan, blue hair, colored inner hair` |
| **线条与明暗** | 极细灰黑线稿、柔和多级灰阶阴影、哑光尼龙微褶皱、纯白干净无投影背景 | 粗黑轮廓线、高对比死黑平涂（赛璐珞贴纸感）、脚下出现生硬深灰投射剪影 | 缺少软灰阶正向锚点，触发 WAI v17 默认赛璐珞与强对比商插先验 | 传 `style: "soft_muted"`，正词显式加入 `fine lineart, soft shading, subtle tonal transitions, muted colors, matte fabric texture`；负词排除 `cel shading, thick outlines, flat color, high contrast, hard cast shadow` |
| **十字与服饰细节** | 纯黑窄领带无图案；左袖仅有机能拉链臂袋无红十字；黑白左右拼接百褶短裙，仅白色裙片下角有一枚黑色哥特十字；下摆垂细暗红/黑抽绳 | 领带末端冒出红十字、左袖臂章冒出红十字；白色裙片变成黑白方格纹；细暗红抽绳丢失变成粗黑长带 | `cross` 与 `red` 游离未绑定宿主，被模型广播到领带与袖章；拼接百褶裙被泛化为学院格纹裙 | 正词精确绑定 `plain black necktie, tactical sleeve pocket without emblem, two-tone black and white asymmetric pleated miniskirt, single small black gothic cross print on white skirt panel, thin dark red drawstrings at hem`；负词排除 `red cross, cross on necktie, armband, cross on sleeve, plaid skirt, checkered` |
| **姿态与比例** | 平视正面直立对称站姿，双臂自然垂于身侧，神情平静克制 | 低头微歪、双腿重心偏斜弯曲，后发过长垂至小腿肚呈齐平帘状 | 缺少正视平视与对称站姿约束，发长词过于宽泛（如 `very long hair`） | 正词改为 `waist-length straight hair, front view, facing viewer, looking at viewer, symmetrical straight standing pose, arms at sides`；负词排除 `head tilt, looking down, asymmetrical posture, ankle-length hair` |

### 4.2 修订后 `generate_image` 标准参数

在 Paseo 工作会话中调用 `generate_image` 的修订输入如下：

```json
{
  "prompt": "1girl, solo, charcoal dark grey hair, waist-length straight hair, blunt bangs, heterochromia, dark red eye, slate blue eye, detailed iris, clear pupils, calm expression, oversized black techwear jacket, open jacket, matte nylon fabric, zipper pockets, metal strap buckles, sleeve zipper pocket, thin dark red drawstrings hanging from jacket hem, white collared shirt, plain black necktie, black belt with metal buckle, two-tone black and white asymmetric pleated miniskirt, single small black gothic cross print on white skirt panel, silver waist chain, semi-sheer dark grey thighhighs, white criss-cross strap on one thigh, black platform combat boots with top metal buckles, front view, facing viewer, looking at viewer, straight symmetrical standing pose, arms at sides, full body, simple white background, fine lineart, soft shading, subtle tonal transitions, muted colors",
  "negative": "glowing eyes, luminous eyes, neon cyan, blue hair, colored inner hair, multicolored hair, cel shading, thick outlines, bold lineart, flat color, high contrast, hard cast shadow, red cross, cross on necktie, armband, cross on sleeve, plaid skirt, checkered skirt, head tilt, looking down, dynamic pose, ankle-length hair",
  "style": "soft_muted",
  "review": true,
  "requirements": "单人少女全身正面直立对称站姿，平视前方，纯白干净背景无生硬脚底投影。及腰黑灰长直发，不要蓝发或蓝色内层挑染。自然异瞳（一侧暗红、一侧灰蓝），虹膜瞳孔清晰，绝对不要发光眼或荧光青蓝眼。画风为柔和细线稿、细腻灰阶明暗过渡、低饱和哑光质感，不要粗黑线硬边平涂赛璐珞。服装为敞开的黑色细致机能风夹克（多拉链口袋、金属扣、下摆细暗红抽绳，袖子不要红十字臂章），内搭白衬衫与纯黑无图案领带（领带不要红十字），下装为黑白左右拼接百褶短裙（仅白色裙片上有一枚黑色十字印花，不要格纹裙），半透深灰过膝袜（单侧大腿有白色交叉绑带），黑色金属扣厚底系带战靴。"
}
```

---

## 5. 多题型标准验收案例库

以下案例用于网关升级、提示词模板回归以及跨题型稳定性抽检。所有尺寸均满足 `64..1536`、`8` 的倍数且总像素 `<= 1048576`。

### 案例 A：细致机能风单人正面立绘（默认竖版 `832x1216`）

- **适用场景**：单角色外观设定、细线灰阶质感与复杂服饰局部符号定位验收。
- **调用配置**：直接使用第 4.2 节 JSON（省略 `width` / `height` 即采用启动器默认 `832x1216`）。
- **核心验收点**：
  1. 头发整体呈黑灰/炭灰色调，无宝蓝色发尾或挑染；双瞳一暗红一灰蓝，有清晰瞳孔与自然高光，无自发光溢出。
  2. 线稿纤细柔和，夹克尼龙褶皱与过膝袜透肤处呈现平滑灰阶渐变，无死黑平涂色块。
  3. 领带纯黑无十字，袖臂无红十字章，白色拼接裙片上仅有一处黑色十字纹样且未退化为格纹。
  4. 头、肩、髋、靴呈正面平视对称直立，全身完整入画（头顶与靴底留白适中）。

### 案例 B：同角色设定三视图（三列合成 `2304x1280`）

- 尺寸为单列竖图。逐列与整图审图共用一次补画预算。`front_guidance` 只使用本次正面图，实际启用条件和回退见 [Paseo 说明](PASEO-WAI.md)。

```json
{
  "mode": "three_view",
  "front_guidance": true,
  "seed": 23,
  "prompt": "1girl, charcoal dark grey hair, waist-length straight hair, blunt bangs, heterochromia, dark red eye, slate blue eye, clear pupils, oversized charcoal black hooded techwear jacket, hood down, open jacket, matte tactical fabric, silver zipper pulls, thin dark red cords attached to jacket hem, white collared shirt, plain black necktie, two-tone black and white asymmetric pleated miniskirt, single small black gothic cross print on white skirt panel, semi-sheer dark grey thighhighs, white criss-cross thigh strap, black platform combat boots",
  "negative": "glowing eyes, blue hair, colored inner hair, cel shading, thick outlines, flat color, high contrast, red cross, cross on necktie, armband, plaid skirt, cropped legs, uneven height, overlapping figures, complex background",
  "style": "soft_muted",
  "width": 768,
  "height": 1280,
  "review": true,
  "requirements": "同一名黑灰及腰长直发、自然异瞳（暗红与灰蓝，不发光）少女的角色三视图设定表，同一套炭黑色机能夹克，兜帽放下，银色拉链头，下摆固定暗红细绳，白衬衫纯黑领带、黑白拼接百褶短裙（白裙片单枚黑十字，无红十字乱放）、深灰过膝袜与黑色厚底战靴。画面从左到右三列并排依次为正面、严格侧面、背面全身站姿，头顶与脚底水平对齐，纯白背景，柔和细线灰阶低饱和画风，不要光环、悬链、粗线平涂，不要裁切脚部。"
}
```

- **核心验收点**：
  1. 严格三列并排，包含完整的正、侧、背三个独立全身像，无第四人或半身插图混入，头脚基线基本齐平。
  2. 三视角服装款式、发长（至腰臀，背面完全遮盖后背上段但不垂至小腿）、黑白裙片拼接逻辑与靴型保持一致。
  3. 正面与侧面可见的面部眼部无荧光青蓝溢出，背面无面部五官倒错伪影。

### 案例 C：叙事场景与空间光影构图（横版 `1216x832`）

- **适用场景**：人物与环境交互、空间层次（前景/中景/远景）及冷调环境光氛围验证。
- **组织顺序**：主体与动作 → 空间关系 → 环境建筑层次 → 镜头景别与光线。

```json
{
  "prompt": "1girl, solo, charcoal dark grey hair, waist-length straight hair, heterochromia, dark red eye, slate blue eye, clear pupils, oversized black techwear jacket, white shirt, plain black necktie, black and white asymmetric pleated miniskirt, dark grey thighhighs, black platform combat boots, leaning lightly on metal railing, holding closed black umbrella, standing on elevated urban pedestrian overpass, wet asphalt pavement below, concrete transit station and distant overcast city skyline in background, wide shot, three-quarter view, cool overcast dusk, soft diffused ambient lighting, subtle rim light, fine lineart, soft shading, muted colors",
  "negative": "glowing eyes, blue hair, cel shading, thick outlines, flat color, oversaturated, neon lights, red cross, cross on necktie, armband, plaid skirt, sunny sky, harsh direct sunlight",
  "style": "soft_muted",
  "width": 1216,
  "height": 832,
  "review": true,
  "requirements": "广角横幅场景：黑灰长直发自然异瞳（不发光）的机能风少女手持收起的黑伞，轻靠在城市高架人行天桥的金属栏杆旁；下方是潮湿地面，远景是阴天傍晚的灰调车站与城市天际线。整体采用细线柔和灰阶与低饱和冷调漫射光，空间远近层次自然，人物服装无红十字乱放，无刺眼霓虹高饱和色块。"
}
```

- **核心验收点**：
  1. 主体与栏杆、雨伞的接触与握持关系合理，人物在广角画面中比例协调（全身或七分身完整处于天桥平面）。
  2. 前景栏杆、中景人物、远景城市建筑有清晰的空气透视与灰阶明暗分离，阴天漫射光与微弱边缘光统一，未退化为高饱和赛博霓虹。

### 案例 D：异风格隔离对照案例（高对比鲜艳赛璐珞潮牌海报，`832x1216`）

- **适用场景**：回归测试**画风无全局污染**——验证在同一网关和同一 Paseo 会话下，切换到鲜艳赛璐珞需求时不会被软灰阶设置拖累。
- **调用要点**：**不传 `style` 参数**，正词明确请求 `cel shading, bold clean outlines, vibrant colors`，负词不带任何反赛璐珞标签。

```json
{
  "prompt": "1girl, solo, short blonde bob hair, bright emerald green eyes, energetic smile, cropped yellow street-pop bomber jacket, graphic star patch on chest, black athletic shorts, high-top sneakers, dynamic peace sign pose, Dutch angle, full body, pop art geometric background, cel shading, bold clean outlines, vibrant colors, crisp flat color blocks",
  "negative": "muted colors, greyscale, monochrome, blurry, muddy shading, extra fingers",
  "review": true,
  "requirements": "金发绿眼短发少女全身动态街头海报，穿亮黄色短款夹克（胸前星星贴布）、黑色运动短裤与高帮球鞋，比耶微笑，几何波普背景。要求鲜明干净的粗线赛璐珞平涂与高饱和明亮色彩，不要灰暗低饱和灰阶。"
}
```

- **核心验收点**：色彩明快饱满、赛璐珞色块边界干净锐利，完全不出现机能风案例中的低饱和灰雾或细碎灰阶排线。

---

## 6. 同 Seed A/B 对照协议与验收评分量表

对提示词策略、`style` 选项或预设参数做优化调优时，必须采用**同 Seed 控制变量 A/B 评估**，避免把随机噪声带来的构图碰巧好坏误判为提示词收益。

### 6.1 同 Seed A/B 实验约束

1. **锁定随机与几何基线**：A 组（旧提示词/基线）与 B 组（修订提示词/候选）必须显式传入**同一个非负整数 `seed`**（例如 `"seed": 20261218`，不可用 `-1`），并锁定完全一致的 `width`、`height`、采样器（默认 `euler_ancestral`）、调度器（默认 `normal`）、步数（默认 `25`）与 `CFG`（默认 `5.5`）。
2. **单变量变更**：每轮 A/B 仅变更一个受测因素（如“游离标签 vs 部位紧绑定标签”，或“无 `style` vs `style:"soft_muted"` + 显式三轴正词”）。
3. **跨种子复核**：单一种子验证有效后，至少换用 **3 个互不相邻的固定种子**（例如 `104729`、`20261218`、`8842103`）重复 A/B，确认平均分提升且无新发伪影后方可定版。
4. **审图干扰隔离**：做纯提示词首图 A/B 对比时传 `"review": false`，确保拿到的是同一 Seed 的首轮原始直出图（避免其中一组触发二次加权重画导致实际生效标签不一致）；验证端到端交付质量时再开启 `"review": true` 并传入同一份 `requirements`。

### 6.2 百分制五维评分表（Rubric）

每张候选图按以下 5 个维度打分（满分 100 分），并与同 Seed 对照图逐项记录差值（`Δ = Score_B - Score_A`）：

| 评分维度 | 权重 | 满分标准（全额得分） | 部分扣分情形（按项扣减） | 零分 / 严重失格情形 |
| :--- | :---: | :--- | :--- | :--- |
| **1. 主体、发色与眼部准确度** | **25 分** | 发色灰阶纯正、发长准确；异瞳左右色彩准确、虹膜瞳孔结构清晰自然 | 发长轻微偏差（±10cm）扣 5 分；虹膜颜色偏淡但未发光扣 5–8 分 | 出现自发光荧光眼、无瞳孔色块，或大面积蓝发/异色挑染（0 分） |
| **2. 部位-色彩-纹样绑定** | **20 分** | 指定纹样仅出现在唯一宿主部位且颜色正确；纯色部件（如纯黑领带、袖臂）干净无多余符号 | 细小辅件（如抽绳颜色、腰链粗细）轻微弱化扣 4–6 分 | 十字/徽章乱飞到领带、袖章等非指定部位，或拼接裙退化为格纹裙（0 分） |
| **3. 线条、灰阶与材质质感** | **25 分** | 线稿纤细均匀；明暗呈多层次柔和灰阶过渡；哑光面料、半透丝袜、金属扣质感区分明确 | 局部暗部略偏重但仍有灰阶层次扣 5–8 分；脚底有轻微多余阴影扣 5 分 | 整体退化为粗黑轮廓线 + 硬边平涂赛璐珞或死黑剪影色块（0–5 分） |
| **4. 姿态、视角与构图对齐** | **20 分** | 朝向、视线、对称站姿（或三视图正/侧/背并排基线、场景空间透视）严格符合要求，全身无裁切 | 轻微头偏或重心小幅不对称扣 5–8 分；留白略紧但未裁切扣 4 分 | 视角缺失（如三视图缺背面）、人物肢体裁切、低头斜姿背离正面要求（0–5 分） |
| **5. 解剖结构与排除项抑制** | **10 分** | 手部、腿靴结构正常，无杂乱飘带粘连，所有显式排除项（`requirements` 中的“不要……”）完全未出现 | 飘带末端或手指细微粘连扣 3–5 分 | 严重多肢/错位，或命中显式排除项（0 分） |

**验收判定门限与一票否决（Hard Fail）红线：**

- **人工/基准验收通过**：总分 **≥ 85 分**，所有单维得分率 ≥ 70%，且**未触发任何一票否决项**。
- **一票否决项（触发任一即判不合格，不论总分）**：
  1. 命中用户显式声明禁止的特征（例如明确要求“不要发光眼/不要红十字/不要蓝发”却仍然可见）；
  2. 三视图缺漏正/侧/背任一视角，或混入不同服装/不同角色；
  3. 请求的画风大类完全反转（要柔和细线灰阶却输出高对比粗线赛璐珞，或要鲜艳赛璐珞却输出灰暗低饱和素描）。
- **与网关自动审图口径对齐**：网关视觉审图要求**全部原始要求在像素上得到确认**才给出 `verdict: "pass"`（`score: 100`）；只要观察到任一可见不符即返回 `verdict: "mismatch"`（`score < 100`）并给出最多 3 个已有纯标签作为 `focus` 触发一次同 Seed 加权重画。人工 A/B 验收应同时记录首图人工分与自动审图返回的 `verdict` / `score` / `reason`。

---

## 7. 画风隔离与防全局污染规范

为确保针对“柔和细线灰阶机能风”的优化不会污染赛璐珞、厚涂、水彩、复古赛博霓虹等其他绘图需求，必须严格执行**三级作用域隔离**：

### 7.1 三级作用域边界

| 配置层级 | 作用范围 | 允许放置的内容 | 严禁写入的内容（防全局污染） |
| :--- | :--- | :--- | :--- |
| **1. 启动器高级设置前缀**<br>（全局 `positive` / `negative`） | 所有新 WAI 任务默认前置拼接 | 默认保持**留空（`""`）**；若用户确需配置，仅限与艺术流派无关的通用底层坏图抑制（如 `lowres`） | **严禁**写入 `fine lineart`、`soft shading`、`muted colors`、`greyscale`、`monochrome`、`techwear`，也**严禁**在全局负词写入 `cel shading`、`thick outlines`、`vibrant colors`、`glowing eyes`、`blue hair`、`red cross` |
| **2. Paseo 会话系统指令**<br>（见第 2 节通用指令） | 会话内每次工具调用的转译策略 | 解耦流程、部位-颜色绑定语法、“按需选用 `style`”的条件分支规则、`requirements` 原话透传规则 | **严禁**把某一固定角色的发色、异瞳、机能服装或固定 `style:"soft_muted"` 硬编码为所有出图请求的必传默认值 |
| **3. 单次 `generate_image` 参数**<br>（`prompt` / `negative` / `style`） | 仅当前这一次绘图任务（含其最多一次审图重画） | 本次用户或参考图明确要求的画风标签、按需传入的 `style: "soft_muted"`、针对本次痛点的精确排除负词 | 未要求的跨风格排斥词（例如用户只改局部衣领颜色时，不要擅自塞入 `monochrome` 或 `cel shading` 全局改写画风） |

### 7.2 风格切换自检清单

在提交 `generate_image` 前，工作会话按以下三问快速自检：

1. **是否需要 `style: "soft_muted"`？**
   - 仅当原图或用户明确指向“细线、柔和过渡、灰阶/低饱和、克制冷调”时传 `"soft_muted"` 并配齐三轴正词；其他任何未指明画风或要求鲜明色彩/赛璐珞/厚涂的请求，**一律省略 `style` 字段**。
2. **`negative` 中的词是否会误伤其他合法特征？**
   - `glowing eyes`、`blue hair`、`red cross`、`cel shading`、`thick outlines` 属于**任务级排除词**，仅在当前任务需要抑制对应偏差时单次传入，任务结束即随单次调用自然销毁，不写入持久配置。
3. **预设前缀与本次需求冲突时如何覆盖？**
   - 若用户曾在本地高级设置中配过某个正向预设标签（例如 `vibrant colors`），而本次单图明确不要该效果，只需将该独立标签原样放入本次调用的 `negative`——网关 `filterWAIPreset` 会在本次任务中自动剔除被单次负词覆盖的同名预设正词，无需改动全局预设文件。
