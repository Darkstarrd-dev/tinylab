package proxy

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/keystate"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/upstreamerr"
	"github.com/tinylab/tinylab/internal/usage"
)

// Logger abstracts the logging sink the proxy writes to. It is the exact subset
// of *console.Logger that the handler uses, so the proxy no longer depends on
// the concrete console type. *console.Logger satisfies it structurally.
type Logger interface {
	Info(format string, args ...any)
	Error(format string, args ...any)
	Warn(format string, args ...any)
	Debug(format string, args ...any)
}

// LocalEngineEnsurer makes a bound local engine ready before key selection.
// Implementations must not start or stop anything for an unbound provider.
type LocalEngineEnsurer interface {
	EnsureReady(ctx context.Context, providerID, modelID string) error
}

// LocalEngineBinding is an optional fast-path query. When implemented, the
// proxy does not even call EnsureReady for unbound providers.
type LocalEngineBinding interface {
	IsLocalEngineProvider(providerID string) bool
}

// LocalEngineColdStartBudget optionally supplies a bounded EnsureReady context
// budget for a start/switch. Zero means the engine is already ready. It does
// not modify the HTTP response write deadline.
type LocalEngineColdStartBudget interface {
	LocalEngineColdStartBudget(providerID, modelID string) time.Duration
}

// LocalEngineTargetResolver optionally resolves the per-engine loopback
// BaseURL and upstream model name for a managed local-engine request
// (e.g. unified "localengine/<engineId>" routing to per-engine ports).
type LocalEngineTargetResolver interface {
	ResolveLocalEngineTarget(providerID, modelID string) (baseURL, upstreamModel string, ok bool)
}

// KeySelector is the key-picking + failure-feedback capability.
type KeySelector interface {
	SelectKey(providerID, model string, excluded []string) (*rotation.SelectedKey, error)
	OnKeyFailure(providerID, keyID, model string, statusCode int, body string)
}

// NIMProvider is the NVIDIA NIM rate-limiting capability.
type NIMProvider interface {
	IsNIMEnabled(providerID, model string) bool
	WaitNIMInterval(providerID, keyID, model string) time.Duration
	ReserveNIMInterval(providerID, keyID, model string) time.Duration
	OnNIMRequestSuccess(providerID, keyID, model string)
	MarkNIM429(providerID, keyID, model string) time.Time
}

// CooldownManager is the per-key backoff / error-clear capability.
type CooldownManager interface {
	ClearError(providerID, keyID, model string)
	MarkRateLimited(providerID, keyID, model string, d time.Duration) time.Time
	// SonestCooldown returns the soonest-expiring ModelLock[model] among the
	// provider's active keys not in excludeKeyIDs that are currently cooling
	// down. Used to wait for a cooldown instead of instantly 502-ing when every
	// available key is only temporarily locked. ok=false ⇒ no such key.
	SonestCooldown(providerID, model string, excludeKeyIDs []string) (rotation.CooldownInfo, bool)
}

// QuotaLocker is the daily-quota / balance-lock capability.
type QuotaLocker interface {
	MarkDailyQuotaLocked(providerID, keyID, model, body string) time.Time
	MarkBalanceLocked(providerID, keyID, model, body string) time.Time
}

// RotationSettings exposes the rotation config snapshot.
type RotationSettings interface {
	Settings() config.RotationConfig
}

// KeyProvider is the full key-management surface the Handler needs; it composes
// the narrow capabilities above. *rotation.Selector satisfies it structurally.
type KeyProvider interface {
	KeySelector
	NIMProvider
	CooldownManager
	QuotaLocker
	RotationSettings
}

// QuickSlotResolver resolves quickslot names.
type QuickSlotResolver interface {
	GetQuickSlotByName(name string) (*config.QuickSlot, bool)
	ListQuickSlots() []config.QuickSlot
}

// ProviderResolver resolves providers by prefix/id and lists them.
type ProviderResolver interface {
	GetProviderByPrefix(prefix string) (*config.Provider, bool)
	GetProvider(id string) (*config.Provider, bool)
	ListProviders() []config.Provider
}

// LocalEngineModelRecorder persists a model discovered by a successful local
// engine API call. The app owns persistence; the proxy only reports the event.
type LocalEngineModelRecorder interface {
	RecordLocalEngineModel(providerID, modelID string)
}

