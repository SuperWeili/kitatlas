package heal

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
)

func TestFindCandidatesSiblingVersionDriftAndApply(t *testing.T) {
	tmp := t.TempDir()
	// Simulate Google Drive upgrading from 134.0.1.0 -> 135.0.1.0 (while older 133.0.0.0 also exists).
	baseDir := filepath.Join(tmp, "Drive File Stream")
	oldExe := filepath.Join(baseDir, "134.0.1.0", "GoogleDriveFS.exe")
	olderExe := filepath.Join(baseDir, "133.0.0.0", "GoogleDriveFS.exe")
	newExe := filepath.Join(baseDir, "135.0.1.0", "GoogleDriveFS.exe")
	for _, p := range []string{olderExe, newExe} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("exe"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	asset := model.Asset{
		ID:          "local:app:google-drive",
		Name:        "Google Drive",
		Kind:        model.KindApp,
		Source:      "manual",
		Harness:     "local",
		Path:        oldExe,
		InstallRoot: filepath.Join(baseDir, "134.0.1.0"),
		Summary:     "Desktop cloud sync",
		Notes:       "Keep custom notes",
		InstalledAt: "2026-01-01T00:00:00Z",
		Enabled:     true,
	}
	if err := st.UpsertManual(asset); err != nil {
		t.Fatal(err)
	}

	noHost := false
	cands := FindCandidates(context.Background(), []model.Asset{asset}, Options{
		HomeDir:            tmp,
		GOOS:               "windows",
		AllowHostSystemApp: &noHost,
	})
	if len(cands) != 1 {
		t.Fatalf("expected 1 sibling version candidate, got %+v", cands)
	}
	if cands[0].NewPath != newExe || cands[0].Strategy != "sibling_version" || cands[0].Confidence != "high" {
		t.Fatalf("expected highest version %s, got %+v", newExe, cands[0])
	}
	if cands[0].NewInstallRoot != filepath.Join(baseDir, "135.0.1.0") {
		t.Fatalf("expected updated InstallRoot, got %q", cands[0].NewInstallRoot)
	}

	updated, err := Apply(st, asset.ID, cands[0])
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if updated.Path != newExe || updated.Notes != "Keep custom notes" || updated.InstalledAt != "2026-01-01T00:00:00Z" {
		t.Fatalf("Apply did not preserve metadata or update path: %+v", updated)
	}
}

func TestFindCandidatesWinRegMacOSAppAndHealthyFastPath(t *testing.T) {
	tmp := t.TempDir()
	noHost := false

	// 1. Healthy fast path: zero registry calls when all manual assets exist.
	liveFile := filepath.Join(tmp, "ok.exe")
	_ = os.WriteFile(liveFile, []byte("ok"), 0o644)
	winCalled := false
	healthyCands := FindCandidates(context.Background(), []model.Asset{
		{ID: "local:app:ok", Name: "OK", Kind: model.KindApp, Source: "manual", Path: liveFile},
	}, Options{
		HomeDir:            tmp,
		GOOS:               "windows",
		AllowHostSystemApp: &noHost,
		QueryWinAppsFn: func(context.Context) []sysprobe.InstalledAppEntry {
			winCalled = true
			return nil
		},
	})
	if len(healthyCands) != 0 || winCalled {
		t.Fatalf("healthy fast path must skip OS probes: cands=%+v winCalled=%v", healthyCands, winCalled)
	}

	// 2. Windows registry fallback
	newDir := filepath.Join(tmp, "NewAppV2")
	_ = os.MkdirAll(newDir, 0o755)
	newBin := filepath.Join(newDir, "demo.exe")
	_ = os.WriteFile(newBin, []byte("bin"), 0o644)
	winCands := FindCandidates(context.Background(), []model.Asset{
		{ID: "local:app:demo", Name: "Demo Studio", Kind: model.KindApp, Source: "manual", Path: filepath.Join(tmp, "OldAppV1", "demo.exe")},
	}, Options{
		HomeDir:            tmp,
		GOOS:               "windows",
		AllowHostSystemApp: &noHost,
		QueryWinAppsFn: func(context.Context) []sysprobe.InstalledAppEntry {
			return []sysprobe.InstalledAppEntry{
				{DisplayName: "Demo Studio", InstallLocation: newDir, UninstallString: `"` + filepath.Join(newDir, "unins000.exe") + `"`},
			}
		},
	})
	if len(winCands) != 1 || winCands[0].NewPath != newBin || winCands[0].Strategy != "win_registry" {
		t.Fatalf("expected win_registry candidate %s, got %+v", newBin, winCands)
	}

	// 3. macOS ~/Applications/*.app fallback
	macApp := filepath.Join(tmp, "Applications", "Cursor.app")
	_ = os.MkdirAll(macApp, 0o755)
	macCands := FindCandidates(context.Background(), []model.Asset{
		{ID: "local:app:cursor", Name: "Cursor", Kind: model.KindApp, Source: "manual", Path: filepath.Join(tmp, "Old", "Cursor.app")},
	}, Options{
		HomeDir:            tmp,
		GOOS:               "darwin",
		AllowHostSystemApp: &noHost,
	})
	if len(macCands) != 1 || macCands[0].NewPath != macApp || macCands[0].Strategy != "macos_app" {
		t.Fatalf("expected macos_app candidate %s, got %+v", macApp, macCands)
	}

	// 4. PATH lookup fallback
	pathBin := filepath.Join(tmp, "bin", "gh.exe")
	_ = os.MkdirAll(filepath.Dir(pathBin), 0o755)
	_ = os.WriteFile(pathBin, []byte("gh"), 0o644)
	pathCands := FindCandidates(context.Background(), []model.Asset{
		{ID: "local:app:gh", Name: "gh", Kind: model.KindApp, Source: "manual", Path: filepath.Join(tmp, "gone", "gh.exe")},
	}, Options{
		HomeDir:            tmp,
		GOOS:               "windows",
		AllowHostSystemApp: &noHost,
		LookPathFn: func(name string) (string, error) {
			if strings.HasPrefix(strings.ToLower(name), "gh") {
				return pathBin, nil
			}
			return "", os.ErrNotExist
		},
	})
	if len(pathCands) != 1 || pathCands[0].NewPath != pathBin || pathCands[0].Strategy != "path_lookup" {
		t.Fatalf("expected path_lookup candidate %s, got %+v", pathBin, pathCands)
	}
}
