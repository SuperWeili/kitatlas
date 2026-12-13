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
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/updater"
)

const (
	defaultGitHubAPI = "https://api.github.com"
	defaultNPMReg    = "https://registry.npmjs.org"
	defaultCacheTTL  = 6 * time.Hour
	maxHighlights    = 6
)

var (
	cacheMu  sync.Mutex
	checking atomic.Bool
)

// CachePath returns $KITATLAS_HOME/updates_cache.json.
func CachePath(homeDir string) string {
	return filepath.Join(homeDir, "updates_cache.json")
}

func etagsPath(homeDir string) string {
	return filepath.Join(homeDir, "updates_etags.json")
}

func loadETagsLocked(homeDir string) (map[string]string, map[string][]byte) {
	etags := make(map[string]string)
	payloads := make(map[string][]byte)
	if strings.TrimSpace(homeDir) == "" {
		return etags, payloads
	}
	data, err := os.ReadFile(etagsPath(homeDir))
	if err != nil {
		return etags, payloads
	}
	var es etagStore
	if json.Unmarshal(data, &es) == nil {
		if es.ETags != nil {
			etags = es.ETags
		}
		if es.Payloads != nil {
			payloads = es.Payloads
		}
	}
	return etags, payloads
}

func saveETagsLocked(homeDir string, etags map[string]string, payloads map[string][]byte) {
	if strings.TrimSpace(homeDir) == "" {
		return
	}
	if len(etags) > 200 {
		keys := make([]string, 0, len(etags))
		for k := range etags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys[:len(keys)-200] {
			delete(etags, k)
			delete(payloads, k)
		}
	}
	data, err := json.Marshal(etagStore{ETags: etags, Payloads: payloads})
	if err == nil {
		_ = store.AtomicWrite(etagsPath(homeDir), data)
	}
}

// IsChecking reports whether an upstream check pass is currently active.
func IsChecking() bool {
	return checking.Load()
}

// LoadCached loads persisted upstream update info in <1ms without network I/O.
func LoadCached(homeDir string) (*UpdateCache, error) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	return loadCacheLocked(homeDir)
}

func loadCacheLocked(homeDir string) (*UpdateCache, error) {
	c := newEmptyCache()
	if strings.TrimSpace(homeDir) == "" {
		return c, nil
	}
	data, err := os.ReadFile(CachePath(homeDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return c, nil
		}
		return c, err
	}
	if err := json.Unmarshal(data, c); err != nil {
		return newEmptyCache(), nil
	}
	ensureCacheMaps(c)
	return c, nil
}

func newEmptyCache() *UpdateCache {
	c := &UpdateCache{SchemaVersion: CacheSchemaVersion}
	ensureCacheMaps(c)
	return c
}

func ensureCacheMaps(c *UpdateCache) {
	if c.IgnoredRefs == nil {
		c.IgnoredRefs = make(map[string]string)
	}
	if c.AppliedRefs == nil {
		c.AppliedRefs = make(map[string]string)
	}
	if c.SyncedTreeSHAs == nil {
		c.SyncedTreeSHAs = make(map[string]string)
	}
	if c.Items == nil {
		c.Items = make(map[string]UpdateInfo)
	}
}

func saveCacheLocked(homeDir string, c *UpdateCache) error {
	if strings.TrimSpace(homeDir) == "" {
		return nil
	}
	c.SchemaVersion = CacheSchemaVersion
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return store.AtomicWrite(CachePath(homeDir), data)
}

// SetIgnored marks or unmarks the current LatestRef for an asset as ignored.
func SetIgnored(homeDir, assetID string, ignore bool) (*UpdateCache, error) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	c, err := loadCacheLocked(homeDir)
	if err != nil {
		return nil, err
	}
	info, ok := c.Items[assetID]
	if ignore {
		if ok && info.LatestRef != "" {
			c.IgnoredRefs[assetID] = info.LatestRef
			info.Ignored = true
			info.HasUpdate = false
			c.Items[assetID] = info
		}
	} else {
		delete(c.IgnoredRefs, assetID)
		if ok {
			info.Ignored = false
			if info.LatestRef != "" && info.LatestRef != info.CurrentRef {
				info.HasUpdate = true
			}
			c.Items[assetID] = info
		}
	}
	if err := saveCacheLocked(homeDir, c); err != nil {
		return nil, err
	}
	return c, nil
}

// ComputeSummary builds compact KPI metrics for the dashboard overview.
func ComputeSummary(c *UpdateCache, assets []model.Asset) UpdatesSummary {
	sum := UpdatesSummary{Checking: IsChecking()}
	if c == nil {
		return sum
	}
	sum.LastCheckedAt = c.LastCheckedAt
	validIDs := make(map[string]bool, len(assets))
	for _, a := range assets {
		validIDs[a.ID] = true
	}
	for id, item := range c.Items {
		if len(validIDs) > 0 && !validIDs[id] {
			continue
		}
		sum.CheckedCount++
		if item.HasUpdate && !item.Ignored {
			sum.AvailableCount++
		}
	}
	return sum
}

