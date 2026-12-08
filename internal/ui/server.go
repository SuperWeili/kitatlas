package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/uninstaller"
)

//go:embed index.html
var indexHTML []byte

const maxRequestBodyBytes = 1 << 20 // 1 MiB

// Options configures the local-only KitAtlas UI HTTP server (standalone browser or Antigravity sidecar).
type Options struct {
	StoreHome    string
	Version      string
	Port         int    // 0 selects an ephemeral free port on 127.0.0.1.
	Token        string // Required in SidecarMode; auto-generated via crypto/rand if empty in browser mode.
	SidecarMode  bool
	WorkspaceDir string
	NoOpen       bool
	SkipAutoScan bool // Useful in unit tests to avoid live machine scans.
	Stdout       io.Writer
	Stderr       io.Writer
}

// AssetView extends model.Asset with precomputed one-click uninstall capability metadata for the UI.
type AssetView struct {
	model.Asset
	CanUninstall    bool   `json:"can_uninstall"`
	UninstallAction string `json:"uninstall_action,omitempty"`
	BlockReason     string `json:"block_reason,omitempty"`
	BlockReasonEN   string `json:"block_reason_en,omitempty"`
}

// Server serves the embedded zero-dependency KitAtlas dashboard and authenticated local REST API.
type Server struct {
	opts      Options
	store     *store.Store
	token     string
	preloadJS []byte
	mu        sync.Mutex
	revealFn  func(string) error
	scanFn    func(ctx context.Context, opts scanner.Options) (scanner.Result, error)
	trashFn   func(string) error
	execFn    func(ctx context.Context, name string, args ...string) ([]byte, error)
	homeDir   string
}

// StatePayload is the unified initial/refreshed state snapshot returned by GET /api/state and mutations.
type StatePayload struct {
	Version           string              `json:"version"`
	StoreHome         string              `json:"store_home"`
	WorkspaceDir      string              `json:"workspace_dir,omitempty"`
	SidecarMode       bool                `json:"sidecar_mode"`
	SnapshotUpdatedAt string              `json:"snapshot_updated_at,omitempty"`
	Harnesses         []string            `json:"harnesses"`
	Assets            []AssetView         `json:"assets"`
	Audit             engine.AuditReport  `json:"audit"`
	Doctor            engine.DoctorReport `json:"doctor"`
	Config            model.Config        `json:"config"`
}

// NewServer validates options, opens the store, and initializes the local UI server.
func NewServer(opts Options) (*Server, error) {
	st, err := store.Open(opts.StoreHome)
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(opts.Token)
	if opts.SidecarMode {
		if tok == "" {
			return nil, fmt.Errorf("sidecar mode requires ANTIGRAVITY_SIDECAR_UI_TOKEN")
		}
	} else if tok == "" {
		tok, err = generateToken()
		if err != nil {
			return nil, fmt.Errorf("generate session token: %w", err)
		}
	}
	if strings.TrimSpace(opts.Version) == "" {
		opts.Version = "0.3.1"
	}
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}

	var preload []byte
	if opts.SidecarMode {
		preload = loadPreloadJS()
	}
	homeDir, _ := os.UserHomeDir()

	return &Server{
		opts:      opts,
		store:     st,
		token:     tok,
		preloadJS: preload,
		homeDir:   homeDir,
		revealFn:  RevealInFileManager,
		scanFn: func(ctx context.Context, sopts scanner.Options) (scanner.Result, error) {
			return scanner.RunAll(ctx, sopts, scanner.DefaultScanners())
		},
	}, nil
}

// Token returns the active authentication token (for browser URL launch or testing).
func (s *Server) Token() string { return s.token }

