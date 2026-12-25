package pet

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/fsutil"
)

const (
	// MaxImageBytes caps any single pet image or bundle spritesheet at 64 MiB.
	MaxImageBytes = 64 * 1024 * 1024
	// MaxManifestBytes caps pet.json at 64 KiB.
	MaxManifestBytes = 64 * 1024
	// MaxLabelRunes caps display labels without splitting multi-byte runes.
	MaxLabelRunes = 40
	// MaxFrameDurationMs caps per-frame hold durations so malformed manifests
	// cannot freeze CSS/canvas playback.
	MaxFrameDurationMs = 60_000.0
	// MaxAnimationFrames caps frames per strip.
	MaxAnimationFrames = 512
	// MaxAnimationRow caps 0-based row indices.
	MaxAnimationRow = 256
	// MaxFrameDimension caps declared frame width/height.
	MaxFrameDimension = 1024
	// MaxFPS caps declared manifest fps.
	MaxFPS = 60.0
)

var (
	uuidV4Re    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	drivePrefRe = regexp.MustCompile(`^[a-zA-Z]:`)
	ErrBadUUID  = errors.New("invalid pet id")
	ErrBadPath  = errors.New("invalid asset path")
	ErrNotFound = errors.New("pet asset not found")
	ErrTooLarge = errors.New("pet asset exceeds size limit")
	ErrSymlink  = errors.New("symlinks are not allowed in pet bundles")
)

// Store manages custom pet image files and expanded .codex-pet bundles under
// {petsDir}/custom/.
type Store struct {
	root string // {petsDir}/custom
}

// NewStore creates a Store backed by {petsDir}/custom.
func NewStore(petsDir string) *Store {
	return &Store{root: filepath.Join(petsDir, "custom")}
}

// Root returns the absolute/resolved custom pets directory.
func (s *Store) Root() string { return s.root }

// IsValidUUID reports whether id is a canonical lowercase UUID string.
func IsValidUUID(id string) bool {
	return uuidV4Re.MatchString(id)
}

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// CapPetLabel trims raw and truncates it cleanly at MaxLabelRunes, falling back
// when blank.
func CapPetLabel(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	if utf8.RuneCountInString(s) <= MaxLabelRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:MaxLabelRunes])
}

// ImportImage validates and atomically stores a single pet image (PNG/APNG/GIF/WebP/SVG/JPEG).
func (s *Store) ImportImage(fileName string, data []byte, label string) (config.CustomPet, error) {
	ext, mimeType, ok := ClassifyImageExt(fileName)
	if !ok {
		return config.CustomPet{}, fmt.Errorf("unsupported image format: %s", filepath.Ext(fileName))
	}
	if len(data) == 0 {
		return config.CustomPet{}, fmt.Errorf("image file is empty")
	}
	if len(data) > MaxImageBytes {
		return config.CustomPet{}, fmt.Errorf("%w: max 64 MiB", ErrTooLarge)
	}
	if !ValidateImagePayload(ext, data) {
		return config.CustomPet{}, fmt.Errorf("file content does not match %s format", ext)
	}
	id, err := newUUIDv4()
	if err != nil {
		return config.CustomPet{}, err
	}
	if err := os.MkdirAll(s.root, 0755); err != nil {
		return config.CustomPet{}, fmt.Errorf("create pets dir: %w", err)
	}
	storedName := id + ext
	destPath := filepath.Join(s.root, storedName)
	if err := fsutil.AtomicWrite(destPath, data, 0600); err != nil {
		return config.CustomPet{}, fmt.Errorf("write pet image: %w", err)
	}
	baseLabel := strings.TrimSuffix(filepath.Base(fileName), filepath.Ext(fileName))
	return config.CustomPet{
		ID:       id,
		Label:    CapPetLabel(label, CapPetLabel(baseLabel, "Custom Pet")),
		FileName: storedName,
		MimeType: mimeType,
		Kind:     "image",
	}, nil
}

