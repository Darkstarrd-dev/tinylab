package pet_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	petapi "github.com/tinylab/tinylab/internal/api/pet"
	"github.com/tinylab/tinylab/internal/config"
	domainpet "github.com/tinylab/tinylab/internal/pet"
	"github.com/tinylab/tinylab/internal/registry"
)

func setupPetTestRouter(t *testing.T, requireAuth bool) (chi.Router, *domainpet.Service) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := config.DefaultConfig()
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	reg := registry.New(cfg)
	deps := &apibase.Deps{
		Reg:        reg,
		ConfigPath: cfgPath,
	}
	svc := domainpet.NewService(filepath.Join(dir, "pets"), cfg.Pet, nil, nil)
	t.Cleanup(svc.Close)

	authMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requireAuth && r.Header.Get("X-Test-Auth") != "ok" {
				apibase.WriteAPIError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			next.ServeHTTP(w, r)
		})
	}

	r := chi.NewRouter()
	h := petapi.NewHandler(deps, svc)
	r.Route("/api/pet", func(r chi.Router) {
		h.Register(r, authMW)
	})
	return r, svc
}

func makePNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(1, 1, color.RGBA{R: 255, G: 0, B: 128, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPetAPIImageImportServeSVGCSPAndDelete(t *testing.T) {
	r, _ := setupPetTestRouter(t, false)

	// 1. Upload SVG image and verify sandbox CSP on asset route
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "mascot.svg")
	_, _ = fw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32"></svg>`))
	_ = mw.WriteField("label", "SVG Mascot")
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/pet/import/image", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import svg status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Pet config.CustomPet `json:"pet"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}

	assetReq := httptest.NewRequest(http.MethodGet, "/api/pet/assets/"+resp.Pet.ID+"/"+resp.Pet.FileName, nil)
	assetRec := httptest.NewRecorder()
	r.ServeHTTP(assetRec, assetReq)
	if assetRec.Code != http.StatusOK {
		t.Fatalf("serve asset status=%d", assetRec.Code)
	}
	if ct := assetRec.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Fatalf("expected image/svg+xml, got %q", ct)
	}
	if csp := assetRec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("expected sandbox CSP for SVG, got %q", csp)
	}
	if nosniff := assetRec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("expected nosniff header, got %q", nosniff)
	}

	// 2. Bad UUID rejected
	badReq := httptest.NewRequest(http.MethodGet, "/api/pet/assets/not-a-uuid/foo.svg", nil)
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid UUID, got %d", badRec.Code)
	}

	// 3. Delete custom pet resets active petId to builtin
	delReq := httptest.NewRequest(http.MethodDelete, "/api/pet/custom/"+resp.Pet.ID, nil)
	delRec := httptest.NewRecorder()
	r.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		State domainpet.Snapshot `json:"state"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil {
		t.Fatal(err)
	}
	if delResp.State.Config.PetID != config.DefaultBuiltinID {
		t.Fatalf("expected fallback petId %q, got %q", config.DefaultBuiltinID, delResp.State.Config.PetID)
	}
}

func TestPetAPIWindowTokenAuthReadOnly(t *testing.T) {
	r, svc := setupPetTestRouter(t, true)

	// Unauthenticated GET /state -> 401
	req := httptest.NewRequest(http.MethodGet, "/api/pet/state", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token/auth, got %d", rec.Code)
	}

	// Valid window token -> 200 on read-only state
	req2 := httptest.NewRequest(http.MethodGet, "/api/pet/state?petToken="+svc.WindowToken(), nil)
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid petToken, got %d", rec2.Code)
	}

	// Window token MUST NOT bypass auth on mutating endpoints
	req3 := httptest.NewRequest(http.MethodPost, "/api/pet/wake?petToken="+svc.WindowToken(), strings.NewReader(`{}`))
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on mutating endpoint with only petToken, got %d", rec3.Code)
	}

	// Authenticated wake + ack work
	req4 := httptest.NewRequest(http.MethodPost, "/api/pet/wake", strings.NewReader(`{"durationMs":2000}`))
	req4.Header.Set("X-Test-Auth", "ok")
	rec4 := httptest.NewRecorder()
	r.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated wake, got %d", rec4.Code)
	}
	var snap domainpet.Snapshot
	if err := json.Unmarshal(rec4.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.BaseAnimation != domainpet.AnimWaving {
		t.Fatalf("expected waving after wake, got %q", snap.BaseAnimation)
	}

	// Authenticated PNG upload works
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "dot.png")
	_, _ = fw.Write(makePNGBytes(t))
	_ = mw.Close()
	req5 := httptest.NewRequest(http.MethodPost, "/api/pet/import/image", &body)
	req5.Header.Set("Content-Type", mw.FormDataContentType())
	req5.Header.Set("X-Test-Auth", "ok")
	rec5 := httptest.NewRecorder()
	r.ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated png upload, got %d: %s", rec5.Code, rec5.Body.String())
	}
}

func makeSizedPNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 80, G: 180, B: 240, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPetAPIMultiSheetBundleAndDynamicAction(t *testing.T) {
	r, _ := setupPetTestRouter(t, false)

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("pack/pet.json")
	_, _ = f1.Write([]byte(`{
		"displayName": "Multi API Pet",
		"frame": {"width": 32, "height": 32},
		"defaultAnimation": "idle",
		"sheets": {
			"main": {"path": "main.png"},
			"alt": {"path": "alt.png", "frame": {"width": 64, "height": 64}}
		},
		"animations": {
			"idle": {"sheet": "main", "row": 0, "frames": 2},
			"cheer": {"sheet": "alt", "row": 0, "frames": 2}
		}
	}`))
	f2, _ := zw.Create("pack/main.png")
	_, _ = f2.Write(makeSizedPNGBytes(t, 64, 32))
	f3, _ := zw.Create("pack/alt.png")
	_, _ = f3.Write(makeSizedPNGBytes(t, 128, 64))
	_ = zw.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "pack.codex-pet")
	_, _ = fw.Write(zipBuf.Bytes())
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/pet/import/bundle", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import multi-sheet bundle failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Pet config.CustomPet `json:"pet"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Pet.Sprite == nil || len(resp.Pet.Sprite.Sheets) != 2 {
		t.Fatalf("expected 2 sheets in response, got %+v", resp.Pet.Sprite)
	}

	// Serve both primary and secondary sheet via /api/pet/assets/{id}/{fileName}
	for key, sh := range resp.Pet.Sprite.Sheets {
		aReq := httptest.NewRequest(http.MethodGet, "/api/pet/assets/"+resp.Pet.ID+"/"+sh.FileName, nil)
		aRec := httptest.NewRecorder()
		r.ServeHTTP(aRec, aReq)
		if aRec.Code != http.StatusOK {
			t.Fatalf("serve sheet %q (%s) status=%d", key, sh.FileName, aRec.Code)
		}
		if ct := aRec.Header().Get("Content-Type"); ct != "image/png" {
			t.Fatalf("sheet %q expected image/png, got %q", key, ct)
		}
	}

	// Trigger dynamic action via POST /api/pet/action
	actReq := httptest.NewRequest(http.MethodPost, "/api/pet/action", strings.NewReader(`{"action":"cheer","durationMs":2500}`))
	actRec := httptest.NewRecorder()
	r.ServeHTTP(actRec, actReq)
	if actRec.Code != http.StatusOK {
		t.Fatalf("POST /api/pet/action status=%d body=%s", actRec.Code, actRec.Body.String())
	}
	var snap domainpet.Snapshot
	if err := json.Unmarshal(actRec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.BaseAnimation != domainpet.BaseAnimation("cheer") || snap.ActiveAction != "cheer" {
		t.Fatalf("expected cheer active action, got %+v", snap)
	}

	// Clear dynamic action
	clrReq := httptest.NewRequest(http.MethodPost, "/api/pet/action", strings.NewReader(`{"action":""}`))
	clrRec := httptest.NewRecorder()
	r.ServeHTTP(clrRec, clrReq)
	if clrRec.Code != http.StatusOK {
		t.Fatalf("clear action status=%d", clrRec.Code)
	}
	var snap2 domainpet.Snapshot
	_ = json.Unmarshal(clrRec.Body.Bytes(), &snap2)
	if snap2.BaseAnimation != domainpet.AnimIdle || snap2.ActiveAction != "" {
		t.Fatalf("expected idle after clearing action, got %+v", snap2)
	}
}
