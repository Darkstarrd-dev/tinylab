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
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/fsutil"
)

const (
	// MaxImageBytes caps any single pet image or bundle spritesheet at 64 MiB.
	MaxImageBytes = 64 * 1024 * 1024
	// MaxBundleTotalBytes caps the combined size of all spritesheets in a multi-sheet bundle.
	MaxBundleTotalBytes = 128 * 1024 * 1024
	// MaxManifestBytes caps pet.json at 256 KiB.
	MaxManifestBytes = 256 * 1024
	// MaxBundleSheets caps the number of named spritesheets in a single bundle.
	MaxBundleSheets = 32
	// MaxAnimations caps the number of animation definitions in a single bundle.
	MaxAnimations = 256
	// MaxTriggerEntries caps the number of scenario trigger mappings in pet.json.
	MaxTriggerEntries = 128
	// MaxTriggerTargets caps fallback candidates per trigger scenario.
	MaxTriggerTargets = 16
	// MaxAnimationTags caps tags per animation definition.
	MaxAnimationTags = 16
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
	safeKeyRe   = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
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

type loadedSheetAsset struct {
	Key        string
	RelPath    string
	StagedName string
	Ext        string
	MimeType   string
	Data       []byte
	Frame      *PetManifestFrame
	FPS        *float64
	IsPrimary  bool
}

type resolvedSheetPlan struct {
	DefaultKey string
	MultiSheet bool
	Sheets     []loadedSheetAsset
}

func buildSheetPlan(manifest *PetManifest) (resolvedSheetPlan, error) {
	if len(manifest.Sheets) == 0 {
		p := strings.TrimSpace(manifest.SpritesheetPath)
		if p == "" {
			return resolvedSheetPlan{}, fmt.Errorf("spritesheetPath is empty")
		}
		return resolvedSheetPlan{
			DefaultKey: "",
			MultiSheet: false,
			Sheets: []loadedSheetAsset{
				{
					Key:       "",
					RelPath:   p,
					Frame:     manifest.Frame,
					FPS:       manifest.FPS,
					IsPrimary: true,
				},
			},
		}, nil
	}

	keys := make([]string, 0, len(manifest.Sheets))
	for k := range manifest.Sheets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	defaultKey := ""
	topPath := strings.TrimSpace(manifest.SpritesheetPath)
	normTop := ""
	if topPath != "" {
		if cleaned, ok := cleanRelativeZipPath(topPath); ok {
			normTop = strings.ToLower(cleaned)
		}
	}

	// If top-level spritesheetPath matches an existing sheet entry, use that key as default.
	if normTop != "" {
		for _, k := range keys {
			if cleaned, ok := cleanRelativeZipPath(manifest.Sheets[k].EffectivePath()); ok && strings.ToLower(cleaned) == normTop {
				defaultKey = k
				break
			}
		}
	}

	plan := resolvedSheetPlan{
		MultiSheet: true,
		Sheets:     make([]loadedSheetAsset, 0, len(keys)+1),
	}

	// If top-level spritesheetPath is declared and not already in sheets, add an implicit default sheet.
	if topPath != "" && defaultKey == "" {
		defaultKey = "default"
		if _, exists := manifest.Sheets[defaultKey]; exists {
			defaultKey = "base"
		}
		if _, exists := manifest.Sheets[defaultKey]; exists {
			defaultKey = "_default"
		}
		plan.Sheets = append(plan.Sheets, loadedSheetAsset{
			Key:       defaultKey,
			RelPath:   topPath,
			Frame:     manifest.Frame,
			FPS:       manifest.FPS,
			IsPrimary: true,
		})
	}

	if defaultKey == "" {
		if manifest.DefaultAnimation != "" {
			if defAnim, ok := manifest.Animations[manifest.DefaultAnimation]; ok && strings.TrimSpace(defAnim.Sheet) != "" {
				if _, exists := manifest.Sheets[defAnim.Sheet]; exists {
					defaultKey = defAnim.Sheet
				}
			}
		}
	}
	if defaultKey == "" {
		for _, cand := range []string{"default", "base", "main"} {
			if _, exists := manifest.Sheets[cand]; exists {
				defaultKey = cand
				break
			}
		}
	}
	if defaultKey == "" && len(keys) > 0 {
		defaultKey = keys[0]
	}

	for _, k := range keys {
		sh := manifest.Sheets[k]
		frame := sh.Frame
		if frame == nil {
			frame = manifest.Frame
		}
		fps := sh.FPS
		if fps == nil {
			fps = manifest.FPS
		}
		plan.Sheets = append(plan.Sheets, loadedSheetAsset{
			Key:       k,
			RelPath:   sh.EffectivePath(),
			Frame:     frame,
			FPS:       fps,
			IsPrimary: k == defaultKey,
		})
	}

	plan.DefaultKey = defaultKey
	return plan, nil
}

func sanitizeSheetFileSlug(key string, idx int) string {
	s := safeKeyRe.ReplaceAllString(strings.TrimSpace(key), "_")
	s = strings.Trim(s, "_")
	if len(s) > 32 {
		s = s[:32]
	}
	if s == "" {
		return fmt.Sprintf("sheet-%d", idx)
	}
	return fmt.Sprintf("sheet-%d-%s", idx, s)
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
		return config.CustomPet{}, fmt.Errorf("%w: pet.json exceeds %d KiB", ErrTooLarge, MaxManifestBytes/1024)
	}
	manifestRaw, err := readFileLimited(manifestPath, MaxManifestBytes)
	if err != nil {
		return config.CustomPet{}, fmt.Errorf("read pet.json: %w", err)
	}
	manifest, err := parseAndValidateManifest(manifestRaw)
	if err != nil {
		return config.CustomPet{}, err
	}

	plan, err := buildSheetPlan(manifest)
	if err != nil {
		return config.CustomPet{}, err
	}

	type cachedFile struct {
		ext      string
		mimeType string
		data     []byte
	}
	loadedByPath := make(map[string]cachedFile, len(plan.Sheets))
	var totalBytes int64
	for i := range plan.Sheets {
		sh := &plan.Sheets[i]
		sheetSrc, ext, mimeType, err := resolveBundlePathOnDisk(sh.RelPath, bundleDir)
		if err != nil {
			return config.CustomPet{}, err
		}
		if cached, ok := loadedByPath[sheetSrc]; ok {
			sh.Ext = cached.ext
			sh.MimeType = cached.mimeType
			sh.Data = cached.data
			continue
		}
		sheetData, err := readFileLimited(sheetSrc, MaxImageBytes)
		if err != nil {
			return config.CustomPet{}, fmt.Errorf("read spritesheet %q: %w", sh.RelPath, err)
		}
		totalBytes += int64(len(sheetData))
		if totalBytes > MaxBundleTotalBytes {
			return config.CustomPet{}, fmt.Errorf("%w: bundle spritesheets exceed %d MiB", ErrTooLarge, MaxBundleTotalBytes/(1024*1024))
		}
		if !ValidateImagePayload(ext, sheetData) {
			return config.CustomPet{}, fmt.Errorf("spritesheet %q content does not match %s format", sh.RelPath, ext)
		}
		loadedByPath[sheetSrc] = cachedFile{ext: ext, mimeType: mimeType, data: sheetData}
		sh.Ext = ext
		sh.MimeType = mimeType
		sh.Data = sheetData
	}

	fallbackName := filepath.Base(bundleDir)
	return s.stageBundle(manifest, manifestRaw, plan, fallbackName)
}

