# Phase 2（M2）独立审核要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 2（Neko Ojousama v3 全形态 4 图集资产完结、完整 v3 `pet.json`、WebP 合理压缩与 `.codex-pet` 打包）。重点把关：**4 张图集像素质量与透明通道清零、网格整除与脚底对齐、内嵌目录干净度与 ≤ 4.5 MiB 体积红线、Go `Store.ImportBundleFromDir`/`ImportBundleFromZIP` 真实导入 0 错误、Fighter Lab 体检 0 Error / 0 关键动作 Fallback、以及 `log.json` 真实完整无伪造**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 3。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git status` 与 `git diff --stat` 确认改动限定于：`web/static/pet/builtin/neko-ojousama/`、`docs/pet-creation-guide/{assets,log.json,scripts}`、`internal/pet/pet_test.go`（新增真实 bundle 导入测试）及 `docs/pet-demo-2d-plan/README.md`。
- [ ] **未越界**：未删除 `builtin-tinylab.svg`/`builtin-neko.svg`，未修改 `internal/config/`、`internal/api/pet/`、`settings_pet.js`、`assistant-demo.js` 或编写网页 HTML。
- [ ] `web/static/pet/builtin/neko-ojousama/` 内**严禁混入** Contact Sheet、raw 原稿、脚本或临时文件（仅允许 `pet.json` 与声明的 `.webp` 图集）。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：内嵌目录干净度、体积红线（≤ 4.5 MiB）与像素/网格/透明通道自动化校验
亲自执行：
```powershell
python -c "
import json, os
from PIL import Image

root = 'web/static/pet/builtin/neko-ojousama'
manifest_path = os.path.join(root, 'pet.json')
assert os.path.exists(manifest_path), 'pet.json missing'
raw_bytes = os.path.getsize(manifest_path)
assert raw_bytes <= 256 * 1024, f'pet.json too large: {raw_bytes}'

m = json.load(open(manifest_path, encoding='utf-8'))
assert m.get('schemaVersion') == 3, 'schemaVersion must be 3'
for sec in ('sheets', 'animations', 'triggers', 'locomotion', 'persona', 'stats', 'combat', 'skills'):
    assert m.get(sec), f'Missing required v3 section: {sec}'

declared_files = {'pet.json'}
for sk, sh in m['sheets'].items():
    rel = sh.get('path') or sh.get('spritesheetPath')
    declared_files.add(rel.replace('\\\\', '/'))
    full = os.path.join(root, rel)
    assert os.path.exists(full), f'Missing sheet file: {full}'
    img = Image.open(full).convert('RGBA')
    fw, fh = sh['frame']['width'], sh['frame']['height']
    assert img.width % fw == 0 and img.height % fh == 0, f'{sk}: {img.size} not divisible by {fw}x{fh}'
    cols, rows = img.width // fw, img.height // fh
    px = img.getdata()
    # 检查完全透明像素是否有非零 RGB 残影
    bad = sum(1 for r,g,b,a in px if a == 0 and (r or g or b))
    assert bad == 0, f'{sk}: {bad} transparent pixels have non-zero RGB residue'
    print(f'Sheet {sk}: {img.size} ({cols}x{rows} of {fw}x{fh}), {os.path.getsize(full)/1024:.1f} KiB - OK')

# 检查目录内无任何未声明垃圾文件 + 总体积 <= 4.5 MiB
actual_files = set()
total = 0
for dp, _, fns in os.walk(root):
    for fn in fns:
        fp = os.path.join(dp, fn)
        rel = os.path.relpath(fp, root).replace('\\\\', '/')
        actual_files.add(rel)
        total += os.path.getsize(fp)
extra = actual_files - declared_files
assert not extra, f'Unexpected extra files in embed dir: {extra}'
assert total <= int(4.5 * 1024 * 1024), f'Total embed size exceeds 4.5 MiB: {total/(1024*1024):.2f} MiB'
print(f'Total embed bundle size: {total/(1024*1024):.2f} MiB - PASS')
"
```
- **通过标准**：脚本 0 断言失败、无额外垃圾文件、全部图集整除网格且透明区 RGB 残影为 0、总体积 `<= 4.5 MiB`。

