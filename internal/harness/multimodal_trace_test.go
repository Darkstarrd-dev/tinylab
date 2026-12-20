// multimodal_trace_test.go — 纯文本 SSE、text+image、text+image+video、
// image-generate、image-edit（multipart）、trace.enabled=false 时 0ms
// trace_get 命中、Combo fallback 串联、5 MiB base64 净化后体积受控
// （验收套件 4）。全部经真实 proxy.Handler + httptest 上游。
package harness

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/proxy"
)

// mmProvider 返回多模态测试 provider（文本/视觉/视频/图像/嵌入模型齐备）。
func mmProvider() config.Provider {
	return config.Provider{
		ID: "mm", Name: "MM Provider", Prefix: "mm",
		BaseURL: "http://127.0.0.1:1", APIType: "openai", IsActive: true,
		Keys: []config.Key{{ID: "k1", Key: "sk-mm", Name: "K1", IsActive: true}},
		Models: []config.ModelDef{
			{ID: "gpt-4o", QuotaType: "limited", Capabilities: []string{"text"}},
			{ID: "gpt-4o-vision", QuotaType: "limited", Capabilities: []string{"text", "vision", "video"}},
			{ID: "gpt-image-1", QuotaType: "limited", Kind: "image", ImgProtocol: "gpt", Capabilities: []string{"image-generate", "image-edit"}},
			{ID: "text-embedding-3", QuotaType: "limited", Capabilities: []string{"embedding"}},
			{ID: "bad-model", QuotaType: "limited", Capabilities: []string{"text"}},
		},
	}
}

// mmUpstream 是多模态测试上游：
//   - chat（非流式）：回显收到的请求摘要（model/图像部件数/视频部件数/
//     是否 multipart），供断言路由与重写结果；model 含 "bad" → 500。
//   - chat（流式）：SSE 三块 + usage + [DONE]。
//   - /v1/images/generations：b64_json 响应。
//   - /v1/images/edits：回显 model 字段、Content-Type、是否 multipart。
//   - /v1/embeddings：向量响应。
func mmUpstream() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		writeJSON := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			var parsed map[string]any
			_ = json.Unmarshal(body, &parsed)
			model, _ := parsed["model"].(string)
			if strings.Contains(model, "bad") {
				writeJSON(http.StatusInternalServerError, map[string]any{"error": map[string]any{"message": "boom"}})
				return
			}
			if stream, _ := parsed["stream"].(bool); stream {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				fl := w.(http.Flusher)
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
				fl.Flush()
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n")
				fl.Flush()
				fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":2}}\n\n")
				fl.Flush()
				fmt.Fprint(w, "data: [DONE]\n\n")
				fl.Flush()
				return
			}
			// 回显请求摘要（作为 content 字符串），供测试断言。
			summary := map[string]any{"model": model, "imageParts": 0, "videoParts": 0, "msgCount": 0}
			if msgs, ok := parsed["messages"].([]any); ok {
				summary["msgCount"] = len(msgs)
				for _, m := range msgs {
					mm, _ := m.(map[string]any)
					content, _ := mm["content"].([]any)
					for _, part := range content {
						pm, _ := part.(map[string]any)
						switch pm["type"] {
						case "image_url":
							summary["imageParts"] = summary["imageParts"].(int) + 1
						case "video_url":
							summary["videoParts"] = summary["videoParts"].(int) + 1
						}
					}
				}
			}
			summaryJSON, _ := json.Marshal(summary)
			writeJSON(http.StatusOK, map[string]any{
				"id": "chatcmpl-mm", "object": "chat.completion", "model": model,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": string(summaryJSON)}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 9, "completion_tokens": 3},
			})
		case "/v1/images/generations":
			writeJSON(http.StatusOK, map[string]any{
				"created": 1,
				"data":    []any{map[string]any{"b64_json": strings.Repeat("A", 512) + "=="}},
			})
		case "/v1/images/edits":
			model := extractMultipartField(string(body), "model")
			writeJSON(http.StatusOK, map[string]any{
				"created": 1,
				"data":    []any{map[string]any{"b64_json": strings.Repeat("B", 128)}},
				"echo": map[string]any{
					"model":       model,
					"contentType": r.Header.Get("Content-Type"),
					"isMultipart": strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/"),
					"bodyBytes":   len(body),
				},
			})
		case "/v1/embeddings":
			writeJSON(http.StatusOK, map[string]any{
				"object": "list",
				"data":   []any{map[string]any{"object": "embedding", "index": 0, "embedding": []float64{0.5, 0.25}}},
			})
		default:
			writeJSON(http.StatusNotFound, map[string]any{"error": map[string]any{"message": "unknown path"}})
		}
	}
}

