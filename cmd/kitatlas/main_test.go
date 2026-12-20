package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/adapter"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/store"
)

func captureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return code, buf.String()
}

func TestExtractGlobalHomeAndReorderFlags(t *testing.T) {
	home, rest, err := extractGlobalHome([]string{"find", "jdk", "--home", `D:\DevHub\kitatlas`, "--ai"})
	if err != nil || home != `D:\DevHub\kitatlas` || !reflect.DeepEqual(rest, []string{"find", "jdk", "--ai"}) {
		t.Fatalf("extractGlobalHome failed: home=%q rest=%v err=%v", home, rest, err)
	}
	home2, rest2, err := extractGlobalHome([]string{`--home=D:\Custom`, "scan"})
	if err != nil || home2 != `D:\Custom` || !reflect.DeepEqual(rest2, []string{"scan"}) {
		t.Fatalf("extractGlobalHome(=) failed: home=%q rest=%v err=%v", home2, rest2, err)
	}
	if _, _, err := extractGlobalHome([]string{"scan", "--home"}); err == nil {
		t.Fatal("expected error for dangling --home flag")
	}

	reordered := reorderFlags([]string{"jdk", "--ai", "--limit", "3", "-h"}, map[string]bool{"ai": true})
	want := []string{"--ai", "--limit", "3", "-h", "jdk"}
	if !reflect.DeepEqual(reordered, want) {
		t.Fatalf("reorderFlags got %v, want %v", reordered, want)
	}
}

