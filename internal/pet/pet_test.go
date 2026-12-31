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

func TestReadManifestExtrasAllowlistAndGuards(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	// 1. 非 bundle（单图）返回空 map，无错误
	imgPet, err := store.ImportImage("single.png", makeTestPNG(t, 32, 32), "Single")
	if err != nil {
		t.Fatal(err)
	}
	extras, err := store.ReadManifestExtras(imgPet)
	if err != nil || len(extras) != 0 {
		t.Fatalf("expected empty extras for single image, got extras=%v err=%v", extras, err)
	}

	// 2. v3 bundle：仅返回白名单扩展段，过滤非白名单敏感字段
	basePNG := makeTestPNG(t, 64, 32)
	srcDir := filepath.Join(dir, "v3pack")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(srcDir, "sheet.png"), basePNG, 0600)
	_ = os.WriteFile(filepath.Join(srcDir, "pet.json"), []byte(`{
		"schemaVersion": 3,
		"displayName": "Blaze Fox",
		"description": "Shoto fighter",
		"spritesheetPath": "sheet.png",
		"frame": {"width": 32, "height": 32},
		"animations": {"idle": {"row": 0, "frames": 2}},
		"locomotion": {
			"supportedModes": ["platformer", "run-and-gun", "side-stg", "arpg-8dir"],
			"defaultMode": "platformer",
			"facingPolicies": {"side-stg": "lock-right", "arpg-8dir": "8dir"},
			"symmetricMirror": {"horizontalMirrorRightToLeft": true, "leftNativeAnimations": ["running-left"]},
			"projectileStyle": {"color": "#f43f5e", "accentColor": "#fda4af", "shape": "rose-orb"}
		},
		"persona": {"defaultName": "炎拳狐", "traits": {"liveliness": 0.7}},
		"stats": {"maxHp": 1050},
		"combat": {"archetype": "shoto"},
		"skills": [{"id": "blaze-wave", "category": "special"}],
		"puzzle": {"pattern": "balanced"},
		"rpg": {"role": "monk"},
		"secretHostPath": "/etc/passwd",
		"rawDebug": "should-not-leak"
	}`), 0600)
	cp, err := store.ImportBundleFromDir(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	extras, err = store.ReadManifestExtras(cp)
	if err != nil {
		t.Fatalf("ReadManifestExtras failed: %v", err)
	}
	for _, want := range []string{"schemaVersion", "description", "locomotion", "persona", "stats", "combat", "skills", "puzzle", "rpg"} {
		if _, ok := extras[want]; !ok {
			t.Fatalf("missing allowlisted key %q in extras: %v", want, extras)
		}
	}
	locMap, ok := extras["locomotion"].(map[string]any)
	if !ok {
		t.Fatalf("expected locomotion object, got %T: %v", extras["locomotion"], extras["locomotion"])
	}
	if locMap["defaultMode"] != "platformer" {
		t.Fatalf("unexpected locomotion.defaultMode: %v", locMap["defaultMode"])
	}
	for _, sub := range []string{"supportedModes", "facingPolicies", "symmetricMirror", "projectileStyle"} {
		if _, exists := locMap[sub]; !exists {
			t.Fatalf("missing locomotion.%s in extras: %v", sub, locMap)
		}
	}
	for _, forbidden := range []string{"secretHostPath", "rawDebug", "spritesheetPath", "animations"} {
		if _, ok := extras[forbidden]; ok {
			t.Fatalf("forbidden key %q leaked in extras: %v", forbidden, extras)
		}
	}

	// 3. 非法 UUID 拒绝
	bad := cp
	bad.ID = "../escape"
	if _, err := store.ReadManifestExtras(bad); err == nil {
		t.Fatal("expected error for invalid UUID")
	}

	// 4. 非 Windows 环境验证符号链接拒绝
	if runtime.GOOS != "windows" {
		mPath := filepath.Join(store.Root(), cp.ID, "pet.json")
		otherFile := filepath.Join(dir, "outside.json")
		_ = os.WriteFile(otherFile, []byte(`{"description":"escape"}`), 0600)
		_ = os.Remove(mPath)
		if err := os.Symlink(otherFile, mPath); err == nil {
			if _, err := store.ReadManifestExtras(cp); err == nil {
				t.Fatal("expected symlink rejection on ReadManifestExtras")
			}
		}
	}
}

