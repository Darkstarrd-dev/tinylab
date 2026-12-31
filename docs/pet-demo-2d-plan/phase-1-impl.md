# Phase 1（M1）详细实施文档：`.codex-pet` v3 `locomotion` 协议升级 + Neko Ojousama 视觉基准检查点

> **阶段定位**：先落定协议与规范层（后端 `locomotion` 白名单、`pet-runtime.js` 全形态回退链与 `locomotion` 解析、`pet-authoring-skill.js` v3.1），再以现役 Tier 1 **Neko Ojousama** 原图为蓝本，通过 `image-generator` 子代理生成**多视角基准参考图 + 首批 `locomotion` 核心样本动作**，并用 Python 确定性抠图流水线生成 Contact Sheet 与首批真实过程日志，设立**人工视觉检查点**锁定画风与一致性，为 Phase 2 批量生图铺平道路。
>
> **前置条件**：无前置阶段（本阶段为首轮实施）。开工前须先阅读 [`README.md`](README.md) 与 `AGENTS.md`。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. **协议与后端白名单升级（`internal/pet/`）**：
   - `internal/pet/store.go`：`manifestExtraAllowlist` 新增 `"locomotion"` 顶层只读透传键；
   - `internal/pet/pet_test.go`：补充 `ReadManifestExtras` 透传 `locomotion` 及继续拦截未知顶层键的单元测试。
2. **零依赖 `pet-kit` 运行时扩展（`web/static/pet-kit/pet-runtime.js`）**：
   - `ANIMATION_FALLBACK_CHAINS` 补齐 2D 全形态连字符标准动作名回退链（`crouch-walk`、`aim-right`/`aim-up`/`aim-diag-up`/`aim-diag-down`/`crouch-shoot`、`walk-up-right`/`walk-down-right`/`walk-up-left`/`walk-down-left`、`atk-up`/`atk-down`、`stg-side-idle`/`stg-side-up`/`stg-side-down`、`stg-vert-idle`/`stg-vert-left`/`stg-vert-right`）；
   - `resolveCharacterProfile(manifest, overrides)` 规范化并保留 `profile.locomotion`（含 `supportedModes`、`defaultMode`、`facingPolicies`、`symmetricMirror`、`projectileStyle`）；
   - `web/pet-kit-core.test.js` 补充 `locomotion` 解析与新动作回退链测试，确认 `web/pet-kit-portable.test.js` 仍 100% 零宿主耦合通过。
3. **升级 Authoring Skill 文档（`web/static/pet/pet-authoring-skill.js` → `v3.1.0`）**：
   - 同步更新 `SKILL_VERSION = '3.1.0'` 与 `SKILL_MARKDOWN`：完整写入 `locomotion` schema、4 图集规范（`base`/`locomotion`/`social`/`combat`）、7+1 形态标准连字符动画名表、水平对称镜像规则、色键抠图与 Contact Sheet QA 流程、`Export/Import .codex-pet` 验证说明；
   - 更新 `web/desktop-pet.test.js` 中对 Skill 版本或章节关键字的断言（如有）。
