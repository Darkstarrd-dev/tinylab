# Phase 5（M5）独立终审要求文档

> **审核员指令**：在全新独立对话中以零信任视角审阅 Phase 5（交互式制作记录网页 `docs/pet-creation-guide/`、GitHub Pages 自动部署工作流与全仓终审封板）。重点把关：**制作记录页零外链、零死链、100% 源自真实过程数据、离线 `file://` 可正常运行、内置 Canvas 预览器功能完好、`docs/pet-creation-guide/` 绝未被 `//go:embed` 纳入 exe、GitHub Pages URL 与后端常量完全一致、以及全仓编译/测试/体积与文档终审闭环**。任意 P0 失败即判 `FAIL`，不得封板。

---

## 1. 审核前置：范围与整套计划终审核对

- [ ] `docs/pet-demo-2d-plan/README.md` 中 Phase 1–4 审核结论均已为 `PASS`。
- [ ] `git status` 与 `git diff --stat` 确认改动聚焦于 `docs/pet-creation-guide/`、`.github/workflows/pages.yml` 与项目架构/索引文档同步；未误改非相关核心模块（`internal/proxy/`、`internal/rotation/`、`internal/jethub/`、`internal/approval/` 等）。

---

## 2. P0 硬阻塞项（任一项失败 → 直接 FAIL）

### P0-1：`docs/pet-creation-guide/` 绝未进入 `//go:embed` + 二进制体积预算核验
亲自执行：
```powershell
git grep -n "pet-creation-guide" -- web/ internal/
go build -tags "tray webview playground" -ldflags "-s -w" -o dist/verify-phase5-webview-pg.exe .
(Get-Item dist/verify-phase5-webview-pg.exe).Length / 1MB
Remove-Item dist/verify-phase5-webview-pg.exe -Force
```
- **通过标准**：
  - `git grep` 在 `web/` 和 `internal/` 中仅命中打开外部 URL 的常量字符串（`https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`）及对应测试/注释，**绝无任何 `//go:embed` 或文件系统打包引用**；
  - 实测编译出的 `webview + playground + stripped` 二进制相比改前基线（~41 MB）仅增加内嵌 `Neko Ojousama v3` 预算范围（总增量 `<= 4.5 MiB`），无异常膨胀。

### P0-2：网页零外链、零死链、`file://` 离线运行与真实过程数据校验
亲自执行：
```powershell
python -c "
import json, os, re

root = 'docs/pet-creation-guide'
for req in ('index.html', 'guide.css', 'guide.js', 'data.js', 'log.json'):
    assert os.path.exists(os.path.join(root, req)), f'Missing file: {req}'

# 1. 检查零外部 CDN 资源
for fn in ('index.html', 'guide.css', 'guide.js'):
    txt = open(os.path.join(root, fn), encoding='utf-8').read()
    assert not re.search(r'https?://(cdn\.|unpkg\.|fonts\.googleapis|cdnjs\.|jsdelivr)', txt, re.I), f'External CDN found in {fn}'
    assert not re.search(r'<script[^>]+src=[\"\']https?://', txt, re.I), f'External script found in {fn}'
    assert not re.search(r'<link[^>]+href=[\"\']https?://', txt, re.I), f'External stylesheet found in {fn}'

# 2. 检查 log.json 全部引用资源真实存在 + 成品下载包存在
log = json.load(open(os.path.join(root, 'log.json'), encoding='utf-8'))
assert len(log.get('steps', [])) >= 4, 'Too few logged steps'
missing = []
for s in log['steps']:
    assert s.get('prompt', '').strip(), f'Empty prompt in {s.get(\"stepId\")}'
    for r in s.get('references', []):
        if not os.path.exists(os.path.join(root, r)): missing.append(r)
    for a in s.get('attempts', []):
        for k in ('rawImage', 'processedImage'):
            p = a.get(k)
            if p and not os.path.exists(os.path.join(root, p)): missing.append(p)
assert not missing, f'Dead asset links in log.json: {missing}'
assert os.path.exists(os.path.join(root, 'assets/dist/neko-ojousama-v3.codex-pet')), 'Dist .codex-pet missing'
print('Guide integrity check PASS! steps=', len(log['steps']))
"
```
同时逐行审查 `docs/pet-creation-guide/index.html`、`guide.js`、`data.js`：
- [ ] **完整 6 段式内容齐备**：① 原始 Tier 1 剖析、② `locomotion` 协议与 4 图集设计、③ 逐轮生图实录（完整 Prompt + 规格 + 原稿↔抠图对比 + 真实失败修复记录）、④ 切片对齐与 Contact Sheet QA + 体积对比、⑤ 完整 `pet.json` 分段详解与 v1→v3 对比 + `.codex-pet` 下载链接、⑥ 内置纯原生 Canvas 2D 交互式全形态动画预览器。
- [ ] **`file://` 兼容**：页面数据通过 `data.js`（`window.PET_GUIDE_DATA`）同步加载，不强制依赖 `fetch('./log.json')`；Canvas 预览器仅用 `drawImage` 绘制，不调用 `getImageData` 触发跨域污染异常。
- [ ] **XSS 安全**：`guide.js` 渲染 JSON 与文本内容均使用 `textContent` / `escapeHtml`，无未转义拼接 `innerHTML`。

