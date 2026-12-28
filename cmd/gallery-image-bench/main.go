// Command gallery-image-bench measures real local HTTP image serving, ZIP
// indexed reads, bounded thumbnail generation, and Windows handle release
// against the actual compress.Compress + gallery.Handler stack.
//
// Benchmarks:
//  1. Sequential 50 image switches (GET /api/gallery/file & /api/gallery/zip/{sid}/*) p50/p95 + 304 cache hit.
//  2. Concurrent 20 GET /api/gallery/thumb + 1 main image request: verifies main image is not starved and thumbnail byte reduction > 90%.
//  3. 30 concurrent randomly-cancelled requests followed by immediate os.Remove verification (zero Windows handle leak).
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	"sort"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/image/tiff"

	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/api/compress"
	"github.com/tinylab/tinylab/internal/api/gallery"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/owner"
	"github.com/tinylab/tinylab/internal/pathgrant"
)

const (
	benchOwner    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fixtureImages = 200
)

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func makeFixtureImage(format string, w, h, seed int) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	// 使用高熵伪随机像素模拟真实摄影/插画原图，避免纯线性梯度被 PNG deflate 过度压缩。
	state := uint64(0x9e3779b97f4a7c15) ^ uint64(seed+1)*0xbf58476d1ce4e5b9
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			state ^= state >> 12
			state ^= state << 25
			state ^= state >> 27
			v := state * 2685821657736338717
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(v >> 56),
				G: uint8(v >> 48),
				B: uint8(v >> 40),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	switch format {
	case "png":
		if err := png.Encode(&buf, img); err != nil {
			return nil, err
		}
	case "jpg":
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 92}); err != nil {
			return nil, err
		}
	case "tiff":
		if err := tiff.Encode(&buf, img, nil); err != nil {
			return nil, err
		}
	}
	return buf.Bytes(), nil
}

func doGet(ctx context.Context, client *http.Client, target, ifNoneMatch string) (int, int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, 0, "", err
	}
	req.AddCookie(&http.Cookie{Name: owner.CookieName, Value: benchOwner})
	req.Header.Set("Accept-Encoding", "br, gzip")
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, "", err
	}
	defer resp.Body.Close()
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		return resp.StatusCode, 0, "", fmt.Errorf("unexpected Content-Encoding %q on binary image endpoint", ce)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, int(n), resp.Header.Get("ETag"), err
}

