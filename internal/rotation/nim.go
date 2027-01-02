package rotation

import (
	"fmt"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/keystate"
)

// getNIMDefaults returns default NIMSettings values.
func getNIMDefaults() (int, int, []int) {
	return 30, 2200, []int{15, 30}
}

// getModelNIMOverrideFor 返回指定模型已启用的 NIM 覆盖配置（若未配置或未启用则返回 nil）。
func getModelNIMOverrideFor(provider *config.Provider, model string) *config.ModelNIMOverride {
	if provider == nil {
		return nil
	}
	for _, m := range provider.Models {
		if m.ID == model {
			if m.NIMOver != nil && m.NIMOver.Enabled {
				return m.NIMOver
			}
			return nil
		}
	}
	return nil
}

// isNIMEnabledFor 判断指定 (provider, model) 是否启用 NIM 节流与轮转策略。
func isNIMEnabledFor(provider *config.Provider, model string) bool {
	if provider == nil {
		return false
	}
	if provider.IsNIM() {
		return true
	}
	modelNIM := getModelNIMOverrideFor(provider, model)
	return modelNIM != nil && modelNIM.Enabled
}

// nimSettingsFromProvider 读取 provider 级 NIMConfig 并回退未配置的默认字段。
func nimSettingsFromProvider(provider *config.Provider) (reqCount int, minIntervalMs int, ladderMin []int) {
	if provider == nil || provider.NIMConfig == nil {
		return getNIMDefaults()
	}
	nc := provider.NIMConfig
	reqCount = nc.RequestCountPerKey
	if reqCount <= 0 {
		reqCount = 30
	}
	minIntervalMs = nc.MinIntervalMs
	if minIntervalMs <= 0 {
		minIntervalMs = 2200
	}
	if len(nc.CooldownLadderMin) > 0 {
		ladderMin = nc.CooldownLadderMin
	} else {
		ladderMin = []int{15, 30}
	}
	return
}

// effectiveNIMSettingsFor 计算指定 (provider, model) 的生效 NIM 参数。
// 优先级与文档及 IsNIMEnabled 对齐：provider.IsNIM() 为 true 时优先使用 provider 级
// NIMConfig（未配字段回退默认），仅对非 NIM provider 检查 model 级 NIMOver。
func effectiveNIMSettingsFor(provider *config.Provider, model string) (reqCount int, minIntervalMs int, ladderMin []int) {
	if provider == nil {
		return getNIMDefaults()
	}
	if provider.IsNIM() {
		return nimSettingsFromProvider(provider)
	}
	if modelNIM := getModelNIMOverrideFor(provider, model); modelNIM != nil {
		reqCount = modelNIM.RequestCountPerKey
		if reqCount <= 0 {
			reqCount = 30
		}
		minIntervalMs = modelNIM.MinIntervalMs
		if minIntervalMs <= 0 {
			minIntervalMs = 2200
		}
		// 模型级覆盖无独立冷却阶梯，回退默认值。
		_, _, ladderMin = getNIMDefaults()
		return
	}
	return nimSettingsFromProvider(provider)
}

// getModelNIMOverride returns the per-model NIM override config if enabled.
// Returns nil if the override is not set or not enabled.
func (s *Selector) getModelNIMOverride(providerID, model string) *config.ModelNIMOverride {
	provider, ok := s.reg.GetProvider(providerID)
	if !ok {
		return nil
	}
	return getModelNIMOverrideFor(provider, model)
}

// getEffectiveNIMSettings returns NIM settings for (providerID, model).
func (s *Selector) getEffectiveNIMSettings(providerID, model string) (reqCount int, minIntervalMs int, ladderMin []int) {
	provider, ok := s.reg.GetProvider(providerID)
	if !ok {
		return getNIMDefaults()
	}
	return effectiveNIMSettingsFor(provider, model)
}

