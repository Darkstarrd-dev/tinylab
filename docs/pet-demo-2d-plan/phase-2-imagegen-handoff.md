# Phase 2 剩余 48 条动作轨生图委派规范（供 Gemini Desktop 执行）

> **任务定位**：因当前 CLI 会话 `image-generator` 触发 HTTP 429 配额耗尽，现将 **Neko Ojousama v3** 剩余 **48 条动作轨**（`locomotion` 14 轨［含 2 轨重绘］+ `social` 5 轨 + `combat` 29 轨）的原稿生成工作委派给额度充足的 **Gemini Desktop 智能体**。
>
> **职责边界**：你**只需**按本规范生成干净的原始 sprite sheet 图片并保存交付日志；完成后交回原会话执行抠图（`chroma-key`）、切帧对齐（`pack-row`）、Contact Sheet 质检、无损精确 WebP 打包、`pet.json` 编写与 Go/Node 验证。

---

## 1. 必守职责边界（严禁越界）

- ✅ **允许写入**：
  - `docs/pet-creation-guide/assets/03-phase2/locomotion/raw/<name>-raw.png`（或 `.jpg`，优先 PNG 无损）
  - `docs/pet-creation-guide/assets/03-phase2/social/raw/<name>-raw.png`
  - `docs/pet-creation-guide/assets/03-phase2/combat/raw/<name>-raw.png`
  - 若有自检淘汰稿，放到对应 `rejected/<name>-attemptN.png`
  - 交付日志：`docs/pet-creation-guide/assets/03-phase2/handoff-log.json`（格式见 §6）
- ❌ **严禁操作**：
  - **不要**修改任何 Go / JS / CSS / HTML 源码、不要删除 `builtin-tinylab.svg` 或 `builtin-neko.svg`。
  - **不要**修改 `docs/pet-creation-guide/log.json`、`docs/pet-demo-2d-plan/README.md`、`docs/pet-creation-guide/scripts/build_sheet.py` 或 `web/static/pet/builtin/`。
  - **不要**手动抠图、缩放、拼接图集、转 WebP 或编写 `pet.json`（全部交回原会话统一用确定性管线处理，保证像素与透明通道一致）。
  - **不要**重新生成已验收的 5 条轨：`crouch`、`walk-up`、`stg-side-idle`、`aim-diag-down`、`crouch-shoot`（清单见 §2）。

---

## 2. 必传参考图与已验收基准（每次生图都要附带）

| 用途 | 绝对路径（仓库相对路径） | 使用说明 |
|---|---|---|
| **唯一角色与四视角主参考** | `docs/pet-creation-guide/assets/01-ref/turnaround-ref-raw.png` | Pose #1=纯正面，Pose #2=**严格 90° 纯侧面单眼朝右**，Pose #3=纯背面，Pose #4=蕾丝阳伞道具样式 |
| **原版画风/比例参考** | `docs/pet-creation-guide/assets/00-original/ref-frames/ref-composite-white.png` | 锁定极简平涂赛璐璐线稿与约 2 头身比例 |
| **横版 STG 撑伞参考**（仅 `stg-side-up`/`down` 附加） | `docs/pet-creation-guide/assets/02-phase1-sample/rows/stg-side-idle.png` | 确保撑开阳伞比例与浮空角度一致 |

> **已验收无需重画（5 轨）**：
> - Phase 1 沿用：`crouch`(4f)、`walk-up`(6f)、`stg-side-idle`(4f)
> - Phase 2 已验收：`aim-diag-down`(4f)、`crouch-shoot`(4f)
> - **本轮弃稿须重绘**：`aim-right`（弃稿因 3/4 双眼 + 蝴蝶结画错位置）、`crouch-walk`（弃稿因蹲得不够低 + R1/R2 步态重复）

---

## 3. 全局生图硬性红线（拼入每一条 Prompt，逐张目视自检）

