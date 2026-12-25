package combos

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/registry"
)

// newSpeedTestHandler builds a combos Handler backed by a fresh registry and a
// writable config path, mirroring the production wiring.
func newSpeedTestHandler(t *testing.T, combo config.Combo) (string, *chi.Mux) {
	t.Helper()
	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	if combo.ID != "" {
		reg.AddCombo(combo)
	}
	deps := &apibase.Deps{Reg: reg, ConfigPath: filepath.Join(t.TempDir(), "config.yaml"), Logger: console.New(100)}
	h := NewHandler(deps)
	r := chi.NewRouter()
	h.Register(r)
	return combo.ID, r
}

// TestSpeedTest_ModelCountCap verifies the F-15 max-model budget: a combo with
// more models than speedTestMaxModels is refused with a deterministic 400
// before any probe is launched or any config mutation happens.
func TestSpeedTest_ModelCountCap(t *testing.T) {
	models := make([]string, speedTestMaxModels+1)
	for i := range models {
		models[i] = fmt.Sprintf("p/m%d", i)
	}
	id, r := newSpeedTestHandler(t, config.Combo{ID: "c1", Name: "big", Models: models})

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/combos/"+id+"/speed-test", nil))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "too many models") {
		t.Fatalf("body = %q, want a too-many-models message", rr.Body.String())
	}
}

// TestSpeedTest_ModelCountBoundary verifies a combo at exactly the cap is not
// refused: it streams an SSE result set (every model fails fast here because
// the registry has no providers/keys) instead of a 400.
func TestSpeedTest_ModelCountBoundary(t *testing.T) {
	models := make([]string, speedTestMaxModels)
	for i := range models {
		models[i] = fmt.Sprintf("p/m%d", i)
	}
	id, r := newSpeedTestHandler(t, config.Combo{ID: "c2", Name: "full", Models: models})

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/combos/"+id+"/speed-test", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (SSE stream)", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "event: meta") {
		t.Fatalf("SSE body missing meta event")
	}
	if !strings.Contains(body, "event: done") {
		t.Fatalf("SSE body missing done event")
	}
}

// TestRunComboSpeedTest_RedactsSecretAndLimitsErrorBody 验证 P1-2：
// 1. 非 2xx 上游回显明文 API Key 时，返回结果与全局缓存均被替换为 ***；
// 2. 超大响应体被 io.LimitReader(4096) 安全截断，不发生无界读取。
func TestRunComboSpeedTest_RedactsSecretAndLimitsErrorBody(t *testing.T) {
	const secret = "sk-combo-speed-ULTRA-SECRET-7788"
	hugeTail := strings.Repeat("X", 20000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, "Incorrect API key provided: %s %s", secret, hugeTail)
	}))
	defer srv.Close()

	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	reg.AddProvider(config.Provider{
		ID:                  "p-redact",
		Name:                "Redact",
		Prefix:              "pr",
		BaseURL:             srv.URL,
		IsActive:            true,
		AllowPrivateNetwork: true,
		Keys:                []config.Key{{ID: "k1", Key: secret, IsActive: true}},
		Models:              []config.ModelDef{{ID: "m1"}},
	})
	reg.AddCombo(config.Combo{ID: "cb-redact", Name: "cb-redact", Models: []string{"pr/m1"}})

	summary, status, err := RunComboSpeedTest(context.Background(), SpeedTestDeps{
		Reg:    reg,
		Logger: console.New(20),
	}, "cb-redact", nil, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("RunComboSpeedTest failed: status=%d err=%v", status, err)
	}
	if len(summary.Results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(summary.Results))
	}
	gotErr := summary.Results[0].Error
	if strings.Contains(gotErr, secret) {
		t.Fatalf("summary error leaked secret: %q", gotErr)
	}
	if !strings.Contains(gotErr, "***") {
		t.Fatalf("expected *** replacement in error: %q", gotErr)
	}
	if len(gotErr) > 500 {
		t.Fatalf("expected truncated error <= 500 bytes, got %d", len(gotErr))
	}
	cached := GetComboSpeedResults("cb-redact")
	if len(cached) != 1 || strings.Contains(cached[0].Error, secret) {
		t.Fatalf("cache leaked secret or empty: %+v", cached)
	}
}

