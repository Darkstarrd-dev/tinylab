package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ResolveDownloadProxy computes the yt-dlp --proxy URL from the download
// UseProxy toggle and the global upstream proxy config. Returns "" when
// downloads should not use a proxy (UseProxy off or upstream proxy unset).
func ResolveDownloadProxy(cfg *Config) string {
	if !cfg.Download.UseProxy || cfg.Proxy.Host == "" {
		return ""
	}
	port := cfg.Proxy.Port
	if port == "" {
		return "http://" + cfg.Proxy.Host
	}
	return "http://" + cfg.Proxy.Host + ":" + port
}

// ResolveTraceDir resolves the trace log directory. An empty logDir falls
// back to {configDir}/traces; a relative path is joined with configDir; an
// absolute path is used verbatim.
func ResolveTraceDir(logDir, configDir string) string {
	if logDir == "" {
		return filepath.Join(configDir, "traces")
	}
	if filepath.IsAbs(logDir) {
		return logDir
	}
	return filepath.Join(configDir, logDir)
}

// ResolveImageSaveDir resolves the image save directory. An empty imageSaveDir
// falls back to {configDir}/imgs (or "imgs" if configDir is empty); a relative
// path is joined with configDir; an absolute path is used verbatim.
func ResolveImageSaveDir(imageSaveDir, configDir string) string {
	if imageSaveDir == "" {
		if configDir != "" {
			return filepath.Join(configDir, "imgs")
		}
		return "imgs"
	}
	if filepath.IsAbs(imageSaveDir) {
		return imageSaveDir
	}
	if configDir != "" {
		return filepath.Join(configDir, imageSaveDir)
	}
	return imageSaveDir
}

// ResolveArchiveTempDir resolves the archive private workspace directory. An
// empty tempDir falls back to {configDir}/archives; a relative path is joined
// with configDir; an absolute path is used verbatim. The caller is
// responsible for creating the directory (0700) and failing closed when it
// cannot be created (archive capability disabled, core features unaffected).
func ResolveArchiveTempDir(tempDir, configDir string) string {
	if tempDir == "" {
		if configDir != "" {
			return filepath.Join(configDir, "archives")
		}
		return "archives"
	}
	if filepath.IsAbs(tempDir) {
		return tempDir
	}
	if configDir != "" {
		return filepath.Join(configDir, tempDir)
	}
	return tempDir
}

// ResolveDocDir resolves the document directory. An empty docDir falls back to
// {configDir}/docs (or "docs" if configDir is empty); a relative path is joined
// with configDir; an absolute path is used verbatim.
func ResolveDocDir(docDir, configDir string) string {
	if docDir == "" {
		if configDir != "" {
			return filepath.Join(configDir, "docs")
		}
		return "docs"
	}
	if filepath.IsAbs(docDir) {
		return docDir
	}
	if configDir != "" {
		return filepath.Join(configDir, docDir)
	}
	return docDir
}

// ResolveGamesDir resolves the game plugins directory. An empty gamesDir
// falls back to {configDir}/games (or "games" if configDir is empty); a
// relative path is joined with configDir; an absolute path is used verbatim.
func ResolveGamesDir(gamesDir, configDir string) string {
	if gamesDir == "" {
		if configDir == "" {
			return "games"
		}
		return filepath.Join(configDir, "games")
	}
	if filepath.IsAbs(gamesDir) {
		return gamesDir
	}
	if configDir != "" {
		return filepath.Join(configDir, gamesDir)
	}
	return gamesDir
}

// ResolveMusicDir resolves the default music directory. An empty musicDir
// falls back to {configDir}/Musics (or "Musics" if configDir is empty); a
// relative path is joined with configDir; an absolute path is used verbatim.
func ResolveMusicDir(musicDir, configDir string) string {
	if musicDir == "" {
		if configDir == "" {
			return "Musics"
		}
		return filepath.Join(configDir, "Musics")
	}
	if filepath.IsAbs(musicDir) {
		return musicDir
	}
	return filepath.Join(configDir, musicDir)
}