func newMMEnv(t *testing.T) *testEnv {
	t.Helper()
	return newTestEnv(t, testEnvOpts{
		WithRealProxy:   true,
		UpstreamHandler: mmUpstream(),
		Providers:       []config.Provider{mmProvider()},
	})
}

// latestTrace 取缓存中最新一条记录（按时间倒序首个）。
func latestTrace(t *testing.T, env *testEnv) TraceRecord {
	t.Helper()
	items := env.Svc.Traces().List(TraceListFilter{Limit: 50})
	if len(items) == 0 {
		t.Fatal("no traces in cache")
	}
	rec, ok := env.Svc.Traces().Get(items[0].ID)
	if !ok {
		t.Fatalf("trace %s vanished", items[0].ID)
	}
	return rec
}

// TestInvokePlainTextSSETrace 验证纯文本 SSE 流式调用：上游字节原样
// 透传 + tinylab_trace 尾事件 + trace_get 0ms 内存命中（trace.enabled=false
// 默认关闭落盘，缓存仍工作）。
func TestInvokePlainTextSSETrace(t *testing.T) {
	env := newMMEnv(t)

	req := httptest.NewRequest(http.MethodPost, "/api/harness/invoke", strings.NewReader(`{
		"providerId":"mm","modelId":"gpt-4o","prompt":"hi","stream":true
	}`))
	req.Host = "127.0.0.1:20128"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	env.Svc.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	// 上游 SSE 块原样透传。
	if !strings.Contains(body, "Hel") || !strings.Contains(body, "lo") {
		t.Fatalf("SSE chunks not relayed: %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatal("upstream [DONE] not relayed")
	}
	// tinylab_trace 尾事件。
	idx := strings.Index(body, "event: tinylab_trace")
	if idx < 0 {
		t.Fatalf("tinylab_trace tail event missing: %q", body)
	}
	tail := body[idx:]
	dataLine := ""
	for _, line := range strings.Split(tail, "\n") {
		if strings.HasPrefix(line, "data: ") {
			dataLine = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	var tailData map[string]any
	if err := json.Unmarshal([]byte(dataLine), &tailData); err != nil {
		t.Fatalf("tail event data not JSON: %v (%q)", err, dataLine)
	}
	traceID, _ := tailData["traceId"].(string)
	if traceID == "" {
		t.Fatal("tail event missing traceId")
	}
	// trace_get：trace.enabled=false（默认）下 0ms 内存命中。
	got, apiErr := env.Svc.TraceGet(traceID, "structured")
	if apiErr != nil {
		t.Fatalf("trace_get: %v", apiErr)
	}
	if got.Source != "memory" {
		t.Fatalf("trace source = %q, want memory (0ms hit with trace.enabled=false)", got.Source)
	}
}

// TestInvokeTextImageTraceRedacted 验证 text+image 调用：上游收到图像
// 部件；TraceCache 中的请求载荷已净化（data URL 载荷被占位符替换）。
func TestInvokeTextImageTraceRedacted(t *testing.T) {
	env := newMMEnv(t)
	blob := tinyPNG16
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "gpt-4o-vision",
		Kind: KindMultimodal, Prompt: "what is this?", Images: []string{"data:image/png;base64," + blob},
	})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	// 上游确实收到 1 个图像部件（回显摘要）。
	var echo struct {
		Model      string `json:"model"`
		ImageParts int    `json:"imageParts"`
	}
	if err := json.Unmarshal([]byte(res.Text), &echo); err != nil {
		t.Fatalf("echo parse: %v (%q)", err, res.Text)
	}
	if echo.ImageParts != 1 || echo.Model != "gpt-4o-vision" {
		t.Fatalf("upstream echo wrong: %+v", echo)
	}
	// Trace 净化：data URL 载荷被替换，MIME 前缀保留。
	rec, ok := env.Svc.Traces().Get(res.TraceID)
	if !ok {
		t.Fatalf("trace %s missing", res.TraceID)
	}
	payload := string(rec.ReqPayload)
	if strings.Contains(payload, blob) {
		t.Fatal("image base64 leaked into trace payload")
	}
	if !strings.Contains(payload, "data:image/png;base64,[redacted:") {
		t.Fatalf("data URL not redacted with MIME preserved: %s", clipProbeText(payload, 300))
	}
}

// TestInvokeTextImageVideoTraceRedacted 验证 text+image+video（原始
// messages 透传，含 video_url 部件）：上游收到视频部件；trace 净化。
func TestInvokeTextImageVideoTraceRedacted(t *testing.T) {
	env := newMMEnv(t)
	// 造一段"视频 base64"（随机字节 → 真 base64 字符分布）。
	raw := make([]byte, 8192)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	videoB64 := base64.StdEncoding.EncodeToString(raw)
	messages := []map[string]any{{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "describe this video"},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + tinyPNG1x1}},
			map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + videoB64}},
		},
	}}
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "gpt-4o-vision", Kind: KindMultimodal, Messages: messages,
	})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	var echo struct {
		ImageParts int `json:"imageParts"`
		VideoParts int `json:"videoParts"`
	}
	if err := json.Unmarshal([]byte(res.Text), &echo); err != nil {
		t.Fatalf("echo parse: %v", err)
	}
	if echo.ImageParts != 1 || echo.VideoParts != 1 {
		t.Fatalf("upstream echo wrong: %+v", echo)
	}
	rec, ok := env.Svc.Traces().Get(res.TraceID)
	if !ok {
		t.Fatalf("trace missing")
	}
	payload := string(rec.ReqPayload)
	if strings.Contains(payload, videoB64) || strings.Contains(payload, tinyPNG16) {
		t.Fatal("media base64 leaked into trace payload")
	}
	if !strings.Contains(payload, "data:video/mp4;base64,[redacted:") {
		t.Fatalf("video data URL not redacted: %s", clipProbeText(payload, 300))
	}
}

