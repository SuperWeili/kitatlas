package ui

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/updater"
	"github.com/SuperWeili/kitatlas/internal/upstream"
)

func newTestServer(t *testing.T, sidecar bool) (*Server, string) {
	t.Helper()
	storeDir := t.TempDir()
	tok := "test-secret-token-123456"
	srv, err := NewServer(Options{
		StoreHome:      storeDir,
		Version:        "0.4.0-test",
		Token:          tok,
		SidecarMode:    sidecar,
		SkipAutoScan:   true,
		SkipLiveProbes: true,
	})
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	srv.homeDir = storeDir
	srv.revealFn = func(p string) error { return nil }
	srv.launchFn = func(a model.Asset) error { return nil }
	srv.stopFn = func(ctx context.Context, root string, pids []int) ([]int, error) { return []int{4242}, nil }
	srv.termFn = func(p string) error { return nil }
	srv.trashFn = func(p string) error { return os.RemoveAll(p) }
	srv.scanFn = func(ctx context.Context, sopts scanner.Options) (scanner.Result, error) {
		return scanner.Result{
			Assets:     []model.Asset{},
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
	content := IndexHTMLString()
	if len(content) == 0 {
		t.Fatal("embedded index.html is empty")
	}
	ensureIndexHTTPCache()
	if len(indexHTMLGzip) == 0 {
		t.Fatal("pre-compressed indexHTMLGzip must not be empty")
	}
	// Guard compressed wire payload (<= 64 KB gzip) rather than raw source bytes so
	// readable HTML/JS/CSS can evolve freely while keeping first-load wire transfer tiny.
	if len(indexHTMLGzip) > 64*1024 {
		t.Fatalf("compressed index.html too large: %d bytes gzip (raw %d bytes, budget <= 64 KB gzip)", len(indexHTMLGzip), len(content))
	}
	lower := strings.ToLower(content)
	if strings.Contains(lower, "<link ") || strings.Contains(lower, "cdn.") || strings.Contains(lower, "fonts.googleapis") || strings.Contains(lower, "<script src=\"http") {
		t.Fatal("index.html must not depend on external CDNs, remote scripts, or web fonts")
	}
}

func TestIndexHTMLCompressionAndETag(t *testing.T) {
	srv, tok := newTestServer(t, false)
	h := srv.Handler()

	// 1. Gzip request receives pre-compressed payload and strong ETag.
	reqGz := httptest.NewRequest(http.MethodGet, "/", nil)
	reqGz.Host = "127.0.0.1:8080"
	reqGz.Header.Set("Accept-Encoding", "br, gzip;q=1.0")
	recGz := httptest.NewRecorder()
	h.ServeHTTP(recGz, reqGz)
	if recGz.Code != http.StatusOK {
		t.Fatalf("gzip GET / expected 200, got %d", recGz.Code)
	}
	if recGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got %q", recGz.Header().Get("Content-Encoding"))
	}
	if recGz.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", recGz.Header().Get("Vary"))
	}
	etag := recGz.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected non-empty ETag on GET /")
	}
	gr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	plain, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatalf("gzip read failed: %v", err)
	}
	if string(plain) != IndexHTMLString() {
		t.Fatalf("decompressed HTML mismatch: got %d bytes, want %d bytes", len(plain), len(IndexHTMLString()))
	}

	// 2. Conditional GET with matching ETag returns 304 with empty body.
	req304 := httptest.NewRequest(http.MethodGet, "/", nil)
	req304.Host = "127.0.0.1:8080"
	req304.Header.Set("If-None-Match", "W/"+etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET / expected 304, got %d", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("304 response must have empty body, got %d bytes", rec304.Body.Len())
	}

	// 3. Plain request without Accept-Encoding: gzip receives raw HTML.
	recPlain := doReq(h, http.MethodGet, "/", "", nil)
	if recPlain.Code != http.StatusOK || recPlain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("plain GET / unexpected code=%d encoding=%q", recPlain.Code, recPlain.Header().Get("Content-Encoding"))
	}
	if recPlain.Body.String() != IndexHTMLString() {
		t.Fatal("plain GET / body mismatch")
	}

	// 4. Sensitive routes (/preload.js, /api/state) must keep Cache-Control: no-store.
	recPreload := doReq(h, http.MethodGet, "/preload.js", "", nil)
	if recPreload.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("/preload.js must keep Cache-Control: no-store, got %q", recPreload.Header().Get("Cache-Control"))
	}
	recState := doReq(h, http.MethodGet, "/api/state", tok, nil)
	if recState.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("/api/state must keep Cache-Control: no-store, got %q", recState.Header().Get("Cache-Control"))
	}
}

