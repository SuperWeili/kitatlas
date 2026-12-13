package upstream

import (
	"net/http"
	"time"
)

const (
	CacheSchemaVersion = 1

	ProviderSkillLock     = "skill-lock"
	ProviderGit           = "git"
	ProviderNPM           = "npm"
	ProviderGitHubRelease = "github-release"
)

// UpdateInfo describes the upstream release/commit status for a single tracked asset.
// Focuses strictly on human-readable feature highlights ("What's New") rather than raw code diffs.
type UpdateInfo struct {
	AssetID      string   `json:"asset_id"`
	AssetName    string   `json:"asset_name,omitempty"`
	Provider     string   `json:"provider"`
	SourceRepo   string   `json:"source_repo,omitempty"` // e.g. "anthropics/skills" or npm package name
	SkillPath    string   `json:"skill_path,omitempty"`  // e.g. "skills/pdf/SKILL.md"
	CurrentRef   string   `json:"current_ref,omitempty"`
	LatestRef    string   `json:"latest_ref,omitempty"`
	HasUpdate    bool     `json:"has_update"`
	Ignored      bool     `json:"ignored,omitempty"`
	CanAutoApply bool     `json:"can_auto_apply"`
	PublishedAt  string   `json:"published_at,omitempty"`
	ReleaseURL   string   `json:"release_url,omitempty"`
	SummaryTitle string   `json:"summary_title,omitempty"`
	Highlights   []string `json:"highlights,omitempty"`
	CheckedAt    string   `json:"checked_at"`
	Error        string   `json:"error,omitempty"`
}

// UpdateCache is persisted at $KITATLAS_HOME/updates_cache.json (compact UI-facing state, <5KB).
type UpdateCache struct {
	SchemaVersion  int                   `json:"schema_version"`
	LastCheckedAt  string                `json:"last_checked_at,omitempty"`
	IgnoredRefs    map[string]string     `json:"ignored_refs,omitempty"`     // asset_id -> ignored LatestRef
	AppliedRefs    map[string]string     `json:"applied_refs,omitempty"`     // asset_id -> last applied LatestRef
	SyncedTreeSHAs map[string]string     `json:"synced_tree_shas,omitempty"` // asset_id -> last verified/applied Git tree SHA
	Items          map[string]UpdateInfo `json:"items"`
}

// etagStore is persisted separately at $KITATLAS_HOME/updates_etags.json so cold dashboard loads
// never unmarshal cached GitHub API JSON payloads.
type etagStore struct {
	ETags    map[string]string `json:"etags,omitempty"`
	Payloads map[string][]byte `json:"payloads,omitempty"`
}

// UpdatesSummary provides compact dashboard KPI metrics.
type UpdatesSummary struct {
	LastCheckedAt  string `json:"last_checked_at,omitempty"`
	AvailableCount int    `json:"available_count"`
	CheckedCount   int    `json:"checked_count"`
	Checking       bool   `json:"checking,omitempty"`
}

// UpdateBackupRecord tracks an automated pre-update backup for one-click rollback.
type UpdateBackupRecord struct {
	ID                string `json:"id"`
	AssetID           string `json:"asset_id"`
	AssetName         string `json:"asset_name"`
	Provider          string `json:"provider"`
	TargetPath        string `json:"target_path"`
	BackupDir         string `json:"backup_dir"`
	FromRef           string `json:"from_ref,omitempty"`
	ToRef             string `json:"to_ref,omitempty"`
	PrevLockUpdatedAt string `json:"prev_lock_updated_at,omitempty"`
	UserHome          string `json:"user_home,omitempty"`
	CreatedAt         string `json:"created_at"`
	RolledBack        bool   `json:"rolled_back,omitempty"`
	CanRollback       bool   `json:"can_rollback"`
}

// ApplyResult summarizes a completed asset update.
type ApplyResult struct {
	AssetID    string `json:"asset_id"`
	AssetName  string `json:"asset_name"`
	Provider   string `json:"provider"`
	TargetPath string `json:"target_path,omitempty"`
	FromRef    string `json:"from_ref,omitempty"`
	ToRef      string `json:"to_ref,omitempty"`
	BackupID   string `json:"backup_id,omitempty"`
	Updated    bool   `json:"updated"`
	Message    string `json:"message"`
}

// ApplyProgress tracks live in-memory update download/apply progress for UI feedback.
type ApplyProgress struct {
	AssetID   string `json:"asset_id"`
	Phase     string `json:"phase"` // listing|downloading|applying|done|error
	Message   string `json:"message"`
	Done      int    `json:"done"`
	Total     int    `json:"total"`
	Percent   int    `json:"percent"`
	Active    bool   `json:"active"`
	UpdatedAt string `json:"updated_at"`
}

// CheckOptions configures an upstream check pass.
type CheckOptions struct {
	HomeDir        string // Store home ($KITATLAS_HOME)
	UserHomeDir    string // OS user home override
	AssetIDs       []string
	Force          bool
	SkipBackup     bool // Optional: skip keeping a post-update rollback backup
	CacheTTL       time.Duration
	GitHubAPIBase  string // Default: https://api.github.com
	GitHubRawBase  string // Default: https://raw.githubusercontent.com
	NPMRegistry    string // Default: https://registry.npmjs.org
	HTTPClient     *http.Client
	MaxConcurrency int
}
