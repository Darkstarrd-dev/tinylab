package pet

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tinylab/tinylab/internal/config"
)

func TestReduceBaseAnimationPriority(t *testing.T) {
	now := int64(100_000)

	// 1. waiting beats everything
	got := ReduceBaseAnimation(StateInput{
		PendingApprovals: 1,
		ActiveRuns:       2,
		LastErrorAt:      now - 100,
		ErrorHoldMs:      15_000,
		LastCompletedAt:  now - 50,
		WavingUntil:      now + 5_000,
		Now:              now,
	})
	if got != AnimWaiting {
		t.Fatalf("expected waiting, got %q", got)
	}

	// 2. running beats failed/review/waving
	got = ReduceBaseAnimation(StateInput{
		ActiveRuns:      1,
		LastErrorAt:     now - 100,
		ErrorHoldMs:     15_000,
		LastCompletedAt: now - 50,
		WavingUntil:     now + 5_000,
		Now:             now,
	})
	if got != AnimRunning {
		t.Fatalf("expected running, got %q", got)
	}

	// 3. failed beats review/waving while within errorHoldMs and unacked
	got = ReduceBaseAnimation(StateInput{
		LastErrorAt:     now - 5_000,
		ErrorHoldMs:     15_000,
		LastCompletedAt: now - 100,
		WavingUntil:     now + 5_000,
		Now:             now,
	})
	if got != AnimFailed {
		t.Fatalf("expected failed, got %q", got)
	}

	// 4. expired error falls through to review
	got = ReduceBaseAnimation(StateInput{
		LastErrorAt:     now - 20_000,
		ErrorHoldMs:     15_000,
		LastCompletedAt: now - 100,
		WavingUntil:     now + 5_000,
		Now:             now,
	})
	if got != AnimReview {
		t.Fatalf("expected review after error expiry, got %q", got)
	}

	// 5. acked completion falls through to waving
	got = ReduceBaseAnimation(StateInput{
		LastCompletedAt: now - 100,
		LastReviewedAt:  now - 50,
		WavingUntil:     now + 2_000,
		Now:             now,
	})
	if got != AnimWaving {
		t.Fatalf("expected waving, got %q", got)
	}

	// 6. expired waving falls through to idle
	got = ReduceBaseAnimation(StateInput{
		WavingUntil: now - 1,
		Now:         now,
	})
	if got != AnimIdle {
		t.Fatalf("expected idle, got %q", got)
	}
}

func TestReadWebPDimensions(t *testing.T) {
	// VP8X chunk: 1536x1872 (8*192 x 9*208)
	makeVP8X := func(w, h int) []byte {
		var buf bytes.Buffer
		buf.WriteString("RIFF")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+10))
		buf.WriteString("WEBP")
		buf.WriteString("VP8X")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(10))
		payload := make([]byte, 10)
		w1 := w - 1
		h1 := h - 1
		payload[4] = byte(w1 & 0xff)
		payload[5] = byte((w1 >> 8) & 0xff)
		payload[6] = byte((w1 >> 16) & 0xff)
		payload[7] = byte(h1 & 0xff)
		payload[8] = byte((h1 >> 8) & 0xff)
		payload[9] = byte((h1 >> 16) & 0xff)
		buf.Write(payload)
		return buf.Bytes()
	}

	w, h, ok := ReadWebPDimensions(makeVP8X(1536, 1872))
	if !ok || w != 1536 || h != 1872 {
		t.Fatalf("VP8X failed: got (%d,%d,%v)", w, h, ok)
	}

	// VP8L chunk: 384x416
	makeVP8L := func(w, h int) []byte {
		var buf bytes.Buffer
		buf.WriteString("RIFF")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+5))
		buf.WriteString("WEBP")
		buf.WriteString("VP8L")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(5))
		w1 := uint32(w - 1)
		h1 := uint32(h - 1)
		bits := (w1 & 0x3fff) | ((h1 & 0x3fff) << 14)
		payload := []byte{
			0x2f,
			byte(bits & 0xff),
			byte((bits >> 8) & 0xff),
			byte((bits >> 16) & 0xff),
			byte((bits >> 24) & 0xff),
		}
		buf.Write(payload)
		return buf.Bytes()
	}
	w, h, ok = ReadWebPDimensions(makeVP8L(384, 416))
	if !ok || w != 384 || h != 416 {
		t.Fatalf("VP8L failed: got (%d,%d,%v)", w, h, ok)
	}

	// VP8 lossy chunk: 640x480
	makeVP8 := func(w, h int) []byte {
		var buf bytes.Buffer
		buf.WriteString("RIFF")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+10))
		buf.WriteString("WEBP")
		buf.WriteString("VP8 ")
		_ = binary.Write(&buf, binary.LittleEndian, uint32(10))
		payload := make([]byte, 10)
		payload[3], payload[4], payload[5] = 0x9d, 0x01, 0x2a
		binary.LittleEndian.PutUint16(payload[6:8], uint16(w))
		binary.LittleEndian.PutUint16(payload[8:10], uint16(h))
		buf.Write(payload)
		return buf.Bytes()
	}
	w, h, ok = ReadWebPDimensions(makeVP8(640, 480))
	if !ok || w != 640 || h != 480 {
		t.Fatalf("VP8 failed: got (%d,%d,%v)", w, h, ok)
	}
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 100, G: 200, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestStoreImportImageAndResolve(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	pngBytes := makeTestPNG(t, 64, 64)
	cp, err := store.ImportImage("my_buddy.png", pngBytes, "Buddy")
	if err != nil {
		t.Fatalf("ImportImage failed: %v", err)
	}
	if !IsValidUUID(cp.ID) {
		t.Fatalf("expected valid UUID, got %q", cp.ID)
	}
	if cp.Kind != "image" || cp.MimeType != "image/png" || cp.Label != "Buddy" {
		t.Fatalf("unexpected custom pet metadata: %+v", cp)
	}

	abs, mime, err := store.ResolveAssetPath(cp, cp.FileName)
	if err != nil {
		t.Fatalf("ResolveAssetPath failed: %v", err)
	}
	if mime != "image/png" || !strings.HasSuffix(abs, cp.FileName) {
		t.Fatalf("unexpected resolved asset: %q (%s)", abs, mime)
	}

	// Reject path traversal
	if _, _, err := store.ResolveAssetPath(cp, "../evil.png"); err == nil {
		t.Fatalf("expected traversal error")
	}
	// Reject bad UUID
	bad := cp
	bad.ID = "../escape"
	if _, _, err := store.ResolveAssetPath(bad, cp.FileName); err == nil {
		t.Fatalf("expected bad UUID error")
	}
	// Reject fake PNG payload
	if _, err := store.ImportImage("fake.png", []byte("not a png"), ""); err == nil {
		t.Fatalf("expected fake png rejection")
	}

	if err := store.DeletePetFiles(cp); err != nil {
		t.Fatalf("DeletePetFiles failed: %v", err)
	}
	if _, _, err := store.ResolveAssetPath(cp, cp.FileName); err == nil {
		t.Fatalf("expected asset gone after delete")
	}
}