func TestSecurityAuthHostAndOriginGuards(t *testing.T) {
	srv, _ := newTestServer(t, false)
	h := srv.Handler()

	rec := doReq(h, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / expected 200, got %d", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Fatalf("missing strict CSP header: %q", csp)
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/state"},
		{http.MethodPost, "/api/scan"},
		{http.MethodPost, "/api/assets"},
		{http.MethodDelete, "/api/assets?id=foo"},
		{http.MethodPost, "/api/open-dir"},
		{http.MethodPost, "/api/action/launch"},
		{http.MethodPost, "/api/action/stop"},
		{http.MethodPost, "/api/action/terminal"},
		{http.MethodPost, "/api/cleanup/stale"},
		{http.MethodPost, "/api/harness/plug"},
		{http.MethodPost, "/api/harness/unplug"},
		{http.MethodGet, "/api/uninstall/plan?id=foo"},
		{http.MethodPost, "/api/uninstall"},
		{http.MethodGet, "/api/history"},
		{http.MethodPost, "/api/history/restore-env"},
		{http.MethodPost, "/api/mcp/toggle"},
		{http.MethodPost, "/api/mcp/disable-idle"},
		{http.MethodGet, "/api/update/check"},
		{http.MethodPost, "/api/update/apply"},
		{http.MethodPost, "/api/updates/check"},
		{http.MethodPost, "/api/updates/apply"},
		{http.MethodPost, "/api/updates/rollback"},
		{http.MethodPost, "/api/updates/ignore"},
		{http.MethodPost, "/api/usage/refresh"},
		{http.MethodGet, "/api/config"},
		{http.MethodPost, "/api/config"},
		{http.MethodGet, "/api/sync/preview?from=antigravity&to=codex"},
		{http.MethodPost, "/api/sync/apply"},
		{http.MethodPost, "/api/bundle/export"},
		{http.MethodPost, "/api/bundle/diff"},
		{http.MethodPost, "/api/bundle/apply"},
		{http.MethodGet, "/api/heal/candidates"},
		{http.MethodPost, "/api/heal/apply"},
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

	req := httptest.NewRequest(http.MethodGet, "http://evil.example:8765/api/state", nil)
	req.Host = "evil.example:8765"
	req.Header.Set("X-Sidecar-Token", srv.Token())
	recHost := httptest.NewRecorder()
	h.ServeHTTP(recHost, req)
	if recHost.Code != http.StatusForbidden {
		t.Fatalf("non-local Host expected 403, got %d", recHost.Code)
	}

	reqOrig := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/api/scan", strings.NewReader("{}"))
	reqOrig.Host = "127.0.0.1:8765"
	reqOrig.Header.Set("X-Sidecar-Token", srv.Token())
	reqOrig.Header.Set("Origin", "https://attacker.example")
	recOrig := httptest.NewRecorder()
	h.ServeHTTP(recOrig, reqOrig)
	if recOrig.Code != http.StatusForbidden {
		t.Fatalf("external Origin expected 403, got %d", recOrig.Code)
	}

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

func TestOneClickUninstallSkillAndMCPAPI(t *testing.T) {
	srv, baseDir := newTestServer(t, false)
	h := srv.Handler()
	tok := srv.Token()

	// Seed a real skill folder + real JSON MCP config inside baseDir.
	skillDir := filepath.Join(baseDir, ".agents", "skills", "temp-skill")
	skillFile := filepath.Join(skillDir, "SKILL.md")
	_ = os.MkdirAll(skillDir, 0o755)
	_ = os.WriteFile(skillFile, []byte("---\nname: temp-skill\n---\n"), 0o644)

	mcpPath := filepath.Join(baseDir, "mcp_config.json")
	_ = os.WriteFile(mcpPath, []byte(`{"mcpServers":{"stay":{"command":"a"},"bye":{"command":"b"}}}`), 0o644)

	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "antigravity:skill:temp-skill", Name: "temp-skill", Kind: model.KindSkill, Source: "auto", Harness: "antigravity", Path: skillFile, Enabled: true},
		{ID: "antigravity:mcp:bye", Name: "bye", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: mcpPath, Enabled: true},
		{ID: "local:runtime:sys", Name: "SystemTool", Kind: model.KindRuntime, Source: "auto", Scope: "system", Harness: "local", Path: skillFile, Enabled: true},
	})

	// 1. Plan for temp-skill returns can_uninstall=true pointing at skillDir.
	recPlan := doReq(h, http.MethodGet, "/api/uninstall/plan?id=antigravity:skill:temp-skill", tok, nil)
	if recPlan.Code != http.StatusOK {
		t.Fatalf("GET /api/uninstall/plan failed: %d %s", recPlan.Code, recPlan.Body.String())
	}
	var plan struct {
		CanUninstall bool   `json:"can_uninstall"`
		TargetPath   string `json:"target_path"`
	}
	_ = json.Unmarshal(recPlan.Body.Bytes(), &plan)
	if !plan.CanUninstall || plan.TargetPath != skillDir {
		t.Fatalf("unexpected skill plan: %+v", plan)
	}

	// 2. Execute uninstall on temp-skill -> folder removed.
	recExec := doReq(h, http.MethodPost, "/api/uninstall", tok, map[string]any{"id": "antigravity:skill:temp-skill"})
	if recExec.Code != http.StatusOK {
		t.Fatalf("POST /api/uninstall skill failed: %d %s", recExec.Code, recExec.Body.String())
	}
	if _, err := os.Stat(skillDir); !os.IsNotExist(err) {
		t.Fatal("expected temp-skill folder to be removed")
	}

	// Re-seed snapshot for MCP removal check (since mock scanFn cleared snapshot).
	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "antigravity:mcp:bye", Name: "bye", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: mcpPath, Enabled: true},
		{ID: "local:runtime:sys", Name: "SystemTool", Kind: model.KindRuntime, Source: "auto", Scope: "system", Harness: "local", Path: mcpPath, Enabled: true},
	})

	// 3. Execute uninstall on MCP "bye" -> removed from JSON, sibling "stay" kept.
	recMCP := doReq(h, http.MethodPost, "/api/uninstall", tok, map[string]any{"id": "antigravity:mcp:bye"})
	if recMCP.Code != http.StatusOK {
		t.Fatalf("POST /api/uninstall mcp failed: %d %s", recMCP.Code, recMCP.Body.String())
	}
	mcpBytes, _ := os.ReadFile(mcpPath)
	if strings.Contains(string(mcpBytes), `"bye"`) || !strings.Contains(string(mcpBytes), `"stay"`) {
		t.Fatalf("unexpected mcp_config.json after uninstall:\n%s", string(mcpBytes))
	}

	// 4. Protected system runtime MUST be rejected with 400.
	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "local:runtime:sys", Name: "SystemTool", Kind: model.KindRuntime, Source: "auto", Scope: "system", Harness: "local", Path: mcpPath, Enabled: true},
	})
	recBlocked := doReq(h, http.MethodPost, "/api/uninstall", tok, map[string]any{"id": "local:runtime:sys"})
	if recBlocked.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for blocked system runtime, got %d", recBlocked.Code)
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

	recDel := doReq(h, http.MethodDelete, "/api/assets?id="+resp.Asset.ID, tok, nil)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/assets failed: %d %s", recDel.Code, recDel.Body.String())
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

	localFile := filepath.Join(storeDir, "ok.txt")
	_ = os.WriteFile(localFile, []byte("x"), 0o644)
	_ = srv.store.UpsertManual(model.Asset{ID: "local:app:ok", Name: "ok", Kind: model.KindApp, Harness: "local", Path: localFile, Enabled: true})
	_ = srv.store.UpsertManual(model.Asset{ID: "local:service:url", Name: "url", Kind: model.KindService, Harness: "local", Path: "https://example.com/api", Enabled: true})
	_ = srv.store.UpsertManual(model.Asset{ID: "local:app:unc", Name: "unc", Kind: model.KindApp, Harness: "local", Path: `\\evil-host\share\payload.exe`, Enabled: true})

	r1 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "local:app:ok"})
	if r1.Code != http.StatusOK || revealed != localFile {
		t.Fatalf("expected valid reveal %q, got code=%d revealed=%q", localFile, r1.Code, revealed)
	}
	revealed = ""
	if r2 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "nonexistent"}); r2.Code != http.StatusNotFound || revealed != "" {
		t.Fatalf("unknown ID should fail 404, got %d", r2.Code)
	}
	if r3 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "local:service:url"}); r3.Code != http.StatusBadRequest || revealed != "" {
		t.Fatalf("HTTP URL should fail 400, got %d", r3.Code)
	}
	if r4 := doReq(h, http.MethodPost, "/api/open-dir", tok, map[string]any{"id": "local:app:unc"}); r4.Code != http.StatusBadRequest || revealed != "" {
		t.Fatalf("UNC path should fail 400, got %d", r4.Code)
	}
}

func TestListenAndServeLifecycleAndPreload(t *testing.T) {
	var out bytes.Buffer
	srv, err := NewServer(Options{
		StoreHome:    t.TempDir(),
		Version:      "0.3.1-test",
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
	if rec := doReq(h, http.MethodGet, "/preload.js", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /preload.js expected 200, got %d", rec.Code)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe(ctx) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ListenAndServe error: %v", err)
	}
}

func TestV04OverviewActionsAndCleanupAPIs(t *testing.T) {
	srv, baseDir := newTestServer(t, false)
	h := srv.Handler()
	tok := srv.Token()

	appRoot := filepath.Join(baseDir, "PhoneBox")
	appExe := filepath.Join(appRoot, "app", "PhoneBoxAgent.exe")
	_ = os.MkdirAll(filepath.Dir(appExe), 0o755)
	_ = os.WriteFile(appExe, []byte("exe"), 0o644)

	_ = srv.store.UpsertManual(model.Asset{
		ID:            "local:app:phonebox",
		Name:          "PhoneBox",
		Kind:          model.KindApp,
		Harness:       "local",
		Path:          appExe,
		InstallMethod: "zip-extract",
		InstalledBy:   "antigravity",
		Enabled:       true,
	})
	_ = srv.store.UpsertManual(model.Asset{
		ID:      "local:app:gone",
		Name:    "GhostTool",
		Kind:    model.KindApp,
		Harness: "local",
		Path:    filepath.Join(baseDir, "does-not-exist", "ghost.exe"),
		Enabled: true,
	})

	// 1. GET /api/state returns overview & plug_status
	recState := doReq(h, http.MethodGet, "/api/state", tok, nil)
	if recState.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", recState.Code)
	}
	var st StatePayload
	if err := json.Unmarshal(recState.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Overview.SoftwareCount != 2 || st.Overview.StaleCount != 1 || len(st.PlugStatus) != 4 {
		t.Fatalf("unexpected overview/plug_status: overview=%+v plug=%d", st.Overview, len(st.PlugStatus))
	}

	// 2. Action endpoints: launch, stop, terminal
	for _, ep := range []string{"/api/action/launch", "/api/action/stop", "/api/action/terminal"} {
		rec := doReq(h, http.MethodPost, ep, tok, map[string]any{"id": "local:app:phonebox"})
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s failed: %d %s", ep, rec.Code, rec.Body.String())
		}
	}

	// 3. Cleanup stale removes GhostTool while keeping PhoneBox
	recClean := doReq(h, http.MethodPost, "/api/cleanup/stale", tok, map[string]any{})
	if recClean.Code != http.StatusOK {
		t.Fatalf("POST /api/cleanup/stale failed: %d %s", recClean.Code, recClean.Body.String())
	}
	var cleanResp struct {
		Removed int          `json:"removed"`
		State   StatePayload `json:"state"`
	}
	_ = json.Unmarshal(recClean.Body.Bytes(), &cleanResp)
	if cleanResp.Removed != 1 || cleanResp.State.Overview.StaleCount != 0 {
		t.Fatalf("expected 1 stale record removed, got %+v", cleanResp)
	}

	// 4. Harness plug endpoint plugs codex inside temp homeDir
	recPlug := doReq(h, http.MethodPost, "/api/harness/plug", tok, map[string]any{"harness": "codex"})
	if recPlug.Code != http.StatusOK {
		t.Fatalf("POST /api/harness/plug failed: %d %s", recPlug.Code, recPlug.Body.String())
	}
	if _, err := os.Stat(filepath.Join(baseDir, ".codex", "skills", "kitatlas", "SKILL.md")); err != nil {
		t.Fatalf("expected codex SKILL.md plugged: %v", err)
	}

	// 5. In-memory DispatchAPI works for /api/* and blocks non-API routes.
	status, raw, err := srv.DispatchAPI(context.Background(), http.MethodGet, "/api/state", nil)
	if err != nil || status != http.StatusOK || !strings.Contains(string(raw), `"overview"`) {
		t.Fatalf("DispatchAPI /api/state failed: status=%d err=%v", status, err)
	}
	if badStatus, _, badErr := srv.DispatchAPI(context.Background(), http.MethodGet, "/etc/passwd", nil); badErr == nil || badStatus != http.StatusBadRequest {
		t.Fatalf("DispatchAPI must reject non-/api/ path, got status=%d err=%v", badStatus, badErr)
	}
}

