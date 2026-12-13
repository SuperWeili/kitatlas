package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/store"
)

const (
	defaultGitHubRaw      = "https://raw.githubusercontent.com"
	DefaultBackupMaxAge   = 7 * 24 * time.Hour
	DefaultBackupMaxCount = 10
	maxSkillDepth         = 12
	maxSkillFiles         = 300
	maxSkillTotalBytes    = 50 << 20 // 50 MiB
	maxDownloadWorkers    = 6
)

var (
	historyMu        sync.Mutex
	applyProgressMu  sync.Mutex
	applyProgressMap = make(map[string]ApplyProgress)
)

// GetApplyProgress returns the latest live progress snapshot for an asset update, if any.
func GetApplyProgress(assetID string) (ApplyProgress, bool) {
	applyProgressMu.Lock()
	defer applyProgressMu.Unlock()
	p, ok := applyProgressMap[strings.TrimSpace(assetID)]
	return p, ok
}

func setApplyProgress(assetID, phase, msg string, done, total, percent int, active bool) {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	applyProgressMu.Lock()
	applyProgressMap[assetID] = ApplyProgress{
		AssetID:   assetID,
		Phase:     phase,
		Message:   msg,
		Done:      done,
		Total:     total,
		Percent:   percent,
		Active:    active,
		UpdatedAt: model.NowRFC3339(),
	}
	applyProgressMu.Unlock()
}

// HistoryPath returns $KITATLAS_HOME/update_history.json.
func HistoryPath(homeDir string) string {
	return filepath.Join(homeDir, "update_history.json")
}

// BackupsDir returns $KITATLAS_HOME/backups/updates.
func BackupsDir(homeDir string) string {
	return filepath.Join(homeDir, "backups", "updates")
}

// StagingRootDir returns an isolated temporary staging root inside $KITATLAS_HOME/tmp
// (or os.TempDir when homeDir is empty) so downloads NEVER touch live user skill folders.
func StagingRootDir(homeDir string) string {
	if strings.TrimSpace(homeDir) != "" {
		dir := filepath.Join(homeDir, "tmp")
		if os.MkdirAll(dir, 0o755) == nil {
			return dir
		}
	}
	return os.TempDir()
}

// PruneStaleStagingDirs sweeps crashed/abandoned skill-stage-* folders older than maxAge.
func PruneStaleStagingDirs(homeDir string, maxAge time.Duration) int {
	if strings.TrimSpace(homeDir) == "" {
		return 0
	}
	if maxAge <= 0 {
		maxAge = time.Hour
	}
	tmpRoot := filepath.Join(homeDir, "tmp")
	entries, err := os.ReadDir(tmpRoot)
	if err != nil {
		return 0
	}
	now := time.Now()
	removed := 0
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "skill-stage-") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if now.Sub(fi.ModTime()) >= maxAge {
			if os.RemoveAll(filepath.Join(tmpRoot, e.Name())) == nil {
				removed++
			}
		}
	}
	return removed
}

// LoadUpdateHistory loads persisted backup records for one-click rollback.
func LoadUpdateHistory(homeDir string) ([]UpdateBackupRecord, error) {
	historyMu.Lock()
	defer historyMu.Unlock()
	return loadHistoryLocked(homeDir)
}