// ShouldAutoCheck returns true when cache is empty or older than interval.
func ShouldAutoCheck(c *UpdateCache, interval time.Duration) bool {
	if c == nil || strings.TrimSpace(c.LastCheckedAt) == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, c.LastCheckedAt)
	if err != nil {
		return true
	}
	return time.Since(t) >= interval
}

type skillLockFile struct {
	Version int                       `json:"version"`
	Skills  map[string]skillLockEntry `json:"skills"`
}

type skillLockEntry struct {
	Source          string `json:"source"`
	SourceType      string `json:"sourceType"`
	SourceURL       string `json:"sourceUrl"`
	SkillPath       string `json:"skillPath"`
	SkillFolderHash string `json:"skillFolderHash"`
	InstalledAt     string `json:"installedAt"`
	UpdatedAt       string `json:"updatedAt"`
}

type checkTarget struct {
	Asset          model.Asset
	Provider       string
	Repo           string // "owner/repo" for GitHub, or package name for npm
	SkillPath      string // e.g. "skills/pdf/SKILL.md"
	CurrentRef     string
	FullFolderHash string // Full 40-char Git tree SHA when present in .skill-lock.json
	UpdatedAt      string
	GitDir         string
	CanAuto        bool
}

// CheckAll inspects upstream sources for eligible assets with concurrency throttling,
// repo deduplication, and ETag caching (304 responses consume zero GitHub quota).
func CheckAll(ctx context.Context, opts CheckOptions, assets []model.Asset) (*UpdateCache, error) {
	if !checking.CompareAndSwap(false, true) {
		return LoadCached(opts.HomeDir)
	}
	defer checking.Store(false)

	if opts.CacheTTL <= 0 {
		opts.CacheTTL = defaultCacheTTL
	}
	if strings.TrimSpace(opts.GitHubAPIBase) == "" {
		opts.GitHubAPIBase = defaultGitHubAPI
	}
	if strings.TrimSpace(opts.NPMRegistry) == "" {
		opts.NPMRegistry = defaultNPMReg
	}
	if opts.MaxConcurrency <= 0 {
		opts.MaxConcurrency = 4
	}
	userHome := strings.TrimSpace(opts.UserHomeDir)
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}

	cacheMu.Lock()
	cache, err := loadCacheLocked(opts.HomeDir)
	if err != nil {
		cacheMu.Unlock()
		return nil, err
	}
	// If non-force full check and cache is still fresh, return immediately.
	if !opts.Force && len(opts.AssetIDs) == 0 && cache.LastCheckedAt != "" {
		if t, perr := time.Parse(time.RFC3339, cache.LastCheckedAt); perr == nil && time.Since(t) < opts.CacheTTL {
			cacheMu.Unlock()
			return cache, nil
		}
	}
	etagsCopy, payloadsCopy := loadETagsLocked(opts.HomeDir)
	ignoredCopy := make(map[string]string, len(cache.IgnoredRefs))
	for k, v := range cache.IgnoredRefs {
		ignoredCopy[k] = v
	}
	appliedCopy := make(map[string]string, len(cache.AppliedRefs))
	for k, v := range cache.AppliedRefs {
		appliedCopy[k] = v
	}
	syncedTreesCopy := make(map[string]string, len(cache.SyncedTreeSHAs))
	for k, v := range cache.SyncedTreeSHAs {
		syncedTreesCopy[k] = v
	}
	cacheMu.Unlock()

	filterIDs := make(map[string]bool, len(opts.AssetIDs))
	for _, id := range opts.AssetIDs {
		filterIDs[id] = true
	}

	lockEntries := loadSkillLocks(userHome)
	var targets []checkTarget
	for _, a := range assets {
		if len(filterIDs) > 0 && !filterIDs[a.ID] {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(a.Name), "kitatlas") {
			continue // KitAtlas self-update is handled by dedicated internal/updater
		}
		if t, ok := resolveCheckTarget(a, lockEntries); ok {
			targets = append(targets, t)
		}
	}

	client := opts.HTTPClient
	if client == nil {
		client = newHTTPClient(15 * time.Second)
	}
	ghToken := resolveGitHubToken() // Memory-only; never written to disk or logs.

	// Deduplicated HTTP fetcher shared across workers so 10+ skills in the same repo
	// share ONE repo HEAD check and ONE Git Tree lookup.
	fetcher := &dedupFetcher{
		client:    client,
		ghToken:   ghToken,
		etags:     etagsCopy,
		payloads:  payloadsCopy,
		inflight:  make(map[string]*inflightReq),
		treeCache: make(map[string]map[string]string),
	}

	sem := make(chan struct{}, opts.MaxConcurrency)
	var wg sync.WaitGroup
	var resMu sync.Mutex
	results := make(map[string]UpdateInfo, len(targets))
	newSyncedTrees := make(map[string]string)
	nowStr := model.NowRFC3339()

	for _, t := range targets {
		target := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			info, syncedTree := runCheckTarget(ctx, opts, fetcher, target, appliedCopy[target.Asset.ID], syncedTreesCopy[target.Asset.ID], nowStr)
			if ignoredRef := ignoredCopy[target.Asset.ID]; ignoredRef != "" && info.LatestRef != "" && ignoredRef == info.LatestRef {
				info.Ignored = true
				info.HasUpdate = false
			}
			resMu.Lock()
			results[target.Asset.ID] = info
			if syncedTree != "" {
				newSyncedTrees[target.Asset.ID] = syncedTree
			}
			resMu.Unlock()
		}()
	}
	wg.Wait()

	cacheMu.Lock()
	defer cacheMu.Unlock()
	freshCache, err := loadCacheLocked(opts.HomeDir)
	if err != nil {
		return nil, err
	}
	for id, info := range results {
		freshCache.Items[id] = info
	}
	for id, sha := range newSyncedTrees {
		freshCache.SyncedTreeSHAs[id] = sha
	}
	fetcher.saveETags(opts.HomeDir)
	if len(opts.AssetIDs) == 0 {
		freshCache.LastCheckedAt = nowStr
	}
	if err := saveCacheLocked(opts.HomeDir, freshCache); err != nil {
		return freshCache, err
	}
	return freshCache, nil
}

