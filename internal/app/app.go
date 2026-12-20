// Package app wires together TinyLab's runtime components and owns the
// process lifecycle (start, host loop, graceful shutdown). main.go stays tiny:
// it only parses CLI flags and delegates to app.New / app.Run.
package app

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/api"
	"github.com/tinylab/tinylab/internal/api/apibase"
	assistantapi "github.com/tinylab/tinylab/internal/api/assistant"
	"github.com/tinylab/tinylab/internal/api/games"
	"github.com/tinylab/tinylab/internal/archivetool"
	"github.com/tinylab/tinylab/internal/assistant"
	"github.com/tinylab/tinylab/internal/combo"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/download"
	"github.com/tinylab/tinylab/internal/feature"
	"github.com/tinylab/tinylab/internal/harness"
	"github.com/tinylab/tinylab/internal/hotkey"
	"github.com/tinylab/tinylab/internal/jethub"
	"github.com/tinylab/tinylab/internal/petstate"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/state"
	"github.com/tinylab/tinylab/internal/usage"
	"github.com/tinylab/tinylab/internal/webhub"
	"github.com/tinylab/tinylab/web"
)

// HostLoopFunc blocks until the host (console signal, tray, webview) requests
// shutdown, then returns. It is supplied by package main because the concrete
// implementation is build-tag-gated (systray, webview2, …); the app package
// never imports package main, so it cannot reference runHostLoop directly.
type HostLoopFunc func(*HostContext)

// App owns the running process: it holds every runtime component and drives the
// start / shutdown sequence. It is intentionally NOT a god object — New builds
// components via the focused buildComponents helper, and Run/Shutdown only
// orchestrate the lifecycle.
type App struct {
	cfg        *config.Config
	configPath string
	configDir  string
	addr       string

	logger        *console.Logger
	usageBuf      *usage.RingBuffer
	pgUsageBuf    *usage.RingBuffer // Playground 来源请求专用 ring
	quotaTracker  *usage.QuotaTracker
	reg           *registry.Registry
	selector      *rotation.Selector
	comboRes      *combo.Resolver
	proxyHandler  *proxy.Handler
	downloadMgr   *download.Manager
	apiRouter     *api.Router
	archiveRunner *archivetool.Runner
	stateManager  *state.Manager
	statePath     string
	sm            *ServerManager
	// Free Hub (jethub) components; nil when the storage dir cannot be created.
	jethubManager *jethub.Manager
	jethubBridge  *jethub.Bridge
	// Web Hub (webhub) components; nil when the data dir cannot be created.
	webhubManager *webhub.Manager
	webhubBridge  *webhub.Bridge
	// webhubProfile is the persistent browser profile dir (login state lives
	// here). Set alongside webhubManager.
	webhubProfile string

	// harnessService is the AI-friendly availability management port
	// (MCP Streamable HTTP + /api/harness REST). Always constructed; the
	// secondary listener (harnessSrv) exists only when harness.port > 0.
	harnessService *harness.Service
	// harnessSrv/harnessLn are the optional dedicated 127.0.0.1 listener
	// (harness.port > 0). harnessPortCur tracks the port that is ACTUALLY
	// listening (0 when not listening) — never pre-assigned before a
	// successful listen, so a failed start stays retryable via settings
	// PATCH. harnessSaveMu serializes harness-originated config saves
	// against each other.
	harnessSrv     *http.Server
	harnessLn      net.Listener
	harnessPortCur int
	harnessMu      sync.Mutex
	harnessSaveMu  sync.Mutex

	// shutdownCtx is cancelled by the API layer (POST /api/shutdown) and by the
	// host loop, signalling the app to begin graceful shutdown.
	shutdownCtx     context.Context
	triggerShutdown context.CancelFunc

	// lockFile / lockPath implement the single-instance lock, held for the
	// process lifetime and released on Shutdown.
	lockFile *os.File
	lockPath string
}

