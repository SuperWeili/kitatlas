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

	// Antigravity skill + plugin + MCP with secret
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "skills", "pdf-tool", "SKILL.md"),
		"---\nname: pdf-tool\ndescription: Extract text and tables from PDFs.\n---\n# PDF Tool\n")
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "plugins", "demo-plug", "plugin.json"),
		`{"name":"demo-plug","displayName":"Demo Plugin","description":"Sample AGY plugin"}`)
	writeTestFile(t, filepath.Join(home, ".gemini", "config", "mcp_config.json"),
		`{"mcpServers":{"github":{"command":"npx","args":["-y","@mcp/github","--token=ghp_1234567890abcdef1234567890abcdef"],"env":{"GITHUB_TOKEN":"ghp_secret_value_should_never_appear"}}}}`)

	// Codex TOML MCP with secret
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	writeTestFile(t, filepath.Join(home, ".codex", "config.toml"),
		"[mcp_servers.github]\ncommand = \"npx\"\nargs = [\"-y\", \"@mcp/github\"]\n[mcp_servers.github.env]\nOPENAI_API_KEY = \"sk-proj-supersecret1234567890\"\n")

	// Claude Code CLAUDE.md & .mcp.json
	writeTestFile(t, filepath.Join(ws, "CLAUDE.md"), "# Project Rules\nAlways run tests before merging.\n")
	writeTestFile(t, filepath.Join(ws, ".mcp.json"),
		`{"mcpServers":{"postgres":{"command":"pg-mcp","args":["postgres://admin:topSecret99@localhost:5432/db"]}}}`)

	// Cursor .mdc alwaysApply rule
	writeTestFile(t, filepath.Join(ws, ".cursor", "rules", "style.mdc"),
		"---\ndescription: Code style guidelines\nalwaysApply: true\n---\nUse gofmt.\n")

	// User watched script directory
	writeTestFile(t, filepath.Join(scriptsDir, "compress-video.py"),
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
	if len(res.Assets) < 7 {
		t.Fatalf("expected >= 7 assets across 4 harnesses + watchdirs, got %d: %+v", len(res.Assets), res.Assets)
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

	// Verify script comment extraction worked.
	foundScript := false
	for _, a := range res.Assets {
		if a.Name == "compress-video" && strings.Contains(a.Summary, "ffmpeg CRF 24") {
			foundScript = true
		}
	}
	if !foundScript {
		t.Fatalf("expected watchdirs scanner to extract script summary")
	}
}
