package ui

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	"sync/atomic"
	"time"

	"github.com/SuperWeili/kitatlas/internal/adapter"
	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/heal"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
	"github.com/SuperWeili/kitatlas/internal/uninstaller"
	"github.com/SuperWeili/kitatlas/internal/updater"
	"github.com/SuperWeili/kitatlas/internal/upstream"
	"github.com/SuperWeili/kitatlas/internal/usage"
)

//go:embed index.html
var indexHTMLStr string

var (
	indexHTTPCacheOnce sync.Once
	indexHTMLGzip      []byte
	indexHTMLETag      string
)

// IndexHTML returns a mutable copy of the embedded self-contained dashboard HTML document.
func IndexHTML() []byte {
	return []byte(indexHTMLStr)
}

// IndexHTMLString returns the read-only embedded dashboard HTML without allocating or copying.
func IndexHTMLString() string {
	return indexHTMLStr
}

func ensureIndexHTTPCache() {
	indexHTTPCacheOnce.Do(func() {
		sum := sha256.Sum256([]byte(indexHTMLStr))
		indexHTMLETag = `"` + hex.EncodeToString(sum[:8]) + `"`
		var buf bytes.Buffer
		if gz, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression); err == nil {
			if _, err := io.WriteString(gz, indexHTMLStr); err == nil && gz.Close() == nil {
				indexHTMLGzip = buf.Bytes()
			}
		}
	})
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		rejected := false
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && q <= 0 {
					rejected = true
				}
			}
		}
		if !rejected {
			return true
		}
	}
	return false
}

func ifNoneMatchContains(header, etag string) bool {
	if strings.TrimSpace(header) == "" || etag == "" {
		return false
	}
	for _, raw := range strings.Split(header, ",") {
		cand := strings.TrimSpace(raw)
		if cand == "*" {
			return true
		}
		cand = strings.TrimPrefix(cand, "W/")
		if cand == etag {
			return true
		}
	}
	return false
}

type memResponseWriter struct {
	header http.Header
	buf    bytes.Buffer
	status int
}

func (m *memResponseWriter) Header() http.Header         { return m.header }
func (m *memResponseWriter) Write(p []byte) (int, error) { return m.buf.Write(p) }
func (m *memResponseWriter) WriteHeader(code int)        { m.status = code }

// DispatchAPI executes a local /api/* route in-memory using the server's own token
// without opening any TCP socket (used by the Antigravity MCP App bridge).
func (s *Server) DispatchAPI(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	m := strings.ToUpper(strings.TrimSpace(method))
	if m == "" {
		m = http.MethodGet
	}
	if m != http.MethodGet && m != http.MethodPost && m != http.MethodDelete {
		return http.StatusMethodNotAllowed, nil, fmt.Errorf("unsupported method %q", m)
	}
	p := strings.TrimSpace(path)
	if !strings.HasPrefix(p, "/api/") {
		return http.StatusBadRequest, nil, fmt.Errorf("only /api/* paths are allowed")
	}
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, m, "http://127.0.0.1"+p, reader)
	if err != nil {
		return http.StatusBadRequest, nil, err
	}
	req.Host = "127.0.0.1"
	req.Header.Set("X-Sidecar-Token", s.token)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	w := &memResponseWriter{header: make(http.Header), status: http.StatusOK}
	s.Handler().ServeHTTP(w, req)
	return w.status, w.buf.Bytes(), nil
}

const maxRequestBodyBytes = 1 << 20 // 1 MiB

// Options configures the local-only KitAtlas UI HTTP server (standalone browser or Antigravity sidecar).
type Options struct {
	StoreHome      string
	Version        string
	Port           int    // 0 selects an ephemeral free port on 127.0.0.1.
	Token          string // Required in SidecarMode; auto-generated via crypto/rand if empty in browser mode.
	SidecarMode    bool
	WorkspaceDir   string
	NoOpen         bool
	SkipAutoScan   bool // Useful in unit tests to avoid live machine scans.
	SkipLiveProbes bool // Useful in unit tests to avoid live process/OS scans.
	Stdout         io.Writer
	Stderr         io.Writer
}

// AssetView extends model.Asset with precomputed install-root, disk size, live process, and uninstall metadata.
type AssetView struct {
	model.Asset
	ResolvedRoot    string               `json:"resolved_root,omitempty"`
	DiskBytes       int64                `json:"disk_bytes,omitempty"`
	Running         bool                 `json:"running,omitempty"`
	RunningPIDs     []int                `json:"running_pids,omitempty"`
	MemoryBytes     int64                `json:"memory_bytes,omitempty"`
	WebURL          string               `json:"web_url,omitempty"`
	WebAlive        bool                 `json:"web_alive,omitempty"`
	CanLaunch       bool                 `json:"can_launch,omitempty"`
	Drive           string               `json:"drive,omitempty"`
	LocationBucket  string               `json:"location_bucket,omitempty"`
	EffectiveTime   string               `json:"effective_time,omitempty"`
	TimeKind        string               `json:"time_kind,omitempty"`
	CanUninstall    bool                 `json:"can_uninstall"`
	CanRemoveRecord bool                 `json:"can_remove_record,omitempty"`
	UninstallAction string               `json:"uninstall_action,omitempty"`
	BlockReason     string               `json:"block_reason,omitempty"`
	BlockReasonEN   string               `json:"block_reason_en,omitempty"`
	UsageStats      *usage.AssetUsage    `json:"usage_stats,omitempty"`
	Update          *upstream.UpdateInfo `json:"update,omitempty"`
}

// DriveStat aggregates asset count and disk footprint per OS drive (e.g. D:, C:).
type DriveStat struct {
	Drive string `json:"drive"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes"`
}

// LocationStat aggregates asset count and disk footprint by concise root folder bucket.
type LocationStat struct {
	Bucket string `json:"bucket"`
	Count  int    `json:"count"`
	Bytes  int64  `json:"bytes"`
}

// ConsumerStat represents one entry in the Overview Top-5 disk consumers bar chart.
type ConsumerStat struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Kind  model.AssetKind `json:"kind"`
	Root  string          `json:"root"`
	Drive string          `json:"drive,omitempty"`
	Bytes int64           `json:"bytes"`
}

// CategoryStat aggregates asset count and deduplicated disk footprint per logical category.
type CategoryStat struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes"`
}

// OverviewStats powers the AI Install Manager Overview dashboard.
type OverviewStats struct {
	SoftwareCount     int            `json:"software_count"`
	ExtensionCount    int            `json:"extension_count"`
	AIInstalledCount  int            `json:"ai_installed_count"`
	RunningCount      int            `json:"running_count"`
	SoftwareDiskBytes int64          `json:"software_disk_bytes"`
	TotalDiskBytes    int64          `json:"total_disk_bytes"`
	MCPCount          int            `json:"mcp_count"`
	SkillCount        int            `json:"skill_count"`
	PluginCount       int            `json:"plugin_count"`
	RuleCount         int            `json:"rule_count"`
	DuplicateCount    int            `json:"duplicate_count"`
	StaleCount        int            `json:"stale_count"`
	StaleIDs          []string       `json:"stale_ids,omitempty"`
	DriveBreakdown    []DriveStat    `json:"drive_breakdown"`
	CategoryBreakdown []CategoryStat `json:"category_breakdown"`
	LocationBreakdown []LocationStat `json:"location_breakdown"`
	TopConsumers      []ConsumerStat `json:"top_consumers"`
	RecentInstallIDs  []string       `json:"recent_install_ids"`
}