### 3.1 背景与网格模板 `[BG_BLOCK]`
```text
BACKGROUND & GRID LAYOUT:
- Pure flat solid magenta #FF00FF (exact RGB 255,0,255) filling the entire 16:9 canvas uniformly. Zero gradients, zero noise, zero shadows, zero floor ovals, zero ground patches, zero grid lines, zero frame boxes, zero borders, zero numbers, zero text, zero watermarks.
- Arrange the exact requested frame count in the specified invisible grid with generous empty #FF00FF magenta margins around ALL outer edges and wide equal empty magenta gaps separating every sprite. Zero touching, overlapping, or clipping at edges.
- For 5-frame (3x2) or 7-frame (4x2) grids, leave the remaining bottom-right cell(s) completely empty solid #FF00FF magenta (do NOT duplicate a frame or draw placeholders).
```

### 3.2 角色与画风基准 `[CHAR_STYLE]`
```text
CHARACTER & STYLE ("Neko Ojousama", match reference images 100%):
- ~2-head-tall chibi anime cat-girl, clean minimalist flat-shaded cel anime sprite style with crisp soft dark brownish-charcoal outlines (no painterly shading, no gradients, no realistic texture).
- Long straight dark charcoal-brown hair with flat bangs and softly flipped ends; pointed dark charcoal-brown cat ears with muted dusty-taupe inner ears; cream-white fluffy pom-pom puff ball over a dusty coral-pink double ribbon bow with trailing ribbon tails at the ear base.
- Iconic solid dark vertical oval button eyes (NO iris, NO white highlights/sparkles), soft pale pink oval cheek blushes, mouthless calm face unless explicitly requested (e.g., social expressions / hit reaction).
- Dark slate-charcoal-navy gothic Lolita long-sleeve dress with slate-blue ruffled collar and collar bow with tiny oval brooch, slate-grey puffed sleeves with crisp white ruffled cuffs, dark split overskirt edged with white scalloped lace, slate-grey underskirt with thin pale horizontal stripe, black ruffle tier, white lace bottom hem, and dark bow on the back waist.
- Cream-white knee-high socks, black rounded Mary Jane strap shoes, slender curved dark charcoal-brown cat tail extending from beneath the back waist bow.
```

### 3.3 视角锁定模块（按轨选用，严禁混用）
- **`[VIEW_RIGHT_90]`（全部侧向 `locomotion` + 全部 29 条 `combat` 强制使用）**：
  ```text
  STRICT 90-DEGREE RIGHT SIDE PROFILE (+X) — matching Pose #2 of turnaround-ref-raw.png:
  - ALL frames MUST face strictly RIGHT (+X) in pure 90-degree side profile.
  - Only ONE solid dark vertical oval eye visible on the right side of the face (NO 3/4 view, NO second eye, NO far-side head bow!). Far cat ear barely peeks behind the front cat ear.
  ```
- **`[VIEW_BACK]`（纯背影轨使用）**：
  ```text
  STRICT 180-DEGREE PURE BACK VIEW — matching Pose #3 of turnaround-ref-raw.png:
  - ALL frames face strictly AWAY from the viewer: ZERO face, ZERO eyes, ZERO cheeks, ZERO side-profile visible!
  - Both pointed cat ears, both symmetric cream-white puff balls & dusty coral-pink ribbon bows on left/right sides of head, back waist bow, and curved dark cat tail clearly visible in EVERY frame.
  ```
- **`[VIEW_FRONT]`（正面轨使用）**：
  ```text
  STRICT PURE FRONT VIEW — matching Pose #1 of turnaround-ref-raw.png:
  - ALL frames face straight forward toward the viewer with symmetric ears, both cream puff balls & coral-pink ribbon bows, two vertical oval button eyes, and two pale pink blushes.
  ```

