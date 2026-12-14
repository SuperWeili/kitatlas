package usage

import "time"

const (
	CacheSchemaVersion = 3

	StatusFrequent = "frequent" // High activity: >=10 calls in 30d or >=5 distinct sessions
	StatusRecent   = "recent"   // Used within the last 7 days
	StatusLow      = "low"      // Used between 7 days and idleThresholdDays ago
	StatusInactive = "inactive" // Previously used, but idle >= idleThresholdDays
	StatusNever    = "never"    // Installed >= 7 days with 0 recorded uses
	StatusNew      = "new"      // Installed < 7 days with 0 recorded uses (grace period)

	newGracePeriodDays = 7
	dailyBucketMaxDays = 35
	maxSessionsPerItem = 200
)

// AssetUsage holds privacy-safe aggregated usage metrics for a single asset.
// Zero conversation text, prompts, command arguments, or credentials are ever stored.
type AssetUsage struct {
	AssetID      string `json:"asset_id"`
	CallCount    int    `json:"call_count"`
	SessionCount int    `json:"session_count"`
	Calls7d      int    `json:"calls_7d"`
	Calls30d     int    `json:"calls_30d"`
	LastUsedAt   string `json:"last_used_at,omitempty"`
	FirstUsedAt  string `json:"first_used_at,omitempty"`
	IdleDays     int    `json:"idle_days"` // -1 when never used
	Status       string `json:"status"`    // frequent|recent|low|inactive|never|new
}

// FileCursor tracks incremental read progress for a single JSONL log file.
type FileCursor struct {
	Size       int64  `json:"size"`
	ModUnix    int64  `json:"mod_unix"`
	ByteOffset int64  `json:"byte_offset"`
	SessionID  string `json:"session_id,omitempty"`
}

// UsageCache is persisted to $KITATLAS_HOME/usage_cache.json.
type UsageCache struct {
	SchemaVersion int                       `json:"schema_version"`
	UpdatedAt     string                    `json:"updated_at"`
	TrackedAssets int                       `json:"tracked_assets,omitempty"`
	Cursors       map[string]FileCursor     `json:"cursors"`
	DailyBuckets  map[string]map[string]int `json:"daily_buckets,omitempty"` // asset_id -> YYYY-MM-DD -> count
	SessionsSeen  map[string][]string       `json:"sessions_seen,omitempty"` // asset_id -> deduped short session ids
	Stats         map[string]*AssetUsage    `json:"stats"`
}

// ActivityBuckets counts assets across selectable inactivity windows for the Activity dashboard.
type ActivityBuckets struct {
	Active7d  int `json:"active_7d"`
	Idle3d    int `json:"idle_3d"`
	Idle7d    int `json:"idle_7d"`
	Idle14d   int `json:"idle_14d"`
	Idle30d   int `json:"idle_30d"`
	NeverUsed int `json:"never_used"`
}

// ActivitySummary powers the dedicated Activity & Inactivity Dashboard and CLI summary.
type ActivitySummary struct {
	UpdatedAt         string          `json:"updated_at,omitempty"`
	IdleThresholdDays int             `json:"idle_threshold_days"`
	TrackedCount      int             `json:"tracked_count"`
	Active30dCount    int             `json:"active_30d_count"`
	InactiveCount     int             `json:"inactive_count"` // inactive + never
	NeverUsedCount    int             `json:"never_used_count"`
	IdleMCPCount      int             `json:"idle_mcp_count"`
	IdleMCPTokens     int             `json:"idle_mcp_tokens"`
	IdleMCPUnmeasured int             `json:"idle_mcp_unmeasured,omitempty"`
	ReclaimableBytes  int64           `json:"reclaimable_bytes"`
	IdleMCPIDs        []string        `json:"idle_mcp_ids,omitempty"`
	Buckets           ActivityBuckets `json:"buckets"`
	Scanning          bool            `json:"scanning,omitempty"`
}

// HookEvent is a compact, secret-free line appended per conversation in $KITATLAS_HOME/usage_events/.
type HookEvent struct {
	TS      int64  `json:"ts"`
	Exe     string `json:"exe"`
	Session string `json:"sid"`
	Harness string `json:"h,omitempty"`
}

// RefreshOptions configures an incremental usage scan pass.
type RefreshOptions struct {
	HomeDir           string // Store home ($KITATLAS_HOME)
	UserHomeDir       string // OS user home override (empty -> os.UserHomeDir)
	IdleThresholdDays int    // Default: 30
	MaxFilesPerPass   int    // Default: 300
	MaxBytesPerPass   int64  // Default: 32 MiB
	Now               time.Time
}

// RefreshResult reports work done during an incremental usage refresh pass.
type RefreshResult struct {
	FilesScanned    int
	EventsAdded     int
	HasMore         bool
	InitialBackfill bool
	DurationMS      int64
}
