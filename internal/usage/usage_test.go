package usage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func TestConcurrentSubagentsUsageEvents(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	assets := []model.Asset{
		{
			ID:          "local:app:gh",
			Name:        "GitHub CLI",
			Kind:        model.KindApp,
			Path:        `D:\Tools\gh\bin\gh.exe`,
			Usage:       "gh pr status",
			InstalledAt: now.AddDate(0, 0, -45).Format(time.RFC3339),
			Enabled:     true,
		},
	}

	const subagents = 24
	const callsPerAgent = 5
	var wg sync.WaitGroup
	wg.Add(subagents)
	for i := 0; i < subagents; i++ {
		agentIdx := i
		go func() {
			defer wg.Done()
			convID := fmt.Sprintf("subagent-conv-%02d", agentIdx)
			for j := 0; j < callsPerAgent; j++ {
				if err := AppendHookCommand(storeHome, convID, "antigravity", `D:\Tools\gh\bin\gh.exe release list --token ghp_secret123456789`, now.Add(-time.Duration(j)*time.Minute)); err != nil {
					t.Errorf("AppendHookCommand failed: %v", err)
				}
			}
			// Interleave concurrent RefreshSync calls while other subagents are still writing!
			if agentIdx%6 == 0 {
				_, _, _ = RefreshSync(RefreshOptions{
					HomeDir:           storeHome,
					UserHomeDir:       userHome,
					IdleThresholdDays: 30,
					Now:               now,
				}, assets)
			}
		}()
	}
	wg.Wait()

	cache, _, err := RefreshSync(RefreshOptions{
		HomeDir:           storeHome,
		UserHomeDir:       userHome,
		IdleThresholdDays: 30,
		Now:               now,
	}, assets)
	if err != nil {
		t.Fatalf("final RefreshSync failed: %v", err)
	}

	got := EvaluateAssetUsage(cache, assets[0], 30, now)
	wantCalls := subagents * callsPerAgent
	if got.CallCount != wantCalls {
		t.Fatalf("expected exactly %d calls across %d concurrent subagents, got %d", wantCalls, subagents, got.CallCount)
	}
	if got.SessionCount != subagents {
		t.Fatalf("expected %d distinct sessions, got %d", subagents, got.SessionCount)
	}
	if got.Status != StatusFrequent {
		t.Fatalf("expected status %q, got %q", StatusFrequent, got.Status)
	}

	// Zero-Secret verification: no command arguments or tokens may appear in cache or shards.
	rawCache, _ := os.ReadFile(CachePath(storeHome))
	if strings.Contains(string(rawCache), "ghp_secret") || strings.Contains(string(rawCache), "release") {
		t.Fatalf("usage_cache.json leaked command arguments or secret: %s", string(rawCache))
	}
	entries, _ := os.ReadDir(EventsDir(storeHome))
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(EventsDir(storeHome), e.Name()))
		if strings.Contains(string(b), "ghp_secret") || strings.Contains(string(b), "release") {
			t.Fatalf("usage shard %s leaked command arguments or secret: %s", e.Name(), string(b))
		}
	}
}

func TestIncrementalTranscriptPartialLineAndNoiseExclusion(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	skillPath := filepath.Join(userHome, ".agents", "skills", "pdf", "SKILL.md")
	assets := []model.Asset{
		{
			ID:          "antigravity:skill:pdf",
			Name:        "pdf",
			Kind:        model.KindSkill,
			Path:        skillPath,
			InstalledAt: now.AddDate(0, 0, -40).Format(time.RFC3339),
			Enabled:     true,
		},
		{
			ID:              "antigravity:mcp:kitatlas",
			Name:            "kitatlas",
			Kind:            model.KindMCP,
			EstimatedTokens: 35,
			InstalledAt:     now.AddDate(0, 0, -40).Format(time.RFC3339),
			Enabled:         true,
		},
		{
			ID:              "codex:mcp:rea",
			Name:            "rea",
			Kind:            model.KindMCP,
			EstimatedTokens: 600,
			InstalledAt:     now.AddDate(0, 0, -45).Format(time.RFC3339),
			Enabled:         true,
		},
		{
			ID:          "local:app:brandnew",
			Name:        "brandnew",
			Kind:        model.KindApp,
			Path:        `D:\Tools\brandnew\brandnew.exe`,
			InstalledAt: now.AddDate(0, 0, -2).Format(time.RFC3339), // Only 2 days old -> grace period
			Enabled:     true,
		},
	}

	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-active-1", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(logDir, "transcript.jsonl")

	// Write 1 complete skill read + 1 KitAtlas internal polling call (must be ignored) + 1 incomplete trailing line!
	escapedSkill := strings.ReplaceAll(skillPath, `\`, `\\`)
	part1 := fmt.Sprintf(`{"type":"PLANNER_RESPONSE","created_at":"2026-12-12T10:00:00Z","tool_calls":[{"name":"read_file","args":{"Path":"%s"}},{"name":"call_mcp_tool","args":{"ServerName":"kitatlas_kitatlas","ToolName":"kitatlas_ui_api"}}]}`+"\n"+
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T09:00:00Z","tool_calls":[{"name":"view_file","args":{"AbsolutePath":"%s"`, escapedSkill, escapedSkill)
	if err := os.WriteFile(logFile, []byte(part1), 0o644); err != nil {
		t.Fatal(err)
	}

	c1, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, IdleThresholdDays: 30, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	uPDF1 := EvaluateAssetUsage(c1, assets[0], 30, now)
	if uPDF1.CallCount != 1 {
		t.Fatalf("first pass expected 1 pdf call (incomplete trailing line must wait), got %d", uPDF1.CallCount)
	}
	if uKit := EvaluateAssetUsage(c1, assets[1], 30, now); uKit.CallCount != 0 {
		t.Fatalf("internal kitatlas_ui_api polling must not be counted, got %d", uKit.CallCount)
	}

	// Now finish flushing the partial line (simulating active subagent finishing write).
	part2 := `}}]}
`
	f, err := os.OpenFile(logFile, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(part2)
	_ = f.Close()

	c2, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, IdleThresholdDays: 30, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	uPDF2 := EvaluateAssetUsage(c2, assets[0], 30, now)
	if uPDF2.CallCount != 2 {
		t.Fatalf("second pass expected exactly 2 pdf calls (no drop, no double count), got %d", uPDF2.CallCount)
	}

	// Re-run with no changes -> must remain exactly 2.
	c3, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, IdleThresholdDays: 30, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	if got := EvaluateAssetUsage(c3, assets[0], 30, now).CallCount; got != 2 {
		t.Fatalf("third pass idempotency failed: got %d, want 2", got)
	}

	// Check grace period and idle MCP summary.
	if got := EvaluateAssetUsage(c3, assets[3], 30, now).Status; got != StatusNew {
		t.Fatalf("2-day-old unused app should be %q, got %q", StatusNew, got)
	}
	sum := ComputeActivitySummary(c3, assets, nil, 30, now)
	if sum.IdleMCPCount != 1 || sum.IdleMCPTokens != 600 || len(sum.IdleMCPIDs) != 1 || sum.IdleMCPIDs[0] != "codex:mcp:rea" {
		t.Fatalf("unexpected IdleMCP summary: %+v", sum)
	}
	if sum.Buckets.Active7d != 1 || sum.Buckets.NeverUsed != 1 {
		t.Fatalf("unexpected activity buckets: %+v", sum.Buckets)
	}
}

func TestNoDoubleCountWhenBothHookShardAndTranscriptExist(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	assets := []model.Asset{
		{ID: "local:app:go", Name: "Go 1.27", Kind: model.KindRuntime, Path: `D:\go`, Usage: "go version", Enabled: true},
	}

	convID := "conv-dual-source-01"
	if err := AppendHookCommand(storeHome, convID, "antigravity", "go test ./...", now); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", convID, ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	line := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T11:59:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}` + "\n"
	_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(line), 0o644)

	c, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	if got := EvaluateAssetUsage(c, assets[0], 30, now).CallCount; got != 1 {
		t.Fatalf("expected exactly 1 call (deduped against transcript), got %d", got)
	}
}