// LocalEngineModelRecorderFunc adapts a function to LocalEngineModelRecorder.
type LocalEngineModelRecorderFunc func(providerID, modelID string)

// RecordLocalEngineModel calls f(providerID, modelID).
func (f LocalEngineModelRecorderFunc) RecordLocalEngineModel(providerID, modelID string) {
	f(providerID, modelID)
}

// KeyStateAccessor reads per-key runtime state.
type KeyStateAccessor interface {
	GetKeyState(providerID, keyID string) *keystate.KeyRuntimeState
}

// AliasResolver resolves model aliases.
type AliasResolver interface {
	ResolveModelAlias(providerPrefix, aliasOrModelID string) (modelID string, found bool)
	ResolveModelAliasByID(providerName, modelID string) string
}

// ComboLister lists combos (kept narrow for the listing path).
type ComboLister interface {
	ListCombos() []config.Combo
}

// RouteWatcher is an optional capability implemented by *registry.Registry
// that lets the proxy detect live QuickSlot/Combo modifications and interrupt
// in-flight retries on the old target to immediately re-resolve.
type RouteWatcher interface {
	WatchQuickSlot(name string) (version uint64, changed <-chan struct{})
	WatchCombo(name string) (version uint64, changed <-chan struct{})
	QuickSlotVersion(name string) uint64
	ComboVersion(name string) uint64
}

// ModelResolver is the full provider/quickslot/key-state/alias surface the
// Handler needs; it composes the narrow capabilities above. *registry.Registry
// satisfies it structurally.
//
// GetKeyState lives here (rather than on KeyProvider) because the registry is
// the owner of per-key runtime state; the key-selection path only mutates that
// state through the KeyProvider's cooldown methods.
type ModelResolver interface {
	QuickSlotResolver
	ProviderResolver
	KeyStateAccessor
	AliasResolver
	ComboLister
}

// ComboResolver abstracts combo-name resolution. It is the exact subset of
// *combo.Resolver that the handler calls. *combo.Resolver satisfies it
// structurally, so the proxy no longer names the concrete type.
type ComboResolver interface {
	IsComboName(name string) bool
	Resolve(name string, entryFormat combo.EntryFormat) (*combo.ComboPlan, error)
}

// UsageRecorder abstracts usage recording. It mirrors usage.UsageStore, so the
// handler depends on the recording capability rather than *usage.RingBuffer.
type UsageRecorder interface {
	Add(e usage.Entry)
}

// RequestAugmenter allows an owner of bridged providers (e.g. jethub) to
// rewrite the outbound request just before it is sent. The implementation is
// injected via Handler.SetRequestAugmenter; nil implementation = standard
// forwarding. The proxy never imports the augmenter's package — it only knows
// this interface and the APIType=="jethub" marker.
type RequestAugmenter interface {
	// Augment may set headers of the outbound request and returns the
	// (possibly rewritten) body. r is a per-attempt bridge request: same URL
	// and Context as the client request, but a BLANK header map (F-05) —
	// writes to r.Header ARE the outbound header set, and client-supplied
	// headers cannot leak upstream by construction. Only the loopback
	// markers (RetryDropHeaderMarker) are pre-seeded.
	// providerID is config.Provider.ID (e.g. jethub-codearts); keyID locates
	// the concrete account credential; upstreamModel is the resolved model id
	// from the request body. Returning an error fails this forwarding attempt
	// (counted like a network error by the retry loop).
	Augment(r *http.Request, body []byte, providerID, keyID, upstreamModel string) ([]byte, error)
}

// QuotaTracker abstracts quota bookkeeping for UI display. It is the exact
// subset of *usage.QuotaTracker that the handler calls. *usage.QuotaTracker
// satisfies it structurally, so the proxy no longer names the concrete type.
type QuotaTracker interface {
	Update(providerName, model, keyID, keyName string, modelLimit, modelRemaining, activeKeyCount int)
	RemoveKey(providerName, model, keyID string)
}

// RequestCustomizer is an OPTIONAL richer augment capability: bridged
// providers whose outbound URL is not derivable from the entry path (e.g.
// encrypted-inference endpoints whose full URL comes out of a signing WASM)
// supply it. When the injected augmenter implements this interface, the proxy
// tries Customize FIRST; a returned outURL of "" means "no customization" and
// falls back to the standard BaseURL+path construction (with Augment's header
// mutations still applied).
type RequestCustomizer interface {
	// Customize returns the full outbound URL ("" = default) and the possibly
	// rewritten body. Header mutations follow the Augment contract: mutations
	// on r's header become the outbound header set (r starts blank, F-05).
	Customize(r *http.Request, body []byte, providerID, keyID, upstreamModel string) (outURL string, outBody []byte, err error)
}