// Server serves the embedded zero-dependency KitAtlas dashboard and authenticated local REST API.
type Server struct {
	opts            Options
	store           *store.Store
	token           string
	preloadJS       []byte
	mu              sync.Mutex
	syncMu          sync.Mutex
	uninstallMu     sync.Mutex
	assetUpdateMu   sync.Mutex
	updatingAssets  map[string]bool
	healCacheMu     sync.Mutex
	healCacheRev    string
	healCacheAt     time.Time
	healCache       []heal.Candidate
	revealFn        func(string) error
	launchFn        func(model.Asset) error
	stopFn          func(ctx context.Context, root string, pids []int) ([]int, error)
	termFn          func(string) error
	scanFn          func(ctx context.Context, opts scanner.Options) (scanner.Result, error)
	trashFn         func(string) error
	execFn          func(ctx context.Context, name string, args ...string) ([]byte, error)
	checkUpdateFn   func(ctx context.Context, opts updater.Options) (updater.CheckResult, error)
	applyUpdateFn   func(ctx context.Context, opts updater.Options) (updater.ApplyResult, error)
	upstreamCheckFn func(ctx context.Context, opts upstream.CheckOptions, assets []model.Asset) (*upstream.UpdateCache, error)
	upstreamApplyFn func(ctx context.Context, opts upstream.CheckOptions, a model.Asset, info upstream.UpdateInfo) (upstream.ApplyResult, error)
	bundleExecFn    func(ctx context.Context, name string, args ...string) (string, error)
	homeDir         string

	stateCacheValid    bool
	stateCacheRev      string
	stateCacheAt       time.Time
	stateCache         StatePayload
	sizeGen            atomic.Int64
	usageGen           atomic.Int64
	updateGen          atomic.Int64
	autoUpChecking     atomic.Bool
	lastUsageCheckNano atomic.Int64
}

// StatePayload is the unified initial/refreshed state snapshot returned by GET /api/state and mutations.
type StatePayload struct {
	Version           string                        `json:"version"`
	Platform          string                        `json:"platform"`
	RepoURL           string                        `json:"repo_url"`
	ReleasesURL       string                        `json:"releases_url"`
	IssuesURL         string                        `json:"issues_url"`
	StoreHome         string                        `json:"store_home"`
	StoreRevision     string                        `json:"store_revision"`
	WorkspaceDir      string                        `json:"workspace_dir,omitempty"`
	SidecarMode       bool                          `json:"sidecar_mode"`
	SnapshotUpdatedAt string                        `json:"snapshot_updated_at,omitempty"`
	Harnesses         []string                      `json:"harnesses"`
	Overview          OverviewStats                 `json:"overview"`
	PlugStatus        []adapter.HarnessPlugStatus   `json:"plug_status"`
	Assets            []AssetView                   `json:"assets"`
	Audit             engine.AuditReport            `json:"audit"`
	Doctor            engine.DoctorReport           `json:"doctor"`
	Config            model.Config                  `json:"config"`
	HistoryCount      int                           `json:"history_count"`
	Activity          usage.ActivitySummary         `json:"activity"`
	Updates           upstream.UpdatesSummary       `json:"updates"`
	UpdateBackups     []upstream.UpdateBackupRecord `json:"update_backups,omitempty"`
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
		opts.Version = "0.7.0"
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
	if !opts.SkipLiveProbes {
		sysprobe.LoadSizeCache(st.HomeDir)
	}

	return &Server{
		opts:            opts,
		store:           st,
		token:           tok,
		preloadJS:       preload,
		homeDir:         homeDir,
		updatingAssets:  make(map[string]bool),
		revealFn:        RevealInFileManager,
		launchFn:        sysprobe.LaunchAsset,
		stopFn:          sysprobe.StopProcessesInRoot,
		termFn:          sysprobe.OpenInTerminal,
		checkUpdateFn:   updater.CheckLatest,
		applyUpdateFn:   updater.ApplyUpdate,
		upstreamCheckFn: upstream.CheckAll,
		upstreamApplyFn: upstream.ApplyUpdate,
		scanFn: func(ctx context.Context, sopts scanner.Options) (scanner.Result, error) {
			return scanner.RunAll(ctx, sopts, scanner.DefaultScanners())
		},
	}, nil
}

// Token returns the active authentication token (for browser URL launch or testing).
func (s *Server) Token() string { return s.token }

// Warmup pre-warms persisted size cache, native process table, and initial state snapshot in the background.
func (s *Server) Warmup(ctx context.Context) {
	if s.opts.SkipLiveProbes {
		return
	}
	// Populate the first-frame state micro-cache FIRST before housekeeping sweeps.
	// Allow initial auto-scan on a brand-new machine so historical usage backfill never sees 0 assets.
	_, _ = s.buildState(ctx, !s.opts.SkipAutoScan)
	upstream.PruneStaleStagingDirs(s.store.HomeDir, time.Hour)
	upstream.PruneUpdateBackups(s.store.HomeDir, upstream.DefaultBackupMaxAge, upstream.DefaultBackupMaxCount)
}

func (s *Server) tryLockAssetMutation(id string) bool {
	if strings.TrimSpace(id) == "" {
		return true
	}
	s.assetUpdateMu.Lock()
	defer s.assetUpdateMu.Unlock()
	if s.updatingAssets[id] {
		return false
	}
	s.updatingAssets[id] = true
	return true
}

func (s *Server) unlockAssetMutation(id string) {
	if strings.TrimSpace(id) == "" {
		return
	}
	s.assetUpdateMu.Lock()
	delete(s.updatingAssets, id)
	s.assetUpdateMu.Unlock()
}

func (s *Server) invalidateStateCacheLocked() {
	s.stateCacheValid = false
}

func (s *Server) invalidateStateCache() {
	s.mu.Lock()
	s.stateCacheValid = false
	s.mu.Unlock()
}