func loadSkillLocks(userHome string) map[string]skillLockEntry {
	out := make(map[string]skillLockEntry)
	if strings.TrimSpace(userHome) == "" {
		return out
	}
	candidates := []string{
		filepath.Join(userHome, ".agents", ".skill-lock.json"),
		filepath.Join(userHome, ".claude", ".skill-lock.json"),
	}
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var lf skillLockFile
		if err := json.Unmarshal(data, &lf); err != nil {
			continue
		}
		for name, entry := range lf.Skills {
			key := strings.ToLower(strings.TrimSpace(name))
			if key != "" {
				out[key] = entry
			}
		}
	}
	return out
}

func resolveCheckTarget(a model.Asset, lockEntries map[string]skillLockEntry) (checkTarget, bool) {
	// 1. Skill backed by .skill-lock.json (GitHub source)
	if a.Kind == model.KindSkill {
		if entry, ok := lockEntries[strings.ToLower(strings.TrimSpace(a.Name))]; ok {
			repo := parseGitHubRepo(entry.Source)
			if repo == "" {
				repo = parseGitHubRepo(entry.SourceURL)
			}
			if repo != "" {
				return checkTarget{
					Asset:          a,
					Provider:       ProviderSkillLock,
					Repo:           repo,
					SkillPath:      entry.SkillPath,
					CurrentRef:     shortRef(entry.SkillFolderHash),
					FullFolderHash: strings.TrimSpace(entry.SkillFolderHash),
					UpdatedAt:      firstNonEmpty(entry.UpdatedAt, entry.InstalledAt),
					CanAuto:        true,
				}, true
			}
		}
	}

	// 2. Git-backed Skill / Plugin / App (contains .git directory)
	if gitDir := findGitDir(a); gitDir != "" {
		return checkTarget{
			Asset:    a,
			Provider: ProviderGit,
			GitDir:   gitDir,
			CanAuto:  true,
		}, true
	}

	// 3. Plugin manifest (plugin.json) with GitHub repository + SemVer
	if a.Kind == model.KindPlugin {
		if ver, repo := readPluginManifestRepo(a.Path); repo != "" {
			return checkTarget{
				Asset:      a,
				Provider:   ProviderGitHubRelease,
				Repo:       repo,
				CurrentRef: ver,
				CanAuto:    false, // Host IDE manages plugin lifecycle; notify with What's New only
			}, true
		}
	}

	// 4. npm global package or package.json-backed tool
	if strings.EqualFold(a.InstallMethod, "npm-global") || strings.EqualFold(a.InstallMethod, "pnpm-global") || strings.EqualFold(a.InstallMethod, "bun-global") {
		if pkg := extractNPMPackageName(a); pkg != "" {
			return checkTarget{
				Asset:      a,
				Provider:   ProviderNPM,
				Repo:       pkg,
				CurrentRef: readLocalNPMVersion(a),
				CanAuto:    strings.EqualFold(a.InstallMethod, "npm-global"),
			}, true
		}
	}

	// 5. GitHub URL explicitly recorded in Notes / InstallCmd / Endpoints (notification only)
	if repo := findGitHubRepoInAsset(a); repo != "" {
		return checkTarget{
			Asset:      a,
			Provider:   ProviderGitHubRelease,
			Repo:       repo,
			CurrentRef: extractVersionHint(a.Name + " " + a.Notes),
			CanAuto:    false,
		}, true
	}

	return checkTarget{}, false
}

