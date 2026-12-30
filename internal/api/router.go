// Package api provides HTTP handlers for the management REST API.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/pprof"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/tinylab/tinylab/internal/api/anysearch"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/api/approvals"
	archiveapi "github.com/tinylab/tinylab/internal/api/archive"
	assistantapi "github.com/tinylab/tinylab/internal/api/assistant"
	"github.com/tinylab/tinylab/internal/api/auth"
	"github.com/tinylab/tinylab/internal/api/combos"
	"github.com/tinylab/tinylab/internal/api/comfyui"
	"github.com/tinylab/tinylab/internal/api/compress"
	"github.com/tinylab/tinylab/internal/api/console_logs"
	apidownload "github.com/tinylab/tinylab/internal/api/download"
	"github.com/tinylab/tinylab/internal/api/editor"
	"github.com/tinylab/tinylab/internal/api/fsbrowse"
	"github.com/tinylab/tinylab/internal/api/gallery"
	"github.com/tinylab/tinylab/internal/api/games"
	"github.com/tinylab/tinylab/internal/api/image"
	apimagebatch "github.com/tinylab/tinylab/internal/api/imagebatch"
	jethubapi "github.com/tinylab/tinylab/internal/api/jethub"
	"github.com/tinylab/tinylab/internal/api/keys"
	"github.com/tinylab/tinylab/internal/api/localengines"
	"github.com/tinylab/tinylab/internal/api/models"
	apimonitor "github.com/tinylab/tinylab/internal/api/monitor"
	"github.com/tinylab/tinylab/internal/api/music"
	"github.com/tinylab/tinylab/internal/api/notes"
	petapi "github.com/tinylab/tinylab/internal/api/pet"
	playgroundapi "github.com/tinylab/tinylab/internal/api/playground"
	"github.com/tinylab/tinylab/internal/api/probe"
	"github.com/tinylab/tinylab/internal/api/providers"
	"github.com/tinylab/tinylab/internal/api/quickslots"
	"github.com/tinylab/tinylab/internal/api/review_presets"
	"github.com/tinylab/tinylab/internal/api/settings"
	"github.com/tinylab/tinylab/internal/api/sse"
	storymakerapi "github.com/tinylab/tinylab/internal/api/storymaker"
	"github.com/tinylab/tinylab/internal/api/textreview"
	"github.com/tinylab/tinylab/internal/api/trace"
	uibridgeapi "github.com/tinylab/tinylab/internal/api/uibridge"
	"github.com/tinylab/tinylab/internal/approval"
	"github.com/tinylab/tinylab/internal/assistant"
	"github.com/tinylab/tinylab/internal/assistant/localtools"
	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/download"
	"github.com/tinylab/tinylab/internal/feature"
	"github.com/tinylab/tinylab/internal/filetransfer"
	"github.com/tinylab/tinylab/internal/harness"
	domainimagebatch "github.com/tinylab/tinylab/internal/imagebatch"
	"github.com/tinylab/tinylab/internal/jethub"
	domainpet "github.com/tinylab/tinylab/internal/pet"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/storymaker"
	"github.com/tinylab/tinylab/internal/uibridge"
	"github.com/tinylab/tinylab/internal/usage"
	"github.com/tinylab/tinylab/web"
)

// deps bundles every dependency and shared runtime state that the API handler
// domains need. It is embedded into Router so handler code stays terse
// (rt.reg, rt.logger, rt.proxyHandler, ...) while the Router struct itself no
// longer carries ~20 unrelated top-level fields.
type deps struct {
	reg          *registry.Registry
	configPath   string
	usage        *usage.RingBuffer
	pgUsage      *usage.RingBuffer // Playground 来源请求专用 ring
	quotaTracker *usage.QuotaTracker
	logger       *console.Logger
	proxyHandler *proxy.Handler
	selector     *rotation.Selector
	comboRes     *combo.Resolver
	downloadMgr  *download.Manager
	shutdown     context.CancelFunc

	// assistantHandler handles the assistant REST / SSE endpoints.
	assistantHandler *assistantapi.Handler

	// testClient is used by the batch key-probe handler.
	testClient *http.Client
	// debugMode reflects the live debug flag toggled from settings.
	debugMode atomic.Bool
	// quickSlotOnly reflects the live QuickSlot-only toggle from settings.
	quickSlotOnly atomic.Bool
	// logRequests reflects the live trace toggle from settings.
	logRequests atomic.Bool
	// redactSensitive reflects the live local-debugging redaction toggle.
	redactSensitive atomic.Bool
	restartFn       func(string)

	// archiveRunner is the shared archive capability (ZIP/7z/RAR) wired by the
	// app after construction; nil disables the /api/archive endpoints with a
	// diagnostic 503.
	archiveRunner apibase.ArchiveRunner

	serverCfgFn       func(config.ServerConfig)
	upstreamTimeoutFn func(int)
	stateSaveFunc     func()

	// storyStore is the Story Maker JSON-file-group store (internal/storymaker.Store,
	// one .json file per table).
	storyStore *storymaker.Store

	// jethub wiring: Free Hub manager + registry bridge (nil in tests that
	// build a Router without the app assembly; routes then stay unregistered).
	jethubManager *jethub.Manager
	jethubBridge  *jethub.Bridge

	// harnessService is the AI-friendly availability management port
	// (MCP Streamable HTTP + /api/harness REST). Nil in tests / minimal
	// builds: the harness routes then stay unregistered.
	harnessService *harness.Service
	approvalBroker *approval.Broker
	uiBridge       *uibridge.Bridge
	// harnessApplyFn pushes a harness settings PATCH into the running
	// harness (read by the Deps closure at call time — the app wires it
	// after Routes(), so value capture here would miss it).
	harnessApplyFn func(config.HarnessConfig)
	// localEnginesApplyFn pushes localEngines settings/spec updates into the
	// running app so toggling or editing engines takes effect without restart.
	localEnginesApplyFn func(config.LocalEnginesConfig)

	// petService owns the desktop pet visual companion state, asset storage,
	// SSE fanout, and optional standalone WebView2 window coordination.
	petService *domainpet.Service
}