func TestOverviewStatsConsistencyAndByteDeduplication(t *testing.T) {
	srv, baseDir := newTestServer(t, false)
	h := srv.Handler()
	tok := srv.Token()

	sharedDir := filepath.Join(baseDir, "platform-tools")
	adbPath := filepath.Join(sharedDir, "adb.exe")
	sqlitePath := filepath.Join(sharedDir, "sqlite3.exe")
	_ = os.MkdirAll(sharedDir, 0o755)
	_ = os.WriteFile(adbPath, []byte("adb"), 0o644)
	_ = os.WriteFile(sqlitePath, []byte("sql"), 0o644)

	skillDir := filepath.Join(baseDir, ".agents", "skills", "demo")
	skillFile := filepath.Join(skillDir, "SKILL.md")
	_ = os.MkdirAll(skillDir, 0o755)
	_ = os.WriteFile(skillFile, []byte("# demo"), 0o644)

	ruleFile := filepath.Join(baseDir, "AGENTS.md")
	_ = os.WriteFile(ruleFile, []byte("# rules"), 0o644)

	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "local:app:adb", Name: "adb", Kind: model.KindApp, Source: "manual", Harness: "local", Path: adbPath, InstallRoot: sharedDir, Bytes: 1000, Enabled: true},
		{ID: "local:app:sqlite3", Name: "sqlite3", Kind: model.KindApp, Source: "auto", Harness: "local", Path: sqlitePath, InstallRoot: sharedDir, Bytes: 1000, Enabled: true},
		{ID: "antigravity:mcp:alpha", Name: "alpha", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: filepath.Join(baseDir, "mcp.json"), Bytes: 200, Enabled: true},
		{ID: "antigravity:skill:demo", Name: "demo", Kind: model.KindSkill, Source: "auto", Harness: "antigravity", Path: skillFile, Bytes: 300, Enabled: true},
		{ID: "antigravity:plugin:kit", Name: "kit", Kind: model.KindPlugin, Source: "auto", Harness: "antigravity", Path: filepath.Join(baseDir, "plugin.json"), Bytes: 400, Enabled: true},
		{ID: "codex:rule:agents", Name: "AGENTS.md", Kind: model.KindRule, Source: "auto", Harness: "codex", Path: ruleFile, Bytes: 100, Enabled: true},
	})

	rec := doReq(h, http.MethodGet, "/api/state", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d %s", rec.Code, rec.Body.String())
	}
	var st StatePayload
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	ov := st.Overview
	if ov.SoftwareCount != 2 || ov.ExtensionCount != 4 || ov.SoftwareCount+ov.ExtensionCount != len(st.Assets) {
		t.Fatalf("count mismatch: soft=%d ext=%d total=%d", ov.SoftwareCount, ov.ExtensionCount, len(st.Assets))
	}
	if ov.TotalDiskBytes != 2000 {
		t.Fatalf("expected deduplicated TotalDiskBytes=2000, got %d", ov.TotalDiskBytes)
	}
	var driveSum int64
	for _, d := range ov.DriveBreakdown {
		driveSum += d.Bytes
	}
	if len(ov.DriveBreakdown) > 0 && driveSum != ov.TotalDiskBytes {
		t.Fatalf("drive breakdown sum %d != TotalDiskBytes %d (%+v)", driveSum, ov.TotalDiskBytes, ov.DriveBreakdown)
	}
	if len(ov.CategoryBreakdown) != 5 {
		t.Fatalf("expected 5 categories, got %d (%+v)", len(ov.CategoryBreakdown), ov.CategoryBreakdown)
	}
	var softCat CategoryStat
	for _, c := range ov.CategoryBreakdown {
		if c.Key == "software" {
			softCat = c
		}
	}
	if softCat.Count != 2 || softCat.Bytes != 1000 {
		t.Fatalf("expected deduplicated software category count=2 bytes=1000, got %+v", softCat)
	}
}

