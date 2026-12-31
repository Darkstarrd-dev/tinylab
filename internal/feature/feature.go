// Package feature declares TinyLab's compile-time feature surface as a
// single honest manifest: what each feature is, what it depends on, which
// static assets it owns, and whether its code is actually compiled into this
// binary.
//
// # Status (P5 boundary, docs/archive_compatibility_plan.md §11)
//
// This package is the registrar/asset-manifest half of the P5 "feature tags
// and build profiles" work. It does NOT claim pruning that does not exist:
//
//   - No `feature_*` build tags exist yet. Every feature package (gallery,
//     download, mediaedit, filetransfer, textreview, archive, archivetool,
//     api/*) compiles unconditionally today, so every feature is registered
//     compiled by default. The ONLY genuinely tag-gated surface today is the
//     `playground` static embed (web/embed_playground.go), and its real
//     compiled state is reported here via SetCompiled(Playground, ...) from
//     internal/api/router.go.
//
//   - Route registration (internal/api/router.go) and component construction
//     (internal/app/app.go) consult Enabled() so the manifest is the single
//     drop point when feature_* tags land. Default builds keep every feature
//     enabled, so wiring this manifest in changes no observable behavior.
//
// # What is still missing (exact P5 blockers)
//
//  1. feature_* build tags + stub files per package (plan §11.2 table).
//  2. Tagging the packages themselves (internal/gallery, internal/download,
//     internal/mediaedit, internal/filetransfer, internal/textreview,
//     internal/archive, internal/archivetool, internal/api/*) so imports in
//     router.go/app.go become conditional.
//  3. Per-feature go:embed (web/embed.go currently embeds all:static) and
//     index.html/index-nopg.html script-list generation from this manifest
//     (the pages still load every script unconditionally).
//  4. build.ps1/build_mac.ps1 `-Features` parameters (must wait until the
//     tags exist — a script flag without real tags would falsely claim
//     pruning).
//
// Until those land, "feature disabled" only exists as a manifest-level
// declaration for future wiring; it is not yet a real binary state.
package feature

import "sync"

// ID names one compile-time feature. The set mirrors plan §11.2 (plus core,
// which is never pruned).
type ID string

const (
	// Core is the proxy/config/registry/rotation/usage management surface
	// (Monitor/Settings/Console). It is the unconditional base of every build.
	Core ID = "core"

	// Playground is the playground SPA (chat/image/autochat/director/search)
	// plus its attached backends (comfyui proxy, image batch, anysearch). Its
	// static assets (web/playground/static-pg) are embedded only with the
	// `playground` build tag; the Go backends it calls compile unconditionally
	// today (see P5 blocker 2).
	Playground ID = "playground"

	// Download is the yt-dlp download manager, /api/downloads and UI
	// (web/static/download.js).
	Download ID = "download"

	// Archive is ArchiveCore: internal/archive contracts + ZIP adapter +
	// TempStore + /api/archive HTTP surface + web/static/media-bridge.js.
	Archive ID = "archive"

	// ArchiveExternal is the 7z/RAR external-tool layer (internal/archivetool,
	// resolver/runner/exec/parse). Requires Archive.
	ArchiveExternal ID = "archive_external"

	// Gallery is the Gallery UI/API, AI Review and MediaEdit. Requires Archive.
	Gallery ID = "gallery"

	// GIF is the standalone GIF editor page (web/static/gif-editor.js +
	// vendor/gif.js + vendor/gifuct-js). Requires Archive (PNG/archive export
	// and MediaBridge handoff).
	GIF ID = "gif"

	// Editor is the text editor + AI Text Review (editor.js + editor_textreview*).
	Editor ID = "editor"

	// FileTransfer is the temporary file transfer surface (/api/filetransfer,
	// web/static/filetransfer.js).
	FileTransfer ID = "filetransfer"
)

// StaticRoot names the embed root a feature's static assets live under.
type StaticRoot string

const (
	// RootStatic is web/static, embedded in every build (web/embed.go).
	RootStatic StaticRoot = "static"
	// RootPlaygroundPG is web/playground/static-pg, embedded only with the
	// `playground` build tag (web/embed_playground.go). Assets registered here
	// are physically absent from non-playground binaries.
	RootPlaygroundPG StaticRoot = "playground/static-pg"
)

