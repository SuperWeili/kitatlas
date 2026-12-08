package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/scanner"
)

func newTestServer(t *testing.T, sidecar bool) (*Server, string) {
	t.Helper()
	storeDir := t.TempDir()
	tok := "test-secret-token-123456"
	srv, err := NewServer(Options{
		StoreHome:    storeDir,
		Version:      "0.3.0-test",
		Token:        tok,
		SidecarMode:  sidecar,
		SkipAutoScan: true,
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	srv.revealFn = func(p string) error { return nil }
	srv.scanFn = func(ctx context.Context, sopts scanner.Options) (scanner.Result, error) {
		return scanner.Result{
			Assets: []model.Asset{
				{
					ID:              "antigravity:skill:demo",
					SchemaVersion:   model.CurrentSchemaVersion,
					Name:            "demo-skill",
					Kind:            model.KindSkill,
					Source:          "auto",
					Harness:         "antigravity",
					Scope:           "global",
					Path:            storeDir,
					Enabled:         true,
					Summary:         "Demo auto-discovered skill",
					EstimatedTokens: 60,
					UpdatedAt:       model.NowRFC3339(),
				},
			},
			Harnesses:  []string{"antigravity"},
			DurationMS: 4,
		}, nil
	}
	return srv, storeDir
}

func doReq(h http.Handler, method, path, token string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:8765"+path, &buf)
	req.Host = "127.0.0.1:8765"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Sidecar-Token", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEmbeddedHTMLSizeAndOfflinePolicy(t *testing.T) {
	if len(indexHTML) == 0 {
		t.Fatal("embedded index.html is empty")
	}
	if len(indexHTML) > 60*1024 {
		t.Fatalf("index.html too large: %d bytes (budget <= 60 KB)", len(indexHTML))
	}
	content := string(indexHTML)
	if strings.Contains(content, "https://") || strings.Contains(content, "http://") {
		// Ensure zero external CDN / font / script dependencies in HTML shell.
		if strings.Contains(content, "<link ") || strings.Contains(content, "cdn.") || strings.Contains(content, "fonts.googleapis") {
			t.Fatal("index.html must not depend on external CDNs or web fonts")
		}
	}
}

func TestSecurityAuthHostAndOriginGuards(t *testing.T) {
	srv, _ := newTestServer(t, false)
	h := srv.Handler()

	// 1. Index and preload are accessible without token, with CSP header.
	rec := doReq(h, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / expected 200, got %d", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("missing strict CSP header: %q", csp)
	}

	// 2. All API routes MUST reject missing or wrong token with 401.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/state"},
		{http.MethodPost, "/api/scan"},
		{http.MethodPost, "/api/assets"},
		{http.MethodDelete, "/api/assets?id=foo"},
		{http.MethodPost, "/api/open-dir"},
		{http.MethodGet, "/api/config"},
		{http.MethodPost, "/api/config"},
	} {
		r1 := doReq(h, tc.method, tc.path, "", nil)
		if r1.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without token: want 401, got %d", tc.method, tc.path, r1.Code)
		}
		r2 := doReq(h, tc.method, tc.path, "wrong-token", nil)
		if r2.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with wrong token: want 401, got %d", tc.method, tc.path, r2.Code)
		}
	}

	// 3. DNS rebinding protection: non-local Host header must be rejected with 403.
	req := httptest.NewRequest(http.MethodGet, "http://evil.example:8765/api/state", nil)
	req.Host = "evil.example:8765"
	req.Header.Set("X-Sidecar-Token", srv.Token())
	recHost := httptest.NewRecorder()
	h.ServeHTTP(recHost, req)
	if recHost.Code != http.StatusForbidden {
		t.Fatalf("non-local Host expected 403, got %d", recHost.Code)
	}

	// 4. Cross-origin mutation must be rejected with 403.
	reqOrig := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/api/scan", strings.NewReader("{}"))
	reqOrig.Host = "127.0.0.1:8765"
	reqOrig.Header.Set("X-Sidecar-Token", srv.Token())
	reqOrig.Header.Set("Origin", "https://attacker.example")
	recOrig := httptest.NewRecorder()
	h.ServeHTTP(recOrig, reqOrig)
	if recOrig.Code != http.StatusForbidden {
		t.Fatalf("external Origin expected 403, got %d", recOrig.Code)
	}

	// 5. SafeContentFrame blob iframe sends Origin: null -> allowed when token matches.
	reqNull := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/api/scan", strings.NewReader("{}"))
	reqNull.Host = "127.0.0.1:8765"
	reqNull.Header.Set("X-Sidecar-Token", srv.Token())
	reqNull.Header.Set("Origin", "null")
	recNull := httptest.NewRecorder()
	h.ServeHTTP(recNull, reqNull)
	if recNull.Code != http.StatusOK {
		t.Fatalf("Origin: null with valid token expected 200, got %d (%s)", recNull.Code, recNull.Body.String())
	}
}