func runCheckTarget(ctx context.Context, opts CheckOptions, fetcher *dedupFetcher, t checkTarget, appliedRef, syncedTreeSHA, nowStr string) (UpdateInfo, string) {
	base := UpdateInfo{
		AssetID:      t.Asset.ID,
		AssetName:    t.Asset.Name,
		Provider:     t.Provider,
		SourceRepo:   t.Repo,
		SkillPath:    t.SkillPath,
		CurrentRef:   t.CurrentRef,
		CanAutoApply: t.CanAuto,
		CheckedAt:    nowStr,
	}
	switch t.Provider {
	case ProviderSkillLock:
		return checkSkillLock(ctx, opts, fetcher, t, base, appliedRef, syncedTreeSHA)
	case ProviderGit:
		return checkGitRepo(ctx, opts, fetcher, t, base), ""
	case ProviderNPM:
		return checkNPMRegistry(ctx, opts, fetcher, t, base), ""
	case ProviderGitHubRelease:
		return checkGitHubRelease(ctx, opts, fetcher, t, base), ""
	default:
		return base, ""
	}
}

type ghCommit struct {
	SHA     string `json:"sha"`
	HTMLURL string `json:"html_url"`
	Commit  struct {
		Message   string `json:"message"`
		Committer struct {
			Date string `json:"date"`
		} `json:"committer"`
		Author struct {
			Date string `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}

func checkSkillLock(ctx context.Context, opts CheckOptions, fetcher *dedupFetcher, t checkTarget, info UpdateInfo, appliedRef, syncedTreeSHA string) (UpdateInfo, string) {
	skillDir := strings.TrimSpace(t.SkillPath)
	if strings.HasSuffix(strings.ToLower(skillDir), "/skill.md") {
		skillDir = skillDir[:len(skillDir)-len("/skill.md")]
	}
	skillDir = strings.Trim(skillDir, "/")

	// 1. Repo-level lightweight check first (deduplicated across all skills in the same repo!).
	repoCommitsURL := strings.TrimRight(opts.GitHubAPIBase, "/") + "/repos/" + t.Repo + "/commits?per_page=1"
	repoBody, err := fetcher.getJSON(ctx, repoCommitsURL, true)
	if err != nil {
		info.Error = err.Error()
		return info, ""
	}
	var repoHead []ghCommit
	if err := json.Unmarshal(repoBody, &repoHead); err != nil || len(repoHead) == 0 {
		info.Error = "无法解析上游提交记录"
		return info, ""
	}

	localTime, hasLocalTime := parseTimeLoose(t.UpdatedAt)
	repoTime, hasRepoTime := parseTimeLoose(firstNonEmpty(repoHead[0].Commit.Committer.Date, repoHead[0].Commit.Author.Date))

	// Fast skip #1: if the entire repo hasn't changed since this skill was installed/updated,
	// zero per-skill API calls are needed.
	if hasLocalTime && hasRepoTime && !repoTime.After(localTime.Add(5*time.Minute)) {
		info.LatestRef = shortRef(repoHead[0].SHA)
		info.PublishedAt = firstNonEmpty(repoHead[0].Commit.Committer.Date, repoHead[0].Commit.Author.Date)
		info.ReleaseURL = fmt.Sprintf("https://github.com/%s/commits/HEAD/%s", t.Repo, skillDir)
		info.HasUpdate = false
		return info, ""
	}

	// Fast skip #2: ONE deduplicated Git Tree API call for the entire repo gives the exact tree SHA
	// of every skill subdirectory at once — unchanged skills consume ZERO per-skill commit requests!
	var remoteTreeSHA string
	if skillDir != "" {
		remoteTreeSHA = fetcher.lookupRepoTreeSHA(ctx, opts.GitHubAPIBase, t.Repo, skillDir)
		if remoteTreeSHA != "" {
			if (isGitSHA40(t.FullFolderHash) && strings.EqualFold(t.FullFolderHash, remoteTreeSHA)) ||
				(syncedTreeSHA != "" && strings.EqualFold(syncedTreeSHA, remoteTreeSHA)) {
				info.LatestRef = shortRef(remoteTreeSHA)
				info.CurrentRef = shortRef(remoteTreeSHA)
				info.ReleaseURL = fmt.Sprintf("https://github.com/%s/commits/HEAD/%s", t.Repo, skillDir)
				info.HasUpdate = false
				return info, remoteTreeSHA
			}
		}
	}

	// Only skills whose directory actually changed (or lack a tree baseline) query per-path commits for What's New.
	pathURL := strings.TrimRight(opts.GitHubAPIBase, "/") + "/repos/" + t.Repo + "/commits?per_page=6"
	if skillDir != "" {
		pathURL += "&path=" + url.QueryEscape(skillDir)
	}
	body, err := fetcher.getJSON(ctx, pathURL, true)
	if err != nil {
		info.Error = err.Error()
		return info, ""
	}
	var commits []ghCommit
	if err := json.Unmarshal(body, &commits); err != nil || len(commits) == 0 {
		return info, remoteTreeSHA
	}

	latest := commits[0]
	latestShort := shortRef(latest.SHA)
	latestDateStr := firstNonEmpty(latest.Commit.Committer.Date, latest.Commit.Author.Date)
	latestTime, hasLatestTime := parseTimeLoose(latestDateStr)

	info.LatestRef = latestShort
	info.PublishedAt = latestDateStr
	info.ReleaseURL = fmt.Sprintf("https://github.com/%s/commits/HEAD/%s", t.Repo, skillDir)
	if latest.HTMLURL != "" && skillDir == "" {
		info.ReleaseURL = latest.HTMLURL
	}

	if appliedRef != "" && strings.EqualFold(appliedRef, latestShort) {
		info.CurrentRef = latestShort
		info.HasUpdate = false
		return info, remoteTreeSHA
	}

	var newer []ghCommit
	for _, cm := range commits {
		cTime, ok := parseTimeLoose(firstNonEmpty(cm.Commit.Committer.Date, cm.Commit.Author.Date))
		if !hasLocalTime || (ok && cTime.After(localTime.Add(5*time.Minute))) {
			newer = append(newer, cm)
		}
	}

	if len(newer) > 0 && (!hasLocalTime || !hasLatestTime || latestTime.After(localTime.Add(5*time.Minute))) {
		info.HasUpdate = true
		info.SummaryTitle = fmt.Sprintf("上游新增 %d 项提交", len(newer))
		info.Highlights = extractCommitHighlights(newer, maxHighlights)
		return info, ""
	}
	// Verified up-to-date: persist remoteTreeSHA so future checks skip per-skill commits completely.
	return info, remoteTreeSHA
}

func isGitSHA40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func checkGitRepo(ctx context.Context, opts CheckOptions, fetcher *dedupFetcher, t checkTarget, info UpdateInfo) UpdateInfo {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmdHead := exec.CommandContext(cctx, "git", "-C", t.GitDir, "rev-parse", "HEAD")
	hideCommandWindow(cmdHead)
	localOut, err := cmdHead.Output()
	if err != nil {
		info.Error = "读取本地 Git HEAD 失败"
		return info
	}
	localSHA := strings.TrimSpace(string(localOut))
	info.CurrentRef = shortRef(localSHA)

	cmdRem := exec.CommandContext(cctx, "git", "-C", t.GitDir, "remote", "get-url", "origin")
	hideCommandWindow(cmdRem)
	remoteURLOut, _ := cmdRem.Output()
	remoteURL := strings.TrimSpace(string(remoteURLOut))
	ghRepo := parseGitHubRepo(remoteURL)
	if ghRepo != "" {
		info.SourceRepo = ghRepo
		info.ReleaseURL = "https://github.com/" + ghRepo + "/commits"
	}

	cmdLs := exec.CommandContext(cctx, "git", "-C", t.GitDir, "ls-remote", "origin", "HEAD")
	hideCommandWindow(cmdLs)
	lsOut, err := cmdLs.Output()
	if err != nil {
		info.Error = "连接 Git 远程仓库失败"
		return info
	}
	fields := strings.Fields(string(lsOut))
	if len(fields) == 0 {
		return info
	}
	remoteSHA := strings.TrimSpace(fields[0])
	info.LatestRef = shortRef(remoteSHA)
	if remoteSHA == "" || strings.EqualFold(remoteSHA, localSHA) {
		return info
	}

	info.HasUpdate = true
	info.SummaryTitle = fmt.Sprintf("%s → %s", shortRef(localSHA), shortRef(remoteSHA))
	if ghRepo != "" {
		cmpURL := fmt.Sprintf("%s/repos/%s/compare/%s...%s", strings.TrimRight(opts.GitHubAPIBase, "/"), ghRepo, localSHA, remoteSHA)
		if body, err := fetcher.getJSON(ctx, cmpURL, true); err == nil {
			var cmp struct {
				HTMLURL string     `json:"html_url"`
				Commits []ghCommit `json:"commits"`
			}
			if json.Unmarshal(body, &cmp) == nil {
				if cmp.HTMLURL != "" {
					info.ReleaseURL = cmp.HTMLURL
				}
				if len(cmp.Commits) > 0 {
					info.SummaryTitle = fmt.Sprintf("上游新增 %d 项提交", len(cmp.Commits))
					// Compare returns oldest-first; reverse so newest features appear first.
					rev := make([]ghCommit, len(cmp.Commits))
					for i := range cmp.Commits {
						rev[i] = cmp.Commits[len(cmp.Commits)-1-i]
					}
					info.Highlights = extractCommitHighlights(rev, maxHighlights)
					info.PublishedAt = firstNonEmpty(rev[0].Commit.Committer.Date, rev[0].Commit.Author.Date)
				}
			}
		}
	}
	return info
}

func checkNPMRegistry(ctx context.Context, opts CheckOptions, fetcher *dedupFetcher, t checkTarget, info UpdateInfo) UpdateInfo {
	endpoint := strings.TrimRight(opts.NPMRegistry, "/") + "/" + url.PathEscape(t.Repo) + "/latest"
	body, err := fetcher.getJSON(ctx, endpoint, false)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	var pkg struct {
		Version     string `json:"version"`
		Description string `json:"description"`
		Homepage    string `json:"homepage"`
		Repository  any    `json:"repository"`
	}
	if err := json.Unmarshal(body, &pkg); err != nil || strings.TrimSpace(pkg.Version) == "" {
		info.Error = "无法解析 npm 元数据"
		return info
	}
	info.LatestRef = strings.TrimSpace(pkg.Version)
	info.ReleaseURL = "https://www.npmjs.com/package/" + t.Repo
	if ghRepo := parseGitHubRepoAny(pkg.Repository); ghRepo != "" {
		info.ReleaseURL = "https://github.com/" + ghRepo + "/releases"
	} else if strings.HasPrefix(pkg.Homepage, "https://") {
		info.ReleaseURL = pkg.Homepage
	}

	if info.CurrentRef != "" && updater.CompareVersions(info.CurrentRef, info.LatestRef) < 0 {
		info.HasUpdate = true
		info.SummaryTitle = fmt.Sprintf("v%s → v%s", strings.TrimPrefix(info.CurrentRef, "v"), strings.TrimPrefix(info.LatestRef, "v"))
		if desc := strings.TrimSpace(pkg.Description); desc != "" {
			info.Highlights = []string{desc}
		}
	}
	return info
}

func checkGitHubRelease(ctx context.Context, opts CheckOptions, fetcher *dedupFetcher, t checkTarget, info UpdateInfo) UpdateInfo {
	endpoint := strings.TrimRight(opts.GitHubAPIBase, "/") + "/repos/" + t.Repo + "/releases/latest"
	body, err := fetcher.getJSON(ctx, endpoint, true)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	var rel struct {
		TagName     string `json:"tag_name"`
		Name        string `json:"name"`
		HTMLURL     string `json:"html_url"`
		PublishedAt string `json:"published_at"`
		Body        string `json:"body"`
	}
	if err := json.Unmarshal(body, &rel); err != nil || strings.TrimSpace(rel.TagName) == "" {
		return info
	}
	latest := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
	info.LatestRef = latest
	info.PublishedAt = rel.PublishedAt
	info.ReleaseURL = firstNonEmpty(rel.HTMLURL, "https://github.com/"+t.Repo+"/releases")

	if info.CurrentRef != "" {
		if updater.CompareVersions(info.CurrentRef, latest) < 0 {
			info.HasUpdate = true
			info.SummaryTitle = fmt.Sprintf("v%s → v%s", strings.TrimPrefix(info.CurrentRef, "v"), latest)
			info.Highlights = extractReleaseHighlights(rel.Body, maxHighlights)
		}
	}
	return info
}

var (
	reMDLink  = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	reHTMLTag = regexp.MustCompile(`<[^>]+>`)
	rePRRef   = regexp.MustCompile(`\s*\(#\d+\)\s*$`)
)

// extractReleaseHighlights distills clean, human-readable bullet points from GitHub Release Notes
// (stripping markdown noise, badges, HTML tags, and code fences — zero raw code diffs).
func extractReleaseHighlights(body string, limit int) []string {
	var out []string
	inCodeFence := false
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "```") {
			inCodeFence = !inCodeFence
			continue
		}
		if inCodeFence || line == "" {
			continue
		}
		// Skip headings, badges, images, horizontal rules, and compare links.
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "![") || strings.HasPrefix(line, "[![") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "**Full Changelog**") {
			continue
		}
		if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") || strings.HasPrefix(line, "• ") {
			line = strings.TrimSpace(line[2:])
		}
		line = reMDLink.ReplaceAllString(line, "$1")
		line = reHTMLTag.ReplaceAllString(line, "")
		line = strings.ReplaceAll(line, "**", "")
		line = strings.ReplaceAll(line, "`", "")
		line = strings.TrimSpace(line)
		if len(line) < 4 {
			continue
		}
		if len([]rune(line)) > 140 {
			r := []rune(line)
			line = string(r[:139]) + "…"
		}
		out = append(out, line)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func extractCommitHighlights(commits []ghCommit, limit int) []string {
	var out []string
	seen := make(map[string]bool)
	for _, cm := range commits {
		firstLine := strings.TrimSpace(strings.SplitN(cm.Commit.Message, "\n", 2)[0])
		if firstLine == "" || strings.HasPrefix(strings.ToLower(firstLine), "merge pull request") || strings.HasPrefix(strings.ToLower(firstLine), "merge branch") {
			continue
		}
		clean := rePRRef.ReplaceAllString(firstLine, "")
		if len([]rune(clean)) > 120 {
			r := []rune(clean)
			clean = string(r[:119]) + "…"
		}
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
		if len(out) >= limit {
			break
		}
	}
	return out
}

