// service.go — Harness 单核 Service：81 个工具/REST 端点的共享实现。
//
// 设计要点：
//   - 双协议（MCP / REST）共享本 Service；MCP tools/call 与 REST 端点
//     一一映射到同一组 Go 方法。
//   - 安全红线在方法入口统一守卫：FreeHub 写操作 403、未就绪
//     503、readOnly 全局写守卫 403、Key 视图永不携带明文。
//   - 探测与调用共享并发 semaphore（超限 429 RATE_LIMITED）。
//   - invoke/probe 经进程内 proxy.Handler 真实转发（FreeHub 桥接、
//     trace、usage 全部走生产路径），pinnedKeyID 实现按 Key 精准探活。
package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tinylab/tinylab/internal/api/apibase"
	apimonitor "github.com/tinylab/tinylab/internal/api/monitor"
	"github.com/tinylab/tinylab/internal/api/settings"
	apitrace "github.com/tinylab/tinylab/internal/api/trace"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/uibridge"
	"github.com/tinylab/tinylab/internal/urlutil"
	"github.com/tinylab/tinylab/internal/usage"
)

// ---------------------------------------------------------------------------
// 外部表面接口（测试可注入替身）
// ---------------------------------------------------------------------------

// ProxySurface 是 Service 调用 proxy.Handler 所需的最小表面。
// *proxy.Handler 结构化满足本接口。
type ProxySurface interface {
	ChatCompletions(w http.ResponseWriter, r *http.Request)
	ImagesGenerations(w http.ResponseWriter, r *http.Request)
	ImagesEdits(w http.ResponseWriter, r *http.Request)
	Embeddings(w http.ResponseWriter, r *http.Request)
	TracesDir() string
	FlushTraces()
	SetTraceSink(s proxy.TraceSink)
	ManagementClient(p config.Provider) *http.Client
}

// FreeHubInfo 是一个 FreeHub Provider 的只读状态视图。
type FreeHubInfo struct {
	ProviderID string   `json:"providerId"`
	Kind       string   `json:"kind"` // "jethub"
	Name       string   `json:"name"`
	Prefix     string   `json:"prefix"`
	Ready      bool     `json:"ready"`
	Reason     string   `json:"reason,omitempty"`
	Models     []string `json:"models,omitempty"`
	Accounts   int      `json:"accounts,omitempty"` // jethub：账号数
	Bridged    bool     `json:"bridged"`
}

// FreeHubView 是 app 注入的 FreeHub 就绪/视图表面（nil = 未接线）。
// 实现方绝不得在只读查询里触发登录/浏览器（就绪状态只读）。
type FreeHubView interface {
	// JethubReady 报告 jethub Provider 可否调用（manager 已接线 + 已启用 +
	// 有可路由账号）。
	JethubReady(providerID string) (ready bool, reason string)
	// JethubEnabled 报告 jethub Provider 的启用开关状态（manager 真相）。
	// 枚举路径用它复核注册表里的 jethub- provider，防 SyncKeys 异步 hook 的
	// 毫秒级旧数据窗口（禁用后注册表短暂残留）。
	JethubEnabled(providerID string) bool
	// --- claim/余额数据面（harness claim/credit 轮；类型见 freehub_credit.go，
	// app 层 freeHubView 桥接 internal/jethub——本包绝不 import jethub，
	// AccountView 绝不含凭据材料）---
	// ProviderClaimMeta 返回渠道 claim 能力元数据 + 账号清单（false = 未知
	// jethub 产品）。
	ProviderClaimMeta(providerID string) (ClaimMeta, bool)
	// ProviderBalanceSummary 返回渠道级余额聚合（manager BalanceSummaryOf，
	// 120s/15s TTL 缓存口径）。
	ProviderBalanceSummary(providerID string) (BalanceSummaryView, error)
	// ClaimDaily 执行单账号每日 claim（与 web handler 同一套 core 函数；
	// includeOnboarding 附加一次性新人任务子结果）。真领到时桥接层负责
	// 渠道级余额缓存失效副作用。
	ClaimDaily(providerID, accountID string, includeOnboarding bool) (ClaimOutcomeView, error)
	// AccountBalance 查询单账号余额（活查询、无缓存——领后快照必走它，
	// 快照值不得是领前缓存）。
	AccountBalance(providerID, accountID string) (BalanceView, error)
	// RecordClaimSnapshot 持久化领后快照（同账号覆盖写）。
	RecordClaimSnapshot(snap ClaimSnapshotView) error
	// LastClaimSnapshots 返回渠道全部账号的最近一次真领到快照（At 降序）。
	LastClaimSnapshots(providerID string) []ClaimSnapshotView
}

// Deps 是 Service 的依赖束。
type Deps struct {
	Reg          *registry.Registry
	Selector     *rotation.Selector
	ComboRes     *combo.Resolver
	Proxy        ProxySurface
	Usage        *usage.RingBuffer
	PgUsage      *usage.RingBuffer
	QuotaTracker *usage.QuotaTracker
	Logger       *console.Logger
	// SaveConfig 持久化 config.yaml（apibase.Deps.SaveConfig 语义）。
	SaveConfig func(*config.Config) error
	// SaveState 触发 state.yaml 去抖持久化（可空：未接线时跳过落盘）。
	SaveState func()
	// FreeHub 就绪/视图表面（可空：未接线时 FreeHub 调用一律 503）。
	FreeHub FreeHubView
	// LocalEngine 是本地引擎 Manager 的窄只读/启停接口（可空：控制未启用）。
	LocalEngine LocalEngineView
	// LocalEnginesApplyFn 在通过 Harness 修改 localEngines 配置后热更新运行中的 Manager。
	LocalEnginesApplyFn func(config.LocalEnginesConfig)
	// SettingsGet 返回与 GET /api/settings 同源的系统配置视图（Harness 出口前仍会二次强制脱敏）。
	SettingsGet func() map[string]any
	// SettingsPrecheck 在审批弹窗前复用 settings.Handler.PrecheckSettingsPatch 完成无副作用预检。
	SettingsPrecheck func(settings.SettingsPatch) (int, error)
	// SettingsUpdate 复用 settings.Handler.ApplySettingsPatch 完成校验、持久化与全量运行时收敛。
	SettingsUpdate func(settings.SettingsPatch) (*settings.ApplyResult, int, error)
	// AuthPasswordConfigure 复用 auth.Handler.ConfigurePassword 完成密码加密落盘与 Session 清理。
	AuthPasswordConfigure func(action, password, currentPassword string) (warning string, status int, err error)
	// Reload 复用 settings.Handler.ReloadConfig 从磁盘 config.yaml 重载并收敛运行时组件。
	Reload func() (status int, err error)
	// Shutdown 触发应用优雅关闭（测试中必须注入 mock 回调，严禁终止真实进程）。
	Shutdown func()
	// ClearUsage 清空 Monitor 内存用量环形缓冲（Batch 4）。
	ClearUsage func() int
	// ResetQuota 重置冷却与配额锁（Batch 4，支持全量/provider/model）。
	ResetQuota func(provider, model string) (apimonitor.ResetQuotaResult, int, error)
	// ClearTraces 清空磁盘 Trace 文件（Batch 4，绝不暴露宿主机路径）。
	ClearTraces func() (apitrace.ClearTracesResult, bool)
	// ConsoleLogsList 读取服务端控制台日志行（Batch 4）。
	ConsoleLogsList func() []string
	// ConsoleLogsClear 清空服务端控制台日志缓冲（Batch 4）。
	ConsoleLogsClear func() int
	// TraceCacheMax 内存 Trace 缓存上限（<=0 用默认）。
	TraceCacheMax int
	// UIBridge 是 Web UI 控制桥接协调器（可空：未接线时 UI 指令返回 409 UI_NO_CLIENT）。
	UIBridge *uibridge.Bridge
}

// RuntimeConfig 是 Harness 的可热更新运行配置（settings PATCH 生效）。
type RuntimeConfig struct {
	Token            string
	ReadOnly         bool
	MaxInvokeBodyMB  int
	MaxConcurrency   int
	StreamTimeoutSec int
	Port             int
}

// Service 是 Harness 的单核服务。
type Service struct {
	deps   Deps
	traces *TraceCache
	rt     atomic.Pointer[RuntimeConfig]

	localEngineMu    sync.RWMutex
	approvalMu       sync.RWMutex
	approvalBroker   *approval.Broker
	uiBridgeMu       sync.RWMutex
	uiBridge         *uibridge.Bridge
	lifecycleMu      sync.RWMutex
	shutdownDelay    time.Duration
	shutdownDelaySet bool
	shutdownOnce     sync.Once

	sem     chan struct{}
	semMu   sync.Mutex
	callSeq atomic.Uint64
}

// SystemCallbacks 封装系统配置、鉴权与进程生命周期回调（用于路由装配期线程安全注入）。
type SystemCallbacks struct {
	SettingsGet           func() map[string]any
	SettingsPrecheck      func(settings.SettingsPatch) (int, error)
	SettingsUpdate        func(settings.SettingsPatch) (*settings.ApplyResult, int, error)
	AuthPasswordConfigure func(action, password, currentPassword string) (warning string, status int, err error)
	Reload                func() (status int, err error)
	Shutdown              func()
}

// SetSystemCallbacks 线程安全地注入/替换 Batch 3 系统级回调（非 nil 字段覆盖原有回调）。
func (s *Service) SetSystemCallbacks(cb SystemCallbacks) {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if cb.SettingsGet != nil {
		s.deps.SettingsGet = cb.SettingsGet
	}
	if cb.SettingsPrecheck != nil {
		s.deps.SettingsPrecheck = cb.SettingsPrecheck
	}
	if cb.SettingsUpdate != nil {
		s.deps.SettingsUpdate = cb.SettingsUpdate
	}
	if cb.AuthPasswordConfigure != nil {
		s.deps.AuthPasswordConfigure = cb.AuthPasswordConfigure
	}
	if cb.Reload != nil {
		s.deps.Reload = cb.Reload
	}
	if cb.Shutdown != nil {
		s.deps.Shutdown = cb.Shutdown
	}
}

func (s *Service) systemCallbacks() SystemCallbacks {
	s.lifecycleMu.RLock()
	defer s.lifecycleMu.RUnlock()
	return SystemCallbacks{
		SettingsGet:           s.deps.SettingsGet,
		SettingsPrecheck:      s.deps.SettingsPrecheck,
		SettingsUpdate:        s.deps.SettingsUpdate,
		AuthPasswordConfigure: s.deps.AuthPasswordConfigure,
		Reload:                s.deps.Reload,
		Shutdown:              s.deps.Shutdown,
	}
}

// SetLocalEngine 热更新运行中的本地引擎控制视图（开启/关闭 localEngines.enabled 时调用）。
func (s *Service) SetLocalEngine(view LocalEngineView) {
	s.localEngineMu.Lock()
	s.deps.LocalEngine = view
	s.localEngineMu.Unlock()
}

func (s *Service) localEngineView() LocalEngineView {
	s.localEngineMu.RLock()
	v := s.deps.LocalEngine
	s.localEngineMu.RUnlock()
	return v
}

// NewService 构造 Service 并把内存 Trace 缓存注册为 proxy 的 TraceSink。
func NewService(deps Deps) *Service {
	s := &Service{deps: deps, uiBridge: deps.UIBridge}
	s.traces = NewTraceCache(deps.TraceCacheMax, deps.Proxy)
	if deps.Proxy != nil {
		deps.Proxy.SetTraceSink(s.traces)
	}
	s.rt.Store(&RuntimeConfig{MaxInvokeBodyMB: 8, MaxConcurrency: 8, StreamTimeoutSec: 120})
	s.rebuildSemaphore(8)
	return s
}

// Traces 返回内存 Trace 缓存。
func (s *Service) Traces() *TraceCache { return s.traces }

// SetRuntimeConfig 热更新运行配置（settings PATCH 链路）。并发上限变化时
// 重建 semaphore。
func (s *Service) SetRuntimeConfig(rc RuntimeConfig) {
	if rc.MaxInvokeBodyMB <= 0 {
		rc.MaxInvokeBodyMB = 8
	}
	if rc.MaxConcurrency <= 0 {
		rc.MaxConcurrency = 8
	}
	if rc.StreamTimeoutSec <= 0 {
		rc.StreamTimeoutSec = 120
	}
	if rc.StreamTimeoutSec > 300 {
		rc.StreamTimeoutSec = 300
	}
	old := s.rt.Swap(&rc)
	if old == nil || old.MaxConcurrency != rc.MaxConcurrency {
		s.rebuildSemaphore(rc.MaxConcurrency)
	}
}

// Runtime 返回当前运行配置快照。
func (s *Service) Runtime() RuntimeConfig { return *s.rt.Load() }

// AuthConfig 供鉴权中间件读取实时配置。
func (s *Service) AuthConfig() (token string, passwordEnabled bool) {
	rc := s.rt.Load()
	// 密码开关走 RLock 直读（每请求热路径，避免 Config() 深拷贝）。
	return rc.Token, s.deps.Reg.PasswordProtectionEnabled()
}

func (s *Service) rebuildSemaphore(n int) {
	s.semMu.Lock()
	s.sem = make(chan struct{}, n)
	s.semMu.Unlock()
}

// acquireSlot 尝试占用一个探测/调用并发名额；满员返回 false（→429）。
// 返回的 release 闭包捕获占槽时刻的通道引用：SetRuntimeConfig 热更新经
// rebuildSemaphore 替换 s.sem 后，在途请求仍向旧通道释放——绝不跨旧/新
// channel 错释放名额，也消除无锁读取 s.sem 与 rebuildSemaphore 的 data race。
func (s *Service) acquireSlot() (bool, func()) {
	s.semMu.Lock()
	sem := s.sem
	s.semMu.Unlock()
	select {
	case sem <- struct{}{}:
		return true, func() {
			select {
			case <-sem:
			default:
			}
		}
	default:
		return false, nil
	}
}

// ---------------------------------------------------------------------------
// 守卫
// ---------------------------------------------------------------------------

// checkWrite 是 readOnly 全局写守卫。
func (s *Service) checkWrite() *APIError {
	if s.rt.Load().ReadOnly {
		return NewAPIError(ErrCodeReadOnlyMode, "harness is in read-only mode; write operations are rejected")
	}
	return nil
}

// checkFreeHubWrite 拦截 FreeHub Provider 的一切写操作（安全红线 2）。
func (s *Service) checkFreeHubWrite(p config.Provider) *APIError {
	if IsFreeHubProvider(p) {
		return NewAPIError(ErrCodeFreeHubReadOnly,
			fmt.Sprintf("provider %q is a Free Hub (%s) bridge; all write operations are rejected", p.ID, FreeHubKind(p)))
	}
	return nil
}

// checkFreeHubReady 在调用/探测前检查 FreeHub 就绪状态。未就绪返回
// 503 FREEHUB_NOT_READY——绝不在此触发登录/浏览器（安全红线 2）。
func (s *Service) checkFreeHubReady(p config.Provider) *APIError {
	if !IsFreeHubProvider(p) {
		return nil
	}
	kind := FreeHubKind(p)
	if s.deps.FreeHub == nil {
		return NewAPIError(ErrCodeFreeHubNotReady, fmt.Sprintf("free hub (%s) is not wired", kind))
	}
	ready, reason := s.deps.FreeHub.JethubReady(p.ID)
	if !ready {
		if reason == "" {
			reason = "free hub provider not ready"
		}
		return NewAPIError(ErrCodeFreeHubNotReady, reason)
	}
	return nil
}

func (s *Service) saveConfig() *APIError {
	return s.saveConfigWithReload(false)
}

// saveConfigAndReload persists a config snapshot and reloads that same
// snapshot into the Registry. Provider updates use this path because runtime
// overlays (notably the managed-local private-network policy) depend on the
// updated BaseURL and must be recomputed before the next management probe.
func (s *Service) saveConfigAndReload() *APIError {
	return s.saveConfigWithReload(true)
}

func (s *Service) saveConfigWithReload(reload bool) *APIError {
	if s.deps.SaveConfig == nil {
		return NewAPIError(ErrCodeInternal, "config persistence is not wired")
	}
	cfg := s.deps.Reg.Config()
	if err := s.deps.SaveConfig(&cfg); err != nil {
		return NewAPIError(ErrCodeInternal, "failed to save config: "+err.Error())
	}
	if reload {
		s.deps.Reg.Reload(&cfg)
	}
	return nil
}

func (s *Service) logf(format string, args ...any) {
	if s.deps.Logger != nil {
		s.deps.Logger.Info("[harness] "+format, args...)
	}
}

// ---------------------------------------------------------------------------
// DTO 构造（绝不含明文 Key）
// ---------------------------------------------------------------------------

// maskKey 生成展示掩码：≤8 字符全遮；否则保留首 4 尾 4。
// 与 Web UI 的展示口径一致，但本包独立实现（不复用 api/keys 的任何 DTO）。
func maskKey(key string) string {
	if len(key) <= 8 {
		return "***"
	}
	return key[:4] + "****" + key[len(key)-4:]
}

// keyFingerprint 是 sha256(key) 前 12 位十六进制：跨接口识别同一 Key
// 而不泄露内容。
func keyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:12]
}

// keyMetaDTO 把 config.Key 转为元数据视图 + 健康观测。
func (s *Service) keyMetaDTO(p config.Provider, k config.Key) KeyMetaDTO {
	dto := KeyMetaDTO{
		ID:          k.ID,
		Name:        k.Name,
		Account:     k.Account,
		Priority:    k.Priority,
		IsActive:    k.IsActive,
		MaskedKey:   maskKey(k.Key),
		Fingerprint: keyFingerprint(k.Key),
		KeyLength:   len(k.Key),
	}
	if ks := s.deps.Reg.GetKeyState(p.ID, k.ID); ks != nil {
		ks.Lock()
		dto.InFlight = ks.InFlight
		dto.BackoffLevel = ks.BackoffLevel
		now := time.Now()
		for model, until := range ks.ModelLocks {
			if until.After(now) {
				status := ks.ModelStatus[model]
				if status == "" {
					status = "cooldown"
				}
				dto.LockedModels = append(dto.LockedModels, LockInfo{
					Model:     model,
					Status:    status,
					UnlocksAt: until.Format(time.RFC3339),
					LastError: ks.ModelErrors[model],
				})
			}
		}
		ks.Unlock()
		sort.Slice(dto.LockedModels, func(i, j int) bool { return dto.LockedModels[i].Model < dto.LockedModels[j].Model })
	}
	return dto
}

// modelDTO 构造模型视图（能力推断只读，绝不写回）。
func (s *Service) modelDTO(p config.Provider, m config.ModelDef) ModelDTO {
	caps, source := InferCapabilities(m)
	kind := m.Kind
	if kind == "" {
		kind = "text"
	}
	dto := ModelDTO{
		ID:                  m.ID,
		QuotaType:           m.QuotaType,
		Alias:               m.Alias,
		Note:                m.Note,
		Kind:                kind,
		ImgProtocol:         m.ImgProtocol,
		TextProtocol:        m.TextProtocol,
		Protocols:           m.Protocols,
		Capabilities:        caps,
		CapabilitySource:    source,
		ModalityProfile:     ProfileForCapabilities(caps),
		ChatResponsesCompat: m.ChatResponsesCompat,
		ImgSizes:            m.ImgSizes,
		ProviderID:          p.ID,
		ProviderName:        p.Name,
		CallName:            p.Prefix + "/" + m.ID,
	}
	dto.Available = s.isModelAvailable(p, m)
	return dto
}

