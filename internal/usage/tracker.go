package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/store"
)

const (
	defaultMaxFilesPerPass = 300
	defaultMaxBytesPerPass = 32 << 20 // 32 MiB memory/CPU budget per background pass
	staleEventShardAge     = 24 * time.Hour
)

var (
	cacheMu       sync.Mutex
	refreshMu     sync.Mutex
	refreshing    atomic.Bool
	refreshWaitMu sync.Mutex
	refreshDone   chan struct{}
)

// CachePath returns $KITATLAS_HOME/usage_cache.json.
func CachePath(homeDir string) string {
	return filepath.Join(homeDir, "usage_cache.json")
}

// EventsDir returns $KITATLAS_HOME/usage_events.
func EventsDir(homeDir string) string {
	return filepath.Join(homeDir, "usage_events")
}

// IsRefreshing reports whether a background incremental usage scan is currently running.
func IsRefreshing() bool {
	return refreshing.Load()
}

// AppendHookCommand writes a secret-free, lock-free usage event into a per-conversation shard file.
// Safe under high concurrency (20+ parallel subagents) because each conversation owns its own shard.
func AppendHookCommand(homeDir, convID, harness, cmdLine string, at time.Time) error {
	if strings.TrimSpace(homeDir) == "" {
		return nil
	}
	exes := ExtractExecutables(cmdLine)
	if len(exes) == 0 {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	sid := strings.TrimSpace(convID)
	if sid == "" {
		sid = "default"
	}
	dir := EventsDir(homeDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sessHash := canonicalSessionHash(harness, sid)
	hClean := strings.TrimSpace(harness)
	var buf bytes.Buffer
	for _, exe := range exes {
		ev := HookEvent{
			TS:      at.UTC().Unix(),
			Exe:     exe,
			Session: sessHash,
			Harness: hClean,
		}
		line, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if buf.Len() == 0 {
		return nil
	}

	shardPath := filepath.Join(dir, safeShardName(sid)+".jsonl")
	f, err := os.OpenFile(shardPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(buf.Bytes())
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func safeShardName(convID string) string {
	var b strings.Builder
	for _, r := range convID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 64 {
			break
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

// LoadCached loads $KITATLAS_HOME/usage_cache.json in <1ms without scanning any logs.
func LoadCached(homeDir string) (*UsageCache, error) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	return loadCacheLocked(homeDir)
}

func loadCacheLocked(homeDir string) (*UsageCache, error) {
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
	if err := json.Unmarshal(data, c); err != nil || c.SchemaVersion != CacheSchemaVersion {
		return newEmptyCache(), nil
	}
	// Self-heal caches poisoned by an empty-asset scan (cursors advanced to EOF with 0 tracked assets).
	if c.TrackedAssets == 0 && len(c.Cursors) > 0 {
		return newEmptyCache(), nil
	}
	ensureCacheMaps(c)
	return c, nil
}

func newEmptyCache() *UsageCache {
	c := &UsageCache{SchemaVersion: CacheSchemaVersion}
	ensureCacheMaps(c)
	return c
}

func ensureCacheMaps(c *UsageCache) {
	if c.Cursors == nil {
		c.Cursors = make(map[string]FileCursor)
	}
	if c.DailyBuckets == nil {
		c.DailyBuckets = make(map[string]map[string]int)
	}
	if c.SessionsSeen == nil {
		c.SessionsSeen = make(map[string][]string)
	}
	if c.Stats == nil {
		c.Stats = make(map[string]*AssetUsage)
	}
}

var errCacheSchemaNewer = errors.New("usage cache on disk has a newer schema_version")

func diskCacheSchemaVersion(homeDir string) (int, error) {
	data, err := os.ReadFile(CachePath(homeDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	var hdr struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &hdr); err != nil {
		return 0, nil
	}
	return hdr.SchemaVersion, nil
}

func saveCacheLocked(homeDir string, c *UsageCache) error {
	if strings.TrimSpace(homeDir) == "" {
		return nil
	}
	// Refuse to downgrade a newer schema written by another concurrently running binary.
	diskVer, err := diskCacheSchemaVersion(homeDir)
	if err != nil {
		return err
	}
	if diskVer > CacheSchemaVersion {
		return errCacheSchemaNewer
	}
	c.SchemaVersion = CacheSchemaVersion
	c.UpdatedAt = model.NowRFC3339()
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return store.AtomicWrite(CachePath(homeDir), data)
}

// RefreshSync performs one bounded incremental pass over local transcripts and hook event shards,
// updates $KITATLAS_HOME/usage_cache.json, and returns fresh stats.
// Serialized by refreshMu so concurrent RefreshSync calls never double-count the same byte range,
// while LoadCached remains completely non-blocking (<1ms).
func RefreshSync(opts RefreshOptions, assets []model.Asset) (*UsageCache, RefreshResult, error) {
	refreshMu.Lock()
	defer refreshMu.Unlock()

	start := time.Now()
	// Never scan or advance transcript cursors with an empty asset catalog (prevents cold-start EOF poisoning).
	if len(assets) == 0 {
		cacheMu.Lock()
		c, err := loadCacheLocked(opts.HomeDir)
		cacheMu.Unlock()
		return c, RefreshResult{DurationMS: time.Since(start).Milliseconds()}, err
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if opts.IdleThresholdDays < 1 {
		opts.IdleThresholdDays = 30
	}
	if opts.MaxFilesPerPass <= 0 {
		opts.MaxFilesPerPass = defaultMaxFilesPerPass
	}
	if opts.MaxBytesPerPass <= 0 {
		opts.MaxBytesPerPass = defaultMaxBytesPerPass
	}
	userHome := strings.TrimSpace(opts.UserHomeDir)
	if userHome == "" {
		userHome, _ = os.UserHomeDir()
	}

	matcher := NewAssetMatcherWithHome(assets, userHome)

	cacheMu.Lock()
	diskVer, diskErr := diskCacheSchemaVersion(opts.HomeDir)
	if diskErr == nil && diskVer > CacheSchemaVersion {
		cacheMu.Unlock()
		return newEmptyCache(), RefreshResult{DurationMS: time.Since(start).Milliseconds()}, nil
	}
	c, err := loadCacheLocked(opts.HomeDir)
	if err != nil {
		cacheMu.Unlock()
		return nil, RefreshResult{}, err
	}
	wasEmpty := c.UpdatedAt == ""
	// Snapshot existing cursors so file I/O happens outside cacheMu.
	prevCursors := make(map[string]FileCursor, len(c.Cursors))
	for k, v := range c.Cursors {
		prevCursors[k] = v
	}
	cacheMu.Unlock()

	var allEvents []observedEvent
	updatedCursors := make(map[string]FileCursor)
	var staleCursors []string
	var res RefreshResult
	var totalBytes int64

	// Discover host transcripts first so we know which sessions already have an authoritative
	// transcript log (prevents 2x double counting when both Hook shards and transcripts exist).
	transcripts := DiscoverTranscriptFiles(userHome)
	transcriptSessions := make(map[string]bool, len(transcripts))
	for _, tf := range transcripts {
		if tf.SessionID != "" {
			transcriptSessions[tf.SessionID] = true
		}
	}

	// 1. Scan per-conversation Hook event shards (skip events already covered by an active transcript).
	if strings.TrimSpace(opts.HomeDir) != "" {
		evDir := EventsDir(opts.HomeDir)
		if entries, err := os.ReadDir(evDir); err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
					continue
				}
				fp := filepath.Join(evDir, e.Name())
				fi, err := e.Info()
				if err != nil {
					continue
				}
				cur := prevCursors[fp]
				if fi.Size() != cur.Size || fi.ModTime().Unix() != cur.ModUnix || cur.ByteOffset < fi.Size() {
					newOff, readN, evs, rerr := scanHookShardIncremental(fp, cur.ByteOffset, matcher)
					if rerr == nil {
						totalBytes += readN
						res.FilesScanned++
						for _, ev := range evs {
							if ev.SessionID != "" && transcriptSessions[ev.SessionID] {
								continue
							}
							allEvents = append(allEvents, ev)
						}
						updatedCursors[fp] = FileCursor{
							Size:       fi.Size(),
							ModUnix:    fi.ModTime().Unix(),
							ByteOffset: newOff,
						}
					}
				}
				// Clean up fully-consumed shards older than 24h to keep usage_events/ tidy.
				latestCur := updatedCursors[fp]
				if latestCur.Size == 0 {
					latestCur = cur
				}
				if now.Sub(fi.ModTime()) > staleEventShardAge && latestCur.ByteOffset >= fi.Size() {
					if os.Remove(fp) == nil {
						delete(updatedCursors, fp)
						staleCursors = append(staleCursors, fp)
					}
				}
			}
		}
	}

	// 2. Incrementally scan host transcripts (newest changed files first).
	var changed []transcriptFile
	for _, tf := range transcripts {
		cur, ok := prevCursors[tf.Path]
		if !ok || cur.Size != tf.Size || cur.ModUnix != tf.ModUnix || cur.ByteOffset < tf.Size {
			changed = append(changed, tf)
		}
	}
	sort.Slice(changed, func(i, j int) bool {
		return changed[i].ModUnix > changed[j].ModUnix
	})

	for idx, tf := range changed {
		if res.FilesScanned >= opts.MaxFilesPerPass || totalBytes >= opts.MaxBytesPerPass {
			res.HasMore = idx < len(changed)
			break
		}
		cur := prevCursors[tf.Path]
		remBytes := opts.MaxBytesPerPass - totalBytes
		newOff, readN, evs, rerr := scanTranscriptIncremental(tf.Path, tf.SessionID, cur.ByteOffset, time.Unix(tf.ModUnix, 0).UTC(), matcher, remBytes)
		if rerr != nil {
			continue
		}
		totalBytes += readN
		res.FilesScanned++
		allEvents = append(allEvents, evs...)
		updatedCursors[tf.Path] = FileCursor{
			Size:       tf.Size,
			ModUnix:    tf.ModUnix,
			ByteOffset: newOff,
			SessionID:  tf.SessionID,
		}
		if newOff < tf.Size {
			res.HasMore = true
			break
		}
	}

	// 3. Merge into persistent cache under lock and recompute window metrics.
	cacheMu.Lock()
	defer cacheMu.Unlock()
	c, err = loadCacheLocked(opts.HomeDir)
	if err != nil {
		return nil, res, err
	}
	for _, stale := range staleCursors {
		delete(c.Cursors, stale)
	}
	for p, cur := range updatedCursors {
		c.Cursors[p] = cur
	}
	for _, ev := range allEvents {
		applyEventToCache(c, ev, now)
	}
	res.EventsAdded = len(allEvents)
	res.InitialBackfill = wasEmpty
	c.TrackedAssets = len(assets)
	pruneOldDailyBuckets(c, now)
	recomputeAllStats(c, assets, opts.IdleThresholdDays, now)

	// Avoid writing usage_cache.json on tiny non-tool chat appends (<64 KiB) to keep live polling zero-churn.
	if len(allEvents) > 0 || len(staleCursors) > 0 || wasEmpty || totalBytes >= 64*1024 {
		_ = saveCacheLocked(opts.HomeDir, c)
	}

	res.DurationMS = time.Since(start).Milliseconds()
	return c, res, nil
}

// RefreshAsync launches a single-flight background incremental scan (Stale-While-Revalidate).
// If another scan is already running or assets is empty, it returns false immediately without blocking.
func RefreshAsync(opts RefreshOptions, assets []model.Asset, onUpdated func()) bool {
	started, _ := RefreshAsyncWithDone(opts, assets, onUpdated)
	return started
}

// RefreshAsyncWithDone launches (or joins) a single-flight background incremental scan and returns
// a channel closed when the active scan finishes so callers can optionally wait a short bounded window.
func RefreshAsyncWithDone(opts RefreshOptions, assets []model.Asset, onUpdated func()) (bool, <-chan struct{}) {
	if len(assets) == 0 {
		return false, nil
	}
	refreshWaitMu.Lock()
	if !refreshing.CompareAndSwap(false, true) {
		done := refreshDone
		refreshWaitMu.Unlock()
		return false, done
	}
	done := make(chan struct{})
	refreshDone = done
	refreshWaitMu.Unlock()

	assetsCopy := make([]model.Asset, len(assets))
	copy(assetsCopy, assets)
	go func() {
		defer func() {
			refreshWaitMu.Lock()
			refreshing.Store(false)
			if refreshDone == done {
				refreshDone = nil
			}
			close(done)
			refreshWaitMu.Unlock()
		}()
		_, res, err := RefreshSync(opts, assetsCopy)
		if err == nil && (res.EventsAdded > 0 || res.InitialBackfill) && onUpdated != nil {
			onUpdated()
		}
	}()
	return true, done
}

func scanHookShardIncremental(path string, startOffset int64, matcher *AssetMatcher) (int64, int64, []observedEvent, error) {
	f, err := os.Open(path)
	if err != nil {
		return startOffset, 0, nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return startOffset, 0, nil, err
	}
	if fi.Size() < startOffset {
		startOffset = 0
	}
	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			return startOffset, 0, nil, err
		}
	}

	reader := bufio.NewReaderSize(f, 16*1024)
	offset := startOffset
	var bytesRead int64
	var events []observedEvent

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) == 0 && readErr != nil {
			break
		}
		if !bytes.HasSuffix(line, []byte{'\n'}) {
			break
		}
		offset += int64(len(line))
		bytesRead += int64(len(line))

		var ev HookEvent
		if err := json.Unmarshal(bytes.TrimSpace(line), &ev); err == nil {
			if id := matcher.MatchExe(ev.Exe); id != "" {
				at := time.Unix(ev.TS, 0).UTC()
				if ev.TS <= 0 {
					at = fi.ModTime().UTC()
				}
				events = append(events, observedEvent{
					AssetID:   id,
					SessionID: ev.Session,
					At:        at,
				})
			}
		}
		if readErr != nil {
			break
		}
	}
	return offset, bytesRead, events, nil
}

func applyEventToCache(c *UsageCache, ev observedEvent, now time.Time) {
	st, ok := c.Stats[ev.AssetID]
	if !ok || st == nil {
		st = &AssetUsage{AssetID: ev.AssetID, IdleDays: -1}
		c.Stats[ev.AssetID] = st
	}
	st.CallCount++

	at := ev.At.UTC()
	if at.IsZero() {
		at = now.UTC()
	}
	atStr := at.Format(time.RFC3339)
	if st.FirstUsedAt == "" || atStr < st.FirstUsedAt {
		st.FirstUsedAt = atStr
	}
	if st.LastUsedAt == "" || atStr > st.LastUsedAt {
		st.LastUsedAt = atStr
	}

	// Track distinct sessions with sliding-window eviction so active sessions
	// past maxSessionsPerItem never inflate SessionCount on repeated calls.
	if ev.SessionID != "" {
		seen := c.SessionsSeen[ev.AssetID]
		found := false
		for _, s := range seen {
			if s == ev.SessionID {
				found = true
				break
			}
		}
		if !found {
			if len(seen) >= maxSessionsPerItem {
				seen = append(seen[1:], ev.SessionID)
			} else {
				seen = append(seen, ev.SessionID)
			}
			c.SessionsSeen[ev.AssetID] = seen
			st.SessionCount++
		}
	}

	// Update daily bucket if within retention window.
	if now.Sub(at) <= time.Duration(dailyBucketMaxDays)*24*time.Hour {
		dayKey := at.Format("2006-01-02")
		dm := c.DailyBuckets[ev.AssetID]
		if dm == nil {
			dm = make(map[string]int)
			c.DailyBuckets[ev.AssetID] = dm
		}
		dm[dayKey]++
	}
}

func pruneOldDailyBuckets(c *UsageCache, now time.Time) {
	cutoff := now.UTC().AddDate(0, 0, -dailyBucketMaxDays).Format("2006-01-02")
	for id, dm := range c.DailyBuckets {
		for day := range dm {
			if day < cutoff {
				delete(dm, day)
			}
		}
		if len(dm) == 0 {
			delete(c.DailyBuckets, id)
		}
	}
}

func recomputeAllStats(c *UsageCache, assets []model.Asset, idleThresholdDays int, now time.Time) {
	if idleThresholdDays < 1 {
		idleThresholdDays = 30
	}
	nowUTC := now.UTC()
	cut7 := nowUTC.AddDate(0, 0, -7).Format("2006-01-02")
	cut30 := nowUTC.AddDate(0, 0, -30).Format("2006-01-02")

	assetByID := make(map[string]model.Asset, len(assets))
	for _, a := range assets {
		assetByID[a.ID] = a
	}

	for id, st := range c.Stats {
		if st == nil {
			continue
		}
		var c7, c30 int
		for day, cnt := range c.DailyBuckets[id] {
			if day >= cut30 {
				c30 += cnt
			}
			if day >= cut7 {
				c7 += cnt
			}
		}
		st.Calls7d = c7
		st.Calls30d = c30
		if st.LastUsedAt != "" {
			if lt, err := time.Parse(time.RFC3339, st.LastUsedAt); err == nil {
				days := int(nowUTC.Sub(lt).Hours() / 24)
				if days < 0 {
					days = 0
				}
				st.IdleDays = days
			}
		} else {
			st.IdleDays = -1
		}
		st.Status = classifyStatus(st, assetByID[id], idleThresholdDays, nowUTC)
	}
}

// EvaluateAssetUsage returns a ready-to-display AssetUsage for any asset (including never-used ones).
func EvaluateAssetUsage(c *UsageCache, a model.Asset, idleThresholdDays int, now time.Time) AssetUsage {
	if idleThresholdDays < 1 {
		idleThresholdDays = 30
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if c != nil && c.Stats != nil {
		if st, ok := c.Stats[a.ID]; ok && st != nil {
			cp := *st
			if cp.LastUsedAt != "" {
				if lt, err := time.Parse(time.RFC3339, cp.LastUsedAt); err == nil {
					days := int(now.UTC().Sub(lt).Hours() / 24)
					if days < 0 {
						days = 0
					}
					cp.IdleDays = days
				}
			}
			cp.Status = classifyStatus(&cp, a, idleThresholdDays, now.UTC())
			return cp
		}
	}
	zero := AssetUsage{
		AssetID:  a.ID,
		IdleDays: -1,
	}
	zero.Status = classifyStatus(&zero, a, idleThresholdDays, now.UTC())
	return zero
}

func classifyStatus(st *AssetUsage, a model.Asset, idleThresholdDays int, now time.Time) string {
	if st.CallCount > 0 {
		if st.Calls30d >= 10 || (st.SessionCount >= 5 && st.IdleDays >= 0 && st.IdleDays <= 14) {
			return StatusFrequent
		}
		if st.IdleDays >= 0 && st.IdleDays <= 7 {
			return StatusRecent
		}
		if st.IdleDays >= idleThresholdDays {
			return StatusInactive
		}
		return StatusLow
	}
	// Never recorded a call: check installation grace period (7 days) so brand-new tools aren't flagged inactive.
	if installedAgeDays(a, now) < newGracePeriodDays {
		return StatusNew
	}
	return StatusNever
}

func installedAgeDays(a model.Asset, now time.Time) int {
	// 1. Explicit first-install timestamp always wins.
	if ts := strings.TrimSpace(a.InstalledAt); ts != "" {
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			days := int(now.Sub(t).Hours() / 24)
			if days < 0 {
				return 0
			}
			return days
		}
	}
	// 2. For auto-discovered skills/plugins/apps, use actual filesystem mtime (NEVER a.UpdatedAt,
	//    which is merely the timestamp of the last `kitatlas scan` refresh).
	if a.Kind != model.KindMCP {
		if p := strings.TrimSpace(a.Path); p != "" {
			if fi, err := os.Stat(p); err == nil {
				days := int(now.Sub(fi.ModTime()).Hours() / 24)
				if days < 0 {
					return 0
				}
				return days
			}
		}
	}
	// 3. Only manually registered records without InstalledAt fall back to UpdatedAt.
	if a.Source == "manual" {
		if ts := strings.TrimSpace(a.UpdatedAt); ts != "" {
			if t, err := time.Parse(time.RFC3339, ts); err == nil {
				days := int(now.Sub(t).Hours() / 24)
				if days < 0 {
					return 0
				}
				return days
			}
		}
	}
	return newGracePeriodDays
}

// ComputeActivitySummary aggregates multi-window inactivity buckets and idle MCP overhead.
func ComputeActivitySummary(c *UsageCache, assets []model.Asset, sizeByID map[string]int64, idleThresholdDays int, now time.Time) ActivitySummary {
	return ComputeActivitySummaryFromMap(c, nil, assets, sizeByID, idleThresholdDays, now)
}

// ComputeActivitySummaryFromMap reuses pre-evaluated per-asset usage stats to avoid duplicate os.Stat calls.
func ComputeActivitySummaryFromMap(c *UsageCache, pre map[string]AssetUsage, assets []model.Asset, sizeByID map[string]int64, idleThresholdDays int, now time.Time) ActivitySummary {
	if idleThresholdDays < 1 {
		idleThresholdDays = 30
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sum := ActivitySummary{
		IdleThresholdDays: idleThresholdDays,
		Scanning:          IsRefreshing(),
	}
	if c != nil {
		sum.UpdatedAt = c.UpdatedAt
	}

	for _, a := range assets {
		if a.Kind == model.KindRule || IsSelfKitAtlasAsset(a) {
			continue
		}
		sum.TrackedCount++
		u, ok := pre[a.ID]
		if !ok {
			u = EvaluateAssetUsage(c, a, idleThresholdDays, now)
		}

		if u.CallCount > 0 && u.IdleDays >= 0 && u.IdleDays <= 30 {
			sum.Active30dCount++
		}
		if u.CallCount > 0 && u.IdleDays >= 0 && u.IdleDays <= 7 {
			sum.Buckets.Active7d++
		}

		// Multi-window inactivity buckets (never-used assets past the 7d grace period count into all idle windows).
		if u.Status == StatusNever {
			sum.Buckets.NeverUsed++
			sum.Buckets.Idle3d++
			sum.Buckets.Idle7d++
			sum.Buckets.Idle14d++
			sum.Buckets.Idle30d++
			sum.NeverUsedCount++
			sum.InactiveCount++
		} else if u.CallCount > 0 {
			if u.IdleDays >= 3 {
				sum.Buckets.Idle3d++
			}
			if u.IdleDays >= 7 {
				sum.Buckets.Idle7d++
			}
			if u.IdleDays >= 14 {
				sum.Buckets.Idle14d++
			}
			if u.IdleDays >= idleThresholdDays {
				sum.Buckets.Idle30d++
			}
			if u.Status == StatusInactive {
				sum.InactiveCount++
			}
		}

		if u.Status == StatusInactive || u.Status == StatusNever {
			if sz := sizeByID[a.ID]; sz > 0 {
				sum.ReclaimableBytes += sz
			} else if a.Bytes > 0 {
				sum.ReclaimableBytes += a.Bytes
			}
			if a.Kind == model.KindMCP && a.Enabled {
				sum.IdleMCPCount++
				if a.EstimatedTokens > 0 {
					sum.IdleMCPTokens += a.EstimatedTokens
				} else {
					sum.IdleMCPUnmeasured++
				}
				sum.IdleMCPIDs = append(sum.IdleMCPIDs, a.ID)
			}
		}
	}
	sort.Strings(sum.IdleMCPIDs)
	return sum
}
