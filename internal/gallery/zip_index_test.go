package gallery

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func buildZipWithFiles(t *testing.T, files []struct {
	name    string
	content []byte
	nonUTF8 bool
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		hdr := &zip.FileHeader{
			Name:   f.name,
			Method: zip.Deflate,
		}
		if f.nonUTF8 {
			hdr.NonUTF8 = true
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create header %q: %v", f.name, err)
		}
		if _, err := w.Write(f.content); err != nil {
			t.Fatalf("write %q: %v", f.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestZipIndex_LookupEquivalenceGBKAndAvif(t *testing.T) {
	gbkName, err := simplifiedchinese.GBK.NewEncoder().String("漫画/01.avif")
	if err != nil {
		t.Fatalf("encode gbk: %v", err)
	}
	rawZip := buildZipWithFiles(t, []struct {
		name    string
		content []byte
		nonUTF8 bool
	}{
		{name: "dir/01.png", content: []byte("png-bytes")},
		{name: gbkName, content: []byte("avif-bytes"), nonUTF8: true},
		{name: "sub/photo.jpg", content: []byte("jpg-bytes")},
	})

	if !IsSupportedExt("sample.avif") || !IsSupportedExt("SAMPLE.AVIF") {
		t.Fatalf("expected .avif to be supported")
	}

	manifest, err := ListZipEntries(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		t.Fatalf("ListZipEntries: %v", err)
	}
	if manifest.Total != 3 {
		t.Fatalf("want 3 entries including .avif, got %d", manifest.Total)
	}

	idx, err := NewZipIndex(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		t.Fatalf("NewZipIndex: %v", err)
	}

	// 按路径查找与 GetZipEntry 完全等价（含 UTF-8 与 GBK 路径）
	for _, tc := range []struct {
		ident    string
		wantBody string
		wantCT   string
	}{
		{"dir/01.png", "png-bytes", "image/png"},
		{"漫画/01.avif", "avif-bytes", "image/avif"},
		{"0", "png-bytes", "image/png"},
		{"1", "avif-bytes", "image/avif"},
		{"2", "jpg-bytes", "image/jpeg"},
	} {
		got1, ct1, err1 := idx.GetEntry(tc.ident)
		if err1 != nil {
			t.Fatalf("ZipIndex.GetEntry(%q): %v", tc.ident, err1)
		}
		got2, ct2, err2 := GetZipEntry(bytes.NewReader(rawZip), int64(len(rawZip)), tc.ident)
		if err2 != nil {
			t.Fatalf("GetZipEntry(%q): %v", tc.ident, err2)
		}
		if string(got1) != tc.wantBody || string(got2) != tc.wantBody {
			t.Fatalf("ident %q body mismatch: idx=%q direct=%q want=%q", tc.ident, got1, got2, tc.wantBody)
		}
		if ct1 != tc.wantCT || ct2 != tc.wantCT {
			t.Fatalf("ident %q ct mismatch: idx=%q direct=%q want=%q", tc.ident, ct1, ct2, tc.wantCT)
		}
	}

	// 缺失条目返回 ErrEntryNotFound
	if _, _, err := idx.GetEntry("does-not-exist.png"); !IsNotFound(err) {
		t.Fatalf("expected ErrEntryNotFound, got %v", err)
	}
}

func TestZipIndex_OversizedEntryRejected(t *testing.T) {
	// 高压缩比全零载荷超过 maxZipEntrySize（100 MiB），压缩后仅约 100 KiB，快速测试截断防线。
	oversized := make([]byte, maxZipEntrySize+1024)
	rawZip := buildZipWithFiles(t, []struct {
		name    string
		content []byte
		nonUTF8 bool
	}{
		{name: "huge.png", content: oversized},
	})
	idx, err := NewZipIndex(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		t.Fatalf("NewZipIndex: %v", err)
	}
	_, _, err = idx.GetEntry("huge.png")
	if err == nil || !strings.Contains(err.Error(), "exceeds size limit") {
		t.Fatalf("expected size limit error, got %v", err)
	}
}