// TestInvokeImageGenerateMediaPolicy 验证 image-generate：默认响应体净化
// （b64_json 占位）；includeMediaBase64=true 保留原文；trace 恒净化。
func TestInvokeImageGenerateMediaPolicy(t *testing.T) {
	env := newMMEnv(t)
	blob := strings.Repeat("A", 512) + "=="

	// 默认：净化。
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "gpt-image-1", Kind: KindImageGenerate, Prompt: "a red dot",
	})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	if strings.Contains(string(res.Body), blob) {
		t.Fatal("b64_json leaked in default (sanitized) invoke response")
	}
	if !strings.Contains(string(res.Body), "[redacted:") {
		t.Fatalf("b64_json not redacted: %s", clipProbeText(string(res.Body), 200))
	}

	// includeMediaBase64：保留原文。
	res2, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "gpt-image-1", Kind: KindImageGenerate, Prompt: "a red dot",
		IncludeMediaBase64: true,
	})
	if apiErr != nil {
		t.Fatalf("invoke2: %v", apiErr)
	}
	if !strings.Contains(string(res2.Body), blob) {
		t.Fatal("includeMediaBase64 response lost the image")
	}

	// 两种模式下 trace 记录都已净化。
	for _, r := range []*InvokeResult{res, res2} {
		rec, ok := env.Svc.Traces().Get(r.TraceID)
		if !ok {
			t.Fatalf("trace missing for %s", r.TraceID)
		}
		if strings.Contains(string(rec.RespPayload), blob) {
			t.Fatal("b64_json leaked into trace payload")
		}
	}
}

// TestInvokeImageEditMultipart 验证 image-edit 的 multipart/form-data
// 全链路：代理解析 multipart、model 字段重写为上游模型、Content-Type
// 透传；trace 中文件部件被占位符替换。
func TestInvokeImageEditMultipart(t *testing.T) {
	env := newMMEnv(t)
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "gpt-image-1", Kind: KindImageEdit,
		Prompt: "make it bigger", Image: "data:image/png;base64," + tinyPNG16,
	})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	// 上游回显：multipart + 重写后的模型名。
	var parsed struct {
		Echo struct {
			Model       string `json:"model"`
			ContentType string `json:"contentType"`
			IsMultipart bool   `json:"isMultipart"`
			BodyBytes   int    `json:"bodyBytes"`
		} `json:"echo"`
	}
	// 响应体本身经过净化（b64_json 占位），echo 在顶层保留。
	if err := json.Unmarshal(res.Body, &parsed); err != nil {
		t.Fatalf("response parse: %v body=%s", err, clipProbeText(string(res.Body), 300))
	}
	if !parsed.Echo.IsMultipart || !strings.HasPrefix(parsed.Echo.ContentType, "multipart/form-data") {
		t.Fatalf("upstream did not receive multipart: %+v", parsed.Echo)
	}
	if parsed.Echo.Model != "gpt-image-1" {
		t.Fatalf("model field not rewritten: %q (want gpt-image-1)", parsed.Echo.Model)
	}
	if parsed.Echo.BodyBytes == 0 {
		t.Fatal("empty multipart body reached upstream")
	}
	// Trace：multipart 文件部件被占位替换，PNG base64 不落 trace。
	rec, ok := env.Svc.Traces().Get(res.TraceID)
	if !ok {
		t.Fatal("trace missing")
	}
	reqRaw := string(rec.ReqPayload)
	if strings.Contains(reqRaw, tinyPNG16) {
		t.Fatal("image-edit PNG leaked into trace payload")
	}
	if !strings.Contains(reqRaw, "file part redacted") && !strings.Contains(reqRaw, "[redacted:") {
		t.Fatalf("multipart file part not redacted: %s", clipProbeText(reqRaw, 400))
	}
}