// providerDTO 构造 Provider 视图（Keys 仅元数据）。
func (s *Service) providerDTO(p config.Provider, withModels bool) ProviderDTO {
	dto := ProviderDTO{
		ID:               p.ID,
		Name:             p.Name,
		Prefix:           p.Prefix,
		BaseURL:          p.BaseURL,
		APIType:          p.APIType,
		IsActive:         p.IsActive,
		FreeHub:          IsFreeHubProvider(p),
		FreeHubKind:      FreeHubKind(p),
		RotationStrategy: p.RotationStrategy,
		ModelCount:       len(p.Models),
		KeyCount:         len(p.Keys),
	}
	for _, k := range p.Keys {
		dto.Keys = append(dto.Keys, s.keyMetaDTO(p, k))
		if k.IsActive {
			dto.ActiveKeyCount++
		}
	}
	if withModels {
		for _, m := range p.Models {
			md := s.modelDTO(p, m)
			dto.Models = append(dto.Models, md)
			if md.Available {
				dto.AvailableModels++
			}
		}
	} else {
		for _, m := range p.Models {
			if s.isModelAvailable(p, m) {
				dto.AvailableModels++
			}
		}
	}
	return dto
}

// isModelAvailable 是单个 Provider/Model 可用性的统一判定入口（黑盒
// 补强第 5 项）：availability_overview 与 model_list?onlyAvailable
// 必须共用本函数，杜绝口径分歧。综合三层：
//  1. Provider 激活态（未激活一律不可用）；
//  2. FreeHub：桥接/就绪态即可用性（桥接 Key 由 Bridge 动态注册，
//     静态配置无真实 Key 语义，不走 Selector 键控）；
//  3. 普通 Provider：至少一个活跃且未全冷却/未全锁的 Key
//     （Selector.IsModelAvailable：激活态 + Key 状态 + per-model 锁）。
func (s *Service) isModelAvailable(p config.Provider, m config.ModelDef) bool {
	if !p.IsActive {
		return false
	}
	if IsFreeHubProvider(p) {
		if s.deps.FreeHub == nil {
			return false
		}
		ready, _ := s.freeHubReadyOf(p)
		return ready
	}
	if s.deps.Selector == nil {
		return false
	}
	return s.deps.Selector.IsModelAvailable(p.ID, m.ID)
}

// providerHealth 计算 Provider 运行时健康态（黑盒补强第 5 项）：
//   - ready：有活跃 Key 且无一处于冷却/锁定；
//   - degraded：部分活跃 Key 冷却中，仍有可用 Key；
//   - exhausted：无活跃 Key，或全部活跃 Key 冷却/锁定；
//   - unready：Provider 未激活，或 FreeHub 未就绪。
//
// 同时返回冷却 Key 数、最短冷却剩余秒（-1 = 无冷却）与最近错误摘要。
//
// 二轮盲测精修 P1-2：Key 级冷却统计统一走 keyCooldownStats（与 Invoke
// 错误诊断 enrichExhaustionDetails 同一套逻辑），FreeHub Provider 就绪后
// 同样扫描 Key 冷却——修复"ZCode（jethub 家族）429 日配额锁在 Invoke
// details 报 cooldownCount:1 而 availability_overview 恒报 ready/0"的
// 口径分裂。
func (s *Service) providerHealth(p config.Provider) (status string, cooldownCount int, nextResetSec int64, lastError string) {
	// Key 级冷却统计（统一口径，含 FreeHub 桥接 Provider 的 Key）。
	active, cooldownCount, nextResetSec, lastError := s.keyCooldownStats(&p, "")
	if IsFreeHubProvider(p) {
		if !p.IsActive || s.deps.FreeHub == nil {
			return "unready", 0, -1, ""
		}
		ready, reason := s.freeHubReadyOf(p)
		if !ready {
			return "unready", 0, -1, reason
		}
		// 桥接就绪：按 Key 冷却规则判定（全部锁定 → exhausted，
		// 部分冷却 → degraded），不再无条件短路 "ready"。
		switch {
		case active > 0 && cooldownCount >= active:
			return "exhausted", cooldownCount, nextResetSec, lastError
		case cooldownCount > 0:
			return "degraded", cooldownCount, nextResetSec, lastError
		default:
			return "ready", 0, -1, lastError
		}
	}
	if !p.IsActive {
		return "unready", 0, -1, lastError
	}
	switch {
	case active == 0:
		return "exhausted", 0, nextResetSec, lastError
	case cooldownCount == 0:
		return "ready", 0, nextResetSec, lastError
	case cooldownCount < active:
		return "degraded", cooldownCount, nextResetSec, lastError
	default:
		return "exhausted", cooldownCount, nextResetSec, lastError
	}
}

// keyCooldownStats 统一的 Key 级冷却统计（二轮盲测精修 P1-2）：扫描
// Provider 每个活跃 Key 的 KeyRuntimeState.ModelLocks 未过期冷却锁
// （模型级锁按 Key 归并），返回 (活跃 Key 数, 冷却 Key 数, 最短冷却
// 剩余秒, lastError)。nextResetSec 无冷却时为 -1；lastError 优先取
// modelID 相关的 ModelErrors，其次任一非空 ModelErrors。
//
// availability_overview（providerHealth）与 Invoke 错误诊断
// （enrichExhaustionDetails）共用本函数，确保 cooldownKeyCount 与
// nextCooldownResetSec / cooldownCount 与 nextRetryAfterSec 两处数值
// 完全一致。
func (s *Service) keyCooldownStats(p *config.Provider, modelID string) (active, cooldown int, nextResetSec int64, lastError string) {
	nextResetSec = -1
	now := time.Now()
	for _, k := range p.Keys {
		if !k.IsActive {
			continue
		}
		active++
		st := s.deps.Reg.GetKeyState(p.ID, k.ID)
		if st == nil {
			continue
		}
		st.Lock()
		locked := false
		var keyErr string
		for model, until := range st.ModelLocks {
			if until.After(now) {
				locked = true
				if sec := int64(until.Sub(now).Seconds()); nextResetSec < 0 || sec < nextResetSec {
					nextResetSec = sec
				}
			}
			if modelID != "" && model == modelID && st.ModelErrors[model] != "" {
				keyErr = st.ModelErrors[model]
			}
		}
		if keyErr == "" && modelID != "" && st.ModelErrors[modelID] != "" {
			keyErr = st.ModelErrors[modelID]
		}
		if keyErr == "" {
			for _, e := range st.ModelErrors {
				if e != "" {
					keyErr = e
					break
				}
			}
		}
		st.Unlock()
		if locked {
			cooldown++
		}
		if keyErr != "" && lastError == "" {
			lastError = keyErr
		}
	}
	return
}

// ---------------------------------------------------------------------------
// A. 全局可用性与 FreeHub 只读视图
// ---------------------------------------------------------------------------

// ProviderAvailability 是可用性总览中的单 Provider 摘要。
type ProviderAvailability struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Prefix          string `json:"prefix"`
	APIType         string `json:"apiType"`
	FreeHub         bool   `json:"freeHub"`
	FreeHubKind     string `json:"freeHubKind,omitempty"`
	FreeHubReady    *bool  `json:"freeHubReady,omitempty"`
	FreeHubReason   string `json:"freeHubReason,omitempty"`
	IsActive        bool   `json:"isActive"`
	KeyCount        int    `json:"keyCount"`
	ActiveKeyCount  int    `json:"activeKeyCount"`
	ModelCount      int    `json:"modelCount"`
	AvailableModels int    `json:"availableModelCount"`
	// 运行时健康态（黑盒补强第 5 项）：ready / degraded / exhausted / unready。
	HealthStatus         string `json:"healthStatus"`
	CooldownKeyCount     int    `json:"cooldownKeyCount"`
	NextCooldownResetSec *int64 `json:"nextCooldownResetSec,omitempty"`
	LastError            string `json:"lastError,omitempty"`
}

// ComboAvailability 是可用性总览中的单 Combo 摘要。
type ComboAvailability struct {
	Name            string   `json:"name"`
	Strategy        string   `json:"strategy"`
	Models          []string `json:"models"`
	Disabled        bool     `json:"disabled"`
	AvailableModels int      `json:"availableModelCount"`
}

// AvailabilityOverview 是 availability_overview 的响应。
type AvailabilityOverview struct {
	GeneratedAt time.Time              `json:"generatedAt"`
	Providers   []ProviderAvailability `json:"providers"`
	Combos      []ComboAvailability    `json:"combos"`
	Totals      map[string]int         `json:"totals"`
	Harness     map[string]any         `json:"harness"`
	EngineState EngineListResponse     `json:"engineState"`
}

// AvailabilityOverview 实现工具 availability_overview。
func (s *Service) AvailabilityOverview() (*AvailabilityOverview, *APIError) {
	cfg := s.deps.Reg.Config()
	out := &AvailabilityOverview{GeneratedAt: time.Now()}
	out.EngineState = *s.EngineList()
	totals := map[string]int{}
	for _, p := range cfg.Providers {
		// feat/freehub-adjust E：对 manager 真相复核启用开关——禁用的 provider
		// 可能在注册表里短暂残留（SyncKeys 异步 hook 的毫秒级窗口）。
		if IsFreeHubProvider(p) && s.deps.FreeHub != nil && !s.deps.FreeHub.JethubEnabled(p.ID) {
			continue
		}
		pa := ProviderAvailability{
			ID: p.ID, Name: p.Name, Prefix: p.Prefix, APIType: p.APIType,
			FreeHub: IsFreeHubProvider(p), FreeHubKind: FreeHubKind(p),
			IsActive: p.IsActive, KeyCount: len(p.Keys), ModelCount: len(p.Models),
		}
		for _, k := range p.Keys {
			if k.IsActive {
				pa.ActiveKeyCount++
			}
		}
		if IsFreeHubProvider(p) && s.deps.FreeHub != nil {
			ready, reason := s.freeHubReadyOf(p)
			pa.FreeHubReady = &ready
			pa.FreeHubReason = reason
		}
		for _, m := range p.Models {
			if s.isModelAvailable(p, m) {
				pa.AvailableModels++
			}
		}
		// 运行时健康态（与 model_list 共用 isModelAvailable 口径之外的
		// Key 级视角：冷却/锁定/最近错误）。
		var nextReset int64
		pa.HealthStatus, pa.CooldownKeyCount, nextReset, pa.LastError = s.providerHealth(p)
		if nextReset >= 0 {
			sec := nextReset
			pa.NextCooldownResetSec = &sec
		}
		out.Providers = append(out.Providers, pa)
		totals["providers"]++
		totals["keys"] += len(p.Keys)
		totals["activeKeys"] += pa.ActiveKeyCount
		totals["models"] += len(p.Models)
		totals["availableModels"] += pa.AvailableModels
		if pa.FreeHub {
			totals["freehubProviders"]++
		}
	}
	if s.deps.ComboRes != nil {
		for _, c := range cfg.Combos {
			ca := ComboAvailability{Name: c.Name, Strategy: c.Strategy, Models: c.Models, Disabled: c.Disabled}
			if s.deps.Selector != nil {
				for _, ref := range c.Models {
					if pid, mid, ok := splitModelRef(ref); ok {
						if realID, ok := s.resolveComboMemberProviderID(pid); ok &&
							s.deps.Selector.IsModelAvailable(realID, mid) {
							ca.AvailableModels++
						}
					}
				}
			}
			out.Combos = append(out.Combos, ca)
			totals["combos"]++
		}
	}
	rc := s.rt.Load()
	out.Totals = totals
	out.Harness = map[string]any{
		"readOnly":         rc.ReadOnly,
		"hasToken":         rc.Token != "",
		"port":             rc.Port,
		"maxConcurrency":   rc.MaxConcurrency,
		"streamTimeoutSec": rc.StreamTimeoutSec,
		"traceCached":      s.traces.Len(),
	}
	return out, nil
}

func (s *Service) freeHubReadyOf(p config.Provider) (bool, string) {
	if s.deps.FreeHub == nil {
		return false, "free hub not wired"
	}
	return s.deps.FreeHub.JethubReady(p.ID)
}

// FreeHubListResponse 是 freehub_list 的响应。
type FreeHubListResponse struct {
	Providers []FreeHubInfo `json:"providers"`
	ReadOnly  bool          `json:"readOnly"`
	Note      string        `json:"note"`
}

// FreeHubList 实现工具 freehub_list（只读视图，绝不返回凭据）。
func (s *Service) FreeHubList() (*FreeHubListResponse, *APIError) {
	out := &FreeHubListResponse{
		ReadOnly: true,
		Note:     "Free Hub providers are read-only: writes return 403 FREEHUB_READ_ONLY; invokes return 503 until the provider is ready.",
	}
	cfg := s.deps.Reg.Config()
	for _, p := range cfg.Providers {
		if !IsFreeHubProvider(p) {
			continue
		}
		// feat/freehub-adjust E：对 manager 真相复核启用开关——禁用的 provider
		// 可能在注册表里短暂残留（SyncKeys 异步 hook 的毫秒级窗口）。
		if s.deps.FreeHub != nil && !s.deps.FreeHub.JethubEnabled(p.ID) {
			continue
		}
		info := FreeHubInfo{}
		info.ProviderID = p.ID
		info.Kind = FreeHubKind(p)
		info.Name = p.Name
		info.Prefix = p.Prefix
		info.Bridged = true
		for _, m := range p.Models {
			info.Models = append(info.Models, m.ID)
		}
		if s.deps.FreeHub != nil {
			ready, reason := s.freeHubReadyOf(p)
			info.Ready = ready
			info.Reason = reason
		}
		out.Providers = append(out.Providers, info)
	}
	sort.Slice(out.Providers, func(i, j int) bool { return out.Providers[i].ProviderID < out.Providers[j].ProviderID })
	return out, nil
}

// ---------------------------------------------------------------------------
// B. Provider CRUD
// ---------------------------------------------------------------------------

// ProviderList 实现工具 provider_list。
func (s *Service) ProviderList() ([]ProviderDTO, *APIError) {
	cfg := s.deps.Reg.Config()
	out := make([]ProviderDTO, 0, len(cfg.Providers))
	for _, p := range cfg.Providers {
		out = append(out, s.providerDTO(p, false))
	}
	return out, nil
}

// ProviderGet 实现工具 provider_get。
func (s *Service) ProviderGet(id string) (*ProviderDTO, *APIError) {
	p, ok := s.deps.Reg.GetProvider(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+id+" not found")
	}
	dto := s.providerDTO(*p, true)
	return &dto, nil
}

// ProviderPatch 是 provider_update 的部分更新体（nil = 不修改）。
type ProviderPatch struct {
	Name                *string `json:"name,omitempty"`
	Prefix              *string `json:"prefix,omitempty"`
	BaseURL             *string `json:"baseUrl,omitempty"`
	APIType             *string `json:"apiType,omitempty"`
	IsActive            *bool   `json:"isActive,omitempty"`
	RotationStrategy    *string `json:"rotationStrategy,omitempty"`
	StickyLimit         *int    `json:"stickyLimit,omitempty"`
	AllowPrivateNetwork *bool   `json:"allowPrivateNetwork,omitempty"`
}

// ProviderCreate 实现工具 provider_create。
func (s *Service) ProviderCreate(in config.Provider) (*ProviderDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	if IsFreeHubProvider(in) || config.IsBridgedAPIType(in.APIType) ||
		strings.HasPrefix(in.ID, "jethub-") {
		return nil, NewAPIError(ErrCodeFreeHubReadOnly, "Free Hub providers are bridge-managed; they cannot be created/modified via the harness")
	}
	if strings.TrimSpace(in.Prefix) == "" {
		return nil, NewAPIError(ErrCodeValidation, "prefix is required")
	}
	if !strings.HasPrefix(in.BaseURL, "http://") && !strings.HasPrefix(in.BaseURL, "https://") {
		return nil, NewAPIError(ErrCodeValidation, "baseUrl must be an http(s) URL")
	}
	// 前缀唯一性。
	for _, existing := range s.deps.Reg.ListProviders() {
		if existing.Prefix == in.Prefix {
			return nil, NewAPIError(ErrCodeConflict, "prefix "+in.Prefix+" already used by provider "+existing.ID)
		}
	}
	if in.ID == "" {
		in.ID = apibase.GenerateID("prov")
		for s.deps.Reg.HasProvider(in.ID) {
			in.ID = apibase.GenerateID("prov")
		}
	} else if s.deps.Reg.HasProvider(in.ID) {
		return nil, NewAPIError(ErrCodeConflict, "provider "+in.ID+" already exists")
	}
	if in.APIType == "" {
		in.APIType = "openai"
	}
	if in.Name == "" {
		in.Name = in.Prefix
	}
	in.IsActive = true
	// Keys/Models 不在创建体里接受（走 key_add / model_upsert）。
	in.Keys = nil
	in.Models = nil
	s.deps.Reg.AddProvider(in)
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("provider created: %s (%s)", in.ID, in.Prefix)
	p, _ := s.deps.Reg.GetProvider(in.ID)
	dto := s.providerDTO(*p, true)
	return &dto, nil
}

// ProviderUpdate 实现工具 provider_update（部分更新）。
func (s *Service) ProviderUpdate(id string, patch ProviderPatch) (*ProviderDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	cur, ok := s.deps.Reg.GetProvider(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+id+" not found")
	}
	if err := s.checkFreeHubWrite(*cur); err != nil {
		return nil, err
	}
	merged := *cur
	if patch.Name != nil {
		merged.Name = *patch.Name
	}
	if patch.Prefix != nil {
		if strings.TrimSpace(*patch.Prefix) == "" {
			return nil, NewAPIError(ErrCodeValidation, "prefix cannot be empty")
		}
		for _, existing := range s.deps.Reg.ListProviders() {
			if existing.Prefix == *patch.Prefix && existing.ID != id {
				return nil, NewAPIError(ErrCodeConflict, "prefix "+*patch.Prefix+" already used by provider "+existing.ID)
			}
		}
		merged.Prefix = *patch.Prefix
	}
	if patch.BaseURL != nil {
		// BaseURL 形状校验：必须显式 http(s)://（空值/其他 scheme 拒绝，
		// 与 provider_create 同口径）。
		bu := strings.TrimSpace(*patch.BaseURL)
		if !strings.HasPrefix(bu, "http://") && !strings.HasPrefix(bu, "https://") {
			return nil, NewAPIError(ErrCodeValidation, "baseURL must start with http:// or https://")
		}
		merged.BaseURL = bu
	}
	if patch.APIType != nil {
		if config.IsBridgedAPIType(*patch.APIType) {
			return nil, NewAPIError(ErrCodeFreeHubReadOnly, "apiType jethub is bridge-managed")
		}
		merged.APIType = *patch.APIType
	}
	if patch.IsActive != nil {
		merged.IsActive = *patch.IsActive
	}
	if patch.RotationStrategy != nil {
		merged.RotationStrategy = *patch.RotationStrategy
	}
	if patch.StickyLimit != nil {
		merged.StickyLimit = *patch.StickyLimit
	}
	if patch.AllowPrivateNetwork != nil {
		merged.AllowPrivateNetwork = *patch.AllowPrivateNetwork
	}
	if !s.deps.Reg.UpdateProvider(id, merged) {
		return nil, NewAPIError(ErrCodeInternal, "update provider failed")
	}
	if err := s.saveConfigAndReload(); err != nil {
		return nil, err
	}
	s.logf("provider updated: %s", id)
	p, _ := s.deps.Reg.GetProvider(id)
	dto := s.providerDTO(*p, true)
	return &dto, nil
}