// New loads the config (creating config.yaml on first run), acquires the
// single-instance lock, and constructs every runtime component. It does NOT
// start the HTTP server or restore persisted state — that happens in Run.
func New(configPath string) (*App, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load config: %w", err)
	}

	// Single-instance check: use OS-level file locking on .tinylab.lock.
	// Unlike file-existence checks (O_EXCL), OS file locks are automatically
	// released when the process exits (even on crash/kill), so a stale lock file
	// left on disk by a killed process never prevents the next startup. The file
	// may already exist; we open it read/write and re-acquire the lock.
	configDir := filepath.Dir(configPath)
	lockPath := filepath.Join(configDir, ".tinylab.lock")
	lockFile, lockErr := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if lockErr != nil {
		err := fmt.Errorf("failed to open lock file: %w", lockErr)
		return nil, err
	}
	if err := tryLockFile(lockFile); err != nil {
		lockFile.Close()
		msg := "另一个 TinyLab 实例已在运行。请先关闭它后重试。"
		return nil, fmt.Errorf("%s", msg)
	}
	// Write PID for diagnostic purposes (not used for locking logic).
	lockFile.Truncate(0)
	lockFile.Seek(0, 0)
	fmt.Fprintf(lockFile, "%d\n", os.Getpid())
	// Sync ID counter with existing IDs to prevent collisions after restart.
	apibase.SyncIDCounter(cfg)

	configDir = filepath.Dir(configPath)
	a := &App{
		cfg:             cfg,
		configPath:      configPath,
		configDir:       configDir,
		addr:            fmt.Sprintf("127.0.0.1:%d", cfg.Port),
		lockFile:        lockFile,
		lockPath:        lockPath,
		shutdownCtx:     context.Background(),
		triggerShutdown: func() {},
	}
	a.shutdownCtx, a.triggerShutdown = context.WithCancel(context.Background())

	if err := a.buildComponents(); err != nil {
		lockFile.Close()
		os.Remove(lockPath)
		return nil, err
	}
	return a, nil
}

