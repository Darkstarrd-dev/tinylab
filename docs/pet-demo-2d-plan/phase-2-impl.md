# Phase 2（M2）详细实施文档：Neko Ojousama v3 全形态 4 图集资产完结与打包

> **阶段定位**：在 Phase 1 审核 `PASS` 且用户目视确认视觉检查点后，严格锁定同一角色基准参考图与抠图/对齐管线，通过 `image-generator` 子代理批量完成剩余 3 张扩展图集（`sheets/locomotion.webp`、`sheets/social.webp`、`sheets/combat.webp`）的全部动作帧、质检修复、完整 v3 `pet.json` 编写与 WebP 合理压缩，产出供 Phase 3 内嵌的标准目录与可独立导入测试的 `.codex-pet` 安装包，并将全过程如实追加沉淀至 `docs/pet-creation-guide/log.json`。
>
> **前置条件**：**Phase 1 独立审核已 `PASS`（commit `cba54a3`）且用户已完成人工视觉检查点拍板（见下方 §1.1 锁定决策）**。开工前须先阅读 [`README.md`](README.md)、[`phase-1-impl.md`](phase-1-impl.md) 与 `docs/pet-creation-guide/log.json`。

---

## 1. 范围边界（严格执行）

### 1.1 Phase 1 视觉检查点已确认决策（Phase 2 强制执行）
1. **新侧向动作统一 90° 纯侧面单眼轮廓**：用户已确认沿用基准表 [`turnaround-ref-raw.png`](../pet-creation-guide/assets/01-ref/turnaround-ref-raw.png) **Pose #2 的 90° 纯侧面单眼风格**。Phase 2 生成的全部侧向轨（`locomotion` 横版蹲/走/瞄准/横版 STG 与 `combat` 全部朝右宽格轨）均须严格保持单眼纯侧面轮廓（严禁混入 3/4 双眼视角；原版 `sheets.base` 保持零改动）。
2. **`stg-vert-idle` 加强浮空感（不得直接复用 Phase 1 样本）**：Phase 1 的 `stg-vert-idle` 样本发丝/裙摆飘动幅度偏克制且双脚偏站姿，用户拍板在 Phase 2 **重新生成加强浮空版**：
   - 保持纯背影（零露脸）、清晰双耳/白绒球粉蝴蝶结/腰后蝴蝶结/猫尾与右侧收拢蕾丝阳伞（不遮挡剪影）；
   - 双脚必须呈现明显的**离地悬空/轻翘脚尖下垂姿态**（一眼区别于站立/走路的 `walk-up`）；
   - 长发、双侧粉白丝带、裙摆蕾丝需明显呈现**受上升气流托起向下翻飞的波浪动态**，4 帧之间有清晰的垂直悬浮呼吸位移与猫尾摇摆；
   - `stg-vert-left`、`stg-vert-right` 须沿用同等级的强浮空感并配合左右倾侧飞行角；
   - 重制过程与同 Phase 1 旧样本的对比原因必须如实追加记录到 `docs/pet-creation-guide/log.json`（保留 Phase 1 历史存档不覆盖）。
3. **沿用 Phase 1 已验收样本**：`crouch`（Row 0，4f，底边 `10px`）、`walk-up`（Row 7，6f，帧序 `[0,4,5,1,2,3]`，底边 `10px`）、`stg-side-idle`（Row 11，4f，居中浮空）可直接并入 `sheets.locomotion`，无需重复生成。

### In Scope（本阶段必须完成）
1. **完成全部 3 张新增图集的生成、抠图、脚底对齐与坏行修复**：
   - `sheets/locomotion.webp`（`192×208` 格，8 列，覆盖横版下蹲/蹲走/魂斗罗多向瞄准、ARPG 8 向移动与攻击、横版 STG 撑阳伞浮空与倾侧、竖版 STG 背影浮空与倾侧）；
   - `sheets/social.webp`（`192×208` 格，8 列，覆盖 `talk`、`happy`、`angry`、`shy`、`sleep` 5 条社交表情轨）；
   - `sheets/combat.webp`（`256×256` 宽格，8 列，全朝右绘制，覆盖完整 Tier 3 格斗 20+ 动作轨，体现哥特大小姐蕾丝阳伞近战 + 玫瑰魔法弹幕风格）。
   - 保留原版 `spritesheet.webp`（`192×208`，8×9）作为 `sheets.base` 零改动。
