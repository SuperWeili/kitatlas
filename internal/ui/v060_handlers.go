package ui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
	"github.com/SuperWeili/kitatlas/internal/uninstaller"
	"github.com/SuperWeili/kitatlas/internal/upstream"
	"github.com/SuperWeili/kitatlas/internal/usage"
)

func (s *Server) triggerAutoUpstreamCheck(assets []model.Asset) {
	if !s.autoUpChecking.CompareAndSwap(false, true) {
		return
	}
	assetsCopy := make([]model.Asset, len(assets))
	copy(assetsCopy, assets)
	go func() {
		defer s.autoUpChecking.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		_, err := s.upstreamCheckFn(ctx, upstream.CheckOptions{
			HomeDir:     s.store.HomeDir,
			UserHomeDir: s.homeDir,
		}, assetsCopy)
		if err == nil {
			s.updateGen.Add(1)
			s.invalidateStateCache()
		}
	}()
}

func (s *Server) handleUpstreamCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ID        string `json:"id"`
		Force     bool   `json:"force"`
		Workspace string `json:"workspace"`
	}
	_ = decodeJSON(w, r, &req)

	s.mu.Lock()
	assets, err := s.store.LoadAll()
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	var filterIDs []string
	if id := strings.TrimSpace(req.ID); id != "" {
		filterIDs = []string{id}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	cache, err := s.upstreamCheckFn(ctx, upstream.CheckOptions{
		HomeDir:     s.store.HomeDir,
		UserHomeDir: s.homeDir,
		AssetIDs:    filterIDs,
		Force:       req.Force || len(filterIDs) > 0,
	}, assets)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}

	s.updateGen.Add(1)
	s.mu.Lock()
	s.invalidateStateCacheLocked()
	wsDir := s.resolveWorkspace(req.Workspace)
	state, serr := s.buildStateLocked(wsDir)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}

	sum := upstream.ComputeSummary(cache, assets)
	msg := fmt.Sprintf("检查完成：已扫描 %d 项，发现 %d 项可更新", sum.CheckedCount, sum.AvailableCount)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"summary": sum,
		"message": msg,
		"state":   state,
	})
}

func (s *Server) handleUpstreamApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ID         string `json:"id"`
		SkipBackup bool   `json:"skip_backup"`
		Workspace  string `json:"workspace"`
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

	// Per-asset concurrency guard: rejects concurrent updates/rollbacks/uninstalls on the same asset (409)
	// without holding s.mu so GET /api/state stays completely non-blocking.
	if !s.tryLockAssetMutation(id) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "该资产正在更新、回滚或卸载中，请稍候"})
		return
	}
	defer s.unlockAssetMutation(id)

	asset, ok, err := s.findAssetByID(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "asset not found"})
		return
	}

	cache, _ := upstream.LoadCached(s.store.HomeDir)
	info, exists := cache.Items[id]
	if !exists {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请先检查更新后再执行更新"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	res, err := s.upstreamApplyFn(ctx, upstream.CheckOptions{
		HomeDir:     s.store.HomeDir,
		UserHomeDir: s.homeDir,
		SkipBackup:  req.SkipBackup,
	}, asset, info)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	if res.TargetPath != "" {
		sysprobe.InvalidateSizeCache(res.TargetPath)
	}
	if asset.Path != "" {
		sysprobe.InvalidateSizeCache(asset.Path)
	}

	s.updateGen.Add(1)
	s.mu.Lock()
	wsDir := s.resolveWorkspace(req.Workspace)
	_, _ = s.runScanLocked(r.Context(), wsDir)
	s.invalidateStateCacheLocked()
	state, serr := s.buildStateLockedOpts(wsDir, !s.opts.SkipLiveProbes)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"result":  res,
		"message": res.Message,
		"state":   state,
	})
}

func (s *Server) handleUpstreamProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id is required"})
		return
	}
	prog, ok := upstream.GetApplyProgress(id)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"active": false,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"progress": prog,
		"active":   prog.Active,
	})
}

func (s *Server) handleUpstreamClearBackups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
	}
	_ = decodeJSON(w, r, &req)

	removed, err := upstream.ClearAllUpdateBackups(s.store.HomeDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	s.updateGen.Add(1)
	s.mu.Lock()
	s.invalidateStateCacheLocked()
	wsDir := s.resolveWorkspace(req.Workspace)
	state, serr := s.buildStateLocked(wsDir)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	msg := "当前没有可清理的更新备份"
	if removed > 0 {
		msg = fmt.Sprintf("已清空 %d 份更新备份目录", removed)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"removed": removed,
		"message": msg,
		"state":   state,
	})
}

