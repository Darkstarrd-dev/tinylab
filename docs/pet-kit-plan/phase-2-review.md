# Phase 2（M1-B）独立审核要求文档

> **审核员指令**：在全新独立对话中执行零信任审查，重点攻防审阅 **Per-Pet 权限隔离红线（防越权调 Harness/Advanced Mode/WebSearch）**、**多悬浮对话窗并发隔离与 10 大特性防回归**。任意 P0 失败即判 `FAIL`，禁止进入 Phase 3。

---

## 1. 审核前置：范围与防越界检查

- [ ] `git diff --stat` 确认改动聚焦 `internal/anysearch/`、`internal/assistant/`、`internal/api/assistant/`、`internal/pet/`、`internal/api/pet/`、`internal/api/router.go`、`web/static/pet/pet-chat*` 及关联 HTML/CSS/测试/文档。
- [ ] 未提前改动 `pet-overlay.js`（除适配多窗事件回调的最小胶水外）或编写 Phase 3 社交循环与 Settings 多实例表单，未提前涉足 Phase 4 格斗代码。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：Per-Pet 权限隔离安全审计（攻防必查）
逐行审阅 `internal/assistant/registry.go`、`engine.go`、`exposure.go`、`pet_profile.go`、`websearch_provider.go`、`internal/api/assistant/handler.go`：
- [ ] **Harness 零越权**：当 `profile.HarnessEnabled == false` 时：
  - `runReg` 中不存在 `HarnessToolProvider` 及其 `ResourceProvider`；
  - 无法直接调用任何 Harness 工具，也无法经 `assistant_invoke_capability` / `assistant_read_resource` 间接调用；
  - `RunRequest.AdvancedMode = true` 被后端强制拦截（绝不能仅靠前端藏按钮！）。
- [ ] **联网工具按需开关**：当 `profile.WebSearchEnabled == false` 时，`web_search` 与 `web_extract` 不出现在 `tools[]` 且直接调用返回未知工具/拒绝；`web_extract` 严禁非 `http`/`https` 协议。
- [ ] **纯闲聊洁净度**：当 `HarnessEnabled == false && WebSearchEnabled == false` 时，发往上游 LLM 的 `tools` 为空，无元工具与管理目录注入。
- [ ] **防提示词注入**：`PetPersonaContextProvider` 注入的 `MemorySummary` 必须带随机围栏标签（不能直接裸拼进系统指令）。
- [ ] **防跨 Pet 会话劫持**：传入不属于当前 `petInstanceId` 的已有 `sessionId` 时后端拒绝。
- [ ] **AnySearch 密钥与取消**：`websearch_provider.go` 出错绝不回显 `APIKey`；`SearchContext`/`ExtractContext` 正确响应 `ctx.Done()`。

### P0-2：全变体编译与 Go/JS 全部测试通过
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/anysearch/... ./internal/assistant/... ./internal/api/assistant/... ./internal/pet/... ./internal/api/pet/... ./internal/feature/... ./internal/harness/...
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js web/harness-approval.test.js
node web/pet-kit-core.test.js
node web/desktop-pet.test.js
```
- **通过标准**：所有构建与测试 100% PASS，无 `-race` 竞争，无偷删旧断言凑通过的行为（核查 `git diff web/pet-chat.test.js`：旧 21 项覆盖主题必须全部保留！）。

### P0-3：多悬浮对话窗无 DOM ID 碰撞与 z-index 红线
审阅 `web/static/pet/pet-chat.js` 与 `pet-chat.css`：
- [ ] 核查窗口实例模板中**不存在**重复的硬编码全局 `id="pet-chat-*"`（若需兼容全局选择器，仅限唯一容器或共享浮层，实例内部必须基于 `rootEl.querySelector('[data-role=...]')` 或 `refs`）。
- [ ] 核查窗口置顶 z-index 归一化逻辑：多次切换窗口焦点后，所有 `.pet-chat-window` 的 `z-index` 严格保持在 `1200 < z < 9400`，绝不会递增越过停靠宠（`9400`）、登录遮罩（`9999`）或高危审批层（`12000`）。
- [ ] 核查流式节流状态（`pendingStreamMsgIdx`、`pendingStreamSlots`、`renderTimer`、`abortCtrl`、`runSeq`）完全归属窗口实例而非模块级单例，两个窗口并发接收 SSE 流不会串写彼此气泡。
- [ ] 核查全局捕获期 `Escape` 监听器仅注册**一次**（在 Manager 层），不会每开一窗就叠加一个监听器导致内存泄漏或一次 `Esc` 关掉所有窗口。

### P0-4：10 大既有核心功能零回归核对
对照 `web/static/pet/pet-chat.js` 与 `web/pet-chat.test.js`，逐项确认未遗失或破坏：
1. Markdown / GFM / KaTeX / Highlight.js 复制 / XSS 净化
2. 五槽位 50ms 节流增量更新（保留展开的 `<details>` 与审批输入焦点）
3. 多模态 4 图粘贴/选图/拖放/压缩/拒 SVG/灯箱缩放平移
4. Advanced Mode 门控 + 首次确认 + `local_*` 审批卡 + `uiConfirmNonce`
5. YOLO Mode 门控 + 首次确认 + 自动审批 + 切会话重置
6. Simple Mode 持久化与 CSS 切换
7. Secret Vault 前端 7 组正则脱敏与三态确认窗
8. SessionLog `TRACE`/`DIAG` 徽标、保存 `.md`、新建诊断会话、`textContent` 日志预览
9. 变更工具自动刷新主界面合流去抖（保护 Free Hub）
10. Per-window `runSeq` / `loadSeq` 异步竞态保护

---

## 3. P1 质量与体验核对项

- [ ] **单窗切模型语义**：在某只 Pet 的悬浮窗顶部切换模型，是否仅更新该 Pet 实例（`PATCH /api/pet/instances/{id}`）而不意外覆盖其他 Pet 实例的模型。
- [ ] **内存与监听器清理**：关闭单个悬浮窗时，是否正确 abort 或后台安全处理运行态、清理拖动 `mousemove`/`mouseup` 监听器、撤销挂起图片对象引用并从 DOM 移除节点。
- [ ] **文档同步**：`PROJECT_MAP.md` 与 `docs/assistant-architecture.md` 均已替换为单行最新核对摘要并追加 changelog。

---

## 4. 独立审核报告输出模板

```markdown
# Phase 2 独立审核报告

- **审核结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与安全核验汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| Per-Pet 权限隔离（Harness/WebSearch/Advanced/跨会话） | PASS/FAIL | |
| 全变体编译 | PASS/FAIL | |
| Go 测试（含 `-race`） | PASS/FAIL | |
| `web/pet-chat.test.js` 等全部 JS 回归与新增多窗测试 | PASS/FAIL | |
| DOM ID 隔离 / z-index 上界 / 单一 Esc 路由 | PASS/FAIL | |
| 10 大既有特性零回归抽检 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 放行裁决
- `PASS` → 更新 `docs/pet-kit-plan/README.md` 并进入 Phase 3 实施。
- `FAIL` → 阻断进入 Phase 3，逐项修复后复审。
```
