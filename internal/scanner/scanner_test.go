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