func TestServiceLifecycleTransitions(t *testing.T) {
	dir := t.TempDir()
	now := time.UnixMilli(1_000_000)
	svc := NewService(dir, config.DefaultPetConfig(), nil)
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

func TestStoreImportMultiSheetBundleZIPAndDir(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)

	basePNG := makeTestPNG(t, 128, 64)     // 4x2 of 32x32
	emotionsPNG := makeTestPNG(t, 192, 64) // 3x1 of 64x64

	manifestJSON := []byte(`{
		"schemaVersion": 2,
		"id": "multi-neko",
		"displayName": "Multi Neko",
		"frame": {"width": 32, "height": 32},
		"fps": 10,
		"defaultAnimation": "idle",
		"sheets": {
			"base": {"path": "base.png"},
			"emotions": {"path": "sheets/emotions.png", "frame": {"width": 64, "height": 64}, "fps": 12}
		},
		"animations": {
			"idle": {"sheet": "base", "row": 0, "frames": 4, "label": "Idle", "tags": ["ambient"]},
			"peek": {"sheet": "base", "row": 1, "col": 2, "frames": 2, "label": "Peek"},
			"happy": {"sheet": "emotions", "row": 0, "col": 1, "frames": 2, "fps": 14, "loop": false, "next": "idle", "label": "Happy", "tags": ["emotion", "positive"]}
		},
		"triggers": {
			"click": "happy",
			"hover": ["peek", "idle"]
		}
	}`)

	// 1. Multi-sheet ZIP import
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("multi.codex-pet/pet.json")
	_, _ = f1.Write(manifestJSON)
	f2, _ := zw.Create("multi.codex-pet/base.png")
	_, _ = f2.Write(basePNG)
	f3, _ := zw.Create("multi.codex-pet/sheets/emotions.png")
	_, _ = f3.Write(emotionsPNG)
	_ = zw.Close()

	cp, err := store.ImportBundleFromZIP(zipBuf.Bytes(), "multi.codex-pet")
	if err != nil {
		t.Fatalf("ImportBundleFromZIP multi-sheet failed: %v", err)
	}
	if cp.Sprite == nil || cp.Sprite.DefaultSheet != "base" || len(cp.Sprite.Sheets) != 2 {
		t.Fatalf("unexpected multi-sheet sprite metadata: %+v", cp.Sprite)
	}
	if cp.Sprite.Sheets["base"].FileName != cp.FileName {
		t.Fatalf("primary sheet filename mismatch: %q vs %q", cp.Sprite.Sheets["base"].FileName, cp.FileName)
	}
	emSheet := cp.Sprite.Sheets["emotions"]
	if emSheet.FrameWidth != 64 || emSheet.FrameHeight != 64 || emSheet.Columns != 3 || emSheet.Rows != 1 || emSheet.FPS != 12 {
		t.Fatalf("unexpected emotions sheet metadata: %+v", emSheet)
	}
	happy := cp.Sprite.Animations["happy"]
	if happy.Sheet != "emotions" || happy.Col != 1 || happy.Frames != 2 || happy.FPS != 14 || happy.Loop == nil || *happy.Loop || happy.Next != "idle" || happy.Label != "Happy" || len(happy.Tags) != 2 {
		t.Fatalf("unexpected happy animation: %+v", happy)
	}
	if len(cp.Sprite.Triggers["click"]) != 1 || cp.Sprite.Triggers["click"][0] != "happy" {
		t.Fatalf("unexpected click trigger: %+v", cp.Sprite.Triggers)
	}
	if len(cp.Sprite.Triggers["hover"]) != 2 || cp.Sprite.Triggers["hover"][0] != "peek" {
		t.Fatalf("unexpected hover trigger: %+v", cp.Sprite.Triggers)
	}

	// Both primary and secondary sheets resolve cleanly; unknown file rejected
	if _, mime, err := store.ResolveAssetPath(cp, cp.FileName); err != nil || mime != "image/png" {
		t.Fatalf("primary ResolveAssetPath failed: mime=%q err=%v", mime, err)
	}
	if _, mime, err := store.ResolveAssetPath(cp, emSheet.FileName); err != nil || mime != "image/png" {
		t.Fatalf("secondary ResolveAssetPath failed: mime=%q err=%v", mime, err)
	}
	if _, _, err := store.ResolveAssetPath(cp, "not-a-sheet.png"); err == nil {
		t.Fatalf("expected error for unknown asset filename")
	}

	// 2. Hybrid Codex + extra sheet directory import (top-level spritesheetPath + sheets)
	hybridDir := filepath.Join(dir, "hybrid.codex-pet")
	if err := os.MkdirAll(filepath.Join(hybridDir, "extra"), 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(hybridDir, "main.png"), basePNG, 0600)
	_ = os.WriteFile(filepath.Join(hybridDir, "extra", "emo.png"), emotionsPNG, 0600)
	_ = os.WriteFile(filepath.Join(hybridDir, "pet.json"), []byte(`{
		"displayName": "Hybrid Pet",
		"spritesheetPath": "main.png",
		"frame": {"width": 32, "height": 32},
		"defaultAnimation": "idle",
		"sheets": {
			"emo": {"path": "extra/emo.png", "frame": {"width": 64, "height": 64}}
		},
		"animations": {
			"idle": {"row": 0, "frames": 4},
			"sparkle": {"sheet": "emo", "row": 0, "frames": 3}
		}
	}`), 0600)

	cpHybrid, err := store.ImportBundleFromDir(hybridDir)
	if err != nil {
		t.Fatalf("ImportBundleFromDir hybrid failed: %v", err)
	}
	if cpHybrid.Sprite == nil || len(cpHybrid.Sprite.Sheets) != 2 || cpHybrid.Sprite.DefaultSheet == "" {
		t.Fatalf("unexpected hybrid sprite: %+v", cpHybrid.Sprite)
	}

	// 3. Validation failures: col+frames overflow, unknown sheet, unknown next
	badDir := filepath.Join(dir, "bad.codex-pet")
	_ = os.MkdirAll(badDir, 0755)
	_ = os.WriteFile(filepath.Join(badDir, "base.png"), basePNG, 0600)
	_ = os.WriteFile(filepath.Join(badDir, "pet.json"), []byte(`{
		"spritesheetPath": "base.png",
		"frame": {"width": 32, "height": 32},
		"animations": {
			"overflow": {"row": 0, "col": 3, "frames": 2}
		}
	}`), 0600)
	if _, err := store.ImportBundleFromDir(badDir); err == nil {
		t.Fatalf("expected col+frames overflow error")
	}

	_ = os.WriteFile(filepath.Join(badDir, "pet.json"), []byte(`{
		"spritesheetPath": "base.png",
		"frame": {"width": 32, "height": 32},
		"animations": {
			"badnext": {"row": 0, "frames": 2, "next": "missing"}
		}
	}`), 0600)
	if _, err := store.ImportBundleFromDir(badDir); err == nil {
		t.Fatalf("expected unknown next target error")
	}
}

