package jethub

// 永久积分锁（PermanentLocks）的真实选号/桥接过滤逻辑。
//
// 背景：此前 PermanentLocks 只在 accounts.json 持久化并在 UI 显示开关，
// 选号/桥接侧完全不消费（用户以为锁了永久积分，实际仍会消耗永久积分）。
//
// 落地策略（安全且所见即所得）：
//   1. 每当任意余额查询（BalanceSummaryOf 或单账号 balance 端点）成功返回
//      *CreditBalance 时，调用 RecordAccountBalance 记录该账号当前「是否还剩
//      可消耗的临时/每日积分」；
//   2. 当 provider 的 PermanentLocked(provider) 为 true 时，Bridge.SyncKeys
//      会跳过已确证「仅有永久/长期积分、零临时/每日积分」的账号（使其不进入
//      config.Provider.Keys，从而路由选号不会选中它）；
//   3. 尚未查询过余额的账号按「未知」处理（不误拦，避免重启未查余额前把整个
//      渠道锁空）；用户切换「锁定永久积分」或余额查询发现状态变化时，立即触发
//      SyncKeys 同步路由表。

import (
	"strings"
	"sync"
	"time"
)

type accountTempCreditSnapshot struct {
	// HasTemporary 表示该账号当前是否持有 >0 的可消耗临时/每日积分。
	HasTemporary bool
	// Known 表示已通过真实余额查询确认过状态。
	Known bool
	At    time.Time
}

var (
	tempCreditMu    sync.RWMutex
	tempCreditState = map[string]accountTempCreditSnapshot{} // accountID → snapshot
)

// ResetAccountBalanceSnapshots 仅供单测清空内存快照。
func ResetAccountBalanceSnapshots() {
	tempCreditMu.Lock()
	tempCreditState = map[string]accountTempCreditSnapshot{}
	tempCreditMu.Unlock()
}

// hasConsumableTemporaryCredits 判断一份余额读数里是否还有可消耗的临时/每日积分。
// 口径对齐前端 __jethubPoolSplitLine / __jethubSplitByExpiry 与上游 buddy-balance-rank.ts：
//   - 池名分桶渠道（loomy「每日赠送」/ raccoon「每日积分」）：对应每日池剩余 > 0；
//   - 到期时间分桶渠道（buddy/workbuddy/officeace/magicrew 等）：存在 active 且
//     `end > now && end - now < windowDays` 的包剩余 > 0；
//   - 若无任何包信息，退回 Total > 0（不误判为仅剩永久）。
func hasConsumableTemporaryCredits(provider string, bal *CreditBalance, nowMs int64) bool {
	if bal == nil {
		return false
	}
	if len(bal.Packages) == 0 {
		return bal.Total > 0
	}
	// 池名分桶渠道：loomy / raccoon / baizhi
	if provider == "loomy" || provider == "raccoon" || provider == "baizhi" {
		for _, pkg := range bal.Packages {
			if !pkg.Active || pkg.Remaining <= 0 {
				continue
			}
			name := strings.TrimSpace(pkg.Name)
			if strings.Contains(name, "每日") || strings.Contains(strings.ToLower(name), "daily") {
				return true
			}
		}
		return false
	}
	// 到期时间分桶渠道：有效且未过期且在窗口内的包视为临时积分
	windowDays := ExpiringWindowDays()
	windowMs := int64(windowDays) * 24 * int64(time.Hour/time.Millisecond)
	for _, pkg := range bal.Packages {
		if !pkg.Active || pkg.Remaining <= 0 {
			continue
		}
		end := pkg.DeductionEndTime
		if end <= 0 && pkg.ExpiresAt != "" {
			if t, err := time.Parse(time.RFC3339, pkg.ExpiresAt); err == nil {
				end = t.UnixMilli()
			}
		}
		// 跳过已过期包（与前端/上游 7a567d44 对齐）
		if end > 0 && end <= nowMs {
			continue
		}
		if end > 0 && (windowMs <= 0 || end-nowMs < windowMs) {
			return true
		}
	}
	return false
}

// RecordAccountBalance 记录账号最近一次余额查询的临时积分可用性。
// 若状态发生变化且该渠道开启了永久积分锁，主动触发 onAccountCredentialed hook
// 重同步桥接 Keys，让选号立刻感知变化。
func (m *Manager) RecordAccountBalance(provider, accountID string, bal *CreditBalance) {
	if accountID == "" || bal == nil {
		return
	}
	hasTemp := hasConsumableTemporaryCredits(provider, bal, nowMillis())
	tempCreditMu.Lock()
	prev, existed := tempCreditState[accountID]
	tempCreditState[accountID] = accountTempCreditSnapshot{
		HasTemporary: hasTemp,
		Known:        true,
		At:           time.Now(),
	}
	tempCreditMu.Unlock()

	if m != nil && m.PermanentLocked(provider) && (!existed || prev.HasTemporary != hasTemp) {
		m.mu.RLock()
		hook := m.onAccountCredentialed
		m.mu.RUnlock()
		if hook != nil {
			go hook(provider)
		}
	}
}

// IsBlockedByPermanentLock 判断账号在当前永久积分锁策略下是否应被跳过。
// 仅当渠道开启永久锁、且已实测该账号零临时/每日积分时返回 true。
func (m *Manager) IsBlockedByPermanentLock(provider, accountID string) bool {
	if !m.PermanentLocked(provider) {
		return false
	}
	tempCreditMu.RLock()
	snap, ok := tempCreditState[accountID]
	tempCreditMu.RUnlock()
	return ok && snap.Known && !snap.HasTemporary
}
