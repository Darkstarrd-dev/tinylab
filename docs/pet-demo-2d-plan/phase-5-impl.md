# Phase 5（M5）详细实施文档：交互式制作记录网页（`docs/pet-creation-guide/`）、GitHub Pages 工作流与全仓终审封板

> **阶段定位**：基于 Phase 1–2 真实沉淀的 `docs/pet-creation-guide/log.json`、原始素材、生图原稿、抠图对比图、Contact Sheet 与成品 `Neko Ojousama v3` 资产，打造一套**零外部依赖、可离线双击打开、亦可发布至 GitHub Pages**的 6 段式交互网页指南；配置 `.github/workflows/pages.yml` 自动部署至 `https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`；并执行全变体编译（含 Windows `webview + playground + strip` 体积核验）、全量测试与架构文档封板。
>
> **前置条件**：**Phase 4 独立审核必须为 `PASS`**。开工前须先阅读 [`README.md`](README.md)、`AGENTS.md` 与 `docs/pet-creation-guide/log.json`。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. **构建零依赖离线交互式制作记录网页（`docs/pet-creation-guide/`）**：
   - 文件组织（全部纯相对路径，严禁外部 CDN 字体/脚本/样式，双击 `file://` 和 GitHub Pages `https://` 均能正常展示）：
     - `docs/pet-creation-guide/index.html`（主入口页面）
     - `docs/pet-creation-guide/guide.css`（精致深色/浅色自适应排版样式，契合哥特大小姐主题与技术文档可读性）
     - `docs/pet-creation-guide/guide.js`（驱动步骤时间线渲染、原稿↔抠图对比滑块/切换、Prompt 一键复制、`pet.json` 分段语法高亮与 diff 切换、内置纯原生 Canvas 2D 全形态交互式动画预览器）
     - `docs/pet-creation-guide/data.js`（将 `log.json` 与成品 `pet.json` 导出为 `window.PET_GUIDE_DATA`，确保在 `file://` 协议下即使浏览器禁止 `fetch()` 也能 100% 离线零报错渲染！）
     - `docs/pet-creation-guide/assets/`（保留 Phase 1–2 真实沉淀的过程图、压缩后的 WebP 展示图、Contact Sheet 与可下载的 `dist/neko-ojousama-v3.codex-pet`）
2. **完整 6 段式复盘内容（100% 真实数据驱动，严禁杜撰）**：
   - **第 1 段 · 原始素材剖析（Tier 1 起点）**：展示原始 `Neko Ojousama` 的 6 行 `pet.json`、原 `1536×1872`（8×9）图集结构、提取出的风格锚点参考帧与局限性分析（为什么单表无法支撑 2D 全形态）。
   - **第 2 段 · 协议扩展与 4 图集设计蓝图**：图解 `.codex-pet` v3 新增 `locomotion` 顶层节、4 图集分工（`base`/`locomotion`/`social`/`combat`）、7+1 形态朝向锁定矩阵与水平镜像复用策略。
   - **第 3 段 · 逐轮生图与编辑全实录（核心干货）**：按真实步骤时间线完整呈现每一步：
     - 目标动作与规格参数（帧尺寸、帧数、背景色键、参考图缩略图）；
     - **一字不漏的完整 Prompt**（带一键复制按钮）；
     - **原稿 → 抠图成品** 可切换/对比展示（带棋盘格透明底，直观验证无紫边无残影）；
     - **真实失败重试与修复记录**（保留被退回的 attempt、标注具体 QA 缺陷原因及修改后的二次提示词与修复对比）。
   - **第 4 段 · 切片对齐、Contact Sheet QA 与体积压缩**：公开 `build_sheet.py` 核心流水线原理（色键去紫边、脚底中心对齐公式、`alpha==0` RGB 清零）、展示全部图集的棋盘格 Contact Sheet（支持点击放大灯箱）以及 WebP 压缩前后体积对比表。
   - **第 5 段 · `pet.json` 完整定义与 v1 → v3 字段逐段详解**：提供可折叠/按节切换（`sheets` / `animations` / `triggers` / `locomotion` / `persona` / `stats` / `combat` / `skills` / `rpg`）的完整 `pet.json` 阅读器、v1→v3 差异对比卡片、一键复制以及直接下载成品 `neko-ojousama-v3.codex-pet` 按钮。
   - **第 6 段 · 内置交互式 Canvas 2D 全形态预览器**：纯原生 Canvas 2D（零外部依赖），直接加载同目录成品图集，支持：
     - 切换全部 4 张图集与全部动作轨（实时显示帧索引、逐帧时长、`sheet` 来源、脚底基准线/网格开关、倍速与暂停/`+1f`、水平镜像开关）；
     - 互动试玩沙盒条：支持直接点选或用键盘体验 `Platformer(含蹲)` / `Run & Gun` / `Beat 'Em Up(锁左右)` / `Side STG(锁右)` / `ARPG(8向)` / `Vert STG(锁上)` 角色动画响应。
