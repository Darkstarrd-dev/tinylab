package monitor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	"github.com/tinylab/tinylab/internal/config"
	"github.com/tinylab/tinylab/internal/console"
	"github.com/tinylab/tinylab/internal/proxy"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/internal/rotation"
	"github.com/tinylab/tinylab/internal/usage"
)

func TestMonitor_InflightSortedBeforeLimitSlicing(t *testing.T) {
	cfg := config.DefaultConfig()
	reg := registry.New(cfg)
	rb := usage.New(20)
	pgRB := usage.New(20)
	qt := usage.NewQuotaTracker()
	logger := console.New(50)
	ph := proxy.New(reg, nil, nil, rb, qt, logger, 0)
	ph.SetPgUsage(pgRB)

	now := time.Now()
	// Add 5 completed proxy entries (older than in-flight).
	for i := 0; i < 5; i++ {
		rb.Add(usage.Entry{
			ID:        "done-" + string(rune('a'+i)),
			Timestamp: now.Add(-time.Duration(10-i) * time.Second),
			Provider:  "Prov",
			Model:     "m1",
			Status:    "success",
		})
	}
	// Register a newer in-flight proxy entry and a newer in-flight playground entry.
	ph.EntryTracker.Register(usage.Entry{
		ID:        "inf-proxy",
		Timestamp: now.Add(2 * time.Second),
		Provider:  "Prov",
		Model:     "m1",
		Status:    "processing",
	})
	ph.EntryTracker.Register(usage.Entry{
		ID:        "inf-pg",
		Timestamp: now.Add(3 * time.Second),
		Provider:  "Prov",
		Model:     "m1",
		Status:    "processing",
		Source:    "playground",
	})
	for i := 0; i < 4; i++ {
		pgRB.Add(usage.Entry{
			ID:        "pg-done-" + string(rune('a'+i)),
			Timestamp: now.Add(-time.Duration(8-i) * time.Second),
			Provider:  "Prov",
			Model:     "m1",
			Status:    "success",
			Source:    "playground",
		})
	}

	deps := &apibase.Deps{
		Reg:          reg,
		Usage:        rb,
		PgUsage:      pgRB,
		QuotaTracker: qt,
		Logger:       logger,
		ProxyHandler: ph,
	}
	h := NewHandler(deps)
	r := chi.NewRouter()
	h.Register(r)

	// /monitor?limit=2 must return inf-proxy first and MUST NOT include inf-pg.
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/monitor?limit=2", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /?limit=2 = %d: %s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Entries []usage.Entry `json:"entries"`
		Total   int           `json:"total"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode monitor response: %v", err)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2", len(resp.Entries))
	}
	if resp.Entries[0].ID != "inf-proxy" || resp.Entries[0].Status != "processing" {
		t.Fatalf("expected newest in-flight proxy entry first, got %+v", resp.Entries[0])
	}
	for _, e := range resp.Entries {
		if e.ID == "inf-pg" {
			t.Fatal("playground in-flight entry leaked into /api/monitor")
		}
	}

	// /monitor/playground?limit=2 must return inf-pg first.
	rrPG := httptest.NewRecorder()
	r.ServeHTTP(rrPG, httptest.NewRequest(http.MethodGet, "/monitor/playground?limit=2", nil))
	if rrPG.Code != http.StatusOK {
		t.Fatalf("GET /playground?limit=2 = %d", rrPG.Code)
	}
	var pgResp struct {
		Entries []usage.Entry `json:"entries"`
	}
	if err := json.Unmarshal(rrPG.Body.Bytes(), &pgResp); err != nil {
		t.Fatalf("decode playground monitor response: %v", err)
	}
	if len(pgResp.Entries) != 2 || pgResp.Entries[0].ID != "inf-pg" {
		t.Fatalf("expected inf-pg first in /monitor/playground, got %+v", pgResp.Entries)
	}

	// Register an in-flight assistant entry: must be excluded from /monitor and included in /monitor/playground.
	ph.EntryTracker.Register(usage.Entry{
		ID:        "inf-assist",
		Timestamp: now.Add(4 * time.Second),
		Provider:  "Prov",
		Model:     "m1",
		Status:    "processing",
		Source:    "assistant",
	})
	rrMain := httptest.NewRecorder()
	r.ServeHTTP(rrMain, httptest.NewRequest(http.MethodGet, "/monitor?limit=10", nil))
	var mainResp struct {
		Entries []usage.Entry `json:"entries"`
	}
	if err := json.Unmarshal(rrMain.Body.Bytes(), &mainResp); err != nil {
		t.Fatalf("decode main monitor response: %v", err)
	}
	for _, e := range mainResp.Entries {
		if e.ID == "inf-assist" {
			t.Fatal("assistant in-flight entry leaked into /monitor")
		}
	}

	rrPG2 := httptest.NewRecorder()
	r.ServeHTTP(rrPG2, httptest.NewRequest(http.MethodGet, "/monitor/playground?limit=10", nil))
	var pgResp2 struct {
		Entries []usage.Entry `json:"entries"`
	}
	if err := json.Unmarshal(rrPG2.Body.Bytes(), &pgResp2); err != nil {
		t.Fatalf("decode playground monitor response 2: %v", err)
	}
	if len(pgResp2.Entries) == 0 || pgResp2.Entries[0].ID != "inf-assist" {
		t.Fatalf("expected inf-assist first in /monitor/playground, got %+v", pgResp2.Entries)
	}
}

func TestCurrentKey_RespectsStickyLimit(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Rotation.Strategy = "round-robin"
	cfg.Rotation.StickyLimit = 3
	cfg.Providers = []config.Provider{
		{
			ID:               "p-rr",
			Name:             "RR",
			Prefix:           "rr",
			IsActive:         true,
			RotationStrategy: "round-robin",
			StickyLimit:      2, // 覆盖全局 3
			Keys: []config.Key{
				{ID: "k1", Name: "K1", IsActive: true, Priority: 1},
				{ID: "k2", Name: "K2", IsActive: true, Priority: 2},
			},
		},
	}
	reg := registry.New(cfg)
	sel := rotation.New(reg, &cfg.Rotation)
	h := NewHandler(&apibase.Deps{Reg: reg, Selector: sel})

	now := time.Now()
	st1 := reg.GetKeyState("p-rr", "k1")
	st2 := reg.GetKeyState("p-rr", "k2")
	st1.Lock()
	st1.LastUsedAt = now.Add(-1 * time.Second)
	st1.ConsecCount = 1 // < provider StickyLimit(2)，应保持 k1
	st1.Unlock()
	st2.Lock()
	st2.LastUsedAt = now.Add(-10 * time.Second)
	st2.ConsecCount = 0
	st2.Unlock()

	if got := h.currentKey("RR", "m1"); got.ID != "k1" {
		t.Fatalf("expected sticky key k1 while consec<2, got %+v", got)
	}

	st1.Lock()
	st1.ConsecCount = 2 // 达到 provider StickyLimit(2)，应切到 LRU oldest k2
	st1.Unlock()
	if got := h.currentKey("RR", "m1"); got.ID != "k2" {
		t.Fatalf("expected LRU key k2 once consec>=2, got %+v", got)
	}
}

func TestCurrentKey_RespectsNIMReqCount(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Rotation.Strategy = "failover"
	cfg.Providers = []config.Provider{
		{
			ID:       "nv",
			Name:     "NVIDIA",
			Prefix:   "nv",
			BaseURL:  "https://integrate.api.nvidia.com/v1",
			APIType:  "nim",
			IsActive: true,
			NIMConfig: &config.NIMSettings{
				RequestCountPerKey: 3,
				MinIntervalMs:      100,
			},
			Keys: []config.Key{
				{ID: "k1", Name: "K1", IsActive: true, Priority: 1},
				{ID: "k2", Name: "K2", IsActive: true, Priority: 1},
			},
		},
	}
	reg := registry.New(cfg)
	sel := rotation.New(reg, &cfg.Rotation)
	h := NewHandler(&apibase.Deps{Reg: reg, Selector: sel})

	st1 := reg.GetKeyState("nv", "k1")
	st2 := reg.GetKeyState("nv", "k2")

	// k1 达到 NIM reqCount 上限，k2 未达上限 → 必须选 k2
	st1.Lock()
	st1.NIMRequestCount = 3
	st1.Unlock()
	if got := h.currentKey("NVIDIA", "m1"); got.ID != "k2" {
		t.Fatalf("expected k2 when k1 hit NIM reqCount, got %+v", got)
	}

	// k1 与 k2 全部达到上限 → 回退全集（按 failover 顺序选 k1）
	st2.Lock()
	st2.NIMRequestCount = 3
	st2.Unlock()
	if got := h.currentKey("NVIDIA", "m1"); got.ID != "k1" {
		t.Fatalf("expected fallback to k1 when all keys hit NIM reqCount, got %+v", got)
	}
}