// Router wires up HTTP routes for the admin API. It embeds the shared deps;
// handler methods live in the internal/api/<domain> sub-packages (30 of them);
// the root package keeps only route assembly.
type Router struct {
	deps
}

// New creates an API Router. The signature is kept stable so existing callers
// (main.go and the package tests) do not need to change.
func New(reg *registry.Registry, cfg *config.Config, configPath string, usageBuf *usage.RingBuffer, pgUsageBuf *usage.RingBuffer, quotaTracker *usage.QuotaTracker, logger *console.Logger, proxyHandler *proxy.Handler, shutdown context.CancelFunc, selector *rotation.Selector, comboRes *combo.Resolver, downloadMgr *download.Manager) *Router {
	astHandler := assistantapi.NewHandler(nil, nil)

	rt := &Router{
		deps: deps{
			reg:              reg,
			configPath:       configPath,
			usage:            usageBuf,
			pgUsage:          pgUsageBuf,
			quotaTracker:     quotaTracker,
			logger:           logger,
			proxyHandler:     proxyHandler,
			selector:         selector,
			comboRes:         comboRes,
			downloadMgr:      downloadMgr,
			shutdown:         shutdown,
			assistantHandler: astHandler,
			testClient: &http.Client{
				Timeout: 30 * time.Second,
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					if len(via) >= 5 {
						return fmt.Errorf("too many redirects")
					}
					if apibase.IsBlockedSSRFHost(req.URL.Hostname()) {
						return fmt.Errorf("redirect to blocked host: %s", req.URL.Hostname())
					}
					return nil
				},
			},
		},
	}
	rt.deps.logRequests.Store(cfg.Trace.Enabled)
	rt.deps.redactSensitive.Store(cfg.Trace.ShouldRedactSensitive())
	return rt
}

// AssistantHandler returns the assistant HTTP handler.
func (rt *Router) AssistantHandler() *assistantapi.Handler {
	return rt.assistantHandler
}

// SetRestartFunc configures a callback that will gracefully restart the HTTP
// server on a new address. Used by updateSettings when the port changes.
func (rt *Router) SetRestartFunc(fn func(string)) {
	rt.restartFn = fn
}

// SetServerConfigFunc configures a callback that pushes updated server timeout
// settings to the live ServerManager so a subsequent restart applies them.
func (rt *Router) SetServerConfigFunc(fn func(config.ServerConfig)) {
	rt.serverCfgFn = fn
}

// SetUpstreamTimeoutFunc configures a callback that pushes the updated
// upstream timeout to the live proxy handler so non-streaming requests
// pick up the new value without a restart.
func (rt *Router) SetUpstreamTimeoutFunc(fn func(int)) {
	rt.upstreamTimeoutFn = fn
}

// SetStateSaveFunc configures a callback that triggers a debounced state
// persistence write (state.yaml). Used by the reset-quota endpoint.
func (rt *Router) SetStateSaveFunc(fn func()) {
	rt.stateSaveFunc = fn
}

// SetArchiveRunner wires the archive runner built by the app. It must be
// called before Routes() so the /api/archive handlers and the settings
// runtime callback are populated.
func (rt *Router) SetArchiveRunner(runner apibase.ArchiveRunner) {
	rt.archiveRunner = runner
}

// SetJetHub wires the Free Hub manager + registry bridge built by the app.
// Must be called before Routes(); without it the /api/jethub routes stay
// unregistered.
func (rt *Router) SetJetHub(m *jethub.Manager, b *jethub.Bridge) {
	rt.jethubManager = m
	rt.jethubBridge = b
}

// SetHarness wires the AI-friendly harness Service (MCP + /api/harness)
// built by the app. Must be called before Routes(); without it the harness
// routes stay unregistered.
func (rt *Router) SetHarness(s *harness.Service) {
	rt.harnessService = s
}

// SetHarnessApplyFn configures the callback that pushes a harness settings
// PATCH into the running harness Service. Read through a call-time closure
// in Deps, so it may be wired before or after Routes().
func (rt *Router) SetHarnessApplyFn(fn func(config.HarnessConfig)) {
	rt.harnessApplyFn = fn
}

// SetLocalEnginesApplyFn configures the callback that hot-applies localEngines
// enabled toggles and engine spec updates into the running Manager.
func (rt *Router) SetLocalEnginesApplyFn(fn func(config.LocalEnginesConfig)) {
	rt.localEnginesApplyFn = fn
}

// SetPetService wires the desktop pet Service built by the app. Must be called
// before Routes() so /api/pet/* and the assistant event observer share the same
// Service instance as the native window host.
func (rt *Router) SetPetService(svc *domainpet.Service) {
	rt.petService = svc
}

// SetApprovalBroker wires the shared high-risk approval Broker built by the app.
// Must be called before Routes() so /api/approvals/*, serveUI, and Harness share
// the exact same Broker instance.
func (rt *Router) SetApprovalBroker(b *approval.Broker) {
	rt.approvalBroker = b
}

// SetUIBridge wires the shared UI control bridge built by the app.
func (rt *Router) SetUIBridge(b *uibridge.Bridge) {
	rt.uiBridge = b
}

