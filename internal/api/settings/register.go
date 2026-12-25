// Package settings provides HTTP handlers for the settings management API
// (get/update settings, reload config, shutdown).
package settings

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/api/auth"
	"github.com/tinylab/tinylab/internal/api/games"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/download"
	"github.com/tinylab/tinylab/internal/fsutil"
	"github.com/tinylab/tinylab/internal/hotkey"
	"github.com/tinylab/tinylab/internal/procutil"
)

// Handler exposes the settings API endpoints.
type Handler struct {
	d *apibase.Deps
}

// NewHandler creates a new Handler.
func NewHandler(d *apibase.Deps) *Handler {
	return &Handler{d: d}
}

// Register registers settings routes on the given router.
func (h *Handler) Register(r chi.Router) {
	r.Get("/settings", h.getSettings)
	r.Patch("/settings", h.updateSettings)
	r.Post("/reload", h.reload)
	r.Post("/shutdown", h.handleShutdown)
}

// --- Settings / Lifecycle ---

func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request) {
	cfg := h.d.Reg.Config()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"configDir":          filepath.Dir(h.d.ConfigPath),
		"port":               cfg.Port,
		"consoleLogMaxLines": cfg.ConsoleLogMaxLines,
		"usageRingSize":      cfg.UsageRingSize,
		"rotation":           cfg.Rotation,
		"enablePlayground":   cfg.EnablePlayground,
		"quickSlotOnly":      cfg.QuickSlotOnly,
		"debugMode":          h.d.DebugMode.Load(),
		"trace": map[string]any{
			"enabled":         h.d.LogRequests.Load(),
			"retainDays":      cfg.Trace.RetainDays,
			"maxDiskMB":       cfg.Trace.MaxDiskMB,
			"logDir":          cfg.Trace.LogDir,
			"redactSensitive": h.redactSensitiveEnabled(cfg),
		},
		"proxy":        cfg.Proxy,
		"server":       cfg.Server,
		"imageSaveDir": cfg.ImageSaveDir,
		"docDir":       cfg.DocDir,
		"gamesDir":     cfg.GamesDir,
		"musicDir":     cfg.MusicDir,
		"storyDir":     cfg.StoryDir,
		"download":     cfg.Download,
		"shortcuts":    cfg.Shortcuts,
		"security": map[string]any{
			"passwordEnabled": cfg.Security.PasswordEnabled,
			"hasPassword":     cfg.Security.PasswordEncrypted != "",
		},
		"anySearch": map[string]any{
			"hasApiKey":  cfg.AnySearch.APIKey != "",
			"maxResults": cfg.AnySearch.MaxResults,
		},
		"theme": cfg.Theme,
		"archive": map[string]any{
			"sevenZipPath": cfg.Archive.SevenZipPath,
			"rarPath":      cfg.Archive.RarPath,
			"tempDir":      cfg.Archive.TempDir,
		},
		"assistant":      cfg.Assistant,
		"pet":            cfg.Pet,
		"galleryExclude": cfg.GalleryExclude,
		// harness.token 绝不回显：仅返回 hasToken 布尔（安全红线）。
		"harness": map[string]any{
			"port":             cfg.Harness.Port,
			"hasToken":         cfg.Harness.Token != "",
			"readOnly":         cfg.Harness.ReadOnly,
			"maxInvokeBodyMB":  cfg.Harness.MaxInvokeBodyMB,
			"maxConcurrency":   cfg.Harness.MaxConcurrency,
			"streamTimeoutSec": cfg.Harness.StreamTimeoutSec,
		},
		"localEngines": map[string]any{
			"enabled": cfg.LocalEngines.Enabled,
		},
	})
}