func loadHistoryLocked(homeDir string) ([]UpdateBackupRecord, error) {
	data, err := os.ReadFile(HistoryPath(homeDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var records []UpdateBackupRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, nil
	}
	for i := range records {
		records[i].CanRollback = false
		if !records[i].RolledBack && records[i].BackupDir != "" {
			if _, serr := os.Stat(records[i].BackupDir); serr == nil {
				records[i].CanRollback = true
			}
		}
	}
	return records, nil
}

func appendHistoryRecord(homeDir string, rec UpdateBackupRecord) error {
	historyMu.Lock()
	defer historyMu.Unlock()
	records, _ := loadHistoryLocked(homeDir)
	records = append([]UpdateBackupRecord{rec}, records...)
	if len(records) > 50 {
		records = records[:50]
	}
	data, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	return store.AtomicWrite(HistoryPath(homeDir), data)
}

// PruneUpdateBackups enforces a bounded, self-cleaning backup lifecycle:
//   - removes backup directories older than maxAge (default 7 days)
//   - keeps at most 1 active backup directory per AssetID (latest wins)
//   - caps total active backup directories globally to maxKeep (default 10)
//   - sweeps any orphaned directories inside $KITATLAS_HOME/backups/updates/
func PruneUpdateBackups(homeDir string, maxAge time.Duration, maxKeep int) int {
	if strings.TrimSpace(homeDir) == "" {
		return 0
	}
	if maxAge <= 0 {
		maxAge = DefaultBackupMaxAge
	}
	if maxKeep <= 0 {
		maxKeep = DefaultBackupMaxCount
	}

	historyMu.Lock()
	defer historyMu.Unlock()

	records, _ := loadHistoryLocked(homeDir)
	now := time.Now().UTC()
	seenAsset := make(map[string]bool)
	activeDirs := make(map[string]bool)
	keptActive := 0
	removed := 0
	changed := false

	for i := range records {
		r := &records[i]
		if r.BackupDir == "" {
			continue
		}
		dirExists := false
		if _, err := os.Stat(r.BackupDir); err == nil {
			dirExists = true
		}
		if r.RolledBack || !dirExists {
			if dirExists {
				if os.RemoveAll(r.BackupDir) == nil {
					removed++
				}
			}
			if r.CanRollback {
				r.CanRollback = false
				changed = true
			}
			continue
		}

		expired := false
		if t, ok := parseTimeLoose(r.CreatedAt); ok && now.Sub(t) > maxAge {
			expired = true
		}
		dupAsset := seenAsset[r.AssetID]
		overCap := keptActive >= maxKeep

		if expired || dupAsset || overCap {
			if os.RemoveAll(r.BackupDir) == nil {
				removed++
			}
			r.CanRollback = false
			changed = true
			continue
		}

		seenAsset[r.AssetID] = true
		keptActive++
		r.CanRollback = true
		activeDirs[strings.ToLower(filepath.Clean(r.BackupDir))] = true
	}

	// Sweep orphaned backup folders left by interrupted or older failed runs.
	bRoot := BackupsDir(homeDir)
	if entries, err := os.ReadDir(bRoot); err == nil {
		for _, e := range entries {
			full := filepath.Join(bRoot, e.Name())
			key := strings.ToLower(filepath.Clean(full))
			if !activeDirs[key] {
				if os.RemoveAll(full) == nil {
					removed++
				}
			}
		}
	}

	if changed {
		if data, err := json.MarshalIndent(records, "", "  "); err == nil {
			_ = store.AtomicWrite(HistoryPath(homeDir), data)
		}
	}
	return removed
}

// ClearAllUpdateBackups removes every stored update backup folder and marks records non-rollbackable.
func ClearAllUpdateBackups(homeDir string) (int, error) {
	if strings.TrimSpace(homeDir) == "" {
		return 0, nil
	}
	historyMu.Lock()
	defer historyMu.Unlock()

	removed := 0
	bRoot := BackupsDir(homeDir)
	if entries, err := os.ReadDir(bRoot); err == nil {
		for _, e := range entries {
			if os.RemoveAll(filepath.Join(bRoot, e.Name())) == nil {
				removed++
			}
		}
	}
	records, _ := loadHistoryLocked(homeDir)
	if len(records) > 0 {
		for i := range records {
			records[i].CanRollback = false
		}
		if data, err := json.MarshalIndent(records, "", "  "); err == nil {
			_ = store.AtomicWrite(HistoryPath(homeDir), data)
		}
	}
	return removed, nil
}

// ApplyUpdate safely updates a Skill (skill-lock), Git repo, or npm global package.
// Downloads and verifies into a temporary staging directory FIRST so failed updates
// never touch the installed directory or leave orphaned backups on disk.
func ApplyUpdate(ctx context.Context, opts CheckOptions, a model.Asset, info UpdateInfo) (ApplyResult, error) {
	if !info.CanAutoApply {
		return ApplyResult{}, fmt.Errorf("资产 %s 属于受保护的系统/GUI 类型，请按更新说明手动升级", a.Name)
	}
	if strings.TrimSpace(opts.GitHubAPIBase) == "" {
		opts.GitHubAPIBase = defaultGitHubAPI
	}
	if strings.TrimSpace(opts.GitHubRawBase) == "" {
		opts.GitHubRawBase = defaultGitHubRaw
	}
	userHome := strings.TrimSpace(opts.UserHomeDir)
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}

	res := ApplyResult{
		AssetID:   a.ID,
		AssetName: a.Name,
		Provider:  info.Provider,
		FromRef:   info.CurrentRef,
		ToRef:     info.LatestRef,
	}

	setApplyProgress(a.ID, "listing", "正在准备更新...", 0, 0, 5, true)

	switch info.Provider {
	case ProviderSkillLock:
		targetDir := resolveSkillTargetDir(a)
		if targetDir == "" {
			setApplyProgress(a.ID, "error", "无法定位 Skill 目录", 0, 0, 0, false)
			return res, fmt.Errorf("无法定位 Skill 目录: %s", a.Path)
		}

		// Step 1: Download & verify completely inside a temp staging directory FIRST.
		// If anything fails here, targetDir is untouched and ZERO backup is created.
		stageDir, fileCount, err := stageSkillLockUpdate(ctx, opts, a.ID, info, targetDir)
		if err != nil {
			setApplyProgress(a.ID, "error", err.Error(), 0, 0, 0, false)
			return res, fmt.Errorf("下载更新失败（原文件未改动）: %w", err)
		}
		defer os.RemoveAll(stageDir)

		// Step 2: Optional rolling rollback backup (auto-pruned after 7d, max 1 per asset).
		setApplyProgress(a.ID, "applying", "正在校验并应用新版本...", fileCount, fileCount, 92, true)
		prevLockUpdatedAt := readSkillLockUpdatedAt(userHome, a.Name)
		var backupID, backupDir string
		if !opts.SkipBackup && strings.TrimSpace(opts.HomeDir) != "" {
			backupID, backupDir, err = createDirBackup(opts.HomeDir, a.ID, targetDir)
			if err != nil {
				setApplyProgress(a.ID, "error", "创建回滚备份失败", fileCount, fileCount, 0, false)
				return res, fmt.Errorf("创建更新前备份失败: %w", err)
			}
		}

		if err := replaceDirectoryContents(stageDir, targetDir); err != nil {
			if backupDir != "" {
				_ = restoreDirFromBackup(backupDir, targetDir)
				_ = os.RemoveAll(backupDir)
			}
			setApplyProgress(a.ID, "error", "替换目录失败", fileCount, fileCount, 0, false)
			return res, fmt.Errorf("替换文件失败（已自动保持旧版本）: %w", err)
		}
		touchSkillLockTimestamp(userHome, a.Name, info.LatestRef)

		if backupDir != "" {
			rec := UpdateBackupRecord{
				ID:                backupID,
				AssetID:           a.ID,
				AssetName:         a.Name,
				Provider:          info.Provider,
				TargetPath:        targetDir,
				BackupDir:         backupDir,
				FromRef:           info.CurrentRef,
				ToRef:             info.LatestRef,
				PrevLockUpdatedAt: prevLockUpdatedAt,
				UserHome:          userHome,
				CreatedAt:         model.NowRFC3339(),
				CanRollback:       true,
			}
			_ = appendHistoryRecord(opts.HomeDir, rec)
			PruneUpdateBackups(opts.HomeDir, DefaultBackupMaxAge, DefaultBackupMaxCount)
		}

		markAppliedInCache(opts.HomeDir, a.ID, info.LatestRef)
		setApplyProgress(a.ID, "done", "更新完成", fileCount, fileCount, 100, false)
		res.TargetPath = targetDir
		res.BackupID = backupID
		res.Updated = true
		if backupID != "" {
			res.Message = fmt.Sprintf("已更新 %s（共 %d 个文件，旧版自动保留 7 天可回滚）", a.Name, fileCount)
		} else {
			res.Message = fmt.Sprintf("已更新 %s（共 %d 个文件）", a.Name, fileCount)
		}
		return res, nil

	case ProviderGit:
		gitDir := findGitDir(a)
		if gitDir == "" {
			setApplyProgress(a.ID, "error", "未找到有效 Git 目录", 0, 0, 0, false)
			return res, fmt.Errorf("未找到有效 Git 目录")
		}
		setApplyProgress(a.ID, "listing", "正在检查本地 Git 工作区...", 0, 0, 20, true)
		stCmd := exec.CommandContext(ctx, "git", "-C", gitDir, "status", "--porcelain")
		hideCommandWindow(stCmd)
		stOut, err := stCmd.Output()
		if err != nil {
			setApplyProgress(a.ID, "error", "检查 Git 状态失败", 0, 0, 0, false)
			return res, fmt.Errorf("检查 Git 工作区状态失败: %w", err)
		}
		if strings.TrimSpace(string(stOut)) != "" {
			setApplyProgress(a.ID, "error", "本地存在未提交改动", 0, 0, 0, false)
			return res, fmt.Errorf("本地目录存在未提交改动，为防止覆盖已取消自动更新")
		}
		var backupID, backupDir string
		if !opts.SkipBackup && strings.TrimSpace(opts.HomeDir) != "" {
			backupID, backupDir, err = createDirBackup(opts.HomeDir, a.ID, gitDir)
			if err != nil {
				setApplyProgress(a.ID, "error", "创建备份失败", 0, 0, 0, false)
				return res, fmt.Errorf("创建更新前备份失败: %w", err)
			}
		}
		setApplyProgress(a.ID, "downloading", "正在执行 git pull --ff-only...", 0, 0, 55, true)
		pullCmd := exec.CommandContext(ctx, "git", "-C", gitDir, "pull", "--ff-only")
		hideCommandWindow(pullCmd)
		if out, err := pullCmd.CombinedOutput(); err != nil {
			if backupDir != "" {
				_ = restoreDirFromBackup(backupDir, gitDir)
				_ = os.RemoveAll(backupDir)
			}
			setApplyProgress(a.ID, "error", "git pull 失败", 0, 0, 0, false)
			return res, fmt.Errorf("git pull --ff-only 失败（已自动保持旧版本）: %s", strings.TrimSpace(string(out)))
		}
		if backupDir != "" {
			rec := UpdateBackupRecord{
				ID:          backupID,
				AssetID:     a.ID,
				AssetName:   a.Name,
				Provider:    info.Provider,
				TargetPath:  gitDir,
				BackupDir:   backupDir,
				FromRef:     info.CurrentRef,
				ToRef:       info.LatestRef,
				CreatedAt:   model.NowRFC3339(),
				CanRollback: true,
			}
			_ = appendHistoryRecord(opts.HomeDir, rec)
			PruneUpdateBackups(opts.HomeDir, DefaultBackupMaxAge, DefaultBackupMaxCount)
		}
		markAppliedInCache(opts.HomeDir, a.ID, info.LatestRef)
		setApplyProgress(a.ID, "done", "更新完成", 1, 1, 100, false)
		res.TargetPath = gitDir
		res.BackupID = backupID
		res.Updated = true
		res.Message = fmt.Sprintf("已通过 Git 快进更新 %s 至 %s（旧版自动保留 7 天）", a.Name, info.LatestRef)
		return res, nil

	case ProviderNPM:
		pkg := strings.TrimSpace(info.SourceRepo)
		if pkg == "" || strings.ContainsAny(pkg, ";&|`$()<>") {
			setApplyProgress(a.ID, "error", "无效的 npm 包名", 0, 0, 0, false)
			return res, fmt.Errorf("无效的 npm 包名: %q", pkg)
		}
		setApplyProgress(a.ID, "downloading", "正在执行 npm install -g "+pkg+"@latest...", 0, 0, 45, true)
		npmBin := "npm"
		if runtime.GOOS == "windows" {
			npmBin = "npm.cmd"
		}
		cmd := exec.CommandContext(ctx, npmBin, "install", "-g", pkg+"@latest")
		hideCommandWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			setApplyProgress(a.ID, "error", "npm 更新失败", 0, 0, 0, false)
			return res, fmt.Errorf("npm 更新失败: %s", strings.TrimSpace(string(out)))
		}
		markAppliedInCache(opts.HomeDir, a.ID, info.LatestRef)
		setApplyProgress(a.ID, "done", "更新完成", 1, 1, 100, false)
		res.Updated = true
		res.Message = fmt.Sprintf("已更新 npm 包 %s 至 v%s", pkg, info.LatestRef)
		return res, nil

	default:
		setApplyProgress(a.ID, "error", "暂不支持自动更新类型", 0, 0, 0, false)
		return res, fmt.Errorf("暂不支持自动更新类型: %s", info.Provider)
	}
}

