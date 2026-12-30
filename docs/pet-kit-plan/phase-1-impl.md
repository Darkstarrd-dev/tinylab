# Phase 1（M1-A）详细实施文档：窗外退役 + `pet-kit` 底座 + 多 Pet 配置/扩展协议/记忆后端

> **阶段定位**：清掉 Windows 独立窗外宠物历史包袱；建立零依赖跨项目解耦内核 `web/static/pet-kit/` 的 L0/L1 基础三模块（`pet-runtime`、`actor-world`、`render2d`）；完成 Go 后端多 Pet 实例配置模型与平滑迁移、扩展 `pet.json` 只读透传、Pet 精简记忆原子存储 API，并同步升级 `pet-authoring-skill.js` 至 v3 规范。
>
> **前置条件**：无（首阶段；动工前请先通读 [`README.md`](README.md) 与 [`pet-bundle-authoring-guide.md`](pet-bundle-authoring-guide.md)）。

---

## 1. 范围边界（严格执行）

### In Scope（本阶段必须完成）
1. **窗外桌面宠物彻底退役**（删除独立 WebView2 窗口代码、页面、配置字段与关联单测，同时 100% 保护审批系统同名 `WindowToken`）。
2. **多 Pet 配置 Schema 与平滑保值迁移**（`PetConfig` 升级为「外观库 + `Instances[]` + `StageMode` + `Social`」，旧配置无损迁移）。
3. **扩展 `pet.json` v3 透传与 Authoring Skill 升级**（只读暴露 `persona`/`stats`/`combat`/`skills`/`puzzle`/`rpg` 扩展段 + 更新 `web/static/pet/pet-authoring-skill.js`）。
4. **Pet 精简记忆原子存储后端与 REST API**（`{configDir}/pets/memory/<instanceId>.json`，关系表 + 回忆列表 + 重置接口）。
5. **解耦内核 `web/static/pet-kit/` 骨架与基础三模块**（`pet-runtime.js`、`actor-world.js`、`render2d.js` + `index.js`/`package.json`/`README.md` + Node/Bun 无头测试）。

### Out of Scope（本阶段严禁越界）
- **不要修改** `internal/assistant/`、`internal/anysearch/`、`web/static/pet/pet-chat.js`（留待 Phase 2）。
- **不要将** `pet-overlay.js` 改造成多 Pet 物理碰撞舞台或编写社交调度逻辑（留待 Phase 3；本阶段仅删除 `pet-overlay.js` 中窗外模式残留判断，确保单主 Pet 原有窗内显示零回归）。
- **不要在** `settings_pet.js` 中编写多实例配置表单（留待 Phase 3；本阶段仅删除 `pet-modal-outside` 独立窗口开关行）。
- **不要编写** `input-core.js`、`combat-core.js`、`PetFighter`、`PetBeatEmUp`（留待 Phase 4–5）。

---

## 2. 任务 1：窗外桌面宠物彻底退役（精确文件与行号清单）

> **⚠️ 最高危防误删红线**：全仓中还有一套 `WindowToken` / `ValidateWindowToken` 属于**高危审批系统 `internal/approval.Broker`**（注入主控制台 WebView2 的 `window.__tinylabApprovalToken`），**严禁触碰**：
> - `internal/approval/broker.go` & `broker_test.go`
> - `host_webview_window.go:294`
> - `internal/api/approvals/` & `internal/api/approvals_session_test.go`
> - `internal/api/assistant/handler.go:31, 546` & `advanced_mode_test.go:255`
> - `internal/api/uibridge/handler.go:88` & `handler_test.go:214, 240`
> - `internal/api/sse/mux.go:33, 276` & `mux_test.go:33` & `internal/api/router.go:908-909`
> - `internal/harness/batch4_observability.go:101` & `batch4_observability_test.go:714`

### 2.1 `[DELETE]` 整文件删除（共 6 个）
1. `host_pet_window.go`（独立透明 WebView2 窗外宠物宿主与托盘宠物项）
2. `host_pet_stub.go`（对应非 Windows/无 webview 构建桩）
3. `internal/pet/placement.go`（窗外屏幕坐标与四角计算）
4. `internal/pet/placement_chat_test.go`（对应单测）
5. `web/static/pet-window.html`（独立透明窗 HTML）
6. `web/static/pet/pet-window.js`（独立透明窗脚本）

