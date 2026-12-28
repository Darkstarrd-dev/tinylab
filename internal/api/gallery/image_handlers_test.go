package gallery

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/image/tiff"

	"github.com/tinylab/tinylab/internal/archive"
	"github.com/tinylab/tinylab/internal/owner"
	"github.com/tinylab/tinylab/internal/pathgrant"
)

func makeRealImageBytes(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 255) / max(1, w)),
				G: uint8((y * 255) / max(1, h)),
				B: 160,
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	switch format {
	case "png":
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("png encode: %v", err)
		}
	case "jpg":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			t.Fatalf("jpeg encode: %v", err)
		}
	case "tiff":
		if err := tiff.Encode(&buf, img, nil); err != nil {
			t.Fatalf("tiff encode: %v", err)
		}
	default:
		t.Fatalf("unsupported test format %s", format)
	}
	return buf.Bytes()
}

func makeStoreZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		hdr := &zip.FileHeader{Name: name, Method: zip.Store}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

type fakeThumbArchiveBridge struct {
	ownerID string
	src     archive.Source
	entries map[string][]byte
}

func (f *fakeThumbArchiveBridge) ResolveSource(ownerID, id string) (archive.Source, bool) {
	if ownerID != f.ownerID || id != f.src.ID {
		return archive.Source{}, false
	}
	return f.src, true
}

func (f *fakeThumbArchiveBridge) List(context.Context, archive.Source, archive.Budget) (archive.Manifest, error) {
	return archive.Manifest{}, nil
}

func (f *fakeThumbArchiveBridge) ReadEntry(_ context.Context, _ archive.Source, identifier string, _ archive.Budget) ([]byte, string, error) {
	b, ok := f.entries[identifier]
	if !ok {
		return nil, "", archive.ErrEntryNotFound
	}
	return b, "image/png", nil
}

func doImgOwnerReq(t *testing.T, method, rawURL, ownerVal, contentType string, body io.Reader, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if ownerVal != "" {
		req.AddCookie(&http.Cookie{Name: owner.CookieName, Value: ownerVal})
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawURL, err)
	}
	return resp
}