func TestSessionsSeenSlidingEviction(t *testing.T) {
	c := newEmptyCache()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for i := 0; i < maxSessionsPerItem+5; i++ {
		applyEventToCache(c, observedEvent{
			AssetID:   "local:app:go",
			SessionID: fmt.Sprintf("sess-%04d", i),
			At:        now,
		}, now)
	}
	before := c.Stats["local:app:go"].SessionCount
	for j := 0; j < 10; j++ {
		applyEventToCache(c, observedEvent{
			AssetID:   "local:app:go",
			SessionID: fmt.Sprintf("sess-%04d", maxSessionsPerItem+4),
			At:        now,
		}, now)
	}
	if after := c.Stats["local:app:go"].SessionCount; after != before {
		t.Fatalf("SessionCount inflated on repeated calls in same active session: before=%d after=%d", before, after)
	}
}

func TestAntigravityDoubleEncodedArgsAndTwoPassAttribution(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	pluginDir := filepath.Join(userHome, ".gemini", "config", "plugins", "agy-powertools")
	branchSkill := filepath.Join(pluginDir, "skills", "branch-session", "SKILL.md")
	harnessSkill := filepath.Join(userHome, ".agents", "skills", "harness-creator", "SKILL.md")

	// Intentionally put Node.js BEFORE npm and Python BEFORE Python 3 to verify two-pass registration!
	assets := []model.Asset{
		{ID: "local:runtime:node", Name: "Node.js", Kind: model.KindRuntime, Path: `D:\nvm\nodejs`, Usage: `NVM_SYMLINK=D:\nvm\nodejs | D:\nvm\v24\node.exe --version`, Enabled: true},
		{ID: "local:runtime:npm", Name: "npm", Kind: model.KindRuntime, Path: `D:\nvm\v24\npm.cmd`, Usage: `D:\nvm\v24\npm.cmd --version`, Enabled: true},
		{ID: "local:runtime:python", Name: "Python", Kind: model.KindRuntime, Path: `D:\python\python.exe`, Enabled: true},
		{ID: "local:runtime:python3", Name: "Python 3", Kind: model.KindRuntime, Path: `D:\python\python3.exe`, Enabled: true},
		{ID: "local:runtime:go", Name: "Go 1.27", Kind: model.KindRuntime, Path: `D:\go`, Usage: "go version", Enabled: true},
		{ID: "codex:mcp:rea", Name: "rea", Kind: model.KindMCP, Enabled: true},
		{ID: "antigravity:plugin:agy-powertools", Name: "Agy Powertools", Kind: model.KindPlugin, Path: pluginDir, Enabled: true},
		{ID: "antigravity:skill:branch-session", Name: "branch-session", Kind: model.KindSkill, Path: branchSkill, Enabled: true},
		{ID: "antigravity:skill:harness-creator", Name: "harness-creator", Kind: model.KindSkill, Path: harnessSkill, Enabled: true},
	}

	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-agy-encoded", ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	// Exact Antigravity double-JSON-encoded args format!
	doubleEscBranch := strings.ReplaceAll(branchSkill, `\`, `\\\\`)
	relocatedHarness := strings.ReplaceAll(filepath.Join(userHome, ".gemini", "config", "skills", "harness-creator", "SKILL.md"), `\`, `\\\\`)
	lines := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:00:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test -count=1 ./...\""}}]}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:01:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"$env:HTTPS_PROXY='http://127.0.0.1:7890'\\nnpm publish --access public\""}}]}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:02:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"cd /app && npx kitatlas version\""}}]}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:03:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"node --check index.js\""}}]}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:04:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"python3 app.py && python tool.py\""}}]}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:05:00Z","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"\"rea\"","ToolName":"\"inspect_pe_resources\""}}]}`,
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:06:00Z","tool_calls":[{"name":"read_file","args":{"Path":"\"%s\""}}]}`, doubleEscBranch),
		fmt.Sprintf(`{"type":"PLANNER_RESPONSE","created_at":"2026-12-13T10:07:00Z","tool_calls":[{"name":"read_file","args":{"Path":"\"%s\""}}]}`, relocatedHarness),
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(lines), 0o644)

	// Pre-write an old schema_version=1 cache to verify automatic clean rebuild!
	oldCache := `{"schema_version":1,"updated_at":"2026-12-13T09:00:00Z","cursors":{},"stats":{"local:runtime:node":{"asset_id":"local:runtime:node","call_count":999}}}`
	_ = os.WriteFile(CachePath(storeHome), []byte(oldCache), 0o644)

	c, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	if c.SchemaVersion != CacheSchemaVersion {
		t.Fatalf("expected upgraded schema_version=%d, got %d", CacheSchemaVersion, c.SchemaVersion)
	}

	assertCalls := func(idx int, want int) {
		t.Helper()
		got := EvaluateAssetUsage(c, assets[idx], 30, now).CallCount
		if got != want {
			t.Errorf("asset %s (%s): got %d calls, want %d", assets[idx].Name, assets[idx].ID, got, want)
		}
	}
	assertCalls(0, 1) // Node.js: only `node`, NOT hijacked npm/npx, and old 999 rebuilt!
	assertCalls(1, 2) // npm: `npm` + `npx`!
	assertCalls(2, 1) // Python: `python`
	assertCalls(3, 1) // Python 3: `python3` (not stolen by Python)
	assertCalls(4, 1) // Go: single-line double-quoted `go test`
	assertCalls(5, 1) // rea MCP: double-quoted ServerName
	assertCalls(6, 1) // Agy Powertools plugin: credited via inner branch-session read
	assertCalls(7, 1) // branch-session skill
	assertCalls(8, 1) // harness-creator relocated skill
}

func TestRefreshSyncSkipsEmptyAssetsWithoutPoisoningCursors(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-mac-cold", ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-14T10:00:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test ./...\""}}]}`+"\n",
	), 0o644)

	// 1. Empty asset catalog (e.g. cold Warmup before initial scan) MUST NOT poison cursors or write cache.
	_, resEmpty, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resEmpty.FilesScanned != 0 {
		t.Fatalf("expected 0 files scanned for empty assets, got %d", resEmpty.FilesScanned)
	}
	if _, statErr := os.Stat(CachePath(storeHome)); !os.IsNotExist(statErr) {
		t.Fatalf("empty-asset refresh must not create usage_cache.json")
	}

	// 2. Subsequent scan with real assets must backfill all historical calls cleanly.
	assets := []model.Asset{{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: "/opt/homebrew/bin/go", Enabled: true}}
	c, res, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	if res.EventsAdded != 1 || c.TrackedAssets != 1 {
		t.Fatalf("expected 1 backfilled event & TrackedAssets=1, got events=%d tracked=%d", res.EventsAdded, c.TrackedAssets)
	}
	if got := EvaluateAssetUsage(c, assets[0], 30, now).CallCount; got != 1 {
		t.Fatalf("expected 1 call after cold backfill, got %d", got)
	}
}