// ProviderDelete 实现工具 provider_delete（registry 同步清扫 Combo/QuickSlot 陈旧引用）。
func (s *Service) ProviderDelete(id string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	p, ok := s.deps.Reg.GetProvider(id)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+id+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	// 清理缺口对齐（与 key_delete 同口径）：Provider 删除时同步清理
	// 手动钉选与 QuotaTracker 中该 Provider 全部 Key 的配额视图。
	if s.deps.Selector != nil && s.deps.Selector.ManualKey(id) != "" {
		s.deps.Selector.SetManualKey(id, "")
	}
	if s.deps.QuotaTracker != nil {
		for _, k := range p.Keys {
			for _, m := range p.Models {
				s.deps.QuotaTracker.RemoveKey(p.Name, m.ID, k.ID)
			}
		}
	}
	if !s.deps.Reg.DeleteProvider(id) {
		return nil, NewAPIError(ErrCodeInternal, "delete provider failed")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("provider deleted: %s", id)
	return map[string]any{"ok": true, "id": id}, nil
}

// ---------------------------------------------------------------------------
// C. API Key 增删与健康闭环（只写不读明文）
// ---------------------------------------------------------------------------

// KeyListResponse 是 key_list 的响应。
type KeyListResponse struct {
	ProviderID string       `json:"providerId"`
	Keys       []KeyMetaDTO `json:"keys"`
	Note       string       `json:"note"`
}

// KeyList 实现工具 key_list（仅元数据 + 健康观测，绝无明文）。
func (s *Service) KeyList(providerID string) (*KeyListResponse, *APIError) {
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	out := &KeyListResponse{
		ProviderID: providerID,
		Note:       "key material is never returned; maskedKey/fingerprint identify keys without exposing plaintext",
	}
	for _, k := range p.Keys {
		out.Keys = append(out.Keys, s.keyMetaDTO(*p, k))
	}
	return out, nil
}

// KeyAddRequest 是 key_add 的请求体。
type KeyAddRequest struct {
	Key      string `json:"key"`
	Name     string `json:"name,omitempty"`
	Priority int    `json:"priority,omitempty"`
	IsActive *bool  `json:"isActive,omitempty"`
	Account  string `json:"account,omitempty"`
	Proxy    string `json:"proxy,omitempty"`
}

// KeyAdd 实现工具 key_add（响应仅回元数据）。
func (s *Service) KeyAdd(providerID string, req KeyAddRequest) (*KeyMetaDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Key) == "" {
		return nil, NewAPIError(ErrCodeValidation, "key is required")
	}
	if IsRedactedSecretPlaceholder(req.Key) {
		return nil, NewAPIError(ErrCodeValidation, "key looks like a redacted placeholder (e.g. *** or sk-******); provide the full plaintext API key")
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	k := config.Key{
		ID:       apibase.GenerateID("key"),
		Key:      req.Key,
		Name:     req.Name,
		Priority: req.Priority,
		IsActive: active,
		Account:  req.Account,
		Proxy:    req.Proxy,
	}
	if k.Name == "" {
		k.Name = k.ID
	}
	if !s.deps.Reg.AddKey(providerID, k) {
		return nil, NewAPIError(ErrCodeInternal, "add key failed")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("key added: provider=%s key=%s", providerID, k.ID)
	dto := s.keyMetaDTO(*p, k)
	return &dto, nil
}

// KeyUpdateRequest 是 key_update 的请求体（部分更新；Key 非空 = 轮换值）。
type KeyUpdateRequest struct {
	Name     *string `json:"name,omitempty"`
	Priority *int    `json:"priority,omitempty"`
	IsActive *bool   `json:"isActive,omitempty"`
	Key      *string `json:"key,omitempty"`
	Account  *string `json:"account,omitempty"`
	Proxy    *string `json:"proxy,omitempty"`
}

// KeyUpdate 实现工具 key_update。
func (s *Service) KeyUpdate(providerID, keyID string, req KeyUpdateRequest) (*KeyMetaDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	var cur config.Key
	found := false
	for _, k := range p.Keys {
		if k.ID == keyID {
			cur = k
			found = true
			break
		}
	}
	if !found {
		return nil, NewAPIError(ErrCodeNotFound, "key "+keyID+" not found on provider "+providerID)
	}
	merged := cur
	if req.Name != nil {
		merged.Name = *req.Name
	}
	if req.Priority != nil {
		merged.Priority = *req.Priority
	}
	if req.IsActive != nil {
		merged.IsActive = *req.IsActive
	}
	if req.Key != nil && *req.Key != "" {
		if IsRedactedSecretPlaceholder(*req.Key) {
			return nil, NewAPIError(ErrCodeValidation, "key looks like a redacted placeholder (e.g. *** or sk-******); provide the full plaintext API key")
		}
		merged.Key = *req.Key
	}
	if req.Account != nil {
		merged.Account = *req.Account
	}
	if req.Proxy != nil {
		merged.Proxy = *req.Proxy
	}
	// registry.UpdateKey 的契约：updates.Key 非空才覆盖明文。
	updates := merged
	if req.Key == nil || *req.Key == "" {
		updates.Key = ""
	}
	if !s.deps.Reg.UpdateKey(providerID, keyID, updates) {
		return nil, NewAPIError(ErrCodeInternal, "update key failed")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("key updated: provider=%s key=%s", providerID, keyID)
	p2, _ := s.deps.Reg.GetProvider(providerID)
	for _, k := range p2.Keys {
		if k.ID == keyID {
			dto := s.keyMetaDTO(*p2, k)
			return &dto, nil
		}
	}
	return nil, NewAPIError(ErrCodeInternal, "key vanished after update")
}

// KeyDeleteResult 是 key_delete 的响应。
type KeyDeleteResult struct {
	Deleted    []string `json:"deleted"`
	Missing    []string `json:"missing,omitempty"`
	PinCleared bool     `json:"pinCleared"`
}

// KeyDelete 实现工具 key_delete：删除/停用 Key 并同步清理
// Selector.manualPins 与 QuotaTracker（清理缺口闭环）。
func (s *Service) KeyDelete(providerID string, keyIDs []string) (*KeyDeleteResult, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	if len(keyIDs) == 0 {
		return nil, NewAPIError(ErrCodeValidation, "keyIds is required")
	}
	out := &KeyDeleteResult{}
	for _, kid := range keyIDs {
		// 清理缺口 1：manualPins——被删 Key 正是手动钉选时清除钉选。
		if s.deps.Selector != nil && s.deps.Selector.ManualKey(providerID) == kid {
			s.deps.Selector.SetManualKey(providerID, "")
			out.PinCleared = true
		}
		if s.deps.Reg.DeleteKey(providerID, kid) {
			// 清理缺口 2：QuotaTracker——从该 Provider 全部模型的配额视图中移除。
			if s.deps.QuotaTracker != nil {
				for _, m := range p.Models {
					s.deps.QuotaTracker.RemoveKey(p.Name, m.ID, kid)
				}
			}
			out.Deleted = append(out.Deleted, kid)
		} else {
			out.Missing = append(out.Missing, kid)
		}
	}
	if len(out.Deleted) > 0 {
		if err := s.saveConfig(); err != nil {
			return nil, err
		}
		s.logf("keys deleted: provider=%s keys=%v", providerID, out.Deleted)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// D. Model CRUD 与多维筛选
// ---------------------------------------------------------------------------

// ModelListFilter 是 model_list 的查询参数。
type ModelListFilter struct {
	ProviderID      string
	ManagementMode  string // "manual" | "freehub" | ""(all)
	OnlyAvailable   bool
	Protocol        string
	Capability      string
	ModalityProfile string
	Kind            string
	QuotaType       string
	IncludeCombos   bool
}

// ModelListResponse 是 model_list 的响应。
type ModelListResponse struct {
	Models []ModelDTO          `json:"models"`
	Combos []ComboAvailability `json:"combos,omitempty"`
	Total  int                 `json:"total"`
}

// ModelList 实现工具 model_list（多维筛选，能力/协议正交）。
func (s *Service) ModelList(f ModelListFilter) (*ModelListResponse, *APIError) {
	if f.ModalityProfile != "" {
		if _, _, ok := CapabilitiesForProfile(f.ModalityProfile); !ok {
			return nil, NewAPIError(ErrCodeValidation, "unknown modalityProfile "+f.ModalityProfile)
		}
	}
	if f.Capability != "" && !isValidCapability(f.Capability) {
		return nil, NewAPIError(ErrCodeValidation, "unknown capability "+f.Capability)
	}
	out := &ModelListResponse{}
	cfg := s.deps.Reg.Config()
	for _, p := range cfg.Providers {
		// managementMode 过滤。
		switch f.ManagementMode {
		case "manual":
			if IsFreeHubProvider(p) {
				continue
			}
		case "freehub":
			if !IsFreeHubProvider(p) {
				continue
			}
		}
		// feat/freehub-adjust E：对 manager 真相复核启用开关——禁用的 provider
		// 可能在注册表里短暂残留（SyncKeys 异步 hook 的毫秒级窗口）。
		if IsFreeHubProvider(p) && s.deps.FreeHub != nil && !s.deps.FreeHub.JethubEnabled(p.ID) {
			continue
		}
		if f.ProviderID != "" && p.ID != f.ProviderID && p.Prefix != f.ProviderID {
			continue
		}
		for _, m := range p.Models {
			md := s.modelDTO(p, m)
			if f.OnlyAvailable && !md.Available {
				continue
			}
			if f.Kind != "" && md.Kind != f.Kind {
				continue
			}
			if f.QuotaType != "" && md.QuotaType != f.QuotaType {
				continue
			}
			if f.Protocol != "" && !modelMatchesProtocol(md, f.Protocol) {
				continue
			}
			if f.Capability != "" && !containsString(md.Capabilities, f.Capability) {
				continue
			}
			if f.ModalityProfile != "" && md.ModalityProfile != f.ModalityProfile {
				continue
			}
			out.Models = append(out.Models, md)
		}
	}
	out.Total = len(out.Models)
	if f.IncludeCombos && s.deps.ComboRes != nil {
		for _, c := range cfg.Combos {
			ca := ComboAvailability{Name: c.Name, Strategy: c.Strategy, Models: c.Models, Disabled: c.Disabled}
			if s.deps.Selector != nil {
				for _, ref := range c.Models {
					if pid, mid, ok := splitModelRef(ref); ok {
						if realID, ok := s.resolveComboMemberProviderID(pid); ok &&
							s.deps.Selector.IsModelAvailable(realID, mid) {
							ca.AvailableModels++
						}
					}
				}
			}
			out.Combos = append(out.Combos, ca)
		}
	}
	return out, nil
}

func isValidCapability(c string) bool { return containsString(ValidCapabilities, c) }

func containsString(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// modelMatchesProtocol 报告模型是否匹配协议过滤值（文本协议直接命中；
// image:<p> 命中 ImgProtocol；探测协议集合命中任一）。
func modelMatchesProtocol(md ModelDTO, proto string) bool {
	// 空 TextProtocol 默认 openai-compat 仅对文本类模型成立：图像模型
	// （ImgProtocol 非空或 Kind=image）与向量模型（Kind=embedding 或
	// 显式归属非 chat 协议如纯 openai-embedding）不得被 protocol=openai-compat
	// 误匹配。
	textLike := (md.Kind == "" || md.Kind == "text") && md.ImgProtocol == ""
	if textLike {
		for _, p := range md.Protocols {
			switch p {
			case "", "auto", ProtoOpenAICompat, ProtoOpenAIResponses, ProtoAnthropic, ProtoGoogle:
				// chat 族协议：不影响文本类判定。
			default:
				textLike = false
			}
		}
	}
	if proto == md.TextProtocol || (md.TextProtocol == "" && proto == ProtoOpenAICompat && textLike) {
		return true
	}
	if strings.HasPrefix(proto, "image:") && NormalizeProtocol(proto) == md.ImgProtocol {
		return true
	}
	if !strings.HasPrefix(proto, "image:") && containsString(md.Protocols, proto) {
		return true
	}
	return false
}

// splitModelRef 解析 "prefix/model" 引用为 (providerID, modelID)：
// providerID 可能是前缀也可能是真实 ID，这里只做字符串切分，
// 可用性查询由调用方交给 selector（其内部按前缀解析）。
func splitModelRef(ref string) (string, string, bool) {
	i := strings.Index(ref, "/")
	if i <= 0 || i == len(ref)-1 {
		return "", "", false
	}
	return ref[:i], ref[i+1:], true
}

// resolveComboMemberProviderID 把 Combo 成员引用里的前缀解析为 Provider
// 真实 ID：Selector.IsModelAvailable 以真实 ID 为键，id != prefix 时直接
// 传前缀会恒判不可用（availableModelCount 恒 0）。先按前缀查，查不到
// 再按真实 ID 兜底（成员可能直接写 ID）。
func (s *Service) resolveComboMemberProviderID(ref string) (string, bool) {
	if p, ok := s.deps.Reg.GetProviderByPrefix(ref); ok && p != nil {
		return p.ID, true
	}
	if _, ok := s.deps.Reg.GetProvider(ref); ok {
		return ref, true
	}
	return "", false
}

// ModelUpsertRequest 是 model_upsert 的请求体。
type ModelUpsertRequest struct {
	QuotaType           *string                  `json:"quotaType,omitempty"`
	Alias               *string                  `json:"alias,omitempty"`
	Note                *string                  `json:"note,omitempty"`
	Kind                *string                  `json:"kind,omitempty"`
	ImgProtocol         *string                  `json:"imgProtocol,omitempty"`
	TextProtocol        *string                  `json:"textProtocol,omitempty"`
	Protocols           []string                 `json:"protocols,omitempty"`
	Capabilities        []string                 `json:"capabilities,omitempty"`
	ModalityProfile     string                   `json:"modalityProfile,omitempty"`
	ImgSizes            []string                 `json:"imgSizes,omitempty"`
	ChatResponsesCompat *bool                    `json:"chatResponsesCompat,omitempty"`
	NIM                 *config.ModelNIMOverride `json:"nim,omitempty"`
}

// ModelUpsert 实现工具 model_upsert：capabilities 与 modalityProfile
// 正交写入（profile 展开为 capabilities + kind；显式 capabilities 优先）。
func (s *Service) ModelUpsert(providerID, modelID string, req ModelUpsertRequest) (*ModelDTO, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(modelID) == "" {
		return nil, NewAPIError(ErrCodeValidation, "modelId is required")
	}
	// 取现值作为基底（不存在则空基底 = 新建）。
	var base config.ModelDef
	for _, m := range p.Models {
		if m.ID == modelID {
			base = m
			break
		}
	}
	base.ID = modelID
	if req.QuotaType != nil {
		base.QuotaType = *req.QuotaType
	}
	if req.Alias != nil {
		base.Alias = *req.Alias
	}
	if req.Note != nil {
		base.Note = *req.Note
	}
	if req.Kind != nil {
		base.Kind = *req.Kind
	}
	if req.ImgProtocol != nil {
		base.ImgProtocol = *req.ImgProtocol
	}
	if req.TextProtocol != nil {
		base.TextProtocol = *req.TextProtocol
	}
	if req.Protocols != nil {
		base.Protocols = req.Protocols
	}
	if req.ImgSizes != nil {
		base.ImgSizes = req.ImgSizes
	}
	if req.ChatResponsesCompat != nil {
		base.ChatResponsesCompat = *req.ChatResponsesCompat
	}
	if req.NIM != nil {
		base.NIMOver = req.NIM
	}
	// 能力维度：modalityProfile 展开 → capabilities；显式 capabilities 覆盖。
	if req.ModalityProfile != "" {
		caps, kind, ok := CapabilitiesForProfile(req.ModalityProfile)
		if !ok {
			return nil, NewAPIError(ErrCodeValidation, "unknown modalityProfile "+req.ModalityProfile)
		}
		base.Capabilities = caps
		if req.Kind == nil {
			base.Kind = kind
		}
	}
	if req.Capabilities != nil {
		for _, c := range req.Capabilities {
			if !isValidCapability(c) {
				return nil, NewAPIError(ErrCodeValidation, "unknown capability "+c)
			}
		}
		base.Capabilities = req.Capabilities
	}
	if base.QuotaType == "" {
		base.QuotaType = "limited"
	}
	if !s.deps.Reg.UpsertModel(providerID, base) {
		return nil, NewAPIError(ErrCodeConflict, "model upsert failed (alias conflict?)")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("model upserted: %s/%s", providerID, modelID)
	p2, _ := s.deps.Reg.GetProvider(providerID)
	for _, m := range p2.Models {
		if m.ID == modelID {
			md := s.modelDTO(*p2, m)
			return &md, nil
		}
	}
	return nil, NewAPIError(ErrCodeInternal, "model vanished after upsert")
}

// ModelDelete 实现工具 model_delete。
func (s *Service) ModelDelete(providerID, modelID string) (map[string]any, *APIError) {
	if err := s.checkWrite(); err != nil {
		return nil, err
	}
	p, ok := s.deps.Reg.GetProvider(providerID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+providerID+" not found")
	}
	if err := s.checkFreeHubWrite(*p); err != nil {
		return nil, err
	}
	if !s.deps.Reg.DeleteModel(providerID, modelID) {
		return nil, NewAPIError(ErrCodeNotFound, "model "+modelID+" not found on provider "+providerID)
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}
	s.logf("model deleted: %s/%s", providerID, modelID)
	return map[string]any{"ok": true, "providerId": providerID, "modelId": modelID}, nil
}

// ---------------------------------------------------------------------------
// E. 探测、按 Key ID 测活与全模态调用
// ---------------------------------------------------------------------------

// ProbeRequest 是 model_probe 的请求体。
type ProbeRequest struct {
	Mode       string   `json:"mode"` // validate | key-test | protocol | capability | fetch-models
	ProviderID string   `json:"providerId"`
	ModelID    string   `json:"modelId,omitempty"`
	KeyID      string   `json:"keyId,omitempty"`
	KeyIDs     []string `json:"keyIds,omitempty"`
	Capability string   `json:"capability,omitempty"`
	Protocols  []string `json:"protocols,omitempty"`
	TimeoutSec int      `json:"timeoutSec,omitempty"`
}

// KeyTestResult 是 key-test 的单 Key 结果。
type KeyTestResult struct {
	KeyID      string `json:"keyId"`
	KeyName    string `json:"keyName,omitempty"`
	OK         bool   `json:"ok"`
	StatusCode int    `json:"statusCode"`
	LatencyMs  int64  `json:"latencyMs"`
	Error      string `json:"error,omitempty"`
	// RecommendedAction: keep | cooldown_wait | disable | delete。
	RecommendedAction string `json:"recommendedAction"`
	TraceID           string `json:"traceId,omitempty"`
}

// ProbeResponse 是 model_probe 的响应（按 mode 填充不同字段）。
type ProbeResponse struct {
	Mode          string              `json:"mode"`
	ProviderID    string              `json:"providerId"`
	ModelID       string              `json:"modelId,omitempty"`
	Valid         bool                `json:"valid,omitempty"`
	Issues        []string            `json:"issues,omitempty"`
	KeyCount      int                 `json:"keyCount,omitempty"`
	ActiveKeys    int                 `json:"activeKeyCount,omitempty"`
	Results       []KeyTestResult     `json:"results,omitempty"`
	Protocols     []ProtocolProbeItem `json:"protocols,omitempty"`
	Capability    *CapabilityResult   `json:"capability,omitempty"`
	FetchedModels []string            `json:"fetchedModels,omitempty"`
	FetchSource   string              `json:"fetchSource,omitempty"`
}

// ProtocolProbeItem 是 protocol 模式的单协议结果。
type ProtocolProbeItem struct {
	Protocol   string `json:"protocol"`
	OK         bool   `json:"ok"`
	StatusCode int    `json:"statusCode"`
	LatencyMs  int64  `json:"latencyMs"`
	Error      string `json:"error,omitempty"`
}

// CapabilityResult 是 capability 模式的结果。
type CapabilityResult struct {
	Capability string `json:"capability"`
	Probed     bool   `json:"probed"`
	OK         bool   `json:"ok"`
	StatusCode int    `json:"statusCode"`
	LatencyMs  int64  `json:"latencyMs"`
	Error      string `json:"error,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// ModelProbe 实现工具 model_probe。
func (s *Service) ModelProbe(req ProbeRequest) (*ProbeResponse, *APIError) {
	p, ok := s.deps.Reg.GetProvider(req.ProviderID)
	if !ok {
		return nil, NewAPIError(ErrCodeNotFound, "provider "+req.ProviderID+" not found")
	}
	resp := &ProbeResponse{Mode: req.Mode, ProviderID: p.ID, ModelID: req.ModelID}
	switch req.Mode {
	case "validate":
		resp.Valid = true
		resp.KeyCount = len(p.Keys)
		for _, k := range p.Keys {
			if k.IsActive {
				resp.ActiveKeys++
			}
		}
		if !strings.HasPrefix(p.BaseURL, "http://") && !strings.HasPrefix(p.BaseURL, "https://") && !IsFreeHubProvider(*p) {
			resp.Issues = append(resp.Issues, "baseUrl is not an http(s) URL")
			resp.Valid = false
		}
		if resp.ActiveKeys == 0 {
			resp.Issues = append(resp.Issues, "no active keys")
		}
		if req.ModelID != "" {
			found := false
			for _, m := range p.Models {
				if m.ID == req.ModelID {
					found = true
					break
				}
			}
			if !found {
				resp.Issues = append(resp.Issues, "model "+req.ModelID+" not registered on provider")
			}
		}
		return resp, nil
	case "key-test":
		return s.probeKeyTest(resp, *p, req)
	case "protocol":
		return s.probeProtocols(resp, *p, req)
	case "capability":
		return s.probeCapability(resp, *p, req)
	case "fetch-models":
		return s.fetchModels(resp, *p)
	default:
		return nil, NewAPIError(ErrCodeValidation, "unknown probe mode "+req.Mode+" (legal: validate, key-test, protocol, capability, fetch-models)")
	}
}

// probeKeyTest 按 keyId（或全部活跃 Key）逐个钉选探活：pinnedKeyID
// 单次尝试、不 failover、不写生产冷却态；返回 recommendedAction 与 traceId。
func (s *Service) probeKeyTest(resp *ProbeResponse, p config.Provider, req ProbeRequest) (*ProbeResponse, *APIError) {
	if err := s.checkFreeHubReady(p); err != nil {
		return nil, err
	}
	if req.ModelID == "" {
		return nil, NewAPIError(ErrCodeValidation, "modelId is required for key-test")
	}
	// 目标 Key 集合：显式 keyId/keyIds 优先，否则全部活跃 Key。
	var targets []config.Key
	if req.KeyID != "" {
		for _, k := range p.Keys {
			if k.ID == req.KeyID {
				targets = append(targets, k)
			}
		}
		if len(targets) == 0 {
			return nil, NewAPIError(ErrCodeNotFound, "key "+req.KeyID+" not found on provider "+p.ID)
		}
	} else if len(req.KeyIDs) > 0 {
		want := make(map[string]bool, len(req.KeyIDs))
		for _, id := range req.KeyIDs {
			want[id] = true
		}
		for _, k := range p.Keys {
			if want[k.ID] {
				targets = append(targets, k)
			}
		}
	} else {
		for _, k := range p.Keys {
			if k.IsActive {
				targets = append(targets, k)
			}
		}
	}
	if len(targets) == 0 {
		return nil, NewAPIError(ErrCodeNoAvailableKey, "no active keys to test on provider "+p.ID)
	}
	slotOK, release := s.acquireSlot()
	if !slotOK {
		return nil, NewAPIError(ErrCodeRateLimited, "probe/concurrency limit reached, retry later")
	}
	defer release()

	callName := p.Prefix + "/" + req.ModelID
	body, _ := json.Marshal(map[string]any{
		"model":    callName,
		"messages": []any{map[string]any{"role": "user", "content": "ping"}},
	})
	for _, k := range targets {
		res := s.pinnedProbeOnce(p, req.ModelID, callName, k, body)
		resp.Results = append(resp.Results, res)
	}
	return resp, nil
}

// pinnedProbeOnce 对单个 Key 执行钉选探活（经真实 proxy 路径）。
func (s *Service) pinnedProbeOnce(p config.Provider, modelID, callName string, k config.Key, body []byte) KeyTestResult {
	res := KeyTestResult{KeyID: k.ID, KeyName: k.Name}
	callID := s.newCallID()
	ch := s.traces.Expect(callID, 2)
	// 早退兜底：NewRequest 失败等路径未走到 Collect 时注销等待器。
	defer s.traces.Cancel(callID)

	ctx := context.Background()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://tinylab.harness/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		res.Error = err.Error()
		res.RecommendedAction = "keep"
		return res
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(proxy.TraceCallHeader, callID)
	httpReq.Header.Set("X-TinyLab-Source", "harness")
	// 钉选：绕过轮转/冷却，单次尝试不 failover，不污染生产冷却态。
	httpReq = httpReq.WithContext(proxy.WithPinnedKey(httpReq.Context(), k.ID))

	cw := newCaptureWriter()
	start := time.Now()
	s.deps.Proxy.ChatCompletions(cw, httpReq)
	res.LatencyMs = time.Since(start).Milliseconds()
	res.StatusCode = cw.status
	res.OK = cw.status >= 200 && cw.status < 300
	if !res.OK {
		res.Error = clipProbeText(string(cw.body.Bytes()), 300)
	}
	res.RecommendedAction = recommendedActionForStatus(res.StatusCode, res.Error)
	// traceId：等待 recordUsage 经 TraceSink 投递的记录。
	recs := s.traces.Collect(callID, ch, 2*time.Second)
	if len(recs) > 0 {
		res.TraceID = recs[0].ID
	}
	return res
}

// recommendedActionForStatus 把探活 HTTP 状态映射为处置建议：
//   - 2xx            → keep（健康）
//   - 429            → cooldown_wait（限流，等待冷却）
//   - 401/403/402    → disable（凭据被拒/余额耗尽）
//   - 404            → delete（上游资源永久消失）
//   - 408/504/网络错误 → keep（瞬时，可重试）
//   - 其他 4xx/5xx    → keep（多为请求形状/上游瞬时问题）
func recommendedActionForStatus(status int, netErr string) string {
	switch {
	case status >= 200 && status < 300:
		return "keep"
	case status == http.StatusTooManyRequests:
		return "cooldown_wait"
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusPaymentRequired:
		return "disable"
	case status == http.StatusNotFound:
		return "delete"
	case status == 0 && netErr != "":
		return "keep" // 网络错误：瞬时
	case status == http.StatusRequestTimeout, status == http.StatusGatewayTimeout:
		return "keep"
	default:
		return "keep"
	}
}

func clipProbeText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// probeProtocols 对候选协议做最小请求探测（管理类 client，直连/配置代理）。
func (s *Service) probeProtocols(resp *ProbeResponse, p config.Provider, req ProbeRequest) (*ProbeResponse, *APIError) {
	if err := s.checkFreeHubReady(p); err != nil {
		return nil, err
	}
	if req.ModelID == "" {
		return nil, NewAPIError(ErrCodeValidation, "modelId is required for protocol probe")
	}
	if IsFreeHubProvider(p) {
		return nil, NewAPIError(ErrCodeFreeHubReadOnly, "protocol probing against Free Hub bridges is not supported; use model_invoke (real bridge path) instead")
	}
	key := firstActiveKey(p)
	if key == "" {
		return nil, NewAPIError(ErrCodeNoAvailableKey, "no active keys on provider "+p.ID)
	}
	candidates := req.Protocols
	if len(candidates) == 0 {
		m, ok := findModel(p, req.ModelID)
		if ok && len(m.Protocols) > 0 {
			candidates = m.Protocols
		} else if ok && m.TextProtocol != "" && m.TextProtocol != "auto" {
			candidates = []string{m.TextProtocol}
		} else {
			candidates = []string{ProtoOpenAICompat, ProtoOpenAIResponses, ProtoAnthropic, ProtoGoogle}
		}
	}
	slotOK, release := s.acquireSlot()
	if !slotOK {
		return nil, NewAPIError(ErrCodeRateLimited, "probe/concurrency limit reached, retry later")
	}
	defer release()

	client := s.deps.Proxy.ManagementClient(p)
	for _, proto := range candidates {
		item := ProtocolProbeItem{Protocol: proto}
		start := time.Now()
		ok, status, errMsg := probeProtocolOnce(client, p, req.ModelID, key, proto)
		item.OK = ok
		item.StatusCode = status
		item.LatencyMs = time.Since(start).Milliseconds()
		item.Error = clipProbeText(errMsg, 300)
		resp.Protocols = append(resp.Protocols, item)
	}
	return resp, nil
}

func firstActiveKey(p config.Provider) string {
	for _, k := range p.Keys {
		if k.IsActive && k.Key != "" {
			return k.Key
		}
	}
	if len(p.Keys) > 0 {
		return p.Keys[0].Key
	}
	return ""
}

func findModel(p config.Provider, modelID string) (config.ModelDef, bool) {
	for _, m := range p.Models {
		if m.ID == modelID {
			return m, true
		}
	}
	return config.ModelDef{}, false
}

// probeProtocolOnce 对单一协议发最小请求。返回 (ok, statusCode, errMsg)。
func probeProtocolOnce(client *http.Client, p config.Provider, modelID, apiKey, proto string) (bool, int, string) {
	base := strings.TrimRight(p.BaseURL, "/")
	var (
		urlStr      string
		contentType = "application/json"
		body        map[string]any
		headers     = map[string]string{}
	)
	switch proto {
	case ProtoOpenAICompat:
		urlStr = urlutil.BuildUpstreamURL(base, "/v1/chat/completions")
		body = map[string]any{"model": modelID, "messages": []any{map[string]any{"role": "user", "content": "ping"}}}
		headers["Authorization"] = "Bearer " + apiKey
	case ProtoOpenAIResponses:
		urlStr = urlutil.BuildUpstreamURL(base, "/v1/responses")
		body = map[string]any{"model": modelID, "input": "ping"}
		headers["Authorization"] = "Bearer " + apiKey
	case ProtoAnthropic:
		urlStr = urlutil.BuildUpstreamURL(base, "/v1/messages")
		body = map[string]any{
			"model":      modelID,
			"max_tokens": 16,
			"messages":   []any{map[string]any{"role": "user", "content": "ping"}},
		}
		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
	case ProtoGoogle:
		urlStr = urlutil.BuildUpstreamURL(base, "/v1beta/models/"+modelID+":generateContent")
		body = map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "ping"}}}}}
		headers["x-goog-api-key"] = apiKey
	case ProtoOpenAIEmbedding:
		urlStr = urlutil.BuildUpstreamURL(base, "/v1/embeddings")
		body = map[string]any{"model": modelID, "input": "ping"}
		headers["Authorization"] = "Bearer " + apiKey
	default:
		return false, 0, "unknown protocol " + proto
	}
	raw, _ := json.Marshal(body)
	httpReq, err := http.NewRequest(http.MethodPost, urlStr, bytes.NewReader(raw))
	if err != nil {
		return false, 0, err.Error()
	}
	httpReq.Header.Set("Content-Type", contentType)
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return false, 0, err.Error()
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		return false, resp.StatusCode, clipProbeText(string(respBody), 300)
	}
	return true, resp.StatusCode, ""
}

// 极小合法 PNG 探针（运行期用标准库 encoder 生成，保证字节合法）：
// vision 用 1x1，image-edit 用 16x16。
var (
	tinyPNG1x1 = mustTinyPNGBase64(1)
	tinyPNG16  = mustTinyPNGBase64(16)
)

func mustTinyPNGBase64(size int) string {
	img := newSolidNRGBA(size, size)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return ""
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// probeCapability 用内置极小 PNG 探针对目标能力做真实调用验证。
func (s *Service) probeCapability(resp *ProbeResponse, p config.Provider, req ProbeRequest) (*ProbeResponse, *APIError) {
	if err := s.checkFreeHubReady(p); err != nil {
		return nil, err
	}
	capName := req.Capability
	if capName == "" {
		capName = "vision"
	}
	if !containsString(ValidCapabilities, capName) && capName != "text" {
		return nil, NewAPIError(ErrCodeValidation, "unknown capability "+capName)
	}
	// FreeHub Provider：能力探测走进程内 proxy（真实桥接路径），绝不
	// 用 ManagementClient 直连上游（桥接 Provider 无真实 BaseURL/Key 语义）。
	if IsFreeHubProvider(p) {
		return s.probeCapabilityFreeHub(resp, p, req, capName)
	}
	slotOK, release := s.acquireSlot()
	if !slotOK {
		return nil, NewAPIError(ErrCodeRateLimited, "probe/concurrency limit reached, retry later")
	}
	defer release()

	key := firstActiveKey(p)
	if key == "" && !IsFreeHubProvider(p) {
		return nil, NewAPIError(ErrCodeNoAvailableKey, "no active keys on provider "+p.ID)
	}
	client := s.deps.Proxy.ManagementClient(p)
	base := strings.TrimRight(p.BaseURL, "/")
	modelID := req.ModelID

	cr := &CapabilityResult{Capability: capName}
	switch capName {
	case "text":
		if modelID == "" {
			return nil, NewAPIError(ErrCodeValidation, "modelId is required")
		}
		cr.Probed = true
		start := time.Now()
		ok, status, errMsg := probeProtocolOnce(client, p, modelID, key, ProtoOpenAICompat)
		cr.OK, cr.StatusCode, cr.Error = ok, status, errMsg
		cr.LatencyMs = time.Since(start).Milliseconds()
	case "vision":
		if modelID == "" {
			return nil, NewAPIError(ErrCodeValidation, "modelId is required")
		}
		cr.Probed = true
		start := time.Now()
		body, _ := json.Marshal(map[string]any{
			"model": modelID,
			"messages": []any{map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "What color is this image? Answer in one word."},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + tinyPNG1x1}},
			}}},
		})
		ok, status, errMsg := doRawJSON(client, base, "/v1/chat/completions", key, body, p.APIType)
		cr.OK, cr.StatusCode, cr.Error = ok, status, errMsg
		cr.LatencyMs = time.Since(start).Milliseconds()
	case "video":
		// 视频能力没有标准化的极小探针载体（video data URL 各上游口径不一）：
		// 不做真实探测，回落到配置推断。
		cr.Probed = false
		cr.Reason = "video capability is inferred from configuration; no standard tiny-video probe exists"
		if modelID != "" {
			if m, ok := findModel(p, modelID); ok {
				caps, _ := InferCapabilities(m)
				cr.OK = containsString(caps, "video")
			}
		}
	case "audio":
		cr.Probed = false
		cr.Reason = "audio capability is inferred from configuration"
		if modelID != "" {
			if m, ok := findModel(p, modelID); ok {
				caps, _ := InferCapabilities(m)
				cr.OK = containsString(caps, "audio")
			}
		}
	case "image-generate":
		if modelID == "" {
			return nil, NewAPIError(ErrCodeValidation, "modelId is required")
		}
		cr.Probed = true
		size := "256x256"
		if m, ok := findModel(p, modelID); ok && len(m.ImgSizes) > 0 {
			size = m.ImgSizes[0]
		}
		body, _ := json.Marshal(map[string]any{"model": modelID, "prompt": "a red dot", "size": size, "n": 1})
		start := time.Now()
		ok, status, errMsg := doRawJSON(client, base, "/v1/images/generations", key, body, p.APIType)
		cr.OK, cr.StatusCode, cr.Error = ok, status, errMsg
		cr.LatencyMs = time.Since(start).Milliseconds()
	case "image-edit":
		if modelID == "" {
			return nil, NewAPIError(ErrCodeValidation, "modelId is required")
		}
		cr.Probed = true
		start := time.Now()
		ok, status, errMsg := doMultipartEdits(client, base, modelID, key, tinyPNG16, p.APIType)
		cr.OK, cr.StatusCode, cr.Error = ok, status, errMsg
		cr.LatencyMs = time.Since(start).Milliseconds()
	case "embedding":
		if modelID == "" {
			return nil, NewAPIError(ErrCodeValidation, "modelId is required")
		}
		cr.Probed = true
		body, _ := json.Marshal(map[string]any{"model": modelID, "input": "ping"})
		start := time.Now()
		ok, status, errMsg := doRawJSON(client, base, "/v1/embeddings", key, body, p.APIType)
		cr.OK, cr.StatusCode, cr.Error = ok, status, errMsg
		cr.LatencyMs = time.Since(start).Milliseconds()
	default:
		// reasoning/tools 等：无法用单次最小调用判定，回落推断。
		cr.Probed = false
		cr.Reason = "capability " + capName + " is inferred from configuration; no minimal probe exists"
		if modelID != "" {
			if m, ok := findModel(p, modelID); ok {
				caps, _ := InferCapabilities(m)
				cr.OK = containsString(caps, capName)
			}
		}
	}
	resp.Capability = cr
	return resp, nil
}

// probeCapabilityFreeHub 对 FreeHub Provider 的能力探测走进程内 proxy
// （与 model_invoke 同链路：真实桥接、未就绪已在前置检查返回 503、
// 绝不触发登录/浏览器）。无极小探针载体的能力（video/audio/reasoning/tools）
// 回落配置推断，与直连路径口径一致。
func (s *Service) probeCapabilityFreeHub(resp *ProbeResponse, p config.Provider, req ProbeRequest, capName string) (*ProbeResponse, *APIError) {
	cr := &CapabilityResult{Capability: capName}
	resp.Capability = cr
	switch capName {
	case "text", "vision", "image-generate", "image-edit", "embedding":
		// 可探测：继续构造最小请求。
	default:
		cr.Reason = "capability " + capName + " is inferred from configuration; no minimal probe exists"
		if req.ModelID != "" {
			if m, ok := findModel(p, req.ModelID); ok {
				caps, _ := InferCapabilities(m)
				cr.OK = containsString(caps, capName)
			}
		}
		return resp, nil
	}
	if req.ModelID == "" {
		return nil, NewAPIError(ErrCodeValidation, "modelId is required")
	}
	slotOK, release := s.acquireSlot()
	if !slotOK {
		return nil, NewAPIError(ErrCodeRateLimited, "probe/concurrency limit reached, retry later")
	}
	defer release()

	callName := p.Prefix + "/" + req.ModelID
	ireq := &InvokeRequest{Model: callName, ProviderID: p.ID, ModelID: req.ModelID, N: 1}
	var kind string
	switch capName {
	case "text":
		kind = KindText
		ireq.Prompt = "ping"
	case "vision":
		kind = KindMultimodal
		ireq.Prompt = "What color is this image? Answer in one word."
		ireq.Images = []string{tinyPNG1x1}
	case "image-generate":
		kind = KindImageGenerate
		ireq.Prompt = "a red dot"
		if m, ok := findModel(p, req.ModelID); ok && len(m.ImgSizes) > 0 {
			ireq.Size = m.ImgSizes[0]
		}
	case "image-edit":
		kind = KindImageEdit
		ireq.Image = "data:image/png;base64," + tinyPNG16
		ireq.Prompt = "make it slightly bigger"
	case "embedding":
		kind = KindEmbedding
		ireq.Input = "ping"
	}
	path, body, contentType, dispatch := buildInvokeBody(ireq, callName, kind, s.targetProtocolFor(&p, req.ModelID))
	if dispatch == "" {
		return nil, NewAPIError(ErrCodeValidation, "cannot build probe request for capability "+capName)
	}
	callID := s.newCallID()
	// 等待器注册仅为 TraceSink 投递路径完整；能力探测不收取记录
	// （CapabilityResult 无 traceId 字段），defer Cancel 防泄漏。
	s.traces.Expect(callID, 4)
	defer s.traces.Cancel(callID)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://tinylab.harness"+path, bytes.NewReader(body))
	if err != nil {
		return nil, NewAPIError(ErrCodeInternal, err.Error())
	}
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	httpReq.Header.Set(proxy.TraceCallHeader, callID)
	httpReq.Header.Set("X-TinyLab-Source", "harness")
	cw := newCaptureWriter()
	start := time.Now()
	invokeDispatch(s.deps.Proxy, dispatch, cw, httpReq)
	cr.Probed = true
	cr.StatusCode = cw.status
	cr.OK = cw.status >= 200 && cw.status < 300
	cr.LatencyMs = time.Since(start).Milliseconds()
	if !cr.OK {
		cr.Error = clipProbeText(string(cw.body.Bytes()), 300)
	}
	return resp, nil
}

// doRawJSON 向 {base}{path} 发最小 JSON 请求（协议探测共用）。
func doRawJSON(client *http.Client, base, path, apiKey string, body []byte, apiType string) (bool, int, string) {
	httpReq, err := http.NewRequest(http.MethodPost, urlutil.BuildUpstreamURL(base, path), bytes.NewReader(body))
	if err != nil {
		return false, 0, err.Error()
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiType == "anthropic" {
		httpReq.Header.Set("x-api-key", apiKey)
		httpReq.Header.Set("anthropic-version", "2023-06-01")
	} else {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return false, 0, err.Error()
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		return false, resp.StatusCode, clipProbeText(string(respBody), 300)
	}
	return true, resp.StatusCode, ""
}

// doMultipartEdits 用 16x16 PNG 做 /v1/images/edits multipart 探针。
func doMultipartEdits(client *http.Client, base, modelID, apiKey, pngB64, apiType string) (bool, int, string) {
	imgBytes, err := base64.StdEncoding.DecodeString(pngB64)
	if err != nil {
		return false, 0, "invalid probe PNG"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model", modelID)
	_ = mw.WriteField("prompt", "make it slightly bigger")
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image"; filename="probe.png"`))
	h.Set("Content-Type", "image/png")
	part, _ := mw.CreatePart(h)
	if part != nil {
		_, _ = part.Write(imgBytes)
	}
	_ = mw.Close()
	httpReq, err := http.NewRequest(http.MethodPost, urlutil.BuildUpstreamURL(base, "/v1/images/edits"), bytes.NewReader(buf.Bytes()))
	if err != nil {
		return false, 0, err.Error()
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	if apiType == "anthropic" {
		httpReq.Header.Set("x-api-key", apiKey)
	} else {
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return false, 0, err.Error()
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 400 {
		return false, resp.StatusCode, clipProbeText(string(respBody), 300)
	}
	return true, resp.StatusCode, ""
}

// fetchModels 拉取上游模型清单。FreeHub Provider 不走上游：直接返回
// 注册表中的桥接模型清单（只读，无凭据接触）。
func (s *Service) fetchModels(resp *ProbeResponse, p config.Provider) (*ProbeResponse, *APIError) {
	if IsFreeHubProvider(p) {
		resp.FetchSource = "registry-bridge"
		for _, m := range p.Models {
			resp.FetchedModels = append(resp.FetchedModels, m.ID)
		}
		return resp, nil
	}
	key := firstActiveKey(p)
	if key == "" {
		return nil, NewAPIError(ErrCodeNoAvailableKey, "no active keys on provider "+p.ID)
	}
	slotOK, release := s.acquireSlot()
	if !slotOK {
		return nil, NewAPIError(ErrCodeRateLimited, "probe/concurrency limit reached, retry later")
	}
	defer release()
	client := s.deps.Proxy.ManagementClient(p)
	urlStr := urlutil.BuildUpstreamURL(strings.TrimRight(p.BaseURL, "/"), "/v1/models")
	httpReq, err := http.NewRequest(http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, NewAPIError(ErrCodeInternal, err.Error())
	}
	httpReq.Header.Set("Authorization", "Bearer "+key)
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return nil, NewAPIError(ErrCodeUpstreamError, "fetch models failed: "+err.Error())
	}
	defer httpResp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(httpResp.Body, 4<<20))
	if httpResp.StatusCode >= 400 {
		return nil, NewAPIError(ErrCodeUpstreamError, fmt.Sprintf("upstream returned %d: %s", httpResp.StatusCode, clipProbeText(string(raw), 300)))
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, NewAPIError(ErrCodeUpstreamError, "unparseable /v1/models response")
	}
	resp.FetchSource = "upstream"
	for _, d := range parsed.Data {
		if d.ID != "" {
			resp.FetchedModels = append(resp.FetchedModels, d.ID)
		}
	}
	return resp, nil
}

// ---------------------------------------------------------------------------
// invoke：全模态调用（text / multimodal / image-generate / image-edit / embedding）
// ---------------------------------------------------------------------------

// 调用 kind 词表。
const (
	KindText          = "text"
	KindMultimodal    = "multimodal"
	KindImageGenerate = "image-generate"
	KindImageEdit     = "image-edit"
	KindEmbedding     = "embedding"
)

// ValidInvokeKinds 是合法 kind。
var ValidInvokeKinds = []string{KindText, KindMultimodal, KindImageGenerate, KindImageEdit, KindEmbedding}

// InvokeRequest 是 model_invoke 的请求体。
type InvokeRequest struct {
	Model              string           `json:"model,omitempty"`
	ProviderID         string           `json:"providerId,omitempty"`
	ModelID            string           `json:"modelId,omitempty"`
	Kind               string           `json:"kind,omitempty"`
	System             string           `json:"system,omitempty"`
	Messages           []map[string]any `json:"messages,omitempty"`
	Prompt             string           `json:"prompt,omitempty"`
	Input              any              `json:"input,omitempty"`
	Images             []string         `json:"images,omitempty"`
	Image              string           `json:"image,omitempty"`
	Mask               string           `json:"mask,omitempty"`
	Size               string           `json:"size,omitempty"`
	N                  int              `json:"n,omitempty"`
	Stream             bool             `json:"stream,omitempty"`
	MaxTokens          int              `json:"maxTokens,omitempty"`
	Temperature        *float64         `json:"temperature,omitempty"`
	TopP               *float64         `json:"topP,omitempty"`
	Stop               flexibleStrings  `json:"stop,omitempty"`
	Seed               *int64           `json:"seed,omitempty"`
	MaxTokensSnake     *int             `json:"max_tokens,omitempty"` // maxTokens 的 snake_case 别名（二者同用时 maxTokens 优先）
	TopPSnake          *float64         `json:"top_p,omitempty"`      // topP 的 snake_case 别名（二轮盲测精修 P3；二者同用时 topP 优先）
	KeyID              string           `json:"keyId,omitempty"`
	IncludeTrace       bool             `json:"includeTrace,omitempty"`
	IncludeMediaBase64 bool             `json:"includeMediaBase64,omitempty"`
	TimeoutSec         int              `json:"timeoutSec,omitempty"`
}

// flexibleStrings 接受 JSON 字符串或字符串数组（stop 参数两种形状都常见）。
type flexibleStrings []string

func (f *flexibleStrings) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "null" {
		return nil
	}
	if strings.HasPrefix(s, "[") {
		var arr []string
		if err := json.Unmarshal(data, &arr); err != nil {
			return err
		}
		*f = arr
		return nil
	}
	var one string
	if err := json.Unmarshal(data, &one); err != nil {
		return err
	}
	if one == "" {
		return nil
	}
	*f = []string{one}
	return nil
}

// normalizeInvokeRequest 归一化生成控制参数：max_tokens 别名合并、
// stop 字符串归一为数组。Invoke / InvokeStreamHTTP / REST SSE 入口共用。
func normalizeInvokeRequest(req *InvokeRequest) {
	if req.MaxTokens == 0 && req.MaxTokensSnake != nil {
		req.MaxTokens = *req.MaxTokensSnake
	}
	req.MaxTokensSnake = nil
	// P3（二轮盲测精修）：top_p snake 别名，与 max_tokens 风格一致
	// （topP 优先）。
	if req.TopP == nil && req.TopPSnake != nil {
		req.TopP = req.TopPSnake
	}
	req.TopPSnake = nil
}

// injectGenParams 按目标协议把生成控制参数注入请求体的正确位置：
//   - openai-compat：max_tokens / temperature / top_p / stop / seed
//   - openai-responses：max_output_tokens / temperature / top_p
//   - anthropic：max_tokens / temperature / top_p / stop_sequences
//   - google：generationConfig.{maxOutputTokens, temperature, topP, stopSequences}
//
// 显式参数缺省时不注入任何键（零值 temperature=0 也如实注入，用指针
// 区分"未传"与"传 0"）。未知协议回落 openai-compat 形状。
func injectGenParams(body map[string]any, req *InvokeRequest, proto string) {
	hasTemp := req.Temperature != nil
	hasTopP := req.TopP != nil
	hasStop := len(req.Stop) > 0
	hasSeed := req.Seed != nil
	if req.MaxTokens <= 0 && !hasTemp && !hasTopP && !hasStop && !hasSeed {
		return
	}
	switch proto {
	case ProtoOpenAIResponses:
		if req.MaxTokens > 0 {
			body["max_output_tokens"] = req.MaxTokens
		}
		if hasTemp {
			body["temperature"] = *req.Temperature
		}
		if hasTopP {
			body["top_p"] = *req.TopP
		}
	case ProtoAnthropic:
		if req.MaxTokens > 0 {
			body["max_tokens"] = req.MaxTokens
		}
		if hasTemp {
			body["temperature"] = *req.Temperature
		}
		if hasTopP {
			body["top_p"] = *req.TopP
		}
		if hasStop {
			body["stop_sequences"] = []string(req.Stop)
		}
	case ProtoGoogle:
		gc := map[string]any{}
		if req.MaxTokens > 0 {
			gc["maxOutputTokens"] = req.MaxTokens
		}
		if hasTemp {
			gc["temperature"] = *req.Temperature
		}
		if hasTopP {
			gc["topP"] = *req.TopP
		}
		if hasStop {
			gc["stopSequences"] = []string(req.Stop)
		}
		if len(gc) > 0 {
			body["generationConfig"] = gc
		}
	default: // openai-compat（含未知协议回落）
		if req.MaxTokens > 0 {
			body["max_tokens"] = req.MaxTokens
		}
		if hasTemp {
			body["temperature"] = *req.Temperature
		}
		if hasTopP {
			body["top_p"] = *req.TopP
		}
		if hasStop {
			body["stop"] = []string(req.Stop)
		}
		if hasSeed {
			body["seed"] = *req.Seed
		}
	}
}

// targetProtocolFor 解析调用目标的请求协议：优先模型显式 TextProtocol，
// 其次 Protocols 中第一个非 image:/非 auto 的文本协议，缺省 openai-compat。
func (s *Service) targetProtocolFor(p *config.Provider, modelID string) string {
	if p == nil || modelID == "" {
		return ProtoOpenAICompat
	}
	for _, m := range p.Models {
		if m.ID != modelID {
			continue
		}
		if m.TextProtocol != "" {
			return m.TextProtocol
		}
		for _, pr := range m.Protocols {
			if pr == "" || pr == "auto" || strings.HasPrefix(pr, "image:") || pr == ProtoOpenAIEmbedding {
				continue
			}
			return pr
		}
	}
	return ProtoOpenAICompat
}

// InvokeResult 是 model_invoke 的结果（非流式）。
type InvokeResult struct {
	Kind       string          `json:"kind"`
	Model      string          `json:"model"`
	ProviderID string          `json:"providerId,omitempty"`
	KeyID      string          `json:"keyId,omitempty"`
	Status     int             `json:"status"`
	LatencyMs  int64           `json:"latencyMs"`
	Body       json.RawMessage `json:"body,omitempty"`
	Text       string          `json:"text,omitempty"`
	TraceID    string          `json:"traceId,omitempty"`
	Traces     []TraceRecord   `json:"traces,omitempty"`
}

// newCallID 生成本进程唯一的 Harness 调用关联 ID。
func (s *Service) newCallID() string {
	return fmt.Sprintf("harness-%d-%d", time.Now().UnixNano(), s.callSeq.Add(1))
}

// resolveInvokeTarget 解析调用目标：providerId+modelId 优先，其次
// model（combo 名或 prefix/model）。返回 (provider, callName, modelDef, apiErr)。
func (s *Service) resolveInvokeTarget(req *InvokeRequest) (*config.Provider, string, config.ModelDef, *APIError) {
	if req.ProviderID != "" && req.ModelID != "" {
		p, ok := s.deps.Reg.GetProvider(req.ProviderID)
		if !ok {
			return nil, "", config.ModelDef{}, NewAPIError(ErrCodeNotFound, "provider "+req.ProviderID+" not found")
		}
		m, ok := findModel(*p, req.ModelID)
		if !ok {
			return nil, "", config.ModelDef{}, NewAPIError(ErrCodeNotFound, "model "+req.ModelID+" not found on provider "+req.ProviderID)
		}
		return p, p.Prefix + "/" + req.ModelID, m, nil
	}
	if req.Model != "" {
		if s.deps.ComboRes != nil && s.deps.ComboRes.IsComboName(req.Model) {
			return nil, req.Model, config.ModelDef{}, nil // combo：无单一 provider
		}
		if pid, mid, ok := splitModelRef(req.Model); ok {
			p, ok := s.deps.Reg.GetProviderByPrefix(pid)
			if !ok {
				return nil, "", config.ModelDef{}, NewAPIError(ErrCodeNotFound, "unknown provider prefix "+pid)
			}
			m, ok := findModel(*p, mid)
			if !ok {
				// 别名也可能：按别名解析。
				if realID, found := s.deps.Reg.ResolveModelAlias(p.Prefix, mid); found {
					m, _ = findModel(*p, realID)
				}
			}
			return p, p.Prefix + "/" + mid, m, nil
		}
		return nil, "", config.ModelDef{}, NewAPIError(ErrCodeValidation, "model must be combo name or prefix/model")
	}
	return nil, "", config.ModelDef{}, NewAPIError(ErrCodeValidation, "model or providerId+modelId is required")
}

// inferInvokeKind 决定调用 kind：显式优先，其次按模型能力推断。
func inferInvokeKind(req *InvokeRequest, m config.ModelDef) (string, *APIError) {
	if req.Kind != "" {
		if !containsString(ValidInvokeKinds, req.Kind) {
			return "", NewAPIError(ErrCodeValidation, "unknown kind "+req.Kind+" (legal: text, multimodal, image-generate, image-edit, embedding)")
		}
		return req.Kind, nil
	}
	if m.ID != "" {
		caps, _ := InferCapabilities(m)
		if containsString(caps, CapEmbedding) {
			return KindEmbedding, nil
		}
		if containsString(caps, CapImageGenerate) {
			return KindImageGenerate, nil
		}
	}
	if len(req.Images) > 0 || req.Image != "" {
		return KindMultimodal, nil
	}
	return KindText, nil
}

// buildInvokeMessages 构造 OpenAI 形状 messages（text/multimodal）。
func buildInvokeMessages(req *InvokeRequest) []map[string]any {
	if len(req.Messages) > 0 {
		return req.Messages
	}
	var msgs []map[string]any
	if req.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": req.System})
	}
	images := req.Images
	if req.Prompt != "" || len(images) > 0 {
		if len(images) == 0 {
			msgs = append(msgs, map[string]any{"role": "user", "content": req.Prompt})
		} else {
			content := []any{}
			if req.Prompt != "" {
				content = append(content, map[string]any{"type": "text", "text": req.Prompt})
			}
			for _, img := range images {
				content = append(content, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": normalizeDataURL(img, "image/png")},
				})
			}
			msgs = append(msgs, map[string]any{"role": "user", "content": content})
		}
	}
	return msgs
}

// normalizeDataURL 把裸 base64 补全为 data URL。
func normalizeDataURL(v, defaultMime string) string {
	if strings.HasPrefix(v, "data:") {
		return v
	}
	return "data:" + defaultMime + ";base64," + v
}

// Invoke 执行一次非流式调用（MCP tools/call 与 REST 非流式共用）。
func (s *Service) Invoke(req *InvokeRequest) (*InvokeResult, *APIError) {
	provider, callName, modelDef, apiErr := s.resolveInvokeTarget(req)
	if apiErr != nil {
		return nil, apiErr
	}
	kind, apiErr := inferInvokeKind(req, modelDef)
	if apiErr != nil {
		return nil, apiErr
	}
	// FreeHub 就绪检查（未就绪 503，绝不弹窗）。combo 目标跳过
	// 前置检查：成员就绪性由真实桥接路径在转发时判定。
	if provider != nil {
		if err := s.checkFreeHubReady(*provider); err != nil {
			return nil, err
		}
	}
	slotOK, release := s.acquireSlot()
	if !slotOK {
		return nil, NewAPIError(ErrCodeRateLimited, "probe/concurrency limit reached, retry later")
	}
	defer release()

	normalizeInvokeRequest(req)
	// 解析后的真实模型 ID（"prefix/model" 调用可能未显式传 modelId）。
	modelID := req.ModelID
	if modelDef.ID != "" {
		modelID = modelDef.ID
	}
	path, body, contentType, dispatch := buildInvokeBody(req, callName, kind, s.targetProtocolFor(provider, modelID))
	if dispatch == "" {
		return nil, NewAPIError(ErrCodeValidation, "cannot build request body for kind "+kind)
	}

	callID := s.newCallID()
	ch := s.traces.Expect(callID, 8)
	// 早退兜底：覆盖一切未走到 Collect 的 return 路径（waiters 泄漏防线）。
	defer s.traces.Cancel(callID)

	ctx := context.Background()
	if req.TimeoutSec > 0 {
		if req.TimeoutSec > 300 {
			req.TimeoutSec = 300
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutSec)*time.Second)
		defer cancel()
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://tinylab.harness"+path, bytes.NewReader(body))
	if err != nil {
		return nil, NewAPIError(ErrCodeInternal, err.Error())
	}
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	httpReq.Header.Set(proxy.TraceCallHeader, callID)
	httpReq.Header.Set("X-TinyLab-Source", "harness")
	if req.KeyID != "" {
		httpReq = httpReq.WithContext(proxy.WithPinnedKey(httpReq.Context(), req.KeyID))
	}

	cw := newCaptureWriter()
	start := time.Now()
	invokeDispatch(s.deps.Proxy, dispatch, cw, httpReq)
	latency := time.Since(start).Milliseconds()

	out := &InvokeResult{
		Kind: kind, Model: callName, Status: cw.status, LatencyMs: latency,
	}
	if provider != nil {
		out.ProviderID = provider.ID
	}
	out.KeyID = req.KeyID

	respBody := cw.body.Bytes()
	contentTypeHeader := cw.header.Get("Content-Type")
	if !req.IncludeMediaBase64 {
		// 默认净化：调用方未明确要求媒体时，响应体同样过媒体净化器
		// （与 TraceCache/ring 同一红线口径）。
		respBody = proxy.RedactBodyForTrace(respBody, contentTypeHeader)
	}
	if json.Valid(respBody) {
		out.Body = append(json.RawMessage(nil), respBody...)
	} else {
		out.Body, _ = json.Marshal(map[string]string{"raw": string(respBody)})
	}
	if kind == KindText || kind == KindMultimodal {
		out.Text = extractChatText(out.Body)
	}
	// trace 关联：先收集（含 4xx/5xx 失败路径——recordUsage 对失败同样
	// 经 TraceSink 投递），再判定是否映射为错误：失败路径也带 traceId，
	// 且 waiters 必被 Collect 注销（defer Cancel 仅兜底更早的早退）。
	recs := s.traces.Collect(callID, ch, 2*time.Second)
	if len(recs) > 0 {
		pick := pickTraceRecord(recs)
		out.TraceID = pick.ID
		// 非钉选调用：从 trace 记录回填实际使用的 Key（轮转选中者）。
		if req.KeyID == "" && pick.KeyID != "" {
			out.KeyID = pick.KeyID
		}
	}
	if cw.status >= 400 {
		// 上游错误：映射为统一错误码（仍携带完整结果供诊断）。
		code := ErrCodeUpstreamError
		if cw.status == http.StatusTooManyRequests {
			code = ErrCodeNoAvailableKey
		}
		if cw.status == http.StatusGatewayTimeout || cw.status == http.StatusRequestTimeout {
			code = ErrCodeUpstreamTimeout
		}
		details := map[string]any{
			"status":  cw.status,
			"body":    clipProbeText(string(respBody), 500),
			"traceId": out.TraceID,
		}
		// 耗尽/不可达诊断：区分"真 Key 配额耗尽"与"上游网络不可达"
		// （connection refused / DNS 失败 / 端口未监听），并附 key 状态。
		if provider != nil && s.looksLikeExhaustion(cw.status, respBody, recs) {
			s.enrichExhaustionDetails(details, provider, modelID, recs,
				ctx.Err() == context.DeadlineExceeded, latency, req.TimeoutSec)
			// P2-1（三轮黑盒精修）：凡 enrich 提取出非泛化真实 lastError
			// （无论最终归类 UPSTREAM_UNREACHABLE / UPSTREAM_ERROR /
			// UPSTREAM_TIMEOUT），统一回写内存 Trace 记录的 error 字段，
			// 保证 Trace 与 Invoke 错误详情完全一致（此前仅不可达分支
			// 同步，ZCode 超时 / OpenCodeGo 订阅终止仍显示泛化终态标记
			// "no available keys (all keys exhausted)"）。
			if le, _ := details["lastError"].(string); le != "" && !isGenericExhaustionText(le) {
				s.traces.MarkError(out.TraceID, le)
			}
			if cat, _ := details["lastErrorCategory"].(string); isUnreachableCategory(cat) {
				code = ErrCodeUpstreamUnreachable
				details["message"] = "upstream unreachable (" + cat + "), not a key quota exhaustion"
			}
		}
		// traceId：4xx/5xx 同样携带（Collect 必须先于状态判定执行，
		// 否则失败路径丢 traceId 且 waiters 泄漏）。
		return out, NewAPIError(code, fmt.Sprintf("upstream returned %d", cw.status)).WithDetails(details)
	}
	// 桥接层 200 外壳包错误体归一化（如 Qoder 外层 HTTP 200 + 内嵌
	// 403/code 信封）：无有效生成内容且检测到明确错误对象时，按
	// UPSTREAM_ERROR 归一，避免外部 harness 误判成功。
	//
	// 二轮盲测精修 P1-1：检测改为原始字节嗅探（兼容非 JSON Content-Type
	// 与非法 JSON 体）；命中且 retryAfterSeconds>0 或 isQueued 时标记
	// retryable，details 透出 retryAfterSec；同步把内存 Trace 记录的
	// status 修正为 "error"。
	if cw.status == http.StatusOK {
		if info := detectBridgeErrorEnvelope(respBody, cw.header); info.hit {
			details := map[string]any{
				"status":  cw.status,
				"body":    clipProbeText(string(respBody), 500),
				"traceId": out.TraceID,
				"reason":  "bridge returned HTTP 200 with an error envelope (no generated content)",
			}
			apiErr := NewAPIError(ErrCodeUpstreamError, "upstream bridge error envelope inside HTTP 200")
			if info.retryAfterSec > 0 {
				details["retryAfter"] = fmt.Sprintf("%ds", info.retryAfterSec)
				details["retryAfterSec"] = info.retryAfterSec
			}
			// 四轮黑盒微修：subCode=RESOURCE_LIMIT 同为可重试信号。
			if info.resourceLimited {
				details["subCode"] = "RESOURCE_LIMIT"
			}
			if info.retryAfterSec > 0 || info.isQueued || info.resourceLimited {
				apiErr = apiErr.WithRetryable(true)
			}
			s.traces.MarkError(out.TraceID, "bridge error envelope inside HTTP 200: "+clipProbeText(string(respBody), 200))
			return out, apiErr.WithDetails(details)
		}
	}
	if req.IncludeTrace {
		out.Traces = recs
	}
	return out, nil
}

// pickTraceRecord 从多条记录（combo fallback 多目标）中选取代表记录：
// 优先最后一跳成功者；全部失败时取最后一跳（最终失败点）。
func pickTraceRecord(recs []TraceRecord) TraceRecord {
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Status == "success" {
			return recs[i]
		}
	}
	return recs[len(recs)-1]
}