// Handler builds the hardened http.Handler with Host, Origin, and constant-time Token enforcement.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/preload.js", s.handlePreload)
	mux.HandleFunc("/api/state", s.requireAuth(s.handleState))
	mux.HandleFunc("/api/scan", s.requireAuth(s.handleScan))
	mux.HandleFunc("/api/assets", s.requireAuth(s.handleAssets))
	mux.HandleFunc("/api/open-dir", s.requireAuth(s.handleOpenDir))
	mux.HandleFunc("/api/action/launch", s.requireAuth(s.handleActionLaunch))
	mux.HandleFunc("/api/action/stop", s.requireAuth(s.handleActionStop))
	mux.HandleFunc("/api/action/terminal", s.requireAuth(s.handleActionTerminal))
	mux.HandleFunc("/api/cleanup/stale", s.requireAuth(s.handleCleanupStale))
	mux.HandleFunc("/api/harness/plug", s.requireAuth(s.handleHarnessPlug))
	mux.HandleFunc("/api/harness/unplug", s.requireAuth(s.handleHarnessUnplug))
	mux.HandleFunc("/api/uninstall/plan", s.requireAuth(s.handleUninstallPlan))
	mux.HandleFunc("/api/uninstall", s.requireAuth(s.handleUninstall))
	mux.HandleFunc("/api/history", s.requireAuth(s.handleHistory))
	mux.HandleFunc("/api/history/restore-env", s.requireAuth(s.handleHistoryRestoreEnv))
	mux.HandleFunc("/api/mcp/toggle", s.requireAuth(s.handleMCPToggle))
	mux.HandleFunc("/api/mcp/disable-idle", s.requireAuth(s.handleMCPDisableIdle))
	mux.HandleFunc("/api/update/check", s.requireAuth(s.handleUpdateCheck))
	mux.HandleFunc("/api/update/apply", s.requireAuth(s.handleUpdateApply))
	mux.HandleFunc("/api/updates/check", s.requireAuth(s.handleUpstreamCheck))
	mux.HandleFunc("/api/updates/apply", s.requireAuth(s.handleUpstreamApply))
	mux.HandleFunc("/api/updates/progress", s.requireAuth(s.handleUpstreamProgress))
	mux.HandleFunc("/api/updates/rollback", s.requireAuth(s.handleUpstreamRollback))
	mux.HandleFunc("/api/updates/backups/clear", s.requireAuth(s.handleUpstreamClearBackups))
	mux.HandleFunc("/api/updates/ignore", s.requireAuth(s.handleUpstreamIgnore))
	mux.HandleFunc("/api/usage/refresh", s.requireAuth(s.handleUsageRefresh))
	mux.HandleFunc("/api/config", s.requireAuth(s.handleConfig))
	mux.HandleFunc("/api/sync/preview", s.requireAuth(s.handleSyncPreview))
	mux.HandleFunc("/api/sync/apply", s.requireAuth(s.handleSyncApply))
	mux.HandleFunc("/api/bundle/export", s.requireAuth(s.handleBundleExport))
	mux.HandleFunc("/api/bundle/diff", s.requireAuth(s.handleBundleDiff))
	mux.HandleFunc("/api/bundle/apply", s.requireAuth(s.handleBundleApply))
	mux.HandleFunc("/api/heal/candidates", s.requireAuth(s.handleHealCandidates))
	mux.HandleFunc("/api/heal/apply", s.requireAuth(s.handleHealApply))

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
	ensureIndexHTTPCache()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Vary", "Accept-Encoding")
	if indexHTMLETag != "" {
		w.Header().Set("ETag", indexHTMLETag)
		if ifNoneMatchContains(r.Header.Get("If-None-Match"), indexHTMLETag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if len(indexHTMLGzip) > 0 && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(indexHTMLGzip)))
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(indexHTMLGzip)
		}
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(indexHTMLStr)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, indexHTMLStr)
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
	touchUsage := r.URL.Query().Get("touch_usage") == "1"
	minInterval := 2500 * time.Millisecond
	if touchUsage {
		minInterval = 0
	}
	scanningUsage := s.maybeRefreshUsage(minInterval, 40*time.Millisecond)

	if ifRev := strings.TrimSpace(r.URL.Query().Get("if_rev")); ifRev != "" {
		curRev := s.storeRevision()
		if curRev == ifRev {
			writeJSON(w, http.StatusOK, map[string]any{
				"unchanged":      true,
				"store_revision": curRev,
				"scanning_usage": scanningUsage,
			})
			return
		}
	}
	state, err := s.buildState(r.Context(), true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, state)
}

// maybeRefreshUsage triggers a bounded, single-flight incremental usage scan outside the if_rev
// early-return path so live tool calls appear automatically without manual refreshes.
// Regular incremental passes take ~1-5ms and finish within maxWait; heavy cold backfills exit
// at maxWait cleanly and report scanning=true so the UI fast-polls until completion.
func (s *Server) maybeRefreshUsage(minInterval, maxWait time.Duration) bool {
	if s.opts.SkipLiveProbes {
		return false
	}
	nowNano := time.Now().UnixNano()
	if minInterval > 0 && !usage.IsRefreshing() {
		if prev := s.lastUsageCheckNano.Load(); prev > 0 && nowNano-prev < minInterval.Nanoseconds() {
			return false
		}
	}

	var assets []model.Asset
	idleDays := 30
	s.mu.Lock()
	if s.stateCacheValid && len(s.stateCache.Assets) > 0 {
		assets = make([]model.Asset, len(s.stateCache.Assets))
		for i, av := range s.stateCache.Assets {
			assets[i] = av.Asset
		}
		idleDays = s.stateCache.Config.EffectiveIdleThresholdDays()
	} else {
		if loaded, err := s.store.LoadAll(); err == nil {
			assets = loaded
		}
		if cfg, err := s.store.LoadConfig(); err == nil {
			idleDays = cfg.EffectiveIdleThresholdDays()
		}
	}
	s.mu.Unlock()

	if len(assets) == 0 {
		return false
	}
	s.lastUsageCheckNano.Store(nowNano)

	_, done := usage.RefreshAsyncWithDone(usage.RefreshOptions{
		HomeDir:           s.store.HomeDir,
		UserHomeDir:       s.homeDir,
		IdleThresholdDays: idleDays,
	}, assets, func() {
		s.usageGen.Add(1)
		s.invalidateStateCache()
	})
	if done != nil && maxWait > 0 {
		timer := time.NewTimer(maxWait)
		defer timer.Stop()
		select {
		case <-done:
			return false
		case <-timer.C:
			return usage.IsRefreshing()
		}
	}
	return usage.IsRefreshing()
}

func (s *Server) storeRevision() string {
	paths := []string{
		s.store.RegistryPath(),
		s.store.SnapshotPath(),
		s.store.ConfigPath(),
		filepath.Join(s.store.HomeDir, "history.json"),
		usage.CachePath(s.store.HomeDir),
		upstream.CachePath(s.store.HomeDir),
	}
	var b strings.Builder
	for i, p := range paths {
		if i > 0 {
			b.WriteByte('|')
		}
		if fi, err := os.Stat(p); err == nil {
			b.WriteString(strconv.FormatInt(fi.ModTime().UnixNano(), 36))
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(fi.Size(), 36))
		} else {
			b.WriteByte('0')
		}
	}
	if gen := s.sizeGen.Load(); gen > 0 {
		b.WriteByte('|')
		b.WriteString(strconv.FormatInt(gen, 36))
	}
	if gen := s.usageGen.Load(); gen > 0 {
		b.WriteString("|u:")
		b.WriteString(strconv.FormatInt(gen, 36))
	}
	if gen := s.updateGen.Load(); gen > 0 {
		b.WriteString("|p:")
		b.WriteString(strconv.FormatInt(gen, 36))
	}
	return b.String()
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
	state, err := s.buildStateLockedOpts(wsDir, true)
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
	plan := uninstaller.BuildDeepPlan(r.Context(), asset, s.uninstallerOptions())
	writeJSON(w, http.StatusOK, plan)
}