2. **Contact Sheet 全量视觉 QA 与坏行重绘**：
   - 为 `locomotion`、`social`、`combat` 各自输出完整棋盘格 Contact Sheet PNG，使用 `read_file` 逐张人工/模型目视审查：
     - 严禁存在地面阴影、残留洋红紫边、透明区域 RGB 残影、肢体切边、帧间体型剧烈跳变、角色发饰/洋装漂移；
     - 发现任何坏行或坏帧必须针对性调用 `image-generator` 重绘或编辑修复，并把失败与修复的真实记录写入 `docs/pet-creation-guide/log.json`（作为后续制作指南的核心干货）。
3. **编写完整 `schemaVersion: 3` `pet.json`**：
   - 完整定义 `sheets`（4 张）、`animations`（全部动作轨及 `frameDurationsMs`/`loop`/`next`/`label`/`tags`）、`triggers`、`locomotion`、`persona`（哥特猫耳大小姐性格、口癖与对话钩子）、`stats`（`shoto` 均衡数值）、`combat`（`archetype: "shoto"`、`pushbox`、站/蹲/空 `hurtbox`、`aiStyle`）、`skills[]`（完整轻重拳脚/蹲攻/空攻/投技 + 专属必杀：玫瑰魔法波 / 旋转阳伞升龙 / 优雅蕾丝突进 / 绯红玫瑰风暴超必杀）、`rpg`（基础 ARPG 预留数值）。
4. **WebP 零残影编码与双落盘验证（已对齐 Phase 1 审核 P1-1）**：
   - **禁止盲目使用有损 WebP**（Phase 1 审核实测：`quality=90` 有损块编码会在 `alpha==0` 像素重新引入上万个非零 RGB 像素，导致 Phase 2 P0-1 必败！）；
   - 统一通过 `python -B docs/pet-creation-guide/scripts/build_sheet.py assemble-sheet` 导出（**默认 `lossless=True, exact=True, method=6`**，并自动回读校验 `decodedBadTransparentRgb == 0`）；
   - 确保整个包 **4 张图集 + `pet.json` 总计目标 2–4 MiB（硬上限 ≤ 4.5 MiB）** 且肉眼观感清晰：
     - 原版 `spritesheet.webp`（`1.69 MiB`）保持零改动；其余 3 张无损精确 WebP 合计须控制在 `<= 2.8 MiB`；
     - 若总包逼近或超过 `4.5 MiB`，优先优化空白裁切/紧凑行数/色板减色（保留 `alpha==0` 为 `(0,0,0,0)` 后再无损精确 WebP 编码），**不得**私自改用 `--lossy` 破坏零 RGB 残影红线；
   - 落盘位置 1（供 Phase 3 `//go:embed`）：`web/static/pet/builtin/neko-ojousama/`（含 `pet.json`、`spritesheet.webp`、`sheets/locomotion.webp`、`sheets/social.webp`、`sheets/combat.webp`）；
   - 落盘位置 2（供用户与制作网页下载/导入验收）：打包为标准无压缩根目录结构 ZIP `docs/pet-creation-guide/assets/dist/neko-ojousama-v3.codex-pet`；
   - **自动化后端校验**：运行 Go 验证测试（调用 `internal/pet/Store.ImportBundleFromDir` 与 `ImportBundleFromZIP` 的临时目录回归测试，以及 `web/static/demo-fighter-lab-pack.js::validatePetBundle`），确保后端校验 0 错误、Fighter Lab 体检 0 Error！