// ---------------------------------------------------------------------------
// 耗尽/不可达诊断（黑盒补强第 4 项）
// ---------------------------------------------------------------------------

// looksLikeExhaustion 报告失败响应是否形似"Key 耗尽"：proxy 在所有
// Key 尝试失败后统一回 502 "all keys exhausted"（含网络不可达），
// 或 429（配额/限速），或 trace 记录携带耗尽类错误。
func (s *Service) looksLikeExhaustion(status int, body []byte, recs []TraceRecord) bool {
	if status == http.StatusTooManyRequests || status == http.StatusBadGateway {
		low := strings.ToLower(string(body))
		if strings.Contains(low, "exhausted") || strings.Contains(low, "no available keys") ||
			strings.Contains(low, "connection refused") || strings.Contains(low, "dial tcp") ||
			strings.Contains(low, "no such host") || low == "" {
			return true
		}
	}
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Error != "" {
			return true
		}
	}
	return false
}

// isUnreachableCategory 报告错误类别是否属于"上游网络不可达"
// （连接拒绝/DNS 失败——端口未监听的典型形态），与真正的 Key
// 配额耗尽区分开。
func isUnreachableCategory(cat string) bool {
	switch cat {
	case "connection_refused", "dns_failure":
		return true
	}
	return false
}