// ResponseInterceptor is the response-side counterpart of the augmenter: it
// inspects the raw upstream response of a bridged provider BEFORE it reaches
// the client. Implemented by the same injected owner (e.g. jethub); the
// proxy only knows this interface.
type ResponseInterceptor interface {
	// InterceptResponse inspects resp. Outcomes:
	//   - (nil, 0, nil): forward resp unchanged;
	//   - (outBody, 0, nil): forward outBody instead of resp.Body (envelope
	//     stripping / peek readers); the interceptor must NOT close resp.Body;
	//   - (nil, retryAfterMs, nil): transient queue signal — the retry loop
	//     waits retryAfterMs and re-sends with the SAME key;
	//   - (nil, 0, *upstreamerr.SameKeyRetryError): resend immediately with the
	//     SAME key after dropping the named header (the retry loop writes it into
	//     RetryDropHeaderMarker on the client request so the bridge's augmenter
	//     can apply the fix; the bridge's interceptor uses the same marker to
	//     tell "already retried once");
	//   - (nil, 0, *upstreamerr.ModelSaturationError): MODEL-level backpressure
	//     (every account hits the same wall, e.g. buddy 14003) — the retry loop
	//     waits and retries the SAME key with NO lock and NO key switch, so the
	//     pool is never poisoned by a model-level signal;
	//   - (nil, 0, err): failed attempt (classified by the retry loop).
	// The interceptor may consume resp.Body; the proxy still owns the Close.
	InterceptResponse(clientReq *http.Request, resp *http.Response, providerID, keyID, upstreamModel string, isStream bool) (outBody io.Reader, retryAfterMs int64, err error)
}

// QueueRetryError asks the retry loop to wait RetryAfter and resend with the
// SAME key (server-specified transient queue delay, e.g. Qoder 10605).
// Defined in the neutral leaf package upstreamerr so the bridge can build it
// without importing proxy (the proxy never imports the augmenter's package).
type QueueRetryError = upstreamerr.QueueRetryError

// BillingLockError reports a per-model quota exhaustion on this key (Qoder:
// UTC+8 day end). Same neutral-package rationale as QueueRetryError.
type BillingLockError = upstreamerr.BillingLockError

// SameKeyRetryError asks the retry loop to resend immediately with the SAME
// key after dropping a rejected header (the bridge applies the fix on the
// resend via RetryDropHeaderMarker). Same neutral-package rationale as
// QueueRetryError.
type SameKeyRetryError = upstreamerr.SameKeyRetryError

// ModelSaturationError reports MODEL-level backpressure (every account hits
// the same wall): the retry loop waits and retries the SAME key — no lock, no
// key switch. Same neutral-package rationale as QueueRetryError.
type ModelSaturationError = upstreamerr.ModelSaturationError

// RetryDropHeaderMarker is the loopback-only marker header the retry loop
// writes on the client request when handling a SameKeyRetryError; bridged
// augmenters/interceptors read it. Re-exported for the proxy's own header
// copy guard.
const RetryDropHeaderMarker = upstreamerr.RetryDropHeaderMarker

// NoDefaultAuthHeader is the loopback-only marker header a bridged augmenter
// sets to veto the proxy's default `Authorization: Bearer <key>` fill (accio:
// token rides in the body; a header makes the upstream answer 200 + in-stream
// 402). Re-exported for the proxy's own header copy guard.
const NoDefaultAuthHeader = upstreamerr.NoDefaultAuthHeader

// ModelGoneReporter is the optional hook the proxy calls when an upstream
// response is **positive evidence** that the MODEL itself no longer exists
// ("model not found" style, as opposed to an account/quota/auth failure).
//
// Rationale (R5, ref f8748fa): a bridged provider's fallback model table is a
// compile-time snapshot and cannot follow upstream delistings, so a delisted
// model keeps being offered and fails with 404 on every request. The owner
// records it and stops listing it.
//
// ⚠️ Implementations MUST apply their own conservative criteria — the proxy
// passes the raw message, and a false positive hides a working model from the
// user with no way to recover it by hand.
type ModelGoneReporter interface {
	ReportModelGone(providerID, model, message string)
}
