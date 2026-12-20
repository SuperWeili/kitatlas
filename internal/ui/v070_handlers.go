package ui

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/adapter"
	"github.com/SuperWeili/kitatlas/internal/bundle"
	"github.com/SuperWeili/kitatlas/internal/heal"
	kitsync "github.com/SuperWeili/kitatlas/internal/sync"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
	"github.com/SuperWeili/kitatlas/internal/usage"
)

const healCacheTTL = 60 * time.Second

func (s *Server) invalidateHealCache() {
	s.healCacheMu.Lock()
	s.healCacheRev = ""
	s.healCache = nil
	s.healCacheMu.Unlock()
}

func (s *Server) registryRevision() string {
	fi, err := os.Stat(s.store.RegistryPath())
	if err != nil {
		return "none"
	}
	return fmt.Sprintf("%d:%d", fi.ModTime().UnixNano(), fi.Size())
}

func (s *Server) handleSyncPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	from := strings.TrimSpace(r.URL.Query().Get("from"))
	to := strings.TrimSpace(r.URL.Query().Get("to"))
	if from == "" || to == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "from and to harness parameters are required"})
		return
	}
	prev, err := kitsync.Preview(kitsync.Request{
		HomeDir:     s.homeDir,
		StoreHome:   s.store.HomeDir,
		FromHarness: from,
		ToHarness:   to,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"preview": prev,
	})
}

func (s *Server) handleSyncApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		FromHarness  string   `json:"from_harness"`
		ToHarness    string   `json:"to_harness"`
		SkillNames   []string `json:"skill_names"`
		MCPNames     []string `json:"mcp_names"`
		AllSkills    bool     `json:"all_skills"`
		AllMCPs      bool     `json:"all_mcps"`
		Overwrite    bool     `json:"overwrite"`
		StripSecrets bool     `json:"strip_secrets"`
		DryRun       bool     `json:"dry_run"`
		Workspace    string   `json:"workspace"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if !req.AllSkills && !req.AllMCPs && len(req.SkillNames) == 0 && len(req.MCPNames) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请至少选择一项 Skill 或 MCP"})
		return
	}

	// Serialize harness config & skill mutations via syncMu without holding s.mu during filesystem I/O.
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	res, err := kitsync.Apply(kitsync.Request{
		HomeDir:      s.homeDir,
		StoreHome:    s.store.HomeDir,
		FromHarness:  req.FromHarness,
		ToHarness:    req.ToHarness,
		SkillNames:   req.SkillNames,
		MCPNames:     req.MCPNames,
		AllSkills:    req.AllSkills,
		AllMCPs:      req.AllMCPs,
		Overwrite:    req.Overwrite,
		StripSecrets: req.StripSecrets,
		DryRun:       req.DryRun,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	for _, it := range res.Items {
		if it.Status == "synced" && it.TargetPath != "" {
			sysprobe.InvalidateSizeCache(it.TargetPath)
		}
	}

	s.mu.Lock()
	wsDir := s.resolveWorkspace(req.Workspace)
	if !req.DryRun && res.Synced > 0 && !s.opts.SkipAutoScan {
		_, _ = s.runScanLocked(r.Context(), wsDir)
	}
	s.invalidateStateCacheLocked()
	state, serr := s.buildStateLockedOpts(wsDir, false)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"result":  res,
		"message": fmt.Sprintf("同步完成：成功 %d 项，跳过 %d 项，失败 %d 项", res.Synced, res.Skipped, res.Failed),
		"state":   state,
	})
}

func (s *Server) handleBundleExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req bundle.ExportOptions
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	s.mu.Lock()
	assets, err := s.store.LoadAll()
	cfg, cfgErr := s.store.LoadConfig()
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if cfgErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": cfgErr.Error()})
		return
	}
	uc, _ := usage.LoadCached(s.store.HomeDir)

	req.HomeDir = s.homeDir
	req.Version = s.opts.Version
	exp, err := bundle.Export(req, assets, uc, cfg)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"yaml":   exp.YAML,
		"counts": exp.Counts,
		"bundle": exp.Bundle,
	})
}

func (s *Server) handleBundleDiff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		YAML          string `json:"yaml"`
		TargetHarness string `json:"target_harness"`
		TargetOS      string `json:"target_os"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	b, err := bundle.ParseYAML(req.YAML)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	s.mu.Lock()
	assets, err := s.store.LoadAll()
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	targetHarness := strings.TrimSpace(req.TargetHarness)
	if targetHarness == "" {
		targetHarness = s.defaultTargetHarness()
	}

	rep := bundle.Diff(b, assets, bundle.DiffOptions{
		TargetOS:      strings.TrimSpace(req.TargetOS),
		TargetHarness: targetHarness,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"diff": rep,
	})
}