// Feature describes one compile-time feature: identity, dependencies, owned
// static assets, and whether its code is actually compiled into this binary.
type Feature struct {
	ID          ID
	Name        string
	Description string
	// DependsOn lists features that must be enabled for this feature to be
	// usable (plan §11.2 dependency table). Disabling a dependency propagates:
	// Enabled() reports false for every dependent.
	DependsOn []ID
	// StaticRoot is where StaticFiles live (see StaticRoot constants).
	StaticRoot StaticRoot
	// StaticFiles is the feature-owned asset list relative to StaticRoot
	// (scripts referenced by index.html/index-nopg.html or the static file
	// routes). It is the manifest the router consults instead of a hard-coded
	// list.
	StaticFiles []string

	// compiled is the honest compiled flag: true means the feature's code and
	// assets are actually in this binary. Defaults to true at registration
	// (correct today — no feature_* tags exist); SetCompiled overrides it for
	// surfaces with a real build signal (playground embed).
	compiled bool
}

var (
	mu       sync.RWMutex
	features = map[ID]*Feature{}
	order    []ID // registration order, for deterministic iteration
	defaults sync.Once
)

// registerDefaults registers the standard feature set in dependency order.
// The order fixes iteration order for All()/Assets().
func registerDefaults() {
	register(Feature{
		ID: Core, Name: "Core",
		Description: "Proxy/Config/Registry/Rotation/Usage + Monitor/Settings management surface. Never pruned.",
		StaticRoot:  RootStatic,
		StaticFiles: []string{
			"api.js", "app.js", "auth.js", "combos.js", "console.js", "core-util.js",
			"fs-api.js", "headerStats.js", "i18n.js", "info_common.js", "md-render.js",
			"jethub.js", "style-jethub.css", "raccoon-qr.js", "free-hub-login.html",
			"free-hub-loomy-login.html",
			"monitor/monitor.js", "monitor/monitor_io.js", "monitor/monitor_modal.js",
			"monitor/monitor_quota.js", "monitor/monitor_recent.js", "monitor/monitor_state.js",
			"providers.js", "providers-detail.js", "providers-keys.js", "providers-models.js", "quickslots.js",
			"pet-kit/pet-runtime.js", "pet-kit/actor-world.js", "pet-kit/render2d.js", "pet-kit/ai-brain.js", "pet-kit/input-core.js", "pet-kit/combat-core.js", "pet-kit/index.js",
			"style-fighter-lab.css", "demo-fighter-lab-pack.js", "demo-fighter-lab-editor.js", "demo-fighter-lab.js",
			"pet/pet-engine.js", "pet/pet-social-host.js", "pet/pet-overlay.js",
			"pet/builtin/neko-ojousama/pet.json",
			"pet/builtin/neko-ojousama/spritesheet.webp",
			"pet/builtin/neko-ojousama/sheets/locomotion.webp",
			"pet/builtin/neko-ojousama/sheets/social.webp",
			"pet/builtin/neko-ojousama/sheets/combat.webp",
			"settings/settings.js", "settings/settings_modal.js", "settings/settings_pet.js", "settings/settings_shortcuts.js",
			"settings/settings_trace.js", "shortcuts.js", "shortcut-hints.js", "style-shortcut-hints.css", "theme.js",
		},
	})
	register(Feature{
		ID: Playground, Name: "Playground",
		Description: "Playground SPA + attached backends (comfyui proxy, image batch, anysearch). Static assets only with the playground build tag.",
		StaticRoot:  RootPlaygroundPG,
		StaticFiles: []string{
			"playground/playground.js",
			"playground/pg-core.js", "playground/pg-state.js", "playground/pg-markdown.js",
			"playground/pg-request.js", "playground/pg-stream.js", "playground/pg-comfyui.js", "playground/pg-image-model.js", "playground/pg-image-tasks.js", "playground/pg-image-inspire.js", "playground/pg-image-batch.js", "playground/pg-autochat.js",
			"playground/pg-render.js", "playground/pg-ui-params.js", "playground/pg-presets.js", "playground/pg-ui-reqleft.js", "playground/pg-ui-events.js", "playground/pg-ui.js", "playground/pg-modal.js", "playground/pg-lifecycle.js",
			"playground/pg-setup.js", "playground/pg-director.js", "playground/pg-search.js",
		},
	})
	register(Feature{
		ID: Download, Name: "Download",
		Description: "yt-dlp download manager, /api/downloads and web/static/download.js.",
		StaticRoot:  RootStatic,
		StaticFiles: []string{"download.js", "download-settings.js", "download-sse.js", "download-detail.js", "download-list.js"},
	})
	register(Feature{
		ID: Archive, Name: "Archive",
		Description: "ArchiveCore (ZIP read/write + TempStore) + /api/archive HTTP surface + MediaBridge asset registry.",
		StaticRoot:  RootStatic,
		StaticFiles: []string{"media-bridge.js"},
	})
	register(Feature{
		ID: ArchiveExternal, Name: "ArchiveExternal",
		Description: "7z/RAR external-tool layer (internal/archivetool: resolver/runner/exec/parse).",
		DependsOn:   []ID{Archive},
	})
	register(Feature{
		ID: Gallery, Name: "Gallery",
		Description: "Gallery UI/API, AI Review and MediaEdit (web/playground/static-pg/gallery*.js).",
		DependsOn:   []ID{Archive},
		StaticRoot:  RootPlaygroundPG,
		StaticFiles: []string{
			"gallery/gallery-state.js", "gallery/gallery-io.js", "gallery/gallery-layout.js",
			"gallery/gallery-tree.js", "gallery/gallery-exclude.js", "gallery/gallery-review.js", "gallery/gallery-video.js", "gallery/gallery-fullscreen.js",
			"gallery/gallery-meta.js", "gallery/gallery-edit.js", "gallery/gallery-edit-operations.js", "gallery/gallery-edit-batch.js", "gallery/gallery.js",
		},
	})
	register(Feature{
		ID: GIF, Name: "GIF",
		Description: "Standalone GIF editor page (web/static/gif-editor*.js + gif.js/gifuct-js vendors).",
		DependsOn:   []ID{Archive},
		StaticRoot:  RootStatic,
		// Script load order in index.html/index-nopg.html: gif.js ->
		// gifuct-js -> state -> import -> timeline -> playback -> export ->
		// gif-editor.js. gif.worker.js is not a <script> tag but the
		// runtime workerScript of gif.js (GIF_WORKER_URL), served same-origin.
		StaticFiles: []string{
			"vendor/gif.js/gif.js",
			"vendor/gif.js/gif.worker.js",
			"vendor/gifuct-js/gifuct-js.js",
			"gif-editor/gif-editor-state.js",
			"gif-editor/gif-editor-import.js",
			"gif-editor/gif-editor-timeline.js",
			"gif-editor/gif-editor-playback.js",
			"gif-editor/gif-editor-export.js",
			"gif-editor/gif-editor.js",
		},
	})
	register(Feature{
		ID: Editor, Name: "Editor",
		Description: "Text editor + AI Text Review (editor-state/workspace/commands/markdown/layout/editor/editor-shell + editor-logs + editor_textreview*).",
		StaticRoot:  RootStatic,
		StaticFiles: []string{
			// Utility Editor vendor dependencies (load order: markdown-it -> Prism -> diff-match-patch -> Turndown -> DOMPurify).
			"vendor/utility-editor/markdown-it/markdown-it.min.js",
			"vendor/utility-editor/prism/prism.js",
			"vendor/utility-editor/diff-match-patch/diff-match-patch.js",
			"vendor/utility-editor/turndown/turndown.js",
			"vendor/utility-editor/dompurify/purify.min.js",
			// Utility Editor modules (state -> workspace -> commands -> markdown -> layout -> editor -> shell -> logs).
			"utility/editor/editor-state.js", "utility/editor/editor_workspace.js", "utility/editor/editor_commands.js",
			"utility/editor/editor_markdown.js", "utility/editor/editor_layout.js", "utility/editor/editor_diff_core.js",
			"utility/editor/editor_shell.js", "utility/editor/editor-logs.js",
			// Editor V2 (Monaco engine + modules)
			"style-editor-v2.css",
			"vendor/monaco/ed2monaco.js", "vendor/monaco/ed2monaco.css", "vendor/monaco/editor.worker.js",
			"utility/editor-v2/editor-v2-engine.js", "utility/editor-v2/editor-v2-layout.js", "utility/editor-v2/editor-v2-store.js",
			"utility/editor-v2/editor-v2-diff-core.js", "utility/editor-v2/editor-v2-diff-worker.js", "utility/editor-v2/editor-v2-diff.js",
			"utility/editor-v2/editor-v2-preview.js", "utility/editor-v2/editor-v2-extras.js", "utility/editor-v2/editor-v2-io.js",
			"utility/editor-v2/editor-v2-commands.js", "utility/editor-v2/editor-v2.js",
			// AI Text Review (load order: split/diff/state first, then steps, then entry).
			"utility/editor/editor_textreview_split.js", "utility/editor/editor_textreview_diff.js", "utility/editor/editor_textreview_state.js",
			"utility/editor/editor_textreview_step1.js", "utility/editor/editor_textreview_step2.js",
			"utility/editor/editor_textreview_step3.js", "utility/editor/editor_textreview_step4.js",
			// Story Maker modules (CSS -> shell -> pages).
			"utility/story/storymaker.css", "utility/story/storymaker.js",
			"utility/story/story-home.js", "utility/story/story-m0.js",
			"utility/story/story-m2.js", "utility/story/story-m3.js",
			"utility/story/story-m4.js", "utility/story/story-m5.js",
			"utility/story/story-batch.js", "utility/story/story-rolechat.js",
			"utility/editor/editor_textreview.js", "utility/editor/review.js",
		},
	})
	register(Feature{
		ID: FileTransfer, Name: "FileTransfer",
		Description: "Temporary file transfer surface (/api/filetransfer, web/static/filetransfer.js).",
		StaticRoot:  RootStatic,
		StaticFiles: []string{"filetransfer.js"},
	})
}

