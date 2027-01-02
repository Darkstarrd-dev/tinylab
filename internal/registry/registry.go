package registry

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/keystate"
	"github.com/tinylab/tinylab/internal/state"
)

// Registry provides thread-safe access to providers, keys, combos, and runtime key states.
type Registry struct {
	cfgMu             sync.RWMutex
	config            *config.Config
	providersByID     map[string]int // providerID -> 首次出现的 slice 下标（由 cfgMu 保护）
	providersByPrefix map[string]int // providerPrefix -> 首次出现的 slice 下标（由 cfgMu 保护）
	combosByName      map[string]int // comboName -> 首次出现的 slice 下标（由 cfgMu 保护）
	quickSlotsByName  map[string]int // quickSlotName -> 首次出现的 slice 下标（由 cfgMu 保护）
	reloadHook        func(*config.Config)
	stateMu           sync.RWMutex
	states            map[string]*keystate.KeyRuntimeState
	// probeRecords holds the latest lightweight probe detail per (provider, model).
	// Key format is "providerID::modelID". Guarded by stateMu.
	probeRecords map[string]*state.ProbeRecord
	route        routeWatchState
}

// New creates a Registry from the given config.
func New(cfg *config.Config) *Registry {
	r := &Registry{
		config:       cfg,
		states:       make(map[string]*keystate.KeyRuntimeState),
		probeRecords: make(map[string]*state.ProbeRecord),
	}
	r.rebuildIndexesLocked()
	r.reloadStatesLocked()
	return r
}

// rebuildIndexesLocked 重建全部只读查找索引。调用方必须持有 cfgMu 写锁。
// 重复 ID/Prefix/Name 保持首次出现优先，与原线性扫描语义完全一致。
func (r *Registry) rebuildIndexesLocked() {
	r.rebuildProviderIndexesLocked()
	r.rebuildComboIndexesLocked()
	r.rebuildQuickSlotIndexesLocked()
}

func (r *Registry) rebuildProviderIndexesLocked() {
	if r.config == nil {
		r.providersByID = make(map[string]int)
		r.providersByPrefix = make(map[string]int)
		return
	}
	r.providersByID = make(map[string]int, len(r.config.Providers))
	r.providersByPrefix = make(map[string]int, len(r.config.Providers))
	for i := range r.config.Providers {
		id := r.config.Providers[i].ID
		if _, exists := r.providersByID[id]; !exists {
			r.providersByID[id] = i
		}
		prefix := r.config.Providers[i].Prefix
		if _, exists := r.providersByPrefix[prefix]; !exists {
			r.providersByPrefix[prefix] = i
		}
	}
}

func (r *Registry) rebuildComboIndexesLocked() {
	if r.config == nil {
		r.combosByName = make(map[string]int)
		return
	}
	r.combosByName = make(map[string]int, len(r.config.Combos))
	for i := range r.config.Combos {
		name := r.config.Combos[i].Name
		if _, exists := r.combosByName[name]; !exists {
			r.combosByName[name] = i
		}
	}
}

func (r *Registry) rebuildQuickSlotIndexesLocked() {
	if r.config == nil {
		r.quickSlotsByName = make(map[string]int)
		return
	}
	r.quickSlotsByName = make(map[string]int, len(r.config.QuickSlots))
	for i := range r.config.QuickSlots {
		name := r.config.QuickSlots[i].Name
		if _, exists := r.quickSlotsByName[name]; !exists {
			r.quickSlotsByName[name] = i
		}
	}
}

func (r *Registry) providerIndexByIDLocked(id string) (int, bool) {
	if r.config == nil {
		return -1, false
	}
	if idx, ok := r.providersByID[id]; ok && idx >= 0 && idx < len(r.config.Providers) && r.config.Providers[idx].ID == id {
		return idx, true
	}
	return -1, false
}

func (r *Registry) providerIndexByPrefixLocked(prefix string) (int, bool) {
	if r.config == nil {
		return -1, false
	}
	if idx, ok := r.providersByPrefix[prefix]; ok && idx >= 0 && idx < len(r.config.Providers) && r.config.Providers[idx].Prefix == prefix {
		return idx, true
	}
	return -1, false
}