// isGenericExhaustionText 报告错误文本是否为终态泛化标记（不含现场
// 失败原因）：proxy 在全部 Key 排除后补记的 "no available keys ..." /
// "all keys exhausted"。
func isGenericExhaustionText(errText string) bool {
	low := strings.ToLower(errText)
	return strings.Contains(low, "no available keys") || strings.Contains(low, "all keys exhausted")
}

// classifyErrorCategory 把错误文本归类为诊断类别。
func classifyErrorCategory(errText string) string {
	low := strings.ToLower(errText)
	switch {
	case strings.Contains(low, "no such host") || strings.Contains(low, "server misbehaving") ||
		strings.Contains(low, "dns"):
		return "dns_failure"
	case strings.Contains(low, "connection refused") || strings.Contains(low, "connectex") ||
		strings.Contains(low, "actively refused") || strings.Contains(low, "unreachable"):
		return "connection_refused"
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded") ||
		strings.Contains(low, "i/o timeout"):
		return "timeout"
	// P2-2（二轮盲测精修）：配额不足单列 quota_exceeded，必须先于
	// rate_limit 的泛化 "quota" 匹配。
	case strings.Contains(low, "insufficient_quota") || strings.Contains(low, "insufficient quota"):
		return "quota_exceeded"
	case strings.Contains(low, "429") || strings.Contains(low, "rate limit") ||
		strings.Contains(low, "quota") || strings.Contains(low, "exhausted"):
		return "rate_limit"
	case strings.Contains(low, "401") || strings.Contains(low, "403") ||
		strings.Contains(low, "unauthorized") || strings.Contains(low, "forbidden") ||
		strings.Contains(low, "invalid api key") || strings.Contains(low, "authentication") ||
		strings.Contains(low, "permission_error") || strings.Contains(low, "suspended"):
		return "auth_invalid"
	// P2-2：订阅终止类错误（"subscription ... has ended" 等）归
	// auth_invalid，不再落 unknown。
	case strings.Contains(low, "subscription") && strings.Contains(low, "ended"):
		return "auth_invalid"
	case strings.Contains(low, "500") || strings.Contains(low, "502") || strings.Contains(low, "503") ||
		strings.Contains(low, "504") || strings.Contains(low, "internal server error") ||
		strings.Contains(low, "bad gateway") || strings.Contains(low, "service unavailable"):
		return "upstream_5xx"
	default:
		return "unknown"
	}
}