### 3.4 道具约定与绝对禁令 `[PROPS_AND_NEG]`
- **收拢蕾丝阳伞（Closed/Furled Parasol）**：深蓝黑哥特褶皱伞身、白色波浪蕾丝边、细尖金属伞尖、深色弯曲 J 形手柄，**淡珊瑚粉蝴蝶结固定在靠近 J 形手柄一侧**（严禁画在伞檐外侧！）。
- **撑开蕾丝阳伞（Open Parasol）**：与 `turnaround-ref-raw.png` Pose #4 及 `stg-side-idle.png` 一致（6 骨伞面 + 白波浪蕾丝边 + 顶部小尖顶 + J 形手柄 + 手柄处淡珊瑚粉蝴蝶结），倾斜举在头肩后上方时**严禁遮挡面部、眼睛、猫耳与头饰**。
- **绝对禁令（STRICT NEGATIVE）**：
  ```text
  NO roses, NO bullets, NO projectiles, NO magic circles, NO fire/flames, NO lightning, NO sparkles, NO speed lines, NO wind streaks, NO motion blur, NO afterimages, NO soft halos, NO dust puffs, NO drop shadows, NO floor ovals, NO magenta rim highlights or pink color spill on hair/clothes, NO speech bubbles, NO hearts, NO sweatdrops, NO "Zzz" text, NO grid lines, NO frame numbers, NO text.
  ```
  *(所有玫瑰弹幕、火焰刀光、残影、爱心/怒筋/Zzz 气泡均由引擎程序化绘制，原图必须绝对洁净！)*

### 3.5 出图后即刻目视自检清单（不合格立刻重画，勿交坏稿）
1. 侧向轨是否 **只有 1 只竖椭圆黑眼**（没混成 3/4 双眼）？
2. 是否全部朝向 **RIGHT (+X)**（不要画成朝左）？
3. 纯背影轨是否 **零露脸** 且 **每一帧都有猫尾**？
4. 帧数、网格排列、空余末格是否准确无误，**无任何裁切/叠压/触边**？
5. 是否有地面阴影、文字、水印、光晕、子弹、洋红溢色反光？
6. **宽幅伸长道具提醒**：`aim-right`、`atk-hp`、`sp-rush`、`sp-projectile`、`knockdown` 等动作横向跨度大，务必在 Prompt 中强调留足左右洋红边距，防止伞尖或鞋尖被边缘截断！

---

## 4. 建议执行批次与完整 48 轨清单

建议分 **6 个批次**（每批 ~8 张）顺序生成，每完成 1 批先目视自检再进入下一批：

### Batch A：`locomotion` 剩余 14 轨 — 前 8 轨（含 2 轨重绘）

| # | 输出文件（相对 `assets/03-phase2/`） | 帧数 | 网格 | 视角 | 核心动作与重点防错 |
|---:|---|---:|---|---|---|
| 1 | `locomotion/raw/crouch-walk-raw.png` | 6 | `3×2` | `[VIEW_RIGHT_90]` | **重绘！** 低重心深蹲走：**身高明显压低至站姿 70–75%**（膝盖深弯被低垂裙摆遮住），**Row 1（左脚在前）与 Row 2（右脚在前）必须清晰左右交替迈步**，绝不要两行长一样！无阳伞。 |
| 2 | `locomotion/raw/aim-right-raw.png` | 4 | `2×2` | `[VIEW_RIGHT_90]` | **重绘！** 站姿弓步持**收拢蕾丝阳伞**水平直指 `+X` 瞄准，**淡珊瑚粉蝴蝶结在 J 形手柄处**（不要在伞檐），**严格单眼平淡专注脸（不要皱眉/撇嘴/双眼）**。F1 稳持、F2 后坐力微退 3–4px+发丝向左弹、F3 前伸复位、F4 呼吸回 F1。 |
| 3 | `locomotion/raw/aim-up-raw.png` | 4 | `2×2` | `[VIEW_RIGHT_90]` | 站姿抬头略仰，持**收拢蕾丝阳伞**垂直 `90°` 向上举（放在身体略前方，不遮挡面部与猫耳），顶部留足余量防伞尖触边。F1 稳举、F2 向下微后坐 3–4px、F3 上伸复位、F4 回 F1。 |
| 4 | `locomotion/raw/aim-diag-up-raw.png` | 4 | `2×2` | `[VIEW_RIGHT_90]` | 站姿略抬头，持**收拢蕾丝阳伞**向**右上 45°** 斜指瞄准，右上角留足余量。F1 稳指、F2 沿伞轴向左下后坐微退、F3 复位、F4 呼吸回 F1。 |
| 5 | `locomotion/raw/walk-down-raw.png` | 6 | `3×2` | `[VIEW_FRONT]` | 纯正面朝镜头向下行走 6 帧交替周期。F1 左脚前迈（略大/低）、F2 经过帧略抬高 +2–3px、F3 左脚蹬地右脚抬、F4 右脚前迈（镜像 F1）、F5 经过帧、F6 蹬地衔接 F1。无阳伞，猫尾从裙后轻摆。 |
| 6 | `locomotion/raw/walk-up-right-raw.png` | 6 | `3×2` | 右后 45° 背侧 | 3/4 背向镜头朝**右上 45°** 走，主要看到后脑勺长发、双耳、腰后蝴蝶结与猫尾，**零正脸/零眼睛**；右侧白绒球粉蝴蝶结完整可见、左侧仅从头部左缘微露。6 帧左右交替迈步，**每帧必须画清猫尾**。无阳伞。 |
| 7 | `locomotion/raw/walk-down-right-raw.png` | 6 | `3×2` | 右前 45° 正侧 | 3/4 面向镜头朝**右下 45°** 走（明显区别于纯正面和 90° 纯侧面），双眼可见（近大远小）、左侧粉白头饰完整可见、右侧微露。6 帧左右交替迈步，猫尾在后轻摆。无阳伞。 |
| 8 | `locomotion/raw/stg-side-up-raw.png` | 4 | `2×2` | `[VIEW_RIGHT_90]` | *加附 `stg-side-idle.png`*。横版 STG 撑**打开的蕾丝阳伞**向右上 **爬升**（约 15–20° 抬头仰角）：双腿轻弯斜垂向左下方（明显悬空脚尖轻翘），长发/丝带/裙摆/猫尾**明显向左下方翻飞**；4 帧浮空起伏 +2–3px 循环。 |