func (h *Handler) updateSettings(w http.ResponseWriter, r *http.Request) {
	var updates struct {
		Port               *int           `json:"port"`
		ConsoleLogMaxLines *int           `json:"consoleLogMaxLines"`
		UsageRingSize      *int           `json:"usageRingSize"`
		Rotation           *rotationPatch `json:"rotation"`
		EnablePlayground   *bool          `json:"enablePlayground"`
		QuickSlotOnly      *bool          `json:"quickSlotOnly"`
		DebugMode          *bool          `json:"debugMode"`
		Trace              *struct {
			Enabled         *bool   `json:"enabled"`
			RetainDays      *int    `json:"retainDays"`
			MaxDiskMB       *int    `json:"maxDiskMB"`
			LogDir          *string `json:"logDir"`
			RedactSensitive *bool   `json:"redactSensitive"`
		} `json:"trace"`
		Proxy    *config.ProxyConfig  `json:"proxy"`
		Server   *config.ServerConfig `json:"server"`
		Download *struct {
			YtDlpPath           *string `json:"ytDlpPath"`
			FfmpegPath          *string `json:"ffmpegPath"`
			DefaultDir          *string `json:"defaultDir"`
			UseProxy            *bool   `json:"useProxy"`
			BrowserCookies      *string `json:"browserCookies"`
			CookiesPath         *string `json:"cookiesPath"`
			ConcurrentFragments *int    `json:"concurrentFragments"`
			MaxConcurrent       *int    `json:"maxConcurrent"`
		} `json:"download"`
		Shortcuts *config.ShortcutsConfig `json:"shortcuts"`
		Security  *struct {
			PasswordEnabled *bool  `json:"passwordEnabled"`
			Password        string `json:"password"`
		} `json:"security"`
		AnySearch *struct {
			APIKey     *string `json:"apiKey"`
			MaxResults *int    `json:"maxResults"`
		} `json:"anySearch"`
		Theme          *config.ThemeConfig  `json:"theme"`
		ImageSaveDir   *string              `json:"imageSaveDir"`
		DocDir         *string              `json:"docDir"`
		GamesDir       *string              `json:"gamesDir"`
		MusicDir       *string              `json:"musicDir"`
		StoryDir       *string              `json:"storyDir"`
		Archive        *archivePatch        `json:"archive"`
		Assistant      *assistantPatch      `json:"assistant"`
		Pet            *petPatch            `json:"pet"`
		GalleryExclude *galleryExcludePatch `json:"galleryExclude"`
		Harness        *harnessPatch        `json:"harness"`
		LocalEngines   *struct {
			Enabled *bool `json:"enabled"`
		} `json:"localEngines"`
	}
	if err := json.NewDecoder(r.Body).Decode(&updates); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	cfg := h.d.Reg.Config()
	portChanged := false
	serverChanged := false
	if updates.Port != nil {
		newPort := *updates.Port
		if newPort < 1 || newPort > 65535 {
			apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("invalid port number: %d", newPort))
			return
		}
		if newPort != cfg.Port {
			if err := apibase.CheckPortAvailable(newPort); err != nil {
				apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("port %d is not available: %v", newPort, err))
				return
			}
			portChanged = true
		}
		cfg.Port = newPort
	}

	if updates.ImageSaveDir != nil {
		cfg.ImageSaveDir = *updates.ImageSaveDir
	}
	if updates.DocDir != nil {
		cfg.DocDir = *updates.DocDir
	}
	if updates.MusicDir != nil {
		proposed := *updates.MusicDir
		if proposed != "" {
			configDir := filepath.Dir(h.d.ConfigPath)
			resolved := config.ResolveMusicDir(proposed, configDir)
			// Must stay within configDir (or its Musics default) to prevent write-to-root.
			allowedRoot, err := filepath.Abs(configDir)
			if err != nil {
				apibase.WriteAPIError(w, http.StatusInternalServerError, "resolve config dir failed")
				return
			}
			if _, err := fsutil.PathGuard(allowedRoot, resolved); err != nil {
				apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("musicDir must be inside config directory: %v", err))
				return
			}
		}
		cfg.MusicDir = proposed
	}
	if updates.StoryDir != nil {
		proposed := *updates.StoryDir
		if proposed != "" {
			configDir := filepath.Dir(h.d.ConfigPath)
			resolved := config.ResolveStoryDir(proposed, configDir)
			allowedRoot, err := filepath.Abs(configDir)
			if err != nil {
				apibase.WriteAPIError(w, http.StatusInternalServerError, "resolve config dir failed")
				return
			}
			if _, err := fsutil.PathGuard(allowedRoot, resolved); err != nil {
				apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("storyDir must be inside config directory: %v", err))
				return
			}
		}
		cfg.StoryDir = proposed
	}
	if updates.Rotation != nil {
		applyRotationUpdates(&cfg, updates.Rotation)
	}
	if updates.EnablePlayground != nil {
		cfg.EnablePlayground = *updates.EnablePlayground
	}
	if updates.QuickSlotOnly != nil {
		cfg.QuickSlotOnly = *updates.QuickSlotOnly
	}
	if updates.DebugMode != nil {
		h.d.DebugMode.Store(*updates.DebugMode)
	}
	if updates.Trace != nil {
		if updates.Trace.Enabled != nil {
			cfg.Trace.Enabled = *updates.Trace.Enabled
		}
		if updates.Trace.RetainDays != nil {
			cfg.Trace.RetainDays = *updates.Trace.RetainDays
		}
		if updates.Trace.MaxDiskMB != nil {
			cfg.Trace.MaxDiskMB = *updates.Trace.MaxDiskMB
		}
		if updates.Trace.LogDir != nil {
			cfg.Trace.LogDir = *updates.Trace.LogDir
		}
		if updates.Trace.RedactSensitive != nil {
			v := *updates.Trace.RedactSensitive
			cfg.Trace.RedactSensitive = &v
		}
	}
	if updates.Security != nil {
		if updates.Security.PasswordEnabled != nil && *updates.Security.PasswordEnabled {
			if updates.Security.Password == "" && cfg.Security.PasswordEncrypted == "" {
				apibase.WriteAPIError(w, http.StatusBadRequest, "cannot enable password protection without setting a password")
				return
			}
			cfg.Security.PasswordEnabled = true
		} else if updates.Security.PasswordEnabled != nil && !*updates.Security.PasswordEnabled {
			cfg.Security.PasswordEnabled = false
			cfg.Security.PasswordEncrypted = ""
			cfg.Security.EncryptionKey = ""
		}
		if updates.Security.Password != "" {
			key, err := config.GenerateKey()
			if err != nil {
				apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to generate encryption key")
				return
			}
			encrypted, err := config.Encrypt(key, updates.Security.Password)
			if err != nil {
				apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to encrypt password")
				return
			}
			cfg.Security.EncryptionKey = key
			cfg.Security.PasswordEncrypted = encrypted
			cfg.Security.PasswordEnabled = true
		}
	}
	if updates.Proxy != nil {
		if err := validateProxyConfig(*updates.Proxy); err != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		// P1-06b: proxy PATCH is partial-merge (per-key) so unrelated proxy fields aren't wiped
		merged := cfg.Proxy
		// Use JSON merge via map: marshal both and merge keys
		{
			b1, _ := json.Marshal(merged)
			b2, _ := json.Marshal(*updates.Proxy)
			var m1, m2 map[string]any
			_ = json.Unmarshal(b1, &m1)
			_ = json.Unmarshal(b2, &m2)
			for k, v := range m2 {
				if v != nil {
					m1[k] = v
				}
			}
			bb, _ := json.Marshal(m1)
			_ = json.Unmarshal(bb, &merged)
		}
		cfg.Proxy = merged
	}
	if updates.Server != nil {
		cfg.Server = *updates.Server
		config.FinalizeServerConfig(&cfg.Server)
		serverChanged = true
	}
	if updates.Download != nil {
		if updates.Download.YtDlpPath != nil {
			if *updates.Download.YtDlpPath != "" {
				if _, err := procutil.ValidateExecutable(*updates.Download.YtDlpPath); err != nil {
					apibase.WriteAPIError(w, http.StatusBadRequest, "invalid ytDlpPath: "+err.Error())
					return
				}
			}
			cfg.Download.YtDlpPath = *updates.Download.YtDlpPath
		}
		if updates.Download.FfmpegPath != nil {
			if *updates.Download.FfmpegPath != "" {
				if _, err := procutil.ValidateExecutable(*updates.Download.FfmpegPath); err != nil {
					apibase.WriteAPIError(w, http.StatusBadRequest, "invalid ffmpegPath: "+err.Error())
					return
				}
			}
			cfg.Download.FfmpegPath = *updates.Download.FfmpegPath
		}
		if updates.Download.DefaultDir != nil {
			cfg.Download.DefaultDir = *updates.Download.DefaultDir
		}
		if updates.Download.UseProxy != nil {
			cfg.Download.UseProxy = *updates.Download.UseProxy
		}
		if updates.Download.BrowserCookies != nil {
			cfg.Download.BrowserCookies = *updates.Download.BrowserCookies
		}
		if updates.Download.CookiesPath != nil {
			cfg.Download.CookiesPath = *updates.Download.CookiesPath
		}
		if updates.Download.ConcurrentFragments != nil {
			cfg.Download.ConcurrentFragments = *updates.Download.ConcurrentFragments
		}
		if updates.Download.MaxConcurrent != nil {
			cfg.Download.MaxConcurrent = *updates.Download.MaxConcurrent
		}
	}

	// Shortcuts: replace the entire overrides map. The frontend always
	// sends the full current set of overrides (possibly {}) so we don't
	// need to merge — a direct assignment drops any override the user
	// just reset to default. A nil map here is normalized to {} by
	// finalizeConfig on the next Load, but we set it explicitly so the
	// in-memory cfg is consistent immediately.
	if updates.Shortcuts != nil {
		cfg.Shortcuts = *updates.Shortcuts
		if cfg.Shortcuts == nil {
			cfg.Shortcuts = config.ShortcutsConfig{}
		}
	}

	if updates.AnySearch != nil {
		if updates.AnySearch.APIKey != nil {
			cfg.AnySearch.APIKey = *updates.AnySearch.APIKey
		}
		if updates.AnySearch.MaxResults != nil {
			cfg.AnySearch.MaxResults = *updates.AnySearch.MaxResults
		}
	}
	if updates.Theme != nil {
		applyThemeUpdates(&cfg, updates.Theme)
	}
	if updates.Archive != nil {
		applyArchiveUpdates(&cfg, updates.Archive)
	}
	if updates.Assistant != nil {
		applyAssistantUpdates(&cfg, updates.Assistant)
	}
	if updates.Pet != nil {
		applyPetUpdates(&cfg, updates.Pet)
	}
	if updates.GalleryExclude != nil {
		if err := validateGalleryExcludePatch(updates.GalleryExclude); err != nil {
			apibase.WriteAPIError(w, http.StatusBadRequest, err.Error())
			return
		}
		applyGalleryExcludeUpdates(&cfg, updates.GalleryExclude)
	}
	if updates.ImageSaveDir != nil {
		cfg.ImageSaveDir = *updates.ImageSaveDir
	}
	if updates.DocDir != nil {
		cfg.DocDir = *updates.DocDir
	}
	if updates.GamesDir != nil {
		oldResolved := config.ResolveGamesDir(cfg.GamesDir, filepath.Dir(h.d.ConfigPath))
		newResolved := config.ResolveGamesDir(*updates.GamesDir, filepath.Dir(h.d.ConfigPath))
		if oldResolved != newResolved {
			// Ensure target directory exists
			if err := os.MkdirAll(newResolved, 0755); err != nil {
				h.d.Logger.Warn("gamesDir: failed to create target %s: %v", newResolved, err)
			} else if oldResolved != "" {
				// Move content from old to new if old exists and is not empty
				if entries, err := os.ReadDir(oldResolved); err == nil && len(entries) > 0 {
					for _, e := range entries {
						srcPath := filepath.Join(oldResolved, e.Name())
						dstPath := filepath.Join(newResolved, e.Name())
						if _, err := os.Stat(dstPath); err == nil {
							continue // skip existing, never overwrite
						}
						if err := os.Rename(srcPath, dstPath); err != nil {
							// Cross-device fallback: copy + remove
							if copyErr := copyGameDirFallback(srcPath, dstPath); copyErr != nil {
								h.d.Logger.Warn("gamesDir: failed to move %s -> %s: %v (copy: %v)", srcPath, dstPath, err, copyErr)
							} else {
								os.RemoveAll(srcPath)
							}
						}
					}
					// Remove old dir if now empty
					if remaining, err := os.ReadDir(oldResolved); err == nil && len(remaining) == 0 {
						os.Remove(oldResolved)
					}
				}
			}
			// Seed new dir if empty (e.g. switching to a fresh disk path)
			if entries, err := os.ReadDir(newResolved); err == nil && len(entries) == 0 {
				if _, err := games.SeedFromEmbedded(newResolved, func(f string, a ...any) { h.d.Logger.Warn(f, a...) }); err != nil {
					h.d.Logger.Warn("gamesDir: seed failed for %s: %v", newResolved, err)
				}
			}
		}
		cfg.GamesDir = *updates.GamesDir
	}

	// Harness（AI 友好可用性管理端口）设置。token 只接受写入（设置后仅
	// 回显 hasToken 布尔）；空字符串 = 清除 token。port 变更走与主端口
	// 相同的重启路径（RestartFn），harness 路由随主服务 handler 复用。
	harnessChanged := false
	if updates.Harness != nil {
		if updates.Harness.Port != nil {
			p := *updates.Harness.Port
			if p < 0 || p > 65535 {
				apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("invalid harness port: %d", p))
				return
			}
			cfg.Harness.Port = p
			harnessChanged = true
		}
		if updates.Harness.Token != nil {
			cfg.Harness.Token = *updates.Harness.Token
			harnessChanged = true
		}
		if updates.Harness.ReadOnly != nil {
			cfg.Harness.ReadOnly = *updates.Harness.ReadOnly
			harnessChanged = true
		}
		if updates.Harness.MaxInvokeBodyMB != nil {
			v := *updates.Harness.MaxInvokeBodyMB
			if v < 1 || v > 64 {
				apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("invalid harness.maxInvokeBodyMB: %d (1-64)", v))
				return
			}
			cfg.Harness.MaxInvokeBodyMB = v
			harnessChanged = true
		}
		if updates.Harness.MaxConcurrency != nil {
			v := *updates.Harness.MaxConcurrency
			if v < 1 || v > 64 {
				apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("invalid harness.maxConcurrency: %d (1-64)", v))
				return
			}
			cfg.Harness.MaxConcurrency = v
			harnessChanged = true
		}
		if updates.Harness.StreamTimeoutSec != nil {
			v := *updates.Harness.StreamTimeoutSec
			if v < 1 || v > 300 {
				apibase.WriteAPIError(w, http.StatusBadRequest, fmt.Sprintf("invalid harness.streamTimeoutSec: %d (1-300)", v))
				return
			}
			cfg.Harness.StreamTimeoutSec = v
			harnessChanged = true
		}
	}

	localEnginesChanged := false
	if updates.LocalEngines != nil && updates.LocalEngines.Enabled != nil {
		cfg.LocalEngines.Enabled = *updates.LocalEngines.Enabled
		localEnginesChanged = true
	}

	if err := h.d.SaveConfigAndReload(&cfg); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to save config")
		return
	}
	h.convergeRuntime(cfg)
	// 把合并后的 harness 配置推给运行中的 Harness Service（token/readOnly/
	// 限流热生效；port 变更由 applyHarnessConfig 起停次级服务）。
	if harnessChanged && h.d.HarnessFn != nil {
		h.d.HarnessFn(cfg.Harness)
	}
	if localEnginesChanged && h.d.LocalEnginesFn != nil {
		h.d.LocalEnginesFn(cfg.LocalEngines)
	}
	// If password protection was just enabled or a new password was set,
	// issue a session token (with its bound CSRF token) to the current client
	// so it stays authenticated. Without this, enabling password protection
	// would immediately lock out the current session (AuthMiddleware
	// activates on Reload), making the subsequent "save password" request
	// fail with 401. The new CSRF token is returned so the UI can replace the
	// one bound to the old (now cleared) session.
	newCSRFToken := ""
	if updates.Security != nil {
		justEnabled := updates.Security.PasswordEnabled != nil && *updates.Security.PasswordEnabled
		passwordSet := updates.Security.Password != ""
		passwordChanged := justEnabled || passwordSet
		if passwordChanged {
			auth.SessionStore.ClearAll()
			if token, csrf, err := auth.SessionStore.NewSession(r.RemoteAddr); err == nil {
				newCSRFToken = csrf
				auth.SetSessionCookie(w, token)
			}
		}
	}

	if portChanged && h.d.RestartFn != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"restart":   true,
			"port":      cfg.Port,
			"csrfToken": newCSRFToken,
		})
		newAddr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
		go func() {
			time.Sleep(300 * time.Millisecond)
			h.d.RestartFn(newAddr)
		}()
		return
	}

	if serverChanged && !portChanged && h.d.RestartFn != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"restart":   true,
			"port":      cfg.Port,
			"csrfToken": newCSRFToken,
		})
		newAddr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
		go func() {
			time.Sleep(300 * time.Millisecond)
			h.d.RestartFn(newAddr)
		}()
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "csrfToken": newCSRFToken})
}