func (rt *Router) DebugMode() bool {
	return rt.debugMode.Load()
}

func (rt *Router) SetDebugMode(on bool) {
	rt.debugMode.Store(on)
}

func (rt *Router) QuickSlotOnly() bool {
	return rt.quickSlotOnly.Load()
}

func (rt *Router) SetQuickSlotOnly(on bool) {
	rt.quickSlotOnly.Store(on)
}

func (rt *Router) LogRequests() bool {
	return rt.deps.logRequests.Load()
}

func (rt *Router) SetLogRequests(on bool) {
	rt.deps.logRequests.Store(on)
}

func (rt *Router) RedactSensitive() bool {
	return rt.deps.redactSensitive.Load()
}

func (rt *Router) SetRedactSensitive(on bool) {
	rt.deps.redactSensitive.Store(on)
}

// Cleanup stops the download manager and closes stores.
// This should be called during graceful shutdown.
func (rt *Router) Cleanup() {
	if rt.downloadMgr != nil {
		rt.downloadMgr.Stop()
	}
	if rt.storyStore != nil {
		_ = rt.storyStore.Close()
		rt.storyStore = nil
	}
}

// securityHeaders applies security-related HTTP headers to all responses
// except proxy routes (/v1/*) which transparently pass through upstream headers.
func securityHeaders(port int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.URL.Path, "/v1/") {
				csp := fmt.Sprintf("default-src 'self'; frame-ancestors 'self'; script-src 'self' 'unsafe-inline' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' data: https: http: blob:; media-src 'self' data: blob: https: http:; font-src 'self' data:; connect-src 'self' https://api.jamendo.com https://api.bilibili.com ws://127.0.0.1:%d ws://127.0.0.1:*", port)
				w.Header().Set("Content-Security-Policy", csp)
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("X-Frame-Options", "SAMEORIGIN")
				w.Header().Set("X-XSS-Protection", "1; mode=block")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isLocalhostOrigin reports whether the given Origin URL has a localhost host.
// Only localhost origins are allowed for /v1/* CORS — external websites must
// not be able to probe or abuse the local proxy via cross-origin requests.
func isLocalhostOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (rt *Router) Routes(proxyHandler *proxy.Handler) http.Handler {
	// Sync the one genuinely tag-gated surface (the `playground` static embed)
	// into the feature manifest. Every other feature is registered compiled by
	// default because no feature_* build tags exist yet — their Go packages
	// compile unconditionally. The gates below are the single drop point where
	// future feature_* tags flip the manifest (docs/archive_compatibility_plan.md
	// §11/P5); in the default build every gate passes, so no route changes.
	feature.SetCompiled(feature.Playground, web.PlaygroundCompiled())
	r := chi.NewRouter()

	// Middleware
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)
	r.Use(securityHeaders(rt.reg.Config().Port))
	// Compress responses (brotli/gzip) for compressible content types.
	r.Use(compress.Compress)

	rt.registerProxyRoutes(r, proxyHandler)

	// Build the shared Deps for sub-packages.
	apiDeps := &apibase.Deps{
		Reg:             rt.reg,
		ConfigPath:      rt.configPath,
		Usage:           rt.usage,
		PgUsage:         rt.pgUsage,
		QuotaTracker:    rt.quotaTracker,
		Logger:          rt.logger,
		ProxyHandler:    rt.proxyHandler,
		Selector:        rt.selector,
		ComboRes:        rt.comboRes,
		DownloadMgr:     rt.downloadMgr,
		Shutdown:        rt.shutdown,
		TestClient:      rt.testClient,
		DebugMode:       &rt.debugMode,
		QuickSlotOnly:   &rt.quickSlotOnly,
		LogRequests:     &rt.logRequests,
		RedactSensitive: &rt.redactSensitive,
		// 运行时回调经调用期闭包读取：app 在 Routes() 之后（Run 阶段）才
		// SetRestartFunc/SetServerConfigFunc/...，值捕获会把它们冻成 nil。
		RestartFn: func(addr string) {
			if rt.restartFn != nil {
				rt.restartFn(addr)
			}
		},
		ServerCfgFn: func(cfg config.ServerConfig) {
			if rt.serverCfgFn != nil {
				rt.serverCfgFn(cfg)
			}
		},
		UpstreamTimeoutFn: func(sec int) {
			if rt.upstreamTimeoutFn != nil {
				rt.upstreamTimeoutFn(sec)
			}
		},
		StateSaveFn: func() {
			if rt.stateSaveFunc != nil {
				rt.stateSaveFunc()
			}
		},
		HarnessFn: func(hc config.HarnessConfig) {
			if rt.harnessApplyFn != nil {
				rt.harnessApplyFn(hc)
			}
		},
		LocalEnginesFn: func(lc config.LocalEnginesConfig) {
			if rt.localEnginesApplyFn != nil {
				rt.localEnginesApplyFn(lc)
			}
		},
		ArchiveSettingsFn: func(cfg config.ArchiveConfig) {
			if rt.archiveRunner != nil {
				rt.archiveRunner.UpdateSettings(cfg)
			}
		},
		PetSettingsFn: func(cfg config.PetConfig) {
			if rt.petService != nil {
				rt.petService.UpdateConfig(cfg)
			}
		},
	}
	authHandler := auth.NewHandler(apiDeps)
	anysearchHandler := anysearch.NewHandler(apiDeps)
	jethubHandler := jethubapi.NewHandler(&jethubapi.Deps{
		Manager: rt.jethubManager,
		Bridge:  rt.jethubBridge,
	})
	combosHandler := combos.NewHandler(apiDeps)
	sseHandler := sse.NewHandler(apiDeps)
	consoleLogsHandler := console_logs.NewHandler(apiDeps)
	editorHandler := editor.NewHandler(apiDeps)
	textReviewHandler := textreview.NewHandler(apiDeps)
	reviewPresetsHandler := review_presets.NewHandler(apiDeps)
	keysHandler := keys.NewHandler(apiDeps)
	modelsHandler := models.NewHandler(apiDeps)
	comfyuiHandler := comfyui.NewHandler(apiDeps)
	quickslotsHandler := quickslots.NewHandler(apiDeps)
	imageHandler := image.NewHandler(apiDeps)
	settingsHandler := settings.NewHandler(apiDeps)
	localEnginesHandler := localengines.NewHandler(apiDeps, rt.harnessService)
	providersHandler := providers.NewHandler(apiDeps)
	monitorHandler := apimonitor.NewHandler(apiDeps)
	downloadHandler := apidownload.NewHandler(apiDeps)
	fsbrowseHandler := fsbrowse.NewHandler()
	galleryHandler := gallery.NewHandler(apiDeps)
	fileTransferHandler := filetransfer.NewHandler()
	imageBatchHandler := func() *apimagebatch.Handler {
		root := config.ResolveImageSaveDir(rt.reg.Config().ImageSaveDir, filepath.Dir(rt.configPath))
		store, err := domainimagebatch.NewProjectStore(root)
		if err != nil {
			return apimagebatch.NewHandler(apiDeps, nil)
		}
		remote := domainimagebatch.NewRemoteGenerator(rt.proxyHandler)
		generator := domainimagebatch.NewProtocolGenerator(remote)
		manager, err := domainimagebatch.NewManager(store, generator)
		if err != nil {
			return apimagebatch.NewHandler(apiDeps, nil)
		}
		return apimagebatch.NewHandler(apiDeps, manager)
	}()
	traceHandler := trace.NewHandler(apiDeps)
	probeHandler := probe.NewHandler(apiDeps)
	gamesHandler := games.NewHandler(apiDeps)
	musicHandler := music.NewHandler(apiDeps)
	notesHandler := notes.NewHandler(apiDeps)
	archiveHandler := archiveapi.NewHandler(apiDeps, rt.archiveRunner)
	playgroundHandler := playgroundapi.NewHandler(apiDeps)
	// Gallery resolves registered archive sources through the /api/archive
	// bridge (sourceId-based items); nil bridge keeps the legacy in-memory
	// zip session flow working.
	if rt.archiveRunner != nil {
		galleryHandler.SetArchive(archiveHandler)
	}
	// Ensure petService exists even in minimal Router-only tests.
	if rt.petService == nil {
		petsDir := config.ResolvePetsDir("", filepath.Dir(rt.configPath))
		rt.petService = domainpet.NewService(petsDir, rt.reg.Config().Pet, rt.logger)
	}
	if rt.approvalBroker == nil {
		petSvc := rt.petService
		rt.approvalBroker = approval.NewBroker(approval.BrokerOptions{
			OnPending: func(req approval.Request) {
				if petSvc != nil {
					petSvc.OnApprovalPending("harness", req.ApprovalID)
				}
			},
			OnResolved: func(req approval.Request) {
				if petSvc != nil {
					petSvc.OnApprovalResolved("harness", req.ApprovalID)
				}
			},
		})
	}
	if rt.harnessService != nil && rt.harnessService.ApprovalBroker() == nil {
		rt.harnessService.SetApprovalBroker(rt.approvalBroker)
	}
	if rt.petService != nil {
		sseHandler.SetPetSource(petSSEAdapter{svc: rt.petService})
	}
	if rt.approvalBroker != nil {
		sseHandler.SetApprovalSource(approvalSSEAdapter{broker: rt.approvalBroker})
	}
	if rt.uiBridge == nil {
		rt.uiBridge = uibridge.NewBridge()
	}
	if rt.harnessService != nil && rt.harnessService.UIBridge() == nil {
		rt.harnessService.SetUIBridge(rt.uiBridge)
	}
	if rt.harnessService != nil {
		rt.harnessService.SetSystemCallbacks(harness.SystemCallbacks{
			SettingsGet:      settingsHandler.BuildSettingsMap,
			SettingsPrecheck: settingsHandler.PrecheckSettingsPatch,
			SettingsUpdate: func(patch settings.SettingsPatch) (*settings.ApplyResult, int, error) {
				return settingsHandler.ApplySettingsPatch(patch, "harness", nil)
			},
			AuthPasswordConfigure: authHandler.ConfigurePassword,
			Reload:                settingsHandler.ReloadConfig,
			Shutdown:              rt.shutdown,
		})
		rt.harnessService.SetObservabilityCallbacks(harness.ObservabilityCallbacks{
			ClearUsage:       monitorHandler.ClearUsage,
			ResetQuota:       monitorHandler.ResetQuota,
			ClearTraces:      traceHandler.ClearTraces,
			ConsoleLogsList:  consoleLogsHandler.GetLines,
			ConsoleLogsClear: consoleLogsHandler.ClearLogs,
		})
	}
	approvalsHandler := approvals.NewHandler(rt.approvalBroker)
	uiBridgeHandler := uibridgeapi.NewHandler(rt.uiBridge, rt.approvalBroker)
	petHandler := petapi.NewHandler(apiDeps, rt.petService)

	rt.assistantHandler.SetDeps(apiDeps)
	rt.assistantHandler.SetUISessionValidator(rt.approvalBroker)
	// Wire the intelligent assistant foundation Engine over the in-process
	// Harness Service + Proxy Handler. Additional ToolProviders, ContextProviders,
	// and Hooks can register onto rt.assistantHandler.Engine().
	if rt.harnessService != nil && rt.proxyHandler != nil {
		astReg := assistant.NewRegistry()
		harnessProvider := assistant.NewHarnessToolProvider(rt.harnessService)
		astReg.RegisterToolProvider(harnessProvider)
		astReg.RegisterResourceProvider(harnessProvider)
		astReg.SetReadOnlyProbe(harnessProvider.IsReadOnly)
		astReg.RegisterContextProvider(assistant.CoreInstructionContextProvider{})
		astReg.RegisterContextProvider(assistant.CatalogContextProvider{})

		astCfg := rt.reg.Config().Assistant
		logStore := assistant.NewSessionLogStore(assistant.DefaultMaxSessionLogs)
		var sessionStore *assistant.FileSessionStore
		var mediaStore *assistant.MediaStore
		var exportDir string
		cfgDir := ""
		if rt.configPath != "" {
			cfgDir = filepath.Dir(rt.configPath)
			sessionStore = assistant.NewFileSessionStore(
				filepath.Join(cfgDir, "assistant-sessions.json"),
				assistant.DefaultMaxSessions,
				rt.logger,
			)
			sessionStore.SetEvictHook(logStore.DeleteMany)
			mediaStore = assistant.NewMediaStore(
				filepath.Join(cfgDir, assistant.MediaDirName),
				rt.logger,
			)
			// 绑定后立即执行一次孤儿媒体 GC，清理重启前遗留的无引用文件。
			sessionStore.SetMediaStore(mediaStore)
			exportDir = filepath.Join(cfgDir, assistant.SessionLogsDirName)
		}
		localRuntime := localtools.NewRuntime(astCfg.AdvancedMode, cfgDir)
		localRuntime.Cleanup()
		apiDeps.AssistantSettingsFn = func(nextCfg config.AssistantConfig) {
			localRuntime.UpdateConfig(nextCfg.AdvancedMode)
		}
		llmClient := assistant.NewProxyLLMClient(rt.proxyHandler, "assistant")
		llmClient.SetMediaStore(mediaStore, rt.logger)
		llmClient.SetLocalModelResolver(rt.isLocalEngineModel)
		var sessStoreIface assistant.SessionStore
		if sessionStore != nil {
			sessStoreIface = sessionStore
		}
		webSearchProv := assistant.NewWebSearchToolProvider(func() config.AnySearchConfig {
			return rt.reg.Config().AnySearch
		})
		petProfiles := petProfileAdapter{
			reg:    rt.reg,
			petSvc: rt.petService,
		}
		eng := assistant.NewEngine(assistant.EngineOptions{
			Registry:          astReg,
			LLM:               llmClient,
			Sessions:          sessStoreIface,
			Logs:              logStore,
			ExportDir:         exportDir,
			Media:             mediaStore,
			Logger:            rt.logger,
			DefaultStrategy:   assistant.ResolveExposureStrategy(astCfg.ExposureStrategy),
			DefaultPolicy:     assistant.ResolvePolicyEngine(astCfg.ApprovalPolicy),
			MaxSteps:          astCfg.MaxSteps,
			AdvancedRuntime:   localRuntime,
			PetProfiles:       petProfiles,
			WebSearchProvider: webSearchProv,
			Hooks: []assistant.Hook{
				assistant.AuditLogHook{Logger: rt.logger},
				assistant.ResultBudgetHook{MaxBytes: assistant.DefaultMaxToolResultBytes},
			},
		})
		// Sync Assistant lifecycle events to the matching desktop pet instance.
		if rt.petService != nil {
			petSvc := rt.petService
			eng.AddEventObserver(func(ev assistant.Event) {
				switch ev.Type {
				case assistant.EventRunStart:
					petSvc.OnRunStartInstance(ev.PetInstanceID, ev.RunID)
				case assistant.EventApprovalRequired:
					aid, _ := ev.Data["approvalId"].(string)
					petSvc.OnApprovalPendingInstance(ev.PetInstanceID, ev.RunID, aid)
				case assistant.EventApprovalResolved:
					aid, _ := ev.Data["approvalId"].(string)
					petSvc.OnApprovalResolvedInstance(ev.PetInstanceID, ev.RunID, aid)
				case assistant.EventRunDone:
					status, _ := ev.Data["status"].(string)
					errMsg, _ := ev.Data["error"].(string)
					petSvc.OnRunEndInstance(ev.PetInstanceID, ev.RunID, status, errMsg)
				case assistant.EventError:
					// Only record error if run didn't already transition through RunDone.
					if ev.Step == 0 {
						errMsg, _ := ev.Data["message"].(string)
						petSvc.OnRunEndInstance(ev.PetInstanceID, ev.RunID, "error", errMsg)
					}
				}
			})
		}
		rt.assistantHandler.SetEngine(eng)
	}
	r.Route("/api", func(r chi.Router) {
		// 1 MB API request body limit
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Music transcode carries raw audio bytes (up to 200 MiB), not JSON — the
				// global 1 MiB cap would make it unusable. Bypass here; the handler
				// enforces its own 200 MiB MaxBytesReader.
				// (URL.Path never contains the query string, so a
				// HasPrefix(...+"?") arm here would be dead code.)
				if r.URL.Path == "/api/music/transcode" {
					next.ServeHTTP(w, r)
					return
				}
				// Assistant runs may carry up to 4 base64-encoded multimodal images;
				// bypass the global 1 MiB cap and enforce 24 MiB inside startRun.
				if r.Method == http.MethodPost && r.URL.Path == "/api/assistant/runs" {
					next.ServeHTTP(w, r)
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				next.ServeHTTP(w, r)
			})
		})

		// --- Public routes + auth middleware ---
		authMW := authHandler.Register(r)

		// Free Hub 本地扫码登录页的数据源：**必须**在保护组之外 —— 页面是在系统
		// 默认浏览器里打开的，那个浏览器可能没有管理 UI 的 cookie（密码保护开启
		// 时挂进保护组会让页面 401/跳登录页）。访问控制是 loginId（128 位随机、
		// 一次性），响应不含 token/凭据。
		if rt.jethubManager != nil && rt.jethubBridge != nil {
			jethubHandler.RegisterPublicLoginPage(r)
			// ZCode 领取的 captcha 载体页同样必须公开：它由系统浏览器打开，
			// 访问控制是 128 位随机一次性 token，页面不含任何凭据。
			jethubHandler.RegisterPublicZcodeCarrier(r)
		}

		// --- Protected routes (auth required) ---
		r.Group(func(r chi.Router) {
			r.Use(authMW)

			// Profiling endpoints (/debug/pprof/*) — gated behind the same auth
			// as the management UI. With password protection off, authMW is a
			// pass-through and local debugging keeps working unchanged.
			r.Mount("/debug/pprof", pprofRouter())

			settingsHandler.Register(r)

			// Providers
			providersHandler.Register(r)
			// Probe
			probeHandler.Register(r)

			// Combos
			combosHandler.Register(r)

			// Keys
			keysHandler.Register(r)
			// QuickSlots
			quickslotsHandler.Register(r)

			// ReviewPresets
			reviewPresetsHandler.Register(r)

			// Monitor
			monitorHandler.Register(r)
			sseHandler.Register(r)

			// Console logs
			consoleLogsHandler.Register(r)

			// Models
			modelsHandler.Register(r)

			// Local Engines (Web UI config + lifecycle management)
			localEnginesHandler.Register(r)

			// Assistant
			r.Route("/assistant", rt.assistantHandler.Register)

			// Downloads (feature_download)
			if feature.Enabled(feature.Download) {
				downloadHandler.Register(r)
			}

			// AnySearch (Playground Search backend). Its Go package compiles
			// unconditionally today — no feature_* tag exists yet (P5 blocker),
			// so this registration is intentionally NOT gated on Playground:
			// gating it would drop the routes from default builds.
			anysearchHandler.Register(r)
			// Free Hub (jethub): provider metadata, prefix bridging, account
			// CRUD. Handlers nil-check the manager; unset wiring degrades to a
			// 503 instead of panicking.
			if rt.jethubManager != nil && rt.jethubBridge != nil {
				jethubHandler.Register(r)
			}
			// Generic OS file/directory picker, shared by assistant/gallery/
			// download frontends — intentionally NOT gated on feature.Download.
			fsbrowseHandler.Register(r)
			// Traces
			r.Route("/traces", traceHandler.Register)
			rt.registerDemoAPIRoutes(r, gamesHandler)
			notesHandler.Register(r)
			// Music (local playback + Jamendo/online; no extra feature gate)
			r.Route("/music", func(r chi.Router) { musicHandler.Register(r) })
			// Web UI 高危操作审批端点（SSE + pending + resolve）
			approvalsHandler.RegisterRoutes(r)
			// Web UI 受控导航与弹窗桥接端点（SSE + ack + state）
			uiBridgeHandler.Register(r)
		})
	})

	// Harness（AI 友好可用性管理端口）：/mcp + /api/harness/* 挂在 chi 根。
	// chi trie 的静态路由优先于 /api 挂载通配（已实测），因此这些路径不会
	// 落入 /api 组的 1 MiB body 中间件（invoke 上限可配至 8 MiB），也不经
	// Web UI 的 Cookie/CSRF 鉴权组——Harness 自带独立鉴权（回环白名单 +
	// Bearer token + passwordEnabled fail-closed，见 internal/harness/auth.go）。
	if rt.harnessService != nil {
		rt.harnessService.RegisterRoutes(r)
	}

	// Desktop Pet visual companion API: mounted outside the generic 1 MiB /api
	// group so single-image and .codex-pet bundle uploads up to 64 MiB work.
	// Read-only state/SSE/asset routes accept authMW or the process-local
	// standalone window token; mutating routes strictly require authMW.
	r.Route("/api/pet", func(r chi.Router) {
		petHandler.Register(r, authHandler.AuthMiddleware)
	})

	rt.registerPlaygroundRoutes(r, authHandler, imageHandler, playgroundHandler, comfyuiHandler, imageBatchHandler)

	if rt.storyStore == nil {
		storyDir := config.ResolveStoryDir(rt.reg.Config().StoryDir, filepath.Dir(rt.configPath))
		s, err := storymaker.Open(storyDir)
		if err != nil {
			rt.logger.Warn("failed to open storymaker store: %v", err)
		} else {
			rt.storyStore = s
		}
	}
	var storyMakerHandler *storymakerapi.Handler
	if rt.storyStore != nil {
		storyMakerHandler = storymakerapi.NewHandler(apiDeps, rt.storyStore)
	}

	rt.registerUtilityRoutes(r, authHandler, editorHandler, textReviewHandler, galleryHandler, fileTransferHandler, archiveHandler, storyMakerHandler)

	rt.registerPlaygroundStatic(r)

	rt.registerDemoStatic(r)
	r.Get("/*", rt.serveUI)

	return r
}

