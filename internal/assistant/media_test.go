package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 构造各格式的最小合法魔数样本字节
func samplePNGBytes() []byte {
	return append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("fake-png-body-data")...)
}

func sampleJPEGBytes() []byte {
	return append([]byte{0xff, 0xd8, 0xff, 0xe0}, []byte("fake-jpeg-body-data")...)
}

func sampleGIFBytes() []byte {
	return append([]byte("GIF89a"), []byte("\x01\x00\x01\x00\x00\x00\x00;")...)
}

func sampleWebPBytes() []byte {
	b := make([]byte, 16)
	copy(b[0:4], "RIFF")
	copy(b[8:12], "WEBP")
	copy(b[12:16], "VP8 ")
	return b
}

func toDataURL(mimeType string, data []byte) string {
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func TestValidateAndDecodeImages_AllGuards(t *testing.T) {
	// 1. 4 种白名单格式全部通过
	validInputs := []ImageAttachmentInput{
		{DataURL: toDataURL("image/png", samplePNGBytes()), Name: "../../evil/pic.png"},
		{DataURL: toDataURL("image/jpeg", sampleJPEGBytes()), Name: "cat.jpg"},
		{DataURL: toDataURL("image/gif", sampleGIFBytes()), Name: "anim.gif"},
		{DataURL: toDataURL("image/webp", sampleWebPBytes()), Name: "photo.webp"},
	}
	decoded, err := ValidateAndDecodeImages(validInputs)
	if err != nil {
		t.Fatalf("expected valid 4-image batch to pass, got: %v", err)
	}
	if len(decoded) != 4 {
		t.Fatalf("decoded len = %d, want 4", len(decoded))
	}
	if decoded[0].Name != "pic.png" {
		t.Errorf("sanitized name = %q, want pic.png", decoded[0].Name)
	}

	// 2. 明确拒绝 SVG 与其他非白名单 MIME
	svg := `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>`
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"svg", toDataURL("image/svg+xml", []byte(svg))},
		{"text", toDataURL("text/plain", []byte("hello"))},
		{"pdf", toDataURL("application/pdf", []byte("%PDF-1.4"))},
		{"non_base64", "data:image/png,hello"},
		{"http_url", "https://example.com/a.png"},
	} {
		_, err := ValidateAndDecodeImages([]ImageAttachmentInput{{DataURL: tc.url}})
		if !errors.Is(err, ErrInvalidMedia) {
			t.Errorf("%s: expected ErrInvalidMedia, got %v", tc.name, err)
		}
	}

	// 3. 魔数头伪造拒绝（文本冒充 PNG、PNG 字节冒充 JPEG 等）
	for _, tc := range []struct {
		name string
		mime string
		data []byte
	}{
		{"text_as_png", "image/png", []byte("not really a png file")},
		{"png_as_jpeg", "image/jpeg", samplePNGBytes()},
		{"gif_as_webp", "image/webp", sampleGIFBytes()},
		{"svg_as_gif", "image/gif", []byte(svg)},
	} {
		_, err := ValidateAndDecodeImages([]ImageAttachmentInput{{DataURL: toDataURL(tc.mime, tc.data)}})
		if !errors.Is(err, ErrInvalidMedia) {
			t.Errorf("%s: expected ErrInvalidMedia for magic mismatch, got %v", tc.name, err)
		}
	}

	// 4. 超过 4 张拒绝
	five := make([]ImageAttachmentInput, 5)
	for i := range five {
		five[i] = ImageAttachmentInput{DataURL: toDataURL("image/png", samplePNGBytes())}
	}
	if _, err := ValidateAndDecodeImages(five); !errors.Is(err, ErrInvalidMedia) {
		t.Errorf("expected ErrInvalidMedia for 5 images, got %v", err)
	}

	// 5. 单张超过 5 MiB 拒绝
	overSingle := make([]byte, MaxSingleImageBytes+1)
	copy(overSingle, samplePNGBytes())
	if _, err := ValidateAndDecodeImages([]ImageAttachmentInput{{DataURL: toDataURL("image/png", overSingle)}}); !errors.Is(err, ErrInvalidMedia) {
		t.Errorf("expected ErrInvalidMedia for >5 MiB single image, got %v", err)
	}

	// 6. 总字节超过 16 MiB 拒绝（4 * 4.5 MiB = 18 MiB）
	each := make([]byte, 4<<20+512<<10)
	copy(each, samplePNGBytes())
	eachURL := toDataURL("image/png", each)
	fourLarge := []ImageAttachmentInput{
		{DataURL: eachURL}, {DataURL: eachURL}, {DataURL: eachURL}, {DataURL: eachURL},
	}
	if _, err := ValidateAndDecodeImages(fourLarge); !errors.Is(err, ErrInvalidMedia) {
		t.Errorf("expected ErrInvalidMedia for >16 MiB total, got %v", err)
	}
}

