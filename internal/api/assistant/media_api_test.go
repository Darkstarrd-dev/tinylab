package assistant

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/assistant"
)

func buildMultimodalTestServer(t *testing.T) (*httptest.Server, *assistant.MediaStore) {
	t.Helper()
	dir := t.TempDir()
	ms := assistant.NewMediaStore(filepath.Join(dir, assistant.MediaDirName), nil)
	store := assistant.NewFileSessionStore(filepath.Join(dir, "assistant-sessions.json"), 64, nil)
	store.SetMediaStore(ms)

	eng := assistant.NewEngine(assistant.EngineOptions{
		LLM:       &apiScriptedLLM{steps: []*assistant.LLMChatResponse{{Content: "saw image"}}},
		Sessions:  store,
		Media:     ms,
		Approvals: assistant.NewApprovalBroker(5 * time.Second),
	})
	h := NewHandler(nil, eng)

	r := chi.NewRouter()
	r.Route("/api", func(r chi.Router) {
		// 复刻 router.go 全局 1 MiB 限流 + POST /api/assistant/runs 精确豁免
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/assistant/runs" {
					next.ServeHTTP(w, r)
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
				next.ServeHTTP(w, r)
			})
		})
		r.Route("/assistant", h.Register)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, ms
}

func makeLargePNGBytes(size int) []byte {
	b := make([]byte, size)
	copy(b, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	for i := 8; i < len(b); i++ {
		b[i] = byte(i % 251)
	}
	return b
}

func TestRuns_AcceptsOver1MiBAndRejectsOver24MiB(t *testing.T) {
	srv, _ := buildMultimodalTestServer(t)
	jarA, _ := cookiejar.New(nil)
	clientA := &http.Client{Jar: jarA}
	jarB, _ := cookiejar.New(nil)
	clientB := &http.Client{Jar: jarB}

	// 1. > 1 MiB 图片（1.2 MiB PNG，base64 后约 1.6 MiB）必须正常通过限流豁免
	pngBytes := makeLargePNGBytes(1200 * 1024)
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	payload, _ := json.Marshal(map[string]any{
		"model":   "vision/m1",
		"message": "",
		"images":  []map[string]string{{"dataUrl": dataURL, "name": "big.png"}},
	})
	if len(payload) <= 1<<20 {
		t.Fatalf("test payload must exceed 1 MiB, got %d", len(payload))
	}
	resp, err := clientA.Post(srv.URL+"/api/assistant/runs", "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /runs >1MiB failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /runs >1MiB status = %d, want 200", resp.StatusCode)
	}

	var sessionID, mediaID string
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var ev assistant.Event
		if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &ev) != nil {
			continue
		}
		if ev.SessionID != "" {
			sessionID = ev.SessionID
		}
		if ev.Type == assistant.EventUserMessage {
			rawAtts, _ := ev.Data["attachments"].([]any)
			if len(rawAtts) == 1 {
				if m, ok := rawAtts[0].(map[string]any); ok {
					mediaID, _ = m["mediaId"].(string)
				}
			}
		}
	}
	if mediaID == "" || sessionID == "" {
		t.Fatalf("expected sessionID and mediaID from SSE user_message event, got sess=%q media=%q", sessionID, mediaID)
	}

	// 2. 同一 owner 读取媒体返回 200 + 完整安全响应头
	mResp, err := clientA.Get(srv.URL + "/api/assistant/media/" + mediaID)
	if err != nil {
		t.Fatalf("GET media owner A failed: %v", err)
	}
	defer mResp.Body.Close()
	if mResp.StatusCode != http.StatusOK {
		t.Fatalf("GET media owner A status = %d, want 200", mResp.StatusCode)
	}
	if got := mResp.Header.Get("Content-Type"); got != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", got)
	}
	if got := mResp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := mResp.Header.Get("Content-Security-Policy"); got != "default-src 'none'; sandbox" {
		t.Errorf("Content-Security-Policy = %q, want sandbox policy", got)
	}
	var gotBuf bytes.Buffer
	_, _ = gotBuf.ReadFrom(mResp.Body)
	if !bytes.Equal(gotBuf.Bytes(), pngBytes) {
		t.Errorf("served media bytes mismatch (got %d, want %d)", gotBuf.Len(), len(pngBytes))
	}

	// 3. 跨 owner IDOR 访问媒体与会话必须返回 404
	bMediaResp, err := clientB.Get(srv.URL + "/api/assistant/media/" + mediaID)
	if err != nil {
		t.Fatalf("GET media owner B failed: %v", err)
	}
	bMediaResp.Body.Close()
	if bMediaResp.StatusCode != http.StatusNotFound {
		t.Errorf("cross-owner GET media status = %d, want 404", bMediaResp.StatusCode)
	}

	bSessResp, err := clientB.Get(srv.URL + "/api/assistant/sessions/" + sessionID)
	if err != nil {
		t.Fatalf("GET session owner B failed: %v", err)
	}
	bSessResp.Body.Close()
	if bSessResp.StatusCode != http.StatusNotFound {
		t.Errorf("cross-owner GET session status = %d, want 404", bSessResp.StatusCode)
	}

	// 3b. [P0-1] 跨 owner 列出 sessions 看不到 Owner A 的会话
	bListResp, err := clientB.Get(srv.URL + "/api/assistant/sessions")
	if err != nil {
		t.Fatalf("GET sessions list owner B failed: %v", err)
	}
	var bList struct {
		Sessions []assistant.SessionSummary `json:"sessions"`
	}
	_ = json.NewDecoder(bListResp.Body).Decode(&bList)
	bListResp.Body.Close()
	for _, s := range bList.Sessions {
		if s.ID == sessionID {
			t.Errorf("owner B session list leaked owner A session %q", sessionID)
		}
	}

	// 3c. [P0-1] 跨 owner POST /sessions 传 Owner A 的 session id 必返 404 且不泄露详情/mediaId
	hijackBody, _ := json.Marshal(map[string]string{"id": sessionID})
	bCreateResp, err := clientB.Post(srv.URL+"/api/assistant/sessions", "application/json", bytes.NewReader(hijackBody))
	if err != nil {
		t.Fatalf("POST /sessions cross-owner failed: %v", err)
	}
	var hijackRaw bytes.Buffer
	_, _ = hijackRaw.ReadFrom(bCreateResp.Body)
	bCreateResp.Body.Close()
	if bCreateResp.StatusCode != http.StatusNotFound {
		t.Errorf("cross-owner POST /sessions with owner A id status = %d, want 404 (body=%s)", bCreateResp.StatusCode, hijackRaw.String())
	}
	if strings.Contains(hijackRaw.String(), mediaID) {
		t.Errorf("cross-owner POST /sessions leaked mediaId %q", mediaID)
	}

	// 4. 非法 UUID 必须拒绝（400）
	for _, badID := range []string{"not-a-uuid", "11111111-1111-1111-1111-111111111111", "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"} {
		badResp, err := clientA.Get(srv.URL + "/api/assistant/media/" + badID)
		if err != nil {
			t.Fatalf("GET bad media id %q: %v", badID, err)
		}
		badResp.Body.Close()
		if badResp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET bad media id %q status = %d, want 400", badID, badResp.StatusCode)
		}
	}

	// 5. SessionDetail API 返回必须包含 attachments
	sResp, err := clientA.Get(srv.URL + "/api/assistant/sessions/" + sessionID)
	if err != nil {
		t.Fatalf("GET session owner A failed: %v", err)
	}
	defer sResp.Body.Close()
	var detail assistant.SessionDetail
	if err := json.NewDecoder(sResp.Body).Decode(&detail); err != nil {
		t.Fatalf("decode session detail: %v", err)
	}
	if len(detail.Messages) == 0 || len(detail.Messages[0].Attachments) != 1 || detail.Messages[0].Attachments[0].MediaID != mediaID {
		t.Fatalf("expected SessionDetail messages[0].attachments to contain %q, got %+v", mediaID, detail.Messages)
	}

	// 6. 超过 24 MiB 请求体返回 413
	huge := bytes.Repeat([]byte("a"), 25<<20)
	hResp, err := clientA.Post(srv.URL+"/api/assistant/runs", "application/json", bytes.NewReader(huge))
	if err != nil {
		t.Fatalf("POST >24MiB failed: %v", err)
	}
	hResp.Body.Close()
	if hResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("POST >24MiB status = %d, want 413", hResp.StatusCode)
	}
}