func TestGalleryThumb_AllSourcesFormatsCacheAndRace(t *testing.T) {
	const ownerA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const ownerB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	tmpDir := t.TempDir()
	pngBytes := makeRealImageBytes(t, "png", 800, 400)
	jpgBytes := makeRealImageBytes(t, "jpg", 600, 900)
	tiffBytes := makeRealImageBytes(t, "tiff", 500, 500)
	avifBytes := []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f', 0, 0, 0, 0}

	// 构造解压炸弹 PNG 头部（声明 50000x50000）
	bombPNG := make([]byte, 32)
	copy(bombPNG[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	binary.BigEndian.PutUint32(bombPNG[8:12], 13)
	copy(bombPNG[12:16], []byte("IHDR"))
	binary.BigEndian.PutUint32(bombPNG[16:20], 50000)
	binary.BigEndian.PutUint32(bombPNG[20:24], 50000)

	// 构造解压炸弹 BMP 头部（BITMAPFILEHEADER 14B + BITMAPINFOHEADER 40B，声明 50000x50000 24bpp）
	bombBMP := make([]byte, 54)
	bombBMP[0], bombBMP[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(bombBMP[2:6], 54)
	binary.LittleEndian.PutUint32(bombBMP[10:14], 54)
	binary.LittleEndian.PutUint32(bombBMP[14:18], 40)
	binary.LittleEndian.PutUint32(bombBMP[18:22], 50000)
	binary.LittleEndian.PutUint32(bombBMP[22:26], 50000)
	binary.LittleEndian.PutUint16(bombBMP[26:28], 1)
	binary.LittleEndian.PutUint16(bombBMP[28:30], 24)

	for name, content := range map[string][]byte{
		"a.png":    pngBytes,
		"b.jpg":    jpgBytes,
		"c.tiff":   tiffBytes,
		"d.avif":   avifBytes,
		"bomb.png": bombPNG,
		"bomb.bmp": bombBMP,
	} {
		if err := os.WriteFile(filepath.Join(tmpDir, name), content, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	h := newTestHandler(t)
	g, err := h.grants.Grant(ownerA, []pathgrant.Operation{pathgrant.OpRead}, tmpDir, true, false)
	if err != nil {
		t.Fatalf("grant dir: %v", err)
	}

	// 1. 注册 zip session
	zipRaw := makeStoreZip(t, map[string][]byte{"inzip/pic.png": pngBytes})
	if err := h.sessions.put(ownerA, "sess-1", zipRaw); err != nil {
		t.Fatalf("sessions.put: %v", err)
	}

	// 2. 注册 archive bridge source
	h.SetArchive(&fakeThumbArchiveBridge{
		ownerID: ownerA,
		src:     archive.Source{ID: "src-1", Owner: ownerA, Format: archive.FormatZIP, Path: "v1.zip", Size: int64(len(zipRaw))},
		entries: map[string][]byte{"arc/pic.jpg": jpgBytes},
	})

	// 3. 注册 assetId
	st, err := h.assetStore()
	if err != nil {
		t.Fatalf("assetStore: %v", err)
	}
	ref, err := st.Create(context.Background(), ownerA, "thumb-test", "asset.png", "image/png", bytes.NewReader(pngBytes), 10<<20)
	if err != nil {
		t.Fatalf("asset create: %v", err)
	}
	t.Cleanup(func() { _ = st.Release(ownerA, ref.ID) })

	r := chi.NewRouter()
	h.Register(r)
	srv := httptest.NewServer(r)
	defer srv.Close()

	// 验证四种来源 + PNG/JPG/TIFF 解码缩放至最长边 <= size
	cases := []struct {
		name     string
		query    string
		maxEdge  int
		wantW    int
		wantH    int
	}{
		{"grant-png", "grantId=" + g.ID + "&rel=a.png&size=200", 200, 200, 100},
		{"grant-jpg", "grantId=" + g.ID + "&rel=b.jpg&size=180", 180, 120, 180},
		{"grant-tiff", "grantId=" + g.ID + "&rel=c.tiff&size=150", 150, 150, 150},
		{"session-zip", "sessionId=sess-1&zipPath=" + url.QueryEscape("inzip/pic.png") + "&size=200", 200, 200, 100},
		{"archive-source", "sourceId=src-1&entryPath=" + url.QueryEscape("arc/pic.jpg") + "&size=180", 180, 120, 180},
		{"asset", "assetId=" + ref.ID + "&size=160", 160, 160, 80},
	}
	for _, tc := range cases {
		resp := doImgOwnerReq(t, http.MethodGet, srv.URL+"/thumb?"+tc.query, ownerA, "", nil, nil)
		body := readBody(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: want 200, got %d (%s)", tc.name, resp.StatusCode, string(body))
		}
		if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
			t.Fatalf("%s: want image/jpeg, got %q", tc.name, ct)
		}
		if cc := resp.Header.Get("Cache-Control"); cc != "private, max-age=300" {
			t.Fatalf("%s: want Cache-Control private, max-age=300, got %q", tc.name, cc)
		}
		etag := resp.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("%s: expected non-empty ETag", tc.name)
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("%s: decode jpeg: %v", tc.name, err)
		}
		if cfg.Width != tc.wantW || cfg.Height != tc.wantH {
			t.Fatalf("%s: got %dx%d, want %dx%d", tc.name, cfg.Width, cfg.Height, tc.wantW, tc.wantH)
		}

		// 第二次请求携带 If-None-Match 命中缓存返回 304 Not Modified
		resp304 := doImgOwnerReq(t, http.MethodGet, srv.URL+"/thumb?"+tc.query, ownerA, "", nil, map[string]string{
			"If-None-Match": etag,
		})
		resp304.Body.Close()
		if resp304.StatusCode != http.StatusNotModified {
			t.Fatalf("%s: want 304 on ETag match, got %d", tc.name, resp304.StatusCode)
		}
	}

	// 验证 .avif 返回 415 + thumb.unsupported-format
	avifResp := doImgOwnerReq(t, http.MethodGet, srv.URL+"/thumb?grantId="+g.ID+"&rel=d.avif", ownerA, "", nil, nil)
	avifBody := readBody(t, avifResp)
	if avifResp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("avif: want 415, got %d (%s)", avifResp.StatusCode, string(avifBody))
	}
	var errEnv map[string]string
	if err := json.Unmarshal(avifBody, &errEnv); err != nil || errEnv["code"] != "thumb.unsupported-format" {
		t.Fatalf("avif: want code=thumb.unsupported-format, got %s", string(avifBody))
	}

	// 验证解压炸弹 PNG 与 BMP 头部在解码前即被拒绝
	bombResp := doImgOwnerReq(t, http.MethodGet, srv.URL+"/thumb?grantId="+g.ID+"&rel=bomb.png", ownerA, "", nil, nil)
	bombResp.Body.Close()
	if bombResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bomb.png: want 400, got %d", bombResp.StatusCode)
	}
	bombBmpResp := doImgOwnerReq(t, http.MethodGet, srv.URL+"/thumb?grantId="+g.ID+"&rel=bomb.bmp", ownerA, "", nil, nil)
	bombBmpResp.Body.Close()
	if bombBmpResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bomb.bmp: want 400 (DecodeConfig bomb guard), got %d", bombBmpResp.StatusCode)
	}

	// 验证跨 owner 访问拒绝（403/404）
	foreignResp := doImgOwnerReq(t, http.MethodGet, srv.URL+"/thumb?grantId="+g.ID+"&rel=a.png", ownerB, "", nil, nil)
	foreignResp.Body.Close()
	if foreignResp.StatusCode != http.StatusForbidden && foreignResp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign owner grant: want 403/404, got %d", foreignResp.StatusCode)
	}
	foreignSess := doImgOwnerReq(t, http.MethodGet, srv.URL+"/thumb?sessionId=sess-1&zipPath=inzip/pic.png", ownerB, "", nil, nil)
	foreignSess.Body.Close()
	if foreignSess.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign owner session: want 404, got %d", foreignSess.StatusCode)
	}

	// 并发 30 goroutine 随机取消压测 + Windows 立即删除句柄零泄漏校验
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if id%2 == 0 {
				go func() {
					time.Sleep(time.Duration(id%3) * time.Millisecond)
					cancel()
				}()
			}
			sz := 100 + (id%5)*20
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/thumb?grantId="+g.ID+"&rel=a.png&size="+itoa(sz), nil)
			req.AddCookie(&http.Cookie{Name: owner.CookieName, Value: ownerA})
			resp, err := http.DefaultClient.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}(i)
	}
	wg.Wait()

	// 立即删除本地测试文件，验证无 Windows 文件句柄泄漏
	for _, nm := range []string{"a.png", "b.jpg", "c.tiff"} {
		if err := os.Remove(filepath.Join(tmpDir, nm)); err != nil {
			t.Fatalf("os.Remove(%s) failed after thumb requests (handle leak): %v", nm, err)
		}
	}
}