func (r *Registry) reloadStatesLocked() {
	// 锁顺序：调用方已持有 cfgMu，此处只需 stateMu。
	r.stateMu.Lock()
	defer r.stateMu.Unlock()

	// 保留仍存在的 key 的旧运行时状态，仅增减。
	// 这样 API 写操作（createProvider / updateProvider / createKey / deleteKey 等）
	// 不会清空其他 key 已经累积的冷却/锁定/退避状态。
	newStates := make(map[string]*keystate.KeyRuntimeState)
	for _, p := range r.config.Providers {
		for _, k := range p.Keys {
			key := p.ID + "/" + k.ID
			if existing, ok := r.states[key]; ok {
				// 保留既有运行时状态（冷却/锁定/退避/NIM 计数等）
				newStates[key] = existing
			} else {
				// 新 key：初始化空状态
				newStates[key] = &keystate.KeyRuntimeState{
					ModelLocks:  make(map[string]time.Time),
					ModelStatus: make(map[string]string),
					ModelErrors: make(map[string]string),
				}
			}
		}
	}
	r.states = newStates
}

func stateKey(providerID, keyID string) string {
	return providerID + "/" + keyID
}

// Config returns a full deep copy of the current configuration. Every slice
// and map (Providers/Keys/Models, Combos, QuickSlots, Shortcuts, custom
// headers, NIM overrides, text-review nodes/patterns, ...) is independent of
// the registry-owned copy, so a handler can hold the result and marshal or
// mutate it without racing concurrent CRUD/Reload writers.
func (r *Registry) Config() config.Config {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	return cloneConfig(*r.config)
}

// cloneConfig deep-copies a Config via a JSON round trip. All Config fields
// carry json tags and every nested type is JSON-marshalable, so the round trip
// is lossless and automatically covers newly added config fields. A JSON
// round trip cannot fail for config values; the fallback (shallow copy) is
// unreachable in practice and kept only to avoid a panic.
func cloneConfig(cfg config.Config) config.Config {
	runtimePrivate := make(map[string]bool)
	for _, provider := range cfg.Providers {
		if provider.PrivateNetworkAllowed() && !provider.AllowPrivateNetwork {
			runtimePrivate[provider.ID] = true
		}
	}
	data, err := json.Marshal(&cfg)
	if err == nil {
		var out config.Config
		if err := json.Unmarshal(data, &out); err == nil {
			for i := range out.Providers {
				if runtimePrivate[out.Providers[i].ID] {
					out.Providers[i].SetRuntimeAllowPrivateNetwork(true)
				}
			}
			return out
		}
	}
	return cfg
}

// Reload replaces the config and reinitializes runtime states.
func (r *Registry) Reload(cfg *config.Config) {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	if r.reloadHook != nil {
		r.reloadHook(cfg)
	}
	var changedCombos []string
	var changedQuickSlots []string
	if r.config != nil && cfg != nil {
		changedCombos = diffComboNames(r.config.Combos, cfg.Combos)
		changedQuickSlots = diffQuickSlotNames(r.config.QuickSlots, cfg.QuickSlots)
	}
	r.config = cfg
	r.rebuildIndexesLocked()
	r.reloadStatesLocked()
	if len(changedCombos) > 0 {
		r.route.notifyCombo(changedCombos...)
	}
	if len(changedQuickSlots) > 0 {
		r.route.notifyQuickSlot(changedQuickSlots...)
	}
}

// SetReloadHook installs a composition-root overlay applied to every freshly
// loaded config before it becomes visible through the registry. The hook must
// only mutate the supplied config and must not call back into the Registry.
func (r *Registry) SetReloadHook(hook func(*config.Config)) {
	r.cfgMu.Lock()
	r.reloadHook = hook
	r.cfgMu.Unlock()
}

// RotationSettings returns a value copy of the current global rotation
// settings. The struct contains no slice/map contents, so a plain copy is
// safe to hand out without cloning.
func (r *Registry) RotationSettings() config.RotationConfig {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	return r.config.Rotation
}

// PasswordProtectionEnabled 报告管理 UI 密码保护开关。RLock 直读、
// 无深拷贝——Harness 鉴权中间件每请求调用（热路径），不得走 Config()
// 的 JSON 克隆。
func (r *Registry) PasswordProtectionEnabled() bool {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	return r.config.Security.PasswordEnabled
}