// getNIMSettings reads the provider's NIMConfig and returns effective values.
func (s *Selector) getNIMSettings(providerID string) (reqCount int, minIntervalMs int, ladderMin []int) {
	provider, ok := s.reg.GetProvider(providerID)
	if !ok {
		return getNIMDefaults()
	}
	return nimSettingsFromProvider(provider)
}

// EffectiveNIMRequestCount 返回指定 (providerID, model) 当前生效的每 Key 轮转请求上限。
func (s *Selector) EffectiveNIMRequestCount(providerID, model string) int {
	reqCount, _, _ := s.getEffectiveNIMSettings(providerID, model)
	return reqCount
}

// NIMRequestCountAvailable 只读判断指定 Key 当前 NIM 请求计数是否仍低于轮转上限。
func (s *Selector) NIMRequestCountAvailable(providerID, keyID, model string) bool {
	reqCount, _, _ := s.getEffectiveNIMSettings(providerID, model)
	state := s.reg.GetKeyState(providerID, keyID)
	if state == nil {
		return false
	}
	return isNIMCandidateAvailable(state, reqCount)
}

// WaitNIMInterval 只读返回该 (key, model) 距离下次允许发送还需等待的时长。
// 兼容 ReserveNIMInterval 写入的未来预约时间戳：返回 NIMLastSendTime + interval - now。
func (s *Selector) WaitNIMInterval(providerID, keyID, model string) time.Duration {
	// Read the effective NIM settings (cfgMu RLock, released) BEFORE taking
	// the key-state lock. Ordering is cfgMu (read, released) → stateMu (read,
	// released) → ks.mu, with no overlap.
	_, minIntervalMs, _ := s.getEffectiveNIMSettings(providerID, model)

	state := s.reg.GetKeyState(providerID, keyID)
	if state == nil {
		return 0
	}
	state.Lock()
	defer state.Unlock()

	if state.NIMLastSendTime.IsZero() {
		return 0
	}
	interval := time.Duration(minIntervalMs) * time.Millisecond
	nextAllowed := state.NIMLastSendTime.Add(interval)
	if wait := time.Until(nextAllowed); wait > 0 {
		return wait
	}
	return 0
}

// ReserveNIMInterval 原子预约该 (key, model) 下一次允许发送的时间槽，并返回调用方需等待的时长。
// 并发请求会在锁内依次推进 NIMLastSendTime 实现错峰排队，避免同时击穿 min_interval。
func (s *Selector) ReserveNIMInterval(providerID, keyID, model string) time.Duration {
	// 先在锁外读配置，再加 ks.mu 锁，避免 cfgMu 与 ks.mu 锁顺序反转。
	_, minIntervalMs, _ := s.getEffectiveNIMSettings(providerID, model)

	state := s.reg.GetKeyState(providerID, keyID)
	if state == nil {
		return 0
	}
	interval := time.Duration(minIntervalMs) * time.Millisecond

	state.Lock()
	now := time.Now()
	nextAllowed := now
	if !state.NIMLastSendTime.IsZero() {
		candidate := state.NIMLastSendTime.Add(interval)
		if candidate.After(now) {
			nextAllowed = candidate
		}
	}
	state.NIMLastSendTime = nextAllowed
	wait := nextAllowed.Sub(now)
	state.Unlock()

	// 锁外触发统计持久化回调。
	if s.onStatsChange != nil {
		s.onStatsChange()
	}
	return wait
}

// OnNIMRequestSuccess increments the NIM request count for the key and updates
// the last send timestamp. If the count reaches RequestCountPerKey, the key is
// rotated to the back of the queue (count reset, RotatedAt = now).
// The model parameter is used to resolve per-model NIM override settings.
func (s *Selector) OnNIMRequestSuccess(providerID, keyID, model string) {
	// Fetch config first, then lock state (see WaitNIMInterval for the
	// lock-ordering rationale: never hold ks.mu while waiting on cfgMu).
	reqCount, _, _ := s.getEffectiveNIMSettings(providerID, model)

	state := s.reg.GetKeyState(providerID, keyID)
	if state == nil {
		return
	}
	state.Lock()
	now := time.Now()
	state.NIMRequestCount++
	// 仅当当前时间晚于已预约槽位时才推进，防止覆盖更晚的并发预约时间槽。
	if now.After(state.NIMLastSendTime) {
		state.NIMLastSendTime = now
	}
	if state.NIMRequestCount >= reqCount {
		state.NIMRequestCount = 0
		state.RotatedAt = now
	}
	state.Unlock()

	// 锁外触发统计持久化回调（F-08），避免在持有 ks.mu 时重入或阻塞。
	if s.onStatsChange != nil {
		s.onStatsChange()
	}
}

