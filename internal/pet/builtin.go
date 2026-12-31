package pet

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tinylab/tinylab/internal/config"
)

const (
	// DefaultBuiltinLabel 是默认内置宠 Neko Ojousama 的展示名。
	DefaultBuiltinLabel = "Neko Ojousama"
	// DefaultBuiltinPrimaryFile 是默认内置宠的主图集平铺文件名。
	DefaultBuiltinPrimaryFile = "spritesheet.webp"
	// DefaultBuiltinExportName 是默认内置宠导出的 .codex-pet 文件名。
	DefaultBuiltinExportName = "neko-ojousama.codex-pet"
)

type builtinAssetEntry struct {
	relPath  string
	mimeType string
	data     []byte
}

type builtinBundleCache struct {
	fsys        fs.FS
	pet         BuiltinPet
	extras      map[string]any
	manifestRaw []byte
	// assets 仅保存已声明且经白名单校验的平铺文件名 -> 内嵌字节映射，拒绝任意路径读取。
	assets map[string]builtinAssetEntry
	// exportOrder 保存按声明顺序去重后的原始相对路径清单（含 pet.json）。
	exportFiles []builtinExportEntry
}

type builtinExportEntry struct {
	relPath string
	data    []byte
}

var (
	builtinMu    sync.RWMutex
	builtinCache *builtinBundleCache
)

// SetBuiltinBundleFS 注入内嵌的默认内置宠目录 FS（如 web.Static 的 static/pet/builtin/neko-ojousama 子 FS），
// 并在注册时完成 manifest 与全部图集元数据的解析与白名单构建。传入 nil 将清空已注册缓存。
func SetBuiltinBundleFS(src fs.FS) error {
	if src == nil {
		builtinMu.Lock()
		builtinCache = nil
		builtinMu.Unlock()
		return nil
	}
	parsed, err := loadBuiltinBundle(src)
	if err != nil {
		return err
	}
	builtinMu.Lock()
	builtinCache = parsed
	builtinMu.Unlock()
	return nil
}

func readFSFileLimited(src fs.FS, relPath string, limit int64) ([]byte, error) {
	cleanRel, ok := cleanRelativeZipPath(relPath)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrBadPath, relPath)
	}
	f, err := src.Open(cleanRel)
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

func loadBuiltinBundle(src fs.FS) (*builtinBundleCache, error) {
	manifestRaw, err := readFSFileLimited(src, "pet.json", MaxManifestBytes)
	if err != nil {
		return nil, fmt.Errorf("read builtin pet.json: %w", err)
	}
	manifest, err := parseAndValidateManifest(manifestRaw)
	if err != nil {
		return nil, fmt.Errorf("parse builtin pet.json: %w", err)
	}
	plan, err := buildSheetPlan(manifest)
	if err != nil {
		return nil, fmt.Errorf("build builtin sheet plan: %w", err)
	}

	type cachedFile struct {
		ext      string
		mimeType string
		data     []byte
		relPath  string
	}
	loadedByRel := make(map[string]cachedFile, len(plan.Sheets))
	var totalBytes int64
	for i := range plan.Sheets {
		sh := &plan.Sheets[i]
		cleanRel, ok := cleanRelativeZipPath(sh.RelPath)
		if !ok {
			return nil, fmt.Errorf("%w: invalid builtin sheet path %q", ErrBadPath, sh.RelPath)
		}
		if cached, hit := loadedByRel[strings.ToLower(cleanRel)]; hit {
			sh.Ext = cached.ext
			sh.MimeType = cached.mimeType
			sh.Data = cached.data
			sh.RelPath = cached.relPath
			continue
		}
		ext, mimeType, ok := ClassifyImageExt(cleanRel)
		if !ok || ext == ".svg" {
			return nil, fmt.Errorf("unsupported builtin spritesheet type: %s", filepath.Ext(cleanRel))
		}
		data, err := readFSFileLimited(src, cleanRel, MaxImageBytes)
		if err != nil {
			return nil, fmt.Errorf("read builtin sheet %q: %w", cleanRel, err)
		}
		totalBytes += int64(len(data))
		if totalBytes > MaxBundleTotalBytes {
			return nil, fmt.Errorf("%w: builtin bundle exceeds %d MiB", ErrTooLarge, MaxBundleTotalBytes/(1024*1024))
		}
		if !ValidateImagePayload(ext, data) {
			return nil, fmt.Errorf("builtin sheet %q payload mismatch for %s", cleanRel, ext)
		}
		loadedByRel[strings.ToLower(cleanRel)] = cachedFile{
			ext:      ext,
			mimeType: mimeType,
			data:     data,
			relPath:  cleanRel,
		}
		sh.Ext = ext
		sh.MimeType = mimeType
		sh.Data = data
		sh.RelPath = cleanRel
	}

	primary, err := assignStagedSheetNames(&plan)
	if err != nil {
		return nil, err
	}
	sprite, err := buildBundleSprite(manifest, plan)
	if err != nil {
		return nil, fmt.Errorf("build builtin sprite metadata: %w", err)
	}

	assets := make(map[string]builtinAssetEntry, len(plan.Sheets))
	seenExport := map[string]bool{"pet.json": true}
	exportFiles := []builtinExportEntry{{relPath: "pet.json", data: append([]byte(nil), manifestRaw...)}}
	for _, sh := range plan.Sheets {
		if _, exists := assets[sh.StagedName]; !exists {
			assets[sh.StagedName] = builtinAssetEntry{
				relPath:  sh.RelPath,
				mimeType: sh.MimeType,
				data:     sh.Data,
			}
		}
		if !seenExport[sh.RelPath] {
			seenExport[sh.RelPath] = true
			exportFiles = append(exportFiles, builtinExportEntry{
				relPath: sh.RelPath,
				data:    sh.Data,
			})
		}
	}

	extras, err := filterManifestExtras(manifestRaw)
	if err != nil {
		return nil, fmt.Errorf("extract builtin manifest extras: %w", err)
	}

	label := CapPetLabel(manifest.DisplayName, DefaultBuiltinLabel)
	defaultFPS := CodexPetDefaultFPS
	if manifest.FPS != nil && *manifest.FPS > 0 {
		defaultFPS = *manifest.FPS
	}

	pet := BuiltinPet{
		ID:        config.DefaultBuiltinID,
		Label:     label,
		URL:       "/api/pet/assets/" + config.DefaultBuiltinID + "/" + primary.StagedName,
		MimeType:  primary.MimeType,
		Kind:      "bundle",
		FileName:  primary.StagedName,
		Sprite:    sprite,
		SpriteFPS: defaultFPS,
	}

	return &builtinBundleCache{
		fsys:        src,
		pet:         pet,
		extras:      extras,
		manifestRaw: manifestRaw,
		assets:      assets,
		exportFiles: exportFiles,
	}, nil
}