// rotationPatch carries the presence-aware rotation fields accepted by the
// settings PATCH endpoint. Pointer fields distinguish "field not sent" from
// "zero value", so a partial update can never wipe RotationConfig fields the
// frontend does not manage (StatePersist / StatePath are runtime-managed by
// the app and must survive any rotation PATCH).
type rotationPatch struct {
	Strategy      *string `json:"strategy"`
	StickyLimit   *int    `json:"stickyLimit"`
	MaxRetries    *int    `json:"maxRetries"`
	RetryDelaySec *int    `json:"retryDelaySec"`
	BackoffMaxSec *int    `json:"backoffMaxSec"`
}

// harnessPatch carries the presence-aware harness fields accepted by the
// settings PATCH endpoint. Pointer fields distinguish "field not sent" from
// "zero value". Token 为空字符串 = 清除；写入后 GET 仅回显 hasToken 布尔。
type harnessPatch struct {
	Port             *int    `json:"port"`
	Token            *string `json:"token"`
	ReadOnly         *bool   `json:"readOnly"`
	MaxInvokeBodyMB  *int    `json:"maxInvokeBodyMB"`
	MaxConcurrency   *int    `json:"maxConcurrency"`
	StreamTimeoutSec *int    `json:"streamTimeoutSec"`
}