### P0-3：GitHub Pages 工作流与 URL 端到端一致性核查
亲自审查 `.github/workflows/pages.yml` 并执行：
```powershell
git grep -n "darkstarrd-dev.github.io/tinylab/pet-creation-guide" -- internal/ web/ docs/pet-creation-guide/ .github/
```
- [ ] `.github/workflows/pages.yml` 结构合法（含 `permissions: contents: read, pages: write, id-token: write`、`concurrency`、官方 `configure-pages` / `upload-pages-artifact` / `deploy-pages`），将 `docs/pet-creation-guide/` 发布至 `pet-creation-guide/` 子目录，在线访问路径精确匹配后端 `POST /api/pet/open-guide` 的硬编码常量 `https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`。

### P0-4：全仓库最终构建与全量回归测试 100% 绿灯
亲自执行：
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./...
node web/desktop-pet.test.js
node web/assistant-demo.test.js
node web/demo-games.test.js
node web/demo-designer.test.js
node web/fighter-lab-pack.test.js
node web/fighter-lab-editor.test.js
node web/fighter-lab.test.js
node web/shortcut-hints.test.js
node web/pet-kit-core.test.js
node web/pet-kit-social.test.js
node web/pet-kit-fighter.test.js
node web/pet-kit-brawler.test.js
node web/pet-kit-debug.test.js
node web/pet-kit-portable.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js
node web/tools/i18n-lint.mjs
```
- **通过标准**：上述全部命令 100% PASS。

---

## 3. P1 终审文档封板核对项

- [ ] `PROJECT_MAP.md` 已将 `docs/pet-demo-2d-plan/` 从 §23 占位迁入 §19 已完成表，新增 `docs/pet-creation-guide/` 与 `.github/workflows/pages.yml` 登记，顶部仅保留单行最新“最后核对”摘要，过程流水已追加至 `docs/changelog/PROJECT_MAP.md` 顶部。
- [ ] `AGENTS.md`、`docs/assistant-architecture.md`、`docs/gamedemo-progress.md` 均与最新代码事实一致且遵循单行“最后核对” + changelog 规范。
- [ ] `docs/pet-demo-2d-plan/README.md` 全 5 个 Phase 状态表完整闭合。

---

## 4. 独立终审报告输出模板

```markdown
# Phase 5（M5）独立终审报告

- **终审结论**：`PASS` / `FAIL`
- **审核基准 Commit / 工作区状态**：`<git rev-parse --short HEAD>`

## 1. 实跑命令与核心审计汇总
| 检查项 | 结果 | 证据摘要 |
|---|---|---|
| `docs/pet-creation-guide/` 未进 `//go:embed` + exe 体积核验 | PASS/FAIL | （填实测 exe MB） |
| 网页零外链 / 零死链 / `file://` 离线兼容 / 6 段式与预览器 | PASS/FAIL | |
| `.github/workflows/pages.yml` 与后端 URL 常量严格一致 | PASS/FAIL | |
| 全变体 Go 编译 + `go test -race ./...` | PASS/FAIL | |
| 全量 JS 测试 + `pet-kit-portable` + `i18n-lint` | PASS/FAIL | |
| 全仓架构与索引文档同步封板 | PASS/FAIL | |

## 2. 问题清单
- **P0（硬阻塞）**：无 / `文件路径:行号 + 复现证据 + 修复要求`
- **P1（建议修复）**：...
- **P2（可选优化）**：...

## 3. 封板裁决
- `PASS` → M5 终审通过！整套 2D 全形态 Demo 扩充、Neko Ojousama v3 默认 Pet 升级与交互式制作指南工程正式封板，更新 `docs/pet-demo-2d-plan/README.md` Phase 5 为 `PASS`。
- `FAIL` → 退回修复全部 P0 项后开启新一轮独立复审。
```
