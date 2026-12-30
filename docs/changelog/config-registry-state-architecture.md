## 2026-12-30 — `AssistantConfig` 退役旧精灵字段（Pattern B 迁移）与 `ResolveAssistantDir` 移除

- `internal/config/types.go` 移除 `AssistantAction`、`AssistantPreset` 及 `AssistantConfig.{Actions,Presets}`；`defaults.go` 移除对应 actions 归一化。
- `internal/config/persistence.go` 将 `assistant.actions`、`assistant.presets` 加入 `deprecatedFieldPaths`（Pattern B 自动剥离迁移并回写），移除 `convertLegacyAssistantFields`，保留未知字段严格报错契约（`assistant_migration_test.go` 验证）。
- `internal/config/paths.go` 删除零调用死函数 `ResolveAssistantDir`。
- `internal/api/settings/register.go::AssistantPatch` 移除 `Actions`/`Presets`；前端 `AdvancedMode` 配置迁入 `web/static/settings/settings_pet.js`，移除独立 Settings Assistant 弹窗与 `settings_assistant.js`。

## 2026-12-25 — `TraceConfig.RedactSensitive` 本地调试脱敏开关

- `TraceConfig` 新增 `RedactSensitive *bool`（`redactSensitive,omitempty`，未设置/nil 时 `ShouldRedactSensitive()` 返回 `true` 保持向后兼容），`PATCH /api/settings` 按指针 presence-aware 合并，修改其他 `trace.*` 字段不重置该开关；Settings Request Tracing 弹窗新增切换与告警提示；该字段对 Harness 严格不可见不可改。

## 2026-12-25 — 桌面宠物配置 `Config.Pet` 与 `{configDir}/pets/`

- `internal/config/` 新增 `PetConfig`（`yaml/json:"pet,omitempty"`，向后兼容旧 `config.yaml`）、`DefaultPetConfig`/`FinalizePetConfig` 与 `ResolvePetsDir`，配套 `pet_config_test.go`。
- `internal/api/settings/register.go` 暴露 `pet` 并通过 presence-aware `petPatch` 与 `apibase.Deps.PetSettingsFn` 热同步至 `pet.Service`；实时动画态仅驻内存不落盘 `state.yaml`。

## 2026-12-25 — AssistantConfig 重构与旧宠物字段自动迁移

- `Config.Assistant` 移除旧桌面小精灵字段 `model`/`enabled`/`debug`（加入 `persistence.go::deprecatedFieldPaths` 自动迁移剥离），新增 `exposureStrategy`/`approvalPolicy`/`maxSteps`。

## 2026-12-23 — Local Engine Provider 类型、排序与绑定

- 新增 `APITypeLocalEngine`/`IsLocalEngine`，Provider API 支持空字段创建、engine 绑定和删除解绑；ReorderProvider 按展示索引固定 Local Engine 在前。

## 2026-12-22 — local engine 阶段 5：provider_update reload 权限重算

- Harness provider_update 改用 saveConfigAndReload，BaseURL 变更后 reload hook 重算 runtimeAllowPrivateNetwork 并清除非 loopback 残留。

## 2026-12-22 — local engine 阶段 4：运行时私网权限不持久化

- managed loopback provider 的私网管理探测权限改为进程内 overlay；不修改持久化 `Provider.AllowPrivateNetwork`，registry reload hook 在启用/解绑后重新计算并清除残留。

## 2026-12-22 — local engine 阶段 2 配置开关

- `LocalEnginesConfig` 增加 `enabled`（omitempty），canonical YAML 支持 `enabled + engines`，同时保留直接 ID map/sequence 兼容解码；旧配置和空段行为不变。
- app 仅在 `enabled=true` 时创建本地引擎管理器；配置定义仍不持久化运行时进程状态到 state.yaml。

## 2026-12-22 — local engine 阶段 1 配置层

- `Config.LocalEngines`/`local_engines.go` 增加可选 EngineSpec/ProfileSpec 模型、严格 unknown-field 和 loopback/port/override 校验，以及旧配置零值兼容与空段 omitempty 测试。
- `persistence.go` 的严格解码和 Save 增加 localEngines 校验；`defaults.go` 只填 host/timeout/health 零值，不选择真实引擎或端口。运行时状态不写 state.yaml。

## 2026-12-20 — feat/freehub-adjust 阶段 A：WebHub 移除（本文档同轮）

