package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestRunAllMultiHarnessAndRedaction(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	scriptsDir := filepath.Join(t.TempDir(), "my-scripts")

	// Antigravity skill + plugin (.antigravity-plugin manifest) + MULTI-MCP with secret & numeric env
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "skills", "pdf-tool", "SKILL.md"),
		"---\r\nname: pdf-tool\r\ndescription: Extract text and tables from PDFs.\r\n---\r\n# PDF Tool\r\n")
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", "demo-plug", ".antigravity-plugin", "plugin.json"),
		`{"name":"demo-plug","displayName":"Demo Plugin","description":"Sample AGY plugin"}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"),
		`{"mcpServers":{"github":{"command":"npx","args":["-y","@mcp/github","--token=ghp_1234567890abcdef1234567890abcdef"],"env":{"GITHUB_TOKEN":"ghp_secret_value_should_never_appear","PORT":8080}},"sqlite":{"command":"sqlite-mcp","args":["db.sqlite"]}}}`)

	// Codex TOML with TWO MCP servers (regression test for P0 multi-MCP drop!) + global AGENTS.md
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeTestFile(t, filepath.Join(home, ".codex", "config.toml"),
		"[mcp_servers.rea]\ncommand = \"rea\"\n[mcp_servers.node_repl]\ncommand = \"npx\"\nargs = [\"-y\", \"@mcp/node\"]\n[mcp_servers.node_repl.env]\nOPENAI_API_KEY = \"sk-proj-supersecret1234567890\"\n")
	writeTestFile(t, filepath.Join(home, ".codex", "AGENTS.md"), "# Global Codex Rule\nUse KitAtlas.\n")

	// Claude Code CLAUDE.md & .mcp.json
	writeTestFile(t, filepath.Join(ws, "CLAUDE.md"), "# Project Rules\nAlways run tests before merging.\n")
	writeTestFile(t, filepath.Join(ws, ".mcp.json"),
		`{"mcpServers":{"postgres":{"command":"pg-mcp","args":["postgres://admin:topSecret99@localhost:5432/db"]}}}`)

	// Cursor .mdc alwaysApply rule
	writeTestFile(t, filepath.Join(ws, ".cursor", "rules", "style.mdc"),
		"---\ndescription: Code style guidelines\nalwaysApply: true\n---\nUse gofmt.\n")

	// User watched script directory with spaces in filename & lowercase batch rem comment
	writeTestFile(t, filepath.Join(scriptsDir, "compress video.py"),
		"#!/usr/bin/env python3\n# Compress MP4 videos with ffmpeg CRF 24\nprint('ok')\n")

	cfg := model.DefaultConfig()
	cfg.WatchDirs = []model.WatchDir{{Path: scriptsDir, Kind: model.KindScript, MaxDepth: 2}}
	// Disable system runtimes in isolated unit test for determinism.
	cfg.DisabledScanners = []string{"runtimes"}

	res, err := RunAll(context.Background(), Options{
		HomeDir:      home,
		WorkspaceDir: ws,
		Config:       cfg,
	}, DefaultScanners())
	if err != nil {
		t.Fatalf("RunAll error: %v", err)
	}

	// Verify multi-MCP regression: BOTH AGY MCPs (github + sqlite) AND BOTH Codex MCPs (rea + node_repl) must exist!
	foundIDs := make(map[string]model.Asset, len(res.Assets))
	for _, a := range res.Assets {
		foundIDs[a.ID] = a
	}
	for _, wantID := range []string{
		"antigravity:mcp:github",
		"antigravity:mcp:sqlite",
		"antigravity:plugin:demo-plug",
		"codex:mcp:rea",
		"codex:mcp:node_repl",
		"codex:rule:agents.md-global",
	} {
		if _, ok := foundIDs[wantID]; !ok {
			t.Fatalf("missing expected asset %q (found %d assets)", wantID, len(res.Assets))
		}
	}

	// Verify ZERO secrets leaked into any asset field.
	for _, a := range res.Assets {
		joined := a.Summary + " " + a.Usage + " " + a.Path + " " + strings.Join(a.EnvKeys, " ")
		for _, forbidden := range []string{"ghp_1234567890", "ghp_secret_value", "sk-proj-supersecret", "topSecret99"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("SECRET LEAKED in asset %s: %q", a.ID, joined)
			}
		}
	}

	// Verify script comment extraction and quoting for path with spaces.
	foundScript := false
	for _, a := range res.Assets {
		if a.Name == "compress video" && strings.Contains(a.Summary, "ffmpeg CRF 24") && strings.Contains(a.Usage, `"`) {
			foundScript = true
		}
	}
	if !foundScript {
		t.Fatalf("expected watchdirs scanner to extract script summary and quote spaces in usage")
	}
}

