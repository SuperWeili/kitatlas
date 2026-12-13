package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func TestSkillLockRepoDedupETagAndRollback(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()

	// Create 2 skills from the SAME GitHub repo in .skill-lock.json to verify repo-level dedup.
	skillADir := filepath.Join(userHome, ".agents", "skills", "pdf")
	skillBDir := filepath.Join(userHome, ".agents", "skills", "docx")
	_ = os.MkdirAll(skillADir, 0o755)
	_ = os.MkdirAll(skillBDir, 0o755)
	_ = os.WriteFile(filepath.Join(skillADir, "SKILL.md"), []byte("# PDF v1\nOld content\n"), 0o644)
	_ = os.WriteFile(filepath.Join(skillBDir, "SKILL.md"), []byte("# DOCX v1\nOld content\n"), 0o644)

	lockJSON := `{
		"version": 3,
		"skills": {
			"pdf": {
				"source": "anthropics/skills",
				"sourceType": "github",
				"skillPath": "skills/pdf/SKILL.md",
				"skillFolderHash": "111111111111",
				"updatedAt": "2026-08-01T00:00:00Z"
			},
			"docx": {
				"source": "anthropics/skills",
				"sourceType": "github",
				"skillPath": "skills/docx/SKILL.md",
				"skillFolderHash": "222222222222",
				"updatedAt": "2026-08-01T00:00:00Z"
			}
		}
	}`
	_ = os.WriteFile(filepath.Join(userHome, ".agents", ".skill-lock.json"), []byte(lockJSON), 0o644)

	var repoHeadCalls atomic.Int32
	var etag304Hits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/anthropics/skills/commits" && r.URL.Query().Get("path") == "":
			repoHeadCalls.Add(1)
			if r.Header.Get("If-None-Match") == `"etag-repo-1"` {
				etag304Hits.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"etag-repo-1"`)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"sha": "abcdef1234567890", "commit": map[string]any{"message": "feat(pdf): add table extraction", "committer": map[string]any{"date": "2026-12-10T10:00:00Z"}}},
			})
		case r.URL.Path == "/repos/anthropics/skills/commits" && r.URL.Query().Get("path") == "skills/pdf":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"sha": "abcdef1234567890", "commit": map[string]any{"message": "feat(pdf): support scanned table OCR (#42)", "committer": map[string]any{"date": "2026-12-10T10:00:00Z"}}},
				{"sha": "9988776655443322", "commit": map[string]any{"message": "fix(pdf): handle CJK fonts cleanly", "committer": map[string]any{"date": "2026-11-20T10:00:00Z"}}},
			})
		case r.URL.Path == "/repos/anthropics/skills/commits" && r.URL.Query().Get("path") == "skills/docx":
			// No newer commits for docx!
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"sha": "2222222222222222", "commit": map[string]any{"message": "initial docx", "committer": map[string]any{"date": "2026-07-15T10:00:00Z"}}},
			})
		case r.URL.Path == "/repos/anthropics/skills/contents/skills/pdf":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"type": "file", "name": "SKILL.md", "path": "skills/pdf/SKILL.md", "download_url": srv.URL + "/raw/pdf/SKILL.md"},
			})
		case r.URL.Path == "/raw/pdf/SKILL.md":
			_, _ = w.Write([]byte("# PDF v2\nUpdated with OCR tables\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	assets := []model.Asset{
		{ID: "antigravity:skill:pdf", Name: "pdf", Kind: model.KindSkill, Path: filepath.Join(skillADir, "SKILL.md")},
		{ID: "antigravity:skill:docx", Name: "docx", Kind: model.KindSkill, Path: filepath.Join(skillBDir, "SKILL.md")},
	}

	opts := CheckOptions{
		HomeDir:       storeHome,
		UserHomeDir:   userHome,
		Force:         true,
		GitHubAPIBase: srv.URL,
		HTTPClient:    srv.Client(),
	}

	// 1. First check: repo HEAD endpoint must be deduplicated across the 2 skills.
	cache, err := CheckAll(context.Background(), opts, assets)
	if err != nil {
		t.Fatalf("CheckAll failed: %v", err)
	}
	pdfInfo := cache.Items["antigravity:skill:pdf"]
	docxInfo := cache.Items["antigravity:skill:docx"]
	if !pdfInfo.HasUpdate || !pdfInfo.CanAutoApply {
		t.Fatalf("expected pdf to have auto-applicable update, got %+v", pdfInfo)
	}
	if len(pdfInfo.Highlights) != 2 || !strings.Contains(pdfInfo.Highlights[0], "scanned table OCR") {
		t.Fatalf("unexpected What's New highlights: %+v", pdfInfo.Highlights)
	}
	if docxInfo.HasUpdate {
		t.Fatalf("docx has no newer commits, should not report update: %+v", docxInfo)
	}

	// 2. Second forced check must send If-None-Match and hit 304.
	_, err = CheckAll(context.Background(), opts, assets)
	if err != nil {
		t.Fatalf("second CheckAll failed: %v", err)
	}
	if etag304Hits.Load() < 1 {
		t.Fatalf("expected ETag 304 cache hit on second check, got %d (repoHeadCalls=%d)", etag304Hits.Load(), repoHeadCalls.Load())
	}

	// 3. Apply update with pre-backup, verify new content, then rollback to v1!
	applyRes, err := ApplyUpdate(context.Background(), opts, assets[0], pdfInfo)
	if err != nil || !applyRes.Updated || applyRes.BackupID == "" {
		t.Fatalf("ApplyUpdate failed: res=%+v err=%v", applyRes, err)
	}
	afterUpdate, _ := os.ReadFile(filepath.Join(skillADir, "SKILL.md"))
	if !strings.Contains(string(afterUpdate), "PDF v2") {
		t.Fatalf("expected updated SKILL.md to contain PDF v2, got %q", string(afterUpdate))
	}

	if _, err := RollbackUpdate(storeHome, applyRes.BackupID); err != nil {
		t.Fatalf("RollbackUpdate failed: %v", err)
	}
	afterRollback, _ := os.ReadFile(filepath.Join(skillADir, "SKILL.md"))
	if !strings.Contains(string(afterRollback), "PDF v1") {
		t.Fatalf("expected rolled-back SKILL.md to contain PDF v1, got %q", string(afterRollback))
	}
	if restoredAt := readSkillLockUpdatedAt(userHome, "pdf"); restoredAt != "2026-08-01T00:00:00Z" {
		t.Fatalf("expected .skill-lock.json updatedAt restored to 2026-08-01T00:00:00Z, got %q", restoredAt)
	}

	// 4. Ignore version suppresses HasUpdate.
	cIgn, err := SetIgnored(storeHome, "antigravity:skill:pdf", true)
	if err != nil {
		t.Fatalf("SetIgnored failed: %v", err)
	}
	if cIgn.Items["antigravity:skill:pdf"].HasUpdate || !cIgn.Items["antigravity:skill:pdf"].Ignored {
		t.Fatalf("expected ignored update to clear HasUpdate, got %+v", cIgn.Items["antigravity:skill:pdf"])
	}
}

func TestExtractReleaseHighlightsCleansNoise(t *testing.T) {
	body := `
## What's Changed
![badge](https://img.shields.io/badge/x-y)
- **Fast Startup**: Reduced cold launch time to 19ms ([PR #12](https://github.com/a/b/pull/12))
- Fixed ` + "`Windows`" + ` proxy tunnel handling
` + "```go\nfmt.Println(\"skip code block\")\n```" + `
**Full Changelog**: https://github.com/a/b/compare/v1...v2
`
	got := extractReleaseHighlights(body, 6)
	if len(got) != 2 {
		t.Fatalf("expected 2 clean highlights, got %d: %+v", len(got), got)
	}
	if strings.Contains(got[0], "https://") || strings.Contains(got[0], "**") {
		t.Fatalf("markdown noise not cleaned: %q", got[0])
	}
}

func TestGitTreesSingleCallSkipsUnchangedSkillsInSameRepo(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()

	// 3 skills in the same repo; 2 already match the remote 40-char Git tree SHA, only 1 changed!
	const shaUnchanged1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const shaUnchanged2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const shaOld3 = "cccccccccccccccccccccccccccccccccccccccc"
	const shaNew3 = "dddddddddddddddddddddddddddddddddddddddd"

	_ = os.MkdirAll(filepath.Join(userHome, ".agents"), 0o755)
	lockJSON := `{
		"version": 3,
		"skills": {
			"s1": {"source": "org/skills", "skillPath": "skills/s1/SKILL.md", "skillFolderHash": "` + shaUnchanged1 + `", "updatedAt": "2026-08-01T00:00:00Z"},
			"s2": {"source": "org/skills", "skillPath": "skills/s2/SKILL.md", "skillFolderHash": "` + shaUnchanged2 + `", "updatedAt": "2026-08-01T00:00:00Z"},
			"s3": {"source": "org/skills", "skillPath": "skills/s3/SKILL.md", "skillFolderHash": "` + shaOld3 + `", "updatedAt": "2026-08-01T00:00:00Z"}
		}
	}`
	_ = os.WriteFile(filepath.Join(userHome, ".agents", ".skill-lock.json"), []byte(lockJSON), 0o644)

	var treeCalls atomic.Int32
	var s1CommitCalls atomic.Int32
	var s2CommitCalls atomic.Int32
	var s3CommitCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/org/skills/commits" && r.URL.Query().Get("path") == "":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"sha": "ffffffffffffffffffffffffffffffffffffffff", "commit": map[string]any{"message": "update s3", "committer": map[string]any{"date": "2026-12-12T00:00:00Z"}}},
			})
		case r.URL.Path == "/repos/org/skills/git/trees/HEAD":
			treeCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tree": []map[string]any{
					{"path": "skills/s1", "type": "tree", "sha": shaUnchanged1},
					{"path": "skills/s2", "type": "tree", "sha": shaUnchanged2},
					{"path": "skills/s3", "type": "tree", "sha": shaNew3},
				},
			})
		case r.URL.Path == "/repos/org/skills/commits" && r.URL.Query().Get("path") == "skills/s1":
			s1CommitCalls.Add(1)
		case r.URL.Path == "/repos/org/skills/commits" && r.URL.Query().Get("path") == "skills/s2":
			s2CommitCalls.Add(1)
		case r.URL.Path == "/repos/org/skills/commits" && r.URL.Query().Get("path") == "skills/s3":
			s3CommitCalls.Add(1)
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"sha": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", "commit": map[string]any{"message": "feat(s3): new capability", "committer": map[string]any{"date": "2026-12-12T00:00:00Z"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	assets := []model.Asset{
		{ID: "agy:skill:s1", Name: "s1", Kind: model.KindSkill},
		{ID: "agy:skill:s2", Name: "s2", Kind: model.KindSkill},
		{ID: "agy:skill:s3", Name: "s3", Kind: model.KindSkill},
	}
	cache, err := CheckAll(context.Background(), CheckOptions{
		HomeDir:        storeHome,
		UserHomeDir:    userHome,
		Force:          true,
		GitHubAPIBase:  srv.URL,
		HTTPClient:     srv.Client(),
		MaxConcurrency: 3,
	}, assets)
	if err != nil {
		t.Fatalf("CheckAll failed: %v", err)
	}
	if treeCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 Git Trees API call for the repo, got %d", treeCalls.Load())
	}
	if s1CommitCalls.Load() != 0 || s2CommitCalls.Load() != 0 {
		t.Fatalf("unchanged skills s1/s2 must make 0 per-skill commit calls, got s1=%d s2=%d", s1CommitCalls.Load(), s2CommitCalls.Load())
	}
	if s3CommitCalls.Load() != 1 || !cache.Items["agy:skill:s3"].HasUpdate {
		t.Fatalf("changed skill s3 must query commits once and report update: calls=%d item=%+v", s3CommitCalls.Load(), cache.Items["agy:skill:s3"])
	}
	if isTrustedDownloadURL("https://evil.example.com/SKILL.md", "https://api.github.com") {
		t.Fatal("untrusted download host must be rejected")
	}
	if !isTrustedDownloadURL("https://raw.githubusercontent.com/org/skills/main/SKILL.md", "https://api.github.com") {
		t.Fatal("raw.githubusercontent.com must be trusted")
	}
}