// Handler builds the hardened http.Handler with Host, Origin, and constant-time Token enforcement.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/preload.js", s.handlePreload)
	mux.HandleFunc("/api/state", s.requireAuth(s.handleState))
	mux.HandleFunc("/api/scan", s.requireAuth(s.handleScan))
	mux.HandleFunc("/api/assets", s.requireAuth(s.handleAssets))
	mux.HandleFunc("/api/open-dir", s.requireAuth(s.handleOpenDir))
	mux.HandleFunc("/api/uninstall/plan", s.requireAuth(s.handleUninstallPlan))
	mux.HandleFunc("/api/uninstall", s.requireAuth(s.handleUninstall))
	mux.HandleFunc("/api/config", s.requireAuth(s.handleConfig))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")

		if !isLocalHostHeader(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden host"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !isAllowedOrigin(r.Header.Get("Origin")) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

// ListenAndServe starts the 127.0.0.1 HTTP server and blocks until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	addr := fmt.Sprintf("127.0.0.1:%d", s.opts.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return fmt.Errorf("unexpected listener address %T", ln.Addr())
	}
	boundPort := tcpAddr.Port

	httpSrv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if serr := httpSrv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			errCh <- serr
		}
		close(errCh)
	}()

	if s.opts.SidecarMode {
		_, _ = fmt.Fprintf(s.opts.Stdout, "[sidecar] listening on 127.0.0.1:%d\n", boundPort)
	} else {
		launchURL := fmt.Sprintf("http://127.0.0.1:%d/?token=%s", boundPort, url.QueryEscape(s.token))
		_, _ = fmt.Fprintf(s.opts.Stdout, "KitAtlas UI v%s listening on http://127.0.0.1:%d\n", s.opts.Version, boundPort)
		_, _ = fmt.Fprintf(s.opts.Stdout, "Store: %s\n", s.store.HomeDir)
		_, _ = fmt.Fprintf(s.opts.Stdout, "Open:  %s\n", launchURL)
		_, _ = fmt.Fprintf(s.opts.Stdout, "Press Ctrl+C to stop.\n")
		if !s.opts.NoOpen {
			if berr := OpenBrowser(launchURL); berr != nil {
				_, _ = fmt.Fprintf(s.opts.Stderr, "note: could not auto-open browser: %v\n", berr)
			}
		}
	}

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		return err
	}
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provided := strings.TrimSpace(r.Header.Get("X-Sidecar-Token"))
		if provided == "" {
			provided = strings.TrimSpace(r.URL.Query().Get("token"))
		}
		if !tokensMatch(provided, s.token) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(indexHTML)
	}
}

func (s *Server) handlePreload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(s.preloadJS)
	}
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	state, err := s.buildState(r.Context(), true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, state)
}

type scanReq struct {
	Workspace string `json:"workspace"`
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req scanReq
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	wsDir := s.resolveWorkspace(req.Workspace)
	res, err := s.runScanLocked(r.Context(), wsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	state, err := s.buildStateLocked(wsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"duration_ms": res.DurationMS,
		"warnings":    res.Warnings,
		"state":       state,
	})
}