### 2.2 `[MODIFY]` 精准清理引用点
- **`host_tray_windows.go`**：删除 L77 `_ = addPetMenuItem(hctx)` 与 L84-85 `closePetWindow()`。
- **`host_webview_tray_i18n.go`**：删除 L199 `applyTrayPetLang(lang)`。
- **`host_webview_window.go`**：删除仅被 `host_pet_window.go` 引用的死代码 `type tagPOINT`（L427-429）和 `func setTransparentBackground`（L451-467）；**绝对保留 L294 审批系统 `WindowToken`**。
- **`internal/app/host.go`**：移除 `HostContext.Pet *pet.Service` 字段（L19-20）及 `internal/pet` import（若不再引用）。
- **`internal/app/app.go`**：
  - 保留 `a.petService` 初始化与 `a.petService.Close()`（L607-608，用于停止内部 timer）；
  - 移除 `HostContext{ Pet: a.petService }`（L555）；
  - 核查 `a.savePetConfig`（L634-654）与 `petSaveMu`（L80）：移除仅由窗外宿主调用的 `SaveAnchor`/`RequestMoveInside`/`RequestHide`/`ToggleFromTray` 后，若 `pet.Service` 不再需要 `ConfigSaver` 回调，可一并简化 `NewService` 签名或保留给后端内存态服务（推荐移除无用 `ConfigSaver` 与独立锁 `a.petSaveMu`，所有配置保存统一经 `apibase.Deps.SaveConfigAndReload` 单锁串行化，顺手消除三锁不互斥隐患！）。
- **`internal/feature/feature.go:147`（强校验必改！）**：从 `Core` `StaticFiles` 中移除 `"pet-window.html"` 和 `"pet/pet-window.js"`；**同步登记新增的 `pet-kit/*.js` 文件**（详见任务 5），否则 `TestAssetsExistOnDisk` 直接报错。
- **`internal/pet/types.go`**：移除 `Snapshot.WindowSupported`（L117）、`Snapshot.WindowOpen`（L118）、`WindowController` 接口（L121-128），更新包注释。
- **`internal/pet/service.go`**：
  - 移除 `winCtrl`、`windowToken`、`onTraySync` 字段及相关 `crypto/rand`/`crypto/subtle`/`encoding/hex` import；
  - 移除 `generateWindowToken`、`WindowToken`、`ValidateWindowToken`、`SetWindowController`、`SetTraySyncCallback`、`NotifyWindowStateChanged`、`SaveAnchor`、`RequestMoveInside`、`RequestHide`、`ToggleFromTray` 及各状态变更函数中 `wc.Sync(snap)` 分支；
  - `Close()` 保留停止 `errorTimer`/`waveTimer`/`actionTimer` 逻辑。
- **`internal/pet/pet_test.go`**：移除 `TestPlacementClampingAndAnchorRoundTrip`（L320-345）。
- **`internal/api/pet/register.go` & `handler.go` & `handler_test.go`**：
  - 移除 `readAuthMiddleware` 的 `X-Pet-Token` / `petToken` 旁路鉴权，所有 `/api/pet/*` 路由统一受标准 `authMW` 保护；
  - `PATCH /api/pet/config` 移除 `OutsideWindow`/`Anchor`/`ClearAnchor` 字段；
  - `handler_test.go` 更新 L138-164（移除 `WindowToken` 旁路用例，**保留** L165-193 认证态 wake 与 PNG 上传测试）。