func TestV05MCPToggleAndHistoryAPI(t *testing.T) {
	srv, baseDir := newTestServer(t, false)
	h := srv.Handler()
	tok := srv.Token()

	mcpPath := filepath.Join(baseDir, "mcp_config.json")
	_ = os.WriteFile(mcpPath, []byte(`{"mcpServers":{"demo":{"command":"npx","args":["-y","demo"]},"kitatlas":{"command":"kitatlas"}}}`), 0o644)
	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "antigravity:mcp:demo", Name: "demo", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: mcpPath, Enabled: true},
		{ID: "antigravity:mcp:kitatlas", Name: "kitatlas", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: mcpPath, Enabled: true},
	})

	// 1. Disable demo MCP via API
	recOff := doReq(h, http.MethodPost, "/api/mcp/toggle", tok, map[string]any{"id": "antigravity:mcp:demo", "enabled": false})
	if recOff.Code != http.StatusOK {
		t.Fatalf("POST /api/mcp/toggle disable failed: %d %s", recOff.Code, recOff.Body.String())
	}
	raw, _ := os.ReadFile(mcpPath)
	if !strings.Contains(string(raw), `"disabled": true`) {
		t.Fatalf("expected disabled:true in mcp_config.json, got:\n%s", string(raw))
	}

	// Re-seed snapshot (mock scanFn returns empty) and re-enable
	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "antigravity:mcp:demo", Name: "demo", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: mcpPath, Enabled: false},
		{ID: "antigravity:mcp:kitatlas", Name: "kitatlas", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: mcpPath, Enabled: true},
	})
	recOn := doReq(h, http.MethodPost, "/api/mcp/toggle", tok, map[string]any{"id": "antigravity:mcp:demo", "enabled": true})
	if recOn.Code != http.StatusOK {
		t.Fatalf("POST /api/mcp/toggle enable failed: %d %s", recOn.Code, recOn.Body.String())
	}

	// 2. Self-protection: disabling kitatlas MCP MUST return 400
	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "antigravity:mcp:kitatlas", Name: "kitatlas", Kind: model.KindMCP, Source: "auto", Harness: "antigravity", Path: mcpPath, Enabled: true},
	})
	recSelf := doReq(h, http.MethodPost, "/api/mcp/toggle", tok, map[string]any{"id": "antigravity:mcp:kitatlas", "enabled": false})
	if recSelf.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking self-disable of kitatlas MCP, got %d", recSelf.Code)
	}

	// 3. GET /api/history returns valid JSON array
	recHist := doReq(h, http.MethodGet, "/api/history", tok, nil)
	if recHist.Code != http.StatusOK || !strings.Contains(recHist.Body.String(), `"history"`) {
		t.Fatalf("GET /api/history failed: %d %s", recHist.Code, recHist.Body.String())
	}

	// 4. Update check & apply routes (offline mocked, zero network)
	srv.checkUpdateFn = func(ctx context.Context, opts updater.Options) (updater.CheckResult, error) {
		return updater.CheckResult{CurrentVersion: "0.5.0", LatestVersion: "0.5.1", HasUpdate: true, ReleaseURL: updater.ReleasesURL, Message: "发现新版本 v0.5.1"}, nil
	}
	srv.applyUpdateFn = func(ctx context.Context, opts updater.Options) (updater.ApplyResult, error) {
		return updater.ApplyResult{PreviousVersion: "0.5.0", NewVersion: "0.5.1", Updated: false, ReleaseURL: updater.ReleasesURL, Message: "mock ok"}, nil
	}
	recChk := doReq(h, http.MethodGet, "/api/update/check", tok, nil)
	if recChk.Code != http.StatusOK || !strings.Contains(recChk.Body.String(), `"has_update":true`) {
		t.Fatalf("GET /api/update/check failed: %d %s", recChk.Code, recChk.Body.String())
	}
	recApp := doReq(h, http.MethodPost, "/api/update/apply", tok, map[string]any{})
	if recApp.Code != http.StatusOK || !strings.Contains(recApp.Body.String(), `"ok":true`) {
		t.Fatalf("POST /api/update/apply failed: %d %s", recApp.Code, recApp.Body.String())
	}

	// 5. GET /api/state?if_rev=<rev> returns unchanged fast-path until registry changes on disk
	recS1 := doReq(h, http.MethodGet, "/api/state", tok, nil)
	var st1 StatePayload
	_ = json.Unmarshal(recS1.Body.Bytes(), &st1)
	if st1.StoreRevision == "" {
		t.Fatal("expected non-empty store_revision")
	}
	recSame := doReq(h, http.MethodGet, "/api/state?if_rev="+st1.StoreRevision, tok, nil)
	if recSame.Code != http.StatusOK || !strings.Contains(recSame.Body.String(), `"unchanged":true`) {
		t.Fatalf("expected unchanged fast-path, got %d %s", recSame.Code, recSame.Body.String())
	}
	_ = srv.store.UpsertManual(model.Asset{
		ID:      "local:app:newapp",
		Name:    "NewApp",
		Kind:    model.KindApp,
		Harness: "local",
		Path:    filepath.Join(baseDir, "newapp.exe"),
		Enabled: true,
	})
	recChanged := doReq(h, http.MethodGet, "/api/state?if_rev="+st1.StoreRevision, tok, nil)
	if recChanged.Code != http.StatusOK || strings.Contains(recChanged.Body.String(), `"unchanged":true`) || !strings.Contains(recChanged.Body.String(), `"NewApp"`) {
		t.Fatalf("expected fresh full state after registry mutation, got %d %s", recChanged.Code, recChanged.Body.String())
	}
	if !strings.Contains(recChanged.Body.String(), `"time_kind":"installed"`) {
		t.Fatalf("expected time_kind=installed for manual asset, got %s", recChanged.Body.String())
	}

	// 6. Verify 3s state micro-cache serves repeated GET /api/state consistently and invalidates on mutation.
	recCached := doReq(h, http.MethodGet, "/api/state", tok, nil)
	if recCached.Code != http.StatusOK || !strings.Contains(recCached.Body.String(), `"NewApp"`) {
		t.Fatalf("cached GET /api/state failed: %d", recCached.Code)
	}
	srv.invalidateStateCache()
	recFresh := doReq(h, http.MethodGet, "/api/state", tok, nil)
	if recFresh.Code != http.StatusOK || !strings.Contains(recFresh.Body.String(), `"NewApp"`) {
		t.Fatalf("fresh GET /api/state after invalidation failed: %d", recFresh.Code)
	}
}

func TestUninstallDoesNotBlockStateReadsAndRejectsConcurrentUninstall(t *testing.T) {
	srv, baseDir := newTestServer(t, false)
	h := srv.Handler()
	tok := srv.Token()

	appDir := filepath.Join(baseDir, "SlowApp")
	appExe := filepath.Join(appDir, "slow.exe")
	_ = os.MkdirAll(appDir, 0o755)
	_ = os.WriteFile(appExe, []byte("exe"), 0o644)
	_ = srv.store.UpsertManual(model.Asset{
		ID:            "local:app:slowapp",
		Name:          "SlowApp",
		Kind:          model.KindApp,
		Harness:       "local",
		Path:          appExe,
		InstallMethod: "zip-extract",
		Enabled:       true,
	})

	started := make(chan struct{})
	release := make(chan struct{})
	srv.trashFn = func(p string) error {
		close(started)
		<-release
		return os.RemoveAll(p)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- doReq(h, http.MethodPost, "/api/uninstall", tok, map[string]any{"id": "local:app:slowapp"})
	}()

	<-started

	// 1. Concurrent GET /api/state must return immediately without blocking on uninstall.
	stateDone := make(chan int, 1)
	go func() {
		rec := doReq(h, http.MethodGet, "/api/state", tok, nil)
		stateDone <- rec.Code
	}()
	select {
	case code := <-stateDone:
		if code != http.StatusOK {
			t.Fatalf("concurrent GET /api/state returned %d, want 200", code)
		}
	case <-time.After(500 * time.Millisecond):
		close(release)
		t.Fatal("GET /api/state was blocked while uninstall was running")
	}

	// 2. Concurrent second POST /api/uninstall must be rejected with 409 Conflict.
	recDup := doReq(h, http.MethodPost, "/api/uninstall", tok, map[string]any{"id": "local:app:slowapp"})
	if recDup.Code != http.StatusConflict {
		close(release)
		t.Fatalf("expected 409 Conflict for concurrent uninstall, got %d (%s)", recDup.Code, recDup.Body.String())
	}

	close(release)
	recFirst := <-done
	if recFirst.Code != http.StatusOK {
		t.Fatalf("first uninstall failed: %d %s", recFirst.Code, recFirst.Body.String())
	}
}

