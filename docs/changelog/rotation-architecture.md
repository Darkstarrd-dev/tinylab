# rotation-architecture.md — 变更日志

> 本文件存放 `docs/rotation-architecture.md` 顶部「最后核对」行的历史流水与变更过程叙述（最新在上）。正文只保留当前态事实。

## 2027-01-02 · 核心路由批次 1–3 收口（错误码精确匹配 / NIM 并发预约 / 锁外回调 / 参数精简）

- **批次 3（精简收口）：** `strategy.go::selectRoundRobin(provider, keys)` 移除未用 `model` 参数并同步更新 `selector.go` 调用点；整理 `docs/rotation-architecture.md` 顶部多条历史「最后核对」行迁移至本变更日志。
- **批次 2（`65ff4d9`）：** `nim.go` 修正 `effectiveNIMSettingsFor` 优先级（`provider.IsNIM()` 优先 `NIMConfig`、仅非 NIM provider 才读 model 级 `NIMOver`），新增 `ReserveNIMInterval` 并发错峰预约时间槽并保证 `OnNIMRequestSuccess` 不覆盖更晚预约槽；`MarkNIM429`/`OnNIMRequestSuccess`/`ReserveNIMInterval` 统一在锁外触发回调；`selector.go` 复用已取 provider 避免重复 `GetProvider`；`strategy.go::selectRoundRobin` 改为单遍扫描并用 `oldestSet` 哨兵替代 `time.Now()` 防时钟回拨误选。
- **批次 1（`69dfb1b`）：** `error_rules.go` 对 `14018`/`11140` 改用精确 JSON 错误码字段匹配防正文数字误判；`cooldown.go` `ClearError` 仅在状态实际变更时于锁外触发 `onStateChange`（避免健康 Key 每次 2xx 触发无谓写盘）。

## 2026-10-07 · 历史核对行整理（归档自文档顶部）

- **2026-10-07（R5）：** 新增第 6 个动作 `ActionRotateOnly`，401/403 由 `ActionCooldown 120s` 改为只换号不写冷却（避免网关全局 401 放大为全池封锁）。
- **2026-08-29（人工指定活跃 Key）：** `Selector` 新增内存态 `manualPins`/`manualMu`（`SetManualKey`/`ManualKey`），`SelectKey` 在 NIM 过滤后优先命中可用 pin；`monitor/currentKey` 与 `SelectKey` 语义对齐。
- **2026-08-03（审计修复）：** 收紧 `IsDailyQuota429`；新增 5xx 区间规则 `ActionBackoff`；NIM 路径先读配置再锁 `ks.mu` 消除死锁环。
- **2026-07-26：** 新增 `ActionPassThrough`（400/422 默认透传）与 `CooldownManager.SonestCooldown`。
- **2026-07-25：** 运行时状态类型 `KeyRuntimeState`/`QuotaInfo` 抽离至 `internal/keystate`，`rotation` 通过 `KeyStateProvider` 接口解耦 `registry`。
- **2026-07-18：** 移除 `entryFormat` 对 anthropic 的 target 过滤，新增 `EntryFormatOpenAIResponses` 与协议感知 usage 提取。

## 2026-10-05 · F-08 状态持久化分级

**背景：** `docs/ProjectAnalysis.md` F-08——每次 `SelectKey` 成功都触发 `onStateChange` → `ScheduleWrite`（500ms 去抖全量快照写），高 QPS 下 state.yaml 持续重写，写放大与 key 数、probe 记录数成正比。

**实现要点：**

- `rotation/selector.go`：`Selector` 新增 `onStatsChange` 字段 + `SetStatsHook`（nil-safe：传 nil 保留旧值）；`SelectKey` 成功路径与 `RotateToBack` 改调 stats 钩子（两处均为无锁写入：旋转计数 / 队列顺序 + 信息性错误文本）。`OnKeyFailure` 分发逻辑不变——failover 策略失败仍走 `RotateToBack`（现在是统计态）。
- `rotation/nim.go`：`OnNIMRequestSuccess` 改调 stats 钩子；`MarkNIM429` 仍为关键态（写 `ModelLocks` 阶梯冷却）。
- 关键态六触发点不动：`MarkUnavailableWithOverride`、`ClearError`、`MarkDailyQuotaLocked`、`MarkBalanceLocked`、`MarkRateLimited`、`MarkNIM429`。
- `internal/combo/resolver.go`：`Resolver` 同样新增 `onStatsChange` + `SetStatsHook`；`rotateTargets`（粘性轮转索引）改调 stats 钩子。
- `internal/state/manager.go`：`DefaultStatsDebounce = 30s` 常量；`Manager` 新增 `statsPending`/`statsTimer`/`statsDebounce` + `ScheduleStatsWrite`/`flushStats`；`FlushSync` 同时停双定时器并同步写全量。
- `internal/app/app.go`：组合根在 `cfg.Rotation.StatePersist` 分支内接线 `selector.SetStatsHook(stateManager.ScheduleStatsWrite)` + `comboRes.SetStatsHook(...)`。

**语义边界：**

- 两通道定时器互不取消：统计态去抖不推迟关键态 500ms 契约；任一 timer 触发都写同一份全量快照（`writeMu` 串行化），快照格式与恢复语义零变更。
- 统计态崩溃丢失窗口 ≤30s，丢失后果仅调度启发式重置（sticky 回 index 0、NIM 计数提前重置、failover 队列顺序回退），无正确性影响。
- 不新增用户可见配置（两级窗口均为常量）。

**回归测试：**

- `internal/rotation/stateclass_test.go`：`TestStateChangeHookClasses`（逐方法断言 critical/stats 分类：MarkUnavailable/ClearError/MarkRateLimited/MarkBalanceLocked/MarkDailyQuotaLocked→critical；SelectKey/RotateToBack→stats）+ `TestSelectKeyNoCriticalWriteUnderLoad`（100 次连续选 key 零 critical 触发）。
- `internal/state/manager_stats_test.go`：`TestManagerStatsDebounceClass`（统计态 300ms 内不落盘 + 关键态 500ms 落盘 + 纯统计态不触发关键去抖）、`TestManagerStatsWriteEventuallyFlushes`（statsDebounce 压缩为 100ms 后纯统计态最终落盘）、`TestManagerFlushSyncCancelsStatsTimer`（关闭取消统计态 timer，快照抽取恰 1 次）。
- `internal/combo/resolver_test.go`：`TestRotateTargets_StatsHookNotCriticalHook`（轮转变更只达 stats 钩子）。
- 全量 `go test ./...` 绿（55 包 ok）。

**同步范围：** `docs/ProjectAnalysis.md`（F-08 条目 + §3.5 + 头部轮次 + §6）、本文核对行 + §2/§3.2/§4/§6.2/§15/§16/§17/§18、`docs/config-registry-state-architecture.md` 核对行 + §14/§15/§20.2/§21.4/§22/§23、`PROJECT_MAP.md` 核对行 + §4 rotation/state 条目 + §24。
