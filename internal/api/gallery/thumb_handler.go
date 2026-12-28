// Code in this file: Gallery 服务端缩略图生成与有界 LRU 缓存。
// Frontend: web/playground/static-pg/gallery/gallery-io.js。
package gallery

import (
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/archive"
	gallerylib "github.com/tinylab/tinylab/internal/gallery"
	"github.com/tinylab/tinylab/internal/owner"
	"github.com/tinylab/tinylab/internal/pathgrant"
)

const (
	thumbDefaultSize     = 300
	thumbMinSize         = 64
	thumbMaxSize         = 512
	thumbMaxRawBytes     = 100 << 20 // 100 MiB 单图读取上限
	thumbMaxDecodedDim   = 16384     // 与 internal/gallery/dimensions.go maxImageDim 一致
	thumbCacheMaxEntries = 256
	thumbCacheMaxBytes   = 24 << 20 // 24 MiB 总缓存字节上限
	thumbCacheTTL        = 10 * time.Minute
)

// thumbConcurrencyLimit 返回缩略图并发解码信号量容量：max(2, min(4, NumCPU/2))。
func thumbConcurrencyLimit() int {
	n := runtime.NumCPU() / 2
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}

type thumbCacheItem struct {
	key       string
	ownerID   string
	data      []byte
	etag      string
	expiresAt time.Time
}

// thumbCache 为服务端缩略图提供受条目数、总字节数与 TTL 三重约束的 LRU 内存缓存。
type thumbCache struct {
	mu         sync.Mutex
	ll         *list.List
	items      map[string]*list.Element
	totalBytes int64
}

func newThumbCache() *thumbCache {
	return &thumbCache{
		ll:    list.New(),
		items: make(map[string]*list.Element, 64),
	}
}

func (c *thumbCache) get(key string) ([]byte, string, bool) {
	if c == nil {
		return nil, "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.items[key]
	if !ok {
		return nil, "", false
	}
	it := elem.Value.(*thumbCacheItem)
	if time.Now().After(it.expiresAt) {
		c.removeElementLocked(elem)
		return nil, "", false
	}
	c.ll.MoveToFront(elem)
	return it.data, it.etag, true
}

func (c *thumbCache) put(ownerID, key string, data []byte, etag string) {
	if c == nil || len(data) == 0 || int64(len(data)) > thumbCacheMaxBytes {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.removeElementLocked(elem)
	}
	for elem := c.ll.Back(); elem != nil; {
		prev := elem.Prev()
		if now.After(elem.Value.(*thumbCacheItem).expiresAt) {
			c.removeElementLocked(elem)
		}
		elem = prev
	}
	size := int64(len(data))
	for c.ll.Len() >= thumbCacheMaxEntries || (c.totalBytes+size > thumbCacheMaxBytes && c.ll.Len() > 0) {
		c.removeElementLocked(c.ll.Back())
	}
	it := &thumbCacheItem{
		key:       key,
		ownerID:   ownerID,
		data:      data,
		etag:      etag,
		expiresAt: now.Add(thumbCacheTTL),
	}
	c.items[key] = c.ll.PushFront(it)
	c.totalBytes += size
}

func (c *thumbCache) clearOwner(ownerID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for elem := c.ll.Front(); elem != nil; {
		next := elem.Next()
		if ownerID == "" || elem.Value.(*thumbCacheItem).ownerID == ownerID {
			c.removeElementLocked(elem)
		}
		elem = next
	}
}

func (c *thumbCache) removeElementLocked(elem *list.Element) {
	if elem == nil {
		return
	}
	it := elem.Value.(*thumbCacheItem)
	c.ll.Remove(elem)
	delete(c.items, it.key)
	c.totalBytes -= int64(len(it.data))
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
}

func parseThumbSize(raw string) int {
	if raw == "" {
		return thumbDefaultSize
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return thumbDefaultSize
	}
	if n < thumbMinSize {
		return thumbMinSize
	}
	if n > thumbMaxSize {
		return thumbMaxSize
	}
	return n
}

func isUnsupportedThumbFormat(name string, data []byte) bool {
	if strings.EqualFold(filepath.Ext(name), ".avif") {
		return true
	}
	// ISO BMFF AVIF 魔数检测（ftypavif / ftypavis）
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		brand := string(data[8:12])
		if brand == "avif" || brand == "avis" {
			return true
		}
	}
	return false
}

func writeThumbUnsupported(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnsupportedMediaType)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error": "unsupported thumbnail format",
		"code":  "thumb.unsupported-format",
	})
}