// buildComponents constructs every runtime component in dependency order.
// It is called once from New; Run later starts the HTTP server and restores
// persisted state.
func (a *App) buildComponents() error {
	cfg := a.cfg

	a.logger = console.New(cfg.ConsoleLogMaxLines)
	a.usageBuf = usage.New(cfg.UsageRingSize)
	// Playground 请求量由用户主动发起，可控；独立 ring 容量 50 足够，且始终捕获详情
	a.pgUsageBuf = usage.New(50)
	a.quotaTracker = usage.NewQuotaTracker()

	a.reg = registry.New(cfg)
	a.selector = rotation.New(a.reg, &cfg.Rotation)
	a.comboRes = combo.New(a.reg)
	a.comboRes.SetLogger(a.logger)

	a.proxyHandler = proxy.New(a.reg, a.selector, a.comboRes, a.usageBuf, a.quotaTracker, a.logger, cfg.Server.UpstreamTimeoutSec)
	a.proxyHandler.SetPgUsage(a.pgUsageBuf)
	if err := a.proxyHandler.SetProxy(cfg.Proxy.Enabled, cfg.Proxy.Host, cfg.Proxy.Port); err != nil {
		a.logger.Warn("invalid upstream proxy config: %v", err)
	}

	// Free Hub (jethub): account/credential storage + registry bridge. The
	// bridge re-registers bridged providers (APIType=jethub) found in the
	// loaded config so {prefix}/{model} calls work right after startup. The
	// proxy gets the Manager via the narrow RequestAugmenter interface — the
	// proxy never imports jethub.
	jethubDir := config.ResolveJetHubDir("", a.configDir)
	jethubMgr, err := jethub.NewManager(jethubDir, cfg.Security.EncryptionKey, a.logger)
	if err != nil {
		a.logger.Warn("jethub manager disabled: %v", err)
	} else {
		a.jethubManager = jethubMgr
		a.jethubBridge = jethub.NewBridge(jethubMgr, a.reg)
		jethub.RegisterDefaultProducts(a.jethubBridge)
		// ⚠️ Global upstream proxy for jethub outbound calls (login/token/
		// credits). Without this the Go client dials direct — a machine that
		// reaches these upstreams through the local routing proxy (system
		// proxy mirrored into config.yaml) gets TLS handshake timeouts, while
		// browser/DSH flows through the proxy just fine (real defect: cline
		// login "token 注册失败（网络）：TLS handshake timeout").
		proxyRaw := ""
		if cfg.Proxy.Enabled && cfg.Proxy.Host != "" && cfg.Proxy.Port != "" {
			proxyRaw = fmt.Sprintf("http://%s:%s", cfg.Proxy.Host, cfg.Proxy.Port)
		}
		if err := jethubMgr.SetProxyURL(proxyRaw); err != nil {
			a.logger.Warn("[jethub] invalid proxy config for outbound calls: %v", err)
		}
		if err := jethub.SetPackageProxyURL(proxyRaw); err != nil {
			a.logger.Warn("[jethub] invalid proxy config (package clients): %v", err)
		}
		// ⚠️ Post-credential sync hook: without this a finished login stores
		// the credential but the bridged provider's Keys never refresh — the
		// new account is invisible to {prefix}/{model} routing (backup import
		// worked only because backupImport re-syncs explicitly). Fires async
		// from SetCredential, outside the storage lock.
		jethubMgr.SetAccountCredentialedHook(func(provider string) {
			if err := a.jethubBridge.SyncKeys(provider); err != nil {
				a.logger.Warn("[jethub] %s bridged keys sync failed: %v", provider, err)
			}
		})
		// Auto-open the authorization URL in the browser the user picked in the
		// +新建账号 dialog: browser axis (default / a detected browser / a
		// custom exe) × session axis (shared login state / private window /
		// dedicated isolated profile). The old unconditional "system default
		// browser + shared profile" is now one of those choices; the dialog
		// link stays as a manual fallback.
		jethubMgr.SetBrowserOpener(func(url string, opt jethub.OpenOptions) {
			if err := jethubMgr.OpenLoginURL(url, opt); err != nil {
				a.logger.Info("[jethub] open login page failed: %v", err)
			}
		})
		// P2: codearts SDK-HMAC augment hook (signature replaces auth headers).
		jethubMgr.SetAugmenter("codearts", jethubMgr.CodeArtsAugmentHook())
		// P3.1: buddy/workbuddy attribution hooks.
		jethubMgr.RegisterProviderAugmenters()
		// 限额重置标记的**唯一写入链路**：rotation 每次写 key×model 锁
		// （429 冷却 / 日配额锁 / 402 余额锁 / NIM 阶梯 / BillingLockError）
		// 都通知到这里，转成 Free Hub 账号卡片上的 `ModelRateLimits`。
		//
		// ⚠️ 桥接 key 的 ID 就是账号 ID（bridge.SyncKeys 用 `ID: a.ID`），故这里
		// 直接按 keyID 落库；**非 Free Hub 的 key 会拿到 ErrNotFound**，那是正常
		// 路径（本机自配的 provider 没有账号条目），忽略即可 —— 不能因为找不到
		// 账号就改走别的记账方式，否则又会分裂出第二份真相。
		a.selector.SetRateLimitObserver(func(keyID, modelID string, untilMs int64) {
			_ = jethubMgr.UpdateModelRateLimit(keyID, modelID, untilMs)
		})
		a.jethubBridge.RestoreBridges()
		// R1-2: codearts renewal scheduler — startup pass + 30min ticker
		// (ref cf5edab / index.ts). Without it an expired token stays expired
		// until the user clicks 续期 on the account card.
		jethubMgr.StartRefreshScheduler(a.shutdownCtx)
	}
	// Web Hub (webhub): site rules + browser-driven bridge. Unlike jethub it
	// stores NO credential (the login state lives in the browser profile), so
	// it only needs a data dir. A missing/unusable dir disables the Web Hub
	// while everything else keeps running.
	webhubDir := config.ResolveWebHubDir("", a.configDir)
	webhubMgr, err := webhub.NewManager(webhubDir, a.logger)
	if err != nil {
		a.logger.Warn("webhub manager disabled: %v", err)
	} else {
		a.webhubManager = webhubMgr
		a.webhubBridge = webhub.NewBridge(webhubMgr, a.reg)
		// Re-register sites that already have a stored prefix so
		// {prefix}/{modelID} works right after startup.
		a.webhubBridge.RestoreBridges()
		// The profile dir is FIXED and persistent: the user signs in once and
		// the login survives restarts (a temp dir would force a re-login).
		a.webhubProfile = webhub.ResolveProfileDir("", webhubDir)
	}
	// Download manager (feature_download). In the default build the feature is
	// always compiled, so the manager is constructed exactly as before; a
	// future feature_* build profile that disables it skips construction and
	// the router leaves /api/downloads unregistered (Router.Cleanup already
	// nil-checks the manager, and apidownload handlers are gated on the same
	// manifest entry).
	if feature.Enabled(feature.Download) {
		downloadSettings := download.RuntimeSettings{
			DownloadDir:         cfg.Download.DefaultDir,
			YtDlpPath:           cfg.Download.YtDlpPath,
			FfmpegPath:          cfg.Download.FfmpegPath,
			ConcurrentFragments: cfg.Download.ConcurrentFragments,
			MaxConcurrent:       cfg.Download.MaxConcurrent,
			Proxy:               config.ResolveDownloadProxy(cfg),
			BrowserCookies:      cfg.Download.BrowserCookies,
			CookiesPath:         cfg.Download.CookiesPath,
		}
		a.downloadMgr = download.NewManager(downloadSettings, a.logger)
		// Always start the download manager. The HTTP routes for /api/downloads are
		// unconditionally registered, so returning 503 from createDownload when
		// download.enabled is false (or absent and defaulted) is confusing. If a
		// future need arises to truly disable downloads, the route registration in
		// internal/api/router.go should be made conditional instead.
		a.downloadMgr.Start()
		a.logger.Info("download manager started (concurrent=%d, fragments=%d)",
			cfg.Download.MaxConcurrent, cfg.Download.ConcurrentFragments)
	} else {
		a.logger.Info("download feature disabled (feature manifest); /api/downloads not registered")
	}

	// State persistence setup. Restore is performed at the start of Run, before
	// the HTTP server is started, so the runtime state (key/combo cooldowns and
	// rotation indices) is in place before any request is served.
	a.statePath = cfg.Rotation.StatePath
	if a.statePath == "" {
		a.statePath = "state.yaml"
	}
	if cfg.Rotation.StatePersist {
		a.stateManager = state.NewManager(a.statePath, a.logger,
			state.WithKeyStateProvider(a.reg.SnapshotKeyStates, a.reg.RestoreKeyState),
			state.WithComboStateProvider(a.comboRes.SnapshotComboStates, a.comboRes.RestoreComboState),
			state.WithProbeStateProvider(a.reg.SnapshotProbeRecords, a.reg.RestoreProbeRecord),
		)
		a.selector.SetStateHook(a.stateManager.ScheduleWrite)
		a.comboRes.SetStateHook(a.stateManager.ScheduleWrite)
		// Stats-class changes (rotation counters, combo indices) use the
		// long-debounce stats hook so steady QPS does not force a state.yaml
		// write every 500ms (F-08).
		a.selector.SetStatsHook(a.stateManager.ScheduleStatsWrite)
		a.comboRes.SetStatsHook(a.stateManager.ScheduleStatsWrite)
	}

	// Archive runner: shared ZIP/7z/RAR capability (Gallery/GIF/pack), gated on
	// the archive feature (feature_archive; always compiled in the default
	// build, so this constructs exactly as before). It is always constructed
	// when the temp workspace can be created; a missing 7z/rar tool never
	// blocks startup — the /api/archive status reports the capability gaps. A
	// failing workspace disables the feature (nil runner) while
	// Proxy/Monitor/Settings/Download keep running. A manifest-disabled build
	// skips construction entirely: the router's nil runner degrades /api/archive
	// to a diagnostic 503 and Shutdown's nil check skips Close.
	if feature.Enabled(feature.Archive) {
		archiveRoot := config.ResolveArchiveTempDir(cfg.Archive.TempDir, a.configDir)
		runner, err := archivetool.NewRunner(archiveRoot, cfg.Archive)
		if err != nil {
			a.logger.Warn("archive runner disabled: %v", err)
		} else {
			a.archiveRunner = runner
			// Startup scavenger: reclaim expired assets and crash leftovers.
			a.archiveRunner.Scavenge(time.Now())
		}
	} else {
		a.logger.Info("archive feature disabled (feature manifest); /api/archive not registered")
	}

	// API router + UI handler. Shutdown is triggered by POST /api/shutdown.
	a.apiRouter = api.New(a.reg, cfg, a.configPath, a.usageBuf, a.pgUsageBuf, a.quotaTracker, a.logger, a.proxyHandler, a.triggerShutdown, a.selector, a.comboRes, a.downloadMgr)
	// Wire the archive runner (and its settings callback) into the router
	// before Routes() so /api/archive handlers and the settings PATCH hook are
	// populated.
	a.apiRouter.SetArchiveRunner(a.archiveRunner)
	// Wire the Free Hub manager/bridge before Routes() so /api/jethub
	// endpoints are registered (nil pair keeps them off).
	if a.jethubManager != nil && a.jethubBridge != nil {
		a.apiRouter.SetJetHub(a.jethubManager, a.jethubBridge)
	}
	// Wire the Web Hub manager/bridge before Routes() so /api/webhub
	// endpoints are registered (nil pair keeps them off).
	if a.webhubManager != nil && a.webhubBridge != nil {
		a.apiRouter.SetWebHub(a.webhubManager, a.webhubBridge)
	}
	// Wire the Harness service (MCP + /api/harness) before Routes(). The
	// FreeHub view bridges the jethub/webhub managers for readiness +
	// read-only snapshots (nil managers degrade to 503 FREEHUB_NOT_READY).
	a.harnessService = harness.NewService(harness.Deps{
		Reg:          a.reg,
		Selector:     a.selector,
		ComboRes:     a.comboRes,
		Proxy:        a.proxyHandler,
		Usage:        a.usageBuf,
		QuotaTracker: a.quotaTracker,
		Logger:       a.logger,
		SaveConfig: func(c *config.Config) error {
			a.harnessSaveMu.Lock()
			defer a.harnessSaveMu.Unlock()
			return config.Save(a.configPath, c)
		},
		FreeHub: newFreeHubView(a.jethubManager, a.webhubManager),
	})
	a.harnessService.SetRuntimeConfig(harness.RuntimeConfig{
		Token:            cfg.Harness.Token,
		ReadOnly:         cfg.Harness.ReadOnly,
		MaxInvokeBodyMB:  cfg.Harness.MaxInvokeBodyMB,
		MaxConcurrency:   cfg.Harness.MaxConcurrency,
		StreamTimeoutSec: cfg.Harness.StreamTimeoutSec,
		Port:             cfg.Harness.Port,
	})
	a.apiRouter.SetHarness(a.harnessService)
	a.apiRouter.SetHarnessApplyFn(a.applyHarnessConfig)
	// 次级 harness 监听端口（harness.port > 0）：独立 127.0.0.1 轻量
	// HTTP server，仅挂载 /mcp + /api/harness/*（含端口冲突检测）。
	// 注意：harnessPortCur 只在 startHarnessServer 监听成功后写入——
	// 预赋值会在监听失败时造成状态失同步（无法热重试）。
	if cfg.Harness.Port > 0 {
		a.startHarnessServer(cfg.Harness.Port)
	}
	// Wire the embedded games FS so POST /api/games/seed can materialize
	// the staged example units on demand. The embed is read once at startup
	// and never overwritten on disk (SeedGames skips existing dirs).
	if sub, err := fs.Sub(web.Games, "games"); err == nil {
		games.SetEmbeddedGames(sub)
	} else {
		a.logger.Warn("embedded games unavailable: %v", err)
	}
	a.proxyHandler.SetDebugModeProvider(a.apiRouter.DebugMode)
	a.proxyHandler.SetLogRequestsProvider(a.apiRouter.LogRequests)
	a.proxyHandler.SetRequestLogDir(config.ResolveTraceDir(cfg.Trace.LogDir, a.configDir))
	a.proxyHandler.SetQuickSlotOnlyProvider(a.apiRouter.QuickSlotOnly)

	// ⚠️ Bridged-provider augmenter: the proxy exposes ONE slot, but both hubs
	// need it. Install the dispatcher AFTER both hubs are built (otherwise
	// whichever was wired first would be silently replaced). A hub that failed
	// to construct stays nil and never receives calls.
	if a.jethubManager != nil || a.webhubBridge != nil {
		a.proxyHandler.SetRequestAugmenter(&bridgedAugmenter{
			jethub: a.jethubManager,
			webhub: a.webhubBridge,
		})
	}

	// Start the trace retention sweep goroutine. It runs every hour
	// and deletes trace files older than RetainDays, enforcing MaxDiskMB.
	// The goroutine stops when the app shutdown context is cancelled.
	go a.proxyHandler.SweepTraces(a.shutdownCtx, cfg.Trace.RetainDays, cfg.Trace.MaxDiskMB)
	// Start the background in-flight processing entry sweeper.
	go a.proxyHandler.StartEntryTrackerSweeper(a.shutdownCtx, time.Minute, 5*time.Minute)

	// HTTP server (not started until Run).
	a.sm = NewServerManager(a.apiRouter.Routes(a.proxyHandler), a.addr, a.logger, cfg.Server)
	a.sm.SetConfigDir(a.configDir)

	// Start Assistant Scheduler & Reactor (Execution Layer R1-R5)
	if astHandler := a.apiRouter.AssistantHandler(); astHandler != nil {
		if ast := astHandler.Assistant(); ast != nil && ast.Scheduler() != nil {
			ast.Scheduler().Start(a.shutdownCtx, func(name string) {
				switch name {
				case "clean-traces", "clean-traces-daily":
					a.proxyHandler.SweepTracesOnce(cfg.Trace.RetainDays, cfg.Trace.MaxDiskMB)
				}
			})
		}

		// Initialize & Start Assistant Reactor
		reactor := assistant.NewReactor(nil, func(area, title, message, level string, data map[string]any) {
			astHandler.EventsBroadcaster().Broadcast(assistantapi.Event{
				Type:    "notify",
				Area:    area,
				Title:   title,
				Message: message,
				Level:   level,
				Data:    data,
			})
		}, nil)

		// Wire Todo Checker (R2)
		reactor.SetTodoChecker(func() []assistant.TodoInfo {
			dueTodos := astHandler.Todos().CheckDue(time.Now())
			res := make([]assistant.TodoInfo, 0, len(dueTodos))
			for _, td := range dueTodos {
				res = append(res, assistant.TodoInfo{ID: td.ID, Text: td.Text})
			}
			return res
		})

		// Wire Model Availability Checker (R4/R5)
		reactor.SetModelChecker(func() map[string]bool {
			res := make(map[string]bool)
			for _, p := range a.reg.Config().Providers {
				if !p.IsActive {
					continue
				}
				for _, m := range p.Models {
					if m.ID != "" {
						res[m.ID] = a.selector.IsModelAvailable(p.ID, m.ID)
					}
				}
			}
			return res
		})

		reactor.Start(a.shutdownCtx)
	}

	return nil
}