- **`internal/api/settings/register.go`**：`PetPatch`（L1032-1044）与 `applyPetUpdates`（L1048-1077）移除 `OutsideWindow`/`Anchor`/`ClearAnchor`。
- **`internal/harness/batch3_system.go:615-631`**：更新 `onlyModel` 判定条件（移除已删的 `OutsideWindow`/`Anchor`/`ClearAnchor` 字段引用，新增多实例字段判空，确保仅改 `pet.model` 仍归 `L1_LOW`，修改实例列表/社交配置/启停归 `L2_HIGH`）。
- **`web/static/app-ui-bridge.js`**：移除 `internal.pet_chat.toggle` 分支（L547-573）与顶部注释（L8）；同步更新 `web/ui-bridge.test.js`（L149-205，**注意保留末尾审批层拦截 `navigate` 的覆盖断言**）。
- **`web/static/pet/pet-overlay.js`**：移除 `snap.windowSupported` 右键「弹出桌面窗口」菜单项（L116-123）与 `shouldShowInWindow` 中的 `outsideWindow` 判定（L284）；**保留** `window.getPetChatDialogRect()` 窗内停靠联动。
- **`web/static/pet/pet-engine.js`**：移除 `PET_WINDOW_BOB_PX`、`screenPoint`、`steppedBob` 窗外分支与 `?petToken=` 拼接逻辑（保持 `resolvePetModel(snap)` 向后兼容忽略多余第 2 参）；同步更新 `web/desktop-pet.test.js`（L693/717-719/861/1097）。
- **`web/static/settings/settings_pet.js`**：移除 `pet-modal-outside` 开关行（L240/246/361-377）；**不可误删** `settings-assistant-adv-outside`（Advanced Mode 允许越界工作区开关）；同步清理 `web/settings-assistant-modal.test.js` mock 中的 `outsideWindow`/`windowSupported`。
- **`web/static/i18n.js`**：移除 `petOutsideWindow*` / `petPopOutWindow`（en L1813-1815, 1851；cn L3679-3681, 3717），改写 `desktopPetDesc` 去掉“独立透明窗口”表述。

---

## 3. 任务 2：多 Pet 配置模型与平滑保值迁移

### 3.1 `[MODIFY]` `internal/config/types.go`

移除 `PetAnchor`、`PetConfig.OutsideWindow`、`PetConfig.Anchor`，扩展为多实例配置模型：

```go
const (
	PetStageModeGround = "ground" // 默认：底部地平线巡逻防遮挡
	PetStageModeFree2D = "free2d" // 全视口 2D 自由漫游

	DefaultPetInstanceID     = "default"
	DefaultSocialCooldownSec = 120
	DefaultSocialMaxTurns    = 3
	DefaultMemoryCompactAt   = 12
	MaxPetInstances          = 12
)

type PetTraits struct {
	Liveliness  float64 `yaml:"liveliness,omitempty" json:"liveliness"`   // 0..1，默认 0.6
	Aggression  float64 `yaml:"aggression,omitempty" json:"aggression"`   // 0..1，默认 0.4
	Sociability float64 `yaml:"sociability,omitempty" json:"sociability"` // 0..1，默认 0.7
	Caution     float64 `yaml:"caution,omitempty" json:"caution"`         // 0..1，默认 0.5
}

type PetPosition struct {
	X float64 `yaml:"x" json:"x"`
	Y float64 `yaml:"y" json:"y"`
}

type PetInstanceConfig struct {
	ID               string       `yaml:"id" json:"id"`                                     // UUID 或 "default"
	PetID            string       `yaml:"petId" json:"petId"`                               // 指向 builtin 或 customPets[].id
	Name             string       `yaml:"name,omitempty" json:"name,omitempty"`             // 昵称（<= 24 rune）
	Enabled          *bool        `yaml:"enabled,omitempty" json:"enabled"`                 // 默认 true
	IsPrimary        bool         `yaml:"isPrimary,omitempty" json:"isPrimary,omitempty"`   // 主实例标记
	Size             int          `yaml:"size,omitempty" json:"size"`                       // [60, 360]，默认 180
	Model            string       `yaml:"model,omitempty" json:"model,omitempty"`           // 独立对话与社交模型
	PersonaPrompt    string       `yaml:"personaPrompt,omitempty" json:"personaPrompt,omitempty"`
	Traits           *PetTraits   `yaml:"traits,omitempty" json:"traits,omitempty"`
	WebSearchEnabled bool         `yaml:"webSearchEnabled,omitempty" json:"webSearchEnabled"`
	HarnessEnabled   *bool        `yaml:"harnessEnabled,omitempty" json:"harnessEnabled"`   // 主实例默认 true，新建副实例默认 false
	CombatArchetype  string       `yaml:"combatArchetype,omitempty" json:"combatArchetype,omitempty"` // ""|"shoto"|"rushdown"|"heavy"
	Position         *PetPosition `yaml:"position,omitempty" json:"position,omitempty"`
}

type PetSocialConfig struct {
	AutonomousEnabled bool `yaml:"autonomousEnabled,omitempty" json:"autonomousEnabled"` // 默认 false（严格防烧 Token）
	CooldownSec       int  `yaml:"cooldownSec,omitempty" json:"cooldownSec"`             // [30, 3600]，默认 120
	MaxTurns          int  `yaml:"maxTurns,omitempty" json:"maxTurns"`                   // [2, 6]，默认 3
	MemoryCompactAt   int  `yaml:"memoryCompactAt,omitempty" json:"memoryCompactAt"`     // [6, 32]，默认 12
}

type PetConfig struct {
	Enabled    bool                `yaml:"enabled,omitempty" json:"enabled"`
	Visible    *bool               `yaml:"visible,omitempty" json:"visible"`
	StageMode  string              `yaml:"stageMode,omitempty" json:"stageMode"` // "ground" | "free2d"
	Social     PetSocialConfig     `yaml:"social,omitempty" json:"social"`
	Instances  []PetInstanceConfig `yaml:"instances,omitempty" json:"instances"`
	// 向后兼容镜像字段：始终与主实例同步，保护旧单 Pet 消费者与 Harness L1_LOW pet.model 契约
	PetID      string              `yaml:"petId,omitempty" json:"petId"`
	Model      string              `yaml:"model,omitempty" json:"model"`
	Size       int                 `yaml:"size,omitempty" json:"size"`
	CustomPets []CustomPet         `yaml:"customPets,omitempty" json:"customPets,omitempty"`
}
```