// serveUI serves the embedded admin UI, choosing between the full (playground)
// and no-playground index.html based on the EnablePlayground flag.
func (rt *Router) serveUI(w http.ResponseWriter, r *http.Request) {
	staticFS, err := fs.Sub(web.Static, "static")
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Serve static files (no cache for local deployment/updates)
	if r.URL.Path != "/" {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
		f := http.FileServer(http.FS(staticFS))
		f.ServeHTTP(w, r)
		return
	}

	// Root: choose index.html variant based on EnablePlayground flag AND whether
	// the playground module was compiled into this binary.
	// Path matrix:
	//   PlaygroundCompiled==false:  serve index-nopg.html always (no playground resources)
	//   PlaygroundCompiled==true && EnablePlayground:  serve index.html (full)
	//   PlaygroundCompiled==true && !EnablePlayground: serve index-nopg.html
	indexFile := "index-nopg.html"
	if web.PlaygroundCompiled() && rt.reg.Config().EnablePlayground {
		indexFile = "index.html"
	}
	data, err := fs.ReadFile(staticFS, indexFile)
	if err != nil {
		http.Error(w, indexFile+" not found", http.StatusInternalServerError)
		return
	}
	// 主控制台首页入口签发 HttpOnly/SameSite=Strict 的 tinylab_ui_session Cookie，
	// 供 /api/approvals/* 校验 UI 会话身份（WebView2 原生窗口叠加 X-UI-Approval-Token）。
	if rt.approvalBroker != nil {
		hasValid := false
		if c, err := r.Cookie(approvals.UISessionCookieName); err == nil && rt.approvalBroker.ValidateUISession(c.Value) {
			hasValid = true
		}
		if !hasValid {
			if sid, err := rt.approvalBroker.IssueUISession(); err == nil {
				http.SetCookie(w, &http.Cookie{
					Name:     approvals.UISessionCookieName,
					Value:    sid,
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
			}
		}
	}
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	w.Write(data)
}

func pprofRouter() chi.Router {
	r := chi.NewRouter()
	r.HandleFunc("/", pprof.Index)
	r.HandleFunc("/cmdline", pprof.Cmdline)
	r.HandleFunc("/profile", pprof.Profile)
	r.HandleFunc("/symbol", pprof.Symbol)
	r.HandleFunc("/trace", pprof.Trace)
	r.HandleFunc("/allocs", pprof.Handler("allocs").ServeHTTP)
	r.HandleFunc("/block", pprof.Handler("block").ServeHTTP)
	r.HandleFunc("/goroutine", pprof.Handler("goroutine").ServeHTTP)
	r.HandleFunc("/heap", pprof.Handler("heap").ServeHTTP)
	r.HandleFunc("/mutex", pprof.Handler("mutex").ServeHTTP)
	r.HandleFunc("/threadcreate", pprof.Handler("threadcreate").ServeHTTP)
	return r
}

type petSSEAdapter struct {
	svc *domainpet.Service
}

func (a petSSEAdapter) SnapshotJSON() ([]byte, error) {
	return json.Marshal(a.svc.Snapshot())
}

func (a petSSEAdapter) SubscribeJSON() (<-chan []byte, func()) {
	ch, unsub := a.svc.Subscribe()
	out := make(chan []byte, 8)
	done := make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case <-done:
				return
			case snap, open := <-ch:
				if !open {
					return
				}
				raw, err := json.Marshal(snap)
				if err != nil {
					continue
				}
				select {
				case out <- raw:
				case <-done:
					return
				default:
				}
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() {
			close(done)
			unsub()
		})
	}
}