// ImportBundleFromDir imports a .codex-pet bundle from a local directory (or
// from a selected pet.json file inside it), validating manifest, symlinks,
// path containment, and raster dimensions before atomic staging.
func (s *Store) ImportBundleFromDir(pickedPath string) (config.CustomPet, error) {
	pickedPath = strings.TrimSpace(pickedPath)
	if pickedPath == "" {
		return config.CustomPet{}, fmt.Errorf("bundle path is required")
	}
	info, err := os.Stat(pickedPath)
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("bundle path unreadable: %w", err)
	}
	bundleDir := pickedPath
	if !info.IsDir() {
		bundleDir = filepath.Dir(pickedPath)
	}

	manifestPath := filepath.Join(bundleDir, "pet.json")
	mLstat, err := os.Lstat(manifestPath)
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("pet.json missing in bundle")
	}
	if mLstat.Mode()&os.ModeSymlink != 0 {
		return config.CustomPet{}, fmt.Errorf("%w: pet.json", ErrSymlink)
	}
	if !mLstat.Mode().IsRegular() {
		return config.CustomPet{}, fmt.Errorf("pet.json is not a regular file")
	}
	if mLstat.Size() > MaxManifestBytes {
		return config.CustomPet{}, fmt.Errorf("%w: pet.json exceeds 64 KiB", ErrTooLarge)
	}
	manifestRaw, err := readFileLimited(manifestPath, MaxManifestBytes)
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("read pet.json: %w", err)
	}
	manifest, err := parseAndValidateManifest(manifestRaw)
	if err != nil {
		return config.CustomPet{}, err
	}

	sheetSrc, ext, mimeType, err := resolveBundleSheetOnDisk(manifest, bundleDir)
	if err != nil {
		return config.CustomPet{}, err
	}
	sheetData, err := readFileLimited(sheetSrc, MaxImageBytes)
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("read spritesheet: %w", err)
	}
	if !ValidateImagePayload(ext, sheetData) {
		return config.CustomPet{}, fmt.Errorf("spritesheet content does not match %s format", ext)
	}

	fallbackName := filepath.Base(bundleDir)
	return s.stageBundle(manifest, manifestRaw, sheetData, ext, mimeType, fallbackName)
}

// ImportBundleFromZIP imports a .codex-pet / .zip archive uploaded from the browser.
func (s *Store) ImportBundleFromZIP(zipData []byte, archiveName string) (config.CustomPet, error) {
	if len(zipData) == 0 {
		return config.CustomPet{}, fmt.Errorf("bundle archive is empty")
	}
	if len(zipData) > MaxImageBytes+MaxManifestBytes+1024*1024 {
		return config.CustomPet{}, fmt.Errorf("%w: archive too large", ErrTooLarge)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("invalid .codex-pet zip archive: %w", err)
	}

	// Build a clean map of normalized relative zip paths -> *zip.File, rejecting
	// symlinks and traversal entries.
	entries := make(map[string]*zip.File, len(zr.File))
	var manifestEntryKey string
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return config.CustomPet{}, fmt.Errorf("%w: %s", ErrSymlink, f.Name)
		}
		cleanKey, ok := cleanRelativeZipPath(f.Name)
		if !ok {
			return config.CustomPet{}, fmt.Errorf("%w: unsafe archive entry %q", ErrBadPath, f.Name)
		}
		entries[cleanKey] = f
		if path.Base(cleanKey) == "pet.json" {
			// Prefer shallowest pet.json (root or single top-level dir).
			if manifestEntryKey == "" || strings.Count(cleanKey, "/") < strings.Count(manifestEntryKey, "/") {
				manifestEntryKey = cleanKey
			}
		}
	}
	if manifestEntryKey == "" {
		return config.CustomPet{}, fmt.Errorf("pet.json not found in bundle archive")
	}
	manifestDir := path.Dir(manifestEntryKey)
	if manifestDir == "." {
		manifestDir = ""
	}
	manifestRaw, err := readZipFileLimited(entries[manifestEntryKey], MaxManifestBytes)
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("read pet.json: %w", err)
	}
	manifest, err := parseAndValidateManifest(manifestRaw)
	if err != nil {
		return config.CustomPet{}, err
	}

	relSheet, ok := cleanRelativeZipPath(manifest.SpritesheetPath)
	if !ok {
		return config.CustomPet{}, fmt.Errorf("%w: invalid spritesheetPath %q", ErrBadPath, manifest.SpritesheetPath)
	}
	targetKey := relSheet
	if manifestDir != "" {
		targetKey = manifestDir + "/" + relSheet
	}
	sheetEntry := entries[targetKey]
	if sheetEntry == nil {
		// Case-insensitive lookup fallback for cross-platform archives.
		lowerTarget := strings.ToLower(targetKey)
		for k, f := range entries {
			if strings.ToLower(k) == lowerTarget {
				sheetEntry = f
				break
			}
		}
	}
	if sheetEntry == nil {
		return config.CustomPet{}, fmt.Errorf("spritesheet %q not found in bundle", manifest.SpritesheetPath)
	}
	ext, mimeType, ok := ClassifyImageExt(sheetEntry.Name)
	if !ok || ext == ".svg" {
		return config.CustomPet{}, fmt.Errorf("unsupported bundle spritesheet type: %s", filepath.Ext(sheetEntry.Name))
	}
	sheetData, err := readZipFileLimited(sheetEntry, MaxImageBytes)
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("read spritesheet: %w", err)
	}
	if !ValidateImagePayload(ext, sheetData) {
		return config.CustomPet{}, fmt.Errorf("spritesheet content does not match %s format", ext)
	}

	fallbackName := strings.TrimSuffix(filepath.Base(archiveName), filepath.Ext(archiveName))
	if manifestDir != "" {
		fallbackName = path.Base(manifestDir)
	}
	return s.stageBundle(manifest, manifestRaw, sheetData, ext, mimeType, fallbackName)
}