### 3.2 `[MODIFY]` `internal/config/persistence.go` & `defaults.go`

1. **`persistence.go:178-189` (`deprecatedFieldPaths`)**：追加：
   ```go
   {"pet", "outsideWindow"},
   {"pet", "anchor"},
   ```
   确保含 `outsideWindow`/`anchor` 的旧 `config.yaml` 经 Pattern B 自动剥离并回写，同时保持 `KnownFields(true)` 对真实拼写错误严格报错。
2. **`defaults.go` (`FinalizePetConfig`)**：
   - `StageMode` 归一化为 `"ground"` 或 `"free2d"`（默认 `"ground"`）。
   - `Social` 归一化：`CooldownSec` 夹紧 `[30, 3600]`（0→120）、`MaxTurns` 夹紧 `[2, 6]`（0→3）、`MemoryCompactAt` 夹紧 `[6, 32]`（0→12）。
   - **平滑保值迁移**：若 `len(p.Instances) == 0`，自动以 `p.PetID`（空→`DefaultBuiltinID`）、`p.Model`、`p.Size`（默认 180）、`HarnessEnabled=true` 构造首条主实例 `ID: "default", IsPrimary: true`；若已有 `Instances`，确保仅有一个 `IsPrimary: true`（无则取首条）、ID 去重与合法化、裁上限 `MaxPetInstances`、夹紧 `Size` 和 `Traits` 到 `[0, 1]`、并在结尾将主实例的 `PetID`/`Model`/`Size` 反向镜像写回顶层兼容字段。
   - 当旧字段（`pet.petId`/`pet.model`/`pet.size`）被 `PATCH /api/pet/config` 或 `PATCH /api/settings` 更新时，同步更新主实例对应字段，保证双向一致。

### 3.3 `[MODIFY]` `internal/api/pet/handler.go` & `register.go` & `internal/api/settings/register.go`

新增/升级路由（全部在 `authMW` 保护下）：
- `PATCH /api/pet/config`：支持更新 `enabled`、`visible`、`stageMode`、`social`、`petId`/`model`/`size`（同步主实例）、及整表替换或局部调整 `instances`。
- `POST /api/pet/instances`：新增场上 Pet 实例（校验 `len < MaxPetInstances`、`petId` 存在、生成 UUID、非主实例默认 `harnessEnabled: false`），原子落盘并返回 `{instance, state}`。
- `PATCH /api/pet/instances/{id}`：presence-aware 局部更新单只实例的 `petId`/`name`/`enabled`/`size`/`model`/`personaPrompt`/`traits`/`webSearchEnabled`/`harnessEnabled`/`combatArchetype`/`position`。
- `DELETE /api/pet/instances/{id}`：删除实例（至少保留 1 只实例；删除主实例时自动顺延首条为新主实例；同步清理对应记忆文件）。
- `DELETE /api/pet/custom/{id}`：删除自定义外观资产时，将所有引用该 `petId` 的 `Instances[]` 回退至 `DefaultBuiltinID`。
- `internal/api/settings/register.go`：`PetPatch` 同步支持 `StageMode *string`、`Social *PetSocialPatch`、`Instances *[]config.PetInstanceConfig`。

---

## 4. 任务 3：扩展 `pet.json`（v3）只读透传与 Authoring Skill 升级