func TestZipCacheETagWritebackRelAndScopedClear(t *testing.T) {
	const ownerID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	tmpDir := t.TempDir()
	subDir := filepath.Join(tmpDir, "packs")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	zipDiskPath := filepath.Join(subDir, "pack.zip")
	zipBytes := makeStoreZip(t, map[string][]byte{
		"01.png": []byte("img-1"),
		"02.png": []byte("img-2"),
	})
	if err := os.WriteFile(zipDiskPath, zipBytes, 0o644); err != nil {
		t.Fatalf("write zip: %v", err)
	}

	h := newTestHandler(t)
	g, err := h.grants.Grant(ownerID, []pathgrant.Operation{pathgrant.OpRead, pathgrant.OpWrite}, tmpDir, true, false)
	if err != nil {
		t.Fatalf("grant dir: %v", err)
	}

	r := chi.NewRouter()
	h.Register(r)
	srv := httptest.NewServer(r)
	defer srv.Close()

	// 1. zip-from-path 通过目录 grant + rel 加载
	zfpResp := doImgOwnerReq(t, http.MethodPost, srv.URL+"/zip-from-path", ownerID, "application/json",
		bytes.NewBufferString(`{"grantId":"`+g.ID+`","rel":"packs/pack.zip"}`), nil)
	var zfpData struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(zfpResp.Body).Decode(&zfpData); err != nil {
		t.Fatalf("decode zip-from-path: %v", err)
	}
	zfpResp.Body.Close()
	sid := zfpData.SessionID

	// 2. GET /zip/{sid}/01.png 返回 Cache-Control + ETag，If-None-Match 命中 304
	e1 := doImgOwnerReq(t, http.MethodGet, srv.URL+"/zip/"+sid+"/01.png", ownerID, "", nil, nil)
	body1 := readBody(t, e1)
	if e1.StatusCode != http.StatusOK || string(body1) != "img-1" {
		t.Fatalf("GET 01.png: status=%d body=%q", e1.StatusCode, string(body1))
	}
	if cc := e1.Header.Get("Cache-Control"); cc != "private, max-age=300" {
		t.Fatalf("want Cache-Control private, max-age=300, got %q", cc)
	}
	etag1 := e1.Header.Get("ETag")
	if etag1 == "" {
		t.Fatalf("expected non-empty ETag on zip entry")
	}

	e304 := doImgOwnerReq(t, http.MethodGet, srv.URL+"/zip/"+sid+"/01.png", ownerID, "", nil, map[string]string{
		"If-None-Match": etag1,
	})
	e304.Body.Close()
	if e304.StatusCode != http.StatusNotModified {
		t.Fatalf("want 304 on ETag match, got %d", e304.StatusCode)
	}

	// 2b. 缺失条目返回 404，严禁携带 max-age 缓存头或 ETag，即使携带 If-None-Match 也绝不返 304
	missResp := doImgOwnerReq(t, http.MethodGet, srv.URL+"/zip/"+sid+"/missing.png", ownerID, "", nil, map[string]string{
		"If-None-Match": `"zip-any"`,
	})
	missResp.Body.Close()
	if missResp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing zip entry: want 404, got %d", missResp.StatusCode)
	}
	if cc := missResp.Header.Get("Cache-Control"); cc != "" {
		t.Fatalf("missing zip entry must NOT set Cache-Control, got %q", cc)
	}
	if et := missResp.Header.Get("ETag"); et != "" {
		t.Fatalf("missing zip entry must NOT set ETag, got %q", et)
	}

	// 3. 删除 02.png 后 session.version 递增，01.png 的 ETag 变化（不命中旧缓存）
	delResp := doImgOwnerReq(t, http.MethodDelete, srv.URL+"/zip/"+sid+"/02.png", ownerID, "", nil, nil)
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE 02.png: want 200, got %d", delResp.StatusCode)
	}
	eAfter := doImgOwnerReq(t, http.MethodGet, srv.URL+"/zip/"+sid+"/01.png", ownerID, "", nil, map[string]string{
		"If-None-Match": etag1,
	})
	bodyAfter := readBody(t, eAfter)
	if eAfter.StatusCode != http.StatusOK || string(bodyAfter) != "img-1" {
		t.Fatalf("after delete, stale ETag must miss and return 200, got %d", eAfter.StatusCode)
	}
	if etag2 := eAfter.Header.Get("ETag"); etag2 == etag1 || etag2 == "" {
		t.Fatalf("expected updated ETag after session rewrite: old=%q new=%q", etag1, etag2)
	}

	// 4. zip-writeback 支持目录 grant + rel 子路径原子写回
	wbResp := doImgOwnerReq(t, http.MethodPost, srv.URL+"/zip-writeback", ownerID, "application/json",
		bytes.NewBufferString(`{"sessionId":"`+sid+`","grantId":"`+g.ID+`","rel":"packs/pack.zip"}`), nil)
	wbBody := readBody(t, wbResp)
	if wbResp.StatusCode != http.StatusOK {
		t.Fatalf("zip-writeback with rel: want 200, got %d (%s)", wbResp.StatusCode, string(wbBody))
	}
	onDisk, err := os.ReadFile(zipDiskPath)
	if err != nil {
		t.Fatalf("read written back zip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(onDisk), int64(len(onDisk)))
	if err != nil {
		t.Fatalf("open written back zip: %v", err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != "01.png" {
		t.Fatalf("written back zip should contain only 01.png, got %d files", len(zr.File))
	}

	// 5. POST /clear scope 隔离：video 不删图片 session，image 不删视频 entryCache
	h.entryCache.put(ownerID, ownerID+"\x00s1\x00v.mp4", []byte("video-bytes"), "video/mp4")
	clrVid := doImgOwnerReq(t, http.MethodPost, srv.URL+"/clear", ownerID, "application/json",
		bytes.NewBufferString(`{"scope":"video"}`), nil)
	clrVid.Body.Close()
	if _, ok := h.sessions.get(ownerID, sid); !ok {
		t.Fatalf("clear scope=video must NOT drop image zip sessions")
	}
	if _, _, _, hit := h.entryCache.get(ownerID + "\x00s1\x00v.mp4"); hit {
		t.Fatalf("clear scope=video must drop video entryCache")
	}

	h.entryCache.put(ownerID, ownerID+"\x00s1\x00v.mp4", []byte("video-bytes"), "video/mp4")
	clrImg := doImgOwnerReq(t, http.MethodPost, srv.URL+"/clear", ownerID, "application/json",
		bytes.NewBufferString(`{"scope":"image"}`), nil)
	clrImg.Body.Close()
	if _, ok := h.sessions.get(ownerID, sid); ok {
		t.Fatalf("clear scope=image must drop image zip sessions")
	}
	if _, _, _, hit := h.entryCache.get(ownerID + "\x00s1\x00v.mp4"); !hit {
		t.Fatalf("clear scope=image must NOT drop video entryCache")
	}
}

func TestListGalleryFiles_CancelAndCap(t *testing.T) {
	tmpDir := t.TempDir()
	for i := 0; i < 300; i++ {
		name := filepath.Join(tmpDir, "img_"+itoa(i)+".png")
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	// 1. 已取消 ctx 在 256 步检查点立即中止并返回 context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := listGalleryFiles(ctx, tmpDir, 50000)
	if err == nil {
		t.Fatalf("expected error on cancelled context")
	}

	// 2. maxFiles 截断返回 truncated=true
	files, truncated, err := listGalleryFiles(context.Background(), tmpDir, 50)
	if err != nil {
		t.Fatalf("listGalleryFiles capped: %v", err)
	}
	if !truncated || len(files) != 50 {
		t.Fatalf("want 50 files with truncated=true, got len=%d truncated=%v", len(files), truncated)
	}
}