// RollbackUpdate restores a directory from a previously saved pre-update backup.
func RollbackUpdate(homeDir, backupID string) (UpdateBackupRecord, error) {
	historyMu.Lock()
	records, err := loadHistoryLocked(homeDir)
	historyMu.Unlock()
	if err != nil {
		return UpdateBackupRecord{}, err
	}
	idx := -1
	for i, r := range records {
		if r.ID == backupID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return UpdateBackupRecord{}, fmt.Errorf("未找到备份记录: %s", backupID)
	}
	rec := records[idx]
	if rec.BackupDir == "" || rec.TargetPath == "" {
		return rec, fmt.Errorf("备份路径缺失")
	}
	if err := restoreDirFromBackup(rec.BackupDir, rec.TargetPath); err != nil {
		return rec, fmt.Errorf("恢复备份失败: %w", err)
	}
	if rec.Provider == ProviderSkillLock && rec.PrevLockUpdatedAt != "" {
		uh := rec.UserHome
		if uh == "" {
			uh, _ = os.UserHomeDir()
		}
		restoreSkillLockTimestamp(uh, rec.AssetName, rec.PrevLockUpdatedAt)
	}
	_ = os.RemoveAll(rec.BackupDir)

	historyMu.Lock()
	records[idx].RolledBack = true
	records[idx].CanRollback = false
	data, _ := json.MarshalIndent(records, "", "  ")
	_ = store.AtomicWrite(HistoryPath(homeDir), data)
	historyMu.Unlock()

	cacheMu.Lock()
	if c, cerr := loadCacheLocked(homeDir); cerr == nil {
		delete(c.AppliedRefs, rec.AssetID)
		delete(c.SyncedTreeSHAs, rec.AssetID)
		if info, ok := c.Items[rec.AssetID]; ok {
			info.CurrentRef = rec.FromRef
			if info.LatestRef != "" && info.LatestRef != rec.FromRef {
				info.HasUpdate = true
			}
			c.Items[rec.AssetID] = info
		}
		_ = saveCacheLocked(homeDir, c)
	}
	cacheMu.Unlock()

	return records[idx], nil
}