type inflightReq struct {
	done chan struct{}
	body []byte
	err  error
}

type dedupFetcher struct {
	client    *http.Client
	ghToken   string
	mu        sync.Mutex
	etags     map[string]string
	payloads  map[string][]byte
	inflight  map[string]*inflightReq
	treeCache map[string]map[string]string // repo -> dirPath -> tree SHA
}

func (f *dedupFetcher) lookupRepoTreeSHA(ctx context.Context, apiBase, repo, skillDir string) string {
	f.mu.Lock()
	if m, ok := f.treeCache[repo]; ok {
		sha := m[skillDir]
		f.mu.Unlock()
		return sha
	}
	f.mu.Unlock()

	treeURL := strings.TrimRight(apiBase, "/") + "/repos/" + repo + "/git/trees/HEAD?recursive=1"
	body, err := f.getJSON(ctx, treeURL, true)
	if err != nil {
		return ""
	}
	var doc struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Tree) == 0 {
		return ""
	}
	index := make(map[string]string, len(doc.Tree)/2+1)
	for _, entry := range doc.Tree {
		if entry.Type == "tree" && entry.Path != "" && entry.SHA != "" {
			index[strings.Trim(entry.Path, "/")] = entry.SHA
		}
	}
	f.mu.Lock()
	f.treeCache[repo] = index
	f.mu.Unlock()
	return index[skillDir]
}

