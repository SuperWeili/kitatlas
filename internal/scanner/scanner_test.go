package scanner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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

func TestPluginBundledMCPPreservesExtPlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", filepath.Join(home, ".gemini", "antigravity"))

	writeTestFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"), `{
  "mcpServers": {
    "standalone": {"command": "npx", "args": ["-y", "standalone-mcp"]}
  }
}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", "agy-fast", "plugin.json"), `{"name":"agy-fast","displayName":"AGY Fast"}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", "agy-fast", "mcp_config.json"), `{
  "mcpServers": {
    "fast": {"command": "agy-fast-mcp", "args": []}
  }
}`)

	cfg := model.DefaultConfig()
	cfg.DisabledScanners = []string{"runtimes", "claude-code", "codex", "cursor", "watch-dirs"}
	res, err := RunAll(context.Background(), Options{HomeDir: home, Config: cfg}, DefaultScanners())
	if err != nil {
		t.Fatalf("RunAll failed: %v", err)
	}

	byID := make(map[string]model.Asset, len(res.Assets))
	for _, a := range res.Assets {
		byID[a.ID] = a
	}
	fast, ok := byID["antigravity:mcp:fast"]
	if !ok {
		t.Fatalf("missing plugin-bundled MCP asset antigravity:mcp:fast")
	}
	if got, ok := fast.Ext["plugin"].(string); !ok || got != "agy-fast" {
		t.Fatalf("expected Ext[\"plugin\"]=\"agy-fast\", got %#v", fast.Ext)
	}
	standalone, ok := byID["antigravity:mcp:standalone"]
	if !ok {
		t.Fatalf("missing standalone MCP asset antigravity:mcp:standalone")
	}
	if standalone.Ext != nil {
		t.Fatalf("expected standalone MCP Ext to be nil, got %#v", standalone.Ext)
	}
}

func isSymlinkPrivilegeErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return os.IsPermission(err) || strings.Contains(msg, "required privilege") || strings.Contains(msg, "operation not permitted")
}

func TestScanSkillDirFollowsSymlinksSafely(t *testing.T) {
	base := t.TempDir()
	skillsDir := filepath.Join(base, ".agents", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Target inside a hidden store directory (mimics npx skills add -g linking into ~/.agents/...)
	linkedTarget := filepath.Join(base, ".store", "linked-skill")
	writeTestFile(t, filepath.Join(linkedTarget, "SKILL.md"), "---\nname: linked-skill\ndescription: Installed via symlink\n---\n")

	// Real skill directory with a duplicate symlink pointing to it (real dir should win).
	realSkill := filepath.Join(skillsDir, "real-skill")
	writeTestFile(t, filepath.Join(realSkill, "SKILL.md"), "---\nname: real-skill\ndescription: Real directory\n---\n")

	// Regular file target (symlink to file must be ignored).
	regularFile := filepath.Join(base, "notes.txt")
	writeTestFile(t, regularFile, "not a directory")

	// Create first symlink to check OS symlink capability cleanly.
	if err := os.Symlink(linkedTarget, filepath.Join(skillsDir, "linked-skill")); err != nil {
		if isSymlinkPrivilegeErr(err) {
			t.Skipf("skipping symlink test (OS denied symlink privilege): %v", err)
		}
		t.Fatalf("symlink linked-skill: %v", err)
	}
	mustSymlink := func(oldname, newname string) {
		t.Helper()
		if err := os.Symlink(oldname, newname); err != nil {
			t.Fatalf("symlink %s -> %s: %v", newname, oldname, err)
		}
	}

	mustSymlink(realSkill, filepath.Join(skillsDir, "a-dup-link"))
	mustSymlink(regularFile, filepath.Join(skillsDir, "file-link"))
	mustSymlink(filepath.Join(base, "does-not-exist"), filepath.Join(skillsDir, "broken-link"))
	mustSymlink(skillsDir, filepath.Join(skillsDir, "self-loop"))
	mustSymlink(base, filepath.Join(skillsDir, "parent-loop"))
	loopA := filepath.Join(skillsDir, "loop-a")
	loopB := filepath.Join(skillsDir, "loop-b")
	mustSymlink(loopB, loopA)
	mustSymlink(loopA, loopB)

	assets := scanSkillDir(skillsDir, "antigravity", "global", nil)
	byName := make(map[string][]model.Asset)
	for _, a := range assets {
		byName[a.Name] = append(byName[a.Name], a)
	}
	if len(assets) != 2 {
		t.Fatalf("expected exactly 2 skills (linked-skill + real-skill), got %d: %+v", len(assets), assets)
	}
	if len(byName["linked-skill"]) != 1 || byName["linked-skill"][0].Path != filepath.Join(skillsDir, "linked-skill", "SKILL.md") {
		t.Fatalf("unexpected linked-skill asset: %+v", byName["linked-skill"])
	}
	if len(byName["real-skill"]) != 1 || byName["real-skill"][0].Path != filepath.Join(realSkill, "SKILL.md") {
		t.Fatalf("expected real directory path to win over a-dup-link, got %+v", byName["real-skill"])
	}
}

func TestScanSkillDirFollowsWindowsJunctionsSafely(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction test")
	}
	base := t.TempDir()
	skillsDir := filepath.Join(base, ".agents", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mkJunction := func(link, target string) {
		t.Helper()
		cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J %s %s: %v (%s)", link, target, err, strings.TrimSpace(string(out)))
		}
	}

	linkedTarget := filepath.Join(base, ".store", "junction-skill")
	writeTestFile(t, filepath.Join(linkedTarget, "SKILL.md"), "---\nname: junction-skill\ndescription: Installed via junction\n---\n")
	realSkill := filepath.Join(skillsDir, "real-skill")
	writeTestFile(t, filepath.Join(realSkill, "SKILL.md"), "---\nname: real-skill\ndescription: Real directory\n---\n")
	goneTarget := filepath.Join(base, "temp-target")
	if err := os.MkdirAll(goneTarget, 0o755); err != nil {
		t.Fatal(err)
	}

	mkJunction(filepath.Join(skillsDir, "junction-skill"), linkedTarget)
	mkJunction(filepath.Join(skillsDir, "a-dup-junction"), realSkill)
	mkJunction(filepath.Join(skillsDir, "broken-junction"), goneTarget)
	if err := os.Remove(goneTarget); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(skillsDir, "SKILL.md"), "---\nname: self-loop-bait\ndescription: Must be blocked\n---\n")
	writeTestFile(t, filepath.Join(base, "SKILL.md"), "---\nname: parent-loop-bait\ndescription: Must be blocked\n---\n")
	mkJunction(filepath.Join(skillsDir, "self-loop"), skillsDir)
	mkJunction(filepath.Join(skillsDir, "parent-loop"), base)

	assets := scanSkillDir(skillsDir, "antigravity", "global", nil)
	if len(assets) != 2 {
		t.Fatalf("expected exactly 2 skills via junctions (junction-skill + real-skill), got %d: %+v", len(assets), assets)
	}
	byName := make(map[string]model.Asset, len(assets))
	for _, a := range assets {
		byName[a.Name] = a
	}
	if a, ok := byName["junction-skill"]; !ok || a.Path != filepath.Join(skillsDir, "junction-skill", "SKILL.md") {
		t.Fatalf("unexpected junction-skill asset: %+v", a)
	}
	if a, ok := byName["real-skill"]; !ok || a.Path != filepath.Join(realSkill, "SKILL.md") {
		t.Fatalf("expected real directory path to win over a-dup-junction, got %+v", a)
	}
}