3. **配置 GitHub Pages 自动发布工作流（`.github/workflows/pages.yml`）**：
   - 使用官方标准 `actions/configure-pages` + `actions/upload-pages-artifact` + `actions/deploy-pages`（`permissions: pages: write, id-token: write`）；
   - 将 `docs/pet-creation-guide/` 打包至发布根目录下的 `pet-creation-guide/` 子路径（并在根提供简明跳转页 `index.html` → `./pet-creation-guide/`），确保最终在线 URL 精确命中：
     **`https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`**（与 Phase 3 `POST /api/pet/open-guide` 的常量 100% 严格一致！）；
   - 仅在 `main` 分支触及 `docs/pet-creation-guide/**` 或 `.github/workflows/pages.yml`（及手动 `workflow_dispatch`）时触发部署。
4. **全仓终审收口与文档封板**：
   - 确认 `docs/pet-creation-guide/` **绝未被任何 `//go:embed` 纳入**；
   - 运行 Go 全变体构建（含 `./build.ps1 -Variant webview -Playground -Strip` 或 `go build -tags "tray webview playground" -ldflags "-s -w"`），实测并记录最终二进制体积；
   - 全面更新 `AGENTS.md`、`PROJECT_MAP.md`（将 `docs/pet-demo-2d-plan/` 从 §23 占位迁入 §19 已完成表，更新顶部单行“最后核对”并追加 `docs/changelog/PROJECT_MAP.md`）、`docs/assistant-architecture.md`、`docs/gamedemo-progress.md`（含各自 changelog）。

### Out of Scope（本阶段严禁越界）
- **不要**擅自修改 Phase 1–4 已通过审核的 Go/JS 业务逻辑或图集像素（如发现真实缺陷须显式说明并补充回归测试）。
- **不要**推送到远端 GitHub（除非用户明确要求 `git push`）。

---

## 2. 网页离线可用性与安全检查清单

1. **零外链硬规**：`docs/pet-creation-guide/` 内所有 HTML/CSS/JS 不得出现任何 `https://cdn...`、`fonts.googleapis.com`、`unpkg.com` 等外部脚本/样式/字体请求（仅允许页脚或头部指向 GitHub 仓库主页的普通超链接 `<a>`）。
2. **`file://` 离线兼容**：所有页面数据经 `data.js` 同步挂在 `window.PET_GUIDE_DATA`，图片路径全部使用相对路径（如 `./assets/...`），双击打开 `index.html` 不因 CORS 报错白屏；同时预览器在 `file://` 下若 `canvas` 仅做 `drawImage`（不调用 `getImageData`）绝不触发 tainted canvas 异常！
3. **XSS 安全**：`guide.js` 渲染 `log.json` 与 `pet.json` 字段一律走 `textContent` / `escapeHtml`。
4. **静态资源链路完整性**：编写并执行一个 Node/Python 校验脚本，扫描 `data.js`、`log.json`、`index.html` 中引用的每一个相对路径图片与下载包，确保 **100% 文件真实存在、零死链**。

---

## 3. 必须执行的验证命令

```powershell
# 1. 验证 docs/pet-creation-guide 零死链、零外部 CDN、且未被 //go:embed 纳入
git grep -n "pet-creation-guide" -- web/ internal/
python -c "
import json, os, re
root = 'docs/pet-creation-guide'
log = json.load(open(os.path.join(root, 'log.json'), encoding='utf-8'))
missing = []
for s in log.get('steps', []):
    for r in s.get('references', []):
        if not os.path.exists(os.path.join(root, r)): missing.append(r)
    for a in s.get('attempts', []):
        for k in ('rawImage', 'processedImage'):
            p = a.get(k)
            if p and not os.path.exists(os.path.join(root, p)): missing.append(p)
assert not missing, f'Missing assets: {missing}'
html = open(os.path.join(root, 'index.html'), encoding='utf-8').read()
assert not re.search(r'https?://(cdn\.|unpkg\.|fonts\.googleapis|cdnjs\.)', html), 'External CDN forbidden'
print('Guide assets check PASS! steps=', len(log.get('steps', [])))
"

# 2. 验证 GitHub Pages URL 与后端常量严格一致
git grep -n "darkstarrd-dev.github.io/tinylab/pet-creation-guide" -- internal/ web/ docs/pet-creation-guide/ .github/

# 3. Go 全变体编译与测试 + 体积核验
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./...

# 4. JS 全量回归测试与 i18n 校验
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

---

## 4. 强制文档同步与交接自检表

- 更新 `AGENTS.md`（如有新增高频速查项）。
- 更新 `PROJECT_MAP.md`（将 `docs/pet-demo-2d-plan/` 登记至 §19 已完成表并移除 §23 占位；登记 `docs/pet-creation-guide/` 与 `.github/workflows/pages.yml`；替换顶部单行“最后核对”并追加 `docs/changelog/PROJECT_MAP.md`）。
- 更新 `docs/pet-demo-2d-plan/README.md`：Phase 5 实施状态标为 `[x] 待独立终审`。
- **交接自检**：
  - [ ] `docs/pet-creation-guide/index.html` 在本地 `file://` 与 HTTP 服务下均零报错、零外链、零死链。
  - [ ] 6 段式复盘全部基于 Phase 1–2 真实日志渲染，内置 Canvas 预览器流畅可交互。
  - [ ] `.github/workflows/pages.yml` 语法合法、部署路径精确对应 `https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/`。
  - [ ] `docs/pet-creation-guide/` 绝未被 `//go:embed` 纳入，二进制增量符合预算。
  - [ ] 全仓 Go / JS 测试与全变体编译 100% 绿灯。