func TestUsageCacheAutoHealsPoisonedV2OrZeroTrackedCache(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-poisoned", ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	logPath := filepath.Join(logDir, "transcript.jsonl")
	rawLine := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-14T10:00:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"brew list\""}}]}` + "\n"
	_ = os.WriteFile(logPath, []byte(rawLine), 0o644)
	fi, _ := os.Stat(logPath)

	// Poisoned v3 cache with TrackedAssets=0 and cursor already at EOF.
	poisoned := fmt.Sprintf(`{"schema_version":%d,"updated_at":"2026-12-14T09:00:00Z","tracked_assets":0,"cursors":{%q:{"size":%d,"mod_unix":%d,"byte_offset":%d}},"stats":{}}`,
		CacheSchemaVersion, logPath, fi.Size(), fi.ModTime().Unix(), fi.Size())
	_ = os.WriteFile(CachePath(storeHome), []byte(poisoned), 0o644)

	assets := []model.Asset{{ID: "local:app:brew", Name: "Homebrew", Kind: model.KindApp, Source: "auto", Harness: "local", Path: "/opt/homebrew/bin/brew", Enabled: true}}
	c, res, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	if res.EventsAdded != 1 || !res.InitialBackfill {
		t.Fatalf("expected self-healing backfill of poisoned cache, got events=%d initial=%v", res.EventsAdded, res.InitialBackfill)
	}
	if got := EvaluateAssetUsage(c, assets[0], 30, now).CallCount; got != 1 {
		t.Fatalf("expected 1 brew call after self-heal, got %d", got)
	}
}

func TestMacOSHomebrewCLIAndAppDataDirAttribution(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	customAppData := filepath.Join(userHome, "Library", "Application Support", "Antigravity")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", customAppData)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	// Simulate macOS Homebrew EvalSymlinks targets (pnpm.cjs, python3.12) where a.ID preserves canonical bin token.
	assets := []model.Asset{
		{ID: "local:runtime:pnpm", Name: "pnpm", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: "/opt/homebrew/lib/node_modules/pnpm/bin/pnpm.cjs", Usage: "/opt/homebrew/lib/node_modules/pnpm/bin/pnpm.cjs --version", Enabled: true},
		{ID: "local:runtime:python3", Name: "Python 3", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: "/opt/homebrew/Cellar/python@3.12/3.12.7/bin/python3.12", Usage: "/opt/homebrew/Cellar/python@3.12/3.12.7/bin/python3.12 --version", Enabled: true},
	}

	logDir := filepath.Join(customAppData, "brain", "conv-custom-appdata", ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	lines := strings.Join([]string{
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-14T11:00:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"pnpm install && python3 script.py\""}}]}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(lines), 0o644)

	c, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	if got := EvaluateAssetUsage(c, assets[0], 30, now).CallCount; got != 1 {
		t.Fatalf("expected pnpm=1 via canonical ID fallback, got %d", got)
	}
	if got := EvaluateAssetUsage(c, assets[1], 30, now).CallCount; got != 1 {
		t.Fatalf("expected python3=1 via canonical ID fallback, got %d", got)
	}
}

func TestPureChatLinesSkipDiskSpamAndRedundantCallbacks(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

	assets := []model.Asset{{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Source: "auto", Harness: "local", Path: "/usr/local/go/bin/go", Enabled: true}}
	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-chat-only", ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	logPath := filepath.Join(logDir, "transcript.jsonl")
	_ = os.WriteFile(logPath, []byte(`{"type":"USER_MESSAGE","text":"hello"}`+"\n"), 0o644)

	// Initial backfill writes cache once.
	_, res1, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets)
	if err != nil || !res1.InitialBackfill {
		t.Fatalf("expected initial backfill, res=%+v err=%v", res1, err)
	}
	fi1, _ := os.Stat(CachePath(storeHome))

	// Append small pure-chat line (<64 KiB, zero tool calls) and verify RefreshAsyncWithDone does NOT invoke onUpdated.
	f, _ := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString(`{"type":"ASSISTANT_MESSAGE","text":"just chatting without tool calls"}` + "\n")
	_ = f.Close()

	updatedCalled := false
	_, done := RefreshAsyncWithDone(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets, func() {
		updatedCalled = true
	})
	if done != nil {
		<-done
	}
	if updatedCalled {
		t.Fatalf("pure chat append without tool calls must not trigger onUpdated UI re-render")
	}
	fi2, _ := os.Stat(CachePath(storeHome))
	if !fi2.ModTime().Equal(fi1.ModTime()) || fi2.Size() != fi1.Size() {
		t.Fatalf("expected zero disk churn on tiny pure-chat append")
	}
}

func TestPluginMCPEagerSingleUnderscoreAndParentLinkage(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		ext  map[string]any
	}{
		{name: "with_ext_plugin", ext: map[string]any{"plugin": "agy-fast"}},
		{name: "legacy_nil_ext", ext: nil},
		{name: "legacy_non_string_ext", ext: map[string]any{"plugin": 42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeHome := t.TempDir()
			userHome := t.TempDir()
			t.Setenv("CODEX_HOME", filepath.Join(userHome, ".codex"))
			// Put KindMCP BEFORE KindPlugin to verify multi-pass parent linkage regardless of catalog order.
			assets := []model.Asset{
				{
					ID:          "antigravity:mcp:fast",
					Name:        "fast",
					Kind:        model.KindMCP,
					Harness:     "antigravity",
					Path:        "/Users/ninebot/.gemini/config/plugins/agy-fast/mcp_config.json",
					Ext:         tc.ext,
					InstalledAt: now.AddDate(0, 0, -40).Format(time.RFC3339),
					Enabled:     true,
				},
				{
					ID:          "antigravity:plugin:agy-fast",
					Name:        "agy-fast",
					Kind:        model.KindPlugin,
					Harness:     "antigravity",
					Path:        "/Users/ninebot/.gemini/config/plugins/agy-fast",
					InstalledAt: now.AddDate(0, 0, -40).Format(time.RFC3339),
					Enabled:     true,
				},
				{
					ID:      "antigravity:mcp:kitatlas",
					Name:    "kitatlas",
					Kind:    model.KindMCP,
					Harness: "antigravity",
					Path:    "/Users/ninebot/.gemini/config/plugins/kitatlas/mcp_config.json",
					Ext:     map[string]any{"plugin": "kitatlas"},
					Enabled: true,
				},
				{
					ID:      "antigravity:plugin:kitatlas",
					Name:    "kitatlas",
					Kind:    model.KindPlugin,
					Harness: "antigravity",
					Path:    "/Users/ninebot/.gemini/config/plugins/kitatlas",
					Enabled: true,
				},
			}

			logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-mac-agy-fast", ".system_generated", "logs")
			if err := os.MkdirAll(logDir, 0o755); err != nil {
				t.Fatal(err)
			}
			// Exact Mac empirical tool_call signatures + call_mcp_tool + unknown + KitAtlas self-noise.
			lines := strings.Join([]string{
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:00:00Z","tool_calls":[{"name":"mcp_agy-fast_fast_apply_edits","args":{}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:01:00Z","tool_calls":[{"name":"mcp_agy-fast_fast_batch_search","args":{}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:02:00Z","tool_calls":[{"name":"mcp_agy-fast_fast_quick_outline","args":{}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:03:00Z","tool_calls":[{"name":"mcp_agy-fast_fast_run_checks","args":{}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:04:00Z","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"\"agy-fast_fast\"","ToolName":"\"fast_batch_search\""}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:05:00Z","tool_calls":[{"name":"mcp_unknown_tool","args":{}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:06:00Z","tool_calls":[{"name":"mcp_kitatlas_kitatlas_kitatlas_ui_api","args":{}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:07:00Z","tool_calls":[{"name":"mcp_kitatlas_kitatlas_ui_api","args":{}}]}`,
				`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:08:00Z","tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"\"kitatlas_kitatlas\"","ToolName":"\"kitatlas_dashboard\""}}]}`,
			}, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(lines), 0o644); err != nil {
				t.Fatal(err)
			}

			c, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, IdleThresholdDays: 30, Now: now}, assets)
			if err != nil {
				t.Fatal(err)
			}
			// 4 eager tool calls + 1 call_mcp_tool = 5 for BOTH mcp:fast and plugin:agy-fast.
			if got := EvaluateAssetUsage(c, assets[0], 30, now).CallCount; got != 5 {
				t.Fatalf("antigravity:mcp:fast got %d calls, want 5", got)
			}
			if got := EvaluateAssetUsage(c, assets[1], 30, now).CallCount; got != 5 {
				t.Fatalf("antigravity:plugin:agy-fast got %d calls, want 5", got)
			}
			if got := EvaluateAssetUsage(c, assets[2], 30, now).CallCount; got != 0 {
				t.Fatalf("kitatlas MCP self-noise must stay 0, got %d", got)
			}
			if got := EvaluateAssetUsage(c, assets[3], 30, now).CallCount; got != 0 {
				t.Fatalf("kitatlas plugin self-noise must stay 0, got %d", got)
			}
		})
	}
}