// register adds one feature to the manifest. It panics on empty/duplicate IDs
// so manifest mistakes fail fast instead of silently mis-pruning later.
func register(f Feature) {
	if f.ID == "" {
		panic("feature: Register with empty ID")
	}
	mu.Lock()
	defer mu.Unlock()
	if _, dup := features[f.ID]; dup {
		panic("feature: duplicate registration of " + string(f.ID))
	}
	f.compiled = true
	cp := f
	features[f.ID] = &cp
	order = append(order, f.ID)
}

// ensureDefaults registers the standard feature set once on first use. Any
// package may Register additional features or SetCompiled existing ones before
// consulting the manifest.
func ensureDefaults() {
	defaults.Do(registerDefaults)
}

// Register adds a feature to the manifest. It panics on empty or duplicate IDs.
// Registration is additive on top of the standard set; a standard feature can
// be replaced by calling Register with the same ID (the stale registration-order
// entry is dropped so iteration stays duplicate-free).
func Register(f Feature) {
	ensureDefaults()
	mu.Lock()
	defer mu.Unlock()
	if f.ID == "" {
		panic("feature: Register with empty ID")
	}
	if _, exists := features[f.ID]; exists {
		for i, id := range order {
			if id == f.ID {
				order = append(order[:i], order[i+1:]...)
				break
			}
		}
	}
	f.compiled = true
	cp := f
	features[f.ID] = &cp
	order = append(order, f.ID)
}