func TestCLIEndToEndLifecycle(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	storeHome := t.TempDir()
	toolDir := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.MkdirAll(toolDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Version & Help
	if code, out := captureStdout(t, func() int { return run([]string{"version"}) }); code != 0 || !strings.Contains(out, "kitatlas ") {
		t.Fatalf("version failed: code=%d out=%q", code, out)
	}
	if code, out := captureStdout(t, func() int { return run([]string{"help"}) }); code != 0 || !strings.Contains(out, "--fresh") {
		t.Fatalf("help failed: code=%d out=%q", code, out)
	}

	// 2. Add asset with uninstall & secret scrubbing
	code, out := captureStdout(t, func() int {
		return run([]string{
			"add", "--home", storeHome,
			"--name", "FFmpeg CLI",
			"--kind", "app",
			"--path", toolDir,
			"--summary", "视频转码工具，支持压制。",
			"--usage", "ffmpeg -i in.mp4 --token=sk-proj-secret1234567890 out.mp4",
			"--uninstall", "Delete " + toolDir,
			"--method", "zip-extract",
			"--installed-by", "antigravity",
			"--tags", "video,ffmpeg",
			"--env", "PATH",
		})
	})
	if code != 0 || !strings.Contains(out, "Registered") {
		t.Fatalf("add failed: code=%d out=%q", code, out)
	}

	// 3. Find --ai (default lean omits uninstall; --full includes it)
	code, out = captureStdout(t, func() int { return run([]string{"find", "转码", "--ai", "--home", storeHome}) })
	if code != 0 || strings.Contains(out, "Delete ") || strings.Contains(out, "sk-proj-secret") {
		t.Fatalf("find --ai failed or leaked: code=%d out=%q", code, out)
	}
	code, out = captureStdout(t, func() int { return run([]string{"find", "ffmpeg", "--ai", "--full", "--home", storeHome}) })
	if code != 0 || !strings.Contains(out, "Delete ") || !strings.Contains(out, "zip-extract") {
		t.Fatalf("find --ai --full failed: code=%d out=%q", code, out)
	}

	// 4. Show --ai
	code, out = captureStdout(t, func() int { return run([]string{"show", "FFmpeg CLI", "--ai", "--home", storeHome}) })
	if code != 0 || !strings.Contains(out, "antigravity") {
		t.Fatalf("show --ai failed: code=%d out=%q", code, out)
	}

	// 5. Audit & Doctor JSON
	code, out = captureStdout(t, func() int { return run([]string{"audit", "--json", "--home", storeHome}) })
	if code != 0 || !strings.Contains(out, `"total_assets"`) {
		t.Fatalf("audit --json failed: code=%d out=%q", code, out)
	}
	code, out = captureStdout(t, func() int { return run([]string{"doctor", "--json", "--home", storeHome}) })
	if code != 0 || !strings.Contains(out, `"healthy": 1`) {
		t.Fatalf("doctor --json failed: code=%d out=%q", code, out)
	}

	// 6. Uninstall --json --clean-record MUST produce ONE single valid JSON document (P1-6 regression).
	code, out = captureStdout(t, func() int {
		return run([]string{"uninstall", "FFmpeg CLI", "--json", "--clean-record", "--home", storeHome})
	})
	if code != 0 {
		t.Fatalf("uninstall failed: code=%d out=%q", code, out)
	}
	var uResp map[string]any
	if err := json.Unmarshal([]byte(out), &uResp); err != nil {
		t.Fatalf("uninstall --json --clean-record produced invalid JSON: %v\n%s", err, out)
	}
	if uResp["cleaned_record"] != true {
		t.Fatalf("expected cleaned_record=true, got %+v", uResp)
	}

	// 7. Plug --dry-run and human views (find, show, audit, doctor, scan, rm, hook)
	code, out = captureStdout(t, func() int {
		return run([]string{"plug", "antigravity", "--dry-run", "--home", storeHome})
	})
	if code != 0 || !strings.Contains(out, "[DRY-RUN]") {
		t.Fatalf("plug --dry-run failed: code=%d out=%q", code, out)
	}
	code, out = captureStdout(t, func() int {
		return run([]string{"unplug", "antigravity", "--dry-run", "--home", storeHome})
	})
	if code != 0 {
		t.Fatalf("unplug --dry-run failed: code=%d out=%q", code, out)
	}

	// Re-add one item and exercise human-formatted find, show, uninstall, audit, doctor, and rm.
	_, _ = captureStdout(t, func() int {
		return run([]string{"add", "--home", storeHome, "--name", "DemoTool", "--kind", "script", "--path", toolDir, "--usage", "demo --run", "--uninstall", "rm demo"})
	})
	if code, out := captureStdout(t, func() int { return run([]string{"find", "DemoTool", "--home", storeHome}) }); code != 0 || !strings.Contains(out, "DemoTool") {
		t.Fatalf("human find failed: code=%d out=%q", code, out)
	}
	if code, out := captureStdout(t, func() int { return run([]string{"show", "DemoTool", "--home", storeHome}) }); code != 0 || !strings.Contains(out, "Uninstall:") {
		t.Fatalf("human show failed: code=%d out=%q", code, out)
	}
	if code, out := captureStdout(t, func() int { return run([]string{"uninstall", "DemoTool", "--home", storeHome}) }); code != 0 || !strings.Contains(out, "Safe Uninstall Guide") {
		t.Fatalf("human uninstall failed: code=%d out=%q", code, out)
	}
	if code, out := captureStdout(t, func() int { return run([]string{"audit", "--home", storeHome}) }); code != 0 || !strings.Contains(out, "KitAtlas Token & Bloat Audit") {
		t.Fatalf("human audit failed: code=%d out=%q", code, out)
	}
	if code, out := captureStdout(t, func() int { return run([]string{"doctor", "--home", storeHome}) }); code != 0 || !strings.Contains(out, "KitAtlas Doctor") {
		t.Fatalf("human doctor failed: code=%d out=%q", code, out)
	}
	if code, out := captureStdout(t, func() int { return run([]string{"rm", "DemoTool", "--home", storeHome}) }); code != 0 || !strings.Contains(out, "Removed") {
		t.Fatalf("rm failed: code=%d out=%q", code, out)
	}
	// Error handling branches
	if code, _ := captureStdout(t, func() int { return run([]string{"unknown-cmd"}) }); code != 2 {
		t.Fatalf("expected exit code 2 for unknown command, got %d", code)
	}
	if code, _ := captureStdout(t, func() int { return run([]string{"scan", "--home"}) }); code != 2 {
		t.Fatalf("expected exit code 2 for dangling --home, got %d", code)
	}
	// Sidecar UI fails closed when required env vars are absent.
	t.Setenv("ANTIGRAVITY_SIDECAR_WEB_PORT", "")
	t.Setenv("ANTIGRAVITY_SIDECAR_UI_TOKEN", "")
	if code, _ := captureStdout(t, func() int { return run([]string{"ui", "--sidecar", "--home", storeHome}) }); code != 1 {
		t.Fatalf("expected exit code 1 when sidecar env vars missing, got %d", code)
	}
	// Unquoted space-split path fragments must fail fast (exit 2) instead of storing truncated paths like "C:\Program".
	if code, _ := captureStdout(t, func() int {
		return run([]string{"add", "--home", storeHome, "--name", "BrokenApp", "--path", toolDir, "--uninstall", `C:\Program`, `Files\Google\uninstall.exe`})
	}); code != 2 {
		t.Fatalf("expected exit code 2 for stray unquoted path fragments, got %d", code)
	}
	// Plug --no-sidecar --dry-run succeeds without planning sidecar.json.
	if code, out := captureStdout(t, func() int {
		return run([]string{"plug", "antigravity", "--no-sidecar", "--dry-run", "--home", storeHome})
	}); code != 0 || strings.Contains(out, "sidecar.json") {
		t.Fatalf("plug --no-sidecar --dry-run unexpected output: code=%d out=%q", code, out)
	}
	// Usage --json executes cleanly and outputs structured activity summary.
	if code, out := captureStdout(t, func() int {
		return run([]string{"usage", "--json", "--home", storeHome})
	}); code != 0 || !strings.Contains(out, `"summary"`) {
		t.Fatalf("usage --json failed: code=%d out=%q", code, out)
	}
}

func TestResolveBuildVersion(t *testing.T) {
	cases := []struct {
		name     string
		injected string
		modVer   string
		want     string
	}{
		{name: "ldflags release wins", injected: "0.5.4", modVer: "(devel)", want: "0.5.4"},
		{name: "ldflags release beats modVer", injected: "0.5.5", modVer: "v0.5.4", want: "0.5.5"},
		{name: "go install release tag", injected: "0.5.4-dev", modVer: "v0.5.4", want: "0.5.4"},
		{name: "local dev build", injected: "0.5.4-dev", modVer: "(devel)", want: "0.5.4-dev"},
		{name: "empty modVer", injected: "0.5.4-dev", modVer: "", want: "0.5.4-dev"},
		{name: "pseudo version after tag", injected: "0.5.4-dev", modVer: "v0.5.5-0.20261213080000-abcdef123456", want: "0.5.4-dev"},
		{name: "pseudo version 0.0.0", injected: "0.5.4-dev", modVer: "v0.0.0-20261213080000-abcdef123456", want: "0.5.4-dev"},
		{name: "dirty build ignored", injected: "0.5.4-dev", modVer: "v0.5.4+dirty", want: "0.5.4-dev"},
	}
	for _, tc := range cases {
		if got := resolveBuildVersion(tc.injected, tc.modVer); got != tc.want {
			t.Errorf("%s: resolveBuildVersion(%q, %q) = %q, want %q", tc.name, tc.injected, tc.modVer, got, tc.want)
		}
	}
}

func TestCmdRemovePrunesStaleAutoSnapshotAndProtectsLiveAuto(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	storeHome := t.TempDir()
	st, err := store.Open(storeHome)
	if err != nil {
		t.Fatal(err)
	}
	liveFile := filepath.Join(t.TempDir(), "go.exe")
	if err := os.WriteFile(liveFile, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSnapshot([]model.Asset{
		{ID: "local:runtime:python", Name: "Python", Kind: model.KindRuntime, Source: "auto", Path: filepath.Join(t.TempDir(), "missing", "python.exe"), Enabled: true},
		{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Source: "auto", Path: liveFile, Enabled: true},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Stale auto snapshot entry can be pruned cleanly via `kitatlas rm`.
	if code, out := captureStdout(t, func() int { return run([]string{"rm", "local:runtime:python", "--home", storeHome}) }); code != 0 || !strings.Contains(out, "Removed stale snapshot entry") {
		t.Fatalf("expected rm to prune stale snapshot entry, got code=%d out=%q", code, out)
	}
	snap, err := st.LoadSnapshot()
	if err != nil || len(snap) != 1 || snap[0].ID != "local:runtime:go" {
		t.Fatalf("unexpected snapshot after pruning stale python: %+v err=%v", snap, err)
	}

	// 2. Live auto snapshot entry whose file still exists must NOT be deleted by `kitatlas rm`.
	if code, _ := captureStdout(t, func() int { return run([]string{"rm", "local:runtime:go", "--home", storeHome}) }); code != 1 {
		t.Fatalf("expected exit 1 protecting live auto snapshot entry, got %d", code)
	}
	snap, err = st.LoadSnapshot()
	if err != nil || len(snap) != 1 {
		t.Fatalf("live auto snapshot entry should remain intact, got %+v err=%v", snap, err)
	}
}

func TestCmdPlugAllSkipsUndetectedUnlessForced(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	storeHome := t.TempDir()
	origInspect := inspectPlugStatus
	t.Cleanup(func() { inspectPlugStatus = origInspect })

	inspectPlugStatus = func(string) []adapter.HarnessPlugStatus {
		return []adapter.HarnessPlugStatus{
			{Harness: "antigravity", Label: "Antigravity", Detected: true, DetectedBy: "/fake/agy"},
			{Harness: "codex", Label: "Codex CLI", Detected: false},
			{Harness: "claude", Label: "Claude Code", Detected: false},
			{Harness: "cursor", Label: "Cursor", Detected: false},
		}
	}

	code, out := captureStdout(t, func() int {
		return run([]string{"plug", "all", "--dry-run", "--home", storeHome})
	})
	if code != 0 {
		t.Fatalf("plug all --dry-run failed: code=%d out=%q", code, out)
	}
	if !strings.Contains(out, "Skipped 3 harness(es)") || !strings.Contains(out, "Plan for antigravity") {
		t.Fatalf("expected only antigravity to be planned and 3 skipped, got:\n%s", out)
	}
	if strings.Contains(out, "Plan for codex") || strings.Contains(out, "Plan for claude-code") || strings.Contains(out, "Plan for cursor") {
		t.Fatalf("undetected harnesses must not be plugged without --force, got:\n%s", out)
	}

	// With --force, all 4 harnesses are planned.
	code, out = captureStdout(t, func() int {
		return run([]string{"plug", "all", "--force", "--dry-run", "--home", storeHome})
	})
	if code != 0 {
		t.Fatalf("plug all --force --dry-run failed: code=%d out=%q", code, out)
	}
	for _, want := range []string{"Plan for antigravity", "Plan for codex", "Plan for claude-code", "Plan for cursor"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %s with --force, got:\n%s", want, out)
		}
	}
}

func TestV070CLISubcommandsExportDiffHeal(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	storeHome := t.TempDir()
	tmp := t.TempDir()

	// Seed one live tool and one version-drifted tool
	liveTool := filepath.Join(tmp, "gh.exe")
	_ = os.WriteFile(liveTool, []byte("gh"), 0o644)
	driftBase := filepath.Join(tmp, "Drive")
	oldExe := filepath.Join(driftBase, "134.0.1.0", "app.exe")
	newExe := filepath.Join(driftBase, "135.0.1.0", "app.exe")
	_ = os.MkdirAll(filepath.Dir(newExe), 0o755)
	_ = os.WriteFile(newExe, []byte("exe"), 0o644)

	st, err := store.Open(storeHome)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.UpsertManual(model.Asset{
		ID: "local:app:gh", Name: "GitHub CLI", Kind: model.KindApp, Source: "manual",
		Harness: "local", Path: liveTool, InstallMethod: "winget", InstallCmd: "winget install --id GitHub.cli", Enabled: true,
	})
	_ = st.UpsertManual(model.Asset{
		ID: "local:app:drive", Name: "Drive", Kind: model.KindApp, Source: "manual",
		Harness: "local", Path: oldExe, Enabled: true,
	})

	// 1. Export to file
	bundlePath := filepath.Join(tmp, "kitatlas.bundle.yaml")
	if code, out := captureStdout(t, func() int {
		return run([]string{"export", "-o", bundlePath, "--home", storeHome})
	}); code != 0 || !strings.Contains(out, "Exported zero-secret bundle") {
		t.Fatalf("export failed: code=%d out=%q", code, out)
	}

	// 2. Diff targeting darwin --prompt
	if code, out := captureStdout(t, func() int {
		return run([]string{"diff", bundlePath, "--target-os", "darwin", "--prompt", "--home", storeHome})
	}); code != 0 || !strings.Contains(out, "KitAtlas Bundle") {
		t.Fatalf("diff --prompt failed: code=%d out=%q", code, out)
	}

	// 3. Heal preview then --yes
	if code, out := captureStdout(t, func() int {
		return run([]string{"heal", "--json", "--home", storeHome})
	}); code != 0 || !strings.Contains(out, "135.0.1.0") {
		t.Fatalf("heal preview failed: code=%d out=%q", code, out)
	}
	if code, out := captureStdout(t, func() int {
		return run([]string{"heal", "--yes", "--json", "--home", storeHome})
	}); code != 0 || !strings.Contains(out, `"applied": 1`) {
		t.Fatalf("heal --yes failed: code=%d out=%q", code, out)
	}
}