type approvalSSEAdapter struct {
	broker *approval.Broker
}

func (a approvalSSEAdapter) ValidateWindowToken(tok string) bool {
	return a.broker.ValidateWindowToken(tok)
}

func (a approvalSSEAdapter) ValidateUISession(sid string) bool {
	return a.broker.ValidateUISession(sid)
}

func (a approvalSSEAdapter) PendingFrames() []sse.ApprovalSSEFrame {
	pending := a.broker.PendingUI()
	out := make([]sse.ApprovalSSEFrame, 0, len(pending))
	for _, req := range pending {
		reqCopy := req
		raw, err := json.Marshal(approval.Event{
			Type:    "approval-required",
			Request: &reqCopy,
		})
		if err != nil {
			continue
		}
		out = append(out, sse.ApprovalSSEFrame{Event: "approval-required", Data: raw})
	}
	return out
}

func (a approvalSSEAdapter) SubscribeFrames() (<-chan sse.ApprovalSSEFrame, func()) {
	ch, unsub := a.broker.Subscribe()
	out := make(chan sse.ApprovalSSEFrame, 16)
	done := make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case <-done:
				return
			case ev, open := <-ch:
				if !open {
					return
				}
				raw, err := json.Marshal(ev)
				if err != nil {
					continue
				}
				select {
				case out <- sse.ApprovalSSEFrame{Event: ev.Type, Data: raw}:
				case <-done:
					return
				}
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() {
			close(done)
			unsub()
		})
	}
}