// SetCompiled overrides the compiled state of a feature after registration. It
// exists for surfaces whose compilation is genuinely gated by an existing
// build signal — today only the playground static embed (web.PlaygroundCompiled,
// reported from internal/api/router.go). Disabling a feature propagates to its
// dependents via Enabled(). Setting an unknown ID is a no-op (callers should
// Get() first).
func SetCompiled(id ID, compiled bool) {
	ensureDefaults()
	mu.Lock()
	defer mu.Unlock()
	if f, ok := features[id]; ok {
		f.compiled = compiled
	}
}

// enabledLocked reports f.compiled && all dependencies enabled. Caller holds mu.
func enabledLocked(f *Feature) bool {
	if !f.compiled {
		return false
	}
	for _, dep := range f.DependsOn {
		d, ok := features[dep]
		if !ok || !enabledLocked(d) {
			return false
		}
	}
	return true
}

// Enabled reports whether the feature's code and assets are compiled into this
// binary and every dependency is enabled. In the default build every feature
// is enabled; this is the single check point the router and app wiring use so
// that adding feature_* tags later only flips manifest state.
func Enabled(id ID) bool {
	ensureDefaults()
	mu.RLock()
	defer mu.RUnlock()
	f, ok := features[id]
	if !ok {
		return false
	}
	return enabledLocked(f)
}

// Get returns a copy of the registered feature.
func Get(id ID) (Feature, bool) {
	ensureDefaults()
	mu.RLock()
	defer mu.RUnlock()
	f, ok := features[id]
	if !ok {
		return Feature{}, false
	}
	return *f, true
}

// All returns a snapshot of the manifest in registration order.
func All() []Feature {
	ensureDefaults()
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Feature, 0, len(order))
	for _, id := range order {
		out = append(out, *features[id])
	}
	return out
}

// Assets returns the static files of every enabled feature rooted at root, in
// registration order. The router uses it to derive the per-root static file
// route list instead of a hard-coded script list.
func Assets(root StaticRoot) []string {
	ensureDefaults()
	mu.RLock()
	defer mu.RUnlock()
	var out []string
	for _, id := range order {
		f := features[id]
		if f.StaticRoot != root || !enabledLocked(f) {
			continue
		}
		out = append(out, f.StaticFiles...)
	}
	return out
}