// ResolveAssistantDir resolves the assistant data directory. An empty dir
// falls back to {configDir}/assistant (or "assistant" if configDir is empty);
// a relative path is joined with configDir; an absolute path is used verbatim.
func ResolveAssistantDir(dir, configDir string) string {
	if dir == "" {
		if configDir == "" {
			return "assistant"
		}
		return filepath.Join(configDir, "assistant")
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	if configDir != "" {
		return filepath.Join(configDir, dir)
	}
	return dir
}

// ResolveJetHubDir resolves the Free Hub (jethub) data directory. An empty dir
// falls back to {configDir}/jethub (or "jethub" if configDir is empty); a
// relative path is joined with configDir; an absolute path is used verbatim.
// Credentials/accounts storage and prefix mapping live under this directory.
func ResolveJetHubDir(dir, configDir string) string {
	if dir == "" {
		if configDir == "" {
			return "jethub"
		}
		return filepath.Join(configDir, "jethub")
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	if configDir != "" {
		return filepath.Join(configDir, dir)
	}
	return dir
}

// ResolveStoryDir resolves the default story directory. An empty storyDir
// falls back to {configDir}/Story (or "Story" if configDir is empty); a
// relative path is joined with configDir; an absolute path is used verbatim.
func ResolveStoryDir(storyDir, configDir string) string {
	if storyDir == "" {
		if configDir == "" {
			return "Story"
		}
		return filepath.Join(configDir, "Story")
	}
	if filepath.IsAbs(storyDir) {
		return storyDir
	}
	return filepath.Join(configDir, storyDir)
}

// ResolvePetsDir resolves the desktop pet asset storage directory. An empty
// dir falls back to {configDir}/pets (or "pets" if configDir is empty); a
// relative path is joined with configDir; an absolute path is used verbatim.
func ResolvePetsDir(dir, configDir string) string {
	if dir == "" {
		if configDir == "" {
			return "pets"
		}
		return filepath.Join(configDir, "pets")
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	if configDir != "" {
		return filepath.Join(configDir, dir)
	}
	return dir
}

// ResolveAssistantWorkspaceRoot resolves the Advanced Mode sandbox root.
// An empty workspaceRoot falls back to {configDir}/workspace (isolated from
// config.yaml and never os.Getwd()); relative paths join with configDir;
// absolute paths are cleaned and returned verbatim.
func ResolveAssistantWorkspaceRoot(workspaceRoot, configDir string) string {
	ws := filepath.Clean(workspaceRoot)
	if workspaceRoot == "" || ws == "." {
		if configDir == "" {
			return "workspace"
		}
		return filepath.Clean(filepath.Join(configDir, "workspace"))
	}
	if filepath.IsAbs(workspaceRoot) {
		return ws
	}
	if configDir != "" {
		return filepath.Clean(filepath.Join(configDir, workspaceRoot))
	}
	return ws
}

// ResolveAssistantShellOutDir returns the private directory used for
// local_shell overflow logs and temporary PowerShell scripts.
func ResolveAssistantShellOutDir(configDir string) string {
	if configDir == "" {
		return ""
	}
	return filepath.Clean(filepath.Join(configDir, "assistant-shell-out"))
}

var workspaceReservedDevices = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"CONIN$": true, "CONOUT$": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

var protectedWorkspaceSubdirs = []string{"jethub", "traces", "assistant-media", "assistant-shell-out"}

// ValidateAssistantWorkspaceRoot is the single shared validator used by both
// Settings API and localtools PathGuard to enforce workspaceRoot boundaries.
// Empty rawWorkspaceRoot is valid (falls back to {configDir}/workspace).
func ValidateAssistantWorkspaceRoot(rawWorkspaceRoot, configDir string) error {
	raw := strings.TrimSpace(rawWorkspaceRoot)
	if raw == "" {
		return nil
	}
	if strings.ContainsRune(raw, '\x00') {
		return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: contains NUL byte")
	}
	if strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, `//`) {
		return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: UNC and device paths are forbidden")
	}
	// Reject Windows drive-relative paths (e.g. C:foo) and NTFS ADS colons.
	for i := 0; i < len(raw); i++ {
		if raw[i] == ':' {
			isDriveLetter := i == 1 && ((raw[0] >= 'A' && raw[0] <= 'Z') || (raw[0] >= 'a' && raw[0] <= 'z'))
			if !isDriveLetter {
				return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: alternate data streams and invalid colons are forbidden")
			}
			if len(raw) == 2 || (raw[2] != '\\' && raw[2] != '/') {
				return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: drive-relative paths are forbidden")
			}
		}
	}
	if err := validateWorkspaceReservedSegments(raw); err != nil {
		return err
	}

	cfgDir := strings.TrimSpace(configDir)
	resolved := filepath.Clean(ResolveAssistantWorkspaceRoot(raw, cfgDir))
	absResolved, err := filepath.Abs(resolved)
	if err != nil {
		return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: %v", err)
	}
	absResolved = filepath.Clean(absResolved)
	if err := validateWorkspaceReservedSegments(absResolved); err != nil {
		return err
	}
	realResolved := evalSymlinksWorkspace(absResolved)
	if filepath.Dir(realResolved) == realResolved {
		return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: cannot be a filesystem root directory")
	}

	if cfgDir != "" {
		if absCfg, err := filepath.Abs(cfgDir); err == nil {
			realCfg := evalSymlinksWorkspace(filepath.Clean(absCfg))
			if isSameOrInsidePath(realCfg, realResolved) {
				// Allow dedicated workspace subfolder under configDir (default), but block configDir itself and protected subdirs.
				if isSamePath(realCfg, realResolved) {
					return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: cannot be TinyLab config directory itself")
				}
				for _, sub := range protectedWorkspaceSubdirs {
					protected := evalSymlinksWorkspace(filepath.Join(realCfg, sub))
					if isSameOrInsidePath(protected, realResolved) {
						return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: cannot point inside TinyLab internal directory %q", sub)
					}
				}
			}
		}
	}
	return nil
}

func validateWorkspaceReservedSegments(p string) error {
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' })
	for i, seg := range parts {
		if i == 0 && len(seg) == 2 && seg[1] == ':' {
			continue
		}
		trimmed := strings.TrimRight(seg, ". ")
		if trimmed == "" {
			continue
		}
		base := trimmed
		if dot := strings.IndexByte(base, '.'); dot >= 0 {
			base = base[:dot]
		}
		if workspaceReservedDevices[strings.ToUpper(base)] {
			return fmt.Errorf("invalid assistant.advancedMode.workspaceRoot: reserved Windows device name %q", seg)
		}
	}
	return nil
}

func evalSymlinksWorkspace(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}
	var missing []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		base := filepath.Base(cur)
		missing = append(missing, base)
		if parent == cur {
			return clean
		}
		if _, err := os.Lstat(parent); err == nil {
			if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
				parts := make([]string, 0, len(missing)+1)
				parts = append(parts, resolvedParent)
				for i := len(missing) - 1; i >= 0; i-- {
					parts = append(parts, missing[i])
				}
				return filepath.Clean(filepath.Join(parts...))
			}
			return clean
		}
		cur = parent
	}
}

func isSamePath(a, b string) bool {
	aClean := filepath.Clean(a)
	bClean := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(aClean, bClean)
	}
	return aClean == bClean
}

func isSameOrInsidePath(root, target string) bool {
	rNorm := filepath.Clean(root)
	tNorm := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		rNorm = strings.ToLower(rNorm)
		tNorm = strings.ToLower(tNorm)
	}
	rel, err := filepath.Rel(rNorm, tNorm)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
