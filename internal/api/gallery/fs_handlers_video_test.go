package gallery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/compress"
	"github.com/tinylab/tinylab/internal/archive"
	"github.com/tinylab/tinylab/internal/owner"
	"github.com/tinylab/tinylab/internal/pathgrant"
)

type countingArchiveBridge struct {
	sources   map[string]archive.Source
	entries   map[string][]byte
	readCalls atomic.Int64
}

func (b *countingArchiveBridge) ResolveSource(ownerID, id string) (archive.Source, bool) {
	src, ok := b.sources[ownerID+"\x00"+id]
	return src, ok
}

func (b *countingArchiveBridge) List(ctx context.Context, src archive.Source, budget archive.Budget) (archive.Manifest, error) {
	return archive.Manifest{}, nil
}

func (b *countingArchiveBridge) ReadEntry(ctx context.Context, src archive.Source, identifier string, budget archive.Budget) ([]byte, string, error) {
	b.readCalls.Add(1)
	data, ok := b.entries[src.ID+"\x00"+identifier]
	if !ok {
		return nil, "", errors.New("not found")
	}
	return data, "", nil
}

func newCompressedGalleryServer(t *testing.T) (*Handler, *httptest.Server) {
	t.Helper()
	h := newTestHandler(t)
	r := chi.NewRouter()
	r.Use(compress.Compress)
	r.Route("/api/gallery", func(gr chi.Router) {
		h.Register(gr)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return h, srv
}

func doOwnerReq(t *testing.T, client *http.Client, req *http.Request) *http.Response {
	t.Helper()
	req.Header.Set("Accept-Encoding", "br, gzip")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request %s %s failed: %v", req.Method, req.URL, err)
	}
	return resp
}

func TestGalleryServeFile_GrantRangeAndHeaders(t *testing.T) {
	h, srv := newCompressedGalleryServer(t)
	dir := t.TempDir()
	videoBytes := make([]byte, 512*1024)
	for i := range videoBytes {
		videoBytes[i] = byte((i*31 + 17) & 0xff)
	}
	vidPath := filepath.Join(dir, "sample.mp4")
	if err := os.WriteFile(vidPath, videoBytes, 0o600); err != nil {
		t.Fatalf("write video: %v", err)
	}
	g, err := h.grants.Grant(testOwner, []pathgrant.Operation{pathgrant.OpRead}, dir, true, false)
	if err != nil {
		t.Fatalf("grant dir: %v", err)
	}

	u := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=sample.mp4"
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Range", "bytes=1024-8191")
	resp := doOwnerReq(t, ownerClient, req)
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "video/mp4") {
		t.Fatalf("Content-Type = %q, want video/mp4", ct)
	}
	if ar := resp.Header.Get("Accept-Ranges"); ar != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want bytes", ar)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "private, max-age=300" {
		t.Fatalf("Cache-Control = %q, want private, max-age=300", cc)
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("Content-Encoding = %q, want empty (uncompressed)", ce)
	}
	body := readBody(t, resp)
	if !bytes.Equal(body, videoBytes[1024:8192]) {
		t.Fatalf("range body mismatch: got %d bytes", len(body))
	}
}

func TestGalleryServeFile_AssetIdRangeAndModTime(t *testing.T) {
	h, srv := newCompressedGalleryServer(t)
	st, err := h.assetStore()
	if err != nil {
		t.Fatalf("assetStore: %v", err)
	}
	payload := bytes.Repeat([]byte("MP4DATA-01234567"), 4096)
	ref, err := st.Create(context.Background(), testOwner, "video-test", "clip.mp4", "video/mp4", bytes.NewReader(payload), 0)
	if err != nil {
		t.Fatalf("asset Create: %v", err)
	}

	u := srv.URL + "/api/gallery/file?assetId=" + url.QueryEscape(ref.ID)
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Range", "bytes=100-599")
	resp := doOwnerReq(t, ownerClient, req)
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("assetId status = %d, want 206", resp.StatusCode)
	}
	if lm := resp.Header.Get("Last-Modified"); lm == "" {
		t.Fatalf("assetId expected non-empty Last-Modified header")
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("assetId Content-Encoding = %q, want empty", ce)
	}
	body := readBody(t, resp)
	if !bytes.Equal(body, payload[100:600]) {
		t.Fatalf("assetId range body mismatch")
	}
}