// TestInvokeEmbedding 验证 embedding 调用链。
func TestInvokeEmbedding(t *testing.T) {
	env := newMMEnv(t)
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "text-embedding-3", Kind: KindEmbedding, Input: "hello",
	})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	var parsed struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body, &parsed); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(parsed.Data) == 0 || len(parsed.Data[0].Embedding) != 2 {
		t.Fatalf("embedding response wrong: %s", clipProbeText(string(res.Body), 200))
	}
}

// TestInvokeComboFallbackTraceChain 验证 Combo fallback 串联：首目标
// 500（所有 key 失败）→ 次目标成功；同一 callID 关联多条 trace 记录。
func TestInvokeComboFallbackTraceChain(t *testing.T) {
	env := newTestEnv(t, testEnvOpts{
		WithRealProxy:   true,
		UpstreamHandler: mmUpstream(),
		Providers:       []config.Provider{mmProvider()},
		Combos: []config.Combo{{
			ID: "c1", Name: "mm-fallback", Strategy: "fallback",
			Models: []string{"mm/bad-model", "mm/gpt-4o"},
		}},
	})
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		Model: "mm-fallback", Prompt: "hi", IncludeTrace: true,
	})
	if apiErr != nil {
		t.Fatalf("combo invoke: %v", apiErr)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("combo status = %d (fallback should land on gpt-4o)", res.Status)
	}
	if len(res.Traces) < 2 {
		t.Fatalf("expected >=2 trace records across the fallback chain, got %d", len(res.Traces))
	}
	var sawError, sawSuccess bool
	for _, tr := range res.Traces {
		switch tr.Status {
		case "error":
			sawError = true
		case "success":
			sawSuccess = true
		}
	}
	if !sawError || !sawSuccess {
		t.Fatalf("fallback chain traces wrong: error=%v success=%v (%+v)", sawError, sawSuccess, res.Traces)
	}
}

// TestInvokeHugeBase64TraceBounded 验证 5 MiB 视频 base64 调用后，
// TraceCache 载荷体积受控（净化占位 + 截断信封双重预算）。
func TestInvokeHugeBase64TraceBounded(t *testing.T) {
	env := newMMEnv(t)
	// 3.75 MiB（3932160）随机字节 → base64 膨胀 4/3 = 精确 5 MiB。
	raw := make([]byte, 3932160)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	videoB64 := base64.StdEncoding.EncodeToString(raw)
	if len(videoB64) != 5<<20 {
		t.Fatalf("test payload too small: %d", len(videoB64))
	}
	messages := []map[string]any{{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": "describe"},
			map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + videoB64}},
		},
	}}
	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "gpt-4o-vision", Kind: KindMultimodal, Messages: messages,
	})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	rec, ok := env.Svc.Traces().Get(res.TraceID)
	if !ok {
		t.Fatal("trace missing")
	}
	payloadLen := len(rec.ReqPayload) + len(rec.RespPayload)
	// 5 MiB base64 被占位符替换后，载荷必须远小于原始体积。
	const bound = 512 << 10 // 512 KiB：净化占位 + captureBody 256 KiB 信封 + 转义余量
	if payloadLen > bound {
		t.Fatalf("trace payload after 5 MiB base64 = %d bytes, want <= %d", payloadLen, bound)
	}
	if strings.Contains(string(rec.ReqPayload), videoB64[:1024]) {
		t.Fatal("huge base64 leaked into trace payload")
	}
}