func (s *Server) handleUninstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ID          string   `json:"id"`
		SelectedIDs []string `json:"selected_ids"`
		Workspace   string   `json:"workspace"`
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

	if !s.tryLockAssetMutation(id) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "该资产正在更新或回滚中，请稍候重试"})
		return
	}
	defer s.unlockAssetMutation(id)

	if !s.uninstallMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "已有卸载任务正在进行，请等待完成后重试"})
		return
	}
	defer s.uninstallMu.Unlock()

	asset, ok, err := s.findAssetByID(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}

	res, err := uninstaller.ExecuteSelected(r.Context(), asset, req.SelectedIDs, s.uninstallerOptions())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Clean matching manual entry in registry.json when the main software/MCP/pkg step succeeded.
	shouldRemoveRecord := len(req.SelectedIDs) == 0
	for _, st := range res.Steps {
		if st.OK && (st.Category == uninstaller.CatFiles || st.Category == uninstaller.CatPkgManager || st.Category == uninstaller.CatMCPConfig || st.Category == uninstaller.CatUninstaller) {
			shouldRemoveRecord = true
			break
		}
	}
	if shouldRemoveRecord {
		_, _, _ = s.store.RemoveManual(asset.ID)
	}
	wsDir := s.resolveWorkspace(req.Workspace)
	_, _ = s.runScanLocked(r.Context(), wsDir)

	state, err := s.buildStateLockedOpts(wsDir, true)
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
	InstallRoot   string   `json:"install_root"`
	InstallCmd    string   `json:"install_cmd"`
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
		cleanPath = expandUserHome(cleanPath, s.homeDir)
	}

	assetID := strings.TrimSpace(req.ID)
	summary := strings.TrimSpace(req.Summary)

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

	cleanInstallRoot := strings.TrimSpace(req.InstallRoot)
	if cleanInstallRoot != "" {
		lowRoot := strings.ToLower(cleanInstallRoot)
		if !strings.HasPrefix(lowRoot, "http://") && !strings.HasPrefix(lowRoot, "https://") {
			cleanInstallRoot = expandUserHome(cleanInstallRoot, s.homeDir)
		}
	}

	// If editing an existing manual record by explicit ID, preserve untouched metadata
	// while allowing explicit field clears (InstallRoot, InstallCmd, Uninstall, Usage, Notes).
	var existing *model.Asset
	var existingIdx = -1
	var reg []model.Asset
	if assetID != "" {
		reg, err = s.store.LoadRegistry()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		for i := range reg {
			if reg[i].ID == assetID {
				cp := reg[i]
				existing = &cp
				existingIdx = i
				break
			}
		}
	}
	if existing != nil {
		if strings.TrimSpace(req.Harness) == "" {
			harness = existing.Harness
		}
		if strings.TrimSpace(req.Scope) == "" {
			scope = existing.Scope
		}
		if req.Enabled == nil {
			enabled = existing.Enabled
		}
		if strings.TrimSpace(req.Kind) == "" {
			kind = string(existing.Kind)
		}
	}
	if assetID == "" {
		assetID = model.MakeID(harness, model.AssetKind(kind), name)
	}
	if summary == "" {
		summary = name + " (" + kind + ")"
	}

	installedBy := strings.TrimSpace(req.InstalledBy)
	installedAt := ""
	var endpoints []string
	if existing != nil {
		if installedBy == "" {
			installedBy = existing.InstalledBy
		}
		installedAt = existing.InstalledAt
		if installedAt == "" {
			installedAt = existing.UpdatedAt
		}
		endpoints = existing.Endpoints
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
		InstallRoot:   cleanInstallRoot,
		InstallCmd:    strings.TrimSpace(req.InstallCmd),
		InstalledAt:   installedAt,
		Enabled:       enabled,
		Summary:       model.TruncateSummary(summary, 140),
		Usage:         strings.TrimSpace(req.Usage),
		Uninstall:     strings.TrimSpace(req.Uninstall),
		InstallMethod: strings.TrimSpace(req.InstallMethod),
		InstalledBy:   installedBy,
		Notes:         strings.TrimSpace(req.Notes),
		Tags:          cleanStringSlice(req.Tags),
		EnvKeys:       cleanStringSlice(req.EnvKeys),
		Endpoints:     endpoints,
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

	if existingIdx >= 0 {
		reg[existingIdx] = asset
		if err := s.store.SaveRegistry(reg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	} else {
		if err := s.store.UpsertManual(asset); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	s.invalidateHealCache()
	s.invalidateStateCacheLocked()
	sysprobe.InvalidateSizeCache("")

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
	workspace := strings.TrimSpace(r.URL.Query().Get("workspace"))
	if id == "" || workspace == "" {
		var body struct {
			ID        string `json:"id"`
			Workspace string `json:"workspace"`
		}
		if err := decodeOptionalJSON(w, r, &body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if id == "" {
			id = strings.TrimSpace(body.ID)
		}
		if workspace == "" {
			workspace = strings.TrimSpace(body.Workspace)
		}
	}
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	reg, err := s.store.LoadRegistry()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	var manualTarget *model.Asset
	for i := range reg {
		if reg[i].ID == id || strings.EqualFold(reg[i].Name, id) {
			manualTarget = &reg[i]
			break
		}
	}
	if manualTarget != nil {
		isReachable := engine.PathReachable(manualTarget.Path)
		if usage.IsSelfKitAtlasAsset(*manualTarget) && isReachable {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "KitAtlas 自身记录受保护，暂不支持直接移除"})
			return
		}
		removedID, ok, rerr := s.store.RemoveManual(manualTarget.ID)
		if rerr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": rerr.Error()})
			return
		}
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "no manual registry entry matched id"})
			return
		}
		if !isReachable {
			if snap, serr := s.store.LoadSnapshot(); serr == nil {
				for _, sa := range snap {
					if sa.ID == removedID && !engine.PathReachable(sa.Path) {
						_, _, _ = s.store.RemoveSnapshot(sa.ID)
						break
					}
				}
			}
		}
		s.invalidateHealCache()
		s.invalidateStateCacheLocked()
		wsDir := s.resolveWorkspace(workspace)
		state, serr := s.buildStateLocked(wsDir)
		if serr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
			return
		}
		msg := fmt.Sprintf("已移除「%s」的档案记录（未删除本地文件）", manualTarget.Name)
		if !isReachable {
			msg = fmt.Sprintf("已移除失效记录「%s」", manualTarget.Name)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"removed_id": removedID,
			"message":    msg,
			"state":      state,
		})
		return
	}

	// Fallback: allow removing stale (missing-path) auto-discovered entries from snapshot.auto.json.
	snap, err := s.store.LoadSnapshot()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	var snapTarget *model.Asset
	for i := range snap {
		if snap[i].ID == id {
			snapTarget = &snap[i]
			break
		}
	}
	if snapTarget == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未找到匹配的资产记录"})
		return
	}
	if engine.PathReachable(snapTarget.Path) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该条目由本机自动扫描发现且文件仍存在；如需移除请先卸载，或在设置中调整扫描目录"})
		return
	}
	removedAsset, ok, rerr := s.store.RemoveSnapshot(snapTarget.ID)
	if rerr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": rerr.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未找到匹配的资产记录"})
		return
	}
	s.invalidateStateCacheLocked()
	wsDir := s.resolveWorkspace(workspace)
	state, serr := s.buildStateLocked(wsDir)
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"removed_id": removedAsset.ID,
		"message":    fmt.Sprintf("已移除失效记录「%s」", removedAsset.Name),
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

func (s *Server) handleActionLaunch(w http.ResponseWriter, r *http.Request) {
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
	asset, ok, err := s.findAssetByID(strings.TrimSpace(req.ID))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}
	if err := s.launchFn(asset); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.invalidateStateCache()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": fmt.Sprintf("已启动 %s", asset.Name),
	})
}