func (f *dedupFetcher) getJSON(ctx context.Context, endpoint string, isGitHub bool) ([]byte, error) {
	f.mu.Lock()
	if in, ok := f.inflight[endpoint]; ok {
		f.mu.Unlock()
		select {
		case <-in.done:
			return in.body, in.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	in := &inflightReq{done: make(chan struct{})}
	f.inflight[endpoint] = in
	prevETag := f.etags[endpoint]
	prevPayload := f.payloads[endpoint]
	f.mu.Unlock()

	body, newETag, err := f.doFetch(ctx, endpoint, isGitHub, prevETag, prevPayload)

	f.mu.Lock()
	if err == nil {
		if newETag != "" {
			f.etags[endpoint] = newETag
			if len(body) <= 256*1024 {
				f.payloads[endpoint] = body
			}
		}
	}
	in.body = body
	in.err = err
	close(in.done)
	delete(f.inflight, endpoint)
	f.mu.Unlock()
	return body, err
}

func (f *dedupFetcher) doFetch(ctx context.Context, endpoint string, isGitHub bool, prevETag string, prevPayload []byte) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", "kitatlas-upstream-checker")
	if isGitHub {
		req.Header.Set("Accept", "application/vnd.github+json")
		if f.ghToken != "" {
			req.Header.Set("Authorization", "Bearer "+f.ghToken)
		}
	}
	if prevETag != "" && len(prevPayload) > 0 {
		req.Header.Set("If-None-Match", prevETag)
	}

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("网络请求失败")
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified && len(prevPayload) > 0 {
		return prevPayload, prevETag, nil
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, "", fmt.Errorf("上游 API 限流（可配置 GITHUB_TOKEN 或登录 gh CLI 提升至 5,000 次/小时）")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, "", err
	}
	return data, strings.TrimSpace(resp.Header.Get("ETag")), nil
}

func (f *dedupFetcher) saveETags(homeDir string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	saveETagsLocked(homeDir, f.etags, f.payloads)
}

func newHTTPClient(timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = resolveHTTPProxy
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
	}
}

