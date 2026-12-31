# Phase 3（M3）详细实施文档：内置默认 Pet 替换为 Neko Ojousama v3 + Export `.codex-pet` + Guide/Skill 按钮 + 全站适配

> **阶段定位**：移除旧的两个静态 SVG 默认宠（`builtin-tinylab.svg` / `builtin-neko.svg`），将 Phase 2 产出的多图集 `Neko Ojousama v3` 升级为 TinyLab 唯一默认 Built-in（`builtin-neko-ojousama`），兼容旧 `config.yaml` 自动静默迁移；同时补齐后端导出（`GET /api/pet/export/{id}`）与外部指南打开（`POST /api/pet/open-guide`）端点，在 `Settings → Desktop Pet` 弹窗落地 **Export `.codex-pet`** 与 **Show Pet Creation Guide** 按钮，并完成桌面宠、对话窗、`PetFighter`、`PetBeatEmUp` 与 `Fighter Lab` 的全面切换与异色镜像变体适配。
>
> **前置条件**：**Phase 2 独立审核必须为 `PASS`**。开工前须先阅读 [`README.md`](README.md) 与 `AGENTS.md`。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. **彻底移除旧默认 SVG**：
   - 删除 `web/static/pet/builtin-tinylab.svg` 与 `web/static/pet/builtin-neko.svg`；
   - 更新 `internal/feature/feature.go` 中静态资产清单，移除旧 SVG 条目并登记新内置目录/文件（如有校验清单）。
2. **后端默认 Built-in 升级为多图集 `Neko Ojousama v3`**：
   - `internal/config/types.go`：`DefaultBuiltinID = "builtin-neko-ojousama"`；
   - `internal/config/defaults.go`：增加废弃内置 ID 自动迁移逻辑（当读取的 `cfg.Pet.PetID` 或 `cfg.Pet.Instances[i].PetID` 为 `"builtin-tinylab"` 或 `"builtin-neko"` 时，静默迁移为 `DefaultBuiltinID`，保证老用户重启零报错）；
   - `internal/pet/builtin.go`（新建或并入 `types.go`）：注入内嵌 `web.Static` 中的 `static/pet/builtin/neko-ojousama/`（不依赖循环导入，在 `internal/app/app.go` 启动期像 `games.SetEmbeddedGames` 一样调用 `pet.SetBuiltinBundleFS(...)` 注册），启动时解析其 `pet.json` 与全部 WebP 图集元数据，构造完整的 `BuiltinPet`（含 `Kind: "bundle"`、`FileName`、`Sprite *config.CustomPetSprite`、`URL` 主预览地址），使前端无需区分 custom bundle 与内置 bundle 的图集元数据！
   - `internal/pet/types.go`：`BuiltinPets()` 仅返回 `builtin-neko-ojousama`（携带完整 `Sprite` 多图集信息）；`BuiltinManifestExtras("builtin-neko-ojousama")` 直接读取内嵌 `pet.json` 并经 `manifestExtraAllowlist` 透传（含 `locomotion`/`persona`/`stats`/`combat`/`skills`/`rpg`），不再手写残缺硬编码！
   - `internal/api/pet/handler.go`：
     - `serveAsset`（`GET /api/pet/assets/{id}/{fileName}`）同时支持 `id == config.DefaultBuiltinID`（从内嵌 `builtinBundleFS` 安全只读返回 `spritesheet.webp` 或 `sheets/*.webp`——按 staged/declared filename 严格校验白名单，拒绝路径穿越），让 `pet-engine`、`assistant-demo`、`PetFighter`、`PetBeatEmUp`、`Fighter Lab` 统一通过 `/api/pet/assets/builtin-neko-ojousama/{fileName}` 访问默认宠的全部 4 张图集！
3. **新增导出端点 `GET /api/pet/export/{id}`**：
   - 注册于 `internal/api/pet/register.go`（受 `authMW` 保护）；
   - 支持三类目标一键导出标准 `.codex-pet`（ZIP 归档，`Content-Type: application/octet-stream`，`Content-Disposition: attachment; filename="<safeName>.codex-pet"`）：
     1. **内置默认 Pet**（`id == config.DefaultBuiltinID`）：打包内嵌 `pet.json` + 全部 4 张图集（保留相对路径 `spritesheet.webp` 与 `sheets/*.webp`）；
     2. **用户导入的 custom bundle**（`kind == "bundle"`）：按 `pet.json` 声明的相对路径（将 staged 文件映射回 `pet.json` 中的原始相对路径，确保导出的 `.codex-pet` 重新导入时 100% 通过 `ImportBundleFromZIP` 校验！）；
     3. **用户导入的单张静态图**（`kind == "image"`）：自动生成最小合法 `pet.json`（含 `id`、`displayName`、`spritesheetPath`）并与原图一起打包为可再导入的 `.codex-pet`；
   - **安全与边界**：严格校验证书/UUID/路径安全（不泄露宿主机路径、禁符号链接、ZIP 内路径一律相对化、总大小检查）。