func TestEngine_ImageOnlyMessageAndFirstMessageSummary(t *testing.T) {
	dir := t.TempDir()
	ms := NewMediaStore(filepath.Join(dir, MediaDirName), nil)
	sessPath := filepath.Join(dir, "assistant-sessions.json")
	store := NewFileSessionStore(sessPath, 64, nil)
	store.SetMediaStore(ms)

	llm := &scriptedLLM{
		steps: []*LLMChatResponse{{Content: "I see a PNG image."}},
	}
	eng := NewEngine(EngineOptions{
		LLM:      llm,
		Sessions: store,
		Media:    ms,
	})

	var gotUserEv *Event
	sum, err := eng.Run(context.Background(), RunRequest{
		Model:   "vision/m1",
		Message: "",
		OwnerID: "owner-aaa",
		Images: []ImageAttachmentInput{
			{DataURL: toDataURL("image/png", samplePNGBytes()), Name: "secret-sk-1234567890abcdef.png"},
		},
	}, func(ev Event) {
		if ev.Type == EventUserMessage {
			cp := ev
			gotUserEv = &cp
		}
	})
	if err != nil {
		t.Fatalf("Engine.Run image-only failed: %v", err)
	}
	if gotUserEv == nil {
		t.Fatal("expected EventUserMessage to be emitted for image attachment")
	}
	atts, ok := gotUserEv.Data["attachments"].([]MediaAttachment)
	if !ok || len(atts) != 1 {
		t.Fatalf("unexpected EventUserMessage attachments: %#v", gotUserEv.Data["attachments"])
	}
	if !IsValidMediaUUID(atts[0].MediaID) {
		t.Errorf("invalid media UUID: %q", atts[0].MediaID)
	}

	// 检查会话列表摘要为 "[Image]"
	list := store.List()
	if len(list) != 1 || list[0].FirstMessage != "[Image]" {
		t.Fatalf("expected FirstMessage='[Image]', got %+v", list)
	}

	// 检查磁盘 JSON 中绝不包含 base64 原文，且重载后 attachments 完整恢复
	rawJSON, err := os.ReadFile(sessPath)
	if err != nil {
		t.Fatalf("read sessions json: %v", err)
	}
	if bytes.Contains(rawJSON, []byte("data:image/")) || bytes.Contains(rawJSON, []byte(base64.StdEncoding.EncodeToString(samplePNGBytes()))) {
		t.Fatal("session JSON must never contain base64 image data")
	}

	reloaded := NewFileSessionStore(sessPath, 64, nil)
	reloaded.SetMediaStore(ms)
	gotSess, found := reloaded.Get(sum.SessionID)
	if !found || len(gotSess.Messages) < 1 || len(gotSess.Messages[0].Attachments) != 1 {
		t.Fatalf("expected attachment to survive reload, got %+v", gotSess)
	}
	if gotSess.Messages[0].Attachments[0].MediaID != atts[0].MediaID {
		t.Errorf("reloaded mediaId mismatch")
	}
	if !reloaded.OwnsMedia("owner-aaa", atts[0].MediaID) {
		t.Error("expected owner-aaa to own uploaded media")
	}
	if reloaded.OwnsMedia("owner-bbb", atts[0].MediaID) {
		t.Error("expected owner-bbb NOT to own owner-aaa's media")
	}
	// 删除会话后孤儿媒体应被 GC 回收
	if !reloaded.Delete(sum.SessionID) {
		t.Fatal("expected Delete to return true")
	}
	if _, _, err := ms.FindFile(atts[0].MediaID); !errors.Is(err, ErrMediaNotFound) {
		t.Errorf("expected orphan media file to be deleted after session Delete, got err=%v", err)
	}
}

