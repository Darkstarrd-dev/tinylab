package pet_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tinylab/tinylab/internal/api/apibase"
	petapi "github.com/tinylab/tinylab/internal/api/pet"
	"github.com/tinylab/tinylab/internal/config"
	domainpet "github.com/tinylab/tinylab/internal/pet"
	"github.com/tinylab/tinylab/internal/registry"
	"github.com/tinylab/tinylab/web"
)

func setupPetTestRouter(t *testing.T, requireAuth bool) (chi.Router, *domainpet.Service, *petapi.Handler) {
	t.Helper()
	sub, err := fs.Sub(web.Static, "static/pet/builtin/neko-ojousama")
	if err != nil {
		t.Fatalf("sub builtin bundle FS: %v", err)
	}
	if err := domainpet.SetBuiltinBundleFS(sub); err != nil {
		t.Fatalf("SetBuiltinBundleFS: %v", err)
	}
	t.Cleanup(func() { _ = domainpet.SetBuiltinBundleFS(nil) })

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
	svc := domainpet.NewService(filepath.Join(dir, "pets"), cfg.Pet, nil)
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
	return r, svc, h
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
	r, _, _ := setupPetTestRouter(t, false)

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

func TestPetAPIAuthRequiredAllRoutes(t *testing.T) {
	r, _, _ := setupPetTestRouter(t, true)

	// Unauthenticated GET /state -> 401
	req := httptest.NewRequest(http.MethodGet, "/api/pet/state", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}

	// Historical petToken query/header MUST NOT bypass auth
	reqTok := httptest.NewRequest(http.MethodGet, "/api/pet/state?petToken=legacy-token", nil)
	reqTok.Header.Set("X-Pet-Token", "legacy-token")
	recTok := httptest.NewRecorder()
	r.ServeHTTP(recTok, reqTok)
	if recTok.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with legacy petToken, got %d", recTok.Code)
	}

	// Unauthenticated manifest, memory, export & open-guide routes -> 401
	for _, path := range []string{
		"/api/pet/manifest/" + config.DefaultBuiltinID,
		"/api/pet/export/" + config.DefaultBuiltinID,
		"/api/pet/instances/default/memory",
	} {
		uReq := httptest.NewRequest(http.MethodGet, path, nil)
		uRec := httptest.NewRecorder()
		r.ServeHTTP(uRec, uReq)
		if uRec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for unauthenticated %s, got %d", path, uRec.Code)
		}
	}
	ogReq := httptest.NewRequest(http.MethodPost, "/api/pet/open-guide", strings.NewReader(`{}`))
	ogRec := httptest.NewRecorder()
	r.ServeHTTP(ogRec, ogReq)
	if ogRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated open-guide, got %d", ogRec.Code)
	}

	// Authenticated wake works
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