func TestRunAllDeterministicIDsOnSlugCollision(t *testing.T) {
	home := t.TempDir()
	// "my-mcp" and "my mcp" normalize to the exact same slug "my-mcp"; repeated runs must yield identical IDs.
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"),
		`{"mcpServers":{"my-mcp":{"command":"a"},"my mcp":{"command":"b"}}}`)

	cfg := model.DefaultConfig()
	cfg.DisabledScanners = []string{"runtimes", "watchdirs"}

	var baseline []string
	for run := 0; run < 15; run++ {
		res, err := RunAll(context.Background(), Options{HomeDir: home, Config: cfg}, DefaultScanners())
		if err != nil {
			t.Fatalf("RunAll run %d: %v", run, err)
		}
		var ids []string
		for _, a := range res.Assets {
			ids = append(ids, a.Name+"="+a.ID)
		}
		if run == 0 {
			baseline = ids
			continue
		}
		if strings.Join(ids, ",") != strings.Join(baseline, ",") {
			t.Fatalf("non-deterministic IDs on run %d: got %v, want %v", run, ids, baseline)
		}
	}
}

func TestScannersIgnoreHiddenTempDirsAndBackupFiles(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	watchDir := filepath.Join(t.TempDir(), "tools")

	// Valid skill + hidden staging dir with identical skill name (must be ignored!).
	writeTestFile(t, filepath.Join(home, ".agents", "skills", "pptx", "SKILL.md"), "---\nname: pptx\ndescription: real\n---\n")
	writeTestFile(t, filepath.Join(home, ".agents", "skills", ".kitatlas-skill-stage-999", "SKILL.md"), "---\nname: pptx\ndescription: ghost\n---\n")
	// Hidden plugin dir (must be ignored).
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", ".hidden-plug", "plugin.json"), `{"name":"ghost-plug"}`)
	// Hidden cursor rule file (must be ignored).
	writeTestFile(t, filepath.Join(ws, ".cursor", "rules", ".draft.mdc"), "---\ndescription: temp\n---\n")
	// Hidden & backup files inside watch dir (must be ignored).
	writeTestFile(t, filepath.Join(watchDir, "ok.ps1"), "# valid script\nWrite-Host hi\n")
	writeTestFile(t, filepath.Join(watchDir, ".hidden.ps1"), "# hidden script\n")
	writeTestFile(t, filepath.Join(watchDir, "ok.ps1.bak"), "# backup\n")
	writeTestFile(t, filepath.Join(watchDir, "app.exe.tmp"), "tmp")

	cfg := model.DefaultConfig()
	cfg.DisabledScanners = []string{"runtimes"}
	cfg.WatchDirs = []model.WatchDir{{Path: watchDir, Kind: model.KindScript, MaxDepth: 2}}

	res, err := RunAll(context.Background(), Options{HomeDir: home, WorkspaceDir: ws, Config: cfg}, DefaultScanners())
	if err != nil {
		t.Fatalf("RunAll failed: %v", err)
	}
	pptxCount := 0
	for _, a := range res.Assets {
		if a.Name == "pptx" {
			pptxCount++
			if strings.Contains(a.Path, ".kitatlas-skill-stage") {
				t.Fatalf("scanner must ignore hidden staging dir, got %s", a.Path)
			}
		}
		if strings.HasPrefix(a.Name, ".") || a.Name == "ghost-plug" {
			t.Fatalf("scanner leaked hidden/temp asset: %+v", a)
		}
	}
	if pptxCount != 1 {
		t.Fatalf("expected exactly 1 pptx skill (zero ghost duplicates), got %d", pptxCount)
	}
}