func markAppliedInCache(homeDir, assetID, latestRef string) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	c, err := loadCacheLocked(homeDir)
	if err != nil {
		return
	}
	if latestRef != "" {
		c.AppliedRefs[assetID] = latestRef
	}
	if info, ok := c.Items[assetID]; ok {
		info.CurrentRef = latestRef
		info.HasUpdate = false
		info.Ignored = false
		c.Items[assetID] = info
	}
	_ = saveCacheLocked(homeDir, c)
}

func resolveSkillTargetDir(a model.Asset) string {
	p := strings.TrimSpace(a.Path)
	if p == "" {
		return ""
	}
	fi, err := os.Stat(p)
	if err == nil && fi.IsDir() {
		return p
	}
	if strings.EqualFold(filepath.Base(p), "SKILL.md") {
		return filepath.Dir(p)
	}
	return ""
}

type ghContentItem struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	DownloadURL string `json:"download_url"`
}

type downloadTask struct {
	RelPath string
	URL     string
}

func stageSkillLockUpdate(ctx context.Context, opts CheckOptions, assetID string, info UpdateInfo, targetDir string) (string, int, error) {
	skillDir := strings.TrimSpace(info.SkillPath)
	if strings.HasSuffix(strings.ToLower(skillDir), "/skill.md") {
		skillDir = skillDir[:len(skillDir)-len("/skill.md")]
	}
	skillDir = strings.Trim(skillDir, "/")
	if info.SourceRepo == "" || skillDir == "" {
		return "", 0, fmt.Errorf("缺少上游 Skill 路径元数据")
	}

	client := opts.HTTPClient
	if client == nil {
		client = newHTTPClient(25 * time.Second)
	}
	ghToken := resolveGitHubToken()

	setApplyProgress(assetID, "listing", "正在获取上游文件清单...", 0, 0, 10, true)
	tasks, err := listSkillFilesViaGitTree(ctx, client, opts.GitHubAPIBase, opts.GitHubRawBase, ghToken, info.SourceRepo, skillDir)
	if err != nil || len(tasks) == 0 {
		// Graceful fallback to recursive /contents/ API (also supports custom mock servers or truncated monorepos).
		tasks, err = listSkillFilesViaContents(ctx, client, opts.GitHubAPIBase, ghToken, info.SourceRepo, skillDir, "", 0)
		if err != nil {
			return "", 0, err
		}
	}
	if len(tasks) == 0 {
		return "", 0, fmt.Errorf("上游 Skill 目录为空")
	}
	if len(tasks) > maxSkillFiles {
		return "", 0, fmt.Errorf("上游 Skill 文件数超过安全上限（%d）", maxSkillFiles)
	}

	// Stage downloads inside KitAtlas's private tmp dir — NEVER inside the user's live skills folder!
	stageDir, err := os.MkdirTemp(StagingRootDir(opts.HomeDir), "skill-stage-*")
	if err != nil {
		return "", 0, err
	}

	if err := downloadTasksConcurrent(ctx, client, opts.GitHubAPIBase, ghToken, assetID, tasks, stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", 0, err
	}
	if _, err := os.Stat(filepath.Join(stageDir, "SKILL.md")); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", 0, fmt.Errorf("下载结果缺少 SKILL.md，已中止替换")
	}
	return stageDir, len(tasks), nil
}