func (s *Server) handleActionStop(w http.ResponseWriter, r *http.Request) {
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
	asset, ok, err := s.findAssetByID(strings.TrimSpace(req.ID))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}
	rootRes := sysprobe.ResolveInstallRoot(asset, s.homeDir, s.store.HomeDir)
	if rootRes.Root == "" || rootRes.IsProtected {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "cannot safely resolve software root for process stop"})
		return
	}
	stopped, err := s.stopFn(r.Context(), rootRes.Root, nil)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	s.mu.Lock()
	state, serr := s.buildStateLocked(s.opts.WorkspaceDir)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	msg := fmt.Sprintf("%s 当前未在运行", asset.Name)
	if len(stopped) > 0 {
		msg = fmt.Sprintf("已停止 %s（%d 个进程）", asset.Name, len(stopped))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"stopped": stopped,
		"message": msg,
		"state":   state,
	})
}

func (s *Server) handleActionTerminal(w http.ResponseWriter, r *http.Request) {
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
	asset, ok, err := s.findAssetByID(strings.TrimSpace(req.ID))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}
	target := strings.TrimSpace(asset.Path)
	rootRes := sysprobe.ResolveInstallRoot(asset, s.homeDir, s.store.HomeDir)
	if rootRes.Exists && rootRes.IsDir {
		target = rootRes.Root
	}
	if err := s.termFn(target); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": target})
}

func (s *Server) handleCleanupStale(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	reg, err := s.store.LoadRegistry()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	kept := make([]model.Asset, 0, len(reg))
	removedManualIDs := make(map[string]bool)
	removed := 0
	for _, a := range reg {
		if !engine.PathReachable(a.Path) {
			removed++
			removedManualIDs[a.ID] = true
			continue
		}
		kept = append(kept, a)
	}
	if removed > 0 {
		if err := s.store.SaveRegistry(kept); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		s.invalidateHealCache()
	}

	staleAutoBefore := make(map[string]bool)
	if snapBefore, serr := s.store.LoadSnapshot(); serr == nil {
		for _, a := range snapBefore {
			if !engine.PathReachable(a.Path) && !removedManualIDs[a.ID] {
				staleAutoBefore[a.ID] = true
			}
		}
	}

	wsDir := s.resolveWorkspace(req.Workspace)
	_, _ = s.runScanLocked(r.Context(), wsDir)

	// Safety net: prune any stale entries that remained in snapshot.auto.json after rescan,
	// and count previously stale auto entries cleared by rescan/pruning.
	if snapAfter, serr := s.store.LoadSnapshot(); serr == nil {
		liveSnap := make([]model.Asset, 0, len(snapAfter))
		prunedSnap := false
		remainingIDs := make(map[string]bool, len(snapAfter))
		for _, a := range snapAfter {
			if !engine.PathReachable(a.Path) {
				prunedSnap = true
				continue
			}
			liveSnap = append(liveSnap, a)
			remainingIDs[a.ID] = true
		}
		if prunedSnap {
			_ = s.store.SaveSnapshot(liveSnap)
		}
		for sid := range staleAutoBefore {
			if !remainingIDs[sid] {
				removed++
			}
		}
	}

	s.invalidateStateCacheLocked()
	state, err := s.buildStateLockedOpts(wsDir, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"removed": removed,
		"message": fmt.Sprintf("已清理 %d 条失效记录", removed),
		"state":   state,
	})
}

func (s *Server) handleHarnessPlug(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		Harness string `json:"harness"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	adapters, err := adapter.Resolve(req.Harness)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	exePath, _ := os.Executable()
	if resolved, rerr := filepath.EvalSymlinks(exePath); rerr == nil && resolved != "" {
		exePath = resolved
	}
	plugOpts := adapter.PlugOptions{
		HomeDir:    s.homeDir,
		BinaryPath: exePath,
		StoreHome:  s.store.HomeDir,
		Version:    s.opts.Version,
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var allActions []adapter.Action
	for _, ad := range adapters {
		acts, perr := ad.Plug(plugOpts)
		if perr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": perr.Error()})
			return
		}
		allActions = append(allActions, acts...)
	}
	wsDir := s.resolveWorkspace("")
	if !s.opts.SkipAutoScan {
		_, _ = s.runScanLocked(r.Context(), wsDir)
	}
	s.invalidateStateCacheLocked()
	state, err := s.buildStateLocked(wsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"actions": allActions,
		"message": fmt.Sprintf("已为 %s 开启自动记录", req.Harness),
		"state":   state,
	})
}

func (s *Server) handleHarnessUnplug(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		Harness string `json:"harness"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	adapters, err := adapter.Resolve(req.Harness)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	plugOpts := adapter.PlugOptions{
		HomeDir:   s.homeDir,
		StoreHome: s.store.HomeDir,
		Version:   s.opts.Version,
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	var allActions []adapter.Action
	for _, ad := range adapters {
		acts, uerr := ad.Unplug(plugOpts)
		if uerr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": uerr.Error()})
			return
		}
		allActions = append(allActions, acts...)
	}
	wsDir := s.resolveWorkspace("")
	if !s.opts.SkipAutoScan {
		_, _ = s.runScanLocked(r.Context(), wsDir)
	}
	s.invalidateStateCacheLocked()
	state, err := s.buildStateLocked(wsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	msg := fmt.Sprintf("已取消 %s 自动记录接入（本地档案不受影响）", req.Harness)
	if strings.EqualFold(strings.TrimSpace(req.Harness), "antigravity") {
		msg = "已移除 Antigravity 插件目录（重启/重载后侧边栏不再显示，本地档案已完整保留）"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"actions": allActions,
		"message": msg,
		"state":   state,
	})
}