func TestMCPPrefixBoundariesDoubleUnderscoreAndNestedCachePath(t *testing.T) {
	assets := []model.Asset{
		{ID: "antigravity:mcp:foo", Name: "foo", Kind: model.KindMCP, Harness: "antigravity", Enabled: true},
		{ID: "antigravity:mcp:foo-bar", Name: "foo-bar", Kind: model.KindMCP, Harness: "antigravity", Enabled: true},
		{ID: "claude-code:plugin:ponytail", Name: "ponytail", Kind: model.KindPlugin, Harness: "claude-code", Path: "/Users/ninebot/.claude/plugins/cache/official/ponytail/1.2.0", Enabled: true},
		{ID: "claude-code:mcp:pony", Name: "pony", Kind: model.KindMCP, Harness: "claude-code", Path: "/Users/ninebot/.claude/plugins/cache/official/ponytail/1.2.0/.mcp.json", Enabled: true},
		{ID: "antigravity:mcp:kitatlas", Name: "kitatlas", Kind: model.KindMCP, Harness: "antigravity", Enabled: true},
	}
	m := NewAssetMatcherWithHome(assets, "/Users/ninebot")

	assertIDs := func(label string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", label, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v", label, got, want)
			}
		}
	}

	assertIDs("foo_bar exact", m.MatchMCP("", "mcp_foo_bar_list"), []string{"antigravity:mcp:foo-bar"})
	assertIDs("foo-bar normalized", m.MatchMCP("", "mcp_foo-bar_list"), []string{"antigravity:mcp:foo-bar"})
	assertIDs("foo boundary", m.MatchMCP("", "mcp_foo_list"), []string{"antigravity:mcp:foo"})
	assertIDs("foobar must not hit foo", m.MatchMCP("", "mcp_foobar_list"), nil)
	assertIDs("bare mcp_foo must not hit", m.MatchMCP("", "mcp_foo"), nil)
	assertIDs("mcp_unknown_tool ignored", m.MatchMCP("", "mcp_unknown_tool"), nil)
	assertIDs("double underscore foo-bar", m.MatchMCP("", "mcp__foo-bar__get"), []string{"antigravity:mcp:foo-bar"})
	assertIDs("double underscore kitatlas noise", m.MatchMCP("", "mcp__kitatlas__kitatlas_ui_api"), nil)
	assertIDs("nested cache plugin mcp eager", m.MatchMCP("", "mcp_ponytail_pony_search"), []string{"claude-code:mcp:pony", "claude-code:plugin:ponytail"})
	assertIDs("nested cache call_mcp_tool", m.MatchMCP("ponytail_pony", "search"), []string{"claude-code:mcp:pony", "claude-code:plugin:ponytail"})
}

