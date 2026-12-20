package jethub

// Claim 快照数据面（harness claim/credit 轮）：「上一次 claim 之后的值」。
//
// 背景（28 家盘点结论）：所有渠道的 claim 响应都**不携带领后余额**（只有本次
// 增量 Credit），且余额值此前零持久化 ⇒ 想回答「上次领完之后还剩多少」必须
// 在 claim 成功后**另查一次余额**并落盘。
//
// 存储选型：accounts.json **顶层**新字段 ClaimSnapshots（照 EnabledModels
// 先例）——复用 saveAccountsLocked 原子写 + m.mu 锁纪律；**不进 BackupPayload**
// （ExportBackup 只挑特定字段，原版 Jet Hub 备份往返不被触碰；导入丢快照是
// 已接受的运行时状态代价）。不内嵌 accountEntry（会与备份 payload 同构、
// 被「同 id 整体替换」语义抹掉），不放 state.yaml（键结构不同构 + 语义是
// 路由调度状态）。
//
// 记录时机：**仅 kind=claimed（真领到）且领后余额查询成功**才记录——查询
// 失败不记快照（snapshotRecorded=false 语义），claim 结果本身不受反噬。
// 同账号覆盖写（只留最近一次；历史保留是 YAGNI）。

import (
	"context"
	"sort"
	"time"
)

// ClaimSnapshot 是一个账号最近一次**真领到**的快照（同账号覆盖写）。
// BalanceAfter 是领后余额（记录时必然已查到——查询失败不记录本快照）。
type ClaimSnapshot struct {
	// Provider 是账号所属渠道 id（快照的归属真相；provider 级 lastClaim
	// 由「该渠道账号快照取最近」派生）。
	Provider string `json:"provider"`
	// At 是记录时刻（ms since epoch）。
	At int64 `json:"at"`
	// BalanceAfter 是领后余额（claim 成功后主动查询的**领后值**——逐账号
	// 余额查询是活查询、无缓存；渠道级合计的 TTL 缓存在此路径之外已失效）。
	BalanceAfter float64 `json:"balanceAfter"`
	// Unit 限定增量单位（"" = 积分；"token" = 额度制渠道，同 ClaimOutcome）。
	Unit string `json:"unit,omitempty"`
	// Delta 是本次领取增量（ClaimOutcome.Credit）。
	Delta float64 `json:"delta,omitempty"`
	// CoversToday 同 ClaimOutcome.CoversToday（nil = 是）。
	CoversToday *bool `json:"coversToday,omitempty"`
}

// ClaimSnapshotEntry 把快照与其账号 id 配对（map 键不随值持久化，
// LastClaimSnapshots 返回本形状以免丢键）。
type ClaimSnapshotEntry struct {
	AccountID string        `json:"accountId"`
	Snapshot  ClaimSnapshot `json:"snapshot"`
}

// postClaimBalanceTimeout 是领后余额查询的兜底超时（渠道余额实现自带
// HTTP 超时；这里是编排层的保险丝）。
const postClaimBalanceTimeout = 15 * time.Second

// RecordClaimSnapshot 持久化一个账号的领后快照（同账号覆盖写）。
// 锁纪律与 EnabledModels 系列方法一致：m.mu 写锁 + saveAccountsLocked 原子写。
func (m *Manager) RecordClaimSnapshot(accountID string, snap ClaimSnapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.accounts.ClaimSnapshots == nil {
		m.accounts.ClaimSnapshots = map[string]ClaimSnapshot{}
	}
	m.accounts.ClaimSnapshots[accountID] = snap
	return m.saveAccountsLocked()
}

// LastClaimSnapshots 返回某渠道全部账号的最近一次真领到快照（At 降序）。
// 从未 claim 过的渠道返回空切片。⚠️ 只读快照，不触发任何上游查询。
func (m *Manager) LastClaimSnapshots(provider string) []ClaimSnapshotEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []ClaimSnapshotEntry
	for id, snap := range m.accounts.ClaimSnapshots {
		if snap.Provider == provider {
			out = append(out, ClaimSnapshotEntry{AccountID: id, Snapshot: snap})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Snapshot.At > out[j].Snapshot.At })
	return out
}

// AccountBalance 经 balanceForAccount **单点分发**查询一个账号的余额。
//
// ⚠️ 这是活查询（逐账号余额端点同路径，无缓存）——领后快照必须走它而不是
// 渠道级合计 BalanceSummaryOf（后者有 120s TTL，可能返回领前缓存值）。
func (m *Manager) AccountBalance(ctx context.Context, accountID string) (*CreditBalance, error) {
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return nil, ErrNotFound
	}
	return m.balanceForAccount(ctx, acc.Provider, accountID)
}

// RecordClaimOutcomeSnapshot 为一次**真领到**的 claim 记录领后快照
// （web 面板每日 claim 经 writeClaimOutcome 调用——决策 e：公共信封点落快照，
// lastClaim 数据跨入口完整）。
//
// 时序：claim 成功 → 主动查一次该账号余额（AccountBalance 活查询，保证是
// 领后值）→ 落快照。降级语义与 harness 路径一致：余额查询失败**不记录**
// 快照（调用方以 snapshotRecorded=false 对待），claim 结果本身不受反噬。
// 本方法绝不返回错误——claim 已在上游成功，快照是尽力而为的附加面。
// 日志只记 accountId（凭据/余额细节不落日志）。
func (m *Manager) RecordClaimOutcomeSnapshot(ctx context.Context, accountID string, outcome *ClaimOutcome) {
	if outcome == nil || outcome.Kind != "claimed" {
		return
	}
	acc, ok := m.FindAccount(accountID)
	if !ok {
		return
	}
	tctx, cancel := context.WithTimeout(ctx, postClaimBalanceTimeout)
	defer cancel()
	bal, err := m.AccountBalance(tctx, accountID)
	if err != nil {
		if m.logger != nil {
			m.logger.Warn("[jethub] claim 快照领后余额查询失败 account=%s: %v", accountID, err)
		}
		return
	}
	if err := m.RecordClaimSnapshot(accountID, ClaimSnapshot{
		Provider:     acc.Provider,
		At:           nowMillis(),
		BalanceAfter: bal.Total,
		Unit:         outcome.Unit,
		Delta:        outcome.Credit,
		CoversToday:  outcome.CoversToday,
	}); err != nil && m.logger != nil {
		m.logger.Warn("[jethub] claim 快照落盘失败 account=%s: %v", accountID, err)
	}
}