type captureProxyHandler struct {
	mu   sync.Mutex
	body []byte
}

func (p *captureProxyHandler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r.Body)
	p.mu.Lock()
	p.body = buf.Bytes()
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
}

func TestProxyLLMClient_HydratesMultimodalAndDegradesMissing(t *testing.T) {
	dir := t.TempDir()
	ms := NewMediaStore(filepath.Join(dir, MediaDirName), nil)
	pngBytes := samplePNGBytes()
	atts, err := ms.SaveBatch([]ImageAttachmentInput{{DataURL: toDataURL("image/png", pngBytes), Name: "ok.png"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ms.ReleaseInFlight(atts)

	// 1. 正常图文混排 + 缺失媒体降级不崩溃
	missingID := "11111111-1111-4111-8111-111111111111"
	proxy := &captureProxyHandler{}
	client := NewProxyLLMClient(proxy, "assistant")
	client.SetMediaStore(ms, nil)

	_, err = client.StreamChat(context.Background(), LLMChatRequest{
		Model: "vision/gpt-4o",
		Messages: []LLMMessage{
			{
				Role:    "user",
				Content: "Describe this image",
				Attachments: []MediaAttachment{
					atts[0],
					{MediaID: missingID, MimeType: "image/png", SizeBytes: 12},
				},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}

	var sent struct {
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(proxy.body, &sent); err != nil {
		t.Fatalf("unmarshal sent payload: %v (%s)", err, string(proxy.body))
	}
	if len(sent.Messages) != 1 || len(sent.Messages[0].Content) != 2 {
		t.Fatalf("expected 1 text + 1 valid image_url part, got %s", string(proxy.body))
	}
	if sent.Messages[0].Content[0]["type"] != "text" {
		t.Errorf("part[0] type = %v, want text", sent.Messages[0].Content[0]["type"])
	}
	imgURLObj, _ := sent.Messages[0].Content[1]["image_url"].(map[string]any)
	wantURL := toDataURL("image/png", pngBytes)
	if imgURLObj["url"] != wantURL {
		t.Errorf("image_url mismatch")
	}
	// 确认 wire JSON 不含私有字段 attachments
	if strings.Contains(string(proxy.body), `"attachments"`) {
		t.Errorf("wire JSON must not leak custom attachments field: %s", string(proxy.body))
	}

	// 2. 纯图片消息（无文本）所有附件都缺失时应优雅降级为占位文本
	wire := buildWireMessages([]LLMMessage{
		{Role: "user", Content: "", Attachments: []MediaAttachment{{MediaID: missingID, MimeType: "image/png"}}},
	}, ms, nil)
	rawWire, _ := json.Marshal(wire)
	if !strings.Contains(string(rawWire), "[Image unavailable]") {
		t.Errorf("expected graceful fallback when all images missing, got %s", string(rawWire))
	}
}

func TestMediaStore_ConcurrentGCInFlightProtection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), MediaDirName)
	ms := NewMediaStore(dir, nil)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// 放置一个 .tmp 临时文件与一个已存在孤儿文件
	tmpPath := filepath.Join(dir, "22222222-2222-4222-8222-222222222222.png.tmp.123")
	if err := os.WriteFile(tmpPath, []byte("tmp"), 0o600); err != nil {
		t.Fatal(err)
	}
	orphanID := "33333333-3333-4333-8333-333333333333"
	if err := os.WriteFile(filepath.Join(dir, orphanID+".png"), samplePNGBytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var wg sync.WaitGroup
	// 持续并发运行 GCOrphans
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				ms.GCOrphans(nil)
			}
		}()
	}

	// 在高频并发 GC 期间反复 SaveBatch 并验证 inFlight 文件始终完好无损
	pngURL := toDataURL("image/png", samplePNGBytes())
	for i := 0; i < 30; i++ {
		atts, err := ms.SaveBatch([]ImageAttachmentInput{{DataURL: pngURL, Name: "race.png"}})
		if err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("SaveBatch failed: %v", err)
		}
		if _, _, err := ms.FindFile(atts[0].MediaID); err != nil {
			stop.Store(true)
			wg.Wait()
			t.Fatalf("GC prematurely deleted in-flight media %s: %v", atts[0].MediaID, err)
		}
		ms.ReleaseInFlight(atts)
	}
	stop.Store(true)
	wg.Wait()

	// .tmp 文件必须保留
	if _, err := os.Stat(tmpPath); err != nil {
		t.Errorf("GC must not delete .tmp file: %v", err)
	}
	// 释放后再次 GC 应清空孤儿文件
	ms.GCOrphans(nil)
	if _, _, err := ms.FindFile(orphanID); !errors.Is(err, ErrMediaNotFound) {
		t.Errorf("expected orphan file to be removed by GC")
	}
}

func TestMemorySessionStore_EvictionAndTrimTriggerGC(t *testing.T) {
	dir := filepath.Join(t.TempDir(), MediaDirName)
	ms := NewMediaStore(dir, nil)
	store := NewMemorySessionStore(2)
	store.SetMediaStore(ms)

	pngURL := toDataURL("image/png", samplePNGBytes())
	atts1, _ := ms.SaveBatch([]ImageAttachmentInput{{DataURL: pngURL}})
	s1 := store.GetOrCreate("s1")
	s1.Messages = []LLMMessage{{Role: "user", Content: "old", Attachments: atts1}}
	store.Save(s1)
	ms.ReleaseInFlight(atts1)

	// 写入 s2、s3 触发 LRU 淘汰 s1 -> s1 媒体被回收
	time.Sleep(15 * time.Millisecond)
	s2 := store.GetOrCreate("s2")
	store.Save(s2)
	time.Sleep(15 * time.Millisecond)
	s3 := store.GetOrCreate("s3")
	store.Save(s3)
	if _, _, err := ms.FindFile(atts1[0].MediaID); !errors.Is(err, ErrMediaNotFound) {
		t.Errorf("expected evicted session media to be GC'd")
	}

	// 测试单会话超过 DefaultMaxSessionMessages 裁剪旧消息触发 GC
	attsOld, _ := ms.SaveBatch([]ImageAttachmentInput{{DataURL: pngURL}})
	s4 := store.GetOrCreate("s4")
	msgs := make([]LLMMessage, 0, DefaultMaxSessionMessages+10)
	msgs = append(msgs, LLMMessage{Role: "user", Content: "oldest", Attachments: attsOld})
	for i := 0; i < DefaultMaxSessionMessages+5; i++ {
		msgs = append(msgs, LLMMessage{Role: "user", Content: "m"})
	}
	s4.Messages = msgs
	store.Save(s4)
	ms.ReleaseInFlight(attsOld)
	// Save 已完成且旧消息已裁剪，再触发一次保存/GC 确认回收
	store.Save(s4)
	if _, _, err := ms.FindFile(attsOld[0].MediaID); !errors.Is(err, ErrMediaNotFound) {
		t.Errorf("expected trimmed message media to be GC'd")
	}
}