### Out of Scope（本阶段严禁越界）
- **不要**删除 `builtin-tinylab.svg` / `builtin-neko.svg` 或修改 `internal/config/types.go` 的 `DefaultBuiltinID`（留待 Phase 3）。
- **不要**修改 `internal/api/pet/`、`web/static/settings/settings_pet.js`、`web/games/` 或 `web/static/assistant-demo.js`（留待 Phase 3–4）。
- **不要**编写 `docs/pet-creation-guide/index.html` 或 `.github/workflows/pages.yml`（留待 Phase 5）。
- **不要**往 `web/static/pet/builtin/neko-ojousama/` 里塞入任何 Contact Sheet 或生图原稿（过程资产只放在 `docs/pet-creation-guide/assets/`，绝不污染内嵌目录体积！）。

---

## 2. 完整动作轨清单（4 张图集精确排布）

### 2.1 `sheets.base`（`spritesheet.webp`，`192×208`，8×9，零改动沿用原版）
保留原 9 行：`idle`(0,6f)、`running-right`(1,8f)、`running-left`(2,8f)、`waving`(3,4f)、`jumping`(4,5f)、`failed`(5,8f)、`waiting`(6,6f)、`running`(7,6f)、`review`(8,6f)。

### 2.2 `sheets.locomotion`（`sheets/locomotion.webp`，`192×208`，8 列 × 14 行，总尺寸 `1536×2912`）

| Row | 动画名（连字符标准） | 帧数 | 循环 | 形态用途与姿态规范 |
|---:|---|---:|---|---|
| 0 | `crouch` | 4 | true | 横版平台 / 魂斗罗：复用 Phase 1 已验收样本（90° 纯侧面单眼朝右，底边 `10px`） |
| 1 | `crouch-walk` | 6 | true | 魂斗罗 / 潜行：压低重心的蹲行移动（90° 纯侧面单眼朝右） |
| 2 | `aim-right` | 4 | true | 魂斗罗：平举阳伞尖端瞄准发射玫瑰魔弹（90° 纯侧面单眼朝右） |
| 3 | `aim-up` | 4 | true | 魂斗罗：站姿将阳伞垂直向上指天瞄准（90° 纯侧面单眼朝右） |
| 4 | `aim-diag-up` | 4 | true | 魂斗罗：45° 斜向上举伞瞄准（90° 纯侧面单眼朝右） |
| 5 | `aim-diag-down` | 4 | true | 魂斗罗：45° 斜向下/空中俯射举伞瞄准（90° 纯侧面单眼朝右） |
| 6 | `crouch-shoot` | 4 | false (`next: "crouch"`) | 魂斗罗：蹲姿平举阳伞发射后坐力（90° 纯侧面单眼朝右） |
| 7 | `walk-up` | 6 | true | 俯视 ARPG / 等距：复用 Phase 1 已验收样本（**纯背影**，帧序 `[0,4,5,1,2,3]`，底边 `10px`） |
| 8 | `walk-down` | 6 | true | 俯视 ARPG / 等距：**纯正面**向下行走（交替迈步） |
| 9 | `walk-up-right` | 6 | true | 俯视 ARPG / 等距：右后斜向（45° 背侧）行走（左上靠引擎镜像） |
| 10 | `walk-down-right` | 6 | true | 俯视 ARPG / 等距：右前斜向（45° 正侧）行走（左下靠引擎镜像） |
| 11 | `stg-side-idle` | 4 | true | 横版 STG：复用 Phase 1 已验收样本（撑开蕾丝阳伞优雅悬空前倾，90° 纯侧面单眼恒朝右） |
| 12 | `stg-side-up` | 4 | true | 横版 STG：撑伞拉升爬坡姿态（90° 纯侧面单眼恒朝右，轻度抬头仰角） |
| 13 | `stg-side-down` | 4 | true | 横版 STG：撑伞俯冲下降姿态（90° 纯侧面单眼恒朝右，轻度低头俯角） |
| *(可合并至额外行或 18 行整表)* | | | | |

