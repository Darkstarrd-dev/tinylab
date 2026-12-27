package localtools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/tinylab/tinylab/internal/config"
)

// PathOp classifies the filesystem operation being guarded.
type PathOp string

const (
	OpRead  PathOp = "read"
	OpWrite PathOp = "write"
	OpCwd   PathOp = "cwd"
)

var (
	ErrPathInvalid          = errors.New("invalid or unsafe file path")
	ErrPathSensitiveBlocked = errors.New("access to sensitive path is blocked")
	ErrPathOutsideWorkspace = errors.New("path is outside the allowed workspace")
)

var windowsReservedDevices = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"CONIN$": true, "CONOUT$": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

var blockedDirSegments = map[string]bool{
	".ssh":   true,
	".gnupg": true,
	".aws":   true,
	".azure": true,
	".kube":  true,
	"gcloud": true,
}

var blockedExactFileNames = map[string]bool{
	".npmrc":           true,
	".pypirc":          true,
	".netrc":           true,
	".git-credentials": true,
	"id_rsa":           true,
	"id_ed25519":       true,
	"id_ecdsa":         true,
	"id_dsa":           true,
}

var blockedFileExts = map[string]bool{
	".pem":  true,
	".key":  true,
	".pfx":  true,
	".p12":  true,
	".kdbx": true,
}

var envTemplateWhitelist = map[string]bool{
	".env.example":  true,
	".env.sample":   true,
	".env.template": true,
}

// PathGuard enforces workspace sandboxing, symlink resolution, Windows device
// name & ADS blocking, and hard-blocked sensitive path rules.
type PathGuard struct {
	WorkspaceRoot         string
	AllowOutsideWorkspace bool
	ConfigDir             string
	Overflow              *OverflowStore
	OwnerID               string
	SessionID             string
}

// Resolve validates rawPath for op and returns (canonicalPhysicalPath, displayRelPath, err).
func (g *PathGuard) Resolve(rawPath string, op PathOp) (string, string, error) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return "", "", fmt.Errorf("%w: empty path", ErrPathInvalid)
	}
	if strings.ContainsRune(rawPath, '\x00') {
		return "", "", fmt.Errorf("%w: path contains NUL byte", ErrPathInvalid)
	}

	// 1. Virtual @shell-out/ overflow reference (read-only, strictly owner+session scoped).
	if strings.HasPrefix(rawPath, VirtualShellOutPrefix) {
		if op != OpRead {
			return "", "", fmt.Errorf("%w: virtual shell output reference is read-only", ErrPathSensitiveBlocked)
		}
		fileName := strings.TrimPrefix(rawPath, VirtualShellOutPrefix)
		if strings.ContainsAny(fileName, `/\`) || strings.Contains(fileName, "..") {
			return "", "", fmt.Errorf("%w: invalid overflow log reference", ErrPathInvalid)
		}
		if g.Overflow == nil {
			return "", "", ErrOverflowAccessDenied
		}
		physPath, err := g.Overflow.VerifyAccess(g.OwnerID, g.SessionID, fileName)
		if err != nil {
			return "", "", err
		}
		return physPath, rawPath, nil
	}

	// 2. Reject Windows device/UNC/extended prefixes, NTFS ADS colons, and reserved device names.
	if err := validateRawPathSyntax(rawPath); err != nil {
		return "", "", err
	}

	// 3. Resolve relative path against WorkspaceRoot.
	wsRoot := strings.TrimSpace(g.WorkspaceRoot)
	if wsRoot == "" {
		return "", "", fmt.Errorf("%w: workspace root is not configured", ErrPathInvalid)
	}
	absRoot, err := filepath.Abs(wsRoot)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrPathInvalid, err)
	}
	absRoot = filepath.Clean(absRoot)

	var candidate string
	if filepath.IsAbs(rawPath) {
		candidate = filepath.Clean(rawPath)
	} else {
		candidate = filepath.Clean(filepath.Join(absRoot, rawPath))
	}

	// Re-check cleaned candidate for reserved device names on every segment.
	if err := checkReservedSegments(candidate); err != nil {
		return "", "", err
	}

	// 4. Resolve symlinks / junctions on target (or nearest existing ancestor).
	realTarget, err := evalSymlinksAllowMissing(candidate)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrPathInvalid, err)
	}

	// 5. Hard-blocked sensitive paths (cannot be bypassed even if AllowOutsideWorkspace == true).
	if reason, blocked := g.isHardBlockedPath(realTarget, op); blocked {
		return "", "", fmt.Errorf("%w: %s", ErrPathSensitiveBlocked, reason)
	}

	// 6. Workspace boundary containment check.
	realRoot, err := evalSymlinksAllowMissing(absRoot)
	if err != nil {
		realRoot = absRoot
	}
	rel, inside := relativeIfInside(realRoot, realTarget)
	if !g.AllowOutsideWorkspace && !inside {
		return "", "", fmt.Errorf("%w: %q escapes workspace", ErrPathOutsideWorkspace, rawPath)
	}

	display := rel
	if !inside {
		display = filepath.Base(realTarget)
	} else if display == "" {
		display = "."
	}
	return realTarget, filepath.ToSlash(display), nil
}

func validateRawPathSyntax(raw string) error {
	// Reject UNC / device / extended-length prefixes (\\.\, \\?\, \\server\share, //server/share).
	if strings.HasPrefix(raw, `\\`) || strings.HasPrefix(raw, `//`) {
		return fmt.Errorf("%w: UNC and device paths are forbidden", ErrPathInvalid)
	}
	// Reject colons outside Windows drive-letter position (index 1, e.g. C:\...) to block NTFS ADS,
	// and reject Windows drive-relative paths (e.g. C:secret.txt or bare C:).
	for i := 0; i < len(raw); i++ {
		if raw[i] == ':' {
			isDriveColon := i == 1 && ((raw[0] >= 'A' && raw[0] <= 'Z') || (raw[0] >= 'a' && raw[0] <= 'z'))
			if !isDriveColon {
				return fmt.Errorf("%w: alternate data streams and invalid colons are forbidden", ErrPathInvalid)
			}
			if len(raw) == 2 || (raw[2] != '\\' && raw[2] != '/') {
				return fmt.Errorf("%w: Windows drive-relative paths are forbidden", ErrPathInvalid)
			}
		}
	}
	return checkReservedSegments(raw)
}

