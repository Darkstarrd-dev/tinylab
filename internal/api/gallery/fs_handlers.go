// Code in this file: gallery filesystem handlers + helpers. Frontend: gallery.js.
//
// Path capability contract (docs/audit_fix.md F-03/F-30, B-4): the browser never
// submits server-side paths. Directory listings are bound to a server-issued
// directory grant (open-dir / paste-paths); file reads resolve through
// assetId (TempStore), sourceId+entryPath (archive bridge), or a
// grantId+rel combination. Raw `path` parameters are rejected with 410, and
// no response contains an absolute filesystem path.
package gallery

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/archive"
	"github.com/tinylab/tinylab/internal/fsutil"
	"github.com/tinylab/tinylab/internal/owner"
	"github.com/tinylab/tinylab/internal/pathgrant"
)

// Gallery-supported file extensions (mirrors gallery-state.js).
var galleryImgExts = map[string]bool{
	".webp": true, ".png": true, ".jpg": true, ".jpeg": true,
	".bmp": true, ".tiff": true, ".tif": true, ".avif": true, ".gif": true,
}
var galleryVidExts = map[string]bool{
	".mp4": true, ".webm": true, ".ogv": true, ".gif": true, ".webp": true,
}

// galleryKnownMIMEs 显式覆盖核心媒体扩展名，防止 Windows 精简/被改写的注册表
// 导致 mime.TypeByExtension 返回错误或空值。
var galleryKnownMIMEs = map[string]string{
	".mp4":  "video/mp4",
	".webm": "video/webm",
	".ogv":  "video/ogg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".avif": "image/avif",
	".bmp":  "image/bmp",
	".tif":  "image/tiff",
	".tiff": "image/tiff",
}

// galleryContentType 返回已知媒体或回退 MIME；若无法确定则返回空字符串，
// 让 http.ServeFile / http.ServeContent 自动执行 http.DetectContentType 嗅探，
// 避免过早硬设 application/octet-stream 屏蔽嗅探。
func galleryContentType(name, fallbackMIME string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ct, ok := galleryKnownMIMEs[ext]; ok {
		return ct
	}
	if fallbackMIME != "" && fallbackMIME != "application/octet-stream" {
		return fallbackMIME
	}
	if ext != "" {
		if ct := mime.TypeByExtension(ext); ct != "" {
			return ct
		}
	}
	return ""
}

const (
	archiveEntryCacheMaxEntries    = 4
	archiveEntryCacheMaxItemBytes  = 32 << 20 // 32 MiB
	archiveEntryCacheMaxTotalBytes = 64 << 20 // 64 MiB
	archiveEntryCacheTTL           = 60 * time.Second
)

type archiveEntryCacheItem struct {
	key       string
	ownerID   string
	data      []byte
	ctype     string
	cachedAt  time.Time
	expiresAt time.Time
}

// archiveEntryCache 为归档条目读取提供严格有界的内存 LRU 缓存，
// 避免浏览器对归档内视频/动图发起高频 Range 请求时重复解压整条数据。
type archiveEntryCache struct {
	mu         sync.Mutex
	ll         *list.List
	items      map[string]*list.Element
	totalBytes int64
}

func newArchiveEntryCache() *archiveEntryCache {
	return &archiveEntryCache{
		ll:    list.New(),
		items: make(map[string]*list.Element, archiveEntryCacheMaxEntries),
	}
}

func (c *archiveEntryCache) get(key string) ([]byte, string, time.Time, bool) {
	if c == nil {
		return nil, "", time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.items[key]
	if !ok {
		return nil, "", time.Time{}, false
	}
	it := elem.Value.(*archiveEntryCacheItem)
	if time.Now().After(it.expiresAt) {
		c.removeElementLocked(elem)
		return nil, "", time.Time{}, false
	}
	c.ll.MoveToFront(elem)
	return it.data, it.ctype, it.cachedAt, true
}

func (c *archiveEntryCache) put(ownerID, key string, data []byte, ctype string) time.Time {
	now := time.Now()
	if c == nil || len(data) == 0 || len(data) > archiveEntryCacheMaxItemBytes {
		return now
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.removeElementLocked(elem)
	}
	// 先淘汰已过期条目
	for elem := c.ll.Back(); elem != nil; {
		prev := elem.Prev()
		if now.After(elem.Value.(*archiveEntryCacheItem).expiresAt) {
			c.removeElementLocked(elem)
		}
		elem = prev
	}
	size := int64(len(data))
	for c.ll.Len() >= archiveEntryCacheMaxEntries || (c.totalBytes+size > archiveEntryCacheMaxTotalBytes && c.ll.Len() > 0) {
		c.removeElementLocked(c.ll.Back())
	}
	it := &archiveEntryCacheItem{
		key:       key,
		ownerID:   ownerID,
		data:      data,
		ctype:     ctype,
		cachedAt:  now,
		expiresAt: now.Add(archiveEntryCacheTTL),
	}
	elem := c.ll.PushFront(it)
	c.items[key] = elem
	c.totalBytes += size
	return now
}

func (c *archiveEntryCache) clearOwner(ownerID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for elem := c.ll.Front(); elem != nil; {
		next := elem.Next()
		if elem.Value.(*archiveEntryCacheItem).ownerID == ownerID {
			c.removeElementLocked(elem)
		}
		elem = next
	}
}

func (c *archiveEntryCache) removeElementLocked(elem *list.Element) {
	if elem == nil {
		return
	}
	it := elem.Value.(*archiveEntryCacheItem)
	c.ll.Remove(elem)
	delete(c.items, it.key)
	c.totalBytes -= int64(len(it.data))
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
}

func isGalleryFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return galleryImgExts[ext] || galleryVidExts[ext]
}

