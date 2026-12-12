package sysprobe

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPersistentSizeCacheAndFastLookup(t *testing.T) {
	storeHome := t.TempDir()
	appDir := filepath.Join(t.TempDir(), "DemoApp")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 4096)
	if err := os.WriteFile(filepath.Join(appDir, "app.bin"), payload, 0o644); err != nil {
		t.Fatal(err)
	}

	InvalidateSizeCache("")
	done := make(chan struct{}, 1)
	// First call: cold cache -> returns immediately and schedules background refresh.
	first := ComputeSizesFast([]string{appDir}, storeHome, func() {
		select {
		case done <- struct{}{}:
		default:
		}
	})
	if first[normKey(appDir)] != 0 {
		t.Fatalf("expected 0 on cold non-blocking lookup, got %d", first[normKey(appDir)])
	}

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for background size refresh")
	}

	// Verify sizecache.json was persisted on disk.
	if _, err := os.Stat(filepath.Join(storeHome, sizeCacheFileName)); err != nil {
		t.Fatalf("expected sizecache.json persisted: %v", err)
	}

	// Simulate process restart: wipe in-memory cache and reload from sizecache.json.
	InvalidateSizeCache("")
	LoadSizeCache(storeHome)

	reloaded := ComputeSizesFast([]string{appDir}, storeHome, nil)
	if reloaded[normKey(appDir)] != 4096 {
		t.Fatalf("expected 4096 bytes instantly from persisted sizecache.json, got %d", reloaded[normKey(appDir)])
	}
}
