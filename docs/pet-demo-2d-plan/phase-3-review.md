# Phase 3（M3）独立审核要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 3（移除旧 2 SVG、将 `Neko Ojousama v3` 切换为唯一默认 Built-in、旧配置迁移、新增 `Export .codex-pet` 与 `Show Pet Creation Guide` 按钮及全站/多角色游戏适配）。重点把关：**旧 SVG 彻底清零、旧配置无损迁移、导出→再导入 100% 闭环及路径安全、`POST /api/pet/open-guide` 防开放重定向/命令注入红线、以及全变体编译与全量测试全绿**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 4。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git status` 与 `git diff --stat` 确认改动聚焦于 Phase 3 范围：`web/static/pet/builtin-{tinylab,neko}.svg` 删除、`internal/config/`、`internal/pet/`、`internal/api/pet/`、`internal/app/app.go`、`internal/feature/feature.go`、`web/static/settings/settings_pet.js`、`web/static/pet/{pet-engine,pet-overlay,pet-chat}.js`、`web/games/{PetFighter,PetBeatEmUp}/`、`web/static/demo-fighter-lab*.js`、`web/static/i18n.js` 及测试与文档。
- [ ] **未越界**：未提前在 `web/static/assistant-demo.js` 中编写 Phase 4 的 7+1 形态引擎，未提前编写 Phase 5 的 `docs/pet-creation-guide/index.html` 或 `.github/workflows/pages.yml`。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：旧默认 SVG 彻底清除与配置迁移验证
亲自执行：
```powershell
Test-Path web/static/pet/builtin-tinylab.svg
Test-Path web/static/pet/builtin-neko.svg
git grep -n "builtin-tinylab\.svg\|builtin-neko\.svg" -- internal/ web/
```
- **通过标准**：
  - 两个 `Test-Path` 均为 `False`；
  - `git grep` 在 `internal/` 和 `web/` 中严格 **0 命中**；
  - 审查 `internal/config/defaults.go`：旧 YAML 中配置 `builtin-tinylab` 或 `builtin-neko`（含顶层 `pet.petId` 与 `pet.instances[].petId`）均自动静默迁移为 `builtin-neko-ojousama`。

### P0-2：全变体编译与全量 Go / JS 回归测试
亲自执行：
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/config/... ./internal/pet/... ./internal/api/pet/... ./internal/feature/... ./internal/harness/...
node web/desktop-pet.test.js
node web/assistant-demo.test.js
node web/demo-games.test.js
node web/fighter-lab-pack.test.js
node web/fighter-lab-editor.test.js
node web/fighter-lab.test.js
node web/pet-kit-core.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-portable.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js
node web/tools/i18n-lint.mjs
```
- **通过标准**：全部编译、竞态测试、JS 单测与 `i18n-lint` 100% PASS。

### P0-3：`GET /api/pet/export/{id}` 安全审计与导出→再导入闭环核查
逐行审查 `internal/api/pet/handler.go` 与 `internal/api/pet/handler_test.go`：
- [ ] 路由挂载在 `authMW` 鉴权组内；
- [ ] 对 `id` 严格校验（仅允许 `config.DefaultBuiltinID` 或合法 UUIDv4），拒绝 `..`、斜杠、空串与非法 ID（返回 400/404）；
- [ ] 读取自定义磁盘文件时复用安全路径校验与禁符号链接守卫；
- [ ] 导出 ZIP 中所有条目的路径均为干净的相对路径（无绝对路径、无盘符、无 `..`），并且多图集自定义包会把 staged 文件还原映射回 `pet.json` 声明的相对路径（如 `sheets/combat.webp`）；
- [ ] 单元测试确实把 **内置默认导出 ZIP**、**自定义多图集导出 ZIP**、**自定义单图导出 ZIP** 三者的响应字节流直接重新喂入 `Store.ImportBundleFromZIP` 并断言全部导入成功！

### P0-4：`POST /api/pet/open-guide` 安全红线与 Settings UI 接线核查
逐行审查 `internal/api/pet/handler.go` 与 `web/static/settings/settings_pet.js`：
- [ ] `POST /api/pet/open-guide` 位于 `authMW` 组内，**绝不读取或拼接请求体/查询参数中的任意 URL**，只打开硬编码常量 `https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`；
- [ ] `settings_pet.js` 中 `Export .codex-pet` 按钮位于 `Import .codex-pet Folder` 旁，下载当前选中 Pet 并正确释放 Blob URL；`Show Pet Creation Guide` 按钮调用 `/api/pet/open-guide` 且有降级；`Copy Pet Creation Skill` 仍正常工作；
- [ ] `GET /api/pet/assets/builtin-neko-ojousama/{fileName}` 严格校验白名单文件名，拒绝路径穿越（例如 `../` 或任意未声明文件返回 400/404）。

### P0-5：全站消费端与多角色游戏异色变体核查
审查 `web/static/pet/{pet-engine,pet-overlay,pet-chat}.js`、`web/games/{PetFighter,PetBeatEmUp}/main.js`、`web/static/demo-fighter-lab*.js`：
- [ ] `builtin-neko-ojousama` 在桌面宠、悬浮对话窗头像、设置动画预览、`PetFighter`、`PetBeatEmUp`、`Fighter Lab` 中均能完整加载多图集且无 404；
- [ ] 在仅有默认 Pet 时，`PetFighter` / `PetBeatEmUp` / `Fighter Lab` 仍可正常区分 P1/P2 或敌方（同素材异色镜像变体 + `shoto`/`rushdown`/`heavy` 原型切换），不因移除旧 SVG 而缺失对手或报错。

---

## 3. P1 质量与同步核对项

- [ ] `i18n.js` 中新增按钮文案与提示在 `en` / `zh` 两套完整配对，无漏译。
- [ ] `PROJECT_MAP.md`、`docs/assistant-architecture.md`、`docs/gamedemo-progress.md` 已按“单行替换最后核对 + 追加 changelog”规则更新；`docs/pet-demo-2d-plan/README.md` 状态准确。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 3（M3）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| 旧 SVG 清零与旧配置自动迁移验证 | PASS/FAIL | |
| 全变体 Go 编译与 `-race` 测试 | PASS/FAIL | |
| 全量 JS 测试 + `pet-kit-portable` + `i18n-lint` | PASS/FAIL | |
| `Export .codex-pet` 路径安全与导出→再导入三类回环 | PASS/FAIL | |
| `POST /api/pet/open-guide` 安全红线与 Settings UI | PASS/FAIL | |
| 全站消费端与多角色游戏异色镜像变体核查 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M3 闭环！更新 `docs/pet-demo-2d-plan/README.md` Phase 3 为 `PASS` 后允许开启 Phase 4（Assistant Demo 7+1 全形态升级）实施对话。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