func isGalleryZip(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".zip")
}

// galleryFsEntry represents a single file in a directory listing response.
// Path is deliberately absent: entries are addressed by grantId + relative
// path (or assetId for registered assets), never by an absolute path.
type galleryFsEntry struct {
	Name string `json:"name"`
	Rel  string `json:"rel"` // relative to the granted root dir
	Size int64  `json:"size"`
	Kind string `json:"kind"` // "image", "video", or "zip"
}

const maxGalleryScanFiles = 50000

// listGalleryFiles walks dir recursively and returns gallery-supported files
// with paths relative to dir (never absolute). It honors ctx cancellation every
// 256 visited entries and caps output at maxFiles (returning truncated=true).
func listGalleryFiles(ctx context.Context, dir string, maxFiles int) ([]galleryFsEntry, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var out []galleryFsEntry
	truncated := false
	visited := 0
	walkErr := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		visited++
		if visited&255 == 0 {
			if cErr := ctx.Err(); cErr != nil {
				return cErr
			}
		}
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		rel, _ := filepath.Rel(dir, path)
		if rel == "" {
			rel = name
		}
		rel = filepath.ToSlash(rel)

		var kind string
		switch {
		case isGalleryZip(name):
			kind = "zip"
		case isGalleryFile(name):
			ext := strings.ToLower(filepath.Ext(name))
			if galleryVidExts[ext] {
				kind = "video"
			} else {
				kind = "image"
			}
		default:
			return nil
		}

		if maxFiles > 0 && len(out) >= maxFiles {
			truncated = true
			return fs.SkipAll
		}

		var size int64
		if info, e := d.Info(); e == nil {
			size = info.Size()
		}
		out = append(out, galleryFsEntry{
			Name: name,
			Rel:  rel,
			Size: size,
			Kind: kind,
		})
		return nil
	})
	if walkErr != nil {
		return nil, false, walkErr
	}
	return out, truncated, nil
}