func TestConcurrentUpstreamApplyDoesNotBlockState(t *testing.T) {
	srv, _ := newTestServer(t, false)
	tok := srv.Token()
	h := srv.Handler()

	skillDir := filepath.Join(t.TempDir(), "pdf")
	_ = os.MkdirAll(skillDir, 0o755)
	skillFile := filepath.Join(skillDir, "SKILL.md")
	_ = os.WriteFile(skillFile, []byte("# pdf"), 0o644)

	asset := model.Asset{
		ID:      "antigravity:skill:pdf",
		Name:    "pdf",
		Kind:    model.KindSkill,
		Path:    skillFile,
		Enabled: true,
	}
	if err := srv.store.SaveSnapshot([]model.Asset{asset}); err != nil {
		t.Fatal(err)
	}

	// Seed cached upstream update info.
	seedCache := &upstream.UpdateCache{
		SchemaVersion: upstream.CacheSchemaVersion,
		Items: map[string]upstream.UpdateInfo{
			asset.ID: {
				AssetID:      asset.ID,
				AssetName:    asset.Name,
				Provider:     upstream.ProviderSkillLock,
				CurrentRef:   "11111111",
				LatestRef:    "22222222",
				HasUpdate:    true,
				CanAutoApply: true,
			},
		},
	}
	raw, _ := json.Marshal(seedCache)
	_ = os.WriteFile(upstream.CachePath(srv.store.HomeDir), raw, 0o644)

	started := make(chan struct{})
	release := make(chan struct{})
	srv.upstreamApplyFn = func(ctx context.Context, opts upstream.CheckOptions, a model.Asset, info upstream.UpdateInfo) (upstream.ApplyResult, error) {
		close(started)
		<-release
		return upstream.ApplyResult{AssetID: a.ID, AssetName: a.Name, Updated: true, Message: "updated"}, nil
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- doReq(h, http.MethodPost, "/api/updates/apply", tok, map[string]any{"id": asset.ID})
	}()
	<-started

	// 1. Concurrent GET /api/state must not block while asset update runs.
	stateDone := make(chan int, 1)
	go func() {
		rec := doReq(h, http.MethodGet, "/api/state", tok, nil)
		stateDone <- rec.Code
	}()
	select {
	case code := <-stateDone:
		if code != http.StatusOK {
			t.Fatalf("concurrent GET /api/state returned %d, want 200", code)
		}
	case <-time.After(500 * time.Millisecond):
		close(release)
		t.Fatal("GET /api/state was blocked while upstream update was running")
	}

	// 2. Concurrent second update OR uninstall of the same asset must return 409 Conflict.
	recDup := doReq(h, http.MethodPost, "/api/updates/apply", tok, map[string]any{"id": asset.ID})
	if recDup.Code != http.StatusConflict {
		close(release)
		t.Fatalf("expected 409 Conflict for concurrent asset update, got %d", recDup.Code)
	}
	recUn := doReq(h, http.MethodPost, "/api/uninstall", tok, map[string]any{"id": asset.ID, "selected_ids": []string{"files"}})
	if recUn.Code != http.StatusConflict {
		close(release)
		t.Fatalf("expected 409 Conflict for uninstall during active update, got %d", recUn.Code)
	}

	close(release)
	if recFirst := <-done; recFirst.Code != http.StatusOK {
		t.Fatalf("first apply failed: %d %s", recFirst.Code, recFirst.Body.String())
	}
}