func listSkillFilesViaGitTree(ctx context.Context, client *http.Client, apiBase, rawBase, ghToken, repo, skillDir string) ([]downloadTask, error) {
	treeURL := strings.TrimRight(apiBase, "/") + "/repos/" + repo + "/git/trees/HEAD?recursive=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, treeURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "kitatlas-upstream-updater")
	req.Header.Set("Accept", "application/vnd.github+json")
	if ghToken != "" {
		req.Header.Set("Authorization", "Bearer "+ghToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("git tree HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.Truncated {
		return nil, fmt.Errorf("tree truncated or unreadable")
	}

	prefix := strings.Trim(skillDir, "/") + "/"
	var tasks []downloadTask
	for _, entry := range doc.Tree {
		if entry.Type != "blob" || !strings.HasPrefix(entry.Path, prefix) {
			continue
		}
		rel := strings.TrimPrefix(entry.Path, prefix)
		if !isSafeRelPath(rel, maxSkillDepth) {
			return nil, fmt.Errorf("Skill 目录层级过深或包含非法路径: %s", rel)
		}
		tasks = append(tasks, downloadTask{
			RelPath: rel,
			URL:     buildRawFileURL(rawBase, repo, entry.Path),
		})
	}
	return tasks, nil
}

func listSkillFilesViaContents(ctx context.Context, client *http.Client, apiBase, ghToken, repo, repoSubPath, relPrefix string, depth int) ([]downloadTask, error) {
	if depth > maxSkillDepth {
		return nil, fmt.Errorf("Skill 目录层级过深（超过 %d 层）", maxSkillDepth)
	}
	segs := strings.Split(strings.Trim(repoSubPath, "/"), "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	endpoint := strings.TrimRight(apiBase, "/") + "/repos/" + repo + "/contents/" + strings.Join(segs, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "kitatlas-upstream-updater")
	req.Header.Set("Accept", "application/vnd.github+json")
	if ghToken != "" {
		req.Header.Set("Authorization", "Bearer "+ghToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("拉取上游目录返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var items []ghContentItem
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("解析上游目录列表失败: %w", err)
	}

	var tasks []downloadTask
	for _, item := range items {
		name := filepath.Base(strings.TrimSpace(item.Name))
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			continue
		}
		rel := name
		if relPrefix != "" {
			rel = relPrefix + "/" + name
		}
		switch item.Type {
		case "dir":
			sub, err := listSkillFilesViaContents(ctx, client, apiBase, ghToken, repo, item.Path, rel, depth+1)
			if err != nil {
				return nil, err
			}
			tasks = append(tasks, sub...)
			if len(tasks) > maxSkillFiles {
				return nil, fmt.Errorf("上游 Skill 文件数超过安全上限（%d）", maxSkillFiles)
			}
		case "file":
			if item.DownloadURL == "" {
				continue
			}
			tasks = append(tasks, downloadTask{RelPath: rel, URL: item.DownloadURL})
		}
	}
	return tasks, nil
}

func downloadTasksConcurrent(ctx context.Context, client *http.Client, apiBase, ghToken, assetID string, tasks []downloadTask, stageDir string) error {
	total := len(tasks)
	setApplyProgress(assetID, "downloading", fmt.Sprintf("正在下载文件 0 / %d...", total), 0, total, 15, true)

	cctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var doneCount atomic.Int32
	var totalBytes atomic.Int64
	var firstErr error
	var errOnce sync.Once
	setErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}

	workers := maxDownloadWorkers
	if total < workers {
		workers = total
	}
	ch := make(chan downloadTask, total)
	for _, t := range tasks {
		ch <- t
	}
	close(ch)

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range ch {
				if cctx.Err() != nil {
					return
				}
				if !isTrustedDownloadURL(task.URL, apiBase) {
					setErr(fmt.Errorf("拒绝从不受信任的域名下载文件: %s", task.RelPath))
					return
				}
				fReq, err := http.NewRequestWithContext(cctx, http.MethodGet, task.URL, nil)
				if err != nil {
					setErr(err)
					return
				}
				fReq.Header.Set("User-Agent", "kitatlas-upstream-updater")
				if ghToken != "" && strings.Contains(strings.ToLower(task.URL), "githubusercontent.com") {
					fReq.Header.Set("Authorization", "Bearer "+ghToken)
				}
				fResp, err := client.Do(fReq)
				if err != nil {
					setErr(fmt.Errorf("下载文件 %s 失败: %w", task.RelPath, err))
					return
				}
				fBytes, rerr := io.ReadAll(io.LimitReader(fResp.Body, 10<<20))
				statusCode := fResp.StatusCode
				_ = fResp.Body.Close()
				if rerr != nil || statusCode != http.StatusOK {
					setErr(fmt.Errorf("下载文件 %s 失败 (HTTP %d)", task.RelPath, statusCode))
					return
				}
				if totalBytes.Add(int64(len(fBytes))) > maxSkillTotalBytes {
					setErr(fmt.Errorf("上游 Skill 总体积超过安全上限（50 MB）"))
					return
				}
				outPath := filepath.Join(stageDir, filepath.FromSlash(task.RelPath))
				if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
					setErr(err)
					return
				}
				if err := os.WriteFile(outPath, fBytes, 0o644); err != nil {
					setErr(err)
					return
				}
				cur := int(doneCount.Add(1))
				pct := 15 + (cur*75)/total
				setApplyProgress(assetID, "downloading", fmt.Sprintf("正在下载文件 %d / %d...", cur, total), cur, total, pct, true)
			}
		}()
	}
	wg.Wait()
	return firstErr
}