func TestHomeExpansionSkillToolShellPathsAndUserTriggers(t *testing.T) {
	storeHome := t.TempDir()
	userHome := "/Users/ninebot"
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	assets := []model.Asset{
		{
			ID:      "antigravity:plugin:ponytail",
			Name:    "ponytail",
			Kind:    model.KindPlugin,
			Harness: "antigravity",
			Path:    "/Users/ninebot/.gemini/config/plugins/ponytail",
			Enabled: true,
		},
		{
			ID:      "antigravity:skill:ponytail",
			Name:    "ponytail",
			Kind:    model.KindSkill,
			Harness: "antigravity",
			Path:    "/Users/ninebot/.gemini/config/plugins/ponytail/skills/ponytail/SKILL.md",
			Enabled: true,
		},
		{
			ID:      "claude-code:skill:ponytail-review",
			Name:    "ponytail-review",
			Kind:    model.KindSkill,
			Harness: "claude-code",
			Path:    "/Users/ninebot/.gemini/config/plugins/ponytail/skills/ponytail-review/SKILL.md",
			Enabled: true,
		},
		{
			ID:      "antigravity:skill:api",
			Name:    "api",
			Kind:    model.KindSkill,
			Harness: "antigravity",
			Path:    "/Users/ninebot/.agents/skills/api/SKILL.md",
			Enabled: true,
		},
		{
			ID:      "antigravity:skill:home",
			Name:    "home",
			Kind:    model.KindSkill,
			Harness: "antigravity",
			Path:    "/Users/ninebot/.agents/skills/home/SKILL.md",
			Enabled: true,
		},
	}

	m := NewAssetMatcherWithHome(assets, userHome)

	// 1. ~/, $HOME/, ${HOME}/, %USERPROFILE% expansion (isolated to explicit userHome).
	if got := m.MatchPathAssets("~/.gemini/config/plugins/ponytail/skills/ponytail/SKILL.md"); len(got) != 2 {
		t.Fatalf("tilde expansion expected [skill, plugin], got %v", got)
	}
	if got := m.MatchPathAssets("$HOME/.gemini/config/plugins/ponytail/skills/ponytail/SKILL.md"); len(got) != 2 {
		t.Fatalf("$HOME expansion expected [skill, plugin], got %v", got)
	}
	if got := m.MatchPathAssets("${HOME}/.gemini/config/plugins/ponytail/skills/ponytail/SKILL.md"); len(got) != 2 {
		t.Fatalf("${HOME} expansion expected [skill, plugin], got %v", got)
	}
	winM := NewAssetMatcherWithHome([]model.Asset{
		{ID: "antigravity:skill:pdf", Name: "pdf", Kind: model.KindSkill, Path: `C:\Users\bob\.agents\skills\pdf\SKILL.md`, Enabled: true},
	}, `C:\Users\bob`)
	if got := winM.MatchSkillPath(`%USERPROFILE%\.agents\skills\pdf\SKILL.md`); got != "antigravity:skill:pdf" {
		t.Fatalf("%%USERPROFILE%% expansion got %q, want antigravity:skill:pdf", got)
	}

	// 2. Shell command SKILL.md and plugin script paths (plus destructive/list verb exclusion).
	if got := m.MatchCommandAssetPaths("cat ~/.gemini/config/plugins/ponytail/skills/ponytail/SKILL.md"); len(got) != 2 {
		t.Fatalf("shell cat SKILL.md expected [skill, plugin], got %v", got)
	}
	if got := m.MatchCommandAssetPaths("python3 $HOME/.gemini/config/plugins/ponytail/scripts/analyze.py --secret tok_123"); len(got) != 1 || got[0] != "antigravity:plugin:ponytail" {
		t.Fatalf("shell plugin script expected [plugin], got %v", got)
	}
	if got := m.MatchCommandAssetPaths("rm -rf ~/.gemini/config/plugins/ponytail/skills/ponytail/SKILL.md"); len(got) != 0 {
		t.Fatalf("rm on SKILL.md must not count as usage, got %v", got)
	}
	if got := m.MatchCommandAssetPaths("ls ~/.gemini/config/plugins/ponytail/scripts/analyze.py"); len(got) != 0 {
		t.Fatalf("ls on plugin script must not count as usage, got %v", got)
	}

	// 3. Strict negative & positive tests for USER_INPUT slash/namespace triggers.
	negatives := []string{
		"check /api/state endpoint",
		"open https://github.com/ponytail/repo for details",
		"edit /Users/ninebot/ponytail/file.go",
		"cd /home/user and run tests",
		"read /ponytail/SKILL.md or /ponytail.go",
		"export HOME=/ponytail and echo $HOME",
		"ordinary prose mentioning ponytail and ponytail-review without trigger",
		"path=foo/ponytail bar:ponytail",
	}
	for _, neg := range negatives {
		if got := m.MatchUserTriggers(neg); len(got) != 0 {
			t.Errorf("negative trigger %q falsely matched %v", neg, got)
		}
	}
	if got := m.MatchUserTriggers("/ponytail-review check diff"); len(got) != 2 {
		t.Fatalf("expected /ponytail-review to match skill+plugin, got %v", got)
	}
	if got := m.MatchUserTriggers("$ponytail:ponytail-review please"); len(got) != 2 {
		t.Fatalf("expected $ponytail:ponytail-review to match skill+plugin, got %v", got)
	}
	if got := m.MatchUserTriggers("/ponytail."); len(got) != 2 {
		t.Fatalf("expected /ponytail. at end of sentence to match skill+plugin, got %v", got)
	}

	// 4. End-to-end transcript scan across AGY USER_INPUT, Claude Skill tool, Claude tool_result rejection,
	//    Codex user_message, and shell cat SKILL.md (using temp userHome to stay strictly isolated!).
	tmpUserHome := t.TempDir()
	tmpAssets := []model.Asset{
		{ID: "antigravity:plugin:ponytail", Name: "ponytail", Kind: model.KindPlugin, Harness: "antigravity", Path: filepath.Join(tmpUserHome, ".gemini", "config", "plugins", "ponytail"), Enabled: true},
		{ID: "antigravity:skill:ponytail", Name: "ponytail", Kind: model.KindSkill, Harness: "antigravity", Path: filepath.Join(tmpUserHome, ".gemini", "config", "plugins", "ponytail", "skills", "ponytail", "SKILL.md"), Enabled: true},
		{ID: "claude-code:skill:ponytail-review", Name: "ponytail-review", Kind: model.KindSkill, Harness: "claude-code", Path: filepath.Join(tmpUserHome, ".gemini", "config", "plugins", "ponytail", "skills", "ponytail-review", "SKILL.md"), Enabled: true},
	}

	agyLogDir := filepath.Join(tmpUserHome, ".gemini", "antigravity", "brain", "conv-triggers", ".system_generated", "logs")
	_ = os.MkdirAll(agyLogDir, 0o755)
	agyLines := strings.Join([]string{
		`{"type":"USER_INPUT","created_at":"2026-12-30T09:00:00Z","text":"<USER_REQUEST>\n/ponytail-review check this\n</USER_REQUEST>\n<ADDITIONAL_METADATA>/Users/ninebot/ponytail/file.go</ADDITIONAL_METADATA>"}`,
		`{"type":"USER_INPUT","created_at":"2026-12-30T09:01:00Z","text":"<SYSTEM_MESSAGE>/ponytail-review should be ignored</SYSTEM_MESSAGE>"}`,
		`{"type":"USER_INPUT","created_at":"2026-12-30T09:02:00Z","text":"see https://github.com/ponytail/repo and /api/state"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T09:03:00Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"cat ~/.gemini/config/plugins/ponytail/skills/ponytail/SKILL.md\""}}]}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(agyLogDir, "transcript.jsonl"), []byte(agyLines), 0o644)

	claudeLogDir := filepath.Join(tmpUserHome, ".claude", "projects", "demo")
	_ = os.MkdirAll(claudeLogDir, 0o755)
	claudeLines := strings.Join([]string{
		`{"type":"assistant","timestamp":"2026-12-30T09:04:00Z","message":{"role":"assistant","content":[{"type":"tool_use","name":"Skill","input":{"skill":"ponytail-review"}}]}}`,
		`{"type":"assistant","timestamp":"2026-12-30T09:05:00Z","message":{"role":"assistant","content":[{"type":"tool_use","name":"Skill","input":{"skill":"ponytail:ponytail-review"}}]}}`,
		`{"type":"user","timestamp":"2026-12-30T09:06:00Z","message":{"role":"user","content":[{"type":"tool_result","content":"/ponytail-review inside tool output must not trigger"}]}}`,
		`{"type":"user","timestamp":"2026-12-30T09:07:00Z","message":{"role":"user","content":"$ponytail:ponytail-review please review"}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(claudeLogDir, "session-1.jsonl"), []byte(claudeLines), 0o644)

	codexLogDir := filepath.Join(tmpUserHome, ".codex", "sessions", "2026", "12", "30")
	_ = os.MkdirAll(codexLogDir, 0o755)
	codexLines := strings.Join([]string{
		`{"type":"event_msg","timestamp":"2026-12-30T09:08:00Z","payload":{"type":"user_message","message":"run /ponytail now"}}`,
		`{"type":"response_item","timestamp":"2026-12-30T09:08:01Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>/ponytail</environment_context>"}]}}`,
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(codexLogDir, "rollout-1.jsonl"), []byte(codexLines), 0o644)

	t.Setenv("CODEX_HOME", filepath.Join(tmpUserHome, ".codex"))
	c, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: tmpUserHome, Now: now}, tmpAssets)
	if err != nil {
		t.Fatal(err)
	}
	// ponytail skill: 1 (shell cat SKILL.md) + 1 (codex /ponytail) = 2.
	if got := EvaluateAssetUsage(c, tmpAssets[1], 30, now).CallCount; got != 2 {
		t.Fatalf("ponytail skill got %d calls, want 2", got)
	}
	// ponytail-review skill: 1 (AGY USER_INPUT) + 2 (Claude Skill tool) + 1 (Claude user $trigger) = 4.
	if got := EvaluateAssetUsage(c, tmpAssets[2], 30, now).CallCount; got != 4 {
		t.Fatalf("ponytail-review skill got %d calls, want 4", got)
	}
	// ponytail plugin: 1 (AGY USER_INPUT) + 1 (shell cat SKILL.md) + 2 (Claude Skill) + 1 (Claude user $trigger) + 1 (codex /ponytail) = 6.
	if got := EvaluateAssetUsage(c, tmpAssets[0], 30, now).CallCount; got != 6 {
		t.Fatalf("ponytail plugin got %d calls, want 6", got)
	}

	// Zero-Secret check: usage_cache.json must never contain prompt text or secret tokens.
	rawCache, _ := os.ReadFile(CachePath(storeHome))
	for _, forbidden := range []string{"USER_REQUEST", "tok_123", "please review", "https://github.com", "analyze.py"} {
		if strings.Contains(string(rawCache), forbidden) {
			t.Fatalf("usage_cache.json leaked %q: %s", forbidden, string(rawCache))
		}
	}
}

func TestCacheSchemaV3ToV4AutoBackfillAndEmptyAssetsGuard(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(userHome, ".codex"))
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	if CacheSchemaVersion != 4 {
		t.Fatalf("expected CacheSchemaVersion=4, got %d", CacheSchemaVersion)
	}

	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-v3-upgrade", ".system_generated", "logs")
	_ = os.MkdirAll(logDir, 0o755)
	logPath := filepath.Join(logDir, "transcript.jsonl")
	rawLine := `{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T10:00:00Z","tool_calls":[{"name":"mcp_agy-fast_fast_apply_edits","args":{}}]}` + "\n"
	_ = os.WriteFile(logPath, []byte(rawLine), 0o644)
	fi, _ := os.Stat(logPath)

	// Write a realistic v3 cache whose cursor is already at EOF with 0 calls for mcp:fast.
	v3Cache := fmt.Sprintf(`{"schema_version":3,"updated_at":"2026-12-30T09:00:00Z","tracked_assets":10,"cursors":{%q:{"size":%d,"mod_unix":%d,"byte_offset":%d}},"stats":{"antigravity:plugin:agy-fast":{"asset_id":"antigravity:plugin:agy-fast","call_count":6}}}`,
		logPath, fi.Size(), fi.ModTime().Unix(), fi.Size())
	_ = os.WriteFile(CachePath(storeHome), []byte(v3Cache), 0o644)

	// Empty assets call must NOT overwrite or advance cursors.
	_, resEmpty, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resEmpty.FilesScanned != 0 {
		t.Fatalf("empty assets must scan 0 files, got %d", resEmpty.FilesScanned)
	}
	afterEmpty, _ := os.ReadFile(CachePath(storeHome))
	if string(afterEmpty) != v3Cache {
		t.Fatalf("empty assets call modified existing cache file")
	}

	// Next refresh with real assets must reset v3 cache cleanly, re-scan from byte 0, and write schema v4.
	assets := []model.Asset{
		{ID: "antigravity:mcp:fast", Name: "fast", Kind: model.KindMCP, Harness: "antigravity", Path: "/Users/ninebot/.gemini/config/plugins/agy-fast/mcp_config.json", Enabled: true},
		{ID: "antigravity:plugin:agy-fast", Name: "agy-fast", Kind: model.KindPlugin, Harness: "antigravity", Path: "/Users/ninebot/.gemini/config/plugins/agy-fast", Enabled: true},
	}
	c, res, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets)
	if err != nil {
		t.Fatal(err)
	}
	if c.SchemaVersion != 4 || !res.InitialBackfill || res.EventsAdded != 2 {
		t.Fatalf("expected v4 full backfill of 2 events (mcp+plugin), got schema=%d initial=%v events=%d", c.SchemaVersion, res.InitialBackfill, res.EventsAdded)
	}
	if got := EvaluateAssetUsage(c, assets[0], 30, now).CallCount; got != 1 {
		t.Fatalf("expected mcp:fast=1 after v3->v4 backfill, got %d", got)
	}
	if got := EvaluateAssetUsage(c, assets[1], 30, now).CallCount; got != 1 {
		t.Fatalf("expected plugin:agy-fast=1 (rebuilt from 6) after v3->v4 backfill, got %d", got)
	}
}