### Batch B：`locomotion` 剩余 6 轨 + `social` 5 轨（共 11 轨，可拆 6+5）

| # | 输出文件（相对 `assets/03-phase2/`） | 帧数 | 网格 | 视角 | 核心动作与重点防错 |
|---:|---|---:|---|---|---|
| 9 | `locomotion/raw/stg-side-down-raw.png` | 4 | `2×2` | `[VIEW_RIGHT_90]` | *加附 `stg-side-idle.png`*。横版 STG 撑**打开的蕾丝阳伞**向右下 **俯冲**（约 15–20° 低头俯角）：双腿抬高拖向左上方，长发/丝带/裙摆/猫尾**明显向左上方翻飞**；4 帧微沉起伏循环。 |
| 10 | `locomotion/raw/stg-vert-idle-raw.png` | 4 | `2×2` | `[VIEW_BACK]` | **★ 强浮空重制重点！** 竖版 STG 纯背影垂直向上飞行（右侧手斜持**收拢蕾丝阳伞**完全远离轮廓不挡头耳）。**严禁像站姿/走路！** 双腿必须明显**悬空离地、脚尖自然向下轻翘垂落**；长发、粉白丝带、裙摆白蕾丝**受上升气流托起显著向下波浪翻飞与张合**（F1 稳浮尾左摆、F2 升高 +4–6px 裙发大张开尾右上、F3 轻沉 -3–5px 裙发收束尾右甩、F4 回弹尾回中左）。 |
| 11 | `locomotion/raw/stg-vert-left-raw.png` | 4 | `2×2` | `[VIEW_BACK]` | 与 #10 **同等级强浮空**！整个人**向左倾侧 ~15–20°** 闪避飞行（重心左偏、双脚悬空脚尖拖向右下方），长发/丝带/裙摆/猫尾**向右下方斜甩**，右侧收拢阳伞跟着向左倾侧但不遮轮廓。4 帧气流翻飞循环。 |
| 12 | `locomotion/raw/stg-vert-right-raw.png` | 4 | `2×2` | `[VIEW_BACK]` | 与 #10 **同等级强浮空**！整个人**向右倾侧 ~15–20°** 闪避飞行（重心右偏、双脚悬空脚尖拖向左下方），长发/丝带/裙摆/猫尾**向左下方斜甩**，右侧收拢阳伞顺势右倾远离身体。4 帧气流翻飞循环。 |
| 13 | `locomotion/raw/atk-up-raw.png` | 4 | `2×2` | `[VIEW_BACK]` | ARPG 纯背影向上攻击：手持**收拢蕾丝阳伞**向前上方（背离镜头方向）挥击刺出。F1 后拉蓄力、F2 向前上大幅挥出/刺出、F3 收势停顿、F4 复位。无刀光特效。 |
| 14 | `locomotion/raw/atk-down-raw.png` | 4 | `2×2` | `[VIEW_FRONT]` | ARPG 纯正面/微倾向下攻击：手持**收拢蕾丝阳伞**朝镜头前下方利落挥劈/点刺。F1 举伞蓄力（不挡脸）、F2 向下前挥劈伸长、F3 收势微蹲、F4 回正。无刀光特效。 |
| 15 | `social/raw/talk-raw.png` | 6 | `3×2` | `[VIEW_FRONT]` | 优雅大小姐交谈循环（可微画小巧优雅的张闭口型变化！）：一手轻搭胸前/领结、另一手轻摆示意，头部微点头侧倾，发饰轻晃。**不要画对话框/气泡**。 |
| 16 | `social/raw/happy-raw.png` | 6 | `3×2` | `[VIEW_FRONT]` | 开心雀跃（允许弯月笑眼/柔和微笑小嘴！）：F1 惊喜抬头、F2–F3 捂嘴轻笑或轻提裙角小跳离地、F4 开心展开双手轻摆、F5–F6 柔和回落站定。**不要画爱心/星星/音符**。 |
| 17 | `social/raw/angry-raw.png` | 6 | `3×2` | `[VIEW_FRONT]` | 傲娇大小姐生气（允许微微鼓腮、倒八字小眉、小嘟嘴）：F1 略低头、F2 双手叉腰挺胸跺脚、F3–F4 气鼓鼓左右微晃并甩尾、F5–F6 哼气微偏头回落。**不要画怒筋图标/冒烟**。 |
| 18 | `social/raw/shy-raw.png` | 4 | `2×2` | `[VIEW_FRONT]` | 害羞（腮红略加深、微微移开视线）：双手羞涩拉住裙角两侧或轻抱胸前、双膝微内扣、微低头轻晃、猫尾卷紧。**不要画汗滴/符号**。 |
| 19 | `social/raw/sleep-raw.png` | 4 | `2×2` | `[VIEW_FRONT]` | 安详闭眼打盹循环（弧形闭眼）：站姿微微前倾低头或优雅跪坐/蹲蜷闭眼，肩背随呼吸 4 帧轻柔起伏，猫尾盘卷轻颤。**不要画 "Zzz" 文字/气泡**。 |

