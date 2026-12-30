# Phase 4（M2）独立审核要求文档

> **审核员指令**：在全新独立对话中零信任审阅 Phase 4（格斗与搓招引擎 + 手柄支持 + `PetFighter` Demo）。重点把关：**搓招与朝向翻转正确性、60Hz 确定性战斗判定（无穿透/高下段防/取消链/飞行道具）、AIvAI 零死锁与零 NaN、`pet-kit` 零耦合红线、以及既有 Phaser 游戏插件零回归**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 5。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git diff --stat` 确认改动聚焦 `web/static/pet-kit/{input-core,combat-core,ai-brain,render2d,pet-runtime,index}.js`、`web/static/demo-games.js`、`web/static/demo-designer.js`、`internal/api/games/`、`web/games/PetFighter/`、双 HTML、`feature.go` 及测试/文档。
- [ ] 未提前实现 Phase 5 的 `PetBeatEmUp` 关卡插件。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：`pet-kit` 零耦合静态扫描与独立运行核验
```powershell
git grep -n -E "apiGet|apiPost|apiPatch|apiDelete|apiFetch|TinyLabSSEHub|openPetChatModal|openPetModelPicker|/api/|/v1/|#modal-overlay|localStorage" -- web/static/pet-kit/
node -e "const pk = require('./web/static/pet-kit'); const keys = Object.keys(pk); console.log(keys); if (!keys.includes('InputCore') || !keys.includes('CombatCore')) process.exit(1);"
```
- **通过标准**：`git grep` 严格零命中；Node 脱离浏览器直接 `require('./web/static/pet-kit')` 正常导出全部 6 个模块（`Runtime`, `ActorWorld`, `Render2D`, `AiBrain`, `InputCore`, `CombatCore`）。

### P0-2：搓招、判定与 AIvAI 确定性自动化测试全绿
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/api/games/... ./internal/feature/... ./internal/pet/... ./internal/api/pet/...
node web/pet-kit-fighter.test.js
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node web/desktop-pet.test.js
node web/assistant-demo.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js
```
- **通过标准**：全部编译与测试 100% PASS。

### P0-3：核查 `web/pet-kit-fighter.test.js` 覆盖深度（防走过场弱测试）
逐项审阅测试代码，确认以下 8 类硬场景均被真实断言覆盖（而非只测 happy path）：
- [ ] 左右双向（`facing = +1` 与 `facing = -1`）搓招：`236`、`214`、`623`、`41236`、`632146`、`236236`、`[4]6` 蓄力（含蓄力不足不触发的反例）。
- [ ] 同帧优先级仲裁（超杀 > 必杀 > 普攻）且同一按键不会连续两帧重复出招。
- [ ] Pushbox 防穿过（双方对跑持续多帧不互穿、不出现 `NaN`）。
- [ ] 高/下段防御规则（下段需蹲防、空中中段需站防、投技不可防与拆投）。
- [ ] 取消链验证（普攻命中/被防后可取消必杀，挥空不可取消）。
- [ ] 飞行道具对波互消与命中结算。
- [ ] 3 套默认原型（`shoto`/`rushdown`/`heavy`）确实拥有差异化技能表与特效配置。
- [ ] AIvAI 连续多局全帧仿真（≥ 5000 逻辑帧）无崩溃、无 `NaN`、无卡死。

### P0-4：手柄支持、输入历史 HUD 与资源防泄漏审查
审阅 `input-core.js`、`render2d.js`、`web/games/PetFighter/main.js`：
- [ ] Gamepad 支持 D-Pad + 左摇杆死区（无漂移误触发）+ 多手柄索引分配 + 断连不抛错；在无 `navigator.getGamepads` 环境下安全降级。
- [ ] 实时渲染输入序列历史列表（含方向箭头、按键徽标、帧数），且在战斗中清晰可读、不会随时间无限增长导致内存泄漏（严格定长环形队列）。
- [ ] `PetFighter.launch(host)` 返回的 `{ dispose() }` 完整停止 `rAF`、移除 `keydown`/`keyup`/`gamepad*` 事件监听、中止可选 LLM 台词请求并清空舞台 DOM（多次 Launch → Stop → Reload 不叠加残留监听器）。
- [ ] `demo-games.js` 对 `phaser: false` 的跳过加载不影响既有 `Unit01~06`（缺省仍加载 Phaser）。
- [ ] `combat-core.js` 攻击判定数据结构已预留 `zDepth` 且抽离通用命中结算函数，为 Phase 5 2.5D 清版做好无重构准备。

---

## 3. P1 质量与体验核对项

- [ ] **打击感与可视化完整性**：核查是否实现顿帧 `hitstop`、受击微震、程序化气弹/火焰/闪光特效、可开关的 Hitbox/Hurtbox/Pushbox 调试框与角色出招表展示。
- [ ] **可选 LLM 性格台词安全边界**：默认关闭；开启后异步执行且失败静默降级，绝不卡死 60fps 主循环，且气泡渲染使用 `textContent` 防 XSS。
- [ ] **Game Designer 兼容**：核查在 Game Designer 中打开并点击 `Run` 预览 `PetFighter` 能正常运行且不报错。
- [ ] **文档同步**：`PROJECT_MAP.md`、`docs/gamedemo-progress.md` 已替换单行“最后核对”摘要并追加 changelog。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 4（M2）独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| `pet-kit` 零耦合扫描 + Node 独立加载 | PASS/FAIL | |
| 搓招/判定/AIvAI 确定性测试（8 大覆盖项） | PASS/FAIL | |
| 手柄/输入历史/Dispose 防泄漏审计 | PASS/FAIL | |
| 全变体编译 + Go/JS 全量测试 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → M2 闭环！更新 `docs/pet-kit-plan/README.md` 后允许开启 Phase 5（M3 `PetBeatEmUp` 2.5D 横版闯关与解耦封板）实施对话。
- `FAIL` → 退回修复阻塞项后复审。
```