func cloneBuiltinPet(in BuiltinPet) BuiltinPet {
	out := in
	if in.Sprite != nil {
		out.Sprite = cloneCustomPetSprite(in.Sprite)
	}
	return out
}

func cloneCustomPetSprite(in *config.CustomPetSprite) *config.CustomPetSprite {
	if in == nil {
		return nil
	}
	sp := *in
	if len(in.Sheets) > 0 {
		sp.Sheets = make(map[string]config.CustomPetSheet, len(in.Sheets))
		for k, sh := range in.Sheets {
			sp.Sheets[k] = sh
		}
	}
	if len(in.Animations) > 0 {
		sp.Animations = make(map[string]config.SpriteAnimation, len(in.Animations))
		for k, anim := range in.Animations {
			ac := anim
			if len(anim.FrameDurationsMs) > 0 {
				ac.FrameDurationsMs = append([]float64(nil), anim.FrameDurationsMs...)
			}
			if anim.Loop != nil {
				lv := *anim.Loop
				ac.Loop = &lv
			}
			if len(anim.Tags) > 0 {
				ac.Tags = append([]string(nil), anim.Tags...)
			}
			sp.Animations[k] = ac
		}
	}
	if len(in.Triggers) > 0 {
		sp.Triggers = make(map[string][]string, len(in.Triggers))
		for k, targets := range in.Triggers {
			sp.Triggers[k] = append([]string(nil), targets...)
		}
	}
	return &sp
}

func cloneExtrasMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func builtinPetsSnapshot() []BuiltinPet {
	builtinMu.RLock()
	cache := builtinCache
	builtinMu.RUnlock()
	if cache != nil {
		return []BuiltinPet{cloneBuiltinPet(cache.pet)}
	}
	return []BuiltinPet{
		{
			ID:       config.DefaultBuiltinID,
			Label:    DefaultBuiltinLabel,
			URL:      "/api/pet/assets/" + config.DefaultBuiltinID + "/" + DefaultBuiltinPrimaryFile,
			MimeType: "image/webp",
			Kind:     "bundle",
			FileName: DefaultBuiltinPrimaryFile,
		},
	}
}

func builtinManifestExtras(id string) (map[string]any, bool) {
	if id != config.DefaultBuiltinID {
		return nil, false
	}
	builtinMu.RLock()
	cache := builtinCache
	builtinMu.RUnlock()
	if cache == nil {
		return nil, false
	}
	return cloneExtrasMap(cache.extras), true
}

// ReadBuiltinAsset 按白名单读取默认内置宠的图集文件字节，严格拒绝路径穿越与未声明文件名。
func ReadBuiltinAsset(fileName string) ([]byte, string, error) {
	if fileName == "" || strings.ContainsAny(fileName, "/\\\x00") || filepath.Clean(fileName) != fileName {
		return nil, "", ErrBadPath
	}
	builtinMu.RLock()
	cache := builtinCache
	builtinMu.RUnlock()
	if cache == nil {
		return nil, "", ErrNotFound
	}
	entry, ok := cache.assets[fileName]
	if !ok {
		return nil, "", ErrNotFound
	}
	return entry.data, entry.mimeType, nil
}

// ExportBuiltinZIP 将默认内置宠打包为标准 .codex-pet ZIP 字节流，保留原始相对路径（pet.json、spritesheet.webp、sheets/*.webp）。
func ExportBuiltinZIP() ([]byte, string, error) {
	builtinMu.RLock()
	cache := builtinCache
	builtinMu.RUnlock()
	if cache == nil {
		return nil, "", ErrNotFound
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range cache.exportFiles {
		if err := writeCleanZipEntry(zw, entry.relPath, entry.data); err != nil {
			_ = zw.Close()
			return nil, "", err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", fmt.Errorf("finalize builtin zip: %w", err)
	}
	return buf.Bytes(), DefaultBuiltinExportName, nil
}
