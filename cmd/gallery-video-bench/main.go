// Command gallery-video-bench measures real local HTTP Range streaming
// performance against the actual compress.Compress + gallery.Handler stack.
//
// Benchmarks:
//  1. Sequential video switch: first 256 KiB Range latency (p50/p95) across 4 x 4 MiB fixtures.
//  2. High-frequency seek: 50 random-offset 64 KiB Range requests on a single fixture + throughput.
//  3. Concurrent cancel & Windows handle release: 24 concurrent Range requests with mid-flight
//     cancellations followed by immediate os.Remove verification.
package main

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/api/compress"
	"github.com/tinylab/tinylab/internal/api/gallery"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/owner"
	"github.com/tinylab/tinylab/internal/pathgrant"
)

const (
	benchOwner    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	fixtureCount  = 4
	fixtureSize   = 4 * 1024 * 1024 // 4 MiB each
	switchChunk   = 256 * 1024      // 256 KiB initial range
	seekCount     = 50
	seekChunkSize = 64 * 1024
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

func fetchRange(ctx context.Context, client *http.Client, target string, start, end int) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.AddCookie(&http.Cookie{Name: owner.CookieName, Value: benchOwner})
	req.Header.Set("Accept-Encoding", "br, gzip")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return 0, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	if ce := resp.Header.Get("Content-Encoding"); ce != "" {
		return 0, fmt.Errorf("unexpected Content-Encoding %q on Range video", ce)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	return int(n), err
}

func main() {
	tmpDir, err := os.MkdirTemp("", "tinylab-gallery-video-bench-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdir temp failed: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(tmpDir)

	files := make([]string, fixtureCount)
	buf := make([]byte, fixtureSize)
	for j := range buf {
		buf[j] = byte((j*31 + 17) & 0xff)
	}
	for i := range fixtureCount {
		name := fmt.Sprintf("vid%d.mp4", i)
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, buf, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "write fixture %s failed: %v\n", name, err)
			os.Exit(1)
		}
		files[i] = name
	}

	h := gallery.NewHandler(&apibase.Deps{Logger: console.New(32)})
	g, err := h.Grants().Grant(benchOwner, []pathgrant.Operation{pathgrant.OpRead}, tmpDir, true, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "grant dir failed: %v\n", err)
		os.Exit(1)
	}

	r := chi.NewRouter()
	r.Use(compress.Compress)
	r.Route("/api/gallery", func(gr chi.Router) {
		h.Register(gr)
	})
	srv := httptest.NewServer(r)
	defer srv.Close()

	transport := &http.Transport{MaxIdleConnsPerHost: 16}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	// 1. 顺序切条首段 256 KiB Range 延迟（共 20 次切换）
	const switchRuns = 20
	switchLatencies := make([]float64, 0, switchRuns)
	for i := range switchRuns {
		name := files[i%len(files)]
		target := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=" + url.QueryEscape(name)
		t0 := time.Now()
		n, err := fetchRange(context.Background(), client, target, 0, switchChunk-1)
		dt := float64(time.Since(t0).Microseconds()) / 1000.0
		if err != nil || n != switchChunk {
			fmt.Fprintf(os.Stderr, "switch %d failed: bytes=%d err=%v\n", i, n, err)
			os.Exit(2)
		}
		switchLatencies = append(switchLatencies, dt)
	}
	sort.Float64s(switchLatencies)

	// 2. 单文件高频 50 次随机位置 Range Seek 延迟与吞吐
	rng := rand.New(rand.NewSource(42))
	seekTarget := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=" + url.QueryEscape(files[0])
	seekLatencies := make([]float64, 0, seekCount)
	var totalSeekBytes int64
	seekStart := time.Now()
	for i := range seekCount {
		offset := rng.Intn(fixtureSize - seekChunkSize)
		t0 := time.Now()
		n, err := fetchRange(context.Background(), client, seekTarget, offset, offset+seekChunkSize-1)
		dt := float64(time.Since(t0).Microseconds()) / 1000.0
		if err != nil || n != seekChunkSize {
			fmt.Fprintf(os.Stderr, "seek %d failed: bytes=%d err=%v\n", i, n, err)
			os.Exit(2)
		}
		totalSeekBytes += int64(n)
		seekLatencies = append(seekLatencies, dt)
	}
	seekElapsed := time.Since(seekStart).Seconds()
	sort.Float64s(seekLatencies)
	throughputMBps := 0.0
	if seekElapsed > 0 {
		throughputMBps = (float64(totalSeekBytes) / (1024 * 1024)) / seekElapsed
	}

	// 3. 并发中断取消后的资源/句柄回收校验
	var wg sync.WaitGroup
	for w := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			if id%2 == 0 {
				go func() {
					time.Sleep(time.Duration((id%4)+1) * time.Millisecond)
					cancel()
				}()
			}
			target := srv.URL + "/api/gallery/file?grantId=" + url.QueryEscape(g.ID) + "&rel=" + url.QueryEscape(files[id%len(files)])
			_, _ = fetchRange(ctx, client, target, 0, fixtureSize-1)
			cancel()
		}(w)
	}
	wg.Wait()
	transport.CloseIdleConnections()

	// 验证全部测试视频均可立即删除（无 Windows 文件句柄泄漏）
	for _, name := range files {
		p := filepath.Join(tmpDir, name)
		var rmErr error
		for attempt := range 5 {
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

	fmt.Printf("METRIC gallery_video_switch_p50_ms=%.3f\n", percentile(switchLatencies, 0.50))
	fmt.Printf("METRIC gallery_video_switch_p95_ms=%.3f\n", percentile(switchLatencies, 0.95))
	fmt.Printf("METRIC gallery_video_seek_p50_ms=%.3f\n", percentile(seekLatencies, 0.50))
	fmt.Printf("METRIC gallery_video_seek_p95_ms=%.3f\n", percentile(seekLatencies, 0.95))
	fmt.Printf("METRIC gallery_video_seek_throughput_mbps=%.1f\n", throughputMBps)
	fmt.Printf("METRIC gallery_video_handle_release_ok=1\n")
}