func TestNestedPluginCacheDiscoveryAndBundledSkills(t *testing.T) {
	home := t.TempDir()
	kitHome := filepath.Join(home, ".kitatlas")
	t.Setenv("KITATLAS_HOME", kitHome)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))

	// 1. Claude nested cache with multiple versions: 1.2.0, 1.10.0 (must win), and manifest-less 2.0.0.
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "review-kit", "1.2.0", ".claude-plugin", "plugin.json"),
		`{"name":"review-kit","description":"Old version"}`)
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "review-kit", "1.2.0", "skills", "old-skill", "SKILL.md"),
		"---\nname: old-skill\ndescription: From old version\n---\n")
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "review-kit", "1.10.0", ".claude-plugin", "plugin.json"),
		`{"name":"review-kit","description":"Latest semver version"}`)
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "review-kit", "1.10.0", "skills", "review-skill", "SKILL.md"),
		"---\nname: review-skill\ndescription: Bundled review skill\n---\n")
	if err := os.MkdirAll(filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "review-kit", "2.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 2. Claude nested plugin with empty manifest name must use <plugin> dir name, NOT version dir name.
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "unnamed-plug", "0.3.1", "plugin.json"),
		`{"description":"Plugin without explicit name"}`)

	// 3. Direct Claude plugin shadows nested cache plugin with identical name (zero duplicates).
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "direct-plug", ".claude-plugin", "plugin.json"),
		`{"name":"direct-plug","description":"Direct override"}`)
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "direct-plug", "1.0.0", ".claude-plugin", "plugin.json"),
		`{"name":"direct-plug","description":"Cached shadow"}`)

	// 4. Non-semver cache versions pick deterministically by manifest modTime.
	oldHashManifest := filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "hash-plug", "aaa1111", "plugin.json")
	newHashManifest := filepath.Join(home, ".claude", "plugins", "cache", "demo-mkt", "hash-plug", "bbb2222", "plugin.json")
	writeTestFile(t, oldHashManifest, `{"name":"hash-plug","description":"Older hash"}`)
	writeTestFile(t, newHashManifest, `{"name":"hash-plug","description":"Newer hash"}`)
	oldTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	newTime := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(oldHashManifest, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newHashManifest, newTime, newTime); err != nil {
		t.Fatal(err)
	}

	// 5. Excluded dirs: marketplaces/, tmp/, backups/, and $KITATLAS_HOME/{tmp,backups}.
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "marketplaces", "demo-mkt", "catalog-only", ".claude-plugin", "plugin.json"),
		`{"name":"catalog-only","description":"Should not be scanned"}`)
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "tmp", "stage-plug", "plugin.json"),
		`{"name":"stage-plug","description":"Should not be scanned"}`)
	writeTestFile(t, filepath.Join(home, ".claude", "plugins", "backups", "bak-plug", "plugin.json"),
		`{"name":"bak-plug","description":"Should not be scanned"}`)
	writeTestFile(t, filepath.Join(kitHome, "tmp", "tmp-plug", "plugin.json"),
		`{"name":"tmp-plug","description":"Should not be scanned"}`)
	writeTestFile(t, filepath.Join(kitHome, "backups", "old-bak", "plugin.json"),
		`{"name":"old-bak","description":"Should not be scanned"}`)

	// 6. Codex nested plugin cache with bundled skill disabled via config.toml.
	codexSkillPath := filepath.Join(home, ".codex", "plugins", "cache", "openai-curated", "github", "0.5.0", "skills", "gh-pr", "SKILL.md")
	writeTestFile(t, filepath.Join(home, ".codex", "plugins", "cache", "openai-curated", "github", "0.5.0", ".codex-plugin", "plugin.json"),
		`{"name":"github","description":"Codex GitHub plugin"}`)
	writeTestFile(t, codexSkillPath, "---\nname: gh-pr\ndescription: Manage GitHub PRs\n---\n")
	writeTestFile(t, filepath.Join(home, ".codex", "config.toml"),
		"[[skills.config]]\npath = \""+filepath.ToSlash(codexSkillPath)+"\"\nenabled = false\n")

	cfg := model.DefaultConfig()
	cfg.DisabledScanners = []string{"antigravity", "cursor", "runtimes", "watch-dirs"}
	res, err := RunAll(context.Background(), Options{HomeDir: home, Config: cfg}, DefaultScanners())
	if err != nil {
		t.Fatalf("RunAll failed: %v", err)
	}

	byID := make(map[string]model.Asset, len(res.Assets))
	counts := make(map[string]int, len(res.Assets))
	for _, a := range res.Assets {
		byID[a.ID] = a
		counts[a.ID]++
	}

	for _, want := range []string{
		"claude-code:plugin:review-kit",
		"claude-code:skill:review-skill",
		"claude-code:plugin:unnamed-plug",
		"claude-code:plugin:direct-plug",
		"claude-code:plugin:hash-plug",
		"codex:plugin:github",
		"codex:skill:gh-pr",
	} {
		if counts[want] != 1 {
			t.Fatalf("expected exactly 1 asset %q, got %d (all: %+v)", want, counts[want], res.Assets)
		}
	}

	if rk := byID["claude-code:plugin:review-kit"]; !strings.Contains(rk.Path, filepath.Join("review-kit", "1.10.0")) {
		t.Fatalf("expected semver 1.10.0 to win over 1.2.0 and manifest-less 2.0.0, got %s", rk.Path)
	}
	if _, ok := byID["claude-code:skill:old-skill"]; ok {
		t.Fatalf("did not expect bundled skill from superseded version 1.2.0")
	}
	if dp := byID["claude-code:plugin:direct-plug"]; dp.Summary != "Direct override" {
		t.Fatalf("expected direct plugin to shadow cache plugin, got %+v", dp)
	}
	if hp := byID["claude-code:plugin:hash-plug"]; hp.Summary != "Newer hash" {
		t.Fatalf("expected newer non-semver cached plugin to win, got %+v", hp)
	}
	if ghSkill := byID["codex:skill:gh-pr"]; ghSkill.Enabled {
		t.Fatalf("expected Codex config.toml disabled flag to apply to bundled plugin skill, got %+v", ghSkill)
	}
	if got := scanPluginDir(filepath.Join(kitHome, "tmp"), home, "claude-code", "global", []string{"plugin.json"}, nil); len(got) != 0 {
		t.Fatalf("expected $KITATLAS_HOME/tmp to be excluded, got %+v", got)
	}
	if got := scanPluginDir(filepath.Join(kitHome, "backups"), home, "claude-code", "global", []string{"plugin.json"}, nil); len(got) != 0 {
		t.Fatalf("expected $KITATLAS_HOME/backups to be excluded, got %+v", got)
	}
	for _, forbidden := range []string{
		"claude-code:plugin:catalog-only",
		"claude-code:plugin:stage-plug",
		"claude-code:plugin:bak-plug",
		"claude-code:plugin:tmp-plug",
		"claude-code:plugin:old-bak",
		"claude-code:plugin:0.3.1",
	} {
		if _, ok := byID[forbidden]; ok {
			t.Fatalf("scanner leaked excluded or misnamed asset %q", forbidden)
		}
	}
}