// enrichExhaustionDetails 往错误 details 里填充可执行诊断：keyCount /
// activeKeyCount / cooldownCount / nextRetryAfterSec / lastErrorCategory /
// lastError。Key 状态来自 Registry 运行时状态（ModelLocks/ModelErrors），
// 错误文本优先取本请求 trace 记录（recordUsage 已做凭据脱敏），回退
// 各 Key 的 ModelErrors。
//
// 二轮盲测精修 P1-2/P2-2：冷却统计统一走 keyCooldownStats（与
// availability_overview 数值完全一致）；trace 与 Key 状态均无非泛化
// 错误时，以 HTTP 状态本身兜底（504/408 → timeout 类错误文案）。
func (s *Service) enrichExhaustionDetails(details map[string]any, p *config.Provider, modelID string, recs []TraceRecord, ctxTimedOut bool, latencyMs int64, timeoutSec int) {
	details["keyCount"] = len(p.Keys)
	active, cooldownCount, nextResetSec, lastError := s.keyCooldownStats(p, modelID)
	var lastErrorCategory string
	// 本请求 trace 记录的错误文本最贴近现场（已脱敏）。跳过终态泛化
	// 标记（recordNoKeyFailure 在全部 Key 排除后补记，不含现场原因），
	// 取最近一条真实错误。
	for i := len(recs) - 1; i >= 0; i-- {
		e := recs[i].Error
		if e == "" || isGenericExhaustionText(e) {
			continue
		}
		lastError = e
		break
	}
	// P2-2 兜底：trace 无非泛化错误且 Key 运行时状态无 ModelErrors 时，
	// HTTP 状态本身是最贴近现场的证据（超时归为 timeout 类）。
	if lastError == "" {
		if st := jsonInt(details["status"]); st == http.StatusGatewayTimeout || st == http.StatusRequestTimeout {
			lastError = fmt.Sprintf("upstream timeout (HTTP %d)", st)
		}
	}
	// P2-2（三轮黑盒精修）：超时特征兜底识别——超时错误未落入
	// ModelErrors 或 trace 记录时（桥接层内部超时、failover 策略
	// RotateToBack 不写错误态、harness 上下文到期后 proxy 以 502 收尾
	// 等形态），以请求自身特征稳定判定 timeout：
	//  1. harness 请求上下文到期（context.DeadlineExceeded）——确定性信号；
	//  2. 实际耗时达到请求超时期限（±1s，超时发生在桥接/代理内部）；
	//  3. 绝对耗时下限（≥20s 且 5xx，无显式错误捕获时的保守兜底）。
	if lastError == "" {
		st := jsonInt(details["status"])
		switch {
		case ctxTimedOut && timeoutSec > 0:
			lastError = fmt.Sprintf("upstream request deadline exceeded (client timeout %ds)", timeoutSec)
		case ctxTimedOut:
			lastError = "upstream request deadline exceeded"
		case timeoutSec > 0 && st >= 500 && latencyMs >= int64(timeoutSec)*1000-1000:
			lastError = fmt.Sprintf("upstream timeout (latency %dms reached the %ds request deadline; no explicit error captured)", latencyMs, timeoutSec)
		case st >= 500 && latencyMs >= 20000:
			lastError = fmt.Sprintf("upstream timeout (latency %dms; no explicit error captured)", latencyMs)
		}
	}
	details["activeKeyCount"] = active
	details["cooldownCount"] = cooldownCount
	if nextResetSec >= 0 {
		details["nextRetryAfterSec"] = nextResetSec
	}
	if lastError != "" {
		lastErrorCategory = classifyErrorCategory(lastError)
		details["lastError"] = clipProbeText(lastError, 300)
		details["lastErrorCategory"] = lastErrorCategory
	}
}

// ---------------------------------------------------------------------------
// 桥接层 200 外壳包错误体归一化（黑盒补强第 6 项）
// ---------------------------------------------------------------------------

// bridgeEnvelopeInfo 是桥接错误信封检测的命中结果。
type bridgeEnvelopeInfo struct {
	hit           bool
	retryAfterSec int64 // >0  when retryAfterSeconds/retryAfter 可解析
	isQueued      bool
	// resourceLimited：subCode=RESOURCE_LIMIT（Qoder 资源限制排队子码），
	// 与 retryAfterSec>0 / isQueued 共同构成 retryable 判定。
	resourceLimited bool
}

var (
	reEnvelopeCode   = regexp.MustCompile(`(?i)"code"\s*:\s*"?([0-9a-zA-Z_-]+)"?`)
	reEnvelopeStatus = regexp.MustCompile(`(?i)"status(?:_?code)?"\s*:\s*"?([0-9]{3})`)
	reEnvelopeRetry  = regexp.MustCompile(`(?i)retry[_-]?after[_-]?(?:seconds?|sec)["']?\s*[:=]\s*["']?([0-9]+)`)
	reEnvelopeQueued = regexp.MustCompile(`(?i)isqueued["']?\s*[:=]\s*["']?(true|false)`)
	// 四轮黑盒微修：宽松提取正则（作用于反斜杠剥离后的全文，兼容
	// 多层转义 \"key\":value、非引号键值 key=value 与 Go map 渲染
	// key:value 形态）。retryAfter 系后缀可选（裸 retryAfter:60 也中）。
	reLenientRetryAfter = regexp.MustCompile(`(?i)retry[_-]?after[_-]?(?:seconds?|sec)?["']?\s*[:=]\s*["']?\s*([0-9]+)`)
	reLenientWaitTime   = regexp.MustCompile(`(?i)wait[_-]?time["']?\s*[:=]\s*["']?\s*([0-9]+)`)
	reLenientQueued     = regexp.MustCompile(`(?i)isqueued["']?\s*[:=]\s*["']?\s*(true|false)`)
	reLenientSubCode    = regexp.MustCompile(`(?i)sub[_-]?code["']?\s*[:=]\s*["']?\s*([A-Za-z_]+)`)
	// 成功内容否决（宽松路径用）： unmistakable 的成功形态。
	reEnvelopeSuccessArr = regexp.MustCompile(`(?i)"(choices|candidates|data)"\s*:\s*\[\s*[^\]\s]`)
	reEnvelopeSuccessStr = regexp.MustCompile(`(?i)"(content|output|text)"\s*:\s*"[^"\s]`)
)

// detectBridgeErrorEnvelope 检测"外层 HTTP 200 但响应体是错误信封"的
// 桥接层异常（如 Qoder 国际版 403/code:10605 + 排队信息）。
//
// 二轮盲测精修 P1-1：直接对原始响应体字节判定——bytes.TrimSpace（含
// BOM 剥离）后以 { 开头即尝试 json.Unmarshal；解析失败（桥接层字符串
// 拼接产生的非法 JSON，如 message 内层引号未转义）走文本级宽松嗅探，
// 不再因 json.Valid 失败而整体绕过检测。
//
// 三轮黑盒精修 P1（根因修复）：Qoder 加密端点对非流式客户端原样透传
// SSE 信封流（data: 帧，永不以 { 开头），旧判定整体绕过——新增 SSE
// 帧扫描分支（detectSSEBridgeEnvelope）：Qoder 信封帧先查信封状态码
// 再递归探测内层 body；并以 Retry-After 响应头兜底 retryAfterSec。
// hdr 为响应头（可为 nil）。
//
// 判定（保守，两步）：
//  1. 必须含明确错误标记：非空 error 对象、非零 code（数字 ≠0 或非
//     OK/success 字符串）、或内嵌 status/statusCode/status_code >= 400。
//     无标记一律不报（正常响应即使带 data/usage 也不误伤）。
//  2. 有标记时，若响应体同时携带 unmistakable 的成功内容（choices/
//     content/candidates 非空数组、data 非空数组、output 非空）则仍不报
//     （成功语义优先）；Qoder 式 data 为对象包装（非数组）不构成成功
//     内容，照常归一。
//
// retryAfterSeconds/retryAfter/retry_after/isQueued 的提取覆盖三层：
// 顶层字段、message/msg/error.message 中嵌套的转义 JSON 字符串、以及
// 嵌套文本（含 Go map 渲染形态 isQueued:true）的正则兜底。
func detectBridgeErrorEnvelope(body []byte, hdr http.Header) bridgeEnvelopeInfo {
	trimmed := bytes.TrimSpace(body)
	trimmed = bytes.TrimPrefix(trimmed, []byte("\xef\xbb\xbf"))
	trimmed = bytes.TrimSpace(trimmed)
	if len(trimmed) == 0 {
		return bridgeEnvelopeInfo{}
	}
	var info bridgeEnvelopeInfo
	switch {
	case trimmed[0] == '{':
		// JSON 体：先结构化解析，失败（桥接层拼接的非法 JSON）走文本嗅探。
		var m map[string]any
		if err := json.Unmarshal(trimmed, &m); err == nil {
			info = detectEnvelopeFromMap(m)
		} else {
			info = sniffEnvelopeText(string(trimmed))
		}
	case bytes.Contains(trimmed, []byte("data:")):
		// SSE 体（三轮黑盒 P1 根因形态）：data: 帧序列，含 Qoder 信封帧。
		info = detectSSEBridgeEnvelope(trimmed)
	default:
		// 其他非 JSON 形态（纯文本错误页等）：文本级宽松嗅探。
		info = sniffEnvelopeText(string(trimmed))
	}
	if !info.hit {
		return info
	}
	// 四轮黑盒微修：多层嵌套信封的宽松全文提取——结构化提取只覆盖
	// 每层解析结果的顶层键与 message/msg/error.message 字符串，嵌套在
	// 其他对象（如内层 data:{...}）或任意转义深度里的 retry 提示会漏
	// （Qoder 真实形态 retryable=false 的根因）。命中后对原始体全文
	// （反斜杠剥离）做正则补漏，只填不覆盖。
	applyLenientRetryHints(&info, string(trimmed))
	// Retry-After 响应头兜底：体无 retry 提示时，头是最直接的排队/限速证据。
	if info.retryAfterSec == 0 {
		info.retryAfterSec = parseRetryAfterHeader(hdr)
	}
	return info
}

// applyLenientRetryHints 对原始错误信封体文本做宽松提取（四轮黑盒微
// 修）：剥离全部反斜杠（多层转义 \"key\":value 归一为 key:value），再
// 以正则提取任意嵌套层级的 retry 提示键——兼容转义引号、非引号键值
// （retryAfterSeconds=60 / waitTime=60 / isQueued=true）与 Go map 渲染
// （key:value）三种形态。优先级：retryAfterSeconds/retryAfter(Sec)/
// retry_after > waitTime 兜底；只填不覆盖已提取到的正值。
func applyLenientRetryHints(info *bridgeEnvelopeInfo, text string) {
	// 只扫描前 64 KiB（最终审核 P2-1）：retry 提示恒在信封体头部，
	// 超大响应体（多 MiB 媒体 base64 等）全文正则扫描纯耗 CPU。
	const lenientScanLimit = 64 << 10
	if len(text) > lenientScanLimit {
		text = text[:lenientScanLimit]
	}
	flat := strings.ReplaceAll(text, "\\", "")
	if info.retryAfterSec == 0 {
		if mm := reLenientRetryAfter.FindStringSubmatch(flat); mm != nil {
			if n, err := strconv.ParseInt(mm[1], 10, 64); err == nil && n > 0 {
				info.retryAfterSec = n
			}
		}
	}
	if info.retryAfterSec == 0 {
		if mm := reLenientWaitTime.FindStringSubmatch(flat); mm != nil {
			if n, err := strconv.ParseInt(mm[1], 10, 64); err == nil && n > 0 {
				info.retryAfterSec = n
			}
		}
	}
	if !info.isQueued {
		if mm := reLenientQueued.FindStringSubmatch(flat); mm != nil && mm[1] == "true" {
			info.isQueued = true
		}
	}
	if !info.resourceLimited {
		if mm := reLenientSubCode.FindStringSubmatch(flat); mm != nil &&
			strings.EqualFold(mm[1], "RESOURCE_LIMIT") {
			info.resourceLimited = true
		}
	}
}