// applyRotationUpdates merges the presence-aware patch into cfg.Rotation.
// Fields absent from the patch (nil pointer) are left untouched.
func applyRotationUpdates(cfg *config.Config, patch *rotationPatch) {
	if patch == nil {
		return
	}
	if patch.Strategy != nil {
		cfg.Rotation.Strategy = *patch.Strategy
	}
	if patch.StickyLimit != nil {
		cfg.Rotation.StickyLimit = *patch.StickyLimit
	}
	if patch.MaxRetries != nil {
		cfg.Rotation.MaxRetries = *patch.MaxRetries
	}
	if patch.RetryDelaySec != nil {
		cfg.Rotation.RetryDelaySec = *patch.RetryDelaySec
	}
	if patch.BackoffMaxSec != nil {
		cfg.Rotation.BackoffMaxSec = *patch.BackoffMaxSec
	}
}

// pushDownloadSettings pushes the current download runtime settings to the
// download manager, so active and future downloads pick up the latest config
// without an app restart.
func (h *Handler) pushDownloadSettings(cfg config.Config) {
	if h.d.DownloadMgr == nil {
		return
	}

	h.d.DownloadMgr.UpdateSettings(download.RuntimeSettings{
		DownloadDir:         cfg.Download.DefaultDir,
		YtDlpPath:           cfg.Download.YtDlpPath,
		FfmpegPath:          cfg.Download.FfmpegPath,
		ConcurrentFragments: cfg.Download.ConcurrentFragments,
		MaxConcurrent:       cfg.Download.MaxConcurrent,
		Proxy:               config.ResolveDownloadProxy(&cfg),
		BrowserCookies:      cfg.Download.BrowserCookies,
		CookiesPath:         cfg.Download.CookiesPath,
	})
}