4. **资产抠图/拼表/QA Python 工具脚本与原始素材留档**：
   - 在 `tools/pet-authoring/`（或 `docs/pet-creation-guide/scripts/`）编写确定性 Python（Pillow）工具脚本 `build_sheet.py`：支持去色键背景（`#FF00FF` / 指定色容差 + 边缘去紫边 + `alpha==0` RGB 清零）、按帧提取/脚底锚点居中对齐（水平居中 + 底部 10px 安全留白）、等分网格拼接、生成带行列标注与基准线的棋盘格 Contact Sheet PNG、输出每步统计报告 JSON；
   - 将原版 Tier 1 `Neko Ojousama` 的 `pet.json` 与 `spritesheet.webp`（位于 `C:\Tools\TinyLab\pets\custom\c9caf205-230b-4782-9c46-d8644344a7c1\`）原样备份存档至 `docs/pet-creation-guide/assets/00-original/`，并提取原始标准帧作为后续 `image-generator` 的唯一风格锚点参考图。
5. **首批视觉检查点资产生成（通过 `image-generator` 子代理）**：
   - **Step 1（角色基准参考表）**：以原版 `spritesheet.webp` 提取的正面 `idle` + 侧面 `running-right` 为参考图，调用 `image-generator` 生成 **Neko Ojousama 哥特大小姐四视角 + 道具基准表**（正面 / 右侧面 / 背面 / 手持蕾丝阳伞与玫瑰魔法特效），锁死黑长直猫耳、粉白玫瑰蝴蝶结发饰、深蓝黑蕾丝洋装、白长袜、猫尾及极简平涂赛璐璐线稿。
   - **Step 2（首批 `locomotion` 核心样本：4 条代表性动作轨）**：以原图 + 基准参考表为参照，生成以下 4 条跨形态代表样本并走完抠图 + 对齐 + Contact Sheet QA：
     1. `crouch`（横版下蹲，2–4 帧，`192×208`）
     2. `walk-up`（ARPG 纯背影向上行走，6 帧，`192×208`）
     3. `stg-side-idle`（横版 STG 撑蕾丝阳伞优雅浮空朝右，4 帧，`192×208`）
     4. `stg-vert-idle`（竖版 STG 背朝上浮空，4 帧，`192×208`）
   - **过程日志沉淀**：将 Step 0~2 每一次 `image-generator` 调用（含重试/修复）的**完整中文/英文 Prompt、参考图路径、输出原稿路径、规格尺寸、抠图前后图像、QA 检查结论**实时写入 `docs/pet-creation-guide/log.json`，并将首批 Contact Sheet PNG 展示给用户完成**人工视觉检查点确认**。

### Out of Scope（本阶段严禁越界）
- **不要**在未经用户目视确认首批样本之前，批量生成全部 3 张扩展图集（留待 Phase 2）。
- **不要**移除 `builtin-tinylab.svg` / `builtin-neko.svg` 或改动 `DefaultBuiltinID`（留待 Phase 3）。
- **不要**新增 `/api/pet/export/{id}`、`/api/pet/open-guide` 或改动 `settings_pet.js` 按钮（留待 Phase 3）。
- **不要**修改 `web/static/assistant-demo.js`（留待 Phase 4）。
- **不要**编写 `docs/pet-creation-guide/index.html` 最终网页界面或 `.github/workflows/pages.yml`（留待 Phase 5）。

---

## 2. 任务 1：后端 `locomotion` 白名单放行

### 2.1 `[MODIFY]` `internal/pet/store.go`
- 定位 `manifestExtraAllowlist`（当前约 L611-622），追加 `"locomotion"`：
  ```go
  var manifestExtraAllowlist = []string{
      "schemaVersion",
      "description",
      "locomotion",
      "persona",
      "stats",
      "combat",
      "skills",
      "puzzle",
      "rpg",
  }
  ```
- 确保 `ReadManifestExtras` 仍严格按白名单提取，不泄露未放行的未知键（例如 `hostPath`、`secret`）。

### 2.2 `[MODIFY]` `internal/pet/pet_test.go`
- 新增或扩展测试验证：当 `pet.json` 包含 `locomotion`（含 `supportedModes`、`facingPolicies`、`symmetricMirror`、`projectileStyle`）时，`ReadManifestExtras` 原样透传 `locomotion`，同时未知顶层键仍被过滤。

---

## 3. 任务 2：`pet-kit/pet-runtime.js` 协议扩展与回退链

### 3.1 `[MODIFY]` `web/static/pet-kit/pet-runtime.js`
1. **扩充 `ANIMATION_FALLBACK_CHAINS`**（当前约 L41-82），新增全部 2D 形态连字符标准动作回退链：
   - **横版平台/魂斗罗**：
     - `'crouch-walk': ['crouch', 'running-right', 'idle']`
     - `'aim-right': ['atk-hp', 'waving', 'idle']`
     - `'aim-up': ['aim-right', 'jumping', 'waving', 'idle']`
     - `'aim-diag-up': ['aim-up', 'aim-right', 'waving', 'idle']`
     - `'aim-diag-down': ['aim-right', 'crouch', 'waving', 'idle']`
     - `'crouch-shoot': ['crouch', 'aim-right', 'idle']`
   - **俯视 8 向 ARPG / 等距**：
     - `'walk-up': ['running-left', 'running-right', 'idle']`（保留）
     - `'walk-down': ['running-right', 'running-left', 'idle']`（保留）
     - `'walk-up-right': ['walk-up', 'running-right', 'idle']`
     - `'walk-down-right': ['walk-down', 'running-right', 'idle']`
     - `'walk-up-left': ['walk-up', 'running-left', 'idle']`
     - `'walk-down-left': ['walk-down', 'running-left', 'idle']`
     - `'atk-up': ['atk-hp', 'waving', 'idle']`
     - `'atk-down': ['atk-hp', 'waving', 'idle']`
   - **横版 / 竖版 STG**：
     - `'stg-side-idle': ['jumping', 'fight-idle', 'idle']`
     - `'stg-side-up': ['stg-side-idle', 'jumping', 'idle']`
     - `'stg-side-down': ['stg-side-idle', 'crouch', 'idle']`
     - `'stg-vert-idle': ['walk-up', 'jumping', 'idle']`
     - `'stg-vert-left': ['stg-vert-idle', 'walk-up', 'idle']`
     - `'stg-vert-right': ['stg-vert-idle', 'walk-up', 'idle']`
   - **可选扩展待机与关卡机关预留（首版不强制绘制，供未来包平滑扩展）**：
     - `'idle-up': ['walk-up', 'idle']`
     - `'idle-down': ['idle']`
     - `'idle-right': ['fight-idle', 'idle']`
     - `'climb': ['walk-up', 'jumping', 'idle']`
     - `'swim': ['stg-side-idle', 'running-right', 'idle']`
2. **规范化 `resolveCharacterProfile(manifest, overrides)`**：
   - 新增辅助函数 `normalizeLocomotion(raw)`：将 `manifest.locomotion` 深度清洗为稳定结构（缺失时返回 `null` 或合理默认映射），确保数组元素去重裁剪、布尔与字符串类型安全、防止原型污染。
   - 在返回对象中挂出 `locomotion` 字段（与 `persona`/`stats`/`combat`/`skills`/`puzzle`/`rpg` 平级）。
3. **测试补充**：在 `web/pet-kit-core.test.js` 中验证 `resolveCharacterProfile` 正确解析 `locomotion`、所有新增动作轨在缺失时正确命中回退链且 `isFallback === true`，在存在时 `isFallback === false`。

---

## 4. 任务 3：升级 `pet-authoring-skill.js`（v3.1.0）

### 4.1 `[MODIFY]` `web/static/pet/pet-authoring-skill.js`
- `SKILL_VERSION` 从 `'3.0.0'` 升级为 `'3.1.0'`。
- 在 `SKILL_MARKDOWN` 中系统补充并对齐：
  1. **§2.2 扩展为 2D 全形态标准动画表**：明确 `sheets.locomotion`（`192×208`）涵盖的四类形态（横版蹲/射、8 向 ARPG、横版 STG、竖版 STG）、连字符命名规范与水平对称镜像约定；
  2. **§4.1 & §4.2 补齐 `locomotion` 顶层节完整 JSON 示例与字段说明**（`supportedModes`、`defaultMode`、`facingPolicies`、`symmetricMirror`、`projectileStyle`）；
  3. **§3 & §6 强化 AI 生图与质检红线**：明确四视角基准参考图锁定流程、纯平洋红 `#FF00FF` 色键抠图与去紫边、`alpha == 0` RGB 清零、脚底基线对齐公式、以及 Contact Sheet 逐行验收返工标准；
  4. 提及在 TinyLab `Settings → Desktop Pet` 中可直接导出内置 `Neko Ojousama v3` 作为完整 `.codex-pet` 参考模板，并可对照 `Show Pet Creation Guide` 查看完整实作案例。