### 4.1 `[MODIFY]` `internal/pet/store.go` & `internal/api/pet/handler.go`

1. 在 `internal/pet/store.go` 新增受控只读方法：
   ```go
   // ReadManifestExtras 读取自定义 Bundle 磁盘上的 pet.json，仅提取白名单扩展段
   // (schemaVersion, description, persona, stats, combat, skills, puzzle, rpg)，
   // 严禁返回宿主机绝对路径或非白名单原始字段。
   func (s *Store) ReadManifestExtras(pet config.CustomPet) (map[string]any, error)
   ```
   - 安全守卫：`IsValidUUID(pet.ID)`、`pet.Kind == "bundle"`、`os.Lstat` 拒符号链接、`Size() <= MaxManifestBytes`、`EvalSymlinks` 严格包含于 `s.root`。
   - 对非 bundle（单图或内置 SVG）返回 `{}`（200 OK，无错，前端直接走默认兜底原型）。
2. 在 `internal/api/pet/register.go` 注册：`GET /api/pet/manifest/{id}`
   - 支持内置 ID（`builtin-tinylab` / `builtin-neko`，返回对应内置默认扩展摘要，如默认原型 `shoto` / `rushdown`）与自定义 UUID（查 `FindCustomPet` 后调 `ReadManifestExtras`）。
   - 响应头附 `X-Content-Type-Options: nosniff`、`Cache-Control: private, max-age=300`。

### 4.2 `[MODIFY]` `web/static/pet/pet-authoring-skill.js`
- 升级 `SKILL_VERSION = '3.0.0'`。
- 将 [`pet-bundle-authoring-guide.md`](pet-bundle-authoring-guide.md) 中的 `schemaVersion: 3` 扩展字段定义（`persona` / `stats` / `combat` / `skills` / `puzzle` / `rpg`）、战斗动作帧表（统一面朝右、脚底锚点、`256×256` 宽幅格）、6 项打包自检清单同步更新进 `SKILL_MARKDOWN`，保证用户在 Settings 点「复制技能文档」得到的就是最新 v3 完整规范。

---

## 5. 任务 4：Pet 精简记忆原子存储后端（`internal/pet/memory.go`）

### 5.1 `[NEW]` `internal/pet/memory.go` & `memory_test.go`

磁盘落点：`{petsDir}/memory/<instanceId>.json`（目录 `0700`，文件 `0600`，`fsutil.AtomicWrite` 原子写入，单实例互斥锁保护）。

```go
const (
	MaxPetMemoryBytes     = 16 * 1024 // 单 Pet 记忆硬上限 16 KiB，防止膨胀
	MaxPetMemoryEntries   = 32        // 原始条目上限（默认 >12 时由前端/调度器触发异步压缩）
	MaxPetSummaryBullets  = 8         // 归纳后的长期精简要点上限
	MaxPetRelations       = 32
)

type PetRelation struct {
	TargetID     string `json:"targetId"`
	TargetName   string `json:"targetName,omitempty"`
	Affinity     int    `json:"affinity"`     // -100 .. +100，默认 0
	Label        string `json:"label,omitempty"` // 如 "熟人"/"损友"/"挚友"/"劲敌"
	Interactions int    `json:"interactions"`
	UpdatedAt    int64  `json:"updatedAt"`
}

type PetMemoryEntry struct {
	ID            string `json:"id"`
	PeerID        string `json:"peerId,omitempty"`
	PeerName      string `json:"peerName,omitempty"`
	Summary       string `json:"summary"`        // <= 180 字符精简一句话回忆
	RelationDelta int    `json:"relationDelta,omitempty"`
	CreatedAt     int64  `json:"createdAt"`
}

type PetMemoryFile struct {
	Version          int                    `json:"version"` // 1
	InstanceID       string                 `json:"instanceId"`
	Relations        map[string]PetRelation `json:"relations"`
	LongTermNotes    []string               `json:"longTermNotes"`    // 定期归纳压缩后的精简要点
	RecentMemories   []PetMemoryEntry       `json:"recentMemories"`   // 最近交互回忆队列
	LastCompactedAt  int64                  `json:"lastCompactedAt,omitempty"`
	UpdatedAt        int64                  `json:"updatedAt"`
}
```