// MarkNIM429 applies the cooldown ladder for a NIM 429 response. It increments
// the cooldown level, computes the lock duration from the ladder (capped at the
// last entry), sets ModelLocks[model], rotates the key to back, and records the
// 429 time for 24h level reset.
// The model parameter is used to resolve per-model NIM override settings.
func (s *Selector) MarkNIM429(providerID, keyID, model string) time.Time {
	// Fetch config first, then lock state (see WaitNIMInterval for the
	// lock-ordering rationale: never hold ks.mu while waiting on cfgMu).
	_, _, ladderMin := s.getEffectiveNIMSettings(providerID, model)

	state := s.reg.GetKeyState(providerID, keyID)
	if state == nil {
		return time.Time{}
	}
	state.Lock()
	if state.NIMLast429Time.IsZero() || time.Since(state.NIMLast429Time) > 24*time.Hour {
		state.NIMCooldownLevel = 0
	}

	state.NIMCooldownLevel++

	idx := state.NIMCooldownLevel - 1
	if idx >= len(ladderMin) {
		idx = len(ladderMin) - 1
	}
	duration := time.Duration(ladderMin[idx]) * time.Minute
	now := time.Now()
	unlock := now.Add(duration)

	state.ModelLocks[model] = unlock
	state.ModelStatus[model] = "cooldown"
	state.NIMLast429Time = now
	state.RotatedAt = now
	state.ModelErrors[model] = fmt.Sprintf("429 NIM cooldown: %v", duration)
	state.Unlock()

	// 锁外触发状态持久化与限额观察者回调，避免在持有 ks.mu 时重入或阻塞。
	if s.onStateChange != nil {
		s.onStateChange()
	}
	s.noteRateLimit(keyID, model, unlock)
	return unlock
}

func isNIMCandidateAvailable(state *keystate.KeyRuntimeState, reqCount int) bool {
	state.Lock()
	defer state.Unlock()
	return state.NIMRequestCount < reqCount
}

func resetNIMRequestCount(state *keystate.KeyRuntimeState) {
	state.Lock()
	defer state.Unlock()
	state.NIMRequestCount = 0
}

// filterNIMCandidatesFor 复用已读取的 provider 过滤 NIM 候选 Key，避免重复 GetProvider。
func (s *Selector) filterNIMCandidatesFor(provider *config.Provider, model string, candidates []config.Key) []config.Key {
	reqCount, _, _ := effectiveNIMSettingsFor(provider, model)
	providerID := provider.ID

	var filtered []config.Key
	for _, k := range candidates {
		state := s.reg.GetKeyState(providerID, k.ID)
		if state == nil {
			continue
		}
		if isNIMCandidateAvailable(state, reqCount) {
			filtered = append(filtered, k)
		}
	}

	if len(filtered) > 0 {
		return filtered
	}

	// 所有候选均已达到本轮上限且无 429 冷却：整池清零开启新一轮。
	for _, k := range candidates {
		state := s.reg.GetKeyState(providerID, k.ID)
		if state == nil {
			continue
		}
		resetNIMRequestCount(state)
	}
	return candidates
}

// filterNIMCandidates filters the candidate key list for NIM providers.
func (s *Selector) filterNIMCandidates(providerID, model string, candidates []config.Key) []config.Key {
	provider, ok := s.reg.GetProvider(providerID)
	if !ok {
		return candidates
	}
	return s.filterNIMCandidatesFor(provider, model, candidates)
}