### P0-2：Go 真实后端导入校验（目录 + `.codex-pet` ZIP）与 Fighter Lab 体检零错误
亲自执行：
```powershell
go test -race -v -run TestBuiltinNekoOjousamaBundle ./internal/pet/...
node -e "
const fs = require('fs');
const pack = require('./web/static/demo-fighter-lab-pack.js');
const petKit = require('./web/static/pet-kit');
const m = JSON.parse(fs.readFileSync('web/static/pet/builtin/neko-ojousama/pet.json','utf8'));
const p = petKit.Runtime.resolveCharacterProfile(m);
// 检查每个 skill 的 animation 均直接存在于 animations 中（无 Fallback 缺失）
for (const sk of p.skills) {
  const spec = petKit.Runtime.getAnimationSpec(p, sk.animation);
  if (!spec || spec.isFallback) {
    throw new Error('Skill ' + sk.id + ' animation ' + sk.animation + ' fell back!');
  }
}
// 检查 2D 全形态关键动作轨全部直接存在（无 Fallback）
const required2D = [
  'idle', 'running-right', 'running-left', 'jumping',
  'crouch', 'crouch-walk', 'aim-right', 'aim-up', 'aim-diag-up', 'aim-diag-down', 'crouch-shoot',
  'walk-up', 'walk-down', 'walk-up-right', 'walk-down-right', 'atk-up', 'atk-down',
  'stg-side-idle', 'stg-side-up', 'stg-side-down', 'stg-vert-idle', 'stg-vert-left', 'stg-vert-right',
  'talk', 'happy', 'angry', 'shy', 'sleep'
];
for (const name of required2D) {
  const spec = petKit.Runtime.getAnimationSpec(p, name);
  if (!spec || spec.isFallback) {
    throw new Error('Required 2D/social animation missing: ' + name);
  }
}
const dims = {};
for (const [sk, sh] of Object.entries(m.sheets || {})) {
  const rel = sh.path || sh.spritesheetPath;
  const full = require('path').join('web/static/pet/builtin/neko-ojousama', rel);
  dims[sk] = { width: sh.columns * sh.frame.width, height: sh.rows * sh.frame.height, bytes: fs.statSync(full).size };
}
const rawLen = fs.statSync('web/static/pet/builtin/neko-ojousama/pet.json').size;
const report = pack.validatePetBundle(m, dims, rawLen, petKit.Runtime);
const errs = (report && report.errors) || [];
if (errs.length > 0) throw new Error('validatePetBundle errors: ' + JSON.stringify(errs));
console.log('ALL skills & 2D animations verified direct-hit, 0 errors!');
"
```
- **通过标准**：Go `ImportBundleFromDir` 与 `ImportBundleFromZIP` 均 PASS，全部 `skills[]` 与 28 条核心 2D/社交动作轨均为直接命中（`isFallback === false`），`validatePetBundle` 0 Error。

### P0-3：全图集 Contact Sheet 亲自目视审查与过程日志核查
- **必须调用 `read_file`** 亲自查看 `locomotion`、`social`、`combat` 全部 Contact Sheet PNG：
  - [ ] 角色五官、黑长直猫耳、粉玫瑰蝴蝶结发饰、深蓝黑哥特洋装、蕾丝阳伞在全部图集间保持风格统一，无明显画风突变或崩坏。
  - [ ] 全部动作无地面阴影、无洋红紫边残留、无肢体越界裁切、无文字/数字水印；`combat` 全行严格朝右且脚底居中。
  - [ ] `docs/pet-creation-guide/assets/dist/neko-ojousama-v3.codex-pet` 存在且与内嵌目录一致。
  - [ ] `docs/pet-creation-guide/log.json` 完整记录所有生成/编辑步骤的 Prompt、参考图、原稿、抠图结果与真实失败修复尝试，引用的所有路径均真实存在。

---

## 3. P1 质量核对项

- [ ] `skills[]` 帧数据（`startup + active + recovery`）与对应动画帧数协调，判定框坐标（Y 向上为负）合理，无过大/倒置/越界框。
- [ ] `persona` 文案契合哥特猫耳大小姐人设，字符长度符合 `pet-authoring-skill.js` 上限（`defaultName <= 24`、`systemPrompt <= 1500`、`catchphrases <= 8`）。
- [ ] `docs/pet-demo-2d-plan/README.md` Phase 2 状态同步正确。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 2（M2）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| 内嵌目录干净度、网格整除、RGB 清零与 `<= 4.5 MiB` 体积 | PASS/FAIL | （填实际 MiB 与各 sheet 尺寸） |
| Go `ImportBundleFromDir` & `ImportBundleFromZIP` 校验 | PASS/FAIL | |
| 全部 `skills[]` & 28 条核心 2D 动作直命中 + Fighter Lab 体检 | PASS/FAIL | |
| `locomotion` / `social` / `combat` Contact Sheet 目视核验 | PASS/FAIL | |
| `log.json` 全过程步骤与资产链路核查 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M2 闭环！更新 `docs/pet-demo-2d-plan/README.md` Phase 2 为 `PASS` 后允许开启 Phase 3 实施对话。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