// ImportBundleFromZIP imports a .codex-pet / .zip archive uploaded from the browser.
func (s *Store) ImportBundleFromZIP(zipData []byte, archiveName string) (config.CustomPet, error) {
	if len(zipData) == 0 {
		return config.CustomPet{}, fmt.Errorf("bundle archive is empty")
	}
	if len(zipData) > MaxBundleTotalBytes+MaxManifestBytes+1024*1024 {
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

	plan, err := buildSheetPlan(manifest)
	if err != nil {
		return config.CustomPet{}, err
	}

	type cachedZipFile struct {
		ext      string
		mimeType string
		data     []byte
	}
	loadedByEntry := make(map[string]cachedZipFile, len(plan.Sheets))
	var totalBytes int64
	for i := range plan.Sheets {
		sh := &plan.Sheets[i]
		relSheet, ok := cleanRelativeZipPath(sh.RelPath)
		if !ok {
			return config.CustomPet{}, fmt.Errorf("%w: invalid spritesheetPath %q", ErrBadPath, sh.RelPath)
		}
		targetKey := relSheet
		if manifestDir != "" {
			targetKey = manifestDir + "/" + relSheet
		}
		matchedKey := targetKey
		sheetEntry := entries[targetKey]
		if sheetEntry == nil {
			// Case-insensitive lookup fallback for cross-platform archives.
			lowerTarget := strings.ToLower(targetKey)
			for k, f := range entries {
				if strings.ToLower(k) == lowerTarget {
					sheetEntry = f
					matchedKey = k
					break
				}
			}
		}
		if sheetEntry == nil {
			return config.CustomPet{}, fmt.Errorf("spritesheet %q not found in bundle", sh.RelPath)
		}
		if cached, ok := loadedByEntry[matchedKey]; ok {
			sh.Ext = cached.ext
			sh.MimeType = cached.mimeType
			sh.Data = cached.data
			continue
		}
		ext, mimeType, ok := ClassifyImageExt(sheetEntry.Name)
		if !ok || ext == ".svg" {
			return config.CustomPet{}, fmt.Errorf("unsupported bundle spritesheet type: %s", filepath.Ext(sheetEntry.Name))
		}
		sheetData, err := readZipFileLimited(sheetEntry, MaxImageBytes)
		if err != nil {
			return config.CustomPet{}, fmt.Errorf("read spritesheet %q: %w", sh.RelPath, err)
		}
		totalBytes += int64(len(sheetData))
		if totalBytes > MaxBundleTotalBytes {
			return config.CustomPet{}, fmt.Errorf("%w: bundle spritesheets exceed %d MiB", ErrTooLarge, MaxBundleTotalBytes/(1024*1024))
		}
		if !ValidateImagePayload(ext, sheetData) {
			return config.CustomPet{}, fmt.Errorf("spritesheet %q content does not match %s format", sh.RelPath, ext)
		}
		loadedByEntry[matchedKey] = cachedZipFile{ext: ext, mimeType: mimeType, data: sheetData}
		sh.Ext = ext
		sh.MimeType = mimeType
		sh.Data = sheetData
	}

	fallbackName := strings.TrimSuffix(filepath.Base(archiveName), filepath.Ext(archiveName))
	if manifestDir != "" {
		fallbackName = path.Base(manifestDir)
	}
	return s.stageBundle(manifest, manifestRaw, plan, fallbackName)
}

func assignStagedSheetNames(plan *resolvedSheetPlan) (*loadedSheetAsset, error) {
	// 分配安全的平铺落盘文件名（主图集始终使用 "spritesheet<ext>"），供导入落盘、内置加载与导出映射复用。
	var primary *loadedSheetAsset
	stagedByRel := make(map[string]string, len(plan.Sheets))
	extraIdx := 1
	for i := range plan.Sheets {
		sh := &plan.Sheets[i]
		if sh.IsPrimary {
			primary = sh
			sh.StagedName = "spritesheet" + sh.Ext
			normRel := strings.ToLower(strings.ReplaceAll(sh.RelPath, "\\", "/"))
			stagedByRel[normRel] = sh.StagedName
		}
	}
	if primary == nil && len(plan.Sheets) > 0 {
		primary = &plan.Sheets[0]
		primary.IsPrimary = true
		primary.StagedName = "spritesheet" + primary.Ext
		normRel := strings.ToLower(strings.ReplaceAll(primary.RelPath, "\\", "/"))
		stagedByRel[normRel] = primary.StagedName
	}
	if primary == nil {
		return nil, fmt.Errorf("bundle has no spritesheets")
	}
	for i := range plan.Sheets {
		sh := &plan.Sheets[i]
		if sh.StagedName != "" {
			continue
		}
		normRel := strings.ToLower(strings.ReplaceAll(sh.RelPath, "\\", "/"))
		if existing, ok := stagedByRel[normRel]; ok {
			sh.StagedName = existing
			continue
		}
		sh.StagedName = sanitizeSheetFileSlug(sh.Key, extraIdx) + sh.Ext
		extraIdx++
		stagedByRel[normRel] = sh.StagedName
	}
	return primary, nil
}

func (s *Store) stageBundle(manifest *PetManifest, manifestRaw []byte, plan resolvedSheetPlan, fallbackLabel string) (config.CustomPet, error) {
	primary, err := assignStagedSheetNames(&plan)
	if err != nil {
		return config.CustomPet{}, err
	}

	sprite, err := buildBundleSprite(manifest, plan)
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

	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return config.CustomPet{}, fmt.Errorf("stage bundle dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }

	written := make(map[string]bool, len(plan.Sheets))
	for _, sh := range plan.Sheets {
		if written[sh.StagedName] {
			continue
		}
		if err := os.WriteFile(filepath.Join(tmpDir, sh.StagedName), sh.Data, 0600); err != nil {
			cleanup()
			return config.CustomPet{}, fmt.Errorf("write bundle spritesheet %q: %w", sh.StagedName, err)
		}
		written[sh.StagedName] = true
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
		FileName: primary.StagedName,
		MimeType: primary.MimeType,
		Kind:     "bundle",
		Sprite:   sprite,
	}
	if manifest.FPS != nil && *manifest.FPS > 0 {
		pet.SpriteFPS = *manifest.FPS
	}
	return pet, nil
}

func isAllowedPetAssetFile(pet config.CustomPet, reqFileName string) bool {
	if reqFileName == pet.FileName {
		return true
	}
	if pet.Kind == "bundle" && pet.Sprite != nil {
		for _, sh := range pet.Sprite.Sheets {
			if sh.FileName == reqFileName {
				return true
			}
		}
	}
	return false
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
	if !isAllowedPetAssetFile(pet, reqFileName) {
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
	_, mimeType, ok := ClassifyImageExt(reqFileName)
	if !ok {
		return "", "", ErrBadPath
	}
	return canonTarget, mimeType, nil
}

// manifestExtraAllowlist lists the read-only v3 extension keys exposed through
// GET /api/pet/manifest/{id}. Host paths and arbitrary unknown keys are never leaked.
var manifestExtraAllowlist = []string{
	"schemaVersion",
	"description",
	"locomotion",
	"persona",
	"stats",
	"combat",
	"skills",
	"puzzle",
	"rpg",
}

func filterManifestExtras(raw []byte) (map[string]any, error) {
	cleaned := bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	var parsed map[string]any
	if err := json.Unmarshal(cleaned, &parsed); err != nil {
		return nil, fmt.Errorf("invalid pet.json: %w", err)
	}
	out := make(map[string]any)
	for _, key := range manifestExtraAllowlist {
		if v, exists := parsed[key]; exists && v != nil {
			out[key] = v
		}
	}
	return out, nil
}

// ReadManifestExtras reads pet.json for a custom bundle and extracts only the
// allowlisted v3 extension sections. Non-bundle pets return an empty map.
func (s *Store) ReadManifestExtras(pet config.CustomPet) (map[string]any, error) {
	if !IsValidUUID(pet.ID) {
		return nil, ErrBadUUID
	}
	if pet.Kind != "bundle" {
		return map[string]any{}, nil
	}
	target := filepath.Join(s.root, pet.ID, "pet.json")
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrSymlink
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotFound
	}
	if info.Size() > MaxManifestBytes {
		return nil, ErrTooLarge
	}
	canonRoot, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		return nil, ErrNotFound
	}
	canonTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return nil, ErrNotFound
	}
	if !isStrictlyInside(canonTarget, canonRoot) {
		return nil, ErrBadPath
	}
	raw, err := readFileLimited(canonTarget, MaxManifestBytes)
	if err != nil {
		return nil, err
	}
	return filterManifestExtras(raw)
}