func TestGalleryServeFile_ArchiveEntryRangeCachesDecompression(t *testing.T) {
	h, srv := newCompressedGalleryServer(t)
	entryBytes := make([]byte, 128*1024)
	for i := range entryBytes {
		entryBytes[i] = byte((i*13 + 7) & 0xff)
	}
	bridge := &countingArchiveBridge{
		sources: map[string]archive.Source{
			testOwner + "\x00src-1": {ID: "src-1", Owner: testOwner, Format: "zip"},
		},
		entries: map[string][]byte{
			"src-1\x00clip/demo.mp4": entryBytes,
		},
	}
	h.SetArchive(bridge)

	u := srv.URL + "/api/gallery/file?sourceId=src-1&entryPath=" + url.QueryEscape("clip/demo.mp4")

	// 第一次 Range：穿透读取归档并进入缓存
	req1, _ := http.NewRequest(http.MethodGet, u, nil)
	req1.Header.Set("Range", "bytes=0-4095")
	resp1 := doOwnerReq(t, ownerClient, req1)
	b1 := readBody(t, resp1)
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusPartialContent || !bytes.Equal(b1, entryBytes[0:4096]) {
		t.Fatalf("first range failed: status=%d len=%d", resp1.StatusCode, len(b1))
	}

	// 第二次不同偏移 Range：必须命中条目 LRU 缓存，不重复解压
	req2, _ := http.NewRequest(http.MethodGet, u, nil)
	req2.Header.Set("Range", "bytes=65536-73727")
	resp2 := doOwnerReq(t, ownerClient, req2)
	b2 := readBody(t, resp2)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusPartialContent || !bytes.Equal(b2, entryBytes[65536:73728]) {
		t.Fatalf("second range failed: status=%d len=%d", resp2.StatusCode, len(b2))
	}
	if got := bridge.readCalls.Load(); got != 1 {
		t.Fatalf("ReadEntry called %d times, want 1 (second Range must hit cache)", got)
	}

	// 调用 /api/gallery/clear 清理该 owner 的条目缓存后，再次读取应回源
	clearReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/gallery/clear", nil)
	clearResp := doOwnerReq(t, ownerClient, clearReq)
	clearResp.Body.Close()
	if clearResp.StatusCode != http.StatusOK {
		t.Fatalf("clear status = %d, want 200", clearResp.StatusCode)
	}

	req3, _ := http.NewRequest(http.MethodGet, u, nil)
	req3.Header.Set("Range", "bytes=1024-2047")
	resp3 := doOwnerReq(t, ownerClient, req3)
	_ = readBody(t, resp3)
	resp3.Body.Close()
	if got := bridge.readCalls.Load(); got != 2 {
		t.Fatalf("after clear ReadEntry called %d times, want 2", got)
	}
}

func TestGalleryServeFile_UnknownExtensionAllowsSniffing(t *testing.T) {
	h, srv := newCompressedGalleryServer(t)
	dir := t.TempDir()
	// 写入标准 PNG 头但使用未知扩展名，验证不会硬设 application/octet-stream 屏蔽嗅探
	pngHeader := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	unknownFile := filepath.Join(dir, "media.mysteryext")
	if err := os.WriteFile(unknownFile, pngHeader, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	g, err := h.grants.Grant(testOwner, []pathgrant.Operation{pathgrant.OpRead}, dir, true, false)
	if err != nil {
		t.Fatalf("grant dir: %v", err)
	}

	u := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=media.mysteryext"
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	resp := doOwnerReq(t, ownerClient, req)
	defer resp.Body.Close()
	_ = readBody(t, resp)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Fatalf("Content-Type = %q, want sniffed image/png (not locked to application/octet-stream)", ct)
	}
}

