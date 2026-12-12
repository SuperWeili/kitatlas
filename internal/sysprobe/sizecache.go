package sysprobe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const sizeCacheFileName = "sizecache.json"

type persistedSizeEntry struct {
	Bytes     int64 `json:"b"`
	DirMtime  int64 `json:"m"`
	UpdatedAt int64 `json:"u"`
}

type persistedSizeCache struct {
	Version int                           `json:"v"`
	Entries map[string]persistedSizeEntry `json:"entries"`
}

var (
	bgSizeMu       sync.Mutex
	bgSizeInFlight = make(map[string]bool)
	sizeSaveMu     sync.Mutex
)

// LoadSizeCache loads persisted directory byte counts from $KITATLAS_HOME/sizecache.json into memory.
// Never overwrites fresher in-memory entries. Safe to call repeatedly on startup (< 1 ms).
func LoadSizeCache(storeHome string) {
	if strings.TrimSpace(storeHome) == "" {
		return
	}
	raw, err := os.ReadFile(filepath.Join(storeHome, sizeCacheFileName))
	if err != nil || len(raw) == 0 {
		return
	}
	var disk persistedSizeCache
	if err := json.Unmarshal(raw, &disk); err != nil || len(disk.Entries) == 0 {
		return
	}
	sizeCacheMu.Lock()
	defer sizeCacheMu.Unlock()
	for k, e := range disk.Entries {
		if k == "" || e.Bytes < 0 {
			continue
		}
		exp := time.Unix(e.UpdatedAt, 0).Add(sizeCacheTTL)
		if existing, ok := sizeCache[k]; ok && existing.expiresAt.After(exp) {
			continue
		}
		sizeCache[k] = sizeCacheEntry{
			bytes:     e.Bytes,
			dirMtime:  e.DirMtime,
			expiresAt: exp,
		}
	}
}

// SaveSizeCache atomically persists the current in-memory size cache to $KITATLAS_HOME/sizecache.json.
func SaveSizeCache(storeHome string) {
	if strings.TrimSpace(storeHome) == "" {
		return
	}
	sizeSaveMu.Lock()
	defer sizeSaveMu.Unlock()

	sizeCacheMu.RLock()
	if len(sizeCache) == 0 {
		sizeCacheMu.RUnlock()
		return
	}
	entries := make(map[string]persistedSizeEntry, len(sizeCache))
	for k, e := range sizeCache {
		entries[k] = persistedSizeEntry{
			Bytes:     e.bytes,
			DirMtime:  e.dirMtime,
			UpdatedAt: e.expiresAt.Add(-sizeCacheTTL).Unix(),
		}
	}
	sizeCacheMu.RUnlock()

	data, err := json.Marshal(persistedSizeCache{Version: 1, Entries: entries})
	if err != nil {
		return
	}
	if err := os.MkdirAll(storeHome, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(storeHome, ".sizecache-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, filepath.Join(storeHome, sizeCacheFileName)); err != nil {
		_ = os.Remove(tmpName)
	}
}

// ComputeSizesFast implements Stale-While-Revalidate directory size lookup:
//   - Instantly returns all cached/file sizes in < 1 ms with ZERO recursive directory walks.
//   - Queues only missing or stale directories into a deduplicated low-load background refresher (2 workers)
//     that persists sizecache.json and invokes onUpdated if any measurement changed.
func ComputeSizesFast(paths []string, storeHome string, onUpdated func()) map[string]int64 {
	out := make(map[string]int64, len(paths))
	if len(paths) == 0 {
		return out
	}

	now := time.Now()
	seen := make(map[string]struct{}, len(paths))
	var needRefresh []string

	for _, raw := range paths {
		clean := filepath.Clean(strings.TrimSpace(raw))
		if clean == "" || clean == "." || isRemoteURL(clean) {
			continue
		}
		key := normKey(clean)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		fi, err := os.Lstat(clean)
		if err != nil {
			continue
		}
		mtime := fi.ModTime().UnixNano()
		// Single files need zero directory walking.
		if !fi.IsDir() {
			sz := fi.Size()
			out[key] = sz
			sizeCacheMu.Lock()
			sizeCache[key] = sizeCacheEntry{bytes: sz, dirMtime: mtime, expiresAt: now.Add(sizeCacheTTL)}
			sizeCacheMu.Unlock()
			continue
		}

		sizeCacheMu.RLock()
		ent, ok := sizeCache[key]
		sizeCacheMu.RUnlock()
		if ok {
			out[key] = ent.bytes
			if now.Before(ent.expiresAt) && ent.dirMtime == mtime {
				continue
			}
		}
		needRefresh = append(needRefresh, clean)
	}

	if len(needRefresh) > 0 {
		scheduleBackgroundSizeRefresh(needRefresh, storeHome, onUpdated)
	}
	return out
}

func scheduleBackgroundSizeRefresh(paths []string, storeHome string, onUpdated func()) {
	bgSizeMu.Lock()
	var queued []string
	for _, p := range paths {
		k := normKey(p)
		if bgSizeInFlight[k] {
			continue
		}
		bgSizeInFlight[k] = true
		queued = append(queued, p)
	}
	bgSizeMu.Unlock()

	if len(queued) == 0 {
		return
	}

	go func() {
		defer func() {
			bgSizeMu.Lock()
			for _, p := range queued {
				delete(bgSizeInFlight, normKey(p))
			}
			bgSizeMu.Unlock()
		}()

		const lowLoadWorkers = 2
		workers := lowLoadWorkers
		if len(queued) < workers {
			workers = len(queued)
		}
		jobs := make(chan string, len(queued))
		for _, p := range queued {
			jobs <- p
		}
		close(jobs)

		var changedMu sync.Mutex
		changed := false
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for p := range jobs {
					key := normKey(p)
					sizeCacheMu.RLock()
					prev, hadPrev := sizeCache[key]
					sizeCacheMu.RUnlock()

					// Measure fresh without clearing the stale cache entry so UI never flickers to 0 bytes mid-walk.
					fi, serr := os.Lstat(p)
					if serr != nil {
						continue
					}
					fresh := measureAndCacheSize(p, fi, 250*time.Millisecond)
					if !hadPrev || prev.bytes != fresh {
						changedMu.Lock()
						changed = true
						changedMu.Unlock()
					}
				}
			}()
		}
		wg.Wait()

		SaveSizeCache(storeHome)
		if changed && onUpdated != nil {
			onUpdated()
		}
	}()
}