// convergeRuntime pushes the given config into every runtime component so
// disk config, in-memory registry, live runtime state and the API GET
// response all agree. It is the single convergence point shared by the
// settings PATCH handler and POST /api/reload — a config change must never
// reach only one of them (E-1: reload full propagation).
func (h *Handler) redactSensitiveEnabled(cfg config.Config) bool {
	if h.d.RedactSensitive != nil {
		return h.d.RedactSensitive.Load()
	}
	return cfg.Trace.ShouldRedactSensitive()
}

func (h *Handler) convergeRuntime(cfg config.Config) {
	h.d.QuickSlotOnly.Store(cfg.QuickSlotOnly)
	h.d.LogRequests.Store(cfg.Trace.Enabled)
	if h.d.RedactSensitive != nil {
		h.d.RedactSensitive.Store(cfg.Trace.ShouldRedactSensitive())
	}
	if h.d.ProxyHandler != nil {
		h.d.ProxyHandler.SetRequestLogDir(config.ResolveTraceDir(cfg.Trace.LogDir, filepath.Dir(h.d.ConfigPath)))
	}
	if err := validateProxyConfig(cfg.Proxy); err != nil {
		// The PATCH path validates before saving and the reload path validates
		// before applying; reaching here with an invalid proxy means the
		// config was already applied. Keep the runtime consistent with the
		// invalid value being refused by disabling proxying instead of
		// silently diverging from disk.
		h.d.Logger.Warn("settings: invalid proxy config in effect (%v); proxy runtime disabled", err)
	} else {
		if err := h.d.ProxyHandler.SetProxy(cfg.Proxy.Enabled, cfg.Proxy.Host, cfg.Proxy.Port); err != nil {
			h.d.Logger.Warn("settings: failed to apply proxy runtime settings: %v", err)
		}
	}
	if h.d.ServerCfgFn != nil {
		h.d.ServerCfgFn(cfg.Server)
	}
	if h.d.UpstreamTimeoutFn != nil {
		h.d.UpstreamTimeoutFn(cfg.Server.UpstreamTimeoutSec)
	}
	h.d.Selector.UpdateSettings(cfg.Rotation)
	h.pushDownloadSettings(cfg)
	if h.d.ArchiveSettingsFn != nil {
		h.d.ArchiveSettingsFn(cfg.Archive)
	}
	if h.d.PetSettingsFn != nil {
		h.d.PetSettingsFn(cfg.Pet)
	}
	// Systray global hotkeys follow the shortcuts overrides. convergeRuntime
	// is the single convergence point for settings PATCH and POST /api/reload
	// (E-1), so rebinding a hotkey takes effect without an app restart. The
	// hotkey package ignores non-systray action IDs.
	hotkey.SetBindings(cfg.Shortcuts)
}