func writeThumbBytes(w http.ResponseWriter, r *http.Request, data []byte, etag string) {
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// encodeThumbnail 将原始图片字节按最长边 <= maxSize 缩放并编码为 JPEG。
func encodeThumbnail(raw []byte, maxSize int) ([]byte, error) {
	if err := gallerylib.CheckImageSize(raw); err != nil {
		return nil, err
	}
	// 使用 image.DecodeConfig 预检全部已注册解码器（含 BMP）的画布尺寸，
	// 防止 CheckImageSize 未覆盖的容器头绕过解压炸弹防线。
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode image config: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, fmt.Errorf("empty image dimensions")
	}
	if cfg.Width > thumbMaxDecodedDim || cfg.Height > thumbMaxDecodedDim {
		return nil, fmt.Errorf("image too large: %dx%d (max %dx%d)", cfg.Width, cfg.Height, thumbMaxDecodedDim, thumbMaxDecodedDim)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("empty image bounds")
	}
	if w > thumbMaxDecodedDim || h > thumbMaxDecodedDim {
		return nil, fmt.Errorf("image too large: %dx%d (max %dx%d)", w, h, thumbMaxDecodedDim, thumbMaxDecodedDim)
	}

	var outImg image.Image = img
	if w > maxSize || h > maxSize {
		var dstW, dstH int
		if w >= h {
			dstW = maxSize
			dstH = max(1, int(int64(h)*int64(maxSize)/int64(w)))
		} else {
			dstH = maxSize
			dstW = max(1, int(int64(w)*int64(maxSize)/int64(h)))
		}
		dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
		outImg = dst
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: 80}); err != nil {
		return nil, fmt.Errorf("encode jpeg: %w", err)
	}
	return buf.Bytes(), nil
}

func readCappedDiskFile(p string, capBytes int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, capBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > capBytes {
		return nil, fmt.Errorf("image exceeds size limit (%d bytes)", capBytes)
	}
	return data, nil
}