### Batch C：`combat` 1–8 基础移动与防御（8 轨，宽格 `256×256` 朝右，**全用 `[VIEW_RIGHT_90]`**）

| # | 输出文件（相对 `assets/03-phase2/`） | 帧数 | 网格 | 道具 | 核心动作说明（全部严格 90° 单眼朝右，留足左右边距） |
|---:|---|---:|---|---|---|
| 20 | `combat/raw/fight-idle-raw.png` | 4 | `2×2` | 收拢阳伞 | 格斗待机：优雅微弓步站姿、右手斜垂/横持收拢阳伞在前防卫、左手微提裙侧/护胸，4 帧轻盈上下呼吸 + 发尾/猫尾微动。 |
| 21 | `combat/raw/walk-forward-raw.png` | 6 | `3×2` | 收拢阳伞 | 向右推进走（戒备步态）：身体略前倾，收拢阳伞稳持身前，6 帧清晰交替迈步（R1 左脚前、R2 右脚前）。 |
| 22 | `combat/raw/walk-back-raw.png` | 6 | `3×2` | 收拢阳伞 | **面向右侧**向后退步（防御后撤）：头眼仍严格朝右，收拢阳伞护在胸前，双脚向后交替小步后撤（重心偏后）。 |
| 23 | `combat/raw/dash-raw.png` | 4 | `2×2` | 收拢阳伞 | 快速向前冲刺：身体明显前倾 ~25–30°、一手提裙一手收拢阳伞后拉、长发与猫尾剧烈水平向左甩直，双脚腾跃疾驰。无速度线/残影。 |
| 24 | `combat/raw/backdash-raw.png` | 4 | `2×2` | 收拢阳伞 | 优雅后撤小跳：面向右侧向后微仰跃起拉开距离，裙摆与长发向右前微微飘起滞后。 |
| 25 | `combat/raw/jump-rise-raw.png` | 3 | `3×1` | 收拢阳伞 | 起跳上升：F1 微蹲蓄力、F2 蹬腿向上腾空、F3 上升伸展裙摆与发丝向下拉直。 |
| 26 | `combat/raw/jump-fall-raw.png` | 3 | `3×1` | 收拢阳伞 | 空中下落：F1 滞空顶点团腿、F2 下落发丝与裙摆大幅向上翻飞（像降落伞般）、F3 伸脚准备着地。 |
| 27 | `combat/raw/block-high-raw.png` | 2 | `2×1` | **撑开阳伞** | 高防：站姿双手将**撑开的蕾丝阳伞**竖直举在身前向右挡住上半身（保持头部侧面与单眼不被完全遮死，略后仰）。F1 稳防、F2 受力微后震。 |