func (s *Server) handleUpstreamRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		BackupID  string `json:"backup_id"`
		Workspace string `json:"workspace"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	bid := strings.TrimSpace(req.BackupID)
	if bid == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "backup_id is required"})
		return
	}

	// Acquire the per-asset mutation lock using the backup record's AssetID to prevent
	// concurrent rollback/update/uninstall races on the same directory.
	var lockAssetID string
	if hist, herr := upstream.LoadUpdateHistory(s.store.HomeDir); herr == nil {
		for _, rec := range hist {
			if rec.ID == bid {
				lockAssetID = rec.AssetID
				break
			}
		}
	}
	if lockAssetID != "" {
		if !s.tryLockAssetMutation(lockAssetID) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "该资产正在更新或卸载中，请稍候再回滚"})
			return
		}
		defer s.unlockAssetMutation(lockAssetID)
	}

	rec, err := upstream.RollbackUpdate(s.store.HomeDir, bid)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if rec.TargetPath != "" {
		sysprobe.InvalidateSizeCache(rec.TargetPath)
	}

	s.updateGen.Add(1)
	s.mu.Lock()
	wsDir := s.resolveWorkspace(req.Workspace)
	_, _ = s.runScanLocked(r.Context(), wsDir)
	s.invalidateStateCacheLocked()
	state, serr := s.buildStateLockedOpts(wsDir, !s.opts.SkipLiveProbes)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"record":  rec,
		"message": fmt.Sprintf("已将「%s」回滚至更新前版本", rec.AssetName),
		"state":   state,
	})
}

func (s *Server) handleUpstreamIgnore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		ID        string `json:"id"`
		Ignore    bool   `json:"ignore"`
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

	if _, err := upstream.SetIgnored(s.store.HomeDir, id, req.Ignore); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	s.updateGen.Add(1)
	s.mu.Lock()
	s.invalidateStateCacheLocked()
	wsDir := s.resolveWorkspace(req.Workspace)
	state, serr := s.buildStateLocked(wsDir)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	msg := "已忽略此版本更新提醒"
	if !req.Ignore {
		msg = "已恢复此版本更新提醒"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": msg,
		"state":   state,
	})
}

func (s *Server) handleUsageRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		Workspace string `json:"workspace"`
	}
	_ = decodeJSON(w, r, &req)

	s.mu.Lock()
	cfg, _ := s.store.LoadConfig()
	assets, err := s.store.LoadAll()
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	_, res, err := usage.RefreshSync(usage.RefreshOptions{
		HomeDir:           s.store.HomeDir,
		UserHomeDir:       s.homeDir,
		IdleThresholdDays: cfg.EffectiveIdleThresholdDays(),
	}, assets)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	s.usageGen.Add(1)
	s.mu.Lock()
	s.invalidateStateCacheLocked()
	wsDir := s.resolveWorkspace(req.Workspace)
	state, serr := s.buildStateLocked(wsDir)
	s.mu.Unlock()
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"files_scanned": res.FilesScanned,
		"events_added":  res.EventsAdded,
		"has_more":      res.HasMore,
		"duration_ms":   res.DurationMS,
		"message":       fmt.Sprintf("活跃统计已刷新（扫描 %d 个日志，新增 %d 次记录，耗时 %d ms）", res.FilesScanned, res.EventsAdded, res.DurationMS),
		"state":         state,
	})
}

func (s *Server) handleMCPDisableIdle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	var req struct {
		IDs       []string `json:"ids"`
		Workspace string   `json:"workspace"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if len(req.IDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "ids is required"})
		return
	}

	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()

	assets, err := s.store.LoadAll()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	byID := make(map[string]model.Asset, len(assets))
	for _, a := range assets {
		byID[a.ID] = a
	}

	disabledCount := 0
	savedTokens := 0
	var failed []string
	for _, rawID := range req.IDs {
		id := strings.TrimSpace(rawID)
		a, ok := byID[id]
		if !ok || a.Kind != model.KindMCP || !a.Enabled {
			continue
		}
		if usage.IsSelfKitAtlasAsset(a) {
			continue // Never disable KitAtlas itself via bulk idle sweep.
		}
		if _, terr := uninstaller.ToggleMCP(a, false); terr != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", a.Name, terr))
			continue
		}
		disabledCount++
		savedTokens += a.EstimatedTokens
	}

	wsDir := s.resolveWorkspace(req.Workspace)
	if disabledCount > 0 {
		_, _ = s.runScanLocked(r.Context(), wsDir)
	}
	s.invalidateStateCacheLocked()
	state, serr := s.buildStateLocked(wsDir)
	if serr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": serr.Error()})
		return
	}

	msg := fmt.Sprintf("已原地停用 %d 个长期闲置 MCP（已保留 .kitatlas.bak 备份）", disabledCount)
	if savedTokens > 0 {
		msg = fmt.Sprintf("已原地停用 %d 个长期闲置 MCP（每轮释放约 %d tokens，已保留 .kitatlas.bak 备份）", disabledCount, savedTokens)
	}
	if len(failed) > 0 {
		msg += fmt.Sprintf("；%d 项跳过", len(failed))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"disabled_count": disabledCount,
		"saved_tokens":   savedTokens,
		"failed":         failed,
		"message":        msg,
		"state":          state,
	})
}