var (
	winProxyOnce sync.Once
	winProxyURL  *url.URL
)

func resolveHTTPProxy(req *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
		return u, nil
	}
	if runtime.GOOS != "windows" {
		return nil, nil
	}
	// Localhost test servers must bypass system proxy.
	host := strings.ToLower(req.URL.Hostname())
	if host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return nil, nil
	}
	winProxyOnce.Do(func() {
		winProxyURL = detectWindowsSystemProxy()
	})
	return winProxyURL, nil
}

func detectWindowsSystemProxy() *url.URL {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmdReg := exec.CommandContext(ctx, "reg.exe", "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`)
	hideCommandWindow(cmdReg)
	out, err := cmdReg.Output()
	if err != nil {
		return nil
	}
	txt := string(out)
	reEn := regexp.MustCompile(`(?m)^\s*ProxyEnable\s+REG_DWORD\s+0x([0-9a-fA-F]+)`)
	mEn := reEn.FindStringSubmatch(txt)
	if len(mEn) < 2 || strings.TrimLeft(mEn[1], "0") != "1" {
		return nil
	}
	reSrv := regexp.MustCompile(`(?m)^\s*ProxyServer\s+REG_SZ\s+(.+)$`)
	mSrv := reSrv.FindStringSubmatch(txt)
	if len(mSrv) < 2 {
		return nil
	}
	raw := strings.TrimSpace(mSrv[1])
	if strings.Contains(raw, "=") {
		picked := ""
		for _, seg := range strings.Split(raw, ";") {
			k, v, ok := strings.Cut(seg, "=")
			if !ok {
				continue
			}
			kl := strings.ToLower(strings.TrimSpace(k))
			if kl == "https" {
				picked = strings.TrimSpace(v)
				break
			}
			if kl == "http" && picked == "" {
				picked = strings.TrimSpace(v)
			}
		}
		raw = picked
	}
	if raw == "" {
		return nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	return u
}

var (
	ghCLITokenOnce sync.Once
	ghCLITokenVal  string
)

// resolveGitHubToken returns an in-memory GitHub token from GITHUB_TOKEN / GH_TOKEN,
// falling back to local `gh auth token` if the GitHub CLI is signed in (raises API limit
// from 60/hr to 5,000/hr). The token is NEVER persisted to disk or written to logs.
func resolveGitHubToken() string {
	for _, envName := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v
		}
	}
	ghCLITokenOnce.Do(func() {
		ghPath, err := exec.LookPath("gh")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, ghPath, "auth", "token")
		hideCommandWindow(cmd)
		if out, err := cmd.Output(); err == nil {
			if tok := strings.TrimSpace(string(out)); tok != "" && !strings.ContainsAny(tok, " \r\n") {
				ghCLITokenVal = tok
			}
		}
	})
	return ghCLITokenVal
}