type configUpdateReq struct {
	WatchDirs           []model.WatchDir `json:"watch_dirs"`
	DisabledScanners    []string         `json:"disabled_scanners"`
	IgnorePatterns      []string         `json:"ignore_patterns"`
	ExtraRedactPatterns []string         `json:"extra_redact_patterns"`
	AutoCheckUpdates    *bool            `json:"auto_check_updates"`
	IdleThresholdDays   int              `json:"idle_threshold_days"`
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

	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := s.store.LoadConfig()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	existingWatch := make(map[string]bool, len(cur.WatchDirs))
	for _, wd := range cur.WatchDirs {
		if k := sysprobe.NormKey(wd.Path); k != "" {
			existingWatch[k] = true
		}
	}

	cleanDirs := make([]model.WatchDir, 0, len(req.WatchDirs))
	seenWatch := make(map[string]bool, len(req.WatchDirs))
	for _, wd := range req.WatchDirs {
		p := expandUserHome(strings.TrimSpace(wd.Path), s.homeDir)
		if p == "" {
			continue
		}
		cleanPath := filepath.Clean(p)
		key := sysprobe.NormKey(cleanPath)
		if seenWatch[key] {
			continue
		}
		seenWatch[key] = true

		k := strings.ToLower(strings.TrimSpace(string(wd.Kind)))
		if k == "" {
			k = string(model.KindApp)
		}
		if !model.ValidKind(k) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid watch_dir kind %q", k)})
			return
		}
		if !existingWatch[key] {
			fi, serr := os.Stat(cleanPath)
			if serr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("目录不存在：%s，请检查路径是否正确", cleanPath)})
				return
			}
			if !fi.IsDir() {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("路径不是文件夹：%s", cleanPath)})
				return
			}
		}
		depth := wd.MaxDepth
		if depth <= 0 {
			depth = 2
		}
		if depth > 5 {
			depth = 5
		}
		cleanDirs = append(cleanDirs, model.WatchDir{
			Path:     cleanPath,
			Kind:     model.AssetKind(k),
			MaxDepth: depth,
		})
	}
	ignorePatterns := cleanStringSlice(req.IgnorePatterns)
	if len(ignorePatterns) == 0 {
		ignorePatterns = cur.IgnorePatterns
	}

	autoCheck := cur.AutoCheckUpdates
	if req.AutoCheckUpdates != nil {
		autoCheck = *req.AutoCheckUpdates
	}
	idleDays := cur.IdleThresholdDays
	if req.IdleThresholdDays >= 1 && req.IdleThresholdDays <= 365 {
		idleDays = req.IdleThresholdDays
	}

	next := model.Config{
		SchemaVersion:       model.CurrentSchemaVersion,
		WatchDirs:           cleanDirs,
		DisabledScanners:    cleanStringSlice(req.DisabledScanners),
		IgnorePatterns:      ignorePatterns,
		ExtraRedactPatterns: cleanStringSlice(req.ExtraRedactPatterns),
		AutoCheckUpdates:    autoCheck,
		IdleThresholdDays:   idleDays,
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

	state, err := s.buildStateLockedOpts(wsDir, req.Rescan)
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

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	list, err := uninstaller.LoadHistory(s.store.HomeDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": list})
}

func (s *Server) handleHistoryRestoreEnv(w http.ResponseWriter, r *http.Request) {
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
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, err := uninstaller.RestoreEnvFromHistory(r.Context(), s.store.HomeDir, req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	list, _ := uninstaller.LoadHistory(s.store.HomeDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"record":  rec,
		"history": list,
		"message": fmt.Sprintf("已为「%s」增量还原环境变量", rec.AssetName),
	})
}

func (s *Server) handleMCPToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ID        string `json:"id"`
		Enabled   bool   `json:"enabled"`
		Workspace string `json:"workspace"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	asset, ok, err := s.findAssetByID(strings.TrimSpace(req.ID))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}

	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := uninstaller.ToggleMCP(asset, req.Enabled)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	wsDir := s.resolveWorkspace(req.Workspace)
	_, _ = s.runScanLocked(r.Context(), wsDir)
	state, err := s.buildStateLocked(wsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"result":  res,
		"message": res.Message,
		"state":   state,
	})
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	res, err := s.checkUpdateFn(r.Context(), updater.Options{
		CurrentVersion: s.opts.Version,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	exePath, _ := os.Executable()
	if realExe, rerr := filepath.EvalSymlinks(exePath); rerr == nil && realExe != "" {
		exePath = realExe
	}
	res, err := s.applyUpdateFn(r.Context(), updater.Options{
		CurrentVersion: s.opts.Version,
		BinaryPath:     filepath.Clean(exePath),
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	if res.Updated {
		for _, ps := range adapter.InspectStatus(s.homeDir) {
			if !ps.Plugged {
				continue
			}
			if ads, rerr := adapter.Resolve(ps.Harness); rerr == nil {
				for _, ad := range ads {
					pOpts := adapter.PlugOptions{
						HomeDir:    s.homeDir,
						BinaryPath: res.BinaryPath,
						StoreHome:  s.store.HomeDir,
						Version:    res.NewVersion,
					}
					if ad.ID() == "antigravity" {
						pOpts.WithMCP, pOpts.NoSidecar = adapter.InferAntigravityPlugMode(s.homeDir)
					}
					_, _ = ad.Plug(pOpts)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"result":  res,
		"message": res.Message,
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
		HomeDir:          s.homeDir,
		StoreHome:        s.store.HomeDir,
		TrashFn:          s.trashFn,
		ExecFn:           s.execFn,
		StopProcFn:       s.stopFn,
		SkipOSInspect:    s.opts.SkipLiveProbes,
		SkipProcessProbe: s.opts.SkipLiveProbes,
	}
}

const stateMicroCacheTTL = 3 * time.Second

func (s *Server) buildState(ctx context.Context, allowInitialScan bool) (StatePayload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	curRev := s.storeRevision()
	if s.stateCacheValid && s.stateCacheRev == curRev && time.Since(s.stateCacheAt) < stateMicroCacheTTL {
		if !allowInitialScan || s.opts.SkipAutoScan || len(s.stateCache.Assets) > 0 {
			return s.stateCache, nil
		}
	}

	if allowInitialScan && !s.opts.SkipAutoScan {
		assets, err := s.store.LoadAll()
		if err == nil && len(assets) == 0 {
			_, _ = s.runScanLocked(ctx, s.resolveWorkspace(""))
		}
	}
	return s.buildStateLockedOpts(s.opts.WorkspaceDir, false)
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
	return s.buildStateLockedOpts(wsDir, false)
}

func (s *Server) buildStateLockedOpts(wsDir string, forceFreshSizes bool) (StatePayload, error) {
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

	// 1. Pre-resolve install roots and collect paths for concurrent bounded size calculation.
	resolvedRoots := make([]sysprobe.RootResolution, len(assets))
	sizeTargets := make([]string, 0, len(assets))
	for i, a := range assets {
		rr := sysprobe.ResolveInstallRoot(a, s.homeDir, s.store.HomeDir)
		resolvedRoots[i] = rr
		if rr.Exists && rr.Root != "" && !rr.IsProtected {
			if a.Kind == model.KindApp || a.Kind == model.KindRuntime || a.Kind == model.KindService || a.Kind == model.KindScript || a.Kind == model.KindSkill || a.Kind == model.KindPlugin {
				sizeTargets = append(sizeTargets, rr.Root)
			}
		}
	}

	var sizeMap map[string]int64
	var liveProcs []sysprobe.ProcessInfo
	if !s.opts.SkipLiveProbes {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			liveProcs = sysprobe.ProbeProcesses(context.Background())
		}()
		if forceFreshSizes {
			sysprobe.InvalidateSizeCache("")
			sizeMap = sysprobe.ComputeSizesConcurrent(sizeTargets, 4, 250*time.Millisecond)
			sysprobe.SaveSizeCache(s.store.HomeDir)
		} else {
			sizeMap = sysprobe.ComputeSizesFast(sizeTargets, s.store.HomeDir, func() {
				s.sizeGen.Add(1)
				s.invalidateStateCache()
			})
		}
		wg.Wait()
	} else {
		sizeMap = make(map[string]int64)
	}

	overview := OverviewStats{
		DuplicateCount: len(auditRep.DuplicateMCPs) + len(auditRep.DuplicateSkills),
	}
	driveMap := make(map[string]*DriveStat)
	locMap := make(map[string]*LocationStat)
	catMap := make(map[string]*CategoryStat)
	seenRootSize := make(map[string]bool)
	seenSoftSize := make(map[string]bool)
	seenDriveRoot := make(map[string]bool)
	seenLocRoot := make(map[string]bool)
	seenCatRoot := make(map[string]bool)
	var consumers []ConsumerStat
	type recentCand struct {
		id   string
		ts   string
		ai   bool
		soft bool
	}
	var recentCands []recentCand

	usageCache, _ := usage.LoadCached(s.store.HomeDir)
	updateCache, _ := upstream.LoadCached(s.store.HomeDir)
	idleDays := cfg.EffectiveIdleThresholdDays()
	nowUTC := time.Now().UTC()
	sizeByID := make(map[string]int64, len(assets))
	usageByID := make(map[string]usage.AssetUsage, len(assets))

	views := make([]AssetView, 0, len(assets))
	for i, a := range assets {
		if lvl, ok := issueLevel[a.ID]; ok {
			a.Health = lvl
		} else {
			a.Health = "ok"
		}
		if a.Health == "missing_path" {
			overview.StaleCount++
			overview.StaleIDs = append(overview.StaleIDs, a.ID)
		}
		if a.Harness != "" {
			harnessSet[a.Harness] = struct{}{}
		}

		rr := resolvedRoots[i]
		rootStr := rr.Root
		if rootStr == "" {
			rootStr = a.Path
		}
		diskBytes := a.Bytes
		if sz, ok := sizeMap[sysprobe.NormKey(rr.Root)]; ok && sz > 0 {
			diskBytes = sz
		}

		// Live running state & local Web URL for software/services.
		var running bool
		var runningPIDs []int
		var memBytes int64
		var webURL string
		var webAlive bool
		isSoftware := a.Kind == model.KindApp || a.Kind == model.KindRuntime || a.Kind == model.KindScript || a.Kind == model.KindService
		if isSoftware && !s.opts.SkipLiveProbes {
			if rr.Exists && rr.Root != "" && !rr.IsProtected {
				procScope := rr.Root
				// Auto-probed system binaries sharing a folder (e.g. sqlite3.exe inside platform-tools/) match only their own executable.
				if a.Source == "auto" && a.Scope == "system" && a.Path != "" {
					procScope = a.Path
				}
				matched := sysprobe.MatchProcessesInRoot(liveProcs, procScope)
				for _, p := range matched {
					running = true
					runningPIDs = append(runningPIDs, p.PID)
					memBytes += p.MemoryBytes
				}
			}
			if running || a.Kind == model.KindService || !rr.Exists {
				webURL, webAlive = sysprobe.DetectWebURL(a)
			} else {
				webURL, _ = sysprobe.ExtractWebURL(a)
			}
		}

		canLaunch := false
		if isSoftware && a.Path != "" && !isHeadlessCLIBinary(a) {
			ext := strings.ToLower(filepath.Ext(a.Path))
			if runtime.GOOS == "darwin" && ext == ".app" {
				if fi, serr := os.Stat(a.Path); serr == nil && fi.IsDir() {
					canLaunch = true
				}
			} else if ext == ".exe" || ext == ".bat" || ext == ".cmd" || ext == ".lnk" {
				if fi, serr := os.Stat(a.Path); serr == nil && !fi.IsDir() {
					canLaunch = true
				}
			}
		}

		drive := sysprobe.ExtractDrive(rootStr)
		bucket := sysprobe.ExtractLocationBucket(rootStr, s.homeDir)
		effTime := a.InstalledAt
		timeKind := "discovered"
		if effTime != "" || a.Source == "manual" {
			timeKind = "installed"
		}
		if effTime == "" {
			effTime = a.UpdatedAt
		}

		// Aggregate Overview stats
		var catKey, catLabel string
		switch a.Kind {
		case model.KindApp, model.KindRuntime, model.KindScript, model.KindService:
			overview.SoftwareCount++
			catKey, catLabel = "software", "软件与工具"
		case model.KindMCP:
			overview.MCPCount++
			catKey, catLabel = "mcp", "MCP"
		case model.KindSkill:
			overview.SkillCount++
			catKey, catLabel = "skill", "Skills"
		case model.KindPlugin:
			overview.PluginCount++
			catKey, catLabel = "plugin", "插件"
		case model.KindRule:
			overview.RuleCount++
			catKey, catLabel = "rule", "规则"
		default:
			catKey, catLabel = string(a.Kind), string(a.Kind)
		}
		isAIInstalled := a.InstalledBy != "" && !strings.EqualFold(a.InstalledBy, "manual")
		if isAIInstalled {
			overview.AIInstalledCount++
		}
		if running {
			overview.RunningCount++
		}

		rootKey := sysprobe.NormKey(rootStr)
		if diskBytes > 0 && rootKey != "" && !seenRootSize[rootKey] {
			seenRootSize[rootKey] = true
			overview.TotalDiskBytes += diskBytes
		}
		if isSoftware && diskBytes > 0 && rootKey != "" && !seenSoftSize[rootKey] {
			seenSoftSize[rootKey] = true
			overview.SoftwareDiskBytes += diskBytes
			consumers = append(consumers, ConsumerStat{
				ID:    a.ID,
				Name:  a.Name,
				Kind:  a.Kind,
				Root:  rootStr,
				Drive: drive,
				Bytes: diskBytes,
			})
		}

		if catKey != "" {
			cs, ok := catMap[catKey]
			if !ok {
				cs = &CategoryStat{Key: catKey, Label: catLabel}
				catMap[catKey] = cs
			}
			cs.Count++
			if diskBytes > 0 && rootKey != "" {
				ck := catKey + "|" + rootKey
				if !seenCatRoot[ck] {
					seenCatRoot[ck] = true
					cs.Bytes += diskBytes
				}
			}
		}

		if drive != "" {
			ds, ok := driveMap[drive]
			if !ok {
				ds = &DriveStat{Drive: drive}
				driveMap[drive] = ds
			}
			ds.Count++
			if diskBytes > 0 && rootKey != "" {
				dk := drive + "|" + rootKey
				if !seenDriveRoot[dk] {
					seenDriveRoot[dk] = true
					ds.Bytes += diskBytes
				}
			}
		}
		if bucket != "" {
			ls, ok := locMap[bucket]
			if !ok {
				ls = &LocationStat{Bucket: bucket}
				locMap[bucket] = ls
			}
			ls.Count++
			if diskBytes > 0 && rootKey != "" {
				lk := bucket + "|" + rootKey
				if !seenLocRoot[lk] {
					seenLocRoot[lk] = true
					ls.Bytes += diskBytes
				}
			}
		}
		if a.Source == "manual" || isAIInstalled {
			recentCands = append(recentCands, recentCand{id: a.ID, ts: effTime, ai: isAIInstalled, soft: isSoftware})
		}

		plan := uninstaller.BuildPlan(a, uOpts)
		canRemoveRecord := (a.Source == "manual" || a.Health == "missing_path") && !(usage.IsSelfKitAtlasAsset(a) && a.Health != "missing_path")
		sizeByID[a.ID] = diskBytes
		uCopy := usage.EvaluateAssetUsage(usageCache, a, idleDays, nowUTC)
		usageByID[a.ID] = uCopy
		var upPtr *upstream.UpdateInfo
		if updateCache != nil && updateCache.Items != nil {
			if uiInfo, ok := updateCache.Items[a.ID]; ok {
				cp := uiInfo
				upPtr = &cp
			}
		}
		views = append(views, AssetView{
			Asset:           a,
			ResolvedRoot:    rootStr,
			DiskBytes:       diskBytes,
			Running:         running,
			RunningPIDs:     runningPIDs,
			MemoryBytes:     memBytes,
			WebURL:          webURL,
			WebAlive:        webAlive,
			CanLaunch:       canLaunch,
			Drive:           drive,
			LocationBucket:  bucket,
			EffectiveTime:   effTime,
			TimeKind:        timeKind,
			CanUninstall:    plan.CanUninstall,
			CanRemoveRecord: canRemoveRecord,
			UninstallAction: string(plan.Action),
			BlockReason:     plan.BlockReason,
			BlockReasonEN:   plan.BlockReasonEN,
			UsageStats:      &uCopy,
			Update:          upPtr,
		})
	}

	// Finalize Overview sorted slices.
	overview.ExtensionCount = overview.MCPCount + overview.SkillCount + overview.PluginCount + overview.RuleCount

	for _, ds := range driveMap {
		overview.DriveBreakdown = append(overview.DriveBreakdown, *ds)
	}
	sort.Slice(overview.DriveBreakdown, func(i, j int) bool {
		if overview.DriveBreakdown[i].Bytes != overview.DriveBreakdown[j].Bytes {
			return overview.DriveBreakdown[i].Bytes > overview.DriveBreakdown[j].Bytes
		}
		return overview.DriveBreakdown[i].Drive < overview.DriveBreakdown[j].Drive
	})

	for _, cs := range catMap {
		overview.CategoryBreakdown = append(overview.CategoryBreakdown, *cs)
	}
	sort.Slice(overview.CategoryBreakdown, func(i, j int) bool {
		if overview.CategoryBreakdown[i].Bytes != overview.CategoryBreakdown[j].Bytes {
			return overview.CategoryBreakdown[i].Bytes > overview.CategoryBreakdown[j].Bytes
		}
		if overview.CategoryBreakdown[i].Count != overview.CategoryBreakdown[j].Count {
			return overview.CategoryBreakdown[i].Count > overview.CategoryBreakdown[j].Count
		}
		return overview.CategoryBreakdown[i].Key < overview.CategoryBreakdown[j].Key
	})

	for _, ls := range locMap {
		overview.LocationBreakdown = append(overview.LocationBreakdown, *ls)
	}
	sort.Slice(overview.LocationBreakdown, func(i, j int) bool {
		if overview.LocationBreakdown[i].Bytes != overview.LocationBreakdown[j].Bytes {
			return overview.LocationBreakdown[i].Bytes > overview.LocationBreakdown[j].Bytes
		}
		if overview.LocationBreakdown[i].Count != overview.LocationBreakdown[j].Count {
			return overview.LocationBreakdown[i].Count > overview.LocationBreakdown[j].Count
		}
		return overview.LocationBreakdown[i].Bucket < overview.LocationBreakdown[j].Bucket
	})
	if len(overview.LocationBreakdown) > 6 {
		overview.LocationBreakdown = overview.LocationBreakdown[:6]
	}

	sort.Slice(consumers, func(i, j int) bool {
		if consumers[i].Bytes != consumers[j].Bytes {
			return consumers[i].Bytes > consumers[j].Bytes
		}
		return consumers[i].Name < consumers[j].Name
	})
	if len(consumers) > 5 {
		consumers = consumers[:5]
	}
	overview.TopConsumers = consumers

	sort.Slice(recentCands, func(i, j int) bool {
		if recentCands[i].ts != recentCands[j].ts {
			return recentCands[i].ts > recentCands[j].ts
		}
		if recentCands[i].ai != recentCands[j].ai {
			return recentCands[i].ai
		}
		return recentCands[i].id < recentCands[j].id
	})
	for i := 0; i < len(recentCands) && i < 6; i++ {
		overview.RecentInstallIDs = append(overview.RecentInstallIDs, recentCands[i].id)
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

	histList, _ := uninstaller.LoadHistory(s.store.HomeDir)
	updateBackups, _ := upstream.LoadUpdateHistory(s.store.HomeDir)
	actSummary := usage.ComputeActivitySummaryFromMap(usageCache, usageByID, assets, sizeByID, idleDays, nowUTC)
	upSummary := upstream.ComputeSummary(updateCache, assets)

	// Stale-While-Revalidate background triggers (never block cold dashboard open):
	if !s.opts.SkipLiveProbes {
		if len(assets) > 0 {
			usageStale := usageCache == nil || usageCache.UpdatedAt == ""
			if !usageStale {
				prev := s.lastUsageCheckNano.Load()
				if prev == 0 || time.Since(time.Unix(0, prev)) >= 2500*time.Millisecond {
					usageStale = true
				}
			}
			if usageStale {
				s.lastUsageCheckNano.Store(time.Now().UnixNano())
				usage.RefreshAsync(usage.RefreshOptions{
					HomeDir:           s.store.HomeDir,
					UserHomeDir:       s.homeDir,
					IdleThresholdDays: idleDays,
				}, assets, func() {
					s.usageGen.Add(1)
					s.invalidateStateCache()
				})
			}
		}
		if cfg.AutoCheckUpdates && upstream.ShouldAutoCheck(updateCache, 24*time.Hour) {
			s.triggerAutoUpstreamCheck(assets)
		}
	}
	actSummary.Scanning = usage.IsRefreshing()

	plugStatus := adapter.InspectStatus(s.homeDir)
	sort.SliceStable(plugStatus, func(i, j int) bool {
		rank := func(p adapter.HarnessPlugStatus) int {
			if p.Plugged {
				return 0
			}
			if p.Detected {
				return 1
			}
			return 2
		}
		return rank(plugStatus[i]) < rank(plugStatus[j])
	})

	payload := StatePayload{
		Version:           s.opts.Version,
		Platform:          runtime.GOOS,
		RepoURL:           updater.RepoURL,
		ReleasesURL:       updater.ReleasesURL,
		IssuesURL:         updater.IssuesURL,
		StoreHome:         s.store.HomeDir,
		StoreRevision:     s.storeRevision(),
		WorkspaceDir:      wsDir,
		SidecarMode:       s.opts.SidecarMode,
		SnapshotUpdatedAt: snapUpdated,
		Harnesses:         harnesses,
		Overview:          overview,
		PlugStatus:        plugStatus,
		Assets:            views,
		Audit:             auditRep,
		Doctor:            docRep,
		Config:            cfg,
		HistoryCount:      len(histList),
		Activity:          actSummary,
		Updates:           upSummary,
		UpdateBackups:     updateBackups,
	}
	s.stateCache = payload
	s.stateCacheRev = payload.StoreRevision
	s.stateCacheAt = time.Now()
	s.stateCacheValid = len(assets) > 0 || s.opts.SkipAutoScan
	return payload, nil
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
	b.WriteString(a.InstallRoot)
	b.WriteByte('\x00')
	b.WriteString(a.InstallCmd)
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

func expandUserHome(raw, homeDir string) string {
	s := strings.TrimSpace(raw)
	if s == "" || homeDir == "" {
		return s
	}
	if s == "~" {
		return homeDir
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		return filepath.Join(homeDir, s[2:])
	}
	return s
}

func isHeadlessCLIBinary(a model.Asset) bool {
	if a.Kind == model.KindRuntime {
		return true
	}
	base := strings.ToLower(strings.TrimSuffix(filepath.Base(a.Path), filepath.Ext(a.Path)))
	switch base {
	case "gh", "git", "ffmpeg", "ffprobe", "adb", "fastboot", "sqlite3", "go", "node", "npm", "npx", "python", "python3", "pip", "uv", "cargo", "rustc", "java", "javac", "mvn", "gradle", "docker", "kubectl", "rg", "fd", "jq", "curl", "wget", "kitatlas":
		return true
	}
	for _, t := range a.Tags {
		if strings.EqualFold(strings.TrimSpace(t), "cli") {
			return true
		}
	}
	return false
}