func TestServiceTriggerActionAndPriority(t *testing.T) {
	dir := t.TempDir()
	now := time.UnixMilli(2_000_000)
	svc := NewService(dir, config.DefaultPetConfig(), nil)
	svc.nowFn = func() time.Time { return now }
	defer svc.Close()

	snap := svc.TriggerAction("celebrate", 3*time.Second)
	if snap.BaseAnimation != BaseAnimation("celebrate") || snap.ActiveAction != "celebrate" {
		t.Fatalf("expected celebrate active action, got %+v", snap)
	}

	// Running beats dynamic action
	svc.OnRunStart("run-x")
	if s2 := svc.Snapshot(); s2.BaseAnimation != AnimRunning {
		t.Fatalf("expected running to beat activeAction, got %q", s2.BaseAnimation)
	}
	svc.OnRunEnd("run-x", "canceled", "")
	if s3 := svc.Snapshot(); s3.BaseAnimation != BaseAnimation("celebrate") {
		t.Fatalf("expected celebrate to resume while still active, got %q", s3.BaseAnimation)
	}

	// Expiry clears active action
	now = now.Add(4 * time.Second)
	if s4 := svc.Snapshot(); s4.BaseAnimation != AnimIdle || s4.ActiveAction != "" {
		t.Fatalf("expected idle after action expiry, got %+v", s4)
	}

	// Explicit ClearAction
	svc.TriggerAction("dance", 10*time.Second)
	cleared := svc.ClearAction()
	if cleared.BaseAnimation != AnimIdle || cleared.ActiveAction != "" {
		t.Fatalf("expected idle after ClearAction, got %+v", cleared)
	}
}