- IsBridgedAPIType 仅剩 jethub（桥接 Provider 不落盘行为不变）；ResolveWebHubDir 删除；{configDir}/webhub/ 磁盘数据保留可手动清理。 详见 docs/changelog/PROJECT_MAP.md 同轮条目。

# config-registry-state-architecture.md — 变更日志

> 本文件存放 `docs/config-registry-state-architecture.md` 顶部「最后核对」行的历史流水与变更过程叙述（最新在上）。正文只保留当前态事实。

## 2026-12-20 · Harness 审核返工轮增补（IsBridgedAPIType 归一化）

- **P1-3 关联**：`IsBridgedAPIType` 改为 ToLower+TrimSpace 归一后比较（" JETHub "/"WEBHUB" 等变体同样命中落盘剥离）；`harness.IsFreeHubProvider`/`FreeHubKind` 同口径归一并拦截精确名（id=="jethub"/"webhub"）。回归：rework_regression_test.go TestFreeHubGuardNormalization。


## 2026-12-20 · Harness 配置扩展（HarnessConfig / ModelDef.Capabilities / 桥接剥离 / token 加密）

- **范围**：AI 友好可用性管理端口（MCP + /api/harness）的配置层落地，设计方案见主人批准的最终修订版。
- **`Config.Harness`**：`HarnessConfig{Port(默认 0=复用主服务),Token,ReadOnly,MaxInvokeBodyMB(默认 8,夹紧 64),MaxConcurrency(默认 8,夹紧 64),StreamTimeoutSec(默认 120,夹紧 300)}`；`finalizeConfig` 回填+夹紧；`validate.go` 不动（Port 无约束——0 为复用主服务的合法值）。
- **`ModelDef.Capabilities []string`**：原子能力标签（text/vision/video/audio/image-generate/image-edit/embedding/reasoning/tools），与请求协议（TextProtocol/ImgProtocol/Protocols）正交；`modalityProfile` 7 个快捷映射；历史无值时 `harness.InferCapabilities` 按 Kind/Note 关键词只读推断（`capabilitySource="inferred"`），不破坏原配置。
- **落盘剥离**：`Save` 前 `stripBridgedProviders` 复制一份跳过 `APIType==jethub/webhub`（`IsBridgedAPIType` 导出供 registry/webhub 复用）——这些 Provider 由 jethub Bridge 启动时动态注册，写进 config.yaml 会在重启后产生重复/过期副本；内存配置不变。
- **token 加密**：`encryptKeysCopy` 同步加密 `Harness.Token`（与 API key 同 AES-256-GCM 链路、`enc:` 前缀；任一失败 Save 拒绝落盘）；`Load`/`finalizeConfig` 解密，失败置空（fail-closed 兜底：宁可不放行也不带错误 token 运行）。
- **settings API**：`GET /api/settings` 增 `harness{port,readOnly,hasToken,maxInvokeBodyMB,maxConcurrency,streamTimeoutSec}`（token 永不回显）；`PATCH` 支持 harness 段（空串 token=保持不变）→ `applyHarnessConfig` 热更新（含次级端口起停）。
- **回归测试**：`internal/config/harness_persistence_test.go`（token 加密回读/桥接剥离/默认与夹紧）。
- **「最后核对」行**：替换顶部 2026-11-20 行（该行内容已在本 changelog 归档）；下方历史堆叠行为规则生效前遗留，未动。


## 2026-11-20 · GalleryExcludeConfig（Gallery Hash 排除配置与向后兼容默认）

**需求：** 为 Gallery Hash 排除功能新增持久化配置 `galleryExclude`（`enabled` 开关、`scope`: `"tail"|"head"|"all"`、`count`: 扫描数量），要求老版本不含该段的 `config.yaml` 启动零报错并默认启用（`enabled: true, scope: "tail", count: 10`），Settings 支持只开关或部分字段 PATCH。

**配置实现：** `internal/config/types.go` 新增 `GalleryExcludeConfig`（`yaml/json:"galleryExclude,omitempty"`）与 `Config.GalleryExclude`；`internal/config/defaults.go` 在 `DefaultConfig()` 与 `FinalizeGalleryExcludeConfig` 设为 `Enabled: true, Scope: "tail", Count: 10`；`finalizeConfig(cfg, raw)` 通过 `!bytes.Contains(raw, []byte("galleryExclude"))` 区分「老配置缺省该段 → 默认 Enabled=true」与「用户显式 `enabled: false`」，随后统一归一化 `Scope`/`Count`（`count` 钳位 1..100000）。Settings API（`internal/api/settings/register.go`）在 `getSettings` 返回 `galleryExclude` 并在 `updateSettings` 使用全指针 presence-aware `galleryExcludePatch`（校验 `scope` ∈ `all/head/tail`、`count` ∈ `[1, 100000]`，无效值返回 400）。哈希数据本身不进 `config.yaml` 或 `state.yaml`，而是存入独立可读 TSV `{configDir}/excludehash.txt`（`internal/gallery/exclude_store.go`）。