// galleryOpenDir shows a native directory picker, registers the picked
// directory as an owner-bound grant, and returns the relative file listing
// plus the grant id.
// POST /api/gallery/open-dir → { grantId, files: [...] }
func (h *Handler) galleryOpenDir(w http.ResponseWriter, r *http.Request) {
	ownerID := owner.From(r.Context())
	if ownerID == "" {
		apibase.WriteAPIError(w, http.StatusForbidden, "request has no owner identity")
		return
	}
	dirPath, err := fsutil.OpenDirectoryPicker()
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "picker failed: "+err.Error())
		return
	}
	if dirPath == "" {
		// User cancelled.
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"grantId": "", "files": []galleryFsEntry{}})
		return
	}

	g, err := h.grants.Grant(ownerID, []pathgrant.Operation{pathgrant.OpRead, pathgrant.OpWrite, pathgrant.OpDelete}, dirPath, true, false)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "directory grant failed: "+err.Error())
		return
	}

	files, truncated, err := listGalleryFiles(r.Context(), g.Path, maxGalleryScanFiles)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "scan directory failed: "+err.Error())
		return
	}
	h.d.Logger.Info("gallery: opened dir, %d supported files (grant %s, truncated=%v)", len(files), g.ID, truncated)

	resp := map[string]any{"grantId": g.ID, "files": files}
	if truncated {
		resp["truncated"] = true
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// galleryListDir returns the recursive file listing for a granted directory.
// POST /api/gallery/list-dir { "grantId": "..." } → { grantId, files: [...] }
// The legacy raw { "dir": "..." } contract returns 410.
func (h *Handler) galleryListDir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Dir     string `json:"dir"` // legacy: rejected
		GrantID string `json:"grantId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "missing grantId")
		return
	}
	if req.Dir != "" {
		apibase.WriteAPIError(w, http.StatusGone, "raw directory paths are no longer accepted; use grantId from open-dir")
		return
	}
	ownerID := owner.From(r.Context())
	root, err := h.grants.Resolve(ownerID, req.GrantID, pathgrant.OpRead)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusForbidden, "directory grant denied or expired; re-open the folder")
		return
	}

	files, truncated, err := listGalleryFiles(r.Context(), root, maxGalleryScanFiles)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		apibase.WriteAPIError(w, http.StatusInternalServerError, "scan directory failed: "+err.Error())
		return
	}
	resp := map[string]any{"grantId": req.GrantID, "files": files}
	if truncated {
		resp["truncated"] = true
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// galleryServeFile serves a file by assetId, sourceId+entryPath, or
// grantId+rel. GET /api/gallery/file?assetId=... | ?sourceId=...&entryPath=...
// | ?grantId=...&rel=... — the legacy ?path= contract returns 410.
func (h *Handler) galleryServeFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("path") != "" {
		apibase.WriteAPIError(w, http.StatusGone, "raw file paths are no longer accepted; use assetId, sourceId+entryPath, or grantId+rel")
		return
	}
	ownerID := owner.From(r.Context())

	switch {
	case q.Get("assetId") != "":
		st, err := h.assetStore()
		if err != nil {
			apibase.WriteAPIError(w, http.StatusServiceUnavailable, "asset store unavailable")
			return
		}
		rc, ref, err := st.Open(ownerID, q.Get("assetId"))
		if err != nil {
			apibase.WriteAPIError(w, http.StatusNotFound, "asset not found")
			return
		}
		defer rc.Close()
		if rs, ok := rc.(io.ReadSeeker); ok {
			var modTime time.Time
			if sf, ok := rc.(interface{ Stat() (os.FileInfo, error) }); ok {
				if fi, err := sf.Stat(); err == nil {
					modTime = fi.ModTime()
				}
			}
			if ctype := galleryContentType(ref.Name, ref.MIME); ctype != "" {
				w.Header().Set("Content-Type", ctype)
			}
			w.Header().Set("Cache-Control", "private, max-age=300")
			w.Header().Set("Accept-Ranges", "bytes")
			_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
			http.ServeContent(w, r, ref.Name, modTime, rs)
			return
		}
		serveBlob(w, rc, ref.MIME, ref.Name, ref.Size)
		return

	case q.Get("sourceId") != "" && q.Get("entryPath") != "":
		if h.archive == nil {
			apibase.WriteAPIError(w, http.StatusServiceUnavailable, "archive source lookup is unavailable")
			return
		}
		sourceID := q.Get("sourceId")
		entryPath := q.Get("entryPath")
		src, ok := h.archive.ResolveSource(ownerID, sourceID)
		if !ok {
			apibase.WriteAPIError(w, http.StatusNotFound, "archive source not found or expired")
			return
		}
		cacheKey := ownerID + "\x00" + sourceID + "\x00" + entryPath
		data, ctype, modTime, hit := h.entryCache.get(cacheKey)
		if !hit {
			var err error
			data, ctype, err = h.archive.ReadEntry(r.Context(), src, entryPath, archive.DefaultBudget())
			if err != nil {
				apibase.WriteAPIError(w, http.StatusNotFound, "entry not found in source")
				return
			}
			modTime = h.entryCache.put(ownerID, cacheKey, data, ctype)
		}
		if resolvedCT := galleryContentType(entryPath, ctype); resolvedCT != "" {
			w.Header().Set("Content-Type", resolvedCT)
		}
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("Accept-Ranges", "bytes")
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		http.ServeContent(w, r, filepath.Base(entryPath), modTime, bytes.NewReader(data))
		return

	case q.Get("grantId") != "":
		rel := q.Get("rel")
		var p string
		var err error
		if rel == "" {
			p, err = h.grants.Resolve(ownerID, q.Get("grantId"), pathgrant.OpRead)
		} else {
			p, err = h.grants.ResolveChild(ownerID, q.Get("grantId"), rel, pathgrant.OpRead)
		}
		if err != nil {
			apibase.WriteAPIError(w, http.StatusForbidden, "grant denied or expired; re-open the folder")
			return
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			apibase.WriteAPIError(w, http.StatusNotFound, "file not found")
			return
		}
		if ct := galleryContentType(p, ""); ct != "" {
			w.Header().Set("Content-Type", ct)
		}
		w.Header().Set("Cache-Control", "private, max-age=300")
		// Explicit Accept-Ranges for video streaming: http.ServeFile already
		// handles Range requests, and private cache lets the browser reuse
		// buffered bytes across adjacent preloads and seeks.
		w.Header().Set("Accept-Ranges", "bytes")
		// Exempt long-lived video streams from the server's 300s WriteTimeout.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		http.ServeFile(w, r, p)
		return
	}
	apibase.WriteAPIError(w, http.StatusBadRequest, "assetId, sourceId+entryPath, or grantId+rel is required")
}

// serveBlob streams a temp asset to the response.
func serveBlob(w http.ResponseWriter, rc io.Reader, ctype, name string, size int64) {
	if resolved := galleryContentType(name, ctype); resolved != "" {
		ctype = resolved
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.Header().Set("Cache-Control", "no-store")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	io.Copy(w, rc)
}

// galleryDeleteFs deletes a file or directory inside a granted root.
// DELETE /api/gallery/fs { "grantId": "...", "rel": "...", "recursive": bool }
// The legacy { "path": "..." } contract returns 410.
func (h *Handler) galleryDeleteFs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path      string `json:"path"` // legacy: rejected
		GrantID   string `json:"grantId"`
		Rel       string `json:"rel"`
		Recursive bool   `json:"recursive"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "missing grantId or rel")
		return
	}
	if req.Path != "" {
		apibase.WriteAPIError(w, http.StatusGone, "raw paths are no longer accepted; use grantId + rel")
		return
	}
	ownerID := owner.From(r.Context())
	var target string
	var err error
	if req.Rel == "" {
		target, err = h.grants.Resolve(ownerID, req.GrantID, pathgrant.OpDelete)
	} else {
		target, err = h.grants.ResolveChild(ownerID, req.GrantID, req.Rel, pathgrant.OpDelete)
	}
	if err != nil {
		apibase.WriteAPIError(w, http.StatusForbidden, "grant denied or expired; re-open the folder")
		return
	}

	if req.Recursive {
		err = os.RemoveAll(target)
	} else {
		err = os.Remove(target)
	}
	if err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "delete failed: "+err.Error())
		return
	}
	h.grants.InvalidateChildCache(ownerID, req.GrantID)
	h.d.Logger.Info("gallery: deleted under grant %s (rel %q, recursive=%v)", req.GrantID, req.Rel, req.Recursive)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// galleryPastePaths reads file paths from the system clipboard (CF_HDROP on