func (s *Store) stageBundle(manifest *PetManifest, manifestRaw, sheetData []byte, ext, mimeType, fallbackLabel string) (config.CustomPet, error) {
	sprite, err := buildBundleSprite(manifest, sheetData)
	if err != nil {
		return config.CustomPet{}, err
	}
	id, err := newUUIDv4()
	if err != nil {
		return config.CustomPet{}, err
	}
	if err := os.MkdirAll(s.root, 0755); err != nil {
		return config.CustomPet{}, fmt.Errorf("create pets dir: %w", err)
	}
	destDir := filepath.Join(s.root, id)
	tmpDir := destDir + ".tmp"
	sheetFileName := "spritesheet" + ext

	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return config.CustomPet{}, fmt.Errorf("stage bundle dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	if err := os.WriteFile(filepath.Join(tmpDir, sheetFileName), sheetData, 0600); err != nil {
		cleanup()
		return config.CustomPet{}, fmt.Errorf("write bundle spritesheet: %w", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "pet.json"), manifestRaw, 0600); err != nil {
		cleanup()
		return config.CustomPet{}, fmt.Errorf("write bundle manifest: %w", err)
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		cleanup()
		return config.CustomPet{}, fmt.Errorf("finalize bundle dir: %w", err)
	}

	labelSrc := manifest.DisplayName
	if strings.TrimSpace(labelSrc) == "" {
		labelSrc = manifest.ID
	}
	if strings.TrimSpace(labelSrc) == "" {
		labelSrc = fallbackLabel
	}
	pet := config.CustomPet{
		ID:       id,
		Label:    CapPetLabel(labelSrc, "Custom Pet"),
		FileName: sheetFileName,
		MimeType: mimeType,
		Kind:     "bundle",
		Sprite:   sprite,
	}
	if manifest.FPS != nil && *manifest.FPS > 0 {
		pet.SpriteFPS = *manifest.FPS
	}
	return pet, nil
}

// ResolveAssetPath validates the requested custom pet id and fileName and
// returns the canonical path on disk, refusing path traversal and symlinks.
func (s *Store) ResolveAssetPath(pet config.CustomPet, reqFileName string) (string, string, error) {
	if !IsValidUUID(pet.ID) {
		return "", "", ErrBadUUID
	}
	if reqFileName == "" || strings.ContainsAny(reqFileName, "/\\\x00") || filepath.Clean(reqFileName) != reqFileName {
		return "", "", ErrBadPath
	}
	if reqFileName != pet.FileName {
		return "", "", ErrNotFound
	}
	var target string
	if pet.Kind == "bundle" {
		target = filepath.Join(s.root, pet.ID, reqFileName)
	} else {
		target = filepath.Join(s.root, reqFileName)
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", ErrNotFound
		}
		return "", "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", ErrSymlink
	}
	if !info.Mode().IsRegular() {
		return "", "", ErrNotFound
	}
	if info.Size() > MaxImageBytes {
		return "", "", ErrTooLarge
	}
	canonRoot, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		return "", "", ErrNotFound
	}
	canonTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", "", ErrNotFound
	}
	if !isStrictlyInside(canonTarget, canonRoot) {
		return "", "", ErrBadPath
	}
	_, mimeType, ok := ClassifyImageExt(pet.FileName)
	if !ok {
		return "", "", ErrBadPath
	}
	return canonTarget, mimeType, nil
}