4. **新增打开指南端点 `POST /api/pet/open-guide`**：
   - 注册于 `internal/api/pet/register.go`（受 `authMW` 保护）；
   - 硬编码常量 `PetCreationGuideURL = "https://darkstarrd-dev.github.io/tinylab/pet-creation-guide/"`（**严禁接收客户端传入任意 URL**，防止命令注入/开放重定向）；
   - 调用 `fsutil.OpenURL(PetCreationGuideURL)` 在系统默认浏览器中打开，并返回 `{"ok": true, "url": PetCreationGuideURL}`（便于普通浏览器降级或前端提示）。
5. **Settings → Desktop Pet 弹窗 UI 改造（`web/static/settings/settings_pet.js` + `i18n.js`）**：
   - 在 `import .codex-pet folder` 按钮旁新增 **`Export .codex-pet`** 按钮：触发当前选中 Pet 的 `.codex-pet` 下载（支持 Blob 下载或隐藏 `<a download>`，适配 WebView2 与主流浏览器，附带加载/成功/失败 toast）；
   - 在 `Copy Pet Creation Skill` 按钮旁新增 **`Show Pet Creation Guide`** 按钮：调用 `POST /api/pet/open-guide` 在系统默认浏览器打开 GitHub Pages 指南页（失败时回退 `window.open(url, '_blank', 'noopener')`）；
   - 更新画廊卡片缩略图与动画预览逻辑，使内嵌多图集 `builtin-neko-ojousama` 在画廊与动画预览器中完整展示全部 4 张图集与全部动作轨；
   - 更新 `i18n.js`（`en` + `zh` 双语完整配对）。
6. **全站消费端适配（移除旧 SVG 引用 + 多角色游戏异色镜像变体）**：
   - `web/static/pet/pet-engine.js`、`web/static/pet/pet-overlay.js`、`web/static/pet/pet-chat.js`：默认回退 ID 改为 `builtin-neko-ojousama`，完整支持 `builtin` bundle 的多图集渲染与头像显示（对话窗头像取 `builtin-neko-ojousama` 主图或裁剪首帧，不再引用 `/pet/builtin-tinylab.svg`）；
   - `web/games/PetFighter/main.js`、`web/games/PetBeatEmUp/main.js`、`web/static/demo-fighter-lab-pack.js`、`web/static/demo-fighter-lab.js`：
     - 移除所有 `builtin-tinylab` / `builtin-neko` / `.svg` 硬编码；
     - 默认角色为 `builtin-neko-ojousama`（完整 4 图集 + `shoto` 技能表）；
     - 当无其他自定义 Pet 时，自动提供同素材异色镜像变体（例如 **Noir Ojousama** / **Crimson Ojousama**，通过轻量 Canvas 滤镜或离屏色调映射区分 P1/P2 与敌兵，并分别绑定 `rushdown` / `heavy` 原型预设，保留三原型可玩性）。

### Out of Scope（本阶段严禁越界）
- **不要**改造 `web/static/assistant-demo.js` 的 7+1 形态引擎（仅保证它在默认切换为 `builtin-neko-ojousama` 后能正常加载并绘制 `idle`/移动，零回归，7+1 形态留待 Phase 4）。
- **不要**编写 `docs/pet-creation-guide/index.html` 或 `.github/workflows/pages.yml`（留待 Phase 5）。
- **不要**修改已通过 Phase 2 审核的图集像素资产。

---

## 2. 关键实现契约细节

### 2.1 `Export .codex-pet` 导出→再导入闭环契约（核心防坑）
注意 `internal/pet/store.go` 在导入自定义多图集包时，会把 `sheets/combat.webp` 平铺落盘为 `sheet-1-combat.webp`，而原始 `pet.json` 里写的仍是 `"path": "sheets/combat.webp"`！
- **因此 `exportPet` 必须按 `pet.json` 的 `sheets[key].EffectivePath()`（以及顶层 `spritesheetPath`）把磁盘上对应的 staged 文件写回到 ZIP 中对应的原始相对路径**！
- **验收底线**：无论导出的是默认 `builtin-neko-ojousama`、自定义多图集 bundle，还是自定义单图，把导出的 `.codex-pet` 字节流直接喂给 `Store.ImportBundleFromZIP(...)` 都必须 **100% 零错误导入成功**！