func TestConfigAutoUpdateAndBatchDisableIdleMCP(t *testing.T) {
	srv, _ := newTestServer(t, false)
	tok := srv.Token()
	h := srv.Handler()

	// 1. Toggle auto_check_updates & idle_threshold_days via POST /api/config.
	recCfg := doReq(h, http.MethodPost, "/api/config", tok, map[string]any{
		"auto_check_updates":  true,
		"idle_threshold_days": 14,
	})
	if recCfg.Code != http.StatusOK {
		t.Fatalf("POST /api/config failed: %d %s", recCfg.Code, recCfg.Body.String())
	}
	cfg, err := srv.store.LoadConfig()
	if err != nil || !cfg.AutoCheckUpdates || cfg.IdleThresholdDays != 14 {
		t.Fatalf("config not persisted as expected: %+v err=%v", cfg, err)
	}

	// 2. Batch disable idle MCP in-place while preserving secrets in original JSON.
	mcpFile := filepath.Join(t.TempDir(), "mcp_config.json")
	mcpJSON := `{"mcpServers":{"unused_srv":{"command":"npx","args":["-y","demo"],"env":{"API_KEY":"secret-stay-local"}}}}`
	if err := os.WriteFile(mcpFile, []byte(mcpJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	idleMCP := model.Asset{
		ID:              "antigravity:mcp:unused_srv",
		Name:            "unused_srv",
		Kind:            model.KindMCP,
		Path:            mcpFile,
		Enabled:         true,
		EstimatedTokens: 500,
	}
	if err := srv.store.SaveSnapshot([]model.Asset{idleMCP}); err != nil {
		t.Fatal(err)
	}

	recDis := doReq(h, http.MethodPost, "/api/mcp/disable-idle", tok, map[string]any{
		"ids": []string{idleMCP.ID},
	})
	if recDis.Code != http.StatusOK {
		t.Fatalf("POST /api/mcp/disable-idle failed: %d %s", recDis.Code, recDis.Body.String())
	}
	updated, _ := os.ReadFile(mcpFile)
	if !strings.Contains(string(updated), `"disabled": true`) || !strings.Contains(string(updated), `"secret-stay-local"`) {
		t.Fatalf("expected in-place disabled:true with untouched secret, got: %s", string(updated))
	}
	if _, err := os.Stat(mcpFile + ".kitatlas.bak"); err != nil {
		t.Fatalf("expected .kitatlas.bak backup to exist: %v", err)
	}

	// 3. New progress & clear-backups endpoints require auth and return 200 with token.
	if rec := doReq(h, http.MethodGet, "/api/updates/progress?id=test", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token on /api/updates/progress, got %d", rec.Code)
	}
	if rec := doReq(h, http.MethodGet, "/api/updates/progress?id=test", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/updates/progress, got %d", rec.Code)
	}
	if rec := doReq(h, http.MethodPost, "/api/updates/backups/clear", "", map[string]any{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token on /api/updates/backups/clear, got %d", rec.Code)
	}
	if rec := doReq(h, http.MethodPost, "/api/updates/backups/clear", tok, map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/updates/backups/clear, got %d", rec.Code)
	}
}

func TestHandleStateIfRevBreaksDeadlockAndRefreshesLiveUsage(t *testing.T) {
	storeHome := t.TempDir()
	fakeUserHome := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(fakeUserHome, ".gemini", "antigravity"))

	srv, err := NewServer(Options{
		StoreHome:      storeHome,
		Version:        "0.6.1-test",
		SkipAutoScan:   true,
		SkipLiveProbes: false,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.homeDir = fakeUserHome

	goAsset := model.Asset{
		ID:      "local:runtime:go",
		Name:    "Go",
		Kind:    model.KindRuntime,
		Source:  "auto",
		Harness: "local",
		Path:    filepath.Join(fakeUserHome, "go"),
		Usage:   "go version",
		Enabled: true,
	}
	if err := srv.store.SaveSnapshot([]model.Asset{goAsset}); err != nil {
		t.Fatal(err)
	}

	logDir := filepath.Join(fakeUserHome, ".gemini", "antigravity", "brain", "conv-live-sync", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "transcript.jsonl")
	if err := os.WriteFile(logPath, []byte(
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-14T10:00:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test ./...\""}}]}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	tok := srv.Token()
	h := srv.Handler()

	// 1. Initial GET /api/state triggers historical backfill within the bounded wait window.
	rec1 := doReq(h, http.MethodGet, "/api/state?touch_usage=1", tok, nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d %s", rec1.Code, rec1.Body.String())
	}
	var st1 StatePayload
	if err := json.Unmarshal(rec1.Body.Bytes(), &st1); err != nil {
		t.Fatal(err)
	}
	if len(st1.Assets) != 1 || st1.Assets[0].UsageStats == nil || st1.Assets[0].UsageStats.CallCount != 1 {
		t.Fatalf("expected initial live backfill call_count=1, got %+v", st1.Assets)
	}

	// 2. Append a new tool call in the background while polling with ?if_rev=<prev>&touch_usage=1.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"PLANNER_RESPONSE","created_at":"2026-12-14T10:05:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go build ./cmd/kitatlas\""}}]}` + "\n")
	_ = f.Close()

	rec2 := doReq(h, http.MethodGet, "/api/state?if_rev="+url.QueryEscape(st1.StoreRevision)+"&touch_usage=1", tok, nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/state?if_rev failed: %d %s", rec2.Code, rec2.Body.String())
	}
	var st2 StatePayload
	if err := json.Unmarshal(rec2.Body.Bytes(), &st2); err != nil {
		t.Fatal(err)
	}
	if len(st2.Assets) != 1 || st2.Assets[0].UsageStats == nil || st2.Assets[0].UsageStats.CallCount != 2 {
		t.Fatalf("expected live incremental update to break if_rev deadlock and report call_count=2, got body=%s", rec2.Body.String())
	}
}

func TestWarmupOnFreshStoreScansAssetsBeforeUsageBackfill(t *testing.T) {
	storeHome := t.TempDir()
	fakeUserHome := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(fakeUserHome, ".gemini", "antigravity"))

	logDir := filepath.Join(fakeUserHome, ".gemini", "antigravity", "brain", "conv-fresh-mac", ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-14T10:00:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go vet ./...\""}}]}`+"\n",
	), 0o644)

	srv, err := NewServer(Options{
		StoreHome:      storeHome,
		Version:        "0.6.1-test",
		SkipAutoScan:   false,
		SkipLiveProbes: false,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.homeDir = fakeUserHome
	srv.scanFn = func(_ context.Context, _ scanner.Options) (scanner.Result, error) {
		return scanner.Result{
			Assets: []model.Asset{
				{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: "/opt/homebrew/bin/go", Enabled: true},
			},
		}, nil
	}

	// Warmup on a brand-new empty store must scan assets first, then backfill usage cleanly.
	srv.Warmup(context.Background())

	rec := doReq(srv.Handler(), http.MethodGet, "/api/state?touch_usage=1", srv.Token(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state after Warmup failed: %d %s", rec.Code, rec.Body.String())
	}
	var st StatePayload
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Assets) != 1 || st.Assets[0].UsageStats == nil || st.Assets[0].UsageStats.CallCount != 1 {
		t.Fatalf("expected Warmup on fresh store to scan assets and backfill call_count=1, got %+v", st.Assets)
	}
}

func TestHarnessPlugAndUnplugLifecycle(t *testing.T) {
	srv, _ := newTestServer(t, false)
	tok := srv.Token()
	fakeHome := t.TempDir()
	srv.homeDir = fakeHome
	t.Setenv("CODEX_HOME", "")
	h := srv.Handler()

	// 0. Skill-only directories (e.g. from `npx skills add -g`) must NOT trigger false Detected=true in /api/state.
	for _, rel := range []string{
		filepath.Join(".claude", "skills", "demo", "SKILL.md"),
		filepath.Join(".codex", "skills", "demo", "SKILL.md"),
		filepath.Join(".cursor", "skills", "demo", "SKILL.md"),
	} {
		p := filepath.Join(fakeHome, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recInit := doReq(h, http.MethodGet, "/api/state", tok, nil)
	if recInit.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", recInit.Code)
	}
	var initState StatePayload
	if err := json.Unmarshal(recInit.Body.Bytes(), &initState); err != nil {
		t.Fatal(err)
	}
	for _, ps := range initState.PlugStatus {
		if (ps.Harness == "claude" || ps.Harness == "codex" || ps.Harness == "cursor") && (ps.Detected || ps.Plugged) {
			t.Fatalf("skill-only dir must not mark %s detected in /api/state: %+v", ps.Harness, ps)
		}
	}

	// 1. Plug Cursor into isolated fakeHome.
	recPlug := doReq(h, http.MethodPost, "/api/harness/plug", tok, map[string]any{"harness": "cursor"})
	if recPlug.Code != http.StatusOK {
		t.Fatalf("POST /api/harness/plug failed: %d %s", recPlug.Code, recPlug.Body.String())
	}
	skillPath := filepath.Join(fakeHome, ".cursor", "skills", "kitatlas", "SKILL.md")
	if _, err := os.Stat(skillPath); err != nil {
		t.Fatalf("expected cursor SKILL.md after plug: %v", err)
	}
	var plugResp struct {
		OK    bool         `json:"ok"`
		State StatePayload `json:"state"`
	}
	if err := json.Unmarshal(recPlug.Body.Bytes(), &plugResp); err != nil {
		t.Fatal(err)
	}
	findCursorPlugged := func(st StatePayload) bool {
		for _, p := range st.PlugStatus {
			if p.Harness == "cursor" {
				return p.Plugged
			}
		}
		return false
	}
	if !findCursorPlugged(plugResp.State) {
		t.Fatalf("expected cursor plugged=true after plug")
	}

	// 2. Unplug Cursor via POST /api/harness/unplug and verify clean removal.
	recUnplug := doReq(h, http.MethodPost, "/api/harness/unplug", tok, map[string]any{"harness": "cursor"})
	if recUnplug.Code != http.StatusOK {
		t.Fatalf("POST /api/harness/unplug failed: %d %s", recUnplug.Code, recUnplug.Body.String())
	}
	if _, err := os.Stat(skillPath); !os.IsNotExist(err) {
		t.Fatalf("expected cursor SKILL.md removed after unplug, err=%v", err)
	}
	var unplugResp struct {
		OK    bool         `json:"ok"`
		State StatePayload `json:"state"`
	}
	if err := json.Unmarshal(recUnplug.Body.Bytes(), &unplugResp); err != nil {
		t.Fatal(err)
	}
	if findCursorPlugged(unplugResp.State) {
		t.Fatalf("expected cursor plugged=false after unplug")
	}
}

func TestConfigWatchDirExpandsTildeAndRejectsMissingDir(t *testing.T) {
	srv, _ := newTestServer(t, false)
	tok := srv.Token()
	fakeHome := t.TempDir()
	srv.homeDir = fakeHome
	h := srv.Handler()

	// 1. Non-existent directory must be rejected with 400.
	recBad := doReq(h, http.MethodPost, "/api/config", tok, map[string]any{
		"watch_dirs": []map[string]any{
			{"path": filepath.Join(fakeHome, "does-not-exist"), "kind": "app", "max_depth": 2},
		},
	})
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-existent watch dir, got %d %s", recBad.Code, recBad.Body.String())
	}

	// 2. Existing ~/MyTools expands ~ and deduplicates cleanly.
	myTools := filepath.Join(fakeHome, "MyTools")
	if err := os.MkdirAll(myTools, 0o755); err != nil {
		t.Fatal(err)
	}
	recOK := doReq(h, http.MethodPost, "/api/config", tok, map[string]any{
		"watch_dirs": []map[string]any{
			{"path": "~/MyTools", "kind": "app", "max_depth": 2},
			{"path": myTools, "kind": "app", "max_depth": 2},
		},
	})
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for ~/MyTools, got %d %s", recOK.Code, recOK.Body.String())
	}
	cfg, err := srv.store.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.WatchDirs) != 1 || filepath.Clean(cfg.WatchDirs[0].Path) != filepath.Clean(myTools) {
		t.Fatalf("expected single expanded watch dir %q, got %+v", myTools, cfg.WatchDirs)
	}
}

func TestStateIncludesPlatformField(t *testing.T) {
	srv, _ := newTestServer(t, false)
	tok := srv.Token()
	rec := doReq(srv.Handler(), http.MethodGet, "/api/state", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", rec.Code)
	}
	var st StatePayload
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Platform != runtime.GOOS {
		t.Fatalf("expected platform=%q, got %q", runtime.GOOS, st.Platform)
	}
}

func TestStateAssetUsageCommandNotShadowedByUsageStats(t *testing.T) {
	srv, _ := newTestServer(t, false)
	tok := srv.Token()
	if err := srv.store.SaveSnapshot([]model.Asset{
		{
			ID:      "local:runtime:java",
			Name:    "Java 17",
			Kind:    model.KindRuntime,
			Path:    `D:\jdk17\jdk-17.0.12`,
			Usage:   `JAVA_HOME=D:\jdk17\jdk-17.0.12 | java -version`,
			Notes:   "Fixed local JDK 17 runtime",
			Enabled: true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	rec := doReq(srv.Handler(), http.MethodGet, "/api/state", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", rec.Code)
	}
	var raw struct {
		Assets []map[string]any `json:"assets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Assets) != 1 {
		t.Fatalf("expected 1 asset, got %d", len(raw.Assets))
	}
	usageVal, ok := raw.Assets[0]["usage"].(string)
	if !ok || usageVal != `JAVA_HOME=D:\jdk17\jdk-17.0.12 | java -version` {
		t.Fatalf("asset.usage must remain a string command (never shadowed by object), got %T %#v", raw.Assets[0]["usage"], raw.Assets[0]["usage"])
	}
	if _, ok := raw.Assets[0]["usage_stats"].(map[string]any); !ok {
		t.Fatalf("expected usage_stats object on asset JSON, got %#v", raw.Assets[0]["usage_stats"])
	}
}