// detectSSEBridgeEnvelope 扫描 SSE 体的 data: 帧：全局成功内容否决优先
// （任何帧携带 unmistakable 成功内容则不报，成功语义优先），随后逐帧
// 判定（错误帧恒在首帧，首个命中即返回），[DONE]/空帧跳过。
func detectSSEBridgeEnvelope(body []byte) bridgeEnvelopeInfo {
	s := string(body)
	if reEnvelopeSuccessArr.MatchString(s) || reEnvelopeSuccessStr.MatchString(s) {
		return bridgeEnvelopeInfo{}
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[len("data:"):])
		if payload == "" || payload == "[DONE]" {
			continue
		}
		if info := detectPayloadEnvelope(payload, 0); info.hit {
			return info
		}
	}
	return bridgeEnvelopeInfo{}
}

// detectPayloadEnvelope 判定单个 SSE data 帧载荷：Qoder 信封帧
// （{"headers":...,"body":"<内层>","statusCodeValue":N}）先查信封状态码
// 再递归探测内层 body（字符串或对象）；非信封帧走常规 JSON/文本判定。
// depth 为递归深度（最终审核 P2-1：上限 maxEnvelopeDepth，防深层
// 嵌套/恶意构造信封的无界递归）；达到上限后不再下钻内层 body，
// 仅对外层 map 与内层原文做宽松嗅探。
const maxEnvelopeDepth = 8

func detectPayloadEnvelope(payload string, depth int) bridgeEnvelopeInfo {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed[0] != '{' {
		return sniffEnvelopeText(trimmed)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return sniffEnvelopeText(trimmed)
	}
	// Qoder 信封帧：body 字段是内层帧（字符串或对象）。
	if bodyRaw, ok := m["body"]; ok {
		info := bridgeEnvelopeInfo{}
		if f, isNum := m["statusCodeValue"].(float64); isNum && f >= 400 {
			info.hit = true
		}
		inner := ""
		switch v := bodyRaw.(type) {
		case string:
			inner = v
		default:
			if raw, err := json.Marshal(bodyRaw); err == nil {
				inner = string(raw)
			}
		}
		if inner != "" {
			if depth < maxEnvelopeDepth {
				innerInfo := detectPayloadEnvelope(inner, depth+1)
				if innerInfo.hit {
					info.hit = true
				}
				mergeInnerRetryHints(&info, innerInfo)
			} else {
				// 深度已达上限：不再下钻，对内层原文做宽松嗅探兜底。
				if lenient := sniffEnvelopeText(inner); lenient.hit {
					info.hit = true
					mergeInnerRetryHints(&info, lenient)
				}
			}
		}
		if info.hit {
			return info
		}
	}
	return detectEnvelopeFromMap(m)
}

// parseRetryAfterHeader 解析 Retry-After 响应头（秒数形态或 HTTP-date
// 形态），不可解析返回 0。
func parseRetryAfterHeader(hdr http.Header) int64 {
	if hdr == nil {
		return 0
	}
	v := strings.TrimSpace(hdr.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		return n
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := int64(time.Until(t).Seconds()); d > 0 {
			return d
		}
	}
	return 0
}

// detectEnvelopeFromMap 对已解析的 JSON 对象做两步判定 + retry 提取。
func detectEnvelopeFromMap(m map[string]any) bridgeEnvelopeInfo {
	// 步骤 1：明确错误标记。
	errFound := false
	if e, present := m["error"]; present && e != nil {
		errFound = true
	}
	if c, present := m["code"]; present {
		switch v := c.(type) {
		case float64:
			if v != 0 {
				errFound = true
			}
		case string:
			if v != "" && v != "0" && !strings.EqualFold(v, "ok") && !strings.EqualFold(v, "success") {
				errFound = true
			}
		}
	}
	for _, k := range []string{"status", "statusCode", "status_code", "statusCodeValue"} {
		if f, isNum := m[k].(float64); isNum && f >= 400 {
			errFound = true
		}
	}
	if !errFound {
		return bridgeEnvelopeInfo{}
	}
	// 步骤 2：携带成功内容（非空数组形态）则不报。
	for _, k := range []string{"choices", "content", "candidates", "data", "output"} {
		if arr, isArr := m[k].([]any); isArr && len(arr) > 0 {
			return bridgeEnvelopeInfo{}
		}
	}
	info := bridgeEnvelopeInfo{hit: true}
	// 顶层 retry 字段。
	info.retryAfterSec, info.isQueued = extractRetryHints(m)
	// message/msg/error.message 嵌套文本（转义 JSON 或 Go map 渲染）。
	for _, k := range []string{"message", "msg"} {
		if s, ok := m[k].(string); ok && s != "" {
			sec, queued := parseRetryFromText(s)
			mergeRetryHints(&info, sec, queued)
		}
	}
	if em, ok := m["error"].(map[string]any); ok {
		if s, ok := em["message"].(string); ok && s != "" {
			sec, queued := parseRetryFromText(s)
			mergeRetryHints(&info, sec, queued)
		}
	}
	return info
}

// sniffEnvelopeText 宽松路径：非法 JSON 文本的错误标记嗅探（保守——
// 成功内容否决优先，错误标记必须明确）。
func sniffEnvelopeText(s string) bridgeEnvelopeInfo {
	if reEnvelopeSuccessArr.MatchString(s) || reEnvelopeSuccessStr.MatchString(s) {
		return bridgeEnvelopeInfo{}
	}
	hit := false
	// error 标记（排除 "error":null）。
	if idx := strings.Index(s, `"error"`); idx >= 0 {
		rest := strings.TrimLeft(s[idx+len(`"error"`):], " \t\r\n")
		if strings.HasPrefix(rest, ":") {
			rest = strings.TrimLeft(rest[1:], " \t\r\n")
			if !strings.HasPrefix(rest, "null") {
				hit = true
			}
		}
	}
	// code 标记：非 0/ok/success。
	if mm := reEnvelopeCode.FindStringSubmatch(s); mm != nil {
		v := mm[1]
		if v != "" && v != "0" && !strings.EqualFold(v, "ok") && !strings.EqualFold(v, "success") {
			hit = true
		}
	}
	// status >= 400。
	if mm := reEnvelopeStatus.FindStringSubmatch(s); mm != nil {
		if n, err := strconv.Atoi(mm[1]); err == nil && n >= 400 {
			hit = true
		}
	}
	if !hit {
		return bridgeEnvelopeInfo{}
	}
	sec, queued := parseRetryFromText(s)
	return bridgeEnvelopeInfo{hit: true, retryAfterSec: sec, isQueued: queued}
}

// extractRetryHints 从 JSON 对象提取 retryAfter 系字段与 isQueued。
func extractRetryHints(m map[string]any) (sec int64, queued bool) {
	for _, k := range []string{"retryAfterSeconds", "retryAfter", "retry_after", "retryAfterSec", "retry_after_sec"} {
		switch v := m[k].(type) {
		case float64:
			if v > 0 && sec == 0 {
				sec = int64(v)
			}
		case string:
			if v != "" && sec == 0 {
				if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
					sec = n
				}
			}
		}
	}
	if b, ok := m["isQueued"].(bool); ok && b {
		queued = true
	}
	return
}

// parseRetryFromText 从嵌套文本提取 retry 提示：先按转义 JSON 解析
// （message 字段常为序列化的内层错误对象），失败再走正则（兼容 Go map
// 渲染形态 isQueued:true / retryAfterSeconds:60）。
func parseRetryFromText(s string) (sec int64, queued bool) {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "{") {
		var inner map[string]any
		if err := json.Unmarshal([]byte(trimmed), &inner); err == nil {
			sec, queued = extractRetryHints(inner)
			if sec > 0 || queued {
				return
			}
		}
	}
	if mm := reEnvelopeRetry.FindStringSubmatch(s); mm != nil {
		if n, err := strconv.ParseInt(mm[1], 10, 64); err == nil && n > 0 && sec == 0 {
			sec = n
		}
	}
	if mm := reEnvelopeQueued.FindStringSubmatch(s); mm != nil {
		if mm[1] == "true" {
			queued = true
		}
	}
	return
}

// mergeRetryHints 把次级来源的 retry 提示合并进命中结果（不覆盖已有值）。
func mergeRetryHints(info *bridgeEnvelopeInfo, sec int64, queued bool) {
	if info.retryAfterSec == 0 && sec > 0 {
		info.retryAfterSec = sec
	}
	if queued {
		info.isQueued = true
	}
}

// mergeInnerRetryHints 把内层探测结果合并进外层 info（最终审核 P2-1：
// 连同 resourceLimited 一并合并，嵌套信封的 subCode=RESOURCE_LIMIT
// 信号不再丢失）。
func mergeInnerRetryHints(info *bridgeEnvelopeInfo, inner bridgeEnvelopeInfo) {
	if info.retryAfterSec == 0 && inner.retryAfterSec > 0 {
		info.retryAfterSec = inner.retryAfterSec
	}
	if inner.isQueued {
		info.isQueued = true
	}
	if inner.resourceLimited {
		info.resourceLimited = true
	}
}