> **补充行（Row 14–18，共 19 行，总尺寸 `1536×3952`）**：
> - Row 14：`stg-vert-idle`（4f，loop）— 竖版 STG **纯背影强浮空版（Phase 2 重制，不复用 Phase 1 旧样本）**：双脚离地脚尖轻翘下垂、长发/丝带/裙摆受气流托起明显向下波浪翻飞、清晰上下呼吸位移与猫尾摇摆（恒朝上）
> - Row 15：`stg-vert-left`（4f，loop）— 竖版 STG 背影强浮空向左倾侧闪避（恒朝上）
> - Row 16：`stg-vert-right`（4f，loop）— 竖版 STG 背影强浮空向右倾侧闪避（恒朝上）
> - Row 17：`atk-up`（4f，`loop:false, next:"idle"`）— ARPG 背影向上挥伞攻击
> - Row 18：`atk-down`（4f，`loop:false, next:"idle"`）— ARPG 正面/向下挥伞攻击

*(注：若在实施过程中为优化 WebP 压缩与图像对齐调整了总行数，只要严格满足 `sheetHeight == rows * 208`、`sheetWidth == 8 * 192` 且 `pet.json` 与 `log.json` 完全一致即可。)*

### 2.3 `sheets.social`（`sheets/social.webp`，`192×208`，8 列 × 5 行，总尺寸 `1536×1040`）
- Row 0：`talk`（6f，loop）— 优雅交谈手势与口型微动
- Row 1：`happy`（6f，`loop:false, next:"idle"`）— 捂嘴轻笑/开心比心
- Row 2：`angry`（6f，`loop:false, next:"idle"`）— 鼓腮叉腰傲娇生气
- Row 3：`shy`（4f，`loop:false, next:"idle"`）— 红脸羞涩拉裙角
- Row 4：`sleep`（4f，loop）— 闭眼安详打盹轻呼吸

### 2.4 `sheets.combat`（`sheets/combat.webp`，`256×256` 宽格，8 列 × N 行，**全朝右 90° 纯侧面单眼轮廓绘制**）
覆盖 `PetFighter` / `PetBeatEmUp` / `Fighter Lab` 全部标准战斗动作（每帧脚底居中 `x=128`，底部留白 `10px`）：
1. 基础姿态：`fight-idle`(4f)、`walk-forward`(6f)、`walk-back`(6f)、`dash`(4f)、`backdash`(4f)、`jump-rise`(3f)、`jump-fall`(3f)
2. 防御受击：`block-high`(2f，撑阳伞高防)、`block-low`(2f，蹲持阳伞低防)、`hit-light`(3f)、`hit-heavy`(4f)、`knockdown`(5f)、`wakeup`(4f, `next:"fight-idle"`)、`ko`(6f, `loop:false`)
3. 普通技：`atk-lp`(4f，轻拍/短刺)、`atk-hp`(6f，阳伞大横扫)、`atk-lk`(4f，优雅前踢)、`atk-hk`(6f，回旋踢/重伞击)、`atk-crouch-lk`(4f)、`atk-crouch-hk`(6f，低扫伞)、`atk-air-p`(4f)、`atk-air-k`(4f)、`throw-start`(3f)、`throw-exec`(6f)
4. 必杀与胜利：`sp-projectile`(6f，点伞释放玫瑰魔法波)、`sp-anti-air`(7f，旋转阳伞升龙斩)、`sp-rush`(6f，持伞前冲穿刺)、`super-art`(8f，绯红玫瑰风暴绽放)、`victory`(6f，收伞优雅鞠躬致意)

*(全部 29 条格斗轨均可在 8×29 = `2048×7424` 单张 `combat.webp` 内完成，或按需要拆成 `combat-core` + `combat-moves` 两张宽格图集以降低单张分辨率与压缩损耗——后端支持多达 32 张图集，两张均须满足 `<= 64 MiB` 与总包 `<= 4.5 MiB`。)*

---

## 3. `pet.json` v3 完整数据要求

- 严格校验 `schemaVersion: 3`，UTF-8 无 BOM，体积 `<= 256 KiB`；
- `triggers` 覆盖常用桌面与社交触发键：`hover`、`drag.right`、`drag.left`、`social.talk`、`social.happy`、`social.angry`、`social.shy`、`idle.alt`、`combat.win`、`combat.taunt`；
- `locomotion` 严格按 [`README.md`](README.md) §2.2 完整填写；
- `persona` 体现 Neko Ojousama（高贵优雅又略带傲娇的猫耳大小姐，`defaultName: "Neko Ojousama"`）；
- `combat` 与 `skills[]` 完整定义且每个 skill 的 `animation` 必须真实存在于 `animations` 中（Fighter Lab 体检 0 Fallback Warning、0 Error），所有 `hitbox`/`hurtbox`/`pushbox` 符合脚底中心相对坐标（Y 向上为负）并与真实画面匹配。