func (s *Server) handleUninstallPlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}
	asset, ok, err := s.findAssetByID(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}
	plan := uninstaller.BuildPlan(asset, s.uninstallerOptions())
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleUninstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ID        string `json:"id"`
		Workspace string `json:"workspace"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	asset, ok, err := s.findAssetByID(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}

	res, err := uninstaller.Execute(r.Context(), asset, s.uninstallerOptions())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	// Clean any matching manual entry in registry.json and refresh snapshot so the item vanishes immediately.
	_, _, _ = s.store.RemoveManual(asset.ID)
	wsDir := s.resolveWorkspace(req.Workspace)
	_, _ = s.runScanLocked(r.Context(), wsDir)

	state, err := s.buildStateLocked(wsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"result": res,
		"state":  state,
	})
}

type assetUpsertReq struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	Harness       string   `json:"harness"`
	Scope         string   `json:"scope"`
	Path          string   `json:"path"`
	Summary       string   `json:"summary"`
	Usage         string   `json:"usage"`
	Uninstall     string   `json:"uninstall"`
	InstallMethod string   `json:"install_method"`
	InstalledBy   string   `json:"installed_by"`
	Notes         string   `json:"notes"`
	Tags          []string `json:"tags"`
	EnvKeys       []string `json:"env_keys"`
	Enabled       *bool    `json:"enabled"`
}

func (s *Server) handleAssets(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		state, err := s.buildState(r.Context(), true)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"assets": state.Assets, "total": len(state.Assets)})
	case http.MethodPost:
		s.handleUpsertAsset(w, r)
	case http.MethodDelete:
		s.handleDeleteAsset(w, r)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
	}
}

func (s *Server) handleUpsertAsset(w http.ResponseWriter, r *http.Request) {
	var req assetUpsertReq
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	name := strings.TrimSpace(req.Name)
	rawPath := strings.TrimSpace(req.Path)
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = string(model.KindApp)
	}
	if name == "" || rawPath == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name and path are required"})
		return
	}
	if !model.ValidKind(kind) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid kind %q", kind)})
		return
	}

	harness := strings.TrimSpace(req.Harness)
	if harness == "" {
		harness = "local"
	}
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = "global"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	cleanPath := rawPath
	lowerPath := strings.ToLower(cleanPath)
	if !strings.HasPrefix(lowerPath, "http://") && !strings.HasPrefix(lowerPath, "https://") {
		cleanPath = filepath.Clean(cleanPath)
	}

	assetID := strings.TrimSpace(req.ID)
	if assetID == "" {
		assetID = model.MakeID(harness, model.AssetKind(kind), name)
	}
	summary := strings.TrimSpace(req.Summary)
	if summary == "" {
		summary = name + " (" + kind + ")"
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, err := s.store.LoadConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	extraRedact, err := redact.CompileExtra(cfg.ExtraRedactPatterns)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid extra_redact_patterns: %v", err)})
		return
	}

	asset := model.Asset{
		ID:            assetID,
		SchemaVersion: model.CurrentSchemaVersion,
		Name:          name,
		Kind:          model.AssetKind(kind),
		Source:        "manual",
		Harness:       harness,
		Scope:         scope,
		Path:          cleanPath,
		Enabled:       enabled,
		Summary:       model.TruncateSummary(summary, 140),
		Usage:         strings.TrimSpace(req.Usage),
		Uninstall:     strings.TrimSpace(req.Uninstall),
		InstallMethod: strings.TrimSpace(req.InstallMethod),
		InstalledBy:   strings.TrimSpace(req.InstalledBy),
		Notes:         strings.TrimSpace(req.Notes),
		Tags:          cleanStringSlice(req.Tags),
		EnvKeys:       cleanStringSlice(req.EnvKeys),
		UpdatedAt:     model.NowRFC3339(),
	}

	rawEnvHadSecret := false
	for _, k := range asset.EnvKeys {
		if strings.ContainsRune(k, '=') || redact.HasSuspiciousSecret(k) {
			rawEnvHadSecret = true
			break
		}
	}
	before := assetSnapshotForRedactionCheck(asset)
	redact.SanitizeAsset(&asset, extraRedact)
	after := assetSnapshotForRedactionCheck(asset)
	wasRedacted := rawEnvHadSecret || before != after

	if err := s.store.UpsertManual(asset); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	pathExists := strings.HasPrefix(strings.ToLower(asset.Path), "http://") || strings.HasPrefix(strings.ToLower(asset.Path), "https://")
	if !pathExists {
		_, serr := os.Stat(asset.Path)
		pathExists = serr == nil
	}

	state, err := s.buildStateLocked(s.opts.WorkspaceDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"asset":       asset,
		"redacted":    wasRedacted,
		"path_exists": pathExists,
		"state":       state,
	})
}

func (s *Server) handleDeleteAsset(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		var body struct {
			ID string `json:"id"`
		}
		if err := decodeOptionalJSON(w, r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		id = strings.TrimSpace(body.ID)
	}
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	removedID, ok, err := s.store.RemoveManual(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no manual registry entry matched id"})
		return
	}

	state, err := s.buildStateLocked(s.opts.WorkspaceDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"removed_id": removedID,
		"state":      state,
	})
}

func (s *Server) handleOpenDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "asset id is required"})
		return
	}

	asset, ok, err := s.findAssetByID(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}
	targetPath := strings.TrimSpace(asset.Path)
	lower := strings.ToLower(targetPath)
	if targetPath == "" || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(targetPath, `\\`) || strings.HasPrefix(targetPath, "//") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "asset path is not a local filesystem path"})
		return
	}

	if err := s.revealFn(targetPath); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": targetPath})
}

type configUpdateReq struct {
	WatchDirs           []model.WatchDir `json:"watch_dirs"`
	DisabledScanners    []string         `json:"disabled_scanners"`
	IgnorePatterns      []string         `json:"ignore_patterns"`
	ExtraRedactPatterns []string         `json:"extra_redact_patterns"`
	Rescan              bool             `json:"rescan"`
	Workspace           string           `json:"workspace"`
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		cfg, err := s.store.LoadConfig()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, cfg)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req configUpdateReq
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	if _, err := redact.CompileExtra(req.ExtraRedactPatterns); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid extra_redact_patterns: %v", err)})
		return
	}

	cleanDirs := make([]model.WatchDir, 0, len(req.WatchDirs))
	for _, wd := range req.WatchDirs {
		p := strings.TrimSpace(wd.Path)
		if p == "" {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(string(wd.Kind)))
		if k == "" {
			k = string(model.KindApp)
		}
		if !model.ValidKind(k) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid watch_dir kind %q", k)})
			return
		}
		depth := wd.MaxDepth
		if depth <= 0 {
			depth = 2
		}
		if depth > 5 {
			depth = 5
		}
		cleanDirs = append(cleanDirs, model.WatchDir{
			Path:     filepath.Clean(p),
			Kind:     model.AssetKind(k),
			MaxDepth: depth,
		})
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := s.store.LoadConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	ignorePatterns := cleanStringSlice(req.IgnorePatterns)
	if len(ignorePatterns) == 0 {
		ignorePatterns = cur.IgnorePatterns
	}

	next := model.Config{
		SchemaVersion:       model.CurrentSchemaVersion,
		WatchDirs:           cleanDirs,
		DisabledScanners:    cleanStringSlice(req.DisabledScanners),
		IgnorePatterns:      ignorePatterns,
		ExtraRedactPatterns: cleanStringSlice(req.ExtraRedactPatterns),
	}
	if err := s.store.SaveConfig(next); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	wsDir := s.resolveWorkspace(req.Workspace)
	var durationMS int64
	if req.Rescan {
		if res, serr := s.runScanLocked(r.Context(), wsDir); serr == nil {
			durationMS = res.DurationMS
		}
	}

	state, err := s.buildStateLocked(wsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"config":      next,
		"duration_ms": durationMS,
		"state":       state,
	})
}

func (s *Server) findAssetByID(id string) (model.Asset, bool, error) {
	assets, err := s.store.LoadAll()
	if err != nil {
		return model.Asset{}, false, err
	}
	for _, a := range assets {
		if a.ID == id {
			return a, true, nil
		}
	}
	return model.Asset{}, false, nil
}

func (s *Server) uninstallerOptions() uninstaller.Options {
	return uninstaller.Options{
		HomeDir:   s.homeDir,
		StoreHome: s.store.HomeDir,
		TrashFn:   s.trashFn,
		ExecFn:    s.execFn,
	}
}

func (s *Server) buildState(ctx context.Context, allowInitialScan bool) (StatePayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if allowInitialScan && !s.opts.SkipAutoScan {
		assets, err := s.store.LoadAll()
		if err == nil && len(assets) == 0 {
			_, _ = s.runScanLocked(ctx, s.resolveWorkspace(""))
		}
	}
	return s.buildStateLocked(s.opts.WorkspaceDir)
}

func (s *Server) runScanLocked(ctx context.Context, wsDir string) (scanner.Result, error) {
	cfg, err := s.store.LoadConfig()
	if err != nil {
		return scanner.Result{}, err
	}
	homeDir := s.homeDir
	if homeDir == "" {
		homeDir, err = os.UserHomeDir()
		if err != nil {
			return scanner.Result{}, err
		}
	}
	res, err := s.scanFn(ctx, scanner.Options{
		HomeDir:      homeDir,
		WorkspaceDir: wsDir,
		Config:       cfg,
	})
	if err != nil {
		return scanner.Result{}, err
	}
	if err := s.store.SaveSnapshot(res.Assets); err != nil {
		return res, err
	}
	return res, nil
}

func (s *Server) buildStateLocked(wsDir string) (StatePayload, error) {
	assets, err := s.store.LoadAll()
	if err != nil {
		return StatePayload{}, err
	}
	if assets == nil {
		assets = []model.Asset{}
	}
	cfg, err := s.store.LoadConfig()
	if err != nil {
		return StatePayload{}, err
	}
	auditRep := engine.Audit(assets)
	docRep := engine.Doctor(assets)

	issueLevel := make(map[string]string, len(docRep.Issues))
	for _, iss := range docRep.Issues {
		if iss.Code == "MISSING_PATH" {
			issueLevel[iss.AssetID] = "missing_path"
		} else if iss.Severity == "error" && issueLevel[iss.AssetID] == "" {
			issueLevel[iss.AssetID] = "error"
		} else if issueLevel[iss.AssetID] == "" {
			issueLevel[iss.AssetID] = "warning"
		}
	}

	uOpts := s.uninstallerOptions()
	harnessSet := make(map[string]struct{})
	views := make([]AssetView, 0, len(assets))
	for _, a := range assets {
		if lvl, ok := issueLevel[a.ID]; ok {
			a.Health = lvl
		} else {
			a.Health = "ok"
		}
		if a.Harness != "" {
			harnessSet[a.Harness] = struct{}{}
		}
		plan := uninstaller.BuildPlan(a, uOpts)
		views = append(views, AssetView{
			Asset:           a,
			CanUninstall:    plan.CanUninstall,
			UninstallAction: string(plan.Action),
			BlockReason:     plan.BlockReason,
			BlockReasonEN:   plan.BlockReasonEN,
		})
	}
	harnesses := make([]string, 0, len(harnessSet))
	for h := range harnessSet {
		harnesses = append(harnesses, h)
	}
	sort.Strings(harnesses)

	snapUpdated := ""
	if fi, serr := os.Stat(s.store.SnapshotPath()); serr == nil {
		snapUpdated = fi.ModTime().UTC().Format(time.RFC3339)
	}

	return StatePayload{
		Version:           s.opts.Version,
		StoreHome:         s.store.HomeDir,
		WorkspaceDir:      wsDir,
		SidecarMode:       s.opts.SidecarMode,
		SnapshotUpdatedAt: snapUpdated,
		Harnesses:         harnesses,
		Assets:            views,
		Audit:             auditRep,
		Doctor:            docRep,
		Config:            cfg,
	}, nil
}

func (s *Server) resolveWorkspace(requested string) string {
	if candidate := normalizeWorkspacePath(requested); candidate != "" {
		if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
			return candidate
		}
	}
	if strings.TrimSpace(s.opts.WorkspaceDir) != "" {
		return s.opts.WorkspaceDir
	}
	wd, _ := os.Getwd()
	return wd
}

func normalizeWorkspacePath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		p := u.Path
		if unescaped, err := url.PathUnescape(p); err == nil {
			p = unescaped
		}
		if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		return filepath.Clean(filepath.FromSlash(p))
	}
	return filepath.Clean(s)
}

func loadPreloadJS() []byte {
	var candidates []string
	if appData := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); appData != "" {
		candidates = append(candidates, filepath.Join(appData, "lib", "node_modules", "sidecar_sdk", "preload.js"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".gemini", "antigravity", "lib", "node_modules", "sidecar_sdk", "preload.js"))
	}
	for _, p := range candidates {
		if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
			return data
		}
	}
	return []byte{}
}

func generateToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func tokensMatch(provided, expected string) bool {
	if provided == "" || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func isLocalHostHeader(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}
	h := host
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		h = parsedHost
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func isAllowedOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" || origin == "null" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	h := strings.Trim(strings.ToLower(u.Hostname()), "[]")
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(data)) == "" {
		return nil
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func cleanStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	return out
}

func assetSnapshotForRedactionCheck(a model.Asset) string {
	var b strings.Builder
	b.WriteString(a.Name)
	b.WriteByte('\x00')
	b.WriteString(a.Summary)
	b.WriteByte('\x00')
	b.WriteString(a.Usage)
	b.WriteByte('\x00')
	b.WriteString(a.Uninstall)
	b.WriteByte('\x00')
	b.WriteString(a.Notes)
	b.WriteByte('\x00')
	b.WriteString(a.Path)
	b.WriteByte('\x00')
	b.WriteString(strings.Join(a.Tags, ","))
	return b.String()
}

// ParseSidecarPort parses ANTIGRAVITY_SIDECAR_WEB_PORT safely.
func ParseSidecarPort(raw string) (int, error) {
	p, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("invalid sidecar port %q", raw)
	}
	return p, nil
}