func TestAntigravityMCPSchemaMeasurementNoFake1800(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(home, ".gemini", "antigravity"))

	// Global MCP config: chrome-devtools (cached locally) + node_repl (no local schema cache).
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"), `{
  "mcpServers": {
    "chrome-devtools": {"command": "npx", "args": ["-y", "chrome-devtools-mcp"]},
    "node_repl": {"command": "npx", "args": ["-y", "node-repl-mcp"]}
  }
}`)
	// Plugin-bundled MCP: kitatlas plugin -> kitatlas_kitatlas cached dir.
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", "kitatlas", "plugin.json"), `{"name":"kitatlas","displayName":"KitAtlas"}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", "kitatlas", "mcp_config.json"), `{
  "mcpServers": {
    "kitatlas": {"command": "kitatlas", "args": ["mcp", "--ui-only"]}
  }
}`)

	// Seed real Antigravity local MCP schema cache files.
	writeTestFile(t, filepath.Join(home, ".gemini", "antigravity", "mcp", "chrome_devtools", "click.json"), `{"name":"click","description":"Clicks on the provided element","parameters":{"type":"object","properties":{"uid":{"type":"string"}}}}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "antigravity", "mcp", "chrome_devtools", "navigate_page.json"), `{"name":"navigate_page","description":"Navigates the selected page to a URL","parameters":{"type":"object","properties":{"url":{"type":"string"}}}}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "antigravity", "mcp", "kitatlas_kitatlas", "kitatlas_dashboard.json"), `{"name":"kitatlas_dashboard","description":"Open dashboard","parameters":{"type":"object","properties":{}}}`)

	cfg := model.DefaultConfig()
	cfg.DisabledScanners = []string{"runtimes", "claude-code", "codex", "cursor", "watch-dirs"}
	res, err := RunAll(context.Background(), Options{HomeDir: home, Config: cfg}, DefaultScanners())
	if err != nil {
		t.Fatalf("RunAll failed: %v", err)
	}

	byName := make(map[string]model.Asset)
	for _, a := range res.Assets {
		if a.Kind == model.KindMCP {
			byName[a.Name] = a
		}
	}

	cd, ok := byName["chrome-devtools"]
	if !ok {
		t.Fatalf("missing chrome-devtools MCP asset")
	}
	if cd.ToolCount != 2 || cd.TokenSource != "measured_lazy" || cd.EstimatedTokens <= 0 || cd.SchemaTokens <= cd.EstimatedTokens {
		t.Fatalf("unexpected chrome-devtools measurement: %+v", cd)
	}
	if cd.EstimatedTokens == 1800 {
		t.Fatalf("chrome-devtools must not use hardcoded 1800 baseline")
	}

	ka, ok := byName["kitatlas"]
	if !ok {
		t.Fatalf("missing plugin-bundled kitatlas MCP asset")
	}
	if ka.ToolCount != 1 || ka.TokenSource != "measured_lazy" || ka.EstimatedTokens <= 0 {
		t.Fatalf("expected plugin-prefixed schema measurement for kitatlas, got %+v", ka)
	}

	nr, ok := byName["node_repl"]
	if !ok {
		t.Fatalf("missing node_repl MCP asset")
	}
	if nr.EstimatedTokens != 0 || nr.ToolCount != 0 || nr.TokenSource != "unmeasured" {
		t.Fatalf("uncached MCP must report 0 tokens + unmeasured (never 1800), got %+v", nr)
	}
	if !strings.Contains(cd.Notes, "共提供 2 个工具") || !strings.Contains(cd.Notes, "click") {
		t.Fatalf("expected MCP tool capability summary in Notes, got %q", cd.Notes)
	}
	if cd.Usage == "" {
		t.Fatalf("expected MCP to preserve real launch command in Usage")
	}
}

func TestScannerExtractsCleanNotesForSkillPluginAndClearsDummyUsage(t *testing.T) {
	home := t.TempDir()
	// 1. Skill with rich frontmatter description (>140 chars) + noisy markdown body.
	longDesc := "Use this skill whenever working with PowerPoint decks, pitch slides, layouts, speaker notes, or templates. Supports creating new decks, editing unpacked XML, and validating output."
	writeTestFile(t, filepath.Join(home, ".agents", "skills", "pptx", "SKILL.md"), "---\nname: pptx\ndescription: \""+longDesc+"\"\n---\n\n# PPTX\n\n| Col | Val |\n|---|---|\n| a | b |\n")

	// 2. Plugin with description + suggestedPrompts.
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", "power", "plugin.json"), `{
  "name": "power",
  "displayName": "Power Helper",
  "description": "Session branching and telemetry dashboard for Antigravity.",
  "suggestedPrompts": ["Branch this session", "Inspect token speed"]
}`)

	// 3. Rule file.
	writeTestFile(t, filepath.Join(home, ".gemini", "GEMINI.md"), "# Core Rules\n\nAlways install developer runtimes on drive D or E instead of C.\n")

	cfg := model.DefaultConfig()
	cfg.DisabledScanners = []string{"runtimes", "claude-code", "codex", "cursor", "watch-dirs"}
	res, err := RunAll(context.Background(), Options{HomeDir: home, Config: cfg}, DefaultScanners())
	if err != nil {
		t.Fatalf("RunAll failed: %v", err)
	}

	byID := make(map[string]model.Asset)
	for _, a := range res.Assets {
		byID[a.ID] = a
	}

	sk := byID["antigravity:skill:pptx"]
	if sk.Usage != "" {
		t.Fatalf("skill Usage must be empty (no dummy Read SKILL.md path), got %q", sk.Usage)
	}
	if !strings.Contains(sk.Notes, "validating output") {
		t.Fatalf("skill Notes must preserve untruncated description, got %q", sk.Notes)
	}

	pl := byID["antigravity:plugin:power"]
	if pl.Usage != "" {
		t.Fatalf("plugin Usage must be empty (no dummy Plugin folder path), got %q", pl.Usage)
	}
	if !strings.Contains(pl.Notes, "Session branching") || !strings.Contains(pl.Notes, "典型用法：Branch this session") {
		t.Fatalf("plugin Notes missing description or suggestedPrompts: %q", pl.Notes)
	}

	rl := byID["antigravity:rule:gemini.md-global"]
	if rl.Usage != "" {
		t.Fatalf("rule Usage must be empty (no dummy Auto-loaded path), got %q", rl.Usage)
	}
	if !strings.Contains(rl.Notes, "Always install developer runtimes") {
		t.Fatalf("rule Notes missing extracted prose: %q", rl.Notes)
	}
}

func TestWatchDirsScannerDiscoversMacAppBundleWithoutRecursing(t *testing.T) {
	watchDir := t.TempDir()
	// Simulate a macOS .app bundle with nested helper scripts/binaries inside Contents/.
	writeTestFile(t, filepath.Join(watchDir, "Raycast.app", "Contents", "Info.plist"), "<plist/>")
	writeTestFile(t, filepath.Join(watchDir, "Raycast.app", "Contents", "Resources", "helper.sh"), "#!/bin/sh\necho hi\n")

	cfg := model.DefaultConfig()
	cfg.DisabledScanners = []string{"antigravity", "claude-code", "codex", "cursor", "runtimes"}
	cfg.WatchDirs = []model.WatchDir{{Path: watchDir, Kind: model.KindApp, MaxDepth: 2}}

	res, err := RunAll(context.Background(), Options{HomeDir: t.TempDir(), Config: cfg}, DefaultScanners())
	if err != nil {
		t.Fatalf("RunAll failed: %v", err)
	}
	if len(res.Assets) != 1 {
		t.Fatalf("expected exactly 1 Raycast.app asset (without recursing into Contents), got %d: %+v", len(res.Assets), res.Assets)
	}
	if res.Assets[0].Name != "Raycast" || res.Assets[0].Kind != model.KindApp || !strings.HasPrefix(res.Assets[0].Usage, "open ") {
		t.Fatalf("unexpected macOS .app asset: %+v", res.Assets[0])
	}
}

func TestWindowsStorePythonStubDetection(t *testing.T) {
	base := t.TempDir()
	winApps := filepath.Join(base, "Microsoft", "WindowsApps")
	if err := os.MkdirAll(winApps, 0o755); err != nil {
		t.Fatal(err)
	}
	stubPath := filepath.Join(winApps, "python.exe")
	if err := os.WriteFile(stubPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !isWindowsStorePythonStub(stubPath) {
		t.Fatalf("expected 0-byte WindowsApps\\python.exe without Store package dir to be detected as stub")
	}

	// Non-WindowsApps real python.exe must never be treated as a stub.
	realDir := filepath.Join(base, "Python312")
	writeTestFile(t, filepath.Join(realDir, "python.exe"), "mz")
	if isWindowsStorePythonStub(filepath.Join(realDir, "python.exe")) {
		t.Fatalf("regular python.exe outside WindowsApps must not be treated as a stub")
	}

	// Installing a real Store Python package dir alongside WindowsApps\python.exe clears the stub flag.
	if err := os.MkdirAll(filepath.Join(winApps, "PythonSoftwareFoundation.Python.3.12_qbz5n2kfra8p0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if isWindowsStorePythonStub(stubPath) {
		t.Fatalf("WindowsApps\\python.exe with real PythonSoftwareFoundation.Python.* dir must not be treated as stub")
	}
}