// Run restores persisted state, starts the HTTP server, opens a browser on
// console hosts, and blocks in the supplied host loop until shutdown is
// requested (OS signal, UI request, or tray quit). After the host loop returns
// it performs a graceful shutdown of all components.
//
// Lifecycle order:
//  1. restore persisted (key/combo) state
//  2. start the HTTP server
//  3. wire live callbacks (restart, server config, upstream timeout, state save)
//  4. open the browser (console host)
//  5. enter the host loop
//  6. graceful shutdown
func (a *App) Run(hostLoop HostLoopFunc) error {
	if a.sm == nil {
		return fmt.Errorf("app not initialized")
	}

	// Restore persisted state (key/combo runtime state) before starting the
	// server, so the cooldown/rotation state is in place before any request is
	// served.
	if a.stateManager != nil {
		if snapshot, err := state.Load(a.statePath); err != nil {
			a.logger.Warn("failed to load state: %v", err)
		} else if len(snapshot.Keys) > 0 || len(snapshot.Combos) > 0 {
			if err := a.stateManager.Restore(snapshot); err != nil {
				a.logger.Warn("failed to restore state: %v", err)
			} else {
				a.logger.Info("restored state: %d keys, %d combos", len(snapshot.Keys), len(snapshot.Combos))
			}
		}
	}

	// Start the HTTP server and wire the live callbacks.
	a.sm.Start()
	// Clear any stale error log from a previous failed launch.
	clearErrorLog(a.configDir)
	a.apiRouter.SetRestartFunc(a.sm.Restart)
	a.apiRouter.SetServerConfigFunc(a.sm.SetServerConfig)
	a.apiRouter.SetUpstreamTimeoutFunc(a.proxyHandler.SetUpstreamTimeout)
	if a.stateManager != nil {
		a.apiRouter.SetStateSaveFunc(a.stateManager.ScheduleWrite)
	}

	// Auto-open browser on the default (console) host; tray/webview hosts
	// override openBrowserOnStart to false so the tray/window is the entry point.
	if openBrowserOnStart() {
		go func() {
			time.Sleep(300 * time.Millisecond)
			if err := OpenBrowser(fmt.Sprintf("http://%s", a.addr)); err != nil {
				a.logger.Info("failed to open browser: %v", err)
			}
		}()
	}

	// Web Hub: NO browser is launched at startup (2026-10-03 用户要求，缺陷 24)。
	// webhub 是「浏览器驱动」的供应商——启动 app 就弹出一个 Chrome 窗口（还会
	// 打开空白页）既打扰用户，也会让人误以为 app 依赖它。浏览器实例只在用户
	// 明确点击站点面板的「打开站点」时启动/打开（POST /api/webhub/sites/
	// {site}/open → openSite → EnsureBrowser + OpenTab）；status/probe 一律
	// 只做**惰性状态报告**，绝不触发启动。
	//
	// 这一点由 `internal/webhub` 的 EnsureBrowser 调用点保证：只有 openSite
	// 调它。改动此处前先看 register.go 的注释。

	// Block on the host loop until shutdown is requested (signal or UI or tray quit).
	// runHostLoop (and its shutdown wiring) is implemented per build tag in host_*.go.
	// Seed the pet switches from the initial config; the settings PATCH keeps
	// them in sync afterwards (internal/petstate).
	petstate.SetEnabled(a.cfg.Assistant.PetEnabled())
	petstate.SetDebug(a.cfg.Assistant.Debug)

	// Systray global hotkeys (Windows RegisterHotKey; internal/hotkey): the
	// "Open Browser" action is wired for every build; "Open Console" is wired
	// by the webview host (host_webview_tray_i18n.go) since only that variant
	// has a console window — actions without a handler are never registered,
	// so their combos stay free for other apps. Overrides come from
	// config.yaml `shortcuts` and are re-applied live from the settings
	// convergence path (convergeRuntime → hotkey.SetBindings).
	hotkey.SetActionHandler(hotkey.ActionOpenBrowser, func() {
		if err := OpenBrowser(fmt.Sprintf("http://%s", a.addr)); err != nil {
			a.logger.Info("failed to open browser from global hotkey: %v", err)
		}
	})
	hotkey.SetBindings(a.cfg.Shortcuts)
	hotkey.Start(a.logger)

	hctx := &HostContext{
		Logger:     a.logger,
		ConsoleURL: fmt.Sprintf("http://%s", a.addr),
		SM:         a.sm,
		Quit:       a.shutdownCtx.Done,
	}
	hostLoop(hctx)

	// Graceful HTTP server shutdown.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return a.Shutdown(ctx)
}