func TestBuiltinNekoOjousamaBundle(t *testing.T) {
	bundleDir := filepath.Join("..", "..", "web", "static", "pet", "builtin", "neko-ojousama")
	zipPath := filepath.Join("..", "..", "docs", "pet-creation-guide", "assets", "dist", "neko-ojousama-v3.codex-pet")

	if _, err := os.Stat(filepath.Join(bundleDir, "pet.json")); err != nil {
		t.Fatalf("builtin neko-ojousama pet.json missing: %v", err)
	}
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatalf("read dist .codex-pet zip: %v", err)
	}

	checkImported := func(t *testing.T, store *Store, cp config.CustomPet) {
		t.Helper()
		if cp.Kind != "bundle" || cp.Sprite == nil {
			t.Fatalf("expected bundle pet with sprite metadata, got %+v", cp)
		}
		if len(cp.Sprite.Sheets) != 4 {
			t.Fatalf("expected 4 sheets, got %d: %+v", len(cp.Sprite.Sheets), cp.Sprite.Sheets)
		}
		for _, sk := range []string{"base", "locomotion", "social", "combat"} {
			sh, ok := cp.Sprite.Sheets[sk]
			if !ok {
				t.Fatalf("missing sheet %q", sk)
			}
			if _, mime, err := store.ResolveAssetPath(cp, sh.FileName); err != nil || mime != "image/webp" {
				t.Fatalf("ResolveAssetPath(%s=%s) failed: mime=%q err=%v", sk, sh.FileName, mime, err)
			}
		}
		if cp.Sprite.Sheets["combat"].FrameWidth != 256 || cp.Sprite.Sheets["combat"].FrameHeight != 256 {
			t.Fatalf("expected combat 256x256 wide cells, got %dx%d",
				cp.Sprite.Sheets["combat"].FrameWidth, cp.Sprite.Sheets["combat"].FrameHeight)
		}
		extras, err := store.ReadManifestExtras(cp)
		if err != nil {
			t.Fatalf("ReadManifestExtras failed: %v", err)
		}
		for _, sec := range []string{"schemaVersion", "description", "locomotion", "persona", "stats", "combat", "skills", "rpg"} {
			if _, ok := extras[sec]; !ok {
				t.Fatalf("missing allowlisted v3 section %q in extras", sec)
			}
		}
		if ver, _ := extras["schemaVersion"].(float64); ver != 3 {
			t.Fatalf("expected schemaVersion 3, got %v", extras["schemaVersion"])
		}
	}

	storeDir := NewStore(t.TempDir())
	cpDir, err := storeDir.ImportBundleFromDir(bundleDir)
	if err != nil {
		t.Fatalf("ImportBundleFromDir failed: %v", err)
	}
	checkImported(t, storeDir, cpDir)

	storeZip := NewStore(t.TempDir())
	cpZip, err := storeZip.ImportBundleFromZIP(zipBytes, "neko-ojousama-v3.codex-pet")
	if err != nil {
		t.Fatalf("ImportBundleFromZIP failed: %v", err)
	}
	checkImported(t, storeZip, cpZip)
}
