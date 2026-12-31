# Phase 3（M3）独立审核要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 3（`Fighter Lab / 格斗调试台` 主工作台与纯前端内存解包器）。重点把关：**ZIP 内存解包器安全性与 deflate-raw 正确性、零后端磁盘写入、多图集（`sheets.combat`）真实切换渲染、全套可视化/技能/Dummy 功能完整落地、`cleanupFighterLab` 资源防泄漏、XSS 安全边界、以及全链路导航/i18n/Feature 清单一致性**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 4。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git diff --stat` 确认修改聚焦于 `web/static/demo-fighter-lab-pack.js`、`web/static/demo-fighter-lab.js`、`web/static/style-fighter-lab.css`、双 HTML、`app-demo.js`、`app-router.js`、`app-ui-bridge.js`、`internal/harness/ui_control.go`、`internal/feature/feature.go`、`i18n.js`、`i18n-lint.mjs` 及对应测试与文档。
- [ ] 未新增任何修改磁盘 Pet 包的后端写接口（确认 `internal/api/pet/` 无新增写入端点）。
- [ ] 未提前引入 Phase 4 的 `demo-fighter-lab-editor.js`（画布拖拽判定框与三粒度 JSON 导出）。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：全变体编译、Go/JS 全量测试与 i18n-lint 全绿
亲自执行：
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/feature/... ./internal/harness/... ./internal/api/games/... ./internal/api/pet/...
node web/fighter-lab-pack.test.js
node web/fighter-lab.test.js
node web/pet-kit-debug.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-portable.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node web/assistant-demo.test.js
node web/desktop-pet.test.js
node web/tools/i18n-lint.mjs
```
- **通过标准**：全部编译、测试与 `i18n-lint` 100% PASS。

### P0-2：纯前端 ZIP 解包器与文件夹加载器安全审查
逐行审查 `web/static/demo-fighter-lab-pack.js` 与 `web/fighter-lab-pack.test.js`：
- [ ] 真实支持 ZIP `method=0`（Store）与 `method=8`（`DecompressionStream('deflate-raw')`），测试使用真实 `zlib.deflateRawSync` 生成的 ZIP 验证通过。
- [ ] 路径遍历防护严密：拒绝 `..`、绝对路径、反斜杠绕过、空字节；对单顶层包装目录（`pkg/pet.json`）正常归一化。
- [ ] 体积与条目上限生效：`pet.json <= 256 KiB`、单文件 `<= 64 MiB`、总解压 `<= 128 MiB`、条目上限 `<= 256`。
- [ ] ObjectURL 跟踪与释放闭环：移除临时包或调用 `cleanup()` 时全部 `URL.revokeObjectURL` 被调用，无泄漏。
- [ ] 未引入任何第三方库或向后端上传文件。

### P0-3：多图集渲染、核心调试能力与输入安全审查
逐行审查 `web/static/demo-fighter-lab.js`：
- [ ] **多图集支持**：加载已导入自定义 Pet 与临时加载 Pet 时均完整加载所有 `sheets.*`（宿主 Pet 使用 `sh.fileName` 访问 `/api/pet/assets/{id}/{sh.fileName}`），并在 Combat 与 Pure Animation 两种模式下都按 `frame.sheet` 精确选图绘制。
- [ ] **分层判定框与时间控制**：独立开关（Hitbox / Hurtbox / Pushbox / 飞行道具 / 脚底锚点 / 精灵帧框 / 输入 HUD）全部正确透传至 `Render2D.drawDebugBoxes`；暂停 / `+1f` 单步 / `0.25x / 0.5x / 1x` 真实作用于固定 60Hz 仿真与动画时钟；帧时间轴明确展示 Startup / Active / Recovery / Invuln / Armor 及动画 Fallback 警告。
- [ ] **技能指令与触发闭环**：技能表同时呈现数字记法 + 箭头符号 + 实时同步当前 P1 键位的按键提示；支持分类过滤、「一键施放」、「纯动画预览」、「循环施放（可调帧间隔）」以及键盘/手柄实时手动搓招。
- [ ] **Dummy 全配置闭环**：支持选角/镜像、显示隐藏、3 种姿态、5 档距离预设、6 种防御模式、自动回血无限气 vs 固定血 KO、Reversal 反击、AI 对练，以及实时伤害/削血/连段/硬直/帧差优势/事件日志展示。
- [ ] **输入焦点与清理防泄漏**：输入框聚焦时不劫持按键；`cleanupFighterLab()` 停止 `rAF`、销毁输入设备与手柄监听、解绑所有 `window`/`document` 监听、清理定时器与 ObjectURL。

### P0-4：XSS 与 HTML 安全防线审查
审查 `web/static/demo-fighter-lab.js` 中所有 `innerHTML` 赋值：
- [ ] 所有来自 Pet 包 manifest（`displayName`、`id`、`skill.name`、`skill.id`、`animation`、`tags`）、校验错误文本、事件日志文本、文件名的展示一律经 `textContent` 或 `escapeHtml(...)` 渲染；**严禁**将未转义的外部/包内字符串拼入 `innerHTML`。

---

## 3. P1 质量与同步核对项

- [ ] **全链路接线一致性**：确认 `index.html`、`index-nopg.html`、`app-demo.js`、`app-router.js`、`app-ui-bridge.js`、`internal/harness/ui_control.go`、`internal/feature/feature.go` 7 处完全一致且脚本加载顺序在 `pet-kit/index.js` 之后。
- [ ] **双主题样式隔离**：`style-fighter-lab.css` 全部规则收敛在 `.flab-root` 作用域下，使用 CSS 变量适配深浅色主题，无全局样式污染。
- [ ] **文档同步**：`PROJECT_MAP.md`、`docs/gamedemo-progress.md` 与对应 `docs/changelog/` 已按规范更新，`docs/fighter-lab-plan/README.md` 状态准确。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 3（M3）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| 全变体 Go 编译与 `-race` 测试 | PASS/FAIL | |
| `fighter-lab-pack.test.js` & `fighter-lab.test.js` | PASS/FAIL | |
| 全量 JS 回归 + `pet-kit-portable` + `i18n-lint` | PASS/FAIL | |
| ZIP 解包安全 / 多图集 / 清理防泄漏 / XSS 审查 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M3 闭环！更新 `docs/fighter-lab-plan/README.md` Phase 3 为 `PASS` 后允许开启 Phase 4（画布直拖判定框、内存调参导出与终审封板）实施对话。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