// Shutdown stops the HTTP server, flushes persisted state, cleans up the API
// router (downloads), and releases the single-instance lock. It is safe to
// call once.
//
// Shutdown is "power-cut": the HTTP server is given at most a short drain
// window, then forcibly closed (listener + all active connections dropped)
// regardless of in-flight requests. It never returns an error, so a shutdown
// timeout can never surface as a startup-failure dialog.
func (a *App) Shutdown(_ context.Context) error {
	// Release the systray global hotkeys (best effort — the OS also releases
	// them when the process exits).
	hotkey.Stop()
	if a.sm != nil {
		// Best-effort graceful drain; ignore any error and never surface it.
		shortCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		if err := a.sm.Shutdown(shortCtx); err != nil {
			a.logger.Warn("graceful http drain incomplete: %v", err)
		}
		cancel()
		// Force-close: drop the listener and kill all active connections now.
		a.sm.ForceClose()
	}
	// 次级 harness 端口服务：同样的 500ms 优雅关闭窗口（无泄漏：
	// Shutdown 等待在途请求，Close 兜底 dropping）。
	a.stopHarnessServer()
	if a.proxyHandler != nil {
		// Drain the buffered trace writer (F-10): pending JSONL lines are
		// held up to traceFlushDebounce in memory; a clean exit must land
		// them before the process goes away.
		a.proxyHandler.FlushTraces()
	}
	if a.stateManager != nil {
		if err := a.stateManager.FlushSync(); err != nil {
			a.logger.Warn("failed to flush state: %v", err)
		}
	}
	if a.apiRouter != nil {
		a.apiRouter.Cleanup()
	}
	if a.lockFile != nil {
		a.lockFile.Close()
		_ = os.Remove(a.lockPath)
	}
	if a.webhubManager != nil {
		// Detach sessions only — the browser process is deliberately left
		// running (see webhub.Connect): it holds the user's login state and
		// possibly their own tabs.
		a.webhubManager.Sessions().Close()
	}
	if a.archiveRunner != nil {
		if err := a.archiveRunner.Close(); err != nil {
			a.logger.Warn("failed to close archive runner: %v", err)
		}
	}
	a.logger.Info("stopped")
	// Tray/webview builds force-exit to prevent zombie processes (message
	// loops can resist termination); the default console host returns normally.
	forceExitIfNeeded()

	return nil
}