func sanitizeExportFileName(label, fallbackID string) string {
	s := safeKeyRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(label)), "-")
	s = strings.Trim(s, "-_")
	if len(s) > 48 {
		s = strings.Trim(s[:48], "-_")
	}
	if s == "" {
		fb := safeKeyRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(fallbackID)), "-")
		fb = strings.Trim(fb, "-_")
		if len(fb) > 16 {
			fb = fb[:16]
		}
		if fb == "" {
			s = "pet"
		} else {
			s = "pet-" + fb
		}
	}
	return s + ".codex-pet"
}

func writeCleanZipEntry(zw *zip.Writer, relPath string, data []byte) error {
	cleanPath, ok := cleanRelativeZipPath(relPath)
	if !ok {
		return fmt.Errorf("%w: unsafe export entry %q", ErrBadPath, relPath)
	}
	hdr := &zip.FileHeader{
		Name:   cleanPath,
		Method: zip.Deflate,
	}
	hdr.SetMode(0o644)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("create zip entry %q: %w", cleanPath, err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("write zip entry %q: %w", cleanPath, err)
	}
	return nil
}

// ExportPetZIP 将自定义多图集 bundle 或单张静态图打包为可重新导入的标准 .codex-pet ZIP 归档。
// 多图集 bundle 会将磁盘平铺文件还原回 pet.json 声明的原始相对路径，保证导出->再导入零错误闭环。
func (s *Store) ExportPetZIP(pet config.CustomPet) ([]byte, string, error) {
	if !IsValidUUID(pet.ID) {
		return nil, "", ErrBadUUID
	}
	exportName := sanitizeExportFileName(pet.Label, pet.ID)

	if pet.Kind != "bundle" {
		ext, _, ok := ClassifyImageExt(pet.FileName)
		if !ok || ext == ".svg" {
			return nil, "", fmt.Errorf("%w: svg single-image cannot be exported as a .codex-pet bundle", ErrBadPath)
		}
		absPath, _, err := s.ResolveAssetPath(pet, pet.FileName)
		if err != nil {
			return nil, "", err
		}
		imgData, err := readFileLimited(absPath, MaxImageBytes)
		if err != nil {
			return nil, "", err
		}
		safeRel, ok := cleanRelativeZipPath(pet.FileName)
		if !ok {
			return nil, "", ErrBadPath
		}
		minimal := map[string]any{
			"schemaVersion":   3,
			"id":              pet.ID,
			"displayName":     CapPetLabel(pet.Label, "Custom Pet"),
			"spritesheetPath": safeRel,
		}
		manifestRaw, err := json.MarshalIndent(minimal, "", "  ")
		if err != nil {
			return nil, "", fmt.Errorf("encode export manifest: %w", err)
		}
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		if err := writeCleanZipEntry(zw, "pet.json", manifestRaw); err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		if err := writeCleanZipEntry(zw, safeRel, imgData); err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		if err := zw.Close(); err != nil {
			return nil, "", fmt.Errorf("finalize export zip: %w", err)
		}
		return buf.Bytes(), exportName, nil
	}

	manifestPath := filepath.Join(s.root, pet.ID, "pet.json")
	info, err := os.Lstat(manifestPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, "", ErrSymlink
	}
	if !info.Mode().IsRegular() {
		return nil, "", ErrNotFound
	}
	if info.Size() > MaxManifestBytes {
		return nil, "", ErrTooLarge
	}
	canonRoot, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		return nil, "", ErrNotFound
	}
	canonManifest, err := filepath.EvalSymlinks(manifestPath)
	if err != nil {
		return nil, "", ErrNotFound
	}
	if !isStrictlyInside(canonManifest, canonRoot) {
		return nil, "", ErrBadPath
	}
	manifestRaw, err := readFileLimited(canonManifest, MaxManifestBytes)
	if err != nil {
		return nil, "", err
	}
	manifest, err := parseAndValidateManifest(manifestRaw)
	if err != nil {
		return nil, "", err
	}
	plan, err := buildSheetPlan(manifest)
	if err != nil {
		return nil, "", err
	}
	// 优先按扩展名复用 assignStagedSheetNames 推算确定性落盘名；若磁盘元数据记录了显式 FileName 则优先使用。
	for i := range plan.Sheets {
		sh := &plan.Sheets[i]
		if ext, _, ok := ClassifyImageExt(sh.RelPath); ok {
			sh.Ext = ext
		}
	}
	if _, err := assignStagedSheetNames(&plan); err != nil {
		return nil, "", err
	}
	for i := range plan.Sheets {
		sh := &plan.Sheets[i]
		if pet.Sprite != nil && pet.Sprite.Sheets != nil {
			if meta, ok := pet.Sprite.Sheets[sh.Key]; ok && meta.FileName != "" {
				sh.StagedName = meta.FileName
				continue
			}
		}
		if (!plan.MultiSheet || sh.IsPrimary) && pet.FileName != "" {
			sh.StagedName = pet.FileName
		}
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if err := writeCleanZipEntry(zw, "pet.json", manifestRaw); err != nil {
		_ = zw.Close()
		return nil, "", err
	}
	seenRel := map[string]bool{"pet.json": true}
	var totalBytes int64
	for _, sh := range plan.Sheets {
		cleanRel, ok := cleanRelativeZipPath(sh.RelPath)
		if !ok {
			_ = zw.Close()
			return nil, "", fmt.Errorf("%w: invalid sheet path %q", ErrBadPath, sh.RelPath)
		}
		if seenRel[cleanRel] {
			continue
		}
		absPath, _, err := s.ResolveAssetPath(pet, sh.StagedName)
		if err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		data, err := readFileLimited(absPath, MaxImageBytes)
		if err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		totalBytes += int64(len(data))
		if totalBytes > MaxBundleTotalBytes {
			_ = zw.Close()
			return nil, "", fmt.Errorf("%w: bundle exceeds %d MiB", ErrTooLarge, MaxBundleTotalBytes/(1024*1024))
		}
		if err := writeCleanZipEntry(zw, cleanRel, data); err != nil {
			_ = zw.Close()
			return nil, "", err
		}
		seenRel[cleanRel] = true
	}
	if err := zw.Close(); err != nil {
		return nil, "", fmt.Errorf("finalize export zip: %w", err)
	}
	return buf.Bytes(), exportName, nil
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

func validateRelativeAssetPath(p, fieldName string) error {
	if strings.ContainsRune(p, 0) ||
		strings.HasPrefix(p, "/") ||
		strings.HasPrefix(p, "\\") ||
		strings.Contains(p, "..") ||
		drivePrefRe.MatchString(p) ||
		len(p) > 255 {
		return fmt.Errorf("%w: invalid %s", ErrBadPath, fieldName)
	}
	return nil
}

func validateFrame(f *PetManifestFrame, ctx string) error {
	if f == nil {
		return nil
	}
	if f.Width <= 0 || f.Width > MaxFrameDimension ||
		f.Height <= 0 || f.Height > MaxFrameDimension {
		return fmt.Errorf("invalid %s frame dimensions (%dx%d)", ctx, f.Width, f.Height)
	}
	return nil
}

func validateFPS(fps float64, ctx string) error {
	if math.IsNaN(fps) || math.IsInf(fps, 0) || fps <= 0 || fps > MaxFPS {
		return fmt.Errorf("invalid %s fps %v (must be in (0, %v])", ctx, fps, MaxFPS)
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
		if err := validateRelativeAssetPath(m.SpritesheetPath, "spritesheetPath"); err != nil {
			return nil, err
		}
	}
	if err := validateFrame(m.Frame, "manifest"); err != nil {
		return nil, err
	}
	if m.FPS != nil {
		if err := validateFPS(*m.FPS, "manifest"); err != nil {
			return nil, err
		}
	}
	if len(m.Sheets) > MaxBundleSheets {
		return nil, fmt.Errorf("too many sheets (%d > %d)", len(m.Sheets), MaxBundleSheets)
	}
	for key, sh := range m.Sheets {
		if strings.TrimSpace(key) == "" || len(key) > 64 {
			return nil, fmt.Errorf("invalid sheet name %q", key)
		}
		effPath := sh.EffectivePath()
		if effPath == "" {
			return nil, fmt.Errorf("sheet %q path is required", key)
		}
		if err := validateRelativeAssetPath(effPath, "sheet "+key+" path"); err != nil {
			return nil, err
		}
		if err := validateFrame(sh.Frame, "sheet "+key); err != nil {
			return nil, err
		}
		if sh.FPS != nil {
			if err := validateFPS(*sh.FPS, "sheet "+key); err != nil {
				return nil, err
			}
		}
	}
	if len(m.Animations) > MaxAnimations {
		return nil, fmt.Errorf("too many animations (%d > %d)", len(m.Animations), MaxAnimations)
	}
	for name, anim := range m.Animations {
		if strings.TrimSpace(name) == "" || len(name) > 64 {
			return nil, fmt.Errorf("invalid animation name %q", name)
		}
		if anim.Sheet != "" {
			if len(m.Sheets) == 0 {
				return nil, fmt.Errorf("animation %q references sheet %q but no sheets are declared", name, anim.Sheet)
			}
			if _, ok := m.Sheets[anim.Sheet]; !ok {
				return nil, fmt.Errorf("animation %q references unknown sheet %q", name, anim.Sheet)
			}
		}
		if anim.Row < 0 || anim.Row > MaxAnimationRow {
			return nil, fmt.Errorf("animation %q row %d out of bounds", name, anim.Row)
		}
		if anim.Col < 0 || anim.Col > MaxAnimationFrames {
			return nil, fmt.Errorf("animation %q col %d out of bounds", name, anim.Col)
		}
		if anim.Frames <= 0 || anim.Frames > MaxAnimationFrames {
			return nil, fmt.Errorf("animation %q frames %d out of bounds", name, anim.Frames)
		}
		if anim.FPS != 0 {
			if err := validateFPS(anim.FPS, "animation "+name); err != nil {
				return nil, err
			}
		}
		if len(anim.FrameDurationsMs) > MaxAnimationFrames {
			return nil, fmt.Errorf("animation %q has too many frameDurationsMs", name)
		}
		for _, ms := range anim.FrameDurationsMs {
			if math.IsNaN(ms) || math.IsInf(ms, 0) || ms <= 0 || ms > MaxFrameDurationMs {
				return nil, fmt.Errorf("animation %q has invalid frame duration %v", name, ms)
			}
		}
		if anim.Next != "" {
			if _, ok := m.Animations[anim.Next]; !ok {
				return nil, fmt.Errorf("animation %q next target %q not found in animations", name, anim.Next)
			}
		}
		if len(anim.Tags) > MaxAnimationTags {
			return nil, fmt.Errorf("animation %q has too many tags (%d > %d)", name, len(anim.Tags), MaxAnimationTags)
		}
		cleanTags := make([]string, 0, len(anim.Tags))
		for _, tag := range anim.Tags {
			t := strings.TrimSpace(tag)
			if t == "" {
				continue
			}
			if len(t) > 32 {
				return nil, fmt.Errorf("animation %q tag %q exceeds 32 chars", name, t)
			}
			cleanTags = append(cleanTags, t)
		}
		if len(cleanTags) > 0 {
			anim.Tags = cleanTags
		} else {
			anim.Tags = nil
		}
		if anim.Label != "" {
			anim.Label = CapPetLabel(anim.Label, "")
		}
		m.Animations[name] = anim
	}
	if len(m.Triggers) > MaxTriggerEntries {
		return nil, fmt.Errorf("too many triggers (%d > %d)", len(m.Triggers), MaxTriggerEntries)
	}
	for trigKey, targets := range m.Triggers {
		if strings.TrimSpace(trigKey) == "" || len(trigKey) > 64 {
			return nil, fmt.Errorf("invalid trigger name %q", trigKey)
		}
		if len(targets) > MaxTriggerTargets {
			return nil, fmt.Errorf("trigger %q has too many targets (%d > %d)", trigKey, len(targets), MaxTriggerTargets)
		}
		for _, target := range targets {
			if len(target) > 64 {
				return nil, fmt.Errorf("trigger %q target %q exceeds 64 chars", trigKey, target)
			}
		}
	}
	ApplyCodexPetDefaults(&m)
	return &m, nil
}

func resolveBundlePathOnDisk(rawPath, bundleDir string) (sheetPath, ext, mimeType string, err error) {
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

func buildBundleSprite(manifest *PetManifest, plan resolvedSheetPlan) (*config.CustomPetSprite, error) {
	// Single-sheet manifestless bundle (Tier 3 auto-detection in frontend).
	if !plan.MultiSheet && manifest.Frame == nil {
		return nil, nil
	}

	defaultFPS := CodexPetDefaultFPS
	if manifest.FPS != nil && *manifest.FPS > 0 {
		defaultFPS = *manifest.FPS
	}

	builtSheets := make(map[string]config.CustomPetSheet, len(plan.Sheets))
	var primarySheet config.CustomPetSheet
	hasPrimary := false

	for _, sh := range plan.Sheets {
		if sh.Frame == nil {
			return nil, fmt.Errorf("sheet %q requires frame dimensions", sh.Key)
		}
		w, h, ok := ReadImageDimensions(sh.Data)
		if !ok {
			return nil, fmt.Errorf("unable to decode spritesheet %q dimensions", sh.RelPath)
		}
		fw, fh := sh.Frame.Width, sh.Frame.Height
		if w%fw != 0 || h%fh != 0 {
			return nil, fmt.Errorf("spritesheet %q dimensions %dx%d are not evenly divisible by frame size %dx%d", sh.RelPath, w, h, fw, fh)
		}
		shFPS := defaultFPS
		if sh.FPS != nil && *sh.FPS > 0 {
			shFPS = *sh.FPS
		}
		cs := config.CustomPetSheet{
			FileName:    sh.StagedName,
			MimeType:    sh.MimeType,
			FrameWidth:  fw,
			FrameHeight: fh,
			Columns:     w / fw,
			Rows:        h / fh,
			SheetWidth:  w,
			SheetHeight: h,
			FPS:         shFPS,
		}
		if plan.MultiSheet {
			builtSheets[sh.Key] = cs
		}
		if sh.IsPrimary || !hasPrimary {
			primarySheet = cs
			hasPrimary = true
		}
	}

	if len(manifest.Animations) > 0 {
		for name, anim := range manifest.Animations {
			targetSheet := primarySheet
			sheetDesc := "primary"
			if plan.MultiSheet {
				sheetKey := anim.Sheet
				if sheetKey == "" {
					sheetKey = plan.DefaultKey
				}
				cs, ok := builtSheets[sheetKey]
				if !ok {
					return nil, fmt.Errorf("animation %q references unknown sheet %q", name, sheetKey)
				}
				targetSheet = cs
				sheetDesc = sheetKey
			}
			if anim.Row >= targetSheet.Rows {
				return nil, fmt.Errorf("animation %q row %d exceeds sheet %q rows (%d)", name, anim.Row, sheetDesc, targetSheet.Rows)
			}
			if anim.Col+anim.Frames > targetSheet.Columns {
				return nil, fmt.Errorf("animation %q col %d + frames %d exceeds sheet %q columns (%d)", name, anim.Col, anim.Frames, sheetDesc, targetSheet.Columns)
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

	var triggers map[string][]string
	if len(manifest.Triggers) > 0 {
		triggers = make(map[string][]string, len(manifest.Triggers))
		for k, v := range manifest.Triggers {
			if len(v) > 0 {
				triggers[k] = append([]string(nil), v...)
			}
		}
		if len(triggers) == 0 {
			triggers = nil
		}
	}

	sp := &config.CustomPetSprite{
		FrameWidth:       primarySheet.FrameWidth,
		FrameHeight:      primarySheet.FrameHeight,
		Columns:          primarySheet.Columns,
		Rows:             primarySheet.Rows,
		SheetWidth:       primarySheet.SheetWidth,
		SheetHeight:      primarySheet.SheetHeight,
		FPS:              defaultFPS,
		DefaultAnimation: manifest.DefaultAnimation,
		Animations:       manifest.Animations,
		Triggers:         triggers,
	}
	if plan.MultiSheet {
		sp.DefaultSheet = plan.DefaultKey
		sp.Sheets = builtSheets
	}
	return sp, nil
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
