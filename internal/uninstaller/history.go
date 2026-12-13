package uninstaller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
)

const maxHistoryEntries = 50

// UninstallRecord captures a zero-secret, reversible summary of a completed KitAtlas uninstall.
type UninstallRecord struct {
	ID             string            `json:"id"`
	AssetID        string            `json:"asset_id"`
	AssetName      string            `json:"asset_name"`
	Kind           model.AssetKind   `json:"kind"`
	TargetPath     string            `json:"target_path,omitempty"`
	ReclaimedBytes int64             `json:"reclaimed_bytes,omitempty"`
	TrashedPaths   []string          `json:"trashed_paths,omitempty"`
	RemovedPath    []string          `json:"removed_path_entries,omitempty"`
	RemovedEnv     map[string]string `json:"removed_env_vars,omitempty"`
	EnvBackupPath  string            `json:"env_backup_path,omitempty"`
	RestoredAt     string            `json:"restored_at,omitempty"`
	RemovedAt      string            `json:"removed_at"`
}

func historyFilePath(storeHome string) string {
	return filepath.Join(filepath.Clean(storeHome), "history.json")
}

// LoadHistory reads recent uninstall records (newest first) from <storeHome>/history.json.
func LoadHistory(storeHome string) ([]UninstallRecord, error) {
	if strings.TrimSpace(storeHome) == "" {
		return []UninstallRecord{}, nil
	}
	data, err := os.ReadFile(historyFilePath(storeHome))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []UninstallRecord{}, nil
		}
		return nil, err
	}
	var list []UninstallRecord
	if err := json.Unmarshal(data, &list); err != nil {
		return []UninstallRecord{}, nil
	}
	if list == nil {
		return []UninstallRecord{}, nil
	}
	return list, nil
}

// SaveHistory atomically writes history.json capped at maxHistoryEntries.
func SaveHistory(storeHome string, list []UninstallRecord) error {
	if strings.TrimSpace(storeHome) == "" {
		return nil
	}
	if len(list) > maxHistoryEntries {
		list = list[:maxHistoryEntries]
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(historyFilePath(storeHome), append(data, '\n'))
}

// AppendHistory prepends a scrubbed UninstallRecord to <storeHome>/history.json.
func AppendHistory(storeHome string, rec UninstallRecord) error {
	if strings.TrimSpace(storeHome) == "" {
		return nil
	}
	rec = sanitizeHistoryRecord(rec)
	if rec.ID == "" {
		rec.ID = fmt.Sprintf("un-%d", time.Now().UTC().UnixNano())
	}
	if rec.RemovedAt == "" {
		rec.RemovedAt = model.NowRFC3339()
	}
	list, err := LoadHistory(storeHome)
	if err != nil {
		return err
	}
	next := make([]UninstallRecord, 0, len(list)+1)
	next = append(next, rec)
	next = append(next, list...)
	return SaveHistory(storeHome, next)
}

// RestoreEnvFromHistory incrementally restores only the PATH segments and non-secret tool env vars
// recorded in a specific uninstall entry, never overwriting unrelated newer environment entries.
func RestoreEnvFromHistory(ctx context.Context, storeHome, recordID string) (UninstallRecord, error) {
	id := strings.TrimSpace(recordID)
	if id == "" {
		return UninstallRecord{}, fmt.Errorf("history record id is required")
	}
	list, err := LoadHistory(storeHome)
	if err != nil {
		return UninstallRecord{}, err
	}
	idx := -1
	for i := range list {
		if list[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return UninstallRecord{}, fmt.Errorf("uninstall history record %q not found", id)
	}
	rec := list[idx]
	if len(rec.RemovedPath) == 0 && len(rec.RemovedEnv) == 0 {
		return rec, fmt.Errorf("该条卸载记录不包含环境变量变更")
	}
	if err := restoreUserEnvItems(ctx, rec.RemovedPath, rec.RemovedEnv); err != nil {
		return rec, err
	}
	rec.RestoredAt = model.NowRFC3339()
	list[idx] = rec
	if err := SaveHistory(storeHome, list); err != nil {
		return rec, err
	}
	return rec, nil
}

func sanitizeHistoryRecord(rec UninstallRecord) UninstallRecord {
	rec.TargetPath = redact.ScrubText(rec.TargetPath, nil)
	if len(rec.RemovedEnv) > 0 {
		safe := make(map[string]string, len(rec.RemovedEnv))
		for k, v := range rec.RemovedEnv {
			if isSecretEnvKeyName(k) || redact.HasSuspiciousSecret(v) {
				continue
			}
			safe[k] = v
		}
		if len(safe) == 0 {
			rec.RemovedEnv = nil
		} else {
			rec.RemovedEnv = safe
		}
	}
	return rec
}

func sanitizeEnvBackupMap(raw map[string]string) map[string]string {
	safe := make(map[string]string, len(raw))
	for k, v := range raw {
		if isSecretEnvKeyName(k) || redact.HasSuspiciousSecret(v) {
			continue
		}
		safe[k] = v
	}
	return safe
}

func isSecretEnvKeyName(k string) bool {
	up := strings.ToUpper(strings.TrimSpace(k))
	for _, kw := range []string{"KEY", "TOKEN", "SECRET", "PASS", "AUTH", "CREDENTIAL", "COOKIE", "PRIVATE"} {
		if strings.Contains(up, kw) {
			return true
		}
	}
	return false
}