func TestPetAPIInstancesManifestAndMemoryCRUD(t *testing.T) {
	r, _, _ := setupPetTestRouter(t, false)

	// 1. State returns only builtin-neko-ojousama with full 4-sheet metadata
	stReq := httptest.NewRequest(http.MethodGet, "/api/pet/state", nil)
	stRec := httptest.NewRecorder()
	r.ServeHTTP(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("GET state status=%d", stRec.Code)
	}
	var initSnap domainpet.Snapshot
	if err := json.Unmarshal(stRec.Body.Bytes(), &initSnap); err != nil {
		t.Fatal(err)
	}
	if len(initSnap.BuiltinPets) != 1 || initSnap.BuiltinPets[0].ID != config.DefaultBuiltinID {
		t.Fatalf("expected single builtin %q, got %+v", config.DefaultBuiltinID, initSnap.BuiltinPets)
	}
	bp := initSnap.BuiltinPets[0]
	if bp.Kind != "bundle" || bp.Sprite == nil || len(bp.Sprite.Sheets) != 4 {
		t.Fatalf("expected builtin 4-sheet bundle metadata, got %+v", bp)
	}

	// Serve all 4 builtin sheets and verify traversal/unlisted rejections
	for sk, sh := range bp.Sprite.Sheets {
		aReq := httptest.NewRequest(http.MethodGet, "/api/pet/assets/"+config.DefaultBuiltinID+"/"+sh.FileName, nil)
		aRec := httptest.NewRecorder()
		r.ServeHTTP(aRec, aReq)
		if aRec.Code != http.StatusOK {
			t.Fatalf("builtin asset %s (%s) status=%d body=%s", sk, sh.FileName, aRec.Code, aRec.Body.String())
		}
		if ct := aRec.Header().Get("Content-Type"); ct != "image/webp" {
			t.Fatalf("builtin asset %s expected image/webp, got %q", sk, ct)
		}
		if aRec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("builtin asset %s missing nosniff header", sk)
		}
	}
	for _, tc := range []struct {
		file    string
		allowed []int
	}{
		{"pet.json", []int{http.StatusNotFound}},
		{"missing.webp", []int{http.StatusNotFound}},
		{"..%2Fpet.json", []int{http.StatusBadRequest, http.StatusNotFound}},
		{"sheets%2Fcombat.webp", []int{http.StatusBadRequest, http.StatusNotFound}},
		{"..%5Cpet.json", []int{http.StatusBadRequest, http.StatusNotFound}},
	} {
		tReq := httptest.NewRequest(http.MethodGet, "/api/pet/assets/"+config.DefaultBuiltinID+"/"+tc.file, nil)
		tRec := httptest.NewRecorder()
		r.ServeHTTP(tRec, tReq)
		ok := false
		for _, code := range tc.allowed {
			if tRec.Code == code {
				ok = true
				break
			}
		}
		if !ok {
			t.Fatalf("builtin asset %q expected one of %v, got %d", tc.file, tc.allowed, tRec.Code)
		}
	}
	// 直接验证 ReadBuiltinAsset 对穿越路径返回 ErrBadPath（不依赖路由器是否提前拦截 %2F）
	for _, bad := range []string{"../pet.json", `..\pet.json`, "sheets/combat.webp", ""} {
		if _, _, err := domainpet.ReadBuiltinAsset(bad); err == nil {
			t.Fatalf("ReadBuiltinAsset(%q) expected error, got nil", bad)
		}
	}

	// 2. Builtin manifest extras read from embedded pet.json
	mReq := httptest.NewRequest(http.MethodGet, "/api/pet/manifest/"+config.DefaultBuiltinID, nil)
	mRec := httptest.NewRecorder()
	r.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("GET builtin manifest status=%d body=%s", mRec.Code, mRec.Body.String())
	}
	if mRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	var extras map[string]any
	if err := json.Unmarshal(mRec.Body.Bytes(), &extras); err != nil {
		t.Fatal(err)
	}
	for _, sec := range []string{"locomotion", "persona", "combat", "skills"} {
		if _, ok := extras[sec]; !ok {
			t.Fatalf("missing builtin manifest section %q: %v", sec, extras)
		}
	}
	combat, _ := extras["combat"].(map[string]any)
	if combat["archetype"] != "shoto" {
		t.Fatalf("expected builtin-neko-ojousama shoto archetype, got %v", extras)
	}

	// Invalid manifest id -> 400
	badMReq := httptest.NewRequest(http.MethodGet, "/api/pet/manifest/not-a-uuid", nil)
	badMRec := httptest.NewRecorder()
	r.ServeHTTP(badMRec, badMReq)
	if badMRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid manifest id, got %d", badMRec.Code)
	}

	// 2. Import custom v3 bundle and verify manifest allowlist
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	f1, _ := zw.Create("fox/pet.json")
	_, _ = f1.Write([]byte(`{
		"schemaVersion": 3,
		"displayName": "Fox",
		"description": "Custom fox",
		"frame": {"width": 32, "height": 32},
		"spritesheetPath": "sheet.png",
		"animations": {"idle": {"row": 0, "frames": 2}},
		"persona": {"defaultName": "Fox"},
		"secretField": "hidden"
	}`))
	f2, _ := zw.Create("fox/sheet.png")
	_, _ = f2.Write(makeSizedPNGBytes(t, 64, 32))
	_ = zw.Close()

	var impBody bytes.Buffer
	mw := multipart.NewWriter(&impBody)
	fw, _ := mw.CreateFormFile("file", "fox.codex-pet")
	_, _ = fw.Write(zipBuf.Bytes())
	_ = mw.Close()
	impReq := httptest.NewRequest(http.MethodPost, "/api/pet/import/bundle", &impBody)
	impReq.Header.Set("Content-Type", mw.FormDataContentType())
	impRec := httptest.NewRecorder()
	r.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusOK {
		t.Fatalf("import bundle failed: %d %s", impRec.Code, impRec.Body.String())
	}
	var impResp struct {
		Pet   config.CustomPet   `json:"pet"`
		State domainpet.Snapshot `json:"state"`
	}
	if err := json.Unmarshal(impRec.Body.Bytes(), &impResp); err != nil {
		t.Fatal(err)
	}
	if impResp.State.Config.Instances[0].PetID != impResp.Pet.ID {
		t.Fatalf("expected primary instance petId synced to imported pet %q, got %q", impResp.Pet.ID, impResp.State.Config.Instances[0].PetID)
	}

	cmReq := httptest.NewRequest(http.MethodGet, "/api/pet/manifest/"+impResp.Pet.ID, nil)
	cmRec := httptest.NewRecorder()
	r.ServeHTTP(cmRec, cmReq)
	if cmRec.Code != http.StatusOK {
		t.Fatalf("GET custom manifest status=%d body=%s", cmRec.Code, cmRec.Body.String())
	}
	var cmExtras map[string]any
	_ = json.Unmarshal(cmRec.Body.Bytes(), &cmExtras)
	if cmExtras["description"] != "Custom fox" || cmExtras["secretField"] != nil {
		t.Fatalf("unexpected custom manifest extras: %v", cmExtras)
	}

	// 3. Create secondary instance using custom pet
	crReq := httptest.NewRequest(http.MethodPost, "/api/pet/instances", strings.NewReader(`{"petId":"`+impResp.Pet.ID+`","name":"Fox Jr","size":160,"combatArchetype":"rushdown"}`))
	crRec := httptest.NewRecorder()
	r.ServeHTTP(crRec, crReq)
	if crRec.Code != http.StatusOK {
		t.Fatalf("POST /api/pet/instances failed: %d %s", crRec.Code, crRec.Body.String())
	}
	var crResp struct {
		Instance config.PetInstanceConfig `json:"instance"`
	}
	_ = json.Unmarshal(crRec.Body.Bytes(), &crResp)
	if crResp.Instance.IsPrimary || crResp.Instance.IsHarnessEnabled() {
		t.Fatalf("secondary instance must default to non-primary & harnessEnabled=false: %+v", crResp.Instance)
	}

	// 4. Patch secondary instance
	ptReq := httptest.NewRequest(http.MethodPatch, "/api/pet/instances/"+crResp.Instance.ID, strings.NewReader(`{"name":"Fox Two","webSearchEnabled":true}`))
	ptRec := httptest.NewRecorder()
	r.ServeHTTP(ptRec, ptReq)
	if ptRec.Code != http.StatusOK {
		t.Fatalf("PATCH instance failed: %d %s", ptRec.Code, ptRec.Body.String())
	}

	// 5. Memory endpoints reject non-existent instance IDs with 404 (prevents orphan files)
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/pet/instances/ghost-id/memory", ""},
		{http.MethodPut, "/api/pet/instances/ghost-id/memory", `{}`},
		{http.MethodPost, "/api/pet/instances/ghost-id/memory/reset", `{}`},
	} {
		g404Req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		g404Rec := httptest.NewRecorder()
		r.ServeHTTP(g404Rec, g404Req)
		if g404Rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s expected 404 for unknown instance, got %d", tc.method, tc.path, g404Rec.Code)
		}
	}

	// 6. Memory GET/PUT/Reset on secondary instance
	gReq := httptest.NewRequest(http.MethodGet, "/api/pet/instances/"+crResp.Instance.ID+"/memory", nil)
	gRec := httptest.NewRecorder()
	r.ServeHTTP(gRec, gReq)
	if gRec.Code != http.StatusOK {
		t.Fatalf("GET memory failed: %d %s", gRec.Code, gRec.Body.String())
	}

	putBody := `{"relations":{"default":{"targetId":"default","targetName":"Tiny","affinity":35,"label":"熟人","interactions":2,"updatedAt":123}},"longTermNotes":["喜欢聊游戏"],"recentMemories":[{"id":"m1","peerId":"default","summary":"打了个招呼","createdAt":123}]}`
	pReq := httptest.NewRequest(http.MethodPut, "/api/pet/instances/"+crResp.Instance.ID+"/memory", strings.NewReader(putBody))
	pRec := httptest.NewRecorder()
	r.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("PUT memory failed: %d %s", pRec.Code, pRec.Body.String())
	}
	var mem domainpet.PetMemoryFile
	_ = json.Unmarshal(pRec.Body.Bytes(), &mem)
	if mem.Relations["default"].Affinity != 35 || len(mem.LongTermNotes) != 1 || len(mem.RecentMemories) != 1 {
		t.Fatalf("unexpected saved memory: %+v", mem)
	}

	rsReq := httptest.NewRequest(http.MethodPost, "/api/pet/instances/"+crResp.Instance.ID+"/memory/reset", nil)
	rsRec := httptest.NewRecorder()
	r.ServeHTTP(rsRec, rsReq)
	if rsRec.Code != http.StatusOK {
		t.Fatalf("POST memory/reset failed: %d %s", rsRec.Code, rsRec.Body.String())
	}
	var emptyMem domainpet.PetMemoryFile
	_ = json.Unmarshal(rsRec.Body.Bytes(), &emptyMem)
	if len(emptyMem.Relations) != 0 || len(emptyMem.RecentMemories) != 0 {
		t.Fatalf("expected reset memory empty, got %+v", emptyMem)
	}

	// 6. Deleting custom pet falls back ALL referencing instances to default builtin
	delPetReq := httptest.NewRequest(http.MethodDelete, "/api/pet/custom/"+impResp.Pet.ID, nil)
	delPetRec := httptest.NewRecorder()
	r.ServeHTTP(delPetRec, delPetReq)
	if delPetRec.Code != http.StatusOK {
		t.Fatalf("DELETE custom pet failed: %d %s", delPetRec.Code, delPetRec.Body.String())
	}
	var delPetResp struct {
		State domainpet.Snapshot `json:"state"`
	}
	_ = json.Unmarshal(delPetRec.Body.Bytes(), &delPetResp)
	for _, inst := range delPetResp.State.Config.Instances {
		if inst.PetID != config.DefaultBuiltinID {
			t.Fatalf("instance %q still references deleted custom pet %q", inst.ID, inst.PetID)
		}
	}

	// 7. Delete primary instance promotes remaining instance; cannot delete last remaining instance
	delPriReq := httptest.NewRequest(http.MethodDelete, "/api/pet/instances/default", nil)
	delPriRec := httptest.NewRecorder()
	r.ServeHTTP(delPriRec, delPriReq)
	if delPriRec.Code != http.StatusOK {
		t.Fatalf("DELETE primary instance failed: %d %s", delPriRec.Code, delPriRec.Body.String())
	}
	delLastReq := httptest.NewRequest(http.MethodDelete, "/api/pet/instances/"+crResp.Instance.ID, nil)
	delLastRec := httptest.NewRecorder()
	r.ServeHTTP(delLastRec, delLastReq)
	if delLastRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when deleting last instance, got %d", delLastRec.Code)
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
	r, _, _ := setupPetTestRouter(t, false)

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