// Windows) and registers each as an owner-bound grant. Returns only grant ids
// and metadata — never the paths.
// POST /api/gallery/paste-paths → { grants: [{pathGrantId, name, size, isDir, kind}] }
func (h *Handler) galleryPastePaths(w http.ResponseWriter, r *http.Request) {
	ownerID := owner.From(r.Context())
	if ownerID == "" {
		apibase.WriteAPIError(w, http.StatusForbidden, "request has no owner identity")
		return
	}
	paths := fsutil.GetClipboardFilePaths()
	infos := make([]grantInfo, 0, len(paths))
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		ops := []pathgrant.Operation{pathgrant.OpRead, pathgrant.OpWrite, pathgrant.OpDelete}
		g, err := h.grants.Grant(ownerID, ops, p, fi.IsDir(), false)
		if err != nil {
			continue
		}
		kind := "file"
		if fi.IsDir() {
			kind = "dir"
		} else if isGalleryZip(p) {
			kind = "zip"
		} else if isGalleryFile(p) {
			if galleryVidExts[strings.ToLower(filepath.Ext(p))] {
				kind = "video"
			} else {
				kind = "image"
			}
		}
		infos = append(infos, grantInfo{
			PathGrantID: g.ID,
			Name:        filepath.Base(g.Path),
			Size:        fi.Size(),
			IsDir:       fi.IsDir(),
			Kind:        kind,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"grants": infos})
}

// grantInfo is the browser-facing metadata for one registered path grant.
type grantInfo struct {
	PathGrantID string `json:"pathGrantId"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	IsDir       bool   `json:"isDir"`
	Kind        string `json:"kind,omitempty"`
}

// galleryOpenFolder opens the containing directory (or the directory itself)
// of a granted file in the platform file manager, selecting the file when
// supported. POST /api/gallery/open-folder { "grantId": "...", "rel": "..." }
func (h *Handler) galleryOpenFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"` // legacy: rejected
		GrantID string `json:"grantId"`
		Rel     string `json:"rel"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "missing grantId or rel")
		return
	}
	if req.Path != "" {
		apibase.WriteAPIError(w, http.StatusGone, "raw paths are no longer accepted; use grantId + rel")
		return
	}
	ownerID := owner.From(r.Context())
	var target string
	var err error
	if req.Rel == "" {
		target, err = h.grants.Resolve(ownerID, req.GrantID, pathgrant.OpRead)
	} else {
		target, err = h.grants.ResolveChild(ownerID, req.GrantID, req.Rel, pathgrant.OpRead)
	}
	if err != nil {
		apibase.WriteAPIError(w, http.StatusForbidden, "grant denied or expired; re-open the folder")
		return
	}
	if err := fsutil.OpenInFileManager(target); err != nil {
		apibase.WriteAPIError(w, http.StatusInternalServerError, "open folder: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}
