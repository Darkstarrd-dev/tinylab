package pet

import (
	"bytes"
	"encoding/binary"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"strings"
)

var allowedImageFormats = map[string]string{
	".png":  "image/png",
	".apng": "image/apng",
	".gif":  "image/gif",
	".webp": "image/webp",
	".svg":  "image/svg+xml",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
}

// ClassifyImageExt returns the canonical lower-case extension and MIME type
// for a supported pet image file, or ok=false if unsupported.
func ClassifyImageExt(name string) (ext string, mimeType string, ok bool) {
	ext = strings.ToLower(filepath.Ext(name))
	mimeType, ok = allowedImageFormats[ext]
	return ext, mimeType, ok
}

// ReadWebPDimensions parses VP8X, VP8L, or VP8 lossy chunk headers in pure Go
// (zero CGO, zero external dependencies) and returns canvas width & height.
func ReadWebPDimensions(buf []byte) (width, height int, ok bool) {
	if len(buf) < 20 || string(buf[0:4]) != "RIFF" || string(buf[8:12]) != "WEBP" {
		return 0, 0, false
	}
	offset := 12
	for offset+8 <= len(buf) {
		chunkType := string(buf[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(buf[offset+4 : offset+8]))
		dataOffset := offset + 8
		if chunkSize < 0 || dataOffset+chunkSize > len(buf) {
			return 0, 0, false
		}
		switch chunkType {
		case "VP8X":
			if chunkSize >= 10 {
				w := readUint24LE(buf[dataOffset+4:dataOffset+7]) + 1
				h := readUint24LE(buf[dataOffset+7:dataOffset+10]) + 1
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		case "VP8L":
			if chunkSize >= 5 && buf[dataOffset] == 0x2f {
				b0 := int(buf[dataOffset+1])
				b1 := int(buf[dataOffset+2])
				b2 := int(buf[dataOffset+3])
				b3 := int(buf[dataOffset+4])
				w := 1 + (((b1 & 0x3f) << 8) | b0)
				h := 1 + (((b3 & 0x0f) << 10) | (b2 << 2) | ((b1 & 0xc0) >> 6))
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		case "VP8 ":
			if chunkSize >= 10 &&
				buf[dataOffset+3] == 0x9d &&
				buf[dataOffset+4] == 0x01 &&
				buf[dataOffset+5] == 0x2a {
				w := int(binary.LittleEndian.Uint16(buf[dataOffset+6:dataOffset+8]) & 0x3fff)
				h := int(binary.LittleEndian.Uint16(buf[dataOffset+8:dataOffset+10]) & 0x3fff)
				if w > 0 && h > 0 {
					return w, h, true
				}
			}
		}
		offset = dataOffset + chunkSize + (chunkSize & 1)
	}
	return 0, 0, false
}

func readUint24LE(b []byte) int {
	return int(b[0]) | (int(b[1]) << 8) | (int(b[2]) << 16)
}

// ReadImageDimensions parses raster dimensions for WebP, PNG/APNG, GIF, or JPEG
// without external dependencies.
func ReadImageDimensions(buf []byte) (width, height int, ok bool) {
	if w, h, ok := ReadWebPDimensions(buf); ok {
		return w, h, true
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(buf))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}

// ValidateImagePayload performs basic magic-byte / SVG header validation so
// non-image payloads disguised with image extensions are rejected.
func ValidateImagePayload(ext string, buf []byte) bool {
	if len(buf) == 0 {
		return false
	}
	switch ext {
	case ".png", ".apng":
		return len(buf) >= 8 && bytes.Equal(buf[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	case ".gif":
		return len(buf) >= 6 && (bytes.HasPrefix(buf, []byte("GIF87a")) || bytes.HasPrefix(buf, []byte("GIF89a")))
	case ".webp":
		return len(buf) >= 12 && string(buf[0:4]) == "RIFF" && string(buf[8:12]) == "WEBP"
	case ".jpg", ".jpeg":
		return len(buf) >= 3 && buf[0] == 0xff && buf[1] == 0xd8 && buf[2] == 0xff
	case ".svg":
		head := buf
		if len(head) > 1024 {
			head = head[:1024]
		}
		trimmed := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(head), "\xef\xbb\xbf")))
		return strings.Contains(trimmed, "<svg")
	default:
		return false
	}
}