## 2026-10-08 · Systray 快捷键分区（OS 级全局热键，配置链路零 schema 变更）

**需求：** Settings → Shortcut Settings 弹窗新增 Systray 分区，两个 **系统全局**（OS 级，非 App 内）热键：Open Browser = Ctrl+Shift+T、Open Console = Ctrl+Alt+Shift+T，功能对应托盘菜单的两个选项，保存后即时生效。

**配置侧结论：** `ShortcutBinding`/`ShortcutsConfig`/`Config.Shortcuts` 与 GET/PATCH 流转**原样复用**，无任何 schema/API 改动——systray 只是两个新 action ID（`systray.open-browser`/`systray.open-console`）写进既有覆盖 map；`finalizeConfig` 的 nil→空 map 归一继续兜底。

**新增消费方（internal/hotkey/，PROJECT_MAP §13r）：** 生效绑定 = 用户覆盖 ?? Go 侧 `defaultBindings` 内置默认（镜像前端 `web/static/shortcuts.js` systray 预设，`web/systray-shortcuts.test.js` 同时断言两侧防漂移）；`convergeRuntime` 尾部 `hotkey.SetBindings(cfg.Shortcuts)` 使 settings PATCH 与 POST /api/reload 双路径即时重注册（app.Run 启动时同样调用 + `hotkey.Start`）；无 handler 的 action（如 tray-only 构建的 Open Console）不向 OS 注册，组合键让给其他程序。

**核对行替换：** F-08 状态持久化分级叙述下移本文件上一条。

## 2026-10-05 · F-08 状态持久化分级（Manager 双去抖通道）

**背景：** `docs/ProjectAnalysis.md` F-08——每次成功选 key 都触发 `ScheduleWrite`（500ms 去抖全量快照写），高 QPS 下 state.yaml 每 500ms 重写一次。修复方向：把"必须持久化"（锁、配额）与"尽力持久化"（统计数据）分级。

**Manager 侧实现（`internal/state/manager.go`）：**

- 新增 `DefaultStatsDebounce = 30 * time.Second` 常量与 `statsDebounce` 字段（`NewManager` 初始化为 30s）。
- 新增 `statsPending`/`statsTimer` 与 `ScheduleStatsWrite`/`flushStats`——与关键态 `ScheduleWrite`/`flushNow` 完全同构的独立通道。
- **双通道互不取消**：关键态 timer 不因统计态写入而重置/推迟（500ms 契约不变），反之亦然；任一 timer 触发都调 `flushNowLocked()` 写同一份全量快照，`writeMu` 串行化防止交叉撕裂。
- `FlushSync`（进程关闭）同时停关键态与统计态 pending timer 并同步写全量——统计态丢失窗口上限 30s，而非"永不落盘"。
- 快照格式（`Snapshot`/`KeySnapshot`/`ComboSnapshot`）与 `Restore` 语义零变更；不新增用户可见配置。

**触发点分级（详见 docs/changelog/rotation-architecture.md 同日条目）：** 关键态（500ms）= 六个锁/退避/配额锁写入点；统计态（30s）= SelectKey 成功、RotateToBack、OnNIMRequestSuccess、combo rotateTargets。接线在 `app.go` 组合根（`StatePersist` 分支内）。

**回归测试（`internal/state/manager_stats_test.go`）：** `TestManagerStatsDebounceClass`（统计态 300ms 内不落盘、关键态 500ms 落盘、纯统计态不触发关键去抖）、`TestManagerStatsWriteEventuallyFlushes`（statsDebounce 测试内压缩为 100ms，纯统计态最终落盘）、`TestManagerFlushSyncCancelsStatsTimer`（关闭取消统计态 timer、快照抽取恰 1 次）。全量 `go test ./...` 绿（55 包 ok）。

**同步范围：** 本文核对行 + §13/§14（Manager 结构与双通道）/§15（写流分流 + 关闭路径）/§20.2（风险 #2 统计态丢失面）/§21.4（测试清单）/§22（锚点）/§23（去抖维护行）；`docs/rotation-architecture.md`、`docs/ProjectAnalysis.md`、`PROJECT_MAP.md`。