func findGitDir(a model.Asset) string {
	candidates := []string{a.InstallRoot, a.Path}
	for _, p := range candidates {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		dir := p
		if !fi.IsDir() {
			dir = filepath.Dir(p)
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
	}
	return ""
}

func readPluginManifestRepo(pluginPath string) (version, ghRepo string) {
	p := strings.TrimSpace(pluginPath)
	if p == "" {
		return "", ""
	}
	candidates := []string{
		filepath.Join(p, "plugin.json"),
		filepath.Join(p, ".claude-plugin", "plugin.json"),
	}
	for _, mf := range candidates {
		data, err := os.ReadFile(mf)
		if err != nil {
			continue
		}
		var doc struct {
			Version    string `json:"version"`
			Repository any    `json:"repository"`
			Homepage   string `json:"homepage"`
		}
		if json.Unmarshal(data, &doc) != nil {
			continue
		}
		repo := parseGitHubRepoAny(doc.Repository)
		if repo == "" {
			repo = parseGitHubRepo(doc.Homepage)
		}
		if repo != "" {
			return strings.TrimSpace(doc.Version), repo
		}
	}
	return "", ""
}

func extractNPMPackageName(a model.Asset) string {
	for _, src := range []string{a.Uninstall, a.InstallCmd} {
		fields := strings.Fields(src)
		for i := len(fields) - 1; i >= 0; i-- {
			tok := strings.Trim(fields[i], `"'`)
			if tok == "" || strings.HasPrefix(tok, "-") || tok == "npm" || tok == "pnpm" || tok == "bun" || tok == "install" || tok == "uninstall" || tok == "remove" || tok == "add" {
				continue
			}
			// Strip trailing @version while keeping scoped prefix @scope/pkg.
			if idx := strings.LastIndexByte(tok, '@'); idx > 0 {
				tok = tok[:idx]
			}
			return tok
		}
	}
	return ""
}

func readLocalNPMVersion(a model.Asset) string {
	dir := a.InstallRoot
	if dir == "" {
		dir = filepath.Dir(a.Path)
	}
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return ""
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &pkg) == nil {
		return strings.TrimSpace(pkg.Version)
	}
	return ""
}

var reGitHubRepo = regexp.MustCompile(`(?i)(?:https?://github\.com/|git@github\.com:)([a-z0-9_.-]+/[a-z0-9_.-]+)`)
var reOwnerRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func parseGitHubRepo(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if m := reGitHubRepo.FindStringSubmatch(s); len(m) == 2 {
		return strings.TrimSuffix(m[1], ".git")
	}
	s = strings.TrimSuffix(strings.Trim(s, "/"), ".git")
	if reOwnerRepo.MatchString(s) && !strings.Contains(s, "..") {
		return s
	}
	return ""
}

func parseGitHubRepoAny(v any) string {
	switch x := v.(type) {
	case string:
		return parseGitHubRepo(x)
	case map[string]any:
		if u, ok := x["url"].(string); ok {
			return parseGitHubRepo(u)
		}
	}
	return ""
}

func findGitHubRepoInAsset(a model.Asset) string {
	for _, s := range append([]string{a.Notes, a.InstallCmd, a.Summary}, a.Endpoints...) {
		if m := reGitHubRepo.FindStringSubmatch(s); len(m) == 2 {
			return strings.TrimSuffix(m[1], ".git")
		}
	}
	return ""
}

var reVerHint = regexp.MustCompile(`v?(\d+\.\d+\.\d+)`)

func extractVersionHint(text string) string {
	if m := reVerHint.FindStringSubmatch(text); len(m) == 2 {
		return m[1]
	}
	return ""
}

func shortRef(ref string) string {
	s := strings.TrimSpace(ref)
	if len(s) > 12 {
		return s[:8]
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseTimeLoose(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