### 2.2 旧配置迁移契约
- `internal/config/defaults.go` 在 `FinalizePetConfig` / `normalizePetConfig` 期间：
  - 将 `builtin-tinylab`、`builtin-neko` 映射为 `DefaultBuiltinID`（`builtin-neko-ojousama`）；
  - 既有单测 `internal/config/pet_config_test.go`、`internal/api/pet/handler_test.go`、`internal/pet/service_instance_test.go`、`internal/harness/ui_control_test.go` 同步更新为验证新默认 ID + 专门新增**旧 ID 自动迁移回归测试**。

### 2.3 WebView2 兼容性
- `Export .codex-pet`：使用 `fetch('/api/pet/export/' + encodeURIComponent(petId))` 获取 Blob 后通过临时 `<a download="...codex-pet">` 触发下载并在 `setTimeout` 中 `URL.revokeObjectURL`（携带当前管理 session cookie，无需裸跳未鉴权 URL）。
- `Show Pet Creation Guide`：优先调用 `apiPost('/pet/open-guide', {})`，由 Go 后端 `fsutil.OpenURL` 拉起系统默认浏览器（避免 WebView2 阻止 `window.open`）；仅当请求失败时回退 `window.open`。

---

## 3. 必须编写的测试与验证命令

### 3.1 新增/更新测试
- `internal/config/pet_config_test.go`：验证默认 `PetID == "builtin-neko-ojousama"`，且加载含 `builtin-tinylab` / `builtin-neko` 的旧 YAML 自动迁移。
- `internal/api/pet/handler_test.go`：
  - 验证 `GET /api/pet/state` 仅返回 `builtin-neko-ojousama` 且携带完整 `sprite.sheets`；
  - 验证 `GET /api/pet/manifest/builtin-neko-ojousama` 含 `locomotion`/`persona`/`combat`/`skills`；
  - 验证 `GET /api/pet/assets/builtin-neko-ojousama/{fileName}` 可读取全部 4 张图集且拒绝路径穿越；
  - **导出→再导入回环测试**：分别测试 `GET /api/pet/export/builtin-neko-ojousama`、自定义多图集 bundle 导出、自定义单图导出，并将每个 ZIP 响应体直接喂入 `Store.ImportBundleFromZIP` 验证全部无错导入；
  - 验证 `POST /api/pet/open-guide` 返回固定白名单 URL（测试期注入 mock opener 防止真拉起浏览器）。
- `web/desktop-pet.test.js`、`web/fighter-lab-pack.test.js`、`web/fighter-lab.test.js`、`web/demo-games.test.js`：同步更新默认 built-in 断言并验证 `Export .codex-pet` 与 `Show Pet Creation Guide` 按钮接线。

### 3.2 必须全部通过的验证命令
```powershell
# 1. 残留旧内置 SVG 扫描（除迁移映射常量与迁移测试外应无业务引用）
Test-Path web/static/pet/builtin-tinylab.svg
Test-Path web/static/pet/builtin-neko.svg
git grep -n "builtin-tinylab\.svg\|builtin-neko\.svg" -- internal/ web/

# 2. Go 全变体编译与竞态测试
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test -race ./internal/config/... ./internal/pet/... ./internal/api/pet/... ./internal/feature/... ./internal/harness/...

# 3. JS 回归测试与 i18n 校验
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

---

## 4. 强制文档同步与交接自检表

- 更新 `PROJECT_MAP.md`（顶部替换“最后核对”；更新 §10.29 `/api/pet/*` 端点、§13u `internal/pet`、§18.2 `web/static/pet/` 与 §24 速查表）并追加流水到 `docs/changelog/PROJECT_MAP.md`。
- 更新 `docs/assistant-architecture.md` §7 与 `docs/gamedemo-progress.md`（同步默认内置 Pet 升级及多角色异色变体说明）并追加各自 changelog。
- 更新 `docs/pet-demo-2d-plan/README.md`：Phase 3 实施状态标为 `[x] 待独立审核`。
- **交接自检**：
  - [ ] `builtin-tinylab.svg` 与 `builtin-neko.svg` 已彻底删除且无残留引用。
  - [ ] 新装与旧配置启动均无缝使用 `builtin-neko-ojousama`（4 图集完整播放）。
  - [ ] `Export .codex-pet` 对内置/自定义 bundle/单图全部支持导出→再导入零错误闭环。
  - [ ] `Show Pet Creation Guide` 通过 `POST /api/pet/open-guide` 打开固定白名单 URL，无开放重定向风险。
  - [ ] `PetFighter` / `PetBeatEmUp` / `Fighter Lab` 使用 `Neko Ojousama v3` 与异色镜像变体正常运行。
  - [ ] 未提前改动 Phase 4 的 7+1 Demo 形态或 Phase 5 的制作网页。
