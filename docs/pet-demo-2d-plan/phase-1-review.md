# Phase 1（M1）独立审核要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 1（`.codex-pet` v3 `locomotion` 协议升级 + `pet-runtime`/`authoring-skill` v3.1 + Neko Ojousama 基准参考图与首批样本视觉检查点）。重点把关：**后端白名单精准放行且不破防、`pet-kit` 零耦合铁律、Authoring Skill 完整性、Python 抠图管线确定性（零洋红紫边/零透明像素 RGB 残影）、以及首批样本 Contact Sheet 的真实图像质量与风格一致性**。任意 P0 失败即判 `FAIL`；即使技术项全过，也须提示等待用户对 Contact Sheet 的人工目视确认后再放行 Phase 2。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git status` 与 `git diff --stat` 确认改动严格限定于：`internal/pet/store.go`、`internal/pet/pet_test.go`、`web/static/pet-kit/pet-runtime.js`、`web/pet-kit-core.test.js`、`web/static/pet/pet-authoring-skill.js`、`web/desktop-pet.test.js`（如有）、`docs/pet-creation-guide/{scripts,assets,log.json}` 及对应文档。
- [ ] **未越界**：未提前批量生成完整 3 张扩展图集，未删除 `builtin-tinylab.svg`/`builtin-neko.svg`，未改动 `settings_pet.js`、`assistant-demo.js` 或编写 `docs/pet-creation-guide/index.html`。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：后端白名单安全边界与单元测试
亲自执行：
```powershell
go build ./...
go test -race -v ./internal/pet/... ./internal/api/pet/...
```
并逐行审查 `internal/pet/store.go`：
- [ ] `manifestExtraAllowlist` 精确包含 `"locomotion"`，未放开任意未知顶层键透传。
- [ ] `internal/pet/pet_test.go` 存在针对 `locomotion` 透传 + 未知键拦截的双重断言且全部 PASS。

### P0-2：`pet-kit` 零耦合与回退链正确性
亲自执行：
```powershell
node web/pet-kit-core.test.js
node web/pet-kit-portable.test.js
node web/desktop-pet.test.js
```
逐行审查 `web/static/pet-kit/pet-runtime.js`：
- [ ] `resolveCharacterProfile` 正确解析并安全清洗 `locomotion`（不产生原型污染，缺省时不抛错）。
- [ ] `ANIMATION_FALLBACK_CHAINS` 覆盖全部 2D 形态连字符标准动作名（`crouch-walk`、`aim-*`、`walk-up-right`/`walk-down-right`、`atk-up`/`atk-down`、`stg-side-*`、`stg-vert-*`）及可选预留轨（`idle-up`/`idle-down`/`idle-right`/`climb`/`swim`），且所有回退目标最终都能收敛到有效动作轨，无环路。
- [ ] `web/pet-kit-portable.test.js` 100% PASS，无任何 TinyLab 宿主全局或 `/api/` 引用。

### P0-3：原始素材备份、首批生成图像与 Contact Sheet 零信任像素核验
**必须亲自执行脚本并用 `read_file` 目视检查图像**：
```powershell
Test-Path docs/pet-creation-guide/assets/00-original/spritesheet.webp
Test-Path docs/pet-creation-guide/assets/00-original/pet.json
Test-Path docs/pet-creation-guide/assets/02-phase1-sample/contact-sheet-phase1.png
python -c "
import json, os
from PIL import Image
log = json.load(open('docs/pet-creation-guide/log.json', encoding='utf-8'))
steps = log.get('steps', [])
assert len(steps) >= 2, 'Expected at least 2 steps (ref + samples)'
for s in steps:
    assert s.get('prompt', '').strip(), f'Missing prompt in {s.get(\"stepId\")}'
    assert s.get('attempts'), f'Missing attempts in {s.get(\"stepId\")}'
    for a in s['attempts']:
        for k in ('rawImage', 'processedImage'):
            p = a.get(k)
            if p:
                full = os.path.join('docs/pet-creation-guide', p)
                assert os.path.exists(full), f'Missing image: {full}'
        if a.get('status') == 'accepted' and a.get('processedImage'):
            img = Image.open(os.path.join('docs/pet-creation-guide', a['processedImage'])).convert('RGBA')
            px = list(img.getdata())
            bad_rgb = sum(1 for r,g,b,al in px if al == 0 and (r or g or b))
            assert bad_rgb == 0, f'Non-zero RGB in transparent pixels ({bad_rgb}): {a[\"processedImage\"]}'
print('Phase 1 pixel & log verification PASS! steps=', len(steps))
"
```
同时调用 `read_file` 打开 `docs/pet-creation-guide/assets/01-ref/` 的基准图与 `docs/pet-creation-guide/assets/02-phase1-sample/contact-sheet-phase1.png` 亲自目视核验：
- [ ] 画风与原版 `Neko Ojousama` 一致（黑长直猫耳、粉白玫瑰蝴蝶结、深蓝黑蕾丝洋装、白长袜、极简平涂赛璐璐风）。
- [ ] 4 条代表样本（`crouch`、`walk-up`、`stg-side-idle`、`stg-vert-idle`）均无地面阴影、无洋红紫边、无文字/网格残留、无肢体越界切边，脚底基线稳定。
- [ ] `log.json` 中记录了完整真实 Prompt、参考图路径与实际 attempt 状态（无占位符或空字符串）。

---

## 3. P1 质量与同步核对项

- [ ] `web/static/pet/pet-authoring-skill.js` 已升级至 `v3.1.0`，清晰覆盖 `locomotion` 规范、4 图集分工、连字符命名、抠图红线与 Contact Sheet QA。
- [ ] `docs/pet-creation-guide/scripts/build_sheet.py` 代码整洁、命令行参数可复现运行，无硬编码绝对路径。
- [ ] `docs/pet-demo-2d-plan/README.md` 与 `PROJECT_MAP.md`（若触及）已按规范同步。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 1（M1）独立审核报告

- **审核结论**：`PASS` / `FAIL`（注：代码与样本技术审核 PASS 后，仍需用户目视确认 Contact Sheet 视觉检查点再进入 Phase 2）
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| Go 编译与 `internal/pet` `-race` 测试 | PASS/FAIL | |
| `pet-kit-core` / `pet-kit-portable` / `desktop-pet` 测试 | PASS/FAIL | |
| `log.json` 完整性与透明像素 `alpha==0` RGB 清零扫描 | PASS/FAIL | |
| 基准参考图与首批 Contact Sheet 目视画风与一致性核验 | PASS/FAIL | |
| `pet-authoring-skill.js` v3.1.0 规范完整性 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → 请用户目视确认 `docs/pet-creation-guide/assets/02-phase1-sample/contact-sheet-phase1.png`；确认通过并更新 `README.md` Phase 1 为 `PASS` 后，允许开启 Phase 2 实施对话。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