// isLocalEngineModel reports whether model resolves through TinyLab's routing
// configuration (QuickSlot, Combo, prefixed local-engine/bound provider, or
// unprefixed local model) to a local inference engine.
func (rt *Router) isLocalEngineModel(model string) bool {
	if rt == nil || rt.reg == nil {
		return false
	}
	return rt.isLocalEngineModelDepth(model, 0, make(map[string]bool))
}

func (rt *Router) isLocalEngineModelDepth(model string, depth int, visited map[string]bool) bool {
	m := strings.TrimSpace(model)
	if m == "" || depth > 4 || visited[m] {
		return false
	}
	visited[m] = true

	isProviderLocal := func(p config.Provider) bool {
		return p.IsLocalEngine() || (rt.proxyHandler != nil && rt.proxyHandler.IsLocalEngineProvider(p.ID))
	}

	// 1. QuickSlot -> active target model (fallback to any enabled model if selected is disabled).
	if qs, ok := rt.reg.GetQuickSlotByName(m); ok && qs != nil && !qs.Disabled && len(qs.Models) > 0 {
		disabled := make(map[string]bool, len(qs.DisabledModels))
		for _, dm := range qs.DisabledModels {
			disabled[dm] = true
		}
		idx := qs.SelectedIndex
		if idx < 0 || idx >= len(qs.Models) {
			idx = 0
		}
		if !disabled[qs.Models[idx]] {
			return rt.isLocalEngineModelDepth(qs.Models[idx], depth+1, visited)
		}
		for _, sub := range qs.Models {
			if !disabled[sub] && rt.isLocalEngineModelDepth(sub, depth+1, visited) {
				return true
			}
		}
		return false
	}

	// 2. Combo -> true if any enabled member resolves to a local engine.
	if c, ok := rt.reg.GetComboByName(m); ok && c != nil && !c.Disabled {
		disabled := make(map[string]bool, len(c.DisabledModels))
		for _, dm := range c.DisabledModels {
			disabled[dm] = true
		}
		for _, sub := range c.Models {
			if !disabled[sub] && rt.isLocalEngineModelDepth(sub, depth+1, visited) {
				return true
			}
		}
		return false
	}

	// 3. Prefixed provider (e.g. "my-llama/qwen3-8b" with custom prefix).
	if prefix, _, hasSlash := strings.Cut(m, "/"); hasSlash {
		if p, ok := rt.reg.GetProviderByPrefix(prefix); ok && p != nil {
			return isProviderLocal(*p)
		}
	}

	// 4. Unprefixed model matched against active local-engine providers.
	for _, p := range rt.reg.ListProviders() {
		if !p.IsActive || !isProviderLocal(p) {
			continue
		}
		if _, ok := rt.reg.GetModelByAliasOrID(p.ID, m); ok {
			return true
		}
	}
	return false
}