func buildRawFileURL(rawBase, repo, repoPath string) string {
	segs := strings.Split(strings.Trim(repoPath, "/"), "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	return strings.TrimRight(rawBase, "/") + "/" + repo + "/HEAD/" + strings.Join(segs, "/")
}

func isSafeRelPath(rel string, maxDepth int) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, `\`) {
		return false
	}
	parts := strings.Split(rel, "/")
	if len(parts)-1 > maxDepth {
		return false
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	return true
}

func isTrustedDownloadURL(rawURL, apiBase string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	// Allow same host as configured apiBase (supports httptest local servers in unit tests).
	if base, berr := url.Parse(strings.TrimSpace(apiBase)); berr == nil && strings.EqualFold(base.Hostname(), host) {
		return u.Scheme == "https" || u.Scheme == "http"
	}
	if u.Scheme != "https" {
		return false
	}
	switch host {
	case "raw.githubusercontent.com", "github.com", "objects.githubusercontent.com", "codeload.github.com", "api.github.com":
		return true
	default:
		return strings.HasSuffix(host, ".githubusercontent.com")
	}
}

func findSkillLockFileForSkill(userHome, skillName string) string {
	if strings.TrimSpace(userHome) == "" || strings.TrimSpace(skillName) == "" {
		return ""
	}
	candidates := []string{
		filepath.Join(userHome, ".agents", ".skill-lock.json"),
		filepath.Join(userHome, ".claude", ".skill-lock.json"),
	}
	for _, lockPath := range candidates {
		data, err := os.ReadFile(lockPath)
		if err != nil {
			continue
		}
		var lf skillLockFile
		if json.Unmarshal(data, &lf) != nil {
			continue
		}
		for k := range lf.Skills {
			if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(skillName)) {
				return lockPath
			}
		}
	}
	return ""
}

func readSkillLockUpdatedAt(userHome, skillName string) string {
	lockPath := findSkillLockFileForSkill(userHome, skillName)
	if lockPath == "" {
		return ""
	}
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return ""
	}
	var lf skillLockFile
	if json.Unmarshal(data, &lf) != nil {
		return ""
	}
	for k, entry := range lf.Skills {
		if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(skillName)) {
			return firstNonEmpty(entry.UpdatedAt, entry.InstalledAt)
		}
	}
	return ""
}

func restoreSkillLockTimestamp(userHome, skillName, prevUpdatedAt string) {
	if strings.TrimSpace(prevUpdatedAt) == "" {
		return
	}
	lockPath := findSkillLockFileForSkill(userHome, skillName)
	if lockPath == "" {
		return
	}
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	skills, ok := raw["skills"].(map[string]any)
	if !ok {
		return
	}
	for k, v := range skills {
		if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(skillName)) {
			if entry, ok := v.(map[string]any); ok {
				entry["updatedAt"] = prevUpdatedAt
				delete(entry, "kitatlasSyncedRef")
				skills[k] = entry
				if out, err := json.MarshalIndent(raw, "", "  "); err == nil {
					_ = store.AtomicWrite(lockPath, append(out, '\n'))
				}
			}
			break
		}
	}
}

func touchSkillLockTimestamp(userHome, skillName, latestRef string) {
	lockPath := findSkillLockFileForSkill(userHome, skillName)
	if lockPath == "" {
		return
	}
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	skills, ok := raw["skills"].(map[string]any)
	if !ok {
		return
	}
	for k, v := range skills {
		if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(skillName)) {
			if entry, ok := v.(map[string]any); ok {
				entry["updatedAt"] = model.NowRFC3339()
				if latestRef != "" {
					entry["kitatlasSyncedRef"] = latestRef
				}
				skills[k] = entry
				if out, err := json.MarshalIndent(raw, "", "  "); err == nil {
					_ = store.AtomicWrite(lockPath, append(out, '\n'))
				}
			}
			break
		}
	}
}

func createDirBackup(homeDir, assetID, srcDir string) (string, string, error) {
	ts := strings.ReplaceAll(time.Now().UTC().Format("20060102-150405.000000"), ".", "-")
	safe := strings.NewReplacer(":", "_", "/", "_", "\\", "_", " ", "_").Replace(assetID)
	if len(safe) > 48 {
		safe = safe[:48]
	}
	backupID := fmt.Sprintf("%s-%s", safe, ts)
	backupDir := filepath.Join(BackupsDir(homeDir), backupID)
	if err := copyDirRecursive(srcDir, backupDir); err != nil {
		_ = os.RemoveAll(backupDir)
		return "", "", err
	}
	return backupID, backupDir, nil
}

func restoreDirFromBackup(backupDir, targetDir string) error {
	if _, err := os.Stat(backupDir); err != nil {
		return err
	}
	return replaceDirectoryContents(backupDir, targetDir)
}

// replaceDirectoryContents performs an in-place directory sync (overwrite/add all new files first,
// then prune stale files/dirs that no longer exist in srcDir) so SKILL.md is NEVER absent from
// disk for even a millisecond during an update or rollback.
func replaceDirectoryContents(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	normRelKey := func(rel string) string {
		k := filepath.ToSlash(filepath.Clean(rel))
		if runtime.GOOS == "windows" {
			return strings.ToLower(k)
		}
		return k
	}

	wantedFiles := make(map[string]bool)
	wantedDirs := make(map[string]bool)

	// Step 1: copy/overwrite every file and directory from srcDir into dstDir without wiping first.
	if err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil || rel == "." {
			return err
		}
		key := normRelKey(rel)
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			wantedDirs[key] = true
			if fi, serr := os.Lstat(target); serr == nil && !fi.IsDir() {
				if rerr := os.Remove(target); rerr != nil {
					return rerr
				}
			}
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		wantedFiles[key] = true
		if fi, serr := os.Lstat(target); serr == nil && fi.IsDir() {
			if rerr := os.RemoveAll(target); rerr != nil {
				return rerr
			}
		}
		return copySingleFile(path, target)
	}); err != nil {
		return err
	}

	// Step 2: remove stale files and empty/removed subdirectories no longer present in srcDir.
	var staleFiles []string
	var staleDirs []string
	_ = filepath.WalkDir(dstDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(dstDir, path)
		if err != nil || rel == "." {
			return nil
		}
		key := normRelKey(rel)
		if d.IsDir() {
			if !wantedDirs[key] {
				staleDirs = append(staleDirs, path)
				return filepath.SkipDir
			}
			return nil
		}
		if !wantedFiles[key] {
			staleFiles = append(staleFiles, path)
		}
		return nil
	})
	for _, f := range staleFiles {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	sort.Slice(staleDirs, func(i, j int) bool {
		return len(staleDirs[i]) > len(staleDirs[j])
	})
	for _, dir := range staleDirs {
		if err := os.RemoveAll(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func copySingleFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(out, in)
	werr := out.Close()
	if cerr != nil {
		return cerr
	}
	return werr
}

func copyDirRecursive(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil // Skip symlinks for safety
		}
		return copySingleFile(path, target)
	})
}