func TestSidecarRequiresToken(t *testing.T) {
	_, err := NewServer(Options{
		StoreHome:   t.TempDir(),
		SidecarMode: true,
		Token:       "",
	})
	if err == nil {
		t.Fatal("expected error when SidecarMode is true and Token is empty")
	}
}

func TestAssetCRUDAndZeroSecretRedaction(t *testing.T) {
	srv, storeDir := newTestServer(t, false)
	h := srv.Handler()
	tok := srv.Token()

	existingFile := filepath.Join(storeDir, "tool.exe")
	if err := os.WriteFile(existingFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Add asset containing secrets in usage, notes, and KEY=VAL in env_keys -> must redact!
	rec := doReq(h, http.MethodPost, "/api/assets", tok, map[string]any{
		"name":           "My CLI",
		"kind":           "app",
		"path":           existingFile,
		"usage":          "mycli --api-key sk-proj-supersecret1234567890",
		"uninstall":      "Remove " + existingFile,
		"install_method": "zip-extract",
		"installed_by":   "antigravity",
		"notes":          "token=ghp_1234567890abcdefghijklmnop",
		"env_keys":       []string{"Z_KEY", "OPENAI_API_KEY=sk-live-secret9876543210"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/assets failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK         bool        `json:"ok"`
		Redacted   bool        `json:"redacted"`
		PathExists bool        `json:"path_exists"`
		Asset      model.Asset `json:"asset"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || !resp.Redacted || !resp.PathExists {
		t.Fatalf("unexpected upsert flags: %+v", resp)
	}
	if strings.Contains(resp.Asset.Usage, "sk-proj-") || strings.Contains(resp.Asset.Notes, "ghp_") {
		t.Fatalf("secret leaked into persisted asset: %+v", resp.Asset)
	}
	for _, k := range resp.Asset.EnvKeys {
		if strings.Contains(k, "=") || strings.Contains(k, "sk-live") {
			t.Fatalf("env value leaked into env_keys: %+v", resp.Asset.EnvKeys)
		}
	}

	// 2. Unsorted clean env_keys must NOT falsely report redacted=true.
	recClean := doReq(h, http.MethodPost, "/api/assets", tok, map[string]any{
		"id":       resp.Asset.ID,
		"name":     "My CLI",
		"kind":     "app",
		"path":     existingFile,
		"usage":    "mycli --version",
		"env_keys": []string{"Z_KEY", "A_KEY"},
	})
	if recClean.Code != http.StatusOK {
		t.Fatalf("clean update failed: %d %s", recClean.Code, recClean.Body.String())
	}
	var cleanResp struct {
		Redacted bool `json:"redacted"`
	}
	_ = json.Unmarshal(recClean.Body.Bytes(), &cleanResp)
	if cleanResp.Redacted {
		t.Fatal("unsorted clean env_keys should not trigger redacted=true")
	}

	// 3. Delete manual entry.
	recDel := doReq(h, http.MethodDelete, "/api/assets?id="+resp.Asset.ID, tok, nil)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/assets failed: %d %s", recDel.Code, recDel.Body.String())
	}

	// 4. Deleting again returns 404.
	recDel2 := doReq(h, http.MethodDelete, "/api/assets?id="+resp.Asset.ID, tok, nil)
	if recDel2.Code != http.StatusNotFound {
		t.Fatalf("second DELETE expected 404, got %d", recDel2.Code)
	}
}

func TestOpenDirSafetyGuards(t *testing.T) {
	srv, storeDir := newTestServer(t, false)
	var revealed string
	srv.revealFn = func(p string) error {
		revealed = p
		return nil
	}
	h := srv.Handler()
	tok := srv.Token()

	// Seed a local file asset, an HTTP URL asset, and a UNC path asset.
	localFile := filepath.Join(storeDir, "ok.txt")
	_ = os.WriteFile(localFile, []byte("x"), 0o644)
	_ = srv.store.UpsertManual(model.Asset{ID: "local:app:ok", Name: "ok", Kind: model.KindApp, Harness: "local", Path: localFile, Enabled: true})
	_ = srv.store.UpsertManual(model.Asset{ID: "local:service:url", Name: "url", Kind: model.KindService, Harness: "local", Path: "https://example.com/api", Enabled: true})
	_ = srv.store.UpsertManual(model.Asset{ID: "local:app:unc", Name: "unc", Kind: model.KindApp, Harness: "local", Path: `\\evil-host\share\payload.exe`, Enabled: true})

	// Valid local ID succeeds and passes trusted path to revealFn.
	r1 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "local:app:ok"})
	if r1.Code != http.StatusOK || revealed != localFile {
		t.Fatalf("expected valid reveal %q, got code=%d revealed=%q", localFile, r1.Code, revealed)
	}

	// Unknown ID rejected with 404.
	revealed = ""
	r2 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "nonexistent"})
	if r2.Code != http.StatusNotFound || revealed != "" {
		t.Fatalf("unknown ID should fail 404 without calling revealFn, got %d", r2.Code)
	}

	// Remote URL rejected with 400.
	r3 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "local:service:url"})
	if r3.Code != http.StatusBadRequest || revealed != "" {
		t.Fatalf("HTTP URL should fail 400 without calling revealFn, got %d", r3.Code)
	}

	// UNC path rejected with 400.
	r4 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "local:app:unc"})
	if r4.Code != http.StatusBadRequest || revealed != "" {
		t.Fatalf("UNC path should fail 400 without calling revealFn, got %d", r4.Code)
	}
}

func TestConfigValidationAndSave(t *testing.T) {
	srv, storeDir := newTestServer(t, false)
	h := srv.Handler()
	tok := srv.Token()

	// Invalid extra_redact_patterns regex must be rejected before saving.
	rBad := doReq(h, http.MethodPost, "/api/config", tok, map[string]any{
		"extra_redact_patterns": []string{"[unclosed"},
	})
	if rBad.Code != http.StatusBadRequest {
		t.Fatalf("invalid regex expected 400, got %d", rBad.Code)
	}

	// Valid watch_dirs + depth clamping + rescan.
	rOk := doReq(h, http.MethodPost, "/api/config", tok, map[string]any{
		"watch_dirs": []map[string]any{
			{"path": storeDir, "kind": "script", "max_depth": 99},
		},
		"disabled_scanners": []string{"cursor"},
		"rescan":            true,
	})
	if rOk.Code != http.StatusOK {
		t.Fatalf("valid config expected 200, got %d (%s)", rOk.Code, rOk.Body.String())
	}
	cfg, err := srv.store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.WatchDirs) != 1 || cfg.WatchDirs[0].MaxDepth != 5 || cfg.WatchDirs[0].Kind != model.KindScript {
		t.Fatalf("unexpected saved watch_dirs: %+v", cfg.WatchDirs)
	}
	if !cfg.IsScannerDisabled("cursor") {
		t.Fatalf("expected cursor scanner disabled in saved config: %+v", cfg.DisabledScanners)
	}
}

func TestParseSidecarPortAndWorkspaceURI(t *testing.T) {
	if p, err := ParseSidecarPort("43210"); err != nil || p != 43210 {
		t.Fatalf("expected 43210, got %d, %v", p, err)
	}
	if _, err := ParseSidecarPort("0"); err == nil {
		t.Fatal("expected error for port 0")
	}
	if _, err := ParseSidecarPort("99999"); err == nil {
		t.Fatal("expected error for port 99999")
	}
	if got := normalizeWorkspacePath("file:///C:/Users/Test%20User/proj"); got == "" || !strings.Contains(got, "Test User") {
		t.Fatalf("expected decoded workspace path, got %q", got)
	}
}

func TestListenAndServeLifecycleAndPreload(t *testing.T) {
	var out bytes.Buffer
	srv, err := NewServer(Options{
		StoreHome:    t.TempDir(),
		Version:      "0.3.0-test",
		Port:         0,
		Token:        "live-test-token",
		SidecarMode:  true,
		NoOpen:       true,
		SkipAutoScan: true,
		Stdout:       &out,
		Stderr:       &out,
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	h := srv.Handler()
	recPreload := doReq(h, http.MethodGet, "/preload.js", "", nil)
	if recPreload.Code != http.StatusOK {
		t.Fatalf("GET /preload.js expected 200, got %d", recPreload.Code)
	}
	recAssets := doReq(h, http.MethodGet, "/api/assets", srv.Token(), nil)
	if recAssets.Code != http.StatusOK {
		t.Fatalf("GET /api/assets expected 200, got %d", recAssets.Code)
	}
	recCfg := doReq(h, http.MethodGet, "/api/config", srv.Token(), nil)
	if recCfg.Code != http.StatusOK {
		t.Fatalf("GET /api/config expected 200, got %d", recCfg.Code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenAndServe(ctx)
	}()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListenAndServe returned unexpected error on graceful cancel: %v", err)
	}
}