func assertZipEntriesSafe(t *testing.T, zipBytes []byte) map[string]bool {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("invalid exported zip: %v", err)
	}
	names := make(map[string]bool, len(zr.File))
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "/") || strings.Contains(f.Name, "\\") || strings.Contains(f.Name, "..") || strings.Contains(f.Name, ":") {
			t.Fatalf("unsafe zip entry path: %q", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("zip entry must not be symlink: %q", f.Name)
		}
		names[f.Name] = true
	}
	return names
}

func TestPetAPIExportRoundTripAndOpenGuideSecurity(t *testing.T) {
	r, _, h := setupPetTestRouter(t, false)
	reimportStore := domainpet.NewStore(t.TempDir())

	// 1. Built-in default export -> re-import round-trip
	expBuiltinReq := httptest.NewRequest(http.MethodGet, "/api/pet/export/"+config.DefaultBuiltinID, nil)
	expBuiltinRec := httptest.NewRecorder()
	r.ServeHTTP(expBuiltinRec, expBuiltinReq)
	if expBuiltinRec.Code != http.StatusOK {
		t.Fatalf("export builtin status=%d body=%s", expBuiltinRec.Code, expBuiltinRec.Body.String())
	}
	if ct := expBuiltinRec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("expected application/octet-stream, got %q", ct)
	}
	if cd := expBuiltinRec.Header().Get("Content-Disposition"); !strings.Contains(cd, ".codex-pet") {
		t.Fatalf("expected .codex-pet Content-Disposition, got %q", cd)
	}
	bNames := assertZipEntriesSafe(t, expBuiltinRec.Body.Bytes())
	for _, reqName := range []string{"pet.json", "spritesheet.webp", "sheets/locomotion.webp", "sheets/social.webp", "sheets/combat.webp"} {
		if !bNames[reqName] {
			t.Fatalf("builtin export missing %q, entries=%v", reqName, bNames)
		}
	}
	reBuiltin, err := reimportStore.ImportBundleFromZIP(expBuiltinRec.Body.Bytes(), "builtin.codex-pet")
	if err != nil {
		t.Fatalf("re-import builtin export failed: %v", err)
	}
	if len(reBuiltin.Sprite.Sheets) != 4 {
		t.Fatalf("expected 4 sheets after builtin re-import, got %d", len(reBuiltin.Sprite.Sheets))
	}

	// 2. Custom multi-sheet bundle with nested sheets/*.png -> export restores relative paths -> re-import round-trip
	var multiZip bytes.Buffer
	mzw := zip.NewWriter(&multiZip)
	mf, _ := mzw.Create("nested/pet.json")
	_, _ = mf.Write([]byte(`{
		"schemaVersion": 3,
		"displayName": "Nested Hero",
		"frame": {"width": 32, "height": 32},
		"spritesheetPath": "spritesheet.png",
		"defaultAnimation": "idle",
		"sheets": {
			"base": {"path": "spritesheet.png"},
			"combat": {"path": "sheets/combat.png", "frame": {"width": 64, "height": 64}}
		},
		"animations": {
			"idle": {"sheet": "base", "row": 0, "frames": 2},
			"slash": {"sheet": "combat", "row": 0, "frames": 2}
		}
	}`))
	ms1, _ := mzw.Create("nested/spritesheet.png")
	_, _ = ms1.Write(makeSizedPNGBytes(t, 64, 32))
	ms2, _ := mzw.Create("nested/sheets/combat.png")
	_, _ = ms2.Write(makeSizedPNGBytes(t, 128, 64))
	_ = mzw.Close()

	var impBody bytes.Buffer
	mw := multipart.NewWriter(&impBody)
	fw, _ := mw.CreateFormFile("file", "nested.codex-pet")
	_, _ = fw.Write(multiZip.Bytes())
	_ = mw.Close()
	impReq := httptest.NewRequest(http.MethodPost, "/api/pet/import/bundle", &impBody)
	impReq.Header.Set("Content-Type", mw.FormDataContentType())
	impRec := httptest.NewRecorder()
	r.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusOK {
		t.Fatalf("import nested bundle failed: %d %s", impRec.Code, impRec.Body.String())
	}
	var impMultiResp struct {
		Pet config.CustomPet `json:"pet"`
	}
	_ = json.Unmarshal(impRec.Body.Bytes(), &impMultiResp)

	expMultiReq := httptest.NewRequest(http.MethodGet, "/api/pet/export/"+impMultiResp.Pet.ID, nil)
	expMultiRec := httptest.NewRecorder()
	r.ServeHTTP(expMultiRec, expMultiReq)
	if expMultiRec.Code != http.StatusOK {
		t.Fatalf("export multi bundle status=%d body=%s", expMultiRec.Code, expMultiRec.Body.String())
	}
	mNames := assertZipEntriesSafe(t, expMultiRec.Body.Bytes())
	if !mNames["pet.json"] || !mNames["spritesheet.png"] || !mNames["sheets/combat.png"] {
		t.Fatalf("expected original relative paths in exported zip, got %v", mNames)
	}
	reMulti, err := reimportStore.ImportBundleFromZIP(expMultiRec.Body.Bytes(), "multi.codex-pet")
	if err != nil {
		t.Fatalf("re-import custom multi-sheet export failed: %v", err)
	}
	if reMulti.Sprite == nil || len(reMulti.Sprite.Sheets) != 2 {
		t.Fatalf("expected 2 sheets after multi re-import, got %+v", reMulti.Sprite)
	}

	// 3. Custom single PNG image -> export generates minimal pet.json -> re-import round-trip
	var imgBody bytes.Buffer
	imw := multipart.NewWriter(&imgBody)
	ifw, _ := imw.CreateFormFile("file", "solo.png")
	_, _ = ifw.Write(makeSizedPNGBytes(t, 32, 32))
	_ = imw.WriteField("label", "Solo Mascot")
	_ = imw.Close()
	imgReq := httptest.NewRequest(http.MethodPost, "/api/pet/import/image", &imgBody)
	imgReq.Header.Set("Content-Type", imw.FormDataContentType())
	imgRec := httptest.NewRecorder()
	r.ServeHTTP(imgRec, imgReq)
	if imgRec.Code != http.StatusOK {
		t.Fatalf("import single png failed: %d %s", imgRec.Code, imgRec.Body.String())
	}
	var imgResp struct {
		Pet config.CustomPet `json:"pet"`
	}
	_ = json.Unmarshal(imgRec.Body.Bytes(), &imgResp)

	expSingleReq := httptest.NewRequest(http.MethodGet, "/api/pet/export/"+imgResp.Pet.ID, nil)
	expSingleRec := httptest.NewRecorder()
	r.ServeHTTP(expSingleRec, expSingleReq)
	if expSingleRec.Code != http.StatusOK {
		t.Fatalf("export single image status=%d body=%s", expSingleRec.Code, expSingleRec.Body.String())
	}
	sNames := assertZipEntriesSafe(t, expSingleRec.Body.Bytes())
	if !sNames["pet.json"] || !sNames[imgResp.Pet.FileName] {
		t.Fatalf("unexpected single export zip entries: %v", sNames)
	}
	if _, err := reimportStore.ImportBundleFromZIP(expSingleRec.Body.Bytes(), "solo.codex-pet"); err != nil {
		t.Fatalf("re-import single image export failed: %v", err)
	}

	// 4. SVG single image rejected safely from spritesheet export + bad IDs rejected
	var svgBody bytes.Buffer
	smw := multipart.NewWriter(&svgBody)
	sfw, _ := smw.CreateFormFile("file", "vec.svg")
	_, _ = sfw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"></svg>`))
	_ = smw.Close()
	svgReq := httptest.NewRequest(http.MethodPost, "/api/pet/import/image", &svgBody)
	svgReq.Header.Set("Content-Type", smw.FormDataContentType())
	svgRec := httptest.NewRecorder()
	r.ServeHTTP(svgRec, svgReq)
	if svgRec.Code != http.StatusOK {
		t.Fatalf("import svg failed: %d", svgRec.Code)
	}
	var svgResp struct {
		Pet config.CustomPet `json:"pet"`
	}
	_ = json.Unmarshal(svgRec.Body.Bytes(), &svgResp)
	expSvgReq := httptest.NewRequest(http.MethodGet, "/api/pet/export/"+svgResp.Pet.ID, nil)
	expSvgRec := httptest.NewRecorder()
	r.ServeHTTP(expSvgRec, expSvgReq)
	if expSvgRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 exporting svg single-image, got %d", expSvgRec.Code)
	}

	badExpReq := httptest.NewRequest(http.MethodGet, "/api/pet/export/not-a-uuid", nil)
	badExpRec := httptest.NewRecorder()
	r.ServeHTTP(badExpRec, badExpReq)
	if badExpRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid export id, got %d", badExpRec.Code)
	}

	// 5. POST /api/pet/open-guide ignores attacker-supplied URLs and only opens PetCreationGuideURL
	var openedURL string
	h.SetURLOpener(func(u string) error {
		openedURL = u
		return nil
	})
	guideReq := httptest.NewRequest(http.MethodPost, "/api/pet/open-guide?url=https://evil.example", strings.NewReader(`{"url":"javascript:alert(1)"}`))
	guideRec := httptest.NewRecorder()
	r.ServeHTTP(guideRec, guideReq)
	if guideRec.Code != http.StatusOK {
		t.Fatalf("open-guide status=%d body=%s", guideRec.Code, guideRec.Body.String())
	}
	if openedURL != petapi.PetCreationGuideURL {
		t.Fatalf("open-guide MUST open hardcoded URL %q, got %q", petapi.PetCreationGuideURL, openedURL)
	}
	var guideResp struct {
		OK  bool   `json:"ok"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(guideRec.Body.Bytes(), &guideResp); err != nil {
		t.Fatal(err)
	}
	if !guideResp.OK || guideResp.URL != petapi.PetCreationGuideURL {
		t.Fatalf("unexpected open-guide response: %+v", guideResp)
	}
}