### Batch D：`combat` 9–16 防御/受击/倒地/轻重击（8 轨，**全用 `[VIEW_RIGHT_90]`**）

| # | 输出文件（相对 `assets/03-phase2/`） | 帧数 | 网格 | 道具 | 核心动作说明 |
|---:|---|---:|---|---|---|
| 28 | `combat/raw/block-low-raw.png` | 2 | `2×1` | **撑开阳伞** | 低防：低蹲姿将**撑开的蕾丝阳伞**斜向下罩护身前（挡低位攻击），脸侧与单眼仍清晰可辨。F1 稳防、F2 受力微沉。 |
| 29 | `combat/raw/hit-light-raw.png` | 3 | `3×1` | 收拢阳伞 | 轻受击（允许紧闭 `>` 眼或惊愕小口）：F1 头部/上身微后仰、F2 峰值受击发丝甩左、F3 晃动回稳。 |
| 30 | `combat/raw/hit-heavy-raw.png` | 4 | `2×2` | 收拢阳伞 | 重受击（紧闭痛眼）：F1 胸口凹缩后折、F2 大幅向后仰滑步（双脚微离地或拖行）、F3 发丝裙摆狂甩、F4 痛苦弯腰滞空/僵直。 |
| 31 | `combat/raw/knockdown-raw.png` | 5 | `3×2`（**空第 6 格**） | 收拢阳伞 | 击飞倒地全过程：F1 空中失衡仰飞、F2 水平后抛、F3 臀背接近落地、F4 砸地弹起小幅度、F5 平躺地面（裙发铺展、阳伞滑落身旁）。**留足左右宽边距防裁切**。 |
| 32 | `combat/raw/wakeup-raw.png` | 4 | `2×2` | 收拢阳伞 | 优雅起身：F1 撑地侧坐起、F2 单手撑伞借力起身、F3 半蹲提裙整理重心、F4 站稳回到战斗待机朝右。 |
| 33 | `combat/raw/ko-raw.png` | 6 | `3×2` | 收拢阳伞 | KO 倒地晕厥（允许螺旋/闭眼小昏厥表情，**不要画头顶旋转星星/鸟**）：F1–F3 踉跄后仰倒地、F4 砸地微弹、F5 彻底瘫软躺平、F6 安静躺平轻呼气定格。 |
| 34 | `combat/raw/atk-lp-raw.png` | 4 | `2×2` | 收拢阳伞 | 轻攻击（快刺/轻拍）：F1 微缩蓄力、F2 收拢阳伞尖端迅速向前平刺（短距）、F3 停顿延长、F4 快速收回。 |
| 35 | `combat/raw/atk-hp-raw.png` | 6 | `3×2` | **撑开阳伞** | 重攻击（阳伞大横扫！）：F1 双手把**撑开阳伞**拉至身后上方大幅蓄力、F2 转腰加速前挥、F3–F4 大幅向右前方横扫展开至极限（身体前弓）、F5 随惯性收势、F6 优雅回归战斗待机。无刀光。 |

### Batch E：`combat` 17–24 踢技/蹲攻/空攻/投技（8 轨，**全用 `[VIEW_RIGHT_90]`**）