func TestDeepSkillGitTreesConcurrentDownloadAndBackupPrune(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()

	// Use .claude/.skill-lock.json to also verify dual lock-file support!
	skillDir := filepath.Join(userHome, ".claude", "skills", "pptx")
	_ = os.MkdirAll(skillDir, 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# PPTX v1\n"), 0o644)
	lockJSON := `{"version":3,"skills":{"pptx":{"source":"anthropics/skills","skillPath":"skills/pptx/SKILL.md","updatedAt":"2026-08-01T00:00:00Z"}}}`
	_ = os.WriteFile(filepath.Join(userHome, ".claude", ".skill-lock.json"), []byte(lockJSON), 0o644)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/anthropics/skills/git/trees/HEAD":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"truncated": false,
				"tree": []map[string]any{
					{"path": "skills/pptx/SKILL.md", "type": "blob"},
					// 6-level nested path (previously failed on depth > 4!)
					{"path": "skills/pptx/a/b/c/d/e/f/schema.xsd", "type": "blob"},
				},
			})
		case "/anthropics/skills/HEAD/skills/pptx/SKILL.md":
			_, _ = w.Write([]byte("# PPTX v2\nDeep nesting supported\n"))
		case "/anthropics/skills/HEAD/skills/pptx/a/b/c/d/e/f/schema.xsd":
			_, _ = w.Write([]byte("<schema/>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	asset := model.Asset{
		ID:   "claude:skill:pptx",
		Name: "pptx",
		Kind: model.KindSkill,
		Path: filepath.Join(skillDir, "SKILL.md"),
	}
	info := UpdateInfo{
		AssetID:      asset.ID,
		AssetName:    asset.Name,
		Provider:     ProviderSkillLock,
		SourceRepo:   "anthropics/skills",
		SkillPath:    "skills/pptx/SKILL.md",
		CurrentRef:   "11111111",
		LatestRef:    "22222222",
		HasUpdate:    true,
		CanAutoApply: true,
	}

	// Create an orphaned backup folder to verify PruneUpdateBackups sweeps it automatically!
	orphanDir := filepath.Join(BackupsDir(storeHome), "orphan-failed-backup")
	_ = os.MkdirAll(orphanDir, 0o755)
	_ = os.WriteFile(filepath.Join(orphanDir, "junk.txt"), []byte("x"), 0o644)

	opts := CheckOptions{
		HomeDir:       storeHome,
		UserHomeDir:   userHome,
		GitHubAPIBase: srv.URL,
		GitHubRawBase: srv.URL,
		HTTPClient:    srv.Client(),
	}

	res, err := ApplyUpdate(context.Background(), opts, asset, info)
	if err != nil || !res.Updated {
		t.Fatalf("deep skill ApplyUpdate failed: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(skillDir, "a", "b", "c", "d", "e", "f", "schema.xsd")); err != nil {
		t.Fatalf("expected 6-level nested file to be downloaded: %v", err)
	}
	if prog, ok := GetApplyProgress(asset.ID); !ok || prog.Percent != 100 || prog.Total != 2 {
		t.Fatalf("unexpected final apply progress: ok=%v prog=%+v", ok, prog)
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Fatalf("expected orphaned backup dir to be pruned automatically")
	}
	if readSkillLockUpdatedAt(userHome, "pptx") == "2026-08-01T00:00:00Z" {
		t.Fatalf("expected .claude/.skill-lock.json updatedAt to be bumped")
	}

	// Applying a second update to the same asset must replace the old backup (max 1 per asset).
	res2, err := ApplyUpdate(context.Background(), opts, asset, info)
	if err != nil || !res2.Updated {
		t.Fatalf("second ApplyUpdate failed: %v", err)
	}
	entries, _ := os.ReadDir(BackupsDir(storeHome))
	if len(entries) != 1 {
		t.Fatalf("expected at most 1 active backup dir for same asset, got %d", len(entries))
	}

	// Failed download must NOT touch original SKILL.md and must NOT create any orphan backup!
	badInfo := info
	badInfo.SkillPath = "skills/nonexistent/SKILL.md"
	if _, err := ApplyUpdate(context.Background(), opts, asset, badInfo); err == nil {
		t.Fatal("expected missing skill download to fail")
	}
	entriesAfterFail, _ := os.ReadDir(BackupsDir(storeHome))
	if len(entriesAfterFail) != 1 {
		t.Fatalf("failed download must not create orphaned backup dirs, got %d", len(entriesAfterFail))
	}

	// ClearAllUpdateBackups removes everything cleanly.
	if removed, err := ClearAllUpdateBackups(storeHome); err != nil || removed != 1 {
		t.Fatalf("ClearAllUpdateBackups: removed=%d err=%v", removed, err)
	}
	if _, err := PruneUpdateBackups(storeHome, 7*24*time.Hour, 10), error(nil); err != nil {
		t.Fatal(err)
	}
}

func TestStagingDirIsolatedFromUserSkillsAndInPlaceSyncPrunesStale(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()

	skillsParent := filepath.Join(userHome, ".agents", "skills")
	skillDir := filepath.Join(skillsParent, "docx")
	_ = os.MkdirAll(filepath.Join(skillDir, "obsolete-dir"), 0o755)
	_ = os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# DOCX v1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(skillDir, "obsolete-dir", "old.txt"), []byte("old"), 0o644)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/anthropics/skills/git/trees/HEAD":
			// During download, verify ZERO temp directories exist inside user's skills/ folder!
			entries, _ := os.ReadDir(skillsParent)
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".") || strings.Contains(e.Name(), "stage") {
					t.Errorf("staging directory polluted live user skills folder: %s", e.Name())
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"truncated": false,
				"tree": []map[string]any{
					{"path": "skills/docx/SKILL.md", "type": "blob"},
					{"path": "skills/docx/new-sub/fresh.txt", "type": "blob"},
				},
			})
		case "/anthropics/skills/HEAD/skills/docx/SKILL.md":
			// Double-check live skills folder stays spotless while downloading blobs!
			entries, _ := os.ReadDir(skillsParent)
			if len(entries) != 1 || entries[0].Name() != "docx" {
				t.Errorf("expected only 'docx' in live skills dir during download, got %d entries", len(entries))
			}
			_, _ = w.Write([]byte("# DOCX v2\n"))
		case "/anthropics/skills/HEAD/skills/docx/new-sub/fresh.txt":
			_, _ = w.Write([]byte("fresh"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	asset := model.Asset{ID: "antigravity:skill:docx", Name: "docx", Kind: model.KindSkill, Path: filepath.Join(skillDir, "SKILL.md")}
	info := UpdateInfo{
		AssetID:      asset.ID,
		AssetName:    asset.Name,
		Provider:     ProviderSkillLock,
		SourceRepo:   "anthropics/skills",
		SkillPath:    "skills/docx/SKILL.md",
		LatestRef:    "33333333",
		HasUpdate:    true,
		CanAutoApply: true,
	}
	res, err := ApplyUpdate(context.Background(), CheckOptions{
		HomeDir:       storeHome,
		UserHomeDir:   userHome,
		GitHubAPIBase: srv.URL,
		GitHubRawBase: srv.URL,
		HTTPClient:    srv.Client(),
	}, asset, info)
	if err != nil || !res.Updated || res.TargetPath != skillDir {
		t.Fatalf("ApplyUpdate failed: res=%+v err=%v", res, err)
	}
	// Verify in-place sync added new file and pruned obsolete directory.
	if _, err := os.Stat(filepath.Join(skillDir, "new-sub", "fresh.txt")); err != nil {
		t.Fatalf("expected new file to be synced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(skillDir, "obsolete-dir")); !os.IsNotExist(err) {
		t.Fatalf("expected obsolete-dir to be pruned after in-place sync")
	}
	// Verify stale staging dir cleanup sweeps old folders in $KITATLAS_HOME/tmp.
	stale := filepath.Join(StagingRootDir(storeHome), "skill-stage-crashed")
	_ = os.MkdirAll(stale, 0o755)
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(stale, oldTime, oldTime)
	if n := PruneStaleStagingDirs(storeHome, time.Hour); n != 1 {
		t.Fatalf("expected 1 stale staging dir pruned, got %d", n)
	}
}
