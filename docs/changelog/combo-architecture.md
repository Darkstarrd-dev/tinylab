# combo-architecture.md — 变更日志

> 本文件存放 `docs/combo-architecture.md` 顶部「最后核对」行的历史流水与变更过程叙述（最新在上）。正文只保留当前态事实。

## 2027-01-02 — 核心路由批次 1–3 收口（停用过滤 / 去前缀复用 / 移除 `SetStateHook`）

- **批次 3（精简收口）：** `internal/combo/resolver.go` 复用 `util.StripProviderPrefix` 消除内联前缀剥离循环；移除零触发的死字段 `onStateChange` 与死方法 `SetStateHook`（同步移除 `internal/app/app.go` 的接线调用）；`resolver_test.go` 中 `TestRotateTargets_StatsHookNotCriticalHook` 改为 `TestRotateTargets_TriggersStatsHook`。
- **批次 1（`69dfb1b`）：** `Resolve` 新增停用 Combo 返回错误（`combo.Disabled`）、跳过 `!provider.IsActive` 的目标、剥离重复的 `provider.Prefix/` 与 `provider.ID/` 前缀；`rotateTargets` 钳制越界/负数 `index`；补充对应单元测试。

## 2026-12-25 — Combo 变更即时重置 `round-robin` 游标

- `comboState` 新增 `version uint64`，`rotateTargets` 对照 `r.reg.ComboVersion(comboName)` 在 Combo 路由配置变更时立即重置 `index=0, consecCount=0`（`RestoreComboState` 同步初始化 `version`），配合代理侧 `RouteWatcher` 实现在途请求即时切换。