// buildInvokeBody 按 kind 构造上游请求：返回 (path, body, contentType, dispatch)。
// dispatch ∈ {"", "chat", "images", "edits", "embeddings"}（"" = 构造失败）。
// proto 为目标模型的请求协议（生成控制参数按协议注入正确位置；
// 仅 text/multimodal 消费，其余 kind 忽略）。
func buildInvokeBody(req *InvokeRequest, callName, kind, proto string) (string, []byte, string, string) {
	switch kind {
	case KindText, KindMultimodal:
		body := map[string]any{"model": callName, "messages": buildInvokeMessages(req)}
		// 生成控制参数按目标协议注入（openai-compat 缺省形状）。
		injectGenParams(body, req, proto)
		raw, _ := json.Marshal(body)
		return "/v1/chat/completions", raw, "application/json", "chat"
	case KindImageGenerate:
		prompt := req.Prompt
		if prompt == "" {
			prompt = req.System
		}
		body := map[string]any{"model": callName, "prompt": prompt, "n": maxInt(req.N, 1)}
		if req.Size != "" {
			body["size"] = req.Size
		}
		raw, _ := json.Marshal(body)
		return "/v1/images/generations", raw, "application/json", "images"
	case KindImageEdit:
		raw, contentType, err := buildMultipartEditBody(req, callName)
		if err != nil {
			return "", nil, "", ""
		}
		return "/v1/images/edits", raw, contentType, "edits"
	case KindEmbedding:
		input := req.Input
		if input == nil {
			input = req.Prompt
		}
		if input == nil {
			return "", nil, "", ""
		}
		body := map[string]any{"model": callName, "input": input}
		raw, _ := json.Marshal(body)
		return "/v1/embeddings", raw, "application/json", "embeddings"
	}
	return "", nil, "", ""
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// buildMultipartEditBody 构造 /v1/images/edits 的 multipart/form-data 体：
// model/prompt/n/size 字段 + image 文件部件（可选 mask）。
func buildMultipartEditBody(req *InvokeRequest, callName string) ([]byte, string, error) {
	imgField := req.Image
	if imgField == "" && len(req.Images) > 0 {
		imgField = req.Images[0]
	}
	if imgField == "" {
		return nil, "", fmt.Errorf("image-edit requires image (data URL or base64)")
	}
	imgBytes, imgMime, err := decodeDataURLWithMime(imgField)
	if err != nil {
		return nil, "", err
	}
	// part 的 Content-Type 与文件扩展名按真实 data URL MIME 设置
	// （非法/缺省回落 image/png）。
	imgCT := imgMime
	if !strings.HasPrefix(strings.ToLower(imgCT), "image/") {
		imgCT = "image/png"
	}
	imgExt := mimeExt(imgCT)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model", callName)
	if req.Prompt != "" {
		_ = mw.WriteField("prompt", req.Prompt)
	}
	if req.N > 0 {
		_ = mw.WriteField("n", strconv.Itoa(req.N))
	}
	if req.Size != "" {
		_ = mw.WriteField("size", req.Size)
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image"; filename="image.%s"`, imgExt))
	h.Set("Content-Type", imgCT)
	part, err := mw.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(imgBytes); err != nil {
		return nil, "", err
	}
	if req.Mask != "" {
		maskBytes, maskMime, err := decodeDataURLWithMime(req.Mask)
		if err != nil {
			return nil, "", err
		}
		maskCT := maskMime
		if !strings.HasPrefix(strings.ToLower(maskCT), "image/") {
			maskCT = "image/png"
		}
		mh := textproto.MIMEHeader{}
		mh.Set("Content-Disposition", fmt.Sprintf(`form-data; name="mask"; filename="mask.%s"`, mimeExt(maskCT)))
		mh.Set("Content-Type", maskCT)
		mpart, err := mw.CreatePart(mh)
		if err != nil {
			return nil, "", err
		}
		_, _ = mpart.Write(maskBytes)
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

// decodeDataURLWithMime 解析 data URL 或裸 base64 为字节，并返回 data URL
// 声明的 MIME（裸 base64 或无 MIME 声明时为空串）。
func decodeDataURLWithMime(v string) ([]byte, string, error) {
	mime := ""
	if strings.HasPrefix(v, "data:") {
		idx := strings.Index(v, ";base64,")
		if idx < 0 {
			return nil, "", fmt.Errorf("only base64 data URLs are supported")
		}
		// "data:" 之后到 ";base64," 之前是媒体类型段（可能带参数）。
		header := v[len("data:"):idx]
		if semi := strings.Index(header, ";"); semi >= 0 {
			header = header[:semi]
		}
		mime = strings.TrimSpace(header)
		v = v[idx+len(";base64,"):]
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
	return b, mime, err
}

// mimeExt 返回 MIME 对应的文件扩展名（multipart part filename 用；未知回落 png）。
func mimeExt(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	case "image/bmp":
		return "bmp"
	case "image/tiff":
		return "tiff"
	default:
		return "png"
	}
}

// extractChatText 从 chat completions 响应提取助手文本（展示便利）。
func extractChatText(body json.RawMessage) string {
	if len(body) == 0 {
		return ""
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content any `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &parsed) != nil || len(parsed.Choices) == 0 {
		return ""
	}
	return contentToString(parsed.Choices[0].Message.Content)
}

func contentToString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var sb strings.Builder
		for _, part := range t {
			if pm, ok := part.(map[string]any); ok {
				if s, ok := pm["text"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
		return sb.String()
	}
	return ""
}

// invokeDispatch 按 dispatch 调用 proxy.Handler 的对应入口。
func invokeDispatch(p ProxySurface, dispatch string, w http.ResponseWriter, r *http.Request) {
	switch dispatch {
	case "chat":
		p.ChatCompletions(w, r)
	case "images":
		p.ImagesGenerations(w, r)
	case "edits":
		p.ImagesEdits(w, r)
	case "embeddings":
		p.Embeddings(w, r)
	}
}

// captureWriter 是进程内调用的响应捕获器（非流式）。
type captureWriter struct {
	status      int
	header      http.Header
	body        bytes.Buffer
	wroteHeader bool
}

func newCaptureWriter() *captureWriter {
	return &captureWriter{status: http.StatusOK, header: http.Header{}}
}

func (c *captureWriter) Header() http.Header { return c.header }

func (c *captureWriter) Write(p []byte) (int, error) {
	if !c.wroteHeader {
		c.wroteHeader = true
	}
	return c.body.Write(p)
}

func (c *captureWriter) WriteHeader(code int) {
	if !c.wroteHeader {
		c.status = code
		c.wroteHeader = true
	}
}

func (c *captureWriter) Flush() {}

// streamWriter 是 SSE 实时流桥：proxy 写出的字节原样转发给客户端并
// 逐块 Flush（tinylab_trace 尾事件由 InvokeStreamHTTP 在流结束后追加）。
type streamWriter struct {
	w           http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *streamWriter) Header() http.Header { return s.w.Header() }

func (s *streamWriter) Write(p []byte) (int, error) {
	if !s.wroteHeader {
		s.wroteHeader = true
		s.status = http.StatusOK
		s.w.WriteHeader(http.StatusOK)
	}
	n, err := s.w.Write(p)
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
	return n, err
}

func (s *streamWriter) WriteHeader(code int) {
	if s.wroteHeader {
		return
	}
	s.wroteHeader = true
	s.status = code
	s.w.WriteHeader(code)
}

// Flush 使 streamWriter 满足 http.Flusher（proxy 流式路径硬性要求；
// 每块写出后刷新，保证 SSE 实时性）。
func (s *streamWriter) Flush() {
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 暴露底层 ResponseWriter：http.ResponseController 经此作用于
// 真实连接（proxy 流式路径据此豁免 WriteDeadline）。
func (s *streamWriter) Unwrap() http.ResponseWriter { return s.w }

// InvokeStreamHTTP 执行流式调用（REST SSE）：SSE 头 + WriteDeadline 豁免
// + context 超时（默认 StreamTimeoutSec，上限 300s）+ tinylab_trace 尾事件。
func (s *Service) InvokeStreamHTTP(w http.ResponseWriter, r *http.Request, req *InvokeRequest) *APIError {
	provider, callName, modelDef, apiErr := s.resolveInvokeTarget(req)
	if apiErr != nil {
		return apiErr
	}
	kind, apiErr := inferInvokeKind(req, modelDef)
	if apiErr != nil {
		return apiErr
	}
	if kind != KindText && kind != KindMultimodal {
		return NewAPIError(ErrCodeValidation, "stream is only supported for text/multimodal kinds (got "+kind+")")
	}
	if provider != nil {
		if err := s.checkFreeHubReady(*provider); err != nil {
			return err
		}
	}
	slotOK, release := s.acquireSlot()
	if !slotOK {
		return NewAPIError(ErrCodeRateLimited, "probe/concurrency limit reached, retry later")
	}
	defer release()

	// SSE 响应头 + WriteTimeout 豁免（改由 context 超时控制）。
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	// 先归一再值拷贝（最终审核 P1-2）：normalizeInvokeRequest 会把
	// max_tokens/top_p snake 别名合并进 MaxTokens/TopP 并清空别名字段；
	// 若先拷贝后归一只作用于 req，streamReq 副本仍带未合并的别名，
	// 流式上游 body 将丢失这些参数。
	normalizeInvokeRequest(req)
	streamReq := *req
	streamReq.Stream = true
	streamModelID := req.ModelID
	if modelDef.ID != "" {
		streamModelID = modelDef.ID
	}
	path, body, contentType, dispatch := buildInvokeBody(&streamReq, callName, kind, s.targetProtocolFor(provider, streamModelID))
	if dispatch != "chat" {
		return NewAPIError(ErrCodeInternal, "stream dispatch mismatch")
	}
	// 流式标记写入 body。
	var parsed map[string]any
	if json.Unmarshal(body, &parsed) == nil {
		parsed["stream"] = true
		body, _ = json.Marshal(parsed)
	}

	callID := s.newCallID()
	ch := s.traces.Expect(callID, 8)
	// 早退兜底：NewRequest 失败等路径未走到 Collect 时注销等待器。
	defer s.traces.Cancel(callID)

	timeout := time.Duration(s.rt.Load().StreamTimeoutSec) * time.Second
	if req.TimeoutSec > 0 {
		if req.TimeoutSec > 300 {
			req.TimeoutSec = 300
		}
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://tinylab.harness"+path, bytes.NewReader(body))
	if err != nil {
		return NewAPIError(ErrCodeInternal, err.Error())
	}
	httpReq.Header.Set("Content-Type", contentType)
	httpReq.Header.Set(proxy.TraceCallHeader, callID)
	httpReq.Header.Set("X-TinyLab-Source", "harness")
	if req.KeyID != "" {
		httpReq = httpReq.WithContext(proxy.WithPinnedKey(httpReq.Context(), req.KeyID))
	}

	sw := &streamWriter{w: w}
	invokeDispatch(s.deps.Proxy, dispatch, sw, httpReq)

	// 尾事件：tinylab_trace（traceId + 摘要；includeTrace 时附完整记录）。
	recs := s.traces.Collect(callID, ch, 2*time.Second)
	tail := map[string]any{
		"model":  callName,
		"kind":   kind,
		"status": sw.status,
	}
	if len(recs) > 0 {
		tail["traceId"] = pickTraceRecord(recs).ID
		if req.IncludeTrace {
			tail["traces"] = recs
		}
	} else {
		tail["traceId"] = ""
	}
	writeSSEEvent(w, "tinylab_trace", tail)
	return nil
}

// writeSSEEvent 写一条具名 SSE 事件并刷新。
func writeSSEEvent(w http.ResponseWriter, name string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	if f, ok := w.(http.Flusher); ok {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
		f.Flush()
		return
	}
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, raw)
}

// ---------------------------------------------------------------------------
// 极小 PNG 探针生成（标准库 encoder，保证字节合法）
// ---------------------------------------------------------------------------

func newSolidNRGBA(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	// 填充不透明红色。
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = 224
		img.Pix[i+1] = 32
		img.Pix[i+2] = 32
		img.Pix[i+3] = 255
	}
	return img
}

// ---------------------------------------------------------------------------
// F. Trace 辅助（主体实现在 observability.go）
// ---------------------------------------------------------------------------

// providerLookups 构造 Provider 名称/前缀 → 真实 ID 的索引（Trace 字段
// 补齐用，一次构建多处查询）。
func (s *Service) providerLookups() (byName, byPrefix map[string]string) {
	byName = make(map[string]string)
	byPrefix = make(map[string]string)
	for _, p := range s.deps.Reg.Config().Providers {
		if p.Name != "" {
			byName[p.Name] = p.ID
		}
		if p.Prefix != "" {
			byPrefix[p.Prefix] = p.ID
		}
	}
	return byName, byPrefix
}

// resolveProviderID 按 Provider 名称/前缀回查真实 ID（记录字段为空时）。
func resolveProviderID(name string, byName, byPrefix map[string]string) string {
	if name == "" {
		return ""
	}
	if id, ok := byName[name]; ok {
		return id
	}
	if id, ok := byPrefix[name]; ok {
		return id
	}
	// 名称已不存在（Provider 被删）：按前缀形态再试一次（"prefix/model"
	// 的 prefix 部分）。
	if i := strings.Index(name, "/"); i > 0 {
		if id, ok := byPrefix[name[:i]]; ok {
			return id
		}
	}
	return ""
}

// enrichTraceListItem 补齐单条列表项的 providerId 与 token 统计。
func (s *Service) enrichTraceListItem(item *TraceListItem, byName, byPrefix map[string]string) {
	if item.ProviderID == "" {
		item.ProviderID = resolveProviderID(item.Provider, byName, byPrefix)
	}
}

// extractUsageTokens 从响应体提取 token 统计（兼容多协议 usage 形状）：
//   - OpenAI：usage.prompt_tokens / usage.completion_tokens
//   - Anthropic：usage.input_tokens / usage.output_tokens
//   - Google：usageMetadata.promptTokenCount / usageMetadata.candidatesTokenCount
//
// 同时检查一层常见嵌套（response/result/body）。提取失败返回 ok=false。
func extractUsageTokens(payload []byte) (inTok, outTok int, ok bool) {
	if len(payload) == 0 || !json.Valid(payload) {
		return 0, 0, false
	}
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return 0, 0, false
	}
	candidates := []map[string]any{m}
	for _, k := range []string{"response", "result", "body"} {
		if sub, isMap := m[k].(map[string]any); isMap {
			candidates = append(candidates, sub)
		}
	}
	for _, c := range candidates {
		if u, isMap := c["usage"].(map[string]any); isMap {
			prompt := jsonInt(u["prompt_tokens"])
			completion := jsonInt(u["completion_tokens"])
			input := jsonInt(u["input_tokens"])
			output := jsonInt(u["output_tokens"])
			if prompt > 0 || completion > 0 || input > 0 || output > 0 {
				in, out := prompt, completion
				if in == 0 {
					in = input
				}
				if out == 0 {
					out = output
				}
				return in, out, true
			}
		}
		if um, isMap := c["usageMetadata"].(map[string]any); isMap {
			prompt := jsonInt(um["promptTokenCount"])
			cand := jsonInt(um["candidatesTokenCount"])
			if prompt > 0 || cand > 0 {
				return prompt, cand, true
			}
		}
	}
	return 0, 0, false
}

// jsonInt 把 JSON 数字值安全转为 int（非数字/缺失返回 0）。
func jsonInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// enrichTraceRecord 补齐单条记录的 providerId 与 token 统计（就地修改
// 副本；内存缓存不被改写，磁盘/历史记录同样受益）。
func (s *Service) enrichTraceRecord(rec *TraceRecord, byName, byPrefix map[string]string) {
	if rec.ProviderID == "" {
		rec.ProviderID = resolveProviderID(rec.Provider, byName, byPrefix)
	}
	if rec.InputTokens == 0 && rec.OutputTokens == 0 && len(rec.RespPayload) > 0 {
		if inTok, outTok, ok := extractUsageTokens(rec.RespPayload); ok {
			rec.InputTokens, rec.OutputTokens = inTok, outTok
		}
	}
}

// ---------------------------------------------------------------------------
// CallTool：MCP tools/call 与 REST 共用的分发器
// ---------------------------------------------------------------------------

// CallTool 按工具名分发到对应实现（MCP tools/call 入口）。REST 端点
// 直接调用各 Go 方法（获得更精确的 HTTP 语义）。
func (s *Service) CallTool(name string, arguments map[string]any) (any, *APIError) {
	return s.CallToolContext(context.Background(), name, arguments)
}

// CallToolContext is CallTool with request cancellation propagated to
// lifecycle tools. The engine methods apply their own bounded control budget.
func (s *Service) CallToolContext(ctx context.Context, name string, arguments map[string]any) (any, *APIError) {
	// 参数经 JSON round-trip 转为目标类型（宽松、健壮）。
	rebind := func(target any) *APIError {
		raw, err := json.Marshal(arguments)
		if err != nil {
			return NewAPIError(ErrCodeValidation, "invalid arguments")
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return NewAPIError(ErrCodeValidation, "invalid arguments: "+err.Error())
		}
		return nil
	}
	strArg := func(key string) string {
		if v, ok := arguments[key].(string); ok {
			return v
		}
		return ""
	}
	switch name {
	case "availability_overview":
		return s.AvailabilityOverview()
	case "freehub_list":
		return s.FreeHubList()
	case "freehub_balance":
		var req FreeHubBalanceRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.FreeHubBalance(req)
	case "freehub_claim":
		var req FreeHubClaimRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.FreeHubClaim(req)
	case "freehub_claim_all":
		var req FreeHubClaimAllRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.FreeHubClaimAll(req)
	case "provider_list":
		return s.ProviderList()
	case "provider_get":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		return s.ProviderGet(id)
	case "provider_create":
		var in config.Provider
		if err := rebind(&in); err != nil {
			return nil, err
		}
		return s.ProviderCreateApproved(ctx, in, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "provider_update":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		var patch ProviderPatch
		if err := rebind(&patch); err != nil {
			return nil, err
		}
		return s.ProviderUpdateApproved(ctx, id, patch, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "provider_delete":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		return s.ProviderDeleteApproved(ctx, id, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "provider_reorder":
		var req ProviderReorderRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ProviderReorder(req.ID, req.Index)
	case "provider_validate":
		var req ProviderValidateRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ProviderValidateApproved(ctx, req, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "provider_bind_local_engine":
		var req ProviderBindLocalEngineRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ProviderBindLocalEngineApproved(ctx, req.ID, req.EngineID, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "key_list":
		pid := strArg("providerId")
		if pid == "" {
			return nil, NewAPIError(ErrCodeValidation, "providerId is required")
		}
		return s.KeyList(pid)
	case "key_add":
		pid := strArg("providerId")
		if pid == "" {
			return nil, NewAPIError(ErrCodeValidation, "providerId is required")
		}
		var req KeyAddRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.KeyAdd(pid, req)
	case "key_update":
		pid, kid := strArg("providerId"), strArg("keyId")
		if pid == "" || kid == "" {
			return nil, NewAPIError(ErrCodeValidation, "providerId and keyId are required")
		}
		var req KeyUpdateRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.KeyUpdate(pid, kid, req)
	case "key_delete":
		pid := strArg("providerId")
		if pid == "" {
			return nil, NewAPIError(ErrCodeValidation, "providerId is required")
		}
		ids := []string{}
		if v := strArg("keyId"); v != "" {
			ids = append(ids, v)
		}
		if arr, ok := arguments["keyIds"].([]any); ok {
			for _, x := range arr {
				if sv, ok := x.(string); ok {
					ids = append(ids, sv)
				}
			}
		}
		return s.KeyDeleteApproved(ctx, pid, ids, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "key_state":
		return s.KeyState(strArg("providerId"), strArg("keyId"))
	case "key_activate":
		return s.KeyActivate(strArg("providerId"), strArg("keyId"))
	case "model_list":
		var f ModelListFilter
		if err := rebind(&f); err != nil {
			return nil, err
		}
		return s.ModelList(f)
	case "model_upsert":
		pid, mid := strArg("providerId"), strArg("modelId")
		if pid == "" || mid == "" {
			return nil, NewAPIError(ErrCodeValidation, "providerId and modelId are required")
		}
		var req ModelUpsertRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ModelUpsert(pid, mid, req)
	case "model_delete":
		pid, mid := strArg("providerId"), strArg("modelId")
		if pid == "" || mid == "" {
			return nil, NewAPIError(ErrCodeValidation, "providerId and modelId are required")
		}
		return s.ModelDeleteApproved(ctx, pid, mid, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "model_probe":
		var req ProbeRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ModelProbe(req)
	case "model_invoke":
		var req InvokeRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		// MCP 通道不支持 SSE：强制非流式，返回完整结果。
		req.Stream = false
		return s.Invoke(&req)
	case "monitor_snapshot":
		var req MonitorSnapshotRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.MonitorSnapshot(req)
	case "monitor_clear_usage":
		raw, apiErr := marshalMCPArgsStrict(arguments)
		if apiErr != nil {
			return nil, apiErr
		}
		return s.MonitorClearUsageApproved(ctx, raw, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "monitor_reset_quota":
		raw, apiErr := marshalMCPArgsStrict(arguments)
		if apiErr != nil {
			return nil, apiErr
		}
		return s.MonitorResetQuotaApproved(ctx, raw, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "trace_dates":
		return s.TraceDates()
	case "trace_diagnose":
		var req TraceDiagnoseRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.TraceDiagnose(req)
	case "trace_session":
		var req TraceSessionRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.TraceSession(req)
	case "trace_list":
		var f TraceListFilter
		if err := rebind(&f); err != nil {
			return nil, err
		}
		return s.TraceList(f)
	case "trace_get":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		var opts TraceGetOptions
		if err := rebind(&opts); err != nil {
			return nil, err
		}
		return s.TraceGetWithOptions(id, opts)
	case "trace_clear":
		raw, apiErr := marshalMCPArgsStrict(arguments)
		if apiErr != nil {
			return nil, apiErr
		}
		return s.TraceClearApproved(ctx, raw, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "console_logs_list":
		raw, apiErr := marshalMCPArgsStrict(arguments)
		if apiErr != nil {
			return nil, apiErr
		}
		var req ConsoleLogsListRequest
		if apiErr := decodeStrictJSONBytes(raw, &req); apiErr != nil {
			return nil, apiErr
		}
		return s.ConsoleLogsList(req)
	case "console_logs_clear":
		raw, apiErr := marshalMCPArgsStrict(arguments)
		if apiErr != nil {
			return nil, apiErr
		}
		return s.ConsoleLogsClearApproved(ctx, raw, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "combo_list":
		return s.ComboList()
	case "combo_get":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		return s.ComboGet(id)
	case "combo_create":
		var req ComboCreateRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ComboCreate(req)
	case "combo_update":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		var patch ComboPatch
		if err := rebind(&patch); err != nil {
			return nil, err
		}
		return s.ComboUpdate(id, patch)
	case "combo_delete":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		return s.ComboDeleteApproved(ctx, id, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "combo_reorder":
		var req ReorderRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ComboReorder(req.IDs)
	case "combo_cleanup":
		return s.ComboCleanupApproved(ctx, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "combo_speed_test":
		return s.ComboSpeedTest(ctx, strArg("id"))
	case "combo_speed_results":
		return s.ComboSpeedResults(strArg("id"))
	case "quickslot_list":
		return s.QuickSlotList()
	case "quickslot_get":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		return s.QuickSlotGet(id)
	case "quickslot_create":
		var req QuickSlotCreateRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.QuickSlotCreate(req)
	case "quickslot_update":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		var patch QuickSlotPatch
		if err := rebind(&patch); err != nil {
			return nil, err
		}
		return s.QuickSlotUpdate(id, patch)
	case "quickslot_delete":
		id := strArg("id")
		if id == "" {
			return nil, NewAPIError(ErrCodeValidation, "id is required")
		}
		return s.QuickSlotDeleteApproved(ctx, id, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "quickslot_reorder":
		var req ReorderRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.QuickSlotReorder(req.IDs)
	case "quickslot_select":
		var req QuickSlotSelectRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		if req.SelectedIndex == nil {
			return nil, NewAPIError(ErrCodeValidation, "selectedIndex is required")
		}
		return s.QuickSlotSelect(req.ID, *req.SelectedIndex)
	case "quickslot_cleanup":
		return s.QuickSlotCleanupApproved(ctx, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "quickslot_preset_list":
		return s.QuickSlotPresetList()
	case "quickslot_preset_save":
		var req QuickSlotPresetNameRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		name := req.Name
		if strings.TrimSpace(name) == "" {
			name = req.ID
		}
		return s.QuickSlotPresetSave(name)
	case "quickslot_preset_apply":
		var req QuickSlotPresetNameRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		name := req.Name
		if strings.TrimSpace(name) == "" {
			name = req.ID
		}
		return s.QuickSlotPresetApplyApproved(ctx, name, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "quickslot_preset_delete":
		var req QuickSlotPresetNameRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		name := req.Name
		if strings.TrimSpace(name) == "" {
			name = req.ID
		}
		return s.QuickSlotPresetDeleteApproved(ctx, name, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "engine_guide":
		var req EngineGuideRequest
		if apiErr := rebindEngineArguments(arguments, &req); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineGuide(req.EngineID)
	case "engine_config":
		if apiErr := rebindEngineArguments(arguments, &struct{}{}); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineConfig(), nil
	case "engine_upsert":
		var spec config.EngineSpec
		if apiErr := rebindEngineArguments(arguments, &spec); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineUpsertApproved(ctx, spec.ID, spec, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "engine_set_enabled":
		var req EngineSetEnabledRequest
		if apiErr := rebindEngineArguments(arguments, &req); apiErr != nil {
			return nil, apiErr
		}
		if req.Enabled == nil {
			return nil, NewAPIError(ErrCodeValidation, "enabled is required")
		}
		return s.EngineSetEnabledApproved(ctx, req.EngineID, *req.Enabled, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "engine_delete":
		var req EngineStopRequest
		if apiErr := rebindEngineArguments(arguments, &req); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineDeleteApproved(ctx, req.EngineID, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "engine_list":
		if apiErr := rebindEngineArguments(arguments, &struct{}{}); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineList(), nil
	case "engine_status":
		var req EngineLogsRequest
		if apiErr := rebindEngineArguments(arguments, &req); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineStatus(req.EngineID)
	case "engine_start":
		var req EngineStartRequest
		if apiErr := rebindEngineArguments(arguments, &req); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineStartApproved(ctx, req, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "engine_stop":
		var req EngineStopRequest
		if apiErr := rebindEngineArguments(arguments, &req); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineStopApproved(ctx, req.EngineID, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "engine_stop_all":
		if apiErr := rebindEngineArguments(arguments, &struct{}{}); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineStopAllApproved(ctx, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "engine_logs":
		var req EngineLogsRequest
		if apiErr := rebindEngineArguments(arguments, &req); apiErr != nil {
			return nil, apiErr
		}
		return s.EngineLogs(req.EngineID)
	case "approval_list":
		var req struct {
			Limit int `json:"limit"`
		}
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ApprovalList(req.Limit)
	case "approval_status":
		return s.ApprovalStatus(strArg("id"))
	case "approval_wait":
		var req struct {
			ID      string `json:"id"`
			WaitSec int    `json:"waitSec"`
		}
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ApprovalWait(ctx, req.ID, req.WaitSec)
	case "approval_cancel":
		var req struct {
			ID     string `json:"id"`
			Reason string `json:"reason"`
		}
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.ApprovalCancel(req.ID, req.Reason)
	case "settings_get":
		return s.SettingsGet()
	case "settings_update":
		raw, err := json.Marshal(arguments)
		if err != nil {
			return nil, NewAPIError(ErrCodeValidation, "invalid arguments")
		}
		return s.SettingsUpdateApproved(ctx, raw, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "auth_status":
		return s.AuthStatus()
	case "auth_password_configure":
		raw, err := json.Marshal(arguments)
		if err != nil {
			return nil, NewAPIError(ErrCodeValidation, "invalid arguments")
		}
		return s.AuthPasswordConfigureApproved(ctx, raw, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "system_reload":
		raw, err := json.Marshal(arguments)
		if err != nil {
			return nil, NewAPIError(ErrCodeValidation, "invalid arguments")
		}
		var empty struct{}
		if apiErr := decodeStrictJSONBytes(raw, &empty); apiErr != nil {
			return nil, apiErr
		}
		return s.SystemReloadApproved(ctx, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "system_shutdown":
		raw, err := json.Marshal(arguments)
		if err != nil {
			return nil, NewAPIError(ErrCodeValidation, "invalid arguments")
		}
		var empty struct{}
		if apiErr := decodeStrictJSONBytes(raw, &empty); apiErr != nil {
			return nil, apiErr
		}
		return s.SystemShutdownApproved(ctx, ApprovalWaitOptions{Source: "mcp", Wait: true})
	case "ui_catalog":
		return s.UICatalog(), nil
	case "ui_state":
		return s.UIState(), nil
	case "ui_navigate":
		var req UINavigateRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.UINavigate(ctx, req)
	case "ui_modal":
		var req UIModalRequest
		if err := rebind(&req); err != nil {
			return nil, err
		}
		return s.UIModal(ctx, req)
	default:
		return nil, NewAPIError(ErrCodeNotFound, "unknown tool "+name)
	}
}

// Schema 构造 GET /api/harness/schema 自发现文档。
func (s *Service) Schema() *HarnessSchema {
	rc := s.rt.Load()
	return &HarnessSchema{
		Name:    "tinylab-harness",
		Version: "1",
		Transport: map[string]any{
			"mcp":  "/mcp",
			"rest": "/api/harness",
		},
		Tools:            HarnessTools,
		Resources:        MCPResources,
		ErrorCodes:       ErrorCodeDocs,
		Capabilities:     ValidCapabilities,
		ModalityProfiles: ModalityProfileCapabilities,
		Protocols:        ProtocolVocabulary,
		Limits: map[string]any{
			"maxBodyMB":        1,
			"maxInvokeBodyMB":  rc.MaxInvokeBodyMB,
			"maxConcurrency":   rc.MaxConcurrency,
			"streamTimeoutSec": rc.StreamTimeoutSec,
			"readOnly":         rc.ReadOnly,
		},
	}
}