- 安全校验：`instanceId` 严格校验 `^[A-Za-z0-9_-]{1,64}$`（拒路径遍历）；写入前校验并按上限自动截断旧 `RecentMemories` 使 JSON 严格 `<= MaxPetMemoryBytes`。
- 暴露 API（挂载于 `internal/api/pet/register.go`）：
  - `GET /api/pet/instances/{id}/memory`：返回 `PetMemoryFile`（不存在时返回合法空结构而非 500）。
  - `PUT /api/pet/instances/{id}/memory`：写入/更新记忆（支持关系更新、追加回忆、或提交归纳后的 `longTermNotes` + 裁剪后 `recentMemories`）。
  - `POST /api/pet/instances/{id}/memory/reset`：清空该实例全部关系与回忆并原子落盘（返回新空结构，供 Settings 重置按钮调用）。

---

## 6. 任务 5：建立零依赖解耦内核 `web/static/pet-kit/`（基础三模块）

> **铁律**：`web/static/pet-kit/` 下**所有文件**均为零外部依赖 UMD/ESM 兼容原生 JS，严禁引用任何 TinyLab 全局变量或 `/api/` URL；同时登记进 `internal/feature/feature.go` 与双 HTML（`web/static/index.html`、`web/static/index-nopg.html`，加载顺序位于 `pet-engine.js` 之前）。

### 6.1 `[NEW]` 文件清单与接口契约

1. **`web/static/pet-kit/package.json`**：声明 `"name": "@tinylab/pet-kit"`, `"version": "0.1.0"`, `"main": "./index.js"`, `"dependencies": {}`。
2. **`web/static/pet-kit/README.md`**：说明设计原则、目录结构、Node/Browser 引入方式与 Adapter 注入约定（Phase 5 封板补齐多品类完整示例）。
3. **`web/static/pet-kit/pet-runtime.js`**（导出 `PetKit.Runtime`）：
   - `DEFAULT_ARCHETYPES`：内置 3 套完整差异化默认原型定义（`shoto` 均衡波升、`rushdown` 高速连段、`heavy` 重击蓄力——含默认 `stats`、`combat` 框与基础招式骨架，供 Phase 4 扩充完整招式细节）。
   - `keyMagenta(imageData)` / `detectFramesFromImageData(imageData)`：零依赖抠图与自动切帧算法（与 `pet-engine.js` 算法等价，供全项目统一复用）。
   - `resolveCharacterProfile(manifest, overrides)`：合并 `pet.json` v1/v2/v3 扩展段 + 实例覆盖 + 默认原型兜底，输出规范化 `CharacterProfile`（含动画表、`persona`、`stats`、`combat`、`skills`）。
   - `createSpriteClock(profile, opts)`：**纯 JS 固定时钟动画播放器**（支持 `setAnimation(name, opts)`、`step(dtMs)`、`getCurrentFrame()`、`setPaused(bool)`、`replay()`、`onAnimationEnd`），精准支持 `frameDurationsMs` 不等长帧、`col` 偏移、`loop: false` + `next` 自动衔接、以及战斗态按逻辑帧直接指定帧进度（`setNormalizedProgress(t)`）。
   - `createAssetLoader(adapter)`：通过外部注入 `adapter.resolveUrl(petId, fileName)` 与 `adapter.loadImage(url)` 加载并 LRU 缓存去洋红后的 `ImageBitmap` / 离屏 Canvas（含 `revoke(petId)` 清理）。
4. **`web/static/pet-kit/actor-world.js`**（导出 `PetKit.ActorWorld`）：
   - 统一 3 轴实体结构：`{ id, x, y, z, vx, vy, vz, radius, halfW, height, zHalf, facing, grounded, mass, solid, pinned, meta }`。
   - `createWorld(config)`：
     - `config.mode`：`"ground"` | `"free2d"` | `"side2d"` | `"belt25d"`；
     - `config.bounds`：`{ minX, maxX, minY, maxY, minZ, maxZ }`；
     - `config.gravity`（`"ground"` / `"side2d"` / `"belt25d"` 启用，`"free2d"` 为 0）。
   - `addActor(spec)` / `removeActor(id)` / `getActor(id)` / `listActors()` / `setMode(mode, bounds)`。
   - `step(dtSec)`：固定步长积分 + 边界夹紧 + **确定性两两实体防穿透分离解算**：
     - `ground` / `side2d`：水平 Pushbox 分离（`pinned` 如拖拽中角色拥有高权重，主动推开未固定角色并回调 `onCollision(a, b, normal)`）；
     - `free2d` / `belt25d`：`(x, z)` 平面圆形/椭圆最小平移向量（MTV）分离，避免重叠穿透。