func TestReviewFixesCrossPluginCodexHomeSystemMsgShellVerbsAndCachePath(t *testing.T) {
	// 1. Cross-plugin false credit guard in MatchSkillName (alpha owns review; beta does not).
	assets := []model.Asset{
		{ID: "claude-code:plugin:alpha", Name: "alpha", Kind: model.KindPlugin, Harness: "claude-code", Path: "/Users/ninebot/.claude/plugins/alpha", Enabled: true},
		{ID: "claude-code:skill:review", Name: "review", Kind: model.KindSkill, Harness: "claude-code", Path: "/Users/ninebot/.claude/plugins/alpha/skills/review/SKILL.md", Enabled: true},
		{ID: "claude-code:plugin:beta", Name: "beta", Kind: model.KindPlugin, Harness: "claude-code", Path: "/Users/ninebot/.claude/plugins/beta", Enabled: true},
		{ID: "claude-code:skill:solo", Name: "solo", Kind: model.KindSkill, Harness: "claude-code", Path: "/Users/ninebot/.claude/skills/solo/SKILL.md", Enabled: true},
	}
	m := NewAssetMatcherWithHome(assets, "/Users/ninebot")
	if got := m.MatchSkillName("beta:review"); len(got) != 0 {
		t.Fatalf("beta:review must not credit alpha/review/beta, got %v", got)
	}
	if got := m.MatchUserTriggers("$beta:review please"); len(got) != 0 {
		t.Fatalf("$beta:review must not credit alpha/review/beta, got %v", got)
	}
	if got := m.MatchSkillName("beta:nonexistent"); len(got) != 0 {
		t.Fatalf("beta:nonexistent must not credit beta plugin without skill match, got %v", got)
	}
	if got := m.MatchSkillName("alpha:review"); len(got) != 2 {
		t.Fatalf("alpha:review expected [review, alpha], got %v", got)
	}
	if got := m.MatchSkillName("beta:solo"); len(got) != 2 {
		t.Fatalf("unowned standalone solo with beta:solo expected [solo, beta], got %v", got)
	}

	// 2. <SYSTEM_MESSAGE> wrapping <USER_REQUEST> must return empty string.
	wrapped := "<SYSTEM_MESSAGE>Note: wrap in <USER_REQUEST>\n/review\n</USER_REQUEST></SYSTEM_MESSAGE>"
	if got := extractUserRequestBody(wrapped); got != "" {
		t.Fatalf("SYSTEM_MESSAGE wrapping USER_REQUEST must be ignored, got %q", got)
	}
	if got := extractUserRequestBody("<USER_REQUEST>\n/review\n</USER_REQUEST>\n<SYSTEM_MESSAGE>meta</SYSTEM_MESSAGE>"); strings.TrimSpace(got) != "/review" {
		t.Fatalf("real USER_REQUEST before SYSTEM_MESSAGE lost: %q", got)
	}

	// 3. Non-exec shell verbs, --flag=<path>, and wrapped destructive commands must not credit plugin/skill.
	skipCmds := []string{
		"grep foo /Users/ninebot/.claude/plugins/alpha/scripts/analyze.py",
		"echo /Users/ninebot/.claude/plugins/alpha/scripts/run.sh",
		"git diff /Users/ninebot/.claude/plugins/alpha/scripts/run.sh",
		"rg --exclude=/Users/ninebot/.claude/plugins/alpha/scripts/run.sh foo",
		"python3 --exclude=/Users/ninebot/.claude/plugins/alpha/scripts/run.sh app.py",
		"sudo rm -rf /Users/ninebot/.claude/plugins/alpha/skills/review/SKILL.md",
		"env FOO=1 rm -rf /Users/ninebot/.claude/plugins/alpha/scripts/run.sh",
		`powershell -Command "Remove-Item /Users/ninebot/.claude/plugins/alpha/scripts/run.ps1"`,
		`cmd /c del /Users/ninebot/.claude/plugins/alpha/scripts/run.bat`,
	}
	for _, cmd := range skipCmds {
		if got := m.MatchCommandAssetPaths(cmd); len(got) != 0 {
			t.Errorf("shell cmd %q falsely credited %v", cmd, got)
		}
	}
	// Wrapped execution must still match.
	if got := m.MatchCommandAssetPaths("sudo bash /Users/ninebot/.claude/plugins/alpha/scripts/run.sh"); len(got) != 1 || got[0] != "claude-code:plugin:alpha" {
		t.Fatalf("sudo bash plugin script expected [alpha], got %v", got)
	}

	// 4. Unversioned nested cache path returns plugin name (never "cache").
	if got := pluginNameFromPath("/Users/ninebot/.claude/plugins/cache/official/ponytail", false); got != "ponytail" {
		t.Fatalf("unversioned cache dir got %q, want ponytail", got)
	}
	if got := pluginNameFromPath("/Users/ninebot/.claude/plugins/cache/official/ponytail", true); got != "" {
		t.Fatalf("unversioned cache subpath=true got %q, want empty", got)
	}
	if got := pluginNameFromPath("/Users/ninebot/.claude/plugins/cache/mcp_config.json", true); got != "" {
		t.Fatalf("plugins/cache/mcp_config.json got %q, want empty", got)
	}

	// 5. bare $env:USERPROFILE expansion.
	if got := expandRawHomePath("$env:USERPROFILE", `C:\Users\bob`); got != `C:\Users\bob` {
		t.Fatalf("bare $env:USERPROFILE expansion got %q", got)
	}

	// 6. CODEX_HOME outside userHome must NOT leak into DiscoverTranscriptFiles.
	tempUserHome := t.TempDir()
	outsideCodexHome := t.TempDir()
	outsideSessions := filepath.Join(outsideCodexHome, "sessions", "2026", "12", "30")
	_ = os.MkdirAll(outsideSessions, 0o755)
	_ = os.WriteFile(filepath.Join(outsideSessions, "leak.jsonl"), []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"hi"}}`+"\n"), 0o644)
	t.Setenv("CODEX_HOME", outsideCodexHome)
	if files := DiscoverTranscriptFiles(tempUserHome); len(files) != 0 {
		t.Fatalf("DiscoverTranscriptFiles leaked outside CODEX_HOME: %+v", files)
	}
	// CODEX_HOME inside userHome is honored.
	insideCodexHome := filepath.Join(tempUserHome, "custom-codex")
	insideSessions := filepath.Join(insideCodexHome, "sessions", "2026", "12", "30")
	_ = os.MkdirAll(insideSessions, 0o755)
	_ = os.WriteFile(filepath.Join(insideSessions, "ok.jsonl"), []byte(`{"type":"event_msg","payload":{"type":"user_message","message":"hi"}}`+"\n"), 0o644)
	t.Setenv("CODEX_HOME", insideCodexHome)
	if files := DiscoverTranscriptFiles(tempUserHome); len(files) != 1 {
		t.Fatalf("expected 1 transcript inside scoped CODEX_HOME, got %+v", files)
	}
}

func TestSaveCacheLockedRefusesSchemaDowngrade(t *testing.T) {
	storeHome := t.TempDir()
	userHome := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(userHome, ".codex"))
	now := time.Date(2026, 12, 30, 13, 0, 0, 0, time.UTC)

	newerRaw := fmt.Sprintf(`{"schema_version":%d,"updated_at":"2026-12-30T12:59:00Z","cursors":{},"stats":{"keep":{"asset_id":"keep","call_count":42}}}`, CacheSchemaVersion+1)
	if err := os.WriteFile(CachePath(storeHome), []byte(newerRaw), 0o644); err != nil {
		t.Fatal(err)
	}

	// Direct saveCacheLocked must refuse to overwrite a newer schema_version.
	cacheMu.Lock()
	err := saveCacheLocked(storeHome, newEmptyCache())
	cacheMu.Unlock()
	if !errors.Is(err, errCacheSchemaNewer) {
		t.Fatalf("expected errCacheSchemaNewer, got %v", err)
	}
	afterDirect, rerr := os.ReadFile(CachePath(storeHome))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(afterDirect) != newerRaw {
		t.Fatalf("saveCacheLocked modified newer cache: got %s", string(afterDirect))
	}

	// RefreshSync must also leave the newer schema cache byte-for-byte untouched even with new transcript events.
	logDir := filepath.Join(userHome, ".gemini", "antigravity", "brain", "conv-newer", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(
		`{"type":"PLANNER_RESPONSE","created_at":"2026-12-30T12:59:30Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"go test ./...\""}}]}`+"\n",
	), 0o644)
	assets := []model.Asset{{ID: "local:runtime:go", Name: "Go", Kind: model.KindRuntime, Path: `/usr/local/go/bin/go`}}
	if _, _, err := RefreshSync(RefreshOptions{HomeDir: storeHome, UserHomeDir: userHome, Now: now}, assets); err != nil {
		t.Fatal(err)
	}
	afterRefresh, rerr := os.ReadFile(CachePath(storeHome))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if string(afterRefresh) != newerRaw {
		t.Fatalf("RefreshSync downgraded newer cache: got %s", string(afterRefresh))
	}

	// Corrupt JSON must still self-heal cleanly (overwrite allowed).
	if err := os.WriteFile(CachePath(storeHome), []byte(`{not-json`), 0o644); err != nil {
		t.Fatal(err)
	}
	cacheMu.Lock()
	err = saveCacheLocked(storeHome, newEmptyCache())
	cacheMu.Unlock()
	if err != nil {
		t.Fatalf("expected corrupt cache overwrite to succeed, got %v", err)
	}
	healed, err := LoadCached(storeHome)
	if err != nil || healed.SchemaVersion != CacheSchemaVersion {
		t.Fatalf("expected healed schema_version=%d, got %+v err=%v", CacheSchemaVersion, healed, err)
	}
}