// TestRunComboSpeedTest_CancelDoesNotOverwriteCombo 验证 P1-3：
// 调用方 ctx 取消时，绝不写缓存、绝不把原本正常的模型禁用并写回 config。
func TestRunComboSpeedTest_CancelDoesNotOverwriteCombo(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	reg.AddProvider(config.Provider{
		ID:                  "p-cancel",
		Name:                "Cancel",
		Prefix:              "pc",
		BaseURL:             srv.URL,
		IsActive:            true,
		AllowPrivateNetwork: true,
		Keys:                []config.Key{{ID: "k1", Key: "sk-cancel-secret", IsActive: true}},
		Models:              []config.ModelDef{{ID: "m1"}, {ID: "m2"}},
	})
	reg.AddCombo(config.Combo{ID: "cb-cancel", Name: "cb-cancel", Strategy: "fallback", Models: []string{"pc/m1", "pc/m2"}})

	saveCalled := false
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()

	_, status, err := RunComboSpeedTest(ctx, SpeedTestDeps{
		Reg:    reg,
		Logger: console.New(20),
		SaveConfigAndReload: func(*config.Config) error {
			saveCalled = true
			return nil
		},
	}, "cb-cancel", nil, nil)
	if err == nil || status != http.StatusRequestTimeout {
		t.Fatalf("expected 408 context canceled, got status=%d err=%v", status, err)
	}
	if saveCalled {
		t.Fatal("SaveConfigAndReload must NOT be called when ctx is canceled")
	}
	cb, _ := reg.GetComboByID("cb-cancel")
	if len(cb.Models) != 2 || len(cb.DisabledModels) != 0 {
		t.Fatalf("canceled test must not disable models: models=%v disabled=%v", cb.Models, cb.DisabledModels)
	}
	if cached := GetComboSpeedResults("cb-cancel"); len(cached) != 0 {
		t.Fatalf("canceled test must not write cache, got %+v", cached)
	}
}

// TestRunComboSpeedTest_TOCTOU_DeletedAndModified 验证 P1-3：
// 测速期间 Combo 被删除则中止写回与缓存；被改名/切策略/加模型则保留最新变更。
func TestRunComboSpeedTest_TOCTOU_DeletedAndModified(t *testing.T) {
	// 1. 删除场景
	delStarted := make(chan struct{}, 1)
	delRelease := make(chan struct{})
	delSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case delStarted <- struct{}{}:
		default:
		}
		<-delRelease
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer delSrv.Close()

	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	reg.AddProvider(config.Provider{
		ID:                  "p-toctou",
		Name:                "TOCTOU",
		Prefix:              "pt",
		BaseURL:             delSrv.URL,
		IsActive:            true,
		AllowPrivateNetwork: true,
		Keys:                []config.Key{{ID: "k1", Key: "sk-t", IsActive: true}},
		Models:              []config.ModelDef{{ID: "m1"}, {ID: "m2"}},
	})
	reg.AddCombo(config.Combo{ID: "cb-del-race", Name: "orig", Strategy: "fallback", Models: []string{"pt/m1"}})

	go func() {
		<-delStarted
		reg.DeleteCombo("cb-del-race")
		close(delRelease)
	}()

	_, status, err := RunComboSpeedTest(context.Background(), SpeedTestDeps{Reg: reg, Logger: console.New(20)}, "cb-del-race", nil, nil)
	if err == nil || status != http.StatusNotFound {
		t.Fatalf("expected 404 when combo deleted mid-test, got status=%d err=%v", status, err)
	}
	if cached := GetComboSpeedResults("cb-del-race"); len(cached) != 0 {
		t.Fatalf("deleted combo must not pollute cache, got %+v", cached)
	}

	// 2. 并发改名/切策略/新增模型场景
	modStarted := make(chan struct{}, 1)
	modRelease := make(chan struct{})
	modSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case modStarted <- struct{}{}:
		default:
		}
		<-modRelease
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer modSrv.Close()

	cfg2 := config.DefaultConfig()
	reg2 := registry.New(cfg2)
	reg2.AddProvider(config.Provider{
		ID:                  "p-toctou",
		Name:                "TOCTOU",
		Prefix:              "pt",
		BaseURL:             modSrv.URL,
		IsActive:            true,
		AllowPrivateNetwork: true,
		Keys:                []config.Key{{ID: "k1", Key: "sk-t", IsActive: true}},
		Models:              []config.ModelDef{{ID: "m1"}, {ID: "m2"}},
	})
	reg2.AddCombo(config.Combo{ID: "cb-mod-race", Name: "orig", Strategy: "fallback", Models: []string{"pt/m1"}})

	go func() {
		<-modStarted
		reg2.UpdateCombo("cb-mod-race", config.Combo{
			Name:     "renamed",
			Strategy: "round-robin",
			Disabled: true,
			Models:   []string{"pt/m1", "pt/m2"},
		})
		close(modRelease)
	}()

	_, status, err = RunComboSpeedTest(context.Background(), SpeedTestDeps{Reg: reg2, Logger: console.New(20)}, "cb-mod-race", nil, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("expected 200 on modified combo race, got status=%d err=%v", status, err)
	}
	cb, _ := reg2.GetComboByID("cb-mod-race")
	if cb.Name != "renamed" || cb.Strategy != "round-robin" || !cb.Disabled {
		t.Fatalf("concurrent combo metadata update was rolled back: %+v", cb)
	}
	if len(cb.Models) != 2 {
		t.Fatalf("concurrently added model pt/m2 was lost: %v", cb.Models)
	}
}