| # | 输出文件（相对 `assets/03-phase2/`） | 帧数 | 网格 | 道具 | 核心动作说明 |
|---:|---|---:|---|---|---|
| 36 | `combat/raw/atk-lk-raw.png` | 4 | `2×2` | 收拢阳伞 | 轻踢（优雅前踢）：右手持收拢阳伞向后平衡，F1 提膝、F2 小巧黑玛丽珍鞋俐落向右前踢出（中低高度）、F3 收膝、F4 落地。 |
| 37 | `combat/raw/atk-hk-raw.png` | 6 | `3×2` | 收拢阳伞 | 重踢（优雅高回旋踢）：F1 转身蓄力、F2 甩发旋转提腿、F3–F4 向右高踢展开（裙摆白蕾丝随回旋张开，注意保持健康端庄遮挡）、F5 收腿落地稳身、F6 回待机。 |
| 38 | `combat/raw/atk-crouch-lk-raw.png` | 4 | `2×2` | 收拢阳伞 | 蹲姿轻踢：维持低蹲重心，F1 蓄力、F2 贴地前伸轻点低踢、F3 收回、F4 蹲稳。 |
| 39 | `combat/raw/atk-crouch-hk-raw.png` | 6 | `3×2` | 收拢阳伞 | 蹲姿重扫（低扫伞！）：低蹲转身把**收拢阳伞**贴近地面大幅度向右前方横扫扫腿！F1 后拉、F2 压低加速、F3–F4 阳伞贴地完全伸长前扫、F5–F6 收伞回蹲。 |
| 40 | `combat/raw/atk-air-p-raw.png` | 4 | `2×2` | 收拢阳伞 | 空中攻击（伞击）：完全悬空，F1 高举收拢阳伞、F2–F3 向右前下方斜刺/斜劈、F4 空中收伞恢复。 |
| 41 | `combat/raw/atk-air-k-raw.png` | 4 | `2×2` | 收拢阳伞 | 空中踢（飞踢）：完全悬空，F1 收腿蓄力、F2–F3 右腿斜向下飞踢伸直（左腿微曲、发丝向左飘）、F4 收腿。 |
| 42 | `combat/raw/throw-start-raw.png` | 3 | `3×1` | 收拢阳伞 | 投技起手：向前小步跨出，左手向前伸手试图抓取对方衣领/肩部（阳伞收在右侧腋下或左手后）。 |
| 43 | `combat/raw/throw-exec-raw.png` | 6 | `3×2` | 收拢阳伞 | 投技终结（阳伞挑飞/甩击）：F1 俯身发力、F2 借力转身将虚拟对手向右上方挑抛（**不要画第二个角色！只画主角自身发力动作**）、F3–F4 甩动发丝裙摆收势展开、F5–F6 优雅落稳。 |

### Batch F：`combat` 25–29 必杀技、超必杀与胜利（5 轨，**全用 `[VIEW_RIGHT_90]`**）

| # | 输出文件（相对 `assets/03-phase2/`） | 帧数 | 网格 | 道具 | 核心动作说明（**严禁画子弹/火焰/玫瑰特效/光晕！**） |
|---:|---|---:|---|---|---|
| 44 | `combat/raw/sp-projectile-raw.png` | 6 | `3×2` | 收拢阳伞 | 必杀·玫瑰魔法波：F1–F2 把收拢阳伞尖端拉至腰侧蓄势、F3 双手优雅向右前平推点出（法杖施法姿态，身体略前弓）、F4 维持点出释放后坐力+发丝左甩、F5–F6 优雅收伞回待机。**不要画玫瑰或光球！** |
| 45 | `combat/raw/sp-anti-air-raw.png` | 7 | `4×2`（**空第 8 格**） | **撑开阳伞** | 必杀·旋转阳伞升龙斩：F1 低蹲蓄力、F2–F3 持**撑开的蕾丝阳伞**向上猛烈腾跃升空并带动裙摆/长发高速旋拧、F4–F5 升至高点阳伞高举过头（纯姿态无火光）、F6–F7 下落优雅收势落地。 |
| 46 | `combat/raw/sp-rush-raw.png` | 6 | `3×2` | 收拢阳伞 | 必杀·优雅蕾丝突进：F1 低身蓄力、F2–F4 **水平持收拢阳伞如西洋刺剑般**笔直向右前方极速弓步穿刺滑行（发丝裙摆猫尾大幅水平甩向左后）、F5 急停缓冲、F6 收伞回待机。**不要画残影/速度线！** |
| 47 | `combat/raw/super-art-raw.png` | 8 | `4×2` | 撑开/收拢均可 | 超必杀·绯红玫瑰风暴绽放：F1 优雅收伞蓄力低头闭目、F2 猛然睁眼仰头张开双手、F3–F4 **撑开阳伞**高举旋转蓄势、F5–F6 大幅度向前挥开释放风暴姿态（裙摆发丝大翻飞极其华丽！）、F7 收势缓冲、F8 傲然落定。**不要画任何玫瑰/花瓣/光柱/法阵！** |
| 48 | `combat/raw/victory-raw.png` | 6 | `3×2` | 收拢阳伞 | 胜利动作·大小姐鞠躬致意（可允许闭眼微笑）：F1 轻收阳伞站直、F2 一手轻提右侧裙摆边缘、F3–F4 优雅屈膝行大小姐淑女礼（curtsy）并微颔首、F5 缓缓起身轻抬伞、F6 保持傲娇优雅站姿定格。 |