func (s *Server) handleBundleApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		YAML          string   `json:"yaml"`
		SelectedIDs   []string `json:"selected_ids"`
		TargetHarness string   `json:"target_harness"`
		OverwriteMCP  bool     `json:"overwrite_mcp"`
		Workspace     string   `json:"workspace"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if len(req.SelectedIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请至少选择一项可补齐的条目"})
		return
	}
	b, err := bundle.ParseYAML(req.YAML)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	s.mu.Lock()
	assets, err := s.store.LoadAll()
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	targetHarness := strings.TrimSpace(req.TargetHarness)
	if targetHarness == "" {
		targetHarness = s.defaultTargetHarness()
	}
	rep := bundle.Diff(b, assets, bundle.DiffOptions{
		TargetHarness: targetHarness,
	})

	// Execute package manager / MCP config writes outside s.mu so GET /api/state stays non-blocking.
	applyRes := bundle.Apply(r.Context(), rep, bundle.ApplyRequest{
		SelectedIDs:   req.SelectedIDs,
		TargetHarness: targetHarness,
		HomeDir:       s.homeDir,
		StoreHome:     s.store.HomeDir,
		OverwriteMCP:  req.OverwriteMCP,
		ExecFn:        s.bundleExecFn,
	})

	s.mu.Lock()
	wsDir := s.resolveWorkspace(req.Workspace)
	if applyRes.Applied > 0 && !s.opts.SkipAutoScan {
		_, _ = s.runScanLocked(r.Context(), wsDir)
	}
	s.invalidateStateCacheLocked()
	state, serr := s.buildStateLockedOpts(wsDir, false)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"result":  applyRes,
		"message": fmt.Sprintf("补齐完成：成功 %d 项，跳过 %d 项，失败 %d 项", applyRes.Applied, applyRes.Skipped, applyRes.Failed),
		"state":   state,
	})
}

func (s *Server) handleHealCandidates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	regRev := s.registryRevision()
	s.healCacheMu.Lock()
	if s.healCacheRev == regRev && time.Since(s.healCacheAt) < healCacheTTL && s.healCache != nil {
		cached := append([]heal.Candidate(nil), s.healCache...)
		s.healCacheMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "candidates": cached})
		return
	}
	s.healCacheMu.Unlock()

	s.mu.Lock()
	assets, err := s.store.LoadRegistry()
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	opts := heal.Options{HomeDir: s.homeDir}
	if s.opts.SkipLiveProbes {
		noHost := false
		opts.AllowHostSystemApp = &noHost
	}
	cands := heal.FindCandidates(r.Context(), assets, opts)
	if cands == nil {
		cands = []heal.Candidate{}
	}

	s.healCacheMu.Lock()
	s.healCacheRev = regRev
	s.healCacheAt = time.Now()
	s.healCache = append([]heal.Candidate(nil), cands...)
	s.healCacheMu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"candidates": cands,
	})
}

func (s *Server) handleHealApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		AssetID        string `json:"asset_id"`
		NewPath        string `json:"new_path"`
		NewInstallRoot string `json:"new_install_root"`
		NewUninstall   string `json:"new_uninstall"`
		Workspace      string `json:"workspace"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	assetID := strings.TrimSpace(req.AssetID)
	if assetID == "" || strings.TrimSpace(req.NewPath) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "asset_id and new_path are required"})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	updated, err := heal.Apply(s.store, assetID, heal.Candidate{
		AssetID:        assetID,
		NewPath:        req.NewPath,
		NewInstallRoot: req.NewInstallRoot,
		NewUninstall:   req.NewUninstall,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}

	s.invalidateHealCache()
	s.invalidateStateCacheLocked()
	wsDir := s.resolveWorkspace(req.Workspace)
	state, serr := s.buildStateLockedOpts(wsDir, false)
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"asset":   updated,
		"message": fmt.Sprintf("已将「%s」路径修复为 %s", updated.Name, updated.Path),
		"state":   state,
	})
}

func (s *Server) defaultTargetHarness() string {
	for _, ps := range adapter.InspectStatus(s.homeDir) {
		if ps.Plugged || ps.Detected {
			if norm, err := kitsync.NormalizeHarness(ps.Harness); err == nil {
				return norm
			}
		}
	}
	return "antigravity"
}