5. **`web/static/pet-kit/render2d.js`**（导出 `PetKit.Render2D`，Phase 1 基础版）：
   - `drawPetFrame(ctx, frameSource, opts)`：支持单个轻量 `<canvas>` 或大舞台 Canvas 2D 绘制，自动处理 `facing` 水平翻转、脚底中心对齐、DPR 高清缩放、受击闪白（`flashAlpha`）、透明与缩放比例。
   - `drawGroundShadow(ctx, x, z, radius, yHeight)`：按跳跃高度 `yHeight` 动态缩小淡化的可选脚底椭圆投影（仅程序化绘制，遵循美术规范不在精灵帧内固化阴影）。
6. **`web/static/pet-kit/index.js`**：汇总挂载 `window.PetKit = { VERSION, Runtime, ActorWorld, Render2D }` 与 `module.exports`。

---

## 7. 必须编写的测试与验证命令

### 7.1 新增/更新单测
- `internal/config/pet_config_test.go`：覆盖旧配置含 `outsideWindow: true` + `anchor` 自动剥离迁移、旧单 Pet 字段无损迁移至 `Instances[0]`、拼写错误仍严格报错、多实例夹紧与保存回读。
- `internal/pet/memory_test.go`：覆盖原子读写、非法 ID 拒路径遍历、16 KiB 上限保护、Reset 清空。
- `internal/pet/pet_test.go`：覆盖 `ReadManifestExtras` 读 v3 扩展段、拒符号链接、非 bundle 安全返回空。
- `internal/api/pet/handler_test.go`：覆盖实例 CRUD、`/api/pet/manifest/{id}`、`/api/pet/instances/{id}/memory*`、移除 `petToken` 旁路后未认证一律 401。
- **`web/pet-kit-core.test.js`（新增，零 DOM Node/Bun 无头测试）**：
  - `SpriteClock` 匀速/不等长帧/`loop:false -> next`/暂停/重播确定性测试；
  - `resolveCharacterProfile` v1/v2/v3 合并与 3 套默认原型兜底测试；
  - `ActorWorld` 在 `ground`、`free2d`、`side2d`、`belt25d` 四种模式下的边界夹紧、拖拽推开与防穿透分离断言（步进后任意两 solid 实体重叠量为 0）。

### 7.2 必须全部通过的验证命令
```powershell
go build ./...
go build -tags "tray webview" ./...
go build -tags "tray webview playground" ./...
go test ./internal/config/... ./internal/pet/... ./internal/api/pet/... ./internal/feature/... ./internal/harness/... ./internal/api/settings/...
node web/pet-kit-core.test.js
node web/desktop-pet.test.js
node web/settings-assistant-modal.test.js
node --test web/pet-chat.test.js web/pet-engine-dblclick.test.js web/pet-model-picker.test.js web/ui-bridge.test.js
```

---

## 8. 强制文档同步与交接自检表

本阶段代码全部通过测试后，**必须在同一改动内更新**：
- `PROJECT_MAP.md`：替换顶部“最后核对”行；移除 `host_pet_window.go` / `host_pet_stub.go` / `placement.go` / `pet-window.*`；新增 `internal/pet/memory.go` 与 `web/static/pet-kit/` 条目；过程叙述追加到 `docs/changelog/PROJECT_MAP.md` 顶部。
- `docs/assistant-architecture.md`：替换顶部“最后核对”行；§7 删除窗外独立窗口描述，更新为纯窗内多实例配置/记忆与扩展协议基线；过程叙述追加到 `docs/changelog/assistant-architecture.md`（若尚无则新建）。
- `docs/config-registry-state-architecture.md`：更新 `PetConfig` 新 Schema 与 Pattern B 废弃路径列表。
- `docs/pet-kit-plan/README.md`：将 Phase 1 实施状态更新为 `[x] 待独立审核`。

**交接自检**：
- [ ] 全仓搜索 `host_pet_window`/`pet-window`/`OutsideWindow`/`WindowController`/`PickChatCornerBounds` 归零（除历史归档/changelog）。
- [ ] 审批系统 `approval.Broker.WindowToken` 相关代码与测试完好无损。
- [ ] `web/static/pet-kit/` 静态扫描零 TinyLab 强耦合符号。
- [ ] 所有构建变体与 Go/JS 测试全绿。