---

## 4. 必须执行的验证命令

```powershell
# 1. 检查内嵌目录干净度与总体积（硬上限 <= 4.5 MiB，不得含 contact-sheet/raw 等非包文件）
Get-ChildItem -Recurse web/static/pet/builtin/neko-ojousama | Select-Object FullName, Length
$sum = (Get-ChildItem -Recurse -File web/static/pet/builtin/neko-ojousama | Measure-Object -Property Length -Sum).Sum
Write-Host ("Total bytes: {0} ({1:N2} MiB)" -f $sum, ($sum / 1MB))

# 2. 用 Go Store 真实导入目录与 ZIP 包，验证所有尺寸/魔数/帧界限/白名单零错误
go test -v -run TestBuiltinNekoOjousamaBundle ./internal/pet/...

# 3. 用 Fighter Lab 体检器（Node 无头）校验 .codex-pet 包 0 Error、0 缺失动画 Fallback
node -e "
const fs = require('fs');
const pack = require('./web/static/demo-fighter-lab-pack.js');
const petKit = require('./web/static/pet-kit');
const m = JSON.parse(fs.readFileSync('web/static/pet/builtin/neko-ojousama/pet.json','utf8'));
const p = petKit.Runtime.resolveCharacterProfile(m);
console.log('sheets:', Object.keys(m.sheets || {}), 'anims:', Object.keys(m.animations || {}).length, 'skills:', (p.skills||[]).length);
const report = pack.validatePetBundle ? pack.validatePetBundle(m, p) : null;
console.log('report:', JSON.stringify(report, null, 2));
"

# 4. 确认 log.json 结构合法且完整记录了 Phase 1 + Phase 2 全步骤
python -c "import json; d=json.load(open('docs/pet-creation-guide/log.json',encoding='utf-8')); print('total steps:', len(d['steps']))"
```

---

## 5. 强制文档同步与交接自检表

- 更新 `docs/pet-demo-2d-plan/README.md`：Phase 2 实施状态标为 `[x] 待独立审核`。
- 在 `internal/pet/pet_test.go` 新增 `TestBuiltinNekoOjousamaBundle`（验证 `web/static/pet/builtin/neko-ojousama` 可被 `Store.ImportBundleFromDir` 无错导入、所有扩展节均能经 `ReadManifestExtras` 完整读出）。
- **交接自检**：
  - [ ] `web/static/pet/builtin/neko-ojousama/` 仅含 `pet.json` 与 WebP 图集，总体积 `<= 4.5 MiB`（目标 2–4 MiB），且全部 WebP 为无损精确编码（解码后 `alpha==0` 非零 RGB 像素 == `0`）。
  - [ ] 全部新增侧向动作统一采用 90° 纯侧面单眼轮廓，`stg-vert-idle`（含 `stg-vert-left`/`stg-vert-right`）已重制加强浮空感并记录新旧对比。
  - [ ] `docs/pet-creation-guide/assets/dist/neko-ojousama-v3.codex-pet` 已生成且可被 `ImportBundleFromZIP` 无错导入。
  - [ ] 全部扩展图集均生成 Contact Sheet 并目视验收通过（无阴影/紫边/切边/RGB 残影）。
  - [ ] `pet.json` 包含全部 4 张 `sheets`、全量动作轨、`locomotion`、`persona`、`stats`、`combat`、`skills[]`、`rpg`，Fighter Lab 体检 0 Error。
  - [ ] `docs/pet-creation-guide/log.json` 如实记录全部生图/编辑 Prompt、规格、原稿、抠图对比及失败重绘记录。
  - [ ] 未提前删除旧内置 SVG 或修改 Settings/Demo 代码。