func TestUpstreamIgnoreAndRestoreLifecycle(t *testing.T) {
	srv, _ := newTestServer(t, false)
	tok := srv.Token()
	h := srv.Handler()

	asset := model.Asset{
		ID:      "antigravity:skill:demo",
		Name:    "demo",
		Kind:    model.KindSkill,
		Path:    filepath.Join(t.TempDir(), "SKILL.md"),
		Enabled: true,
	}
	if err := srv.store.SaveSnapshot([]model.Asset{asset}); err != nil {
		t.Fatal(err)
	}
	// Seed cached upstream update directly in updates_cache.json.
	cacheJSON := `{"schema_version":1,"last_checked_at":"2026-12-14T10:00:00Z","items":{"antigravity:skill:demo":{"asset_id":"antigravity:skill:demo","asset_name":"demo","provider":"skill-lock","current_ref":"aaa1111","latest_ref":"bbb2222","has_update":true}}}`
	if err := os.WriteFile(upstream.CachePath(srv.store.HomeDir), []byte(cacheJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Ignore update -> ignored=true, has_update=false.
	rec1 := doReq(h, http.MethodPost, "/api/updates/ignore", tok, map[string]any{"id": asset.ID, "ignore": true})
	if rec1.Code != http.StatusOK {
		t.Fatalf("ignore=true failed: %d %s", rec1.Code, rec1.Body.String())
	}
	var resp1 struct {
		State StatePayload `json:"state"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	u1 := resp1.State.Assets[0].Update
	if u1 == nil || !u1.Ignored || u1.HasUpdate {
		t.Fatalf("expected ignored=true & has_update=false after ignore, got %+v", u1)
	}

	// 2. Restore update -> ignored=false, has_update=true.
	rec2 := doReq(h, http.MethodPost, "/api/updates/ignore", tok, map[string]any{"id": asset.ID, "ignore": false})
	if rec2.Code != http.StatusOK {
		t.Fatalf("ignore=false failed: %d %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		State StatePayload `json:"state"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	u2 := resp2.State.Assets[0].Update
	if u2 == nil || u2.Ignored || !u2.HasUpdate {
		t.Fatalf("expected ignored=false & has_update=true after restore, got %+v", u2)
	}
}

func TestDeleteAssetAndCleanupStaleAcrossManualAndAutoRecords(t *testing.T) {
	srv, baseDir := newTestServer(t, false)
	tok := srv.Token()
	h := srv.Handler()

	liveManualFile := filepath.Join(baseDir, "live-tool.exe")
	liveAutoFile := filepath.Join(baseDir, "live-go.exe")
	if err := os.WriteFile(liveManualFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveAutoFile, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}

	_ = srv.store.UpsertManual(model.Asset{
		ID:      "local:app:live-manual",
		Name:    "LiveManual",
		Kind:    model.KindApp,
		Harness: "local",
		Path:    liveManualFile,
		Enabled: true,
	})
	_ = srv.store.UpsertManual(model.Asset{
		ID:      "local:app:setuphost",
		Name:    "SetupHost",
		Kind:    model.KindApp,
		Harness: "local",
		Path:    "SetupHost",
		Enabled: true,
	})
	_ = srv.store.UpsertManual(model.Asset{
		ID:      "local:app:empty-path",
		Name:    "EmptyPath",
		Kind:    model.KindApp,
		Harness: "local",
		Path:    "",
		Enabled: true,
	})
	_ = srv.store.SaveSnapshot([]model.Asset{
		{ID: "local:runtime:python", Name: "Python", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: filepath.Join(baseDir, "missing", "python.exe"), Enabled: true},
		{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: liveAutoFile, Enabled: true},
	})
	srv.scanFn = func(_ context.Context, _ scanner.Options) (scanner.Result, error) {
		return scanner.Result{
			Assets: []model.Asset{
				{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: liveAutoFile, Enabled: true},
			},
		}, nil
	}

	// 1. State reports all 3 missing_path items (2 manual + 1 auto) and accurate CanRemoveRecord flags.
	recState := doReq(h, http.MethodGet, "/api/state", tok, nil)
	if recState.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", recState.Code)
	}
	var st StatePayload
	if err := json.Unmarshal(recState.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Overview.StaleCount != 3 {
		t.Fatalf("expected StaleCount=3 (2 manual + 1 auto), got %d (ids=%v)", st.Overview.StaleCount, st.Overview.StaleIDs)
	}
	byID := make(map[string]AssetView, len(st.Assets))
	for _, av := range st.Assets {
		byID[av.ID] = av
	}
	if !byID["local:app:setuphost"].CanRemoveRecord || !byID["local:runtime:python"].CanRemoveRecord || !byID["local:app:live-manual"].CanRemoveRecord {
		t.Fatalf("expected CanRemoveRecord=true for stale manual, stale auto, and live manual: %+v", byID)
	}
	if byID["local:runtime:go"].CanRemoveRecord {
		t.Fatalf("expected CanRemoveRecord=false for live auto runtime")
	}

	// 2. DELETE stale auto entry via DispatchAPI (MCP App bridge path) succeeds.
	status, rawDel, err := srv.DispatchAPI(context.Background(), http.MethodDelete, "/api/assets?id="+url.QueryEscape("local:runtime:python"), nil)
	if err != nil || status != http.StatusOK || !strings.Contains(string(rawDel), `"removed_id":"local:runtime:python"`) {
		t.Fatalf("DispatchAPI DELETE stale auto failed: status=%d err=%v body=%s", status, err, string(rawDel))
	}

	// 3. DELETE live auto entry MUST be rejected with 400.
	recLiveAuto := doReq(h, http.MethodDelete, "/api/assets?id=local:runtime:go", tok, nil)
	if recLiveAuto.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting live auto record deletion, got %d %s", recLiveAuto.Code, recLiveAuto.Body.String())
	}

	// 4. DELETE live manual entry removes record WITHOUT deleting local file.
	recLiveMan := doReq(h, http.MethodDelete, "/api/assets?id=local:app:live-manual", tok, nil)
	if recLiveMan.Code != http.StatusOK {
		t.Fatalf("DELETE live manual record failed: %d %s", recLiveMan.Code, recLiveMan.Body.String())
	}
	if _, err := os.Stat(liveManualFile); err != nil {
		t.Fatalf("DELETE /api/assets must NOT delete local file on disk: %v", err)
	}

	// 5. POST /api/cleanup/stale cleans remaining stale records including empty-path & bare-name entries.
	recClean := doReq(h, http.MethodPost, "/api/cleanup/stale", tok, map[string]any{})
	if recClean.Code != http.StatusOK {
		t.Fatalf("POST /api/cleanup/stale failed: %d %s", recClean.Code, recClean.Body.String())
	}
	var cleanResp struct {
		Removed int          `json:"removed"`
		State   StatePayload `json:"state"`
	}
	if err := json.Unmarshal(recClean.Body.Bytes(), &cleanResp); err != nil {
		t.Fatal(err)
	}
	if cleanResp.Removed != 2 || cleanResp.State.Overview.StaleCount != 0 {
		t.Fatalf("expected 2 remaining stale records cleaned and StaleCount=0, got %+v", cleanResp)
	}
}

func TestV070SyncBundleHealAndAssetEditLifecycle(t *testing.T) {
	srv, baseDir := newTestServer(t, false)
	tok := srv.Token()
	h := srv.Handler()

	// 1. Seed Antigravity skill + MCP in isolated srv.homeDir and test /api/sync/preview & /api/sync/apply (AGY -> Codex).
	agySkillDir := filepath.Join(srv.homeDir, ".agents", "skills", "pdf")
	if err := os.MkdirAll(agySkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(agySkillDir, "SKILL.md"), []byte("---\nname: pdf\ndescription: PDF tools\n---\n"), 0o644)
	agyMCPPath := filepath.Join(srv.homeDir, ".gemini", "config", "mcp_config.json")
	_ = os.MkdirAll(filepath.Dir(agyMCPPath), 0o755)
	_ = os.WriteFile(agyMCPPath, []byte(`{"mcpServers":{"github":{"command":"npx","args":["-y","@modelcontextprotocol/server-github"],"env":{"GITHUB_TOKEN":"ghp_secretTokenValue1234567890abcdef12"}}}}`), 0o600)

	// Verify MCP App DispatchAPI works for query-string preview AND never leaks raw secret.
	code, prevBody, err := srv.DispatchAPI(context.Background(), http.MethodGet, "/api/sync/preview?from=antigravity&to=codex", nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("DispatchAPI /api/sync/preview failed: code=%d err=%v body=%s", code, err, string(prevBody))
	}
	if strings.Contains(string(prevBody), "ghp_secretTokenValue") {
		t.Fatalf("preview leaked secret: %s", string(prevBody))
	}

	recSync := doReq(h, http.MethodPost, "/api/sync/apply", tok, map[string]any{
		"from_harness": "antigravity",
		"to_harness":   "codex",
		"skill_names":  []string{"pdf"},
		"mcp_names":    []string{"github"},
	})
	if recSync.Code != http.StatusOK {
		t.Fatalf("POST /api/sync/apply failed: %d %s", recSync.Code, recSync.Body.String())
	}
	if strings.Contains(recSync.Body.String(), "ghp_secretTokenValue") {
		t.Fatalf("/api/sync/apply response leaked secret")
	}
	if _, err := os.Stat(filepath.Join(srv.homeDir, ".codex", "skills", "pdf", "SKILL.md")); err != nil {
		t.Fatalf("expected synced skill in codex: %v", err)
	}
	if codexRaw, err := os.ReadFile(filepath.Join(srv.homeDir, ".codex", "config.toml")); err != nil || !strings.Contains(string(codexRaw), "ghp_secretTokenValue1234567890abcdef12") {
		t.Fatalf("expected local pass-through token in codex config.toml, err=%v raw=%s", err, string(codexRaw))
	}

	// 2. Test Asset Upsert with InstallRoot & InstallCmd (and secret redaction flag).
	appRoot := filepath.Join(baseDir, "MyTool")
	appExe := filepath.Join(appRoot, "mytool.exe")
	_ = os.MkdirAll(appRoot, 0o755)
	_ = os.WriteFile(appExe, []byte("bin"), 0o644)

	recUpsert := doReq(h, http.MethodPost, "/api/assets", tok, map[string]any{
		"name":           "FFmpeg",
		"kind":           "app",
		"path":           appExe,
		"install_root":   appRoot,
		"install_cmd":    "winget install --id Gyan.FFmpeg --token=sk-proj-secret1234567890abcdef",
		"install_method": "winget",
		"summary":        "Video converter",
	})
	if recUpsert.Code != http.StatusOK {
		t.Fatalf("POST /api/assets failed: %d %s", recUpsert.Code, recUpsert.Body.String())
	}
	var upResp struct {
		OK       bool        `json:"ok"`
		Redacted bool        `json:"redacted"`
		Asset    model.Asset `json:"asset"`
	}
	_ = json.Unmarshal(recUpsert.Body.Bytes(), &upResp)
	if !upResp.Redacted || upResp.Asset.InstallRoot != appRoot || strings.Contains(upResp.Asset.InstallCmd, "sk-proj-") {
		t.Fatalf("expected InstallRoot preserved and InstallCmd redacted: %+v", upResp)
	}

	// 3. Test Bundle Export -> Diff -> Apply (mocked exec).
	recExp := doReq(h, http.MethodPost, "/api/bundle/export", tok, map[string]any{
		"only_enabled":     true,
		"include_software": true,
		"include_skills":   true,
		"include_mcps":     true,
	})
	if recExp.Code != http.StatusOK {
		t.Fatalf("POST /api/bundle/export failed: %d %s", recExp.Code, recExp.Body.String())
	}
	var expResp struct {
		YAML string `json:"yaml"`
	}
	_ = json.Unmarshal(recExp.Body.Bytes(), &expResp)
	if !strings.Contains(expResp.YAML, "schema_version: 1") || strings.Contains(expResp.YAML, "sk-proj-") {
		t.Fatalf("unexpected exported bundle YAML:\n%s", expResp.YAML)
	}

	// Diff a synthetic bundle targeting Cursor MCP placeholder.
	synthBundle := "schema_version: 1\nsource_os: windows\nmcps:\n  - name: context7\n    transport: stdio\n    command: npx\n    args: ['-y', '@upstash/context7-mcp']\n    env_keys: ['CONTEXT7_API_KEY']\n"
	recDiff := doReq(h, http.MethodPost, "/api/bundle/diff", tok, map[string]any{
		"yaml":           synthBundle,
		"target_harness": "cursor",
	})
	if recDiff.Code != http.StatusOK || !strings.Contains(recDiff.Body.String(), `"installable":1`) {
		t.Fatalf("POST /api/bundle/diff unexpected: %d %s", recDiff.Code, recDiff.Body.String())
	}

	recApply := doReq(h, http.MethodPost, "/api/bundle/apply", tok, map[string]any{
		"yaml":           synthBundle,
		"selected_ids":   []string{"mcp:context7"},
		"target_harness": "cursor",
	})
	if recApply.Code != http.StatusOK || !strings.Contains(recApply.Body.String(), `"applied":1`) {
		t.Fatalf("POST /api/bundle/apply failed: %d %s", recApply.Code, recApply.Body.String())
	}
	if curRaw, err := os.ReadFile(filepath.Join(srv.homeDir, ".cursor", "mcp.json")); err != nil || !strings.Contains(string(curRaw), "<SET_CONTEXT7_API_KEY>") {
		t.Fatalf("expected cursor mcp.json placeholder written, err=%v raw=%s", err, string(curRaw))
	}

	// 4. Test Path Drift Self-Healing: /api/heal/candidates -> /api/heal/apply.
	driftBase := filepath.Join(baseDir, "Drive")
	oldDrive := filepath.Join(driftBase, "134.0.1.0", "GoogleDriveFS.exe")
	newDrive := filepath.Join(driftBase, "135.0.1.0", "GoogleDriveFS.exe")
	_ = os.MkdirAll(filepath.Dir(newDrive), 0o755)
	_ = os.WriteFile(newDrive, []byte("exe"), 0o644)
	_ = srv.store.UpsertManual(model.Asset{
		ID:          "local:app:gdrive",
		Name:        "Google Drive",
		Kind:        model.KindApp,
		Source:      "manual",
		Harness:     "local",
		Path:        oldDrive,
		InstallRoot: filepath.Join(driftBase, "134.0.1.0"),
		Enabled:     true,
	})

	recCand := doReq(h, http.MethodGet, "/api/heal/candidates", tok, nil)
	if recCand.Code != http.StatusOK {
		t.Fatalf("GET /api/heal/candidates failed: %d %s", recCand.Code, recCand.Body.String())
	}
	var candResp struct {
		Candidates []struct {
			AssetID        string `json:"asset_id"`
			NewPath        string `json:"new_path"`
			NewInstallRoot string `json:"new_install_root"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal(recCand.Body.Bytes(), &candResp)
	if len(candResp.Candidates) != 1 || candResp.Candidates[0].NewPath != newDrive {
		t.Fatalf("expected 1 heal candidate pointing to %s, got %+v", newDrive, candResp)
	}

	recHeal := doReq(h, http.MethodPost, "/api/heal/apply", tok, map[string]any{
		"asset_id":         "local:app:gdrive",
		"new_path":         candResp.Candidates[0].NewPath,
		"new_install_root": candResp.Candidates[0].NewInstallRoot,
	})
	if recHeal.Code != http.StatusOK || !strings.Contains(recHeal.Body.String(), `"stale_count":0`) {
		t.Fatalf("POST /api/heal/apply failed: %d %s", recHeal.Code, recHeal.Body.String())
	}
}
