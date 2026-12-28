package compress

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
)

// deadlineRecorder 模拟支持 SetWriteDeadline 的底层 ResponseWriter，
// 用于校验 Compress 透传路径不会吞掉 http.ResponseController 的能力。
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlineCalled bool
	lastDeadline   time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadlineCalled = true
	d.lastDeadline = t
	return nil
}

func TestCompress_SkipsMediaAndBinaryContentTypes(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 256)
	types := []string{
		"video/mp4",
		"video/webm",
		"audio/mpeg",
		"application/octet-stream",
		"image/avif",
		"image/bmp",
	}

	for _, ct := range types {
		t.Run(ct, func(t *testing.T) {
			h := Compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload)
			}))
			req := httptest.NewRequest(http.MethodGet, "/assets/sample", nil)
			req.Header.Set("Accept-Encoding", "br, gzip")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("Content-Type %q should bypass compression, got Content-Encoding=%q", ct, got)
			}
			if !bytes.Equal(rec.Body.Bytes(), payload) {
				t.Fatalf("payload mismatch for %q", ct)
			}
		})
	}
}

func TestCompress_BypassesGalleryFileAndRangeRequests(t *testing.T) {
	cases := []struct {
		name   string
		target string
		rng    string
	}{
		{name: "gallery_file", target: "/api/gallery/file?grantId=abc&rel=a.mp4", rng: ""},
		{name: "range_header", target: "/other/stream.dat", rng: "bytes=0-127"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sawOriginal bool
			h := Compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// 透传路径应直接把原始 ResponseWriter 交到下游，不包裹 compressWriter
				_, sawOriginal = w.(*deadlineRecorder)
				if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
					t.Errorf("SetWriteDeadline failed: %v", err)
				}
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("raw-stream-body"))
			}))

			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			req.Header.Set("Accept-Encoding", "br, gzip")
			if tc.rng != "" {
				req.Header.Set("Range", tc.rng)
			}
			rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			h.ServeHTTP(rec, req)

			if !sawOriginal {
				t.Fatalf("%s: expected original ResponseWriter to pass through unwrapped", tc.name)
			}
			if !rec.deadlineCalled {
				t.Fatalf("%s: expected SetWriteDeadline to reach underlying writer", tc.name)
			}
			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("%s: expected empty Content-Encoding, got %q", tc.name, got)
			}
		})
	}
}

func TestCompress_Skips206PartialContentAndPreservesContentLength(t *testing.T) {
	chunk := []byte("partial-content-bytes-0123456789")
	h := Compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "32")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(chunk)
	}))

	// 故意不带 Range 头，验证 WriteHeader(206) 自身就能强制跳过压缩并保留 Content-Length
	req := httptest.NewRequest(http.MethodGet, "/api/custom/partial", nil)
	req.Header.Set("Accept-Encoding", "br, gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("206 must not be compressed, got Content-Encoding=%q", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "32" {
		t.Fatalf("Content-Length = %q, want 32", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), chunk) {
		t.Fatalf("206 body mismatch: %q", rec.Body.Bytes())
	}
}

func TestCompress_CompressesJSONAndUnwrapsDeadline(t *testing.T) {
	raw := strings.Repeat(`{"hello":"world","items":[1,2,3,4,5]}`, 40)

	for _, ae := range []string{"br", "gzip"} {
		t.Run(ae, func(t *testing.T) {
			h := Compress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
					t.Errorf("Unwrap SetWriteDeadline failed: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, raw)
			}))

			req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
			req.Header.Set("Accept-Encoding", ae)
			rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			h.ServeHTTP(rec, req)

			if !rec.deadlineCalled {
				t.Fatalf("expected Unwrap() to forward SetWriteDeadline")
			}
			if got := rec.Header().Get("Content-Encoding"); got != ae {
				t.Fatalf("Content-Encoding = %q, want %q", got, ae)
			}

			var decoded []byte
			var err error
			if ae == "br" {
				decoded, err = io.ReadAll(brotli.NewReader(bytes.NewReader(rec.Body.Bytes())))
			} else {
				gr, gerr := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
				if gerr != nil {
					t.Fatalf("gzip.NewReader: %v", gerr)
				}
				defer gr.Close()
				decoded, err = io.ReadAll(gr)
			}
			if err != nil {
				t.Fatalf("decompress %s: %v", ae, err)
			}
			if string(decoded) != raw {
				t.Fatalf("decoded JSON mismatch")
			}
		})
	}
}