// petProfileAdapter 按 petInstanceId 从 config.Pet 与 MemoryStore 解析只读运行画像。
// 若未找到指定实例，按 fail-closed 策略关闭 Harness 与联网权限。
type petProfileAdapter struct {
	reg    *registry.Registry
	petSvc *domainpet.Service
}

func (a petProfileAdapter) ResolvePetProfile(instanceID string) assistant.PetRuntimeProfile {
	targetID := assistant.NormalizePetInstanceID(instanceID)
	if a.reg == nil {
		return assistant.PetRuntimeProfile{InstanceID: targetID}
	}
	petCfg := a.reg.Config().Pet
	config.FinalizePetConfig(&petCfg)

	var (
		inst  config.PetInstanceConfig
		found bool
	)
	for _, item := range petCfg.Instances {
		if item.ID == targetID {
			inst = item
			found = true
			break
		}
	}
	if !found {
		return assistant.PetRuntimeProfile{
			InstanceID:       targetID,
			WebSearchEnabled: false,
			HarnessEnabled:   false,
		}
	}

	var traits map[string]float64
	if inst.Traits != nil {
		traits = map[string]float64{
			"liveliness":  inst.Traits.Liveliness,
			"aggression":  inst.Traits.Aggression,
			"sociability": inst.Traits.Sociability,
			"caution":     inst.Traits.Caution,
		}
	}

	memSummary := ""
	if a.petSvc != nil && a.petSvc.MemoryStore() != nil {
		if mem, err := a.petSvc.MemoryStore().Load(inst.ID); err == nil {
			memSummary = formatPetMemorySummary(mem)
		}
	}

	return assistant.PetRuntimeProfile{
		InstanceID:       inst.ID,
		Name:             inst.Name,
		PersonaPrompt:    inst.PersonaPrompt,
		Traits:           traits,
		WebSearchEnabled: inst.WebSearchEnabled,
		HarnessEnabled:   inst.IsHarnessEnabled(),
		MemorySummary:    memSummary,
	}
}