// galleryThumb 提供受控服务端缩略图生成：
// GET /api/gallery/thumb?grantId=...&rel=... | ?sessionId=...&zipPath=... |
// ?sourceId=...&entryPath=... | ?assetId=... (&size=300)
func (h *Handler) galleryThumb(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("path") != "" {
		apibase.WriteAPIError(w, http.StatusGone, "raw file paths are no longer accepted")
		return
	}
	ownerID := owner.From(r.Context())
	size := parseThumbSize(q.Get("size"))

	var (
		cacheKey   string
		fileName   string
		loadRaw    func() ([]byte, int, error)
		checkEarly bool
	)

	switch {
	case q.Get("grantId") != "":
		grantID := q.Get("grantId")
		rel := q.Get("rel")
		var target string
		var err error
		if rel == "" {
			target, err = h.grants.Resolve(ownerID, grantID, pathgrant.OpRead)
		} else {
			target, err = h.grants.ResolveChild(ownerID, grantID, rel, pathgrant.OpRead)
		}
		if err != nil {
			apibase.WriteAPIError(w, http.StatusForbidden, "grant denied or expired; re-open the folder")
			return
		}
		fi, err := os.Stat(target)
		if err != nil || fi.IsDir() {
			apibase.WriteAPIError(w, http.StatusNotFound, "file not found")
			return
		}
		fileName = filepath.Base(target)
		if isUnsupportedThumbFormat(fileName, nil) {
			writeThumbUnsupported(w)
			return
		}
		cacheKey = fmt.Sprintf("g:%s:%s:%s:%d:%d:%d", ownerID, grantID, rel, fi.ModTime().UnixNano(), fi.Size(), size)
		checkEarly = true
		loadRaw = func() ([]byte, int, error) {
			data, rErr := readCappedDiskFile(target, thumbMaxRawBytes)
			if rErr != nil {
				if os.IsNotExist(rErr) {
					return nil, http.StatusNotFound, rErr
				}
				return nil, http.StatusBadRequest, rErr
			}
			return data, http.StatusOK, nil
		}

	case q.Get("sessionId") != "" && q.Get("zipPath") != "":
		sessionID := q.Get("sessionId")
		zipPath := q.Get("zipPath")
		ver, ok := h.sessions.versionOf(ownerID, sessionID)
		if !ok {
			apibase.WriteAPIError(w, http.StatusNotFound, "zip session not found")
			return
		}
		fileName = filepath.Base(zipPath)
		if isUnsupportedThumbFormat(fileName, nil) {
			writeThumbUnsupported(w)
			return
		}
		cacheKey = fmt.Sprintf("z:%s:%s:%d:%s:%d", ownerID, sessionID, ver, zipPath, size)
		checkEarly = true
		loadRaw = func() ([]byte, int, error) {
			idx, _, ok, err := h.sessions.getIndex(ownerID, sessionID)
			if !ok {
				return nil, http.StatusNotFound, fmt.Errorf("zip session not found")
			}
			if err != nil {
				return nil, http.StatusBadRequest, err
			}
			data, _, err := idx.GetEntry(zipPath)
			if err != nil {
				if gallerylib.IsNotFound(err) {
					return nil, http.StatusNotFound, err
				}
				return nil, http.StatusBadRequest, err
			}
			return data, http.StatusOK, nil
		}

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
		fileName = filepath.Base(entryPath)
		if isUnsupportedThumbFormat(fileName, nil) {
			writeThumbUnsupported(w)
			return
		}
		cacheKey = fmt.Sprintf("s:%s:%s:%s:%d:%s:%d", ownerID, sourceID, src.Path, src.Size, entryPath, size)
		checkEarly = true
		loadRaw = func() ([]byte, int, error) {
			data, _, err := h.archive.ReadEntry(r.Context(), src, entryPath, archive.DefaultBudget())
			if err != nil {
				if archive.IsNotFound(err) {
					return nil, http.StatusNotFound, err
				}
				return nil, http.StatusBadRequest, err
			}
			return data, http.StatusOK, nil
		}

	case q.Get("assetId") != "":
		assetID := q.Get("assetId")
		st, err := h.assetStore()
		if err != nil {
			apibase.WriteAPIError(w, http.StatusServiceUnavailable, "asset store unavailable")
			return
		}
		ref, err := st.Stat(ownerID, assetID)
		if err != nil {
			apibase.WriteAPIError(w, http.StatusNotFound, "asset not found")
			return
		}
		fileName = ref.Name
		if isUnsupportedThumbFormat(fileName, nil) {
			writeThumbUnsupported(w)
			return
		}
		cacheKey = fmt.Sprintf("a:%s:%s:%d:%d", ownerID, assetID, ref.Size, size)
		checkEarly = true
		loadRaw = func() ([]byte, int, error) {
			rc, _, err := st.Open(ownerID, assetID)
			if err != nil {
				return nil, http.StatusNotFound, err
			}
			defer rc.Close()
			data, rErr := io.ReadAll(io.LimitReader(rc, thumbMaxRawBytes+1))
			if rErr != nil {
				return nil, http.StatusInternalServerError, rErr
			}
			if int64(len(data)) > thumbMaxRawBytes {
				return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("asset too large")
			}
			return data, http.StatusOK, nil
		}

	default:
		apibase.WriteAPIError(w, http.StatusBadRequest, "grantId, sessionId+zipPath, sourceId+entryPath, or assetId is required")
		return
	}

	if checkEarly {
		if cached, etag, ok := h.thumbCache.get(cacheKey); ok {
			writeThumbBytes(w, r, cached, etag)
			return
		}
	}

	// 受控并发解码信号量，客户端取消时立刻退出，不积压 goroutine 与 CPU。
	select {
	case h.thumbSem <- struct{}{}:
		defer func() { <-h.thumbSem }()
	case <-r.Context().Done():
		return
	}

	// 拿到信号量后二次检查缓存，合并并发同图请求。
	if checkEarly {
		if cached, etag, ok := h.thumbCache.get(cacheKey); ok {
			writeThumbBytes(w, r, cached, etag)
			return
		}
	}

	raw, status, err := loadRaw()
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		apibase.WriteAPIError(w, status, err.Error())
		return
	}
	if r.Context().Err() != nil {
		return
	}
	if isUnsupportedThumbFormat(fileName, raw) {
		writeThumbUnsupported(w)
		return
	}

	thumbBytes, err := encodeThumbnail(raw, size)
	if err != nil {
		apibase.WriteAPIError(w, http.StatusBadRequest, "thumbnail failed: "+err.Error())
		return
	}
	sum := sha256.Sum256(thumbBytes)
	etag := fmt.Sprintf("\"th-%x\"", sum[:8])
	h.thumbCache.put(ownerID, cacheKey, thumbBytes, etag)
	writeThumbBytes(w, r, thumbBytes, etag)
}