// DeletePetFiles removes the stored file or bundle directory for a CustomPet.
func (s *Store) DeletePetFiles(pet config.CustomPet) error {
	if !IsValidUUID(pet.ID) {
		return ErrBadUUID
	}
	if pet.Kind == "bundle" {
		dir := filepath.Join(s.root, pet.ID)
		if !isStrictlyInside(filepath.Clean(dir), filepath.Clean(s.root)) {
			return ErrBadPath
		}
		return os.RemoveAll(dir)
	}
	if pet.FileName == "" || strings.ContainsAny(pet.FileName, "/\\\x00") || filepath.Clean(pet.FileName) != pet.FileName {
		return ErrBadPath
	}
	p := filepath.Join(s.root, pet.FileName)
	if !isStrictlyInside(filepath.Clean(p), filepath.Clean(s.root)) {
		return ErrBadPath
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func parseAndValidateManifest(raw []byte) (*PetManifest, error) {
	cleaned := bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	var m PetManifest
	if err := json.Unmarshal(cleaned, &m); err != nil {
		return nil, fmt.Errorf("invalid pet.json: %w", err)
	}
	if m.SpritesheetPath != "" {
		if strings.ContainsRune(m.SpritesheetPath, 0) ||
			strings.HasPrefix(m.SpritesheetPath, "/") ||
			strings.HasPrefix(m.SpritesheetPath, "\\") ||
			strings.Contains(m.SpritesheetPath, "..") ||
			drivePrefRe.MatchString(m.SpritesheetPath) ||
			len(m.SpritesheetPath) > 255 {
			return nil, fmt.Errorf("%w: invalid spritesheetPath", ErrBadPath)
		}
	}
	if m.Frame != nil {
		if m.Frame.Width <= 0 || m.Frame.Width > MaxFrameDimension ||
			m.Frame.Height <= 0 || m.Frame.Height > MaxFrameDimension {
			return nil, fmt.Errorf("invalid frame dimensions (%dx%d)", m.Frame.Width, m.Frame.Height)
		}
	}
	if m.FPS != nil {
		if math.IsNaN(*m.FPS) || math.IsInf(*m.FPS, 0) || *m.FPS <= 0 || *m.FPS > MaxFPS {
			return nil, fmt.Errorf("invalid fps %v (must be in (0, %v])", *m.FPS, MaxFPS)
		}
	}
	for name, anim := range m.Animations {
		if strings.TrimSpace(name) == "" || len(name) > 64 {
			return nil, fmt.Errorf("invalid animation name %q", name)
		}
		if anim.Row < 0 || anim.Row > MaxAnimationRow {
			return nil, fmt.Errorf("animation %q row %d out of bounds", name, anim.Row)
		}
		if anim.Frames <= 0 || anim.Frames > MaxAnimationFrames {
			return nil, fmt.Errorf("animation %q frames %d out of bounds", name, anim.Frames)
		}
		if len(anim.FrameDurationsMs) > MaxAnimationFrames {
			return nil, fmt.Errorf("animation %q has too many frameDurationsMs", name)
		}
		for _, ms := range anim.FrameDurationsMs {
			if math.IsNaN(ms) || math.IsInf(ms, 0) || ms <= 0 || ms > MaxFrameDurationMs {
				return nil, fmt.Errorf("animation %q has invalid frame duration %v", name, ms)
			}
		}
	}
	ApplyCodexPetDefaults(&m)
	return &m, nil
}

func resolveBundleSheetOnDisk(manifest *PetManifest, bundleDir string) (sheetPath, ext, mimeType string, err error) {
	rawPath := manifest.SpritesheetPath
	if rawPath == "" {
		return "", "", "", fmt.Errorf("spritesheetPath is empty")
	}
	if filepath.IsAbs(rawPath) || drivePrefRe.MatchString(rawPath) || strings.ContainsRune(rawPath, 0) {
		return "", "", "", fmt.Errorf("%w: spritesheetPath must be relative", ErrBadPath)
	}
	norm := filepath.FromSlash(strings.ReplaceAll(rawPath, "\\", "/"))
	if filepath.IsAbs(norm) {
		return "", "", "", fmt.Errorf("%w: spritesheetPath must be relative", ErrBadPath)
	}
	bundleAbs, err := filepath.Abs(bundleDir)
	if err != nil {
		return "", "", "", err
	}
	sheetAbs := filepath.Clean(filepath.Join(bundleAbs, norm))
	if !isStrictlyInside(sheetAbs, bundleAbs) {
		return "", "", "", fmt.Errorf("%w: spritesheetPath escapes bundle directory", ErrBadPath)
	}
	linfo, err := os.Lstat(sheetAbs)
	if err != nil {
		return "", "", "", fmt.Errorf("spritesheet not found: %s", rawPath)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", "", "", fmt.Errorf("%w: spritesheet", ErrSymlink)
	}
	if !linfo.Mode().IsRegular() {
		return "", "", "", fmt.Errorf("spritesheet is not a regular file")
	}
	if linfo.Size() > MaxImageBytes {
		return "", "", "", fmt.Errorf("%w: spritesheet exceeds 64 MiB", ErrTooLarge)
	}
	ext, mimeType, ok := ClassifyImageExt(sheetAbs)
	if !ok || ext == ".svg" {
		return "", "", "", fmt.Errorf("unsupported bundle spritesheet type: %s", filepath.Ext(sheetAbs))
	}
	canonBundle, err := filepath.EvalSymlinks(bundleAbs)
	if err != nil {
		return "", "", "", err
	}
	canonSheet, err := filepath.EvalSymlinks(sheetAbs)
	if err != nil {
		return "", "", "", err
	}
	if !isStrictlyInside(canonSheet, canonBundle) {
		return "", "", "", fmt.Errorf("%w: canonical spritesheet escapes bundle", ErrBadPath)
	}
	return canonSheet, ext, mimeType, nil
}

func buildBundleSprite(manifest *PetManifest, sheetData []byte) (*config.CustomPetSprite, error) {
	if manifest.Frame == nil {
		return nil, nil
	}
	w, h, ok := ReadImageDimensions(sheetData)
	if !ok {
		return nil, fmt.Errorf("unable to decode spritesheet dimensions")
	}
	fw, fh := manifest.Frame.Width, manifest.Frame.Height
	if w%fw != 0 || h%fh != 0 {
		return nil, fmt.Errorf("spritesheet dimensions %dx%d are not evenly divisible by frame size %dx%d", w, h, fw, fh)
	}
	cols := w / fw
	rows := h / fh
	if len(manifest.Animations) > 0 {
		for name, anim := range manifest.Animations {
			if anim.Row >= rows {
				return nil, fmt.Errorf("animation %q row %d exceeds sheet rows (%d)", name, anim.Row, rows)
			}
			if anim.Frames > cols {
				return nil, fmt.Errorf("animation %q frames %d exceeds sheet columns (%d)", name, anim.Frames, cols)
			}
			if len(anim.FrameDurationsMs) > 0 && len(anim.FrameDurationsMs) != anim.Frames {
				return nil, fmt.Errorf("animation %q frameDurationsMs length %d does not match frames %d", name, len(anim.FrameDurationsMs), anim.Frames)
			}
		}
		if manifest.DefaultAnimation != "" {
			if _, ok := manifest.Animations[manifest.DefaultAnimation]; !ok {
				return nil, fmt.Errorf("defaultAnimation %q not found in animations", manifest.DefaultAnimation)
			}
		}
	}
	fps := CodexPetDefaultFPS
	if manifest.FPS != nil && *manifest.FPS > 0 {
		fps = *manifest.FPS
	}
	return &config.CustomPetSprite{
		FrameWidth:       fw,
		FrameHeight:      fh,
		Columns:          cols,
		Rows:             rows,
		SheetWidth:       w,
		SheetHeight:      h,
		FPS:              fps,
		DefaultAnimation: manifest.DefaultAnimation,
		Animations:       manifest.Animations,
	}, nil
}

func cleanRelativeZipPath(raw string) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, 0) || drivePrefRe.MatchString(raw) {
		return "", false
	}
	s := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(s, "/") {
		return "", false
	}
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", false
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "", false
	}
	return strings.Join(out, "/"), true
}

func isStrictlyInside(child, parent string) bool {
	c := filepath.Clean(child)
	p := filepath.Clean(parent)
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
		p = strings.ToLower(p)
	}
	if c == p {
		return false
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(p, sep) {
		p += sep
	}
	return strings.HasPrefix(c, p)
}

func readFileLimited(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}

func readZipFileLimited(zf *zip.File, limit int64) ([]byte, error) {
	rc, err := zf.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, nil
}