// applyThemeUpdates merges the non-empty theme fields from a settings PATCH.
// Empty fields are treated as absent so partial updates preserve existing
// mode variants and style preferences.
func applyThemeUpdates(cfg *config.Config, patch *config.ThemeConfig) {
	if patch == nil {
		return
	}
	if patch.DarkVariant != "" {
		cfg.Theme.DarkVariant = patch.DarkVariant
	}
	if patch.LightVariant != "" {
		cfg.Theme.LightVariant = patch.LightVariant
	}
	if patch.Style != "" {
		cfg.Theme.Style = patch.Style
	}
}

// archivePatch carries the presence-aware archive fields accepted by the
// settings PATCH endpoint. Pointer fields distinguish "field not sent" from
// "explicitly cleared", so a partial update can never wipe fields the
// frontend does not manage, while an empty string is honored as an explicit
// clear back to environment/PATH tool resolution.
type archivePatch struct {
	SevenZipPath *string `json:"sevenZipPath"`
	RarPath      *string `json:"rarPath"`
	TempDir      *string `json:"tempDir"`
}

func applyArchiveUpdates(cfg *config.Config, patch *archivePatch) {
	if patch == nil {
		return
	}
	if patch.SevenZipPath != nil {
		cfg.Archive.SevenZipPath = *patch.SevenZipPath
	}
	if patch.RarPath != nil {
		cfg.Archive.RarPath = *patch.RarPath
	}
	if patch.TempDir != nil {
		cfg.Archive.TempDir = *patch.TempDir
	}
}