func checkReservedSegments(p string) error {
	// Split by both '/' and '\' regardless of OS to catch cross-style attempts.
	parts := strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' })
	for i, seg := range parts {
		if i == 0 && len(seg) == 2 && seg[1] == ':' {
			continue // Windows drive letter e.g. "C:"
		}
		trimmed := strings.TrimRight(seg, ". ")
		if trimmed == "" {
			continue
		}
		// Base name before first dot (Windows treats "NUL.txt" or "CON.foo.bar" as device).
		base := trimmed
		if dot := strings.IndexByte(base, '.'); dot >= 0 {
			base = base[:dot]
		}
		if windowsReservedDevices[strings.ToUpper(base)] {
			return fmt.Errorf("%w: reserved Windows device name %q", ErrPathInvalid, seg)
		}
	}
	return nil
}

// evalSymlinksAllowMissing resolves symlinks on path. If path does not yet
// exist, it walks upward to the nearest existing ancestor, resolves symlinks on
// that ancestor, and re-appends the remaining non-existent segments.
func evalSymlinksAllowMissing(path string) (string, error) {
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved), nil
	}
	// Walk upward until an existing ancestor is found.
	var missing []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		base := filepath.Base(cur)
		if base == ".." {
			return "", fmt.Errorf("invalid traversal segment")
		}
		missing = append(missing, base)
		if parent == cur {
			// Reached filesystem root without finding existing dir.
			return clean, nil
		}
		if _, err := os.Lstat(parent); err == nil {
			resolvedParent, err := filepath.EvalSymlinks(parent)
			if err != nil {
				return "", err
			}
			// Re-append missing segments in reverse order.
			parts := make([]string, 0, len(missing)+1)
			parts = append(parts, resolvedParent)
			for i := len(missing) - 1; i >= 0; i-- {
				parts = append(parts, missing[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		cur = parent
	}
}

func relativeIfInside(root, target string) (string, bool) {
	rNorm := filepath.Clean(root)
	tNorm := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		// Windows paths are case-insensitive across drive letters and directory segments.
		rLow := strings.ToLower(rNorm)
		tLow := strings.ToLower(tNorm)
		relLow, err := filepath.Rel(rLow, tLow)
		if err != nil {
			return "", false
		}
		if relLow == ".." || strings.HasPrefix(relLow, ".."+string(filepath.Separator)) {
			return "", false
		}
		if relLow == "." {
			return ".", true
		}
		// Preserve original target casing for display when prefix matches case-insensitively.
		prefix := rLow
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if strings.HasPrefix(tLow, prefix) && len(tNorm) >= len(prefix) {
			return tNorm[len(prefix):], true
		}
		return relLow, true
	}
	rel, err := filepath.Rel(rNorm, tNorm)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

func (g *PathGuard) isHardBlockedPath(realTarget string, op PathOp) (string, bool) {
	// 1. TinyLab's own core config/credentials/internal state assets.
	if g.ConfigDir != "" {
		realCfgDir, err := evalSymlinksAllowMissing(g.ConfigDir)
		if err != nil {
			realCfgDir = filepath.Clean(g.ConfigDir)
		}
		if rel, inside := relativeIfInside(realCfgDir, realTarget); inside {
			relSlash := strings.ToLower(filepath.ToSlash(rel))
			firstSeg := relSlash
			if idx := strings.IndexByte(relSlash, '/'); idx >= 0 {
				firstSeg = relSlash[:idx]
			}
			switch {
			case firstSeg == "config.yaml" || strings.HasPrefix(firstSeg, "config.yaml.tmp") || strings.HasPrefix(firstSeg, "config.yaml.corrupt"):
				return "TinyLab config.yaml is protected", true
			case firstSeg == "state.yaml" || strings.HasPrefix(firstSeg, "state.yaml.tmp"):
				return "TinyLab state.yaml is protected", true
			case firstSeg == "jethub":
				return "TinyLab jethub credentials directory is protected", true
			case strings.HasPrefix(firstSeg, "assistant-sessions.json"):
				return "TinyLab assistant-sessions store is protected", true
			case firstSeg == "assistant-media":
				return "TinyLab assistant-media directory is protected", true
			case firstSeg == ShellOutDirName:
				return "TinyLab assistant-shell-out directory cannot be accessed directly", true
			case firstSeg == "traces":
				return "TinyLab traces directory is protected", true
			}
		}
	}

	// 2. Host OS & developer credential directories/files.
	slashLower := strings.ToLower(filepath.ToSlash(realTarget))
	parts := strings.Split(slashLower, "/")
	for i, seg := range parts {
		if blockedDirSegments[seg] {
			return fmt.Sprintf("sensitive directory %q is blocked", seg), true
		}
		// Multi-segment sensitive paths.
		if seg == "system32" && i+1 < len(parts) && parts[i+1] == "config" {
			return "Windows System32/config is blocked", true
		}
		if seg == "microsoft" && i+1 < len(parts) && (parts[i+1] == "credentials" || parts[i+1] == "protect") {
			return "Windows Microsoft Credentials/Protect directory is blocked", true
		}
		if seg == "user data" && i > 0 && (strings.Contains(parts[i-1], "chrome") || strings.Contains(parts[i-1], "edge")) {
			return "browser User Data directory is blocked", true
		}
		if seg == "profiles" && i > 0 && strings.Contains(parts[i-1], "firefox") {
			return "Firefox Profiles directory is blocked", true
		}
		// .git/config and .git/hooks/** write protection.
		if seg == ".git" && op == OpWrite && i+1 < len(parts) {
			next := parts[i+1]
			if next == "config" || next == "hooks" {
				return "modifying .git/config or .git/hooks is blocked", true
			}
		}
	}

	baseLower := strings.ToLower(filepath.Base(realTarget))
	if blockedExactFileNames[baseLower] {
		return fmt.Sprintf("sensitive file %q is blocked", baseLower), true
	}
	extLower := strings.ToLower(filepath.Ext(baseLower))
	if blockedFileExts[extLower] {
		return fmt.Sprintf("sensitive key/certificate file %q is blocked", baseLower), true
	}
	// .env and .env.* files (only .env.example / .env.sample / .env.template allowed for read).
	if baseLower == ".env" || strings.HasPrefix(baseLower, ".env.") {
		if !(op == OpRead && envTemplateWhitelist[baseLower]) {
			return fmt.Sprintf("environment secret file %q is blocked", baseLower), true
		}
	}

	return "", false
}

// IsForbiddenWorkspaceRoot validates user-configured workspaceRoot using the
// shared config.ValidateAssistantWorkspaceRoot rules.
func IsForbiddenWorkspaceRoot(resolvedRoot, configDir string) (string, bool) {
	raw := strings.TrimSpace(resolvedRoot)
	if raw == "" || raw == "." {
		return "workspaceRoot cannot be empty", true
	}
	if err := config.ValidateAssistantWorkspaceRoot(raw, configDir); err != nil {
		return err.Error(), true
	}
	return "", false
}