---

## 5. 任务 4：Python 确定性图像管线 + 基准图与首批样本生成（视觉检查点）

### 5.1 `[NEW]` `docs/pet-creation-guide/scripts/build_sheet.py`
使用 Python 3 + Pillow 编写纯确定性、可重复运行的 CLI 工具（供 Phase 1–2 复用，并记录在制作指南中）：
- `extract-ref`：从原始 `spritesheet.webp` 切出清晰的单帧参考图（正面 `idle[0]`、右侧跑 `running-right[0..2]`、跳跃 `jumping[2]`）用于喂给 `image-generator`。
- `chroma-key`：对 `image-generator` 产出的纯色背景图执行色键抠图（支持 `#FF00FF` 洋红或自动采样四角背景色、HSV/距离阈值、边界羽化去溢色、强清 `alpha==0` 像素为 `(0,0,0,0)`、移除孤立噪点），同时输出透明 PNG 与抠图前后左右对比图（供制作网页展示）。
- `pack-row` / `assemble-sheet`：按角色有效像素包围盒等比缩放至目标帧安全区（保留底部 10px 脚底留白 + 顶部/左右安全边距，统一视觉身高比例，防止相邻动作忽大忽小），拼入标准 `192×208` 或 `256×256` 网格，严格保证 `sheetWidth % frameW == 0 && sheetHeight % frameH == 0`。
- `contact-sheet`：生成带棋盘格背景、红/青像素网格线、脚底基准线、行号与动作名标签的 Contact Sheet PNG，并打印每格透明边界检查报告（是否有触边裁剪、是否有未清零残影像素）。