func main() {
	tmpDir, err := os.MkdirTemp("", "tinylab-gallery-image-bench-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdir temp failed: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmpDir)

	// 生成基础高清样本（1200x900 PNG/JPG/TIFF），快速复制构造 200 张本地图与 200 张 ZIP 内图。
	pngSample, err := makeFixtureImage("png", 1200, 900, 1)
	if err != nil {
		fmt.Fprintf(os.Stderr, "make png failed: %v\n", err)
		os.Exit(1)
	}
	jpgSample, err := makeFixtureImage("jpg", 1200, 900, 2)
	if err != nil {
		fmt.Fprintf(os.Stderr, "make jpg failed: %v\n", err)
		os.Exit(1)
	}
	tiffSample, err := makeFixtureImage("tiff", 800, 600, 3)
	if err != nil {
		fmt.Fprintf(os.Stderr, "make tiff failed: %v\n", err)
		os.Exit(1)
	}

	diskFiles := make([]string, 0, fixtureImages)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	zipEntryNames := make([]string, 0, fixtureImages)

	for i := 0; i < fixtureImages; i++ {
		var ext string
		var data []byte
		switch i % 3 {
		case 0:
			ext, data = ".png", pngSample
		case 1:
			ext, data = ".jpg", jpgSample
		default:
			ext, data = ".tiff", tiffSample
		}
		name := fmt.Sprintf("img_%03d%s", i, ext)
		if err := os.WriteFile(filepath.Join(tmpDir, name), data, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "write %s failed: %v\n", name, err)
			os.Exit(1)
		}
		diskFiles = append(diskFiles, name)

		entryName := fmt.Sprintf("pack/img_%03d%s", i, ext)
		hdr := &zip.FileHeader{Name: entryName, Method: zip.Store}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "zip create %s: %v\n", entryName, err)
			os.Exit(1)
		}
		if _, err := w.Write(data); err != nil {
			fmt.Fprintf(os.Stderr, "zip write %s: %v\n", entryName, err)
			os.Exit(1)
		}
		zipEntryNames = append(zipEntryNames, entryName)
	}
	if err := zw.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "zip close: %v\n", err)
		os.Exit(1)
	}
	zipPath := filepath.Join(tmpDir, "pack200.zip")
	if err := os.WriteFile(zipPath, zipBuf.Bytes(), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "write pack200.zip: %v\n", err)
		os.Exit(1)
	}

	h := gallery.NewHandler(&apibase.Deps{Logger: console.New(32)})
	g, err := h.Grants().Grant(benchOwner, []pathgrant.Operation{pathgrant.OpRead}, tmpDir, true, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "grant dir: %v\n", err)
		os.Exit(1)
	}

	r := chi.NewRouter()
	r.Use(compress.Compress)
	r.Route("/api/gallery", func(gr chi.Router) {
		h.Register(gr)
	})
	srv := httptest.NewServer(r)
	defer srv.Close()

	transport := &http.Transport{MaxIdleConnsPerHost: 32}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	// 通过 zip-from-path 注册 200 图 ZIP 会话
	zfpReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/gallery/zip-from-path",
		bytes.NewBufferString(`{"grantId":"`+g.ID+`","rel":"pack200.zip"}`))
	zfpReq.AddCookie(&http.Cookie{Name: owner.CookieName, Value: benchOwner})
	zfpReq.Header.Set("Content-Type", "application/json")
	zfpResp, err := client.Do(zfpReq)
	if err != nil || zfpResp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "zip-from-path failed: err=%v\n", err)
		os.Exit(2)
	}
	var zfpOut struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(zfpResp.Body).Decode(&zfpOut); err != nil {
		fmt.Fprintf(os.Stderr, "decode zip-from-path: %v\n", err)
		os.Exit(2)
	}
	zfpResp.Body.Close()
	sid := zfpOut.SessionID

	// 压测 1：连续 50 次快速切图（磁盘直连 + ZIP 索引读取 + 304 缓存命中）
	const switchCount = 50
	fileLat := make([]float64, 0, switchCount)
	zipLat := make([]float64, 0, switchCount)
	zip304Lat := make([]float64, 0, switchCount)

	for i := 0; i < switchCount; i++ {
		fURL := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=" + url.QueryEscape(diskFiles[i])
		t0 := time.Now()
		code, n, _, err := doGet(context.Background(), client, fURL, "")
		dt := float64(time.Since(t0).Microseconds()) / 1000.0
		if err != nil || code != http.StatusOK || n <= 0 {
			fmt.Fprintf(os.Stderr, "file switch %d failed: code=%d n=%d err=%v\n", i, code, n, err)
			os.Exit(2)
		}
		fileLat = append(fileLat, dt)

		zURL := srv.URL + "/api/gallery/zip/" + url.PathEscape(sid) + "/" + zipEntryNames[i]
		t1 := time.Now()
		code, n, etag, err := doGet(context.Background(), client, zURL, "")
		dtz := float64(time.Since(t1).Microseconds()) / 1000.0
		if err != nil || code != http.StatusOK || n <= 0 || etag == "" {
			fmt.Fprintf(os.Stderr, "zip switch %d failed: code=%d n=%d etag=%q err=%v\n", i, code, n, etag, err)
			os.Exit(2)
		}
		zipLat = append(zipLat, dtz)

		t2 := time.Now()
		code304, _, _, err := doGet(context.Background(), client, zURL, etag)
		dt304 := float64(time.Since(t2).Microseconds()) / 1000.0
		if err != nil || code304 != http.StatusNotModified {
			fmt.Fprintf(os.Stderr, "zip 304 %d failed: code=%d err=%v\n", i, code304, err)
			os.Exit(2)
		}
		zip304Lat = append(zip304Lat, dt304)
	}
	sort.Float64s(fileLat)
	sort.Float64s(zipLat)
	sort.Float64s(zip304Lat)

	// 压测 2：同时发起 20 路缩略图 + 1 路主图请求，验证主图不被饿死且缩略图体积大幅缩小
	var thumbWG sync.WaitGroup
	var thumbBytesSum int64
	var rawBytesSum int64
	var sumMu sync.Mutex
	var mainLatMs float64
	var mainErr error

	for i := 0; i < 20; i++ {
		thumbWG.Add(1)
		go func(idx int) {
			defer thumbWG.Done()
			// 使用 PNG/TIFF 大原图检验缩略图压缩比
			rel := diskFiles[idx*3] // .png
			tURL := srv.URL + "/api/gallery/thumb?grantId=" + url.QueryEscape(g.ID) + "&rel=" + url.QueryEscape(rel) + "&size=300"
			code, n, _, err := doGet(context.Background(), client, tURL, "")
			if err != nil || code != http.StatusOK {
				fmt.Fprintf(os.Stderr, "thumb %d failed: code=%d err=%v\n", idx, code, err)
				os.Exit(2)
			}
			sumMu.Lock()
			thumbBytesSum += int64(n)
			rawBytesSum += int64(len(pngSample))
			sumMu.Unlock()
		}(i)
	}
	mainURL := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=" + url.QueryEscape(diskFiles[0])
	tMain := time.Now()
	codeMain, _, _, errMain := doGet(context.Background(), client, mainURL, "")
	mainLatMs = float64(time.Since(tMain).Microseconds()) / 1000.0
	if errMain != nil || codeMain != http.StatusOK {
		mainErr = fmt.Errorf("code=%d err=%v", codeMain, errMain)
	}
	thumbWG.Wait()
	if mainErr != nil {
		fmt.Fprintf(os.Stderr, "main image under thumb burst failed: %v\n", mainErr)
		os.Exit(2)
	}
	reductionPct := (1.0 - float64(thumbBytesSum)/float64(rawBytesSum)) * 100.0
	if reductionPct < 90.0 {
		fmt.Fprintf(os.Stderr, "thumbnail size reduction %.1f%% < 90%%\n", reductionPct)
		os.Exit(2)
	}

	// 压测 3：30 并发随机中断取消后立即删除本地测试文件与 ZIP，验证 Windows 零句柄锁
	var cancelWG sync.WaitGroup
	for w := 0; w < 30; w++ {
		cancelWG.Add(1)
		go func(id int) {
			defer cancelWG.Done()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if id%2 == 0 {
				go func() {
					time.Sleep(time.Duration((id%4)+1) * time.Millisecond)
					cancel()
				}()
			}
			rel := diskFiles[id%len(diskFiles)]
			tURL := srv.URL + "/api/gallery/thumb?grantId=" + url.QueryEscape(g.ID) + "&rel=" + url.QueryEscape(rel) + "&size=256"
			_, _, _, _ = doGet(ctx, client, tURL, "")
		}(w)
	}
	cancelWG.Wait()
	transport.CloseIdleConnections()

	for _, name := range append(diskFiles, "pack200.zip") {
		p := filepath.Join(tmpDir, name)
		var rmErr error
		for attempt := 0; attempt < 5; attempt++ {
			rmErr = os.Remove(p)
			if rmErr == nil {
				break
			}
			time.Sleep(time.Duration(attempt+1) * 15 * time.Millisecond)
		}
		if rmErr != nil {
			fmt.Fprintf(os.Stderr, "handle release check failed for %s: %v\n", name, rmErr)
			os.Exit(3)
		}
	}

	fmt.Printf("METRIC gallery_image_file_switch_p50_ms=%.3f\n", percentile(fileLat, 0.50))
	fmt.Printf("METRIC gallery_image_file_switch_p95_ms=%.3f\n", percentile(fileLat, 0.95))
	fmt.Printf("METRIC gallery_image_zip_switch_p50_ms=%.3f\n", percentile(zipLat, 0.50))
	fmt.Printf("METRIC gallery_image_zip_switch_p95_ms=%.3f\n", percentile(zipLat, 0.95))
	fmt.Printf("METRIC gallery_image_zip_304_p50_ms=%.3f\n", percentile(zip304Lat, 0.50))
	fmt.Printf("METRIC gallery_image_main_under_20_thumbs_ms=%.3f\n", mainLatMs)
	fmt.Printf("METRIC gallery_image_thumb_size_reduction_pct=%.2f\n", reductionPct)
	fmt.Printf("METRIC gallery_image_handle_release_ok=1\n")
}