// galleryExcludePatch carries the presence-aware Gallery exclude settings
// accepted by PATCH /api/settings so toggling enabled never wipes scope/count.
type galleryExcludePatch struct {
	Enabled *bool   `json:"enabled"`
	Scope   *string `json:"scope"`
	Count   *int    `json:"count"`
}

func validateGalleryExcludePatch(patch *galleryExcludePatch) error {
	if patch == nil {
		return nil
	}
	if patch.Scope != nil {
		s := strings.ToLower(strings.TrimSpace(*patch.Scope))
		switch s {
		case config.GalleryExcludeScopeAll, config.GalleryExcludeScopeHead, config.GalleryExcludeScopeTail:
		default:
			return fmt.Errorf("invalid galleryExclude.scope: %q (must be all, head, or tail)", *patch.Scope)
		}
	}
	if patch.Count != nil {
		if *patch.Count < 1 || *patch.Count > 100000 {
			return fmt.Errorf("invalid galleryExclude.count: %d (must be between 1 and 100000)", *patch.Count)
		}
	}
	return nil
}

func applyGalleryExcludeUpdates(cfg *config.Config, patch *galleryExcludePatch) {
	if patch == nil {
		return
	}
	if patch.Enabled != nil {
		cfg.GalleryExclude.Enabled = *patch.Enabled
	}
	if patch.Scope != nil {
		cfg.GalleryExclude.Scope = strings.ToLower(strings.TrimSpace(*patch.Scope))
	}
	if patch.Count != nil {
		cfg.GalleryExclude.Count = *patch.Count
	}
	config.FinalizeGalleryExcludeConfig(&cfg.GalleryExclude)
}