func formatPetMemorySummary(mem domainpet.PetMemoryFile) string {
	var b strings.Builder
	if len(mem.Relations) > 0 {
		keys := make([]string, 0, len(mem.Relations))
		for k := range mem.Relations {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("Relations:\n")
		for _, k := range keys {
			rel := mem.Relations[k]
			label := rel.Label
			if label == "" {
				label = "neutral"
			}
			peer := rel.TargetName
			if peer == "" {
				peer = rel.TargetID
			}
			fmt.Fprintf(&b, "- %s (%s): affinity=%d, interactions=%d\n", peer, label, rel.Affinity, rel.Interactions)
		}
	}
	if len(mem.LongTermNotes) > 0 {
		b.WriteString("Long-term notes:\n")
		for _, note := range mem.LongTermNotes {
			fmt.Fprintf(&b, "- %s\n", note)
		}
	}
	if len(mem.RecentMemories) > 0 {
		start := 0
		if len(mem.RecentMemories) > 8 {
			start = len(mem.RecentMemories) - 8
		}
		b.WriteString("Recent interactions:\n")
		for _, entry := range mem.RecentMemories[start:] {
			if entry.PeerName != "" {
				fmt.Fprintf(&b, "- [%s] %s\n", entry.PeerName, entry.Summary)
			} else {
				fmt.Fprintf(&b, "- %s\n", entry.Summary)
			}
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 4096 {
		end := 4096
		for end > 0 && !utf8.RuneStart(out[end]) {
			end--
		}
		out = out[:end]
	}
	return out
}