func TestStoreImportCodexBundleZIPAndDir(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	// Build a standard 8x9 Codex sheet (1536x1872) as VP8X WebP
	var webpBuf bytes.Buffer
	webpBuf.WriteString("RIFF")
	_ = binary.Write(&webpBuf, binary.LittleEndian, uint32(4+8+10))
	webpBuf.WriteString("WEBP")
	webpBuf.WriteString("VP8X")
	_ = binary.Write(&webpBuf, binary.LittleEndian, uint32(10))
	payload := make([]byte, 10)
	w1, h1 := 1536-1, 1872-1
	payload[4], payload[5], payload[6] = byte(w1), byte(w1>>8), byte(w1>>16)
	payload[7], payload[8], payload[9] = byte(h1), byte(h1>>8), byte(h1>>16)
	webpBuf.Write(payload)
	webpBytes := webpBuf.Bytes()

	manifestJSON := []byte(`{"id":"codex-cat","displayName":"Codex Cat"}`)

	// 1. Test ZIP bundle import with nested top-level folder
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("cat.codex-pet/pet.json")
	_, _ = f1.Write(manifestJSON)
	f2, _ := zw.Create("cat.codex-pet/spritesheet.webp")
	_, _ = f2.Write(webpBytes)
	_ = zw.Close()

	cp, err := store.ImportBundleFromZIP(zipBuf.Bytes(), "cat.codex-pet.zip")
	if err != nil {
		t.Fatalf("ImportBundleFromZIP failed: %v", err)
	}
	if cp.Kind != "bundle" || cp.Label != "Codex Cat" || cp.Sprite == nil {
		t.Fatalf("unexpected bundle metadata: %+v", cp)
	}
	if cp.Sprite.Columns != 8 || cp.Sprite.Rows != 9 || cp.Sprite.FrameWidth != 192 || cp.Sprite.FrameHeight != 208 {
		t.Fatalf("unexpected codex default sprite dims: %+v", cp.Sprite)
	}
	if len(cp.Sprite.Animations) != 9 {
		t.Fatalf("expected 9 codex default animations, got %d", len(cp.Sprite.Animations))
	}

	// 2. Test traversal rejection in ZIP
	var badZip bytes.Buffer
	bzw := zip.NewWriter(&badZip)
	bf, _ := bzw.Create("../evil/pet.json")
	_, _ = bf.Write(manifestJSON)
	_ = bzw.Close()
	if _, err := store.ImportBundleFromZIP(badZip.Bytes(), "evil.zip"); err == nil {
		t.Fatalf("expected zip-slip rejection")
	}

	// 3. Test directory import (explicit PNG manifest)
	srcDir := filepath.Join(dir, "src.codex-pet")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	pngSheet := makeTestPNG(t, 128, 64)
	_ = os.WriteFile(filepath.Join(srcDir, "sheet.png"), pngSheet, 0600)
	_ = os.WriteFile(filepath.Join(srcDir, "pet.json"), []byte(`{
		"displayName": "Mini Bot",
		"spritesheetPath": "sheet.png",
		"frame": {"width": 32, "height": 32},
		"fps": 10,
		"defaultAnimation": "idle",
		"animations": {
			"idle": {"row": 0, "frames": 4},
			"running": {"row": 1, "frames": 4}
		}
	}`), 0600)

	cpDir, err := store.ImportBundleFromDir(filepath.Join(srcDir, "pet.json"))
	if err != nil {
		t.Fatalf("ImportBundleFromDir failed: %v", err)
	}
	if cpDir.Sprite == nil || cpDir.Sprite.Columns != 4 || cpDir.Sprite.Rows != 2 {
		t.Fatalf("unexpected dir bundle sprite: %+v", cpDir.Sprite)
	}

	// 4. Test symlink rejection on non-Windows or when symlink creation is permitted
	if runtime.GOOS != "windows" {
		symDir := filepath.Join(dir, "sym.codex-pet")
		_ = os.MkdirAll(symDir, 0755)
		_ = os.WriteFile(filepath.Join(symDir, "pet.json"), []byte(`{"spritesheetPath":"sheet.png"}`), 0600)
		if err := os.Symlink(filepath.Join(srcDir, "sheet.png"), filepath.Join(symDir, "sheet.png")); err == nil {
			if _, err := store.ImportBundleFromDir(symDir); err == nil {
				t.Fatalf("expected symlink rejection")
			}
		}
	}
}