// assistantPatch is a presence-aware partial update for AssistantConfig.
type assistantPatch struct {
	ExposureStrategy *string                   `json:"exposureStrategy"`
	ApprovalPolicy   *string                   `json:"approvalPolicy"`
	MaxSteps         *int                      `json:"maxSteps"`
	Actions          *[]config.AssistantAction `json:"actions"`
	Presets          *[]config.AssistantPreset `json:"presets"`
}

func applyAssistantUpdates(cfg *config.Config, patch *assistantPatch) {
	if patch == nil {
		return
	}
	if patch.ExposureStrategy != nil {
		cfg.Assistant.ExposureStrategy = strings.TrimSpace(*patch.ExposureStrategy)
	}
	if patch.ApprovalPolicy != nil {
		cfg.Assistant.ApprovalPolicy = strings.TrimSpace(*patch.ApprovalPolicy)
	}
	if patch.MaxSteps != nil && *patch.MaxSteps >= 0 {
		cfg.Assistant.MaxSteps = *patch.MaxSteps
	}
	if patch.Actions != nil {
		cfg.Assistant.Actions = *patch.Actions
	}
	if patch.Presets != nil {
		cfg.Assistant.Presets = *patch.Presets
	}
}

// petPatch is a presence-aware partial update for PetConfig so partial PATCHes
// never wipe CustomPets or unrelated fields.
type petPatch struct {
	Enabled       *bool             `json:"enabled"`
	Visible       *bool             `json:"visible"`
	OutsideWindow *bool             `json:"outsideWindow"`
	PetID         *string           `json:"petId"`
	Size          *int              `json:"size"`
	Anchor        *config.PetAnchor `json:"anchor"`
	ClearAnchor   *bool             `json:"clearAnchor"`
}

func applyPetUpdates(cfg *config.Config, patch *petPatch) {
	if patch == nil {
		return
	}
	if patch.Enabled != nil {
		cfg.Pet.Enabled = *patch.Enabled
	}
	if patch.Visible != nil {
		v := *patch.Visible
		cfg.Pet.Visible = &v
	}
	if patch.OutsideWindow != nil {
		cfg.Pet.OutsideWindow = *patch.OutsideWindow
	}
	if patch.PetID != nil {
		cfg.Pet.PetID = strings.TrimSpace(*patch.PetID)
	}
	if patch.Size != nil {
		cfg.Pet.Size = *patch.Size
	}
	if patch.ClearAnchor != nil && *patch.ClearAnchor {
		cfg.Pet.Anchor = nil
	} else if patch.Anchor != nil {
		a := *patch.Anchor
		cfg.Pet.Anchor = &a
	}
	config.FinalizePetConfig(&cfg.Pet)
}

// validateProxyConfig checks that the proxy host and port are well-formed when
// proxying is enabled. Port must be a numeric value in [1,65535].
func validateProxyConfig(p config.ProxyConfig) error {
	if !p.Enabled {
		return nil
	}
	host := strings.TrimSpace(p.Host)
	port := strings.TrimSpace(p.Port)
	if host == "" {
		return fmt.Errorf("proxy host is required")
	}
	if port == "" {
		return fmt.Errorf("proxy port is required")
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("proxy port must be a number between 1 and 65535")
	}
	return nil
}

// copyGameDirFallback recursively copies src to dst (file or directory).
func copyGameDirFallback(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		dir := filepath.Dir(dst)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0644)
	}
	if err := os.MkdirAll(dst, 0755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyGameDirFallback(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) reload(w http.ResponseWriter, r *http.Request) {
	cfg, err := config.Load(h.d.ConfigPath)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "failed to reload config")
		return
	}
	// Validate the parts that can be refused before applying anything, so a
	// bad file cannot leave the registry reloaded but the runtime divergent.
	if err := validateProxyConfig(cfg.Proxy); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "invalid proxy config in file: "+err.Error())
		return
	}
	h.d.Reg.Reload(cfg)
	// Same convergence function as the settings PATCH: proxy, trace dir and
	// logging flag, server timeouts, rotation settings, download manager and
	// archive runner all follow the reloaded config (E-1).
	h.convergeRuntime(*cfg)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (h *Handler) handleShutdown(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	// Trigger shutdown after a short delay so the response is flushed.
	go func() {
		time.Sleep(100 * time.Millisecond)
		h.d.Shutdown()
	}()
}