func TestGalleryServeFile_ConcurrentRangeCancelAndWindowsHandleRelease(t *testing.T) {
	h, srv := newCompressedGalleryServer(t)
	dir := t.TempDir()
	const fileSize = 2 * 1024 * 1024 // 2 MiB
	videoBytes := make([]byte, fileSize)
	for i := range videoBytes {
		videoBytes[i] = byte(i & 0xff)
	}
	vidPath := filepath.Join(dir, "stress.mp4")
	if err := os.WriteFile(vidPath, videoBytes, 0o600); err != nil {
		t.Fatalf("write video: %v", err)
	}
	g, err := h.grants.Grant(testOwner, []pathgrant.Operation{pathgrant.OpRead}, dir, true, false)
	if err != nil {
		t.Fatalf("grant dir: %v", err)
	}

	baseURL := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=stress.mp4"
	transport := &http.Transport{MaxIdleConnsPerHost: 16}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	var wg sync.WaitGroup
	const workers = 30
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for step := range 4 {
				start := ((id*65536 + step*131072) % (fileSize - 65536))
				end := start + 65535
				ctx, cancel := context.WithCancel(context.Background())
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL, nil)
				if err != nil {
					cancel()
					t.Errorf("new req: %v", err)
					return
				}
				req.AddCookie(&http.Cookie{Name: owner.CookieName, Value: testOwner})
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
				// 一半请求在中途主动 cancel，模拟高频切条/拖动中断
				if (id+step)%2 == 0 {
					go func() {
						time.Sleep(time.Duration((id%5)+1) * time.Millisecond)
						cancel()
					}()
				}
				resp, err := client.Do(req)
				if err == nil && resp != nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				cancel()
			}
		}(i)
	}
	wg.Wait()
	transport.CloseIdleConnections()

	// 验证所有服务端文件句柄已立即关闭：Windows 下若仍有句柄未释放，os.Remove 会报 sharing violation。
	var rmErr error
	for attempt := range 5 {
		rmErr = os.Remove(vidPath)
		if rmErr == nil {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
	}
	if rmErr != nil {
		t.Fatalf("os.Remove after concurrent Range cancels failed (leaked file handle?): %v", rmErr)
	}
}

func TestGalleryServeFile_HeadStatusCodes(t *testing.T) {
	h, srv := newCompressedGalleryServer(t)
	dir := t.TempDir()
	vidPath := filepath.Join(dir, "probe.mp4")
	if err := os.WriteFile(vidPath, bytes.Repeat([]byte("01234567"), 128), 0o600); err != nil {
		t.Fatalf("write video: %v", err)
	}
	g, err := h.grants.Grant(testOwner, []pathgrant.Operation{pathgrant.OpRead}, dir, true, false)
	if err != nil {
		t.Fatalf("grant dir: %v", err)
	}

	// 1. 合法文件 HEAD -> 200（带响应头且空 body）
	u200 := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=probe.mp4"
	req200, _ := http.NewRequest(http.MethodHead, u200, nil)
	resp200 := doOwnerReq(t, ownerClient, req200)
	b200 := readBody(t, resp200)
	resp200.Body.Close()
	if resp200.StatusCode != http.StatusOK {
		t.Fatalf("HEAD valid file status = %d, want 200 (must not be 405)", resp200.StatusCode)
	}
	if len(b200) != 0 {
		t.Fatalf("HEAD response must have empty body, got %d bytes", len(b200))
	}
	if ct := resp200.Header.Get("Content-Type"); !strings.HasPrefix(ct, "video/mp4") {
		t.Fatalf("HEAD Content-Type = %q, want video/mp4", ct)
	}
	if ar := resp200.Header.Get("Accept-Ranges"); ar != "bytes" {
		t.Fatalf("HEAD Accept-Ranges = %q, want bytes", ar)
	}

	// 2. 不存在文件 HEAD -> 404
	u404 := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=missing.mp4"
	req404, _ := http.NewRequest(http.MethodHead, u404, nil)
	resp404 := doOwnerReq(t, ownerClient, req404)
	resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("HEAD missing file status = %d, want 404", resp404.StatusCode)
	}

	// 3. 失效/未知 grant HEAD -> 403
	u403 := srv.URL + "/api/gallery/file?grantId=expired-or-unknown&rel=probe.mp4"
	req403, _ := http.NewRequest(http.MethodHead, u403, nil)
	resp403 := doOwnerReq(t, ownerClient, req403)
	resp403.Body.Close()
	if resp403.StatusCode != http.StatusForbidden {
		t.Fatalf("HEAD expired grant status = %d, want 403", resp403.StatusCode)
	}
}