// TestTraceGetDiskFallback 验证内存 miss 时磁盘兜底：开启落盘
// （trace.enabled=true）→ 请求落盘 → 清空内存缓存 → trace_get 从磁盘
// 命中（FlushTraces + req/<id>.jsonl）。
func TestTraceGetDiskFallback(t *testing.T) {
	env := newMMEnv(t)
	dir := t.TempDir()
	env.Real.SetRequestLogDir(dir)
	// 打开落盘开关（proxy logRequests provider）。
	env.Real.SetLogRequestsProvider(func() bool { return true })

	res, apiErr := env.Svc.Invoke(&InvokeRequest{
		ProviderID: "mm", ModelID: "gpt-4o", Prompt: "disk fallback test",
	})
	if apiErr != nil {
		t.Fatalf("invoke: %v", apiErr)
	}
	env.Real.FlushTraces()
	traceID := res.TraceID
	if traceID == "" {
		t.Fatal("no traceId")
	}
	// 模拟重启：内存缓存清空（新缓存实例挂到同一 proxy sink 无需重建——
	// 直接构造一个只带磁盘兜底的查询路径）。
	fresh := NewTraceCache(0, env.Real)
	env.Svc.traces = fresh
	got, apiErr := env.Svc.TraceGet(traceID, "structured")
	if apiErr != nil {
		t.Fatalf("trace_get disk fallback: %v", apiErr)
	}
	if got.Source != "disk" {
		t.Fatalf("source = %q, want disk", got.Source)
	}
	// raw-jsonl 格式：磁盘原文行。
	gotRaw, apiErr := env.Svc.TraceGet(traceID, "raw-jsonl")
	if apiErr != nil {
		t.Fatalf("trace_get raw-jsonl: %v", apiErr)
	}
	if gotRaw.Source != "disk" || !strings.Contains(gotRaw.Raw, traceID) {
		t.Fatalf("raw-jsonl fallback wrong: source=%q len=%d", gotRaw.Source, len(gotRaw.Raw))
	}
	// otlp-lite 格式可渲染。
	gotOTL, apiErr := env.Svc.TraceGet(traceID, "otlp-lite")
	if apiErr != nil {
		t.Fatalf("trace_get otlp-lite: %v", apiErr)
	}
	if gotOTL.Data == nil {
		t.Fatal("otlp-lite data nil")
	}
}

// TestRedactBodyForTraceUnit 是媒体净化器的单元级验证（不依赖 proxy）：
// 二进制 content-type、JSON source.data/inline_data、SSE 内嵌 base64、
// multipart 文件部件、重复文本不误伤。
func TestRedactBodyForTraceUnit(t *testing.T) {
	// 二进制响应。
	bin := proxy.RedactBodyForTrace([]byte(strings.Repeat("x", 1000)), "image/png")
	if !strings.Contains(string(bin), "[binary image/png:") {
		t.Fatalf("binary response not redacted: %s", bin)
	}
	// Anthropic source.data。
	anthropic := []byte(`{"content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + strings.Repeat("Q", 5000) + `"}}]}`)
	out := string(proxy.RedactBodyForTrace(anthropic, "application/json"))
	if strings.Contains(out, strings.Repeat("Q", 100)) {
		t.Fatal("source.data leaked")
	}
	// Google inline_data.data。
	google := []byte(`{"inline_data":{"mime_type":"image/jpeg","data":"` + strings.Repeat("W", 5000) + `"}}`)
	out = string(proxy.RedactBodyForTrace(google, "application/json"))
	if strings.Contains(out, strings.Repeat("W", 100)) {
		t.Fatal("inline_data leaked")
	}
	// 重复文本不误伤（"a"*10000 是合法 base64 字符但字符类单一）。
	text := []byte(`{"messages":[{"role":"user","content":"` + strings.Repeat("a", 10000) + `"}]}`)
	out = string(proxy.RedactBodyForTrace(text, "application/json"))
	if !strings.Contains(out, strings.Repeat("a", 1000)) {
		t.Fatal("repetitive text was wrongly redacted")
	}
	// multipart 文件部件。
	mp := "--B\r\nContent-Disposition: form-data; name=\"image\"; filename=\"a.png\"\r\nContent-Type: image/png\r\n\r\n" +
		strings.Repeat("Z", 3000) + "\r\n--B--\r\n"
	out = string(proxy.RedactBodyForTrace([]byte(mp), "multipart/form-data; boundary=B"))
	if strings.Contains(out, strings.Repeat("Z", 100)) {
		t.Fatal("multipart file part leaked")
	}
	if !strings.Contains(out, "file part redacted") {
		t.Fatalf("multipart placeholder missing: %s", out)
	}
}
