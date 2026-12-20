package jethub

// DevEco 上游会话池（ref deveco-adapter.ts acquireSession/createSession +
// DEVECO.sessionTtlMs / newSessionMinGapMs）。
//
// ## 为什么必须池化
//
// 「新建上游会话」有独立且更严的闸（实测 ≈5 次/分钟，第 4 次起就是 200 +
// `UserSessionLimitExceeded`，表现为「空回复」）。同一 Session-Id 复用时实测
// 12 连发、6 并发全部 200 ⇒ 会话池按 TTL（30min）轮换，而不是每请求新开。
//
// ## 三条纪律（与上游一致）
//
//  1. 命中即刷新「最近使用」：连续对话始终落在同一个上游会话里；
//  2. 新建**串行 + 双检**：并发请求同时判定「缓存过期」时，排队期间别人建好了
//     就直接复用（把并发塌缩成一次新建额度）；
//  3. 新建之间**最小间隔 12s**（≈5 次/分钟，贴着实测闸门留余量）：多个会话
//     同时开场（或进程刚重启）时，即便串行也会连续新建。
//
// 本地桥没有 DSH 的会话概念（/v1 透传无状态），池键 = **账号 id**（上游会话
// 本就绑定账号凭据）。

import (
	"sync"
	"time"
)

var (
	// 上游会话复用 TTL（30min；二手实现的既有取值，本机实测只验证了同会话
	// 连发/并发全 200，未验证 TTL 边界 ⇒ 按保守值起步）。var：测试可缩短。
	devecoSessionTTLMS int64 = 30 * 60 * 1000
	// 新建上游会话之间的最小间隔（12s ≈ 5 次/分钟）。var：测试可缩短。
	devecoNewSessionMinGapMS int64 = 12_000
)

// devecoSessionSlot 一个上游会话槽。
type devecoSessionSlot struct {
	sessionID string
	chatID    string
	at        int64 // 最近使用（毫秒）；命中即刷新
}

// devecoSessionPool 进程级会话池。
var devecoSessionPool = struct {
	mu         sync.Mutex
	byAccount  map[string]*devecoSessionSlot
	lastCreate int64
	createMu   sync.Mutex // 新建串行化（双检在队列里做）
}{byAccount: map[string]*devecoSessionSlot{}}

// devecoAcquireSession 取账号的上游会话：TTL 内命中复用（刷新最近使用），
// 否则新建（串行 + 双检 + 最小间隔）。
func devecoAcquireSession(accountID string) (sessionID, chatID string) {
	devecoSessionPool.mu.Lock()
	if slot, ok := devecoSessionPool.byAccount[accountID]; ok && nowMillis()-slot.at < devecoSessionTTLMS {
		slot.at = nowMillis()
		devecoSessionPool.mu.Unlock()
		return slot.sessionID, slot.chatID
	}
	devecoSessionPool.mu.Unlock()
	return devecoCreateSession(accountID)
}

// devecoCreateSession 新建上游会话（串行 + 双检 + 最小间隔）。
func devecoCreateSession(accountID string) (string, string) {
	devecoSessionPool.createMu.Lock()
	defer devecoSessionPool.createMu.Unlock()

	// 双检：排队期间同一账号可能已被前一个请求建好。
	devecoSessionPool.mu.Lock()
	if slot, ok := devecoSessionPool.byAccount[accountID]; ok && nowMillis()-slot.at < devecoSessionTTLMS {
		slot.at = nowMillis()
		devecoSessionPool.mu.Unlock()
		return slot.sessionID, slot.chatID
	}
	// 最小间隔：新建闸门 ≈5 次/分钟，贴着留余量。
	gap := devecoNewSessionMinGapMS - (nowMillis() - devecoSessionPool.lastCreate)
	devecoSessionPool.mu.Unlock()
	if gap > 0 && devecoSessionPool.lastCreate > 0 {
		time.Sleep(time.Duration(gap) * time.Millisecond)
	}

	// 上游 ID 形状照官方 CLI：ses_＋降序时间戳＋base62；Chat-Id 32 位小写 hex，
	// 与 Session-Id 稳定绑定（换会话才换 Chat-Id）。
	now := nowMillis()
	slot := &devecoSessionSlot{
		sessionID: devecoNewSessionID(),
		chatID:    devecoNewChatID(),
		at:        now,
	}
	devecoSessionPool.mu.Lock()
	devecoSessionPool.byAccount[accountID] = slot
	devecoSessionPool.lastCreate = now
	// 清掉过期会话（TTL 轮换后的残留；避免按账号无限增长）。
	for key, existing := range devecoSessionPool.byAccount {
		if now-existing.at >= devecoSessionTTLMS {
			delete(devecoSessionPool.byAccount, key)
		}
	}
	devecoSessionPool.mu.Unlock()
	return slot.sessionID, slot.chatID
}

// resetDevecoSessionPool 测试复位（导出仅供 _test 使用）。
func resetDevecoSessionPool() {
	devecoSessionPool.createMu.Lock()
	defer devecoSessionPool.createMu.Unlock()
	devecoSessionPool.mu.Lock()
	defer devecoSessionPool.mu.Unlock()
	devecoSessionPool.byAccount = map[string]*devecoSessionSlot{}
	devecoSessionPool.lastCreate = 0
}