### 5.2 `[NEW]` 原始素材留档与过程日志初始化
- 复制 `C:\Tools\TinyLab\pets\custom\c9caf205-230b-4782-9c46-d8644344a7c1\{pet.json,spritesheet.webp}` 至 `docs/pet-creation-guide/assets/00-original/`。
- 创建 `docs/pet-creation-guide/log.json`，定义标准步骤日志结构：
  ```json
  {
    "project": "Neko Ojousama v3",
    "basePetId": "neko-ojousama",
    "schemaVersion": 3,
    "steps": [
      {
        "stepId": "step-01-turnaround-ref",
        "phase": 1,
        "title": "...",
        "purpose": "...",
        "tool": "image-generator",
        "prompt": "完整生图/编辑提示词（一字不漏）",
        "references": ["assets/00-original/..."],
        "spec": { "cellSize": "192x208", "frames": 4, "bgKey": "#FF00FF" },
        "attempts": [
          {
            "attempt": 1,
            "rawImage": "assets/01-ref/...",
            "processedImage": "assets/01-ref/...",
            "status": "accepted | rejected",
            "qaNotes": "真实质检评价或失败原因"
          }
        ]
      }
    ]
  }
  ```

### 5.3 调用 `image-generator` 子代理完成首批视觉检查点资产
1. **基准参考表**（`docs/pet-creation-guide/assets/01-ref/`）：生成哥特大小姐四视角（正面、右侧面、纯背面、手持黑蕾丝粉玫瑰阳伞）参考图，用 `read_file` 亲自目视核验发饰/裙摆/比例与原图高度一致。
2. **首批 4 条代表样本**（`docs/pet-creation-guide/assets/02-phase1-sample/`）：
   - `crouch`（蹲姿）
   - `walk-up`（背影向上行走）
   - `stg-side-idle`（横版 STG 撑蕾丝阳伞浮空朝右）
   - `stg-vert-idle`（竖版 STG 背朝上浮空）
3. 全部走完 `chroma-key` → `pack-row` → `contact-sheet`，生成 **`docs/pet-creation-guide/assets/02-phase1-sample/contact-sheet-phase1.png`**，并在回复中明确呈现给用户做视觉风格确认。

---

## 6. 必须执行的验证命令

```powershell
# 1. Go 编译与测试
go build ./...
go test -race ./internal/pet/... ./internal/api/pet/...

# 2. JS 回归与可移植性测试
node web/pet-kit-core.test.js
node web/pet-kit-portable.test.js
node web/desktop-pet.test.js

# 3. Python 管线产物校验（确认 Contact Sheet 存在、透明通道与网格整除、log.json 为合法 JSON）
python -c "import json; d=json.load(open('docs/pet-creation-guide/log.json',encoding='utf-8')); assert len(d['steps'])>=2; print('steps:', len(d['steps']))"
```

---

## 7. 强制文档同步与交接自检表

- 更新 `docs/pet-demo-2d-plan/README.md`：Phase 1 实施状态标为 `[x] 待独立审核 + 人工目视确认`。
- 如 `PROJECT_MAP.md` 中涉及 `internal/pet/store.go` 白名单说明或 `pet-authoring-skill.js` 版本，同步刷新并追加流水至 `docs/changelog/PROJECT_MAP.md`。
- **交接自检**：
  - [ ] `internal/pet/store.go` 白名单已加入 `locomotion` 且单测通过。
  - [ ] `web/static/pet-kit/pet-runtime.js` 已解析 `locomotion` 并补齐全部 2D 形态回退链，`pet-kit-portable.test.js` 零耦合通过。
  - [ ] `web/static/pet/pet-authoring-skill.js` 已升级至 `v3.1.0`。
  - [ ] 原版 `Neko Ojousama` 已备份至 `docs/pet-creation-guide/assets/00-original/`。
  - [ ] 四视角基准参考图 + 首批 4 条样本均经 `image-generator` 真实生成、Python 抠图无残影/无触边，Contact Sheet 已生成且已如实记入 `log.json`。
  - [ ] 未提前执行 Phase 2–5 任何越界代码或批量生图。
