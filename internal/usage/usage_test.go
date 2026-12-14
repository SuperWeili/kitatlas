package usage

import (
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