---

## 5. 给 Gemini Desktop 组装每条完整 Prompt 的标准公式

生成任意一轨时，请按以下顺序拼接成**完整独立英文 Prompt**（禁止删减角色描述或背景禁令）：

```text
[CHAR_STYLE]
+
[对应视角模块: VIEW_RIGHT_90 / VIEW_BACK / VIEW_FRONT 或斜向说明]
+
[BG_BLOCK（填入该轨准确的帧数与网格，例如 3x2、4x2、3x1、2x1、或空末格说明）]
+
[PROPS_AND_NEG（明确写明无道具 / 收拢阳伞 / 撑开阳伞 + 全部负向约束）]
+
[ANIMATION SPEC: 填入该轨编号对应的逐帧动作分解]
```

> **比例建议**：统一使用 **`16:9`** 画幅输出（`2×1`/`3×1` 横排、`2×2`/`3×2`/`4×2` 双排均最宽裕）；确保每张图**单独**生成，不要把多条轨塞进同一张大图里。

---

## 6. 交付清单 `handoff-log.json`（务必真实填写）

全部 48 轨落盘后，请在 `docs/pet-creation-guide/assets/03-phase2/handoff-log.json` 输出一份合法 UTF-8 JSON（我会原样审计后合并进正式 `docs/pet-creation-guide/log.json`）：

```json
{
  "source": "gemini-desktop",
  "completedAt": "YYYY-MM-DDTHH:MM+08:00",
  "totalTracksRequested": 48,
  "tracks": [
    {
      "sheet": "locomotion",
      "name": "crouch-walk",
      "frames": 6,
      "gridLayout": "3x2",
      "aspectRatio": "16:9",
      "prompt": "实际提交给生图工具的完整英文 Prompt（一字不漏）",
      "references": [
        "assets/01-ref/turnaround-ref-raw.png",
        "assets/00-original/ref-frames/ref-composite-white.png"
      ],
      "attempts": [
        {
          "attempt": 1,
          "rawImage": "assets/03-phase2/locomotion/raw/crouch-walk-raw.png",
          "status": "accepted",
          "notes": "目视自检结果（例如：严格90°单眼、低蹲70%、R1/R2步态明显交替、零阴影/水印）"
        }
      ]
    }
  ]
}
```

*(若有重试废稿，请在 `attempts` 数组中真实追加 `rejected` 条目并保留文件到 `rejected/`；切勿编造或漏记！)*

---

## 7. 完成后回传给原会话的验收提示

Gemini Desktop 完成并把文件落盘后，回到原会话直接发送：

> Gemini Desktop 已完成剩余 48 条动作轨生图并写入 `docs/pet-creation-guide/assets/03-phase2/` 与 `handoff-log.json`。请逐张审核所有原稿，不合格的列清单退回重绘；合格的全部跑通抠图、对齐、Contact Sheet 质检、`--palette-colors 256` 无损精确 WebP 打包、完整 v3 `pet.json`、`.codex-pet` 导出、`TestBuiltinNekoOjousamaBundle` 与 `phase-2-impl.md` §4 全量校验并更新 `log.json` 与 `README.md`。