func TestPlacementClampingAndAnchorRoundTrip(t *testing.T) {
	primary := Rect{X: 0, Y: 0, Width: 1920, Height: 1080}
	secondary := Rect{X: 1920, Y: 0, Width: 1280, Height: 720}
	winSize := Size{Width: 181, Height: 184} // odd width tests halfWidth floor stability

	anchor := DefaultWindowAnchor(primary, winSize)
	bounds := WindowBounds(anchor, winSize, []Rect{primary, secondary})
	if bounds.Width != 181 || bounds.Height != 184 {
		t.Fatalf("unexpected size: %+v", bounds)
	}
	roundTrip := WindowAnchorOf(bounds)
	if roundTrip != anchor {
		t.Fatalf("odd-width anchor drifted: want %+v got %+v", anchor, roundTrip)
	}

	// Unplugged monitor: anchor on removed display clamps cleanly onto remaining display
	offscreen := Point{X: 3100, Y: 600}
	clamped := WindowBounds(offscreen, winSize, []Rect{primary})
	if clamped.X+clamped.Width > primary.X+primary.Width {
		t.Fatalf("clamped window overflows primary right edge: %+v", clamped)
	}
	if clamped.Y+clamped.Height > primary.Y+primary.Height {
		t.Fatalf("clamped window overflows primary bottom edge: %+v", clamped)
	}
}

func TestServiceLifecycleTransitions(t *testing.T) {
	dir := t.TempDir()
	now := time.UnixMilli(1_000_000)
	svc := NewService(dir, config.DefaultPetConfig(), nil, nil)
	svc.nowFn = func() time.Time { return now }
	defer svc.Close()

	if snap := svc.Snapshot(); snap.BaseAnimation != AnimIdle {
		t.Fatalf("initial state expected idle, got %q", snap.BaseAnimation)
	}

	svc.OnRunStart("run-1")
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimRunning || snap.ActiveRuns != 1 {
		t.Fatalf("expected running, got %+v", snap)
	}

	svc.OnApprovalPending("run-1", "apr-1")
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimWaiting || snap.PendingApprovals != 1 {
		t.Fatalf("expected waiting, got %+v", snap)
	}

	svc.OnApprovalResolved("run-1", "apr-1")
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimRunning {
		t.Fatalf("expected back to running, got %q", snap.BaseAnimation)
	}

	svc.OnRunEnd("run-1", "completed", "")
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimReview || !snap.Unreviewed {
		t.Fatalf("expected review after completion, got %+v", snap)
	}

	svc.Acknowledge()
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimIdle || snap.Unreviewed {
		t.Fatalf("expected idle after ack, got %+v", snap)
	}

	svc.Wake(3 * time.Second)
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimWaving {
		t.Fatalf("expected waving, got %q", snap.BaseAnimation)
	}

	now = now.Add(4 * time.Second)
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimIdle {
		t.Fatalf("expected idle after wave expiry, got %q", snap.BaseAnimation)
	}

	svc.OnRunStart("run-2")
	svc.OnRunEnd("run-2", "error", "upstream boom")
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimFailed || snap.LastError != "upstream boom" {
		t.Fatalf("expected failed, got %+v", snap)
	}
	svc.Acknowledge()
	if snap := svc.Snapshot(); snap.BaseAnimation != AnimIdle {
		t.Fatalf("expected idle after error ack, got %q", snap.BaseAnimation)
	}
}
