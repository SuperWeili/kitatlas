package adapter

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAllAdaptersDryRunIdempotencyAndLosslessUnplug(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))

	// Seed pre-existing user files to prove ZERO destructive overwrite.
	existingCodexAgents := "# My Custom Codex Rules\nDo not delete me.\n"
	existingCodexHooks := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo user-hook"}]}]}}`
	existingClaudeMD := "# My Global Claude Rules\nKeep intact.\n"
	existingClaudeSettings := `{"theme":"dark","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo claude-user-hook"}]}]}}`
	existingCursorMCP := `{"mcpServers":{"user-db":{"command":"sqlite-mcp"}}}`

	mustWrite(t, filepath.Join(home, ".codex", "AGENTS.md"), existingCodexAgents)
	mustWrite(t, filepath.Join(home, ".codex", "hooks.json"), existingCodexHooks)
	mustWrite(t, filepath.Join(home, ".claude", "CLAUDE.md"), existingClaudeMD)
	mustWrite(t, filepath.Join(home, ".claude", "settings.json"), existingClaudeSettings)
	mustWrite(t, filepath.Join(home, ".cursor", "mcp.json"), existingCursorMCP)

	opts := PlugOptions{
		HomeDir:    home,
		BinaryPath: `D:\gopath\bin\kitatlas.exe`,
		StoreHome:  `D:\DevHub\kitatlas`,
		Version:    "0.2.0",
		WithMCP:    true,
	}

	// 1. Dry-run MUST NOT create Antigravity plugin dir or modify any file.
	dryOpts := opts
	dryOpts.DryRun = true
	for _, ad := range All() {
		acts, err := ad.Plug(dryOpts)
		if err != nil || len(acts) == 0 {
			t.Fatalf("dry-run %s failed: acts=%v err=%v", ad.ID(), acts, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "plugins", "kitatlas")); !os.IsNotExist(err) {
		t.Fatal("dry-run unexpectedly created antigravity plugin directory")
	}

	// 2. Real Plug twice (verify idempotency + backup creation + user preservation).
	for pass := 0; pass < 2; pass++ {
		for _, ad := range All() {
			if _, err := ad.Plug(opts); err != nil {
				t.Fatalf("plug pass %d (%s): %v", pass, ad.ID(), err)
			}
		}
	}

	// Verify Antigravity hooks.json & rules/AGENTS.md line 2 pin binary + --home (P0-2 regression).
	agyHooks := mustRead(t, filepath.Join(home, ".gemini", "config", "plugins", "kitatlas", "hooks.json"))
	if !strings.Contains(agyHooks, "kitatlas.exe") || !strings.Contains(agyHooks, `D:\\DevHub\\kitatlas`) {
		t.Fatalf("expected pinned binary and store home in AGY hooks.json, got:\n%s", agyHooks)
	}
	agyRules := mustRead(t, filepath.Join(home, ".gemini", "config", "plugins", "kitatlas", "rules", "AGENTS.md"))
	if !strings.Contains(agyRules, `add --home D:\DevHub\kitatlas`) {
		t.Fatalf("expected RuleMarkdown line 2 to pin --home on add, got:\n%s", agyRules)
	}

	// Verify Antigravity plugin.json has logo + suggestedPrompts, logo.svg exists, and MCP App config is generated.
	agyManifest := mustRead(t, filepath.Join(home, ".gemini", "config", "plugins", "kitatlas", "plugin.json"))
	if !strings.Contains(agyManifest, `"logo": "assets/logo.svg"`) || !strings.Contains(agyManifest, `"suggestedPrompts"`) {
		t.Fatalf("expected logo and suggestedPrompts in AGY plugin.json:\n%s", agyManifest)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "plugins", "kitatlas", "assets", "logo.svg")); err != nil {
		t.Fatalf("expected AGY assets/logo.svg: %v", err)
	}
	agyMCPPath := filepath.Join(home, ".gemini", "config", "plugins", "kitatlas", "mcp_config.json")
	agyMCP := mustRead(t, agyMCPPath)
	if !strings.Contains(agyMCP, `"mcp"`) || !strings.Contains(agyMCP, `D:\\DevHub\\kitatlas`) {
		t.Fatalf("unexpected AGY mcp_config.json:\n%s", agyMCP)
	}

	// Verify default global plug (WithMCP=false) registers --ui-only MCP App and cleans legacy sidecars/.
	uiOnlyOpts := opts
	uiOnlyOpts.WithMCP = false
	if _, err := (antigravityAdapter{}).Plug(uiOnlyOpts); err != nil {
		t.Fatalf("plug default ui-only: %v", err)
	}
	agyMCPUIOnly := mustRead(t, agyMCPPath)
	if !strings.Contains(agyMCPUIOnly, `"--ui-only"`) {
		t.Fatalf("expected --ui-only in default AGY mcp_config.json:\n%s", agyMCPUIOnly)
	}

	// Verify --no-sidecar without --with-mcp removes mcp_config.json cleanly while preserving plugin.
	noScOpts := uiOnlyOpts
	noScOpts.NoSidecar = true
	if _, err := (antigravityAdapter{}).Plug(noScOpts); err != nil {
		t.Fatalf("plug --no-sidecar: %v", err)
	}
	if _, err := os.Stat(agyMCPPath); !os.IsNotExist(err) {
		t.Fatal("expected mcp_config.json removed when NoSidecar=true and WithMCP=false")
	}
	// Re-enable full plug so unplug step verifies full directory cleanup.
	if _, err := (antigravityAdapter{}).Plug(opts); err != nil {
		t.Fatalf("re-plug antigravity: %v", err)
	}

	// Verify Claude single SKILL.md (no duplicate in plugins/) and settings.json non-destructive merge.
	if _, err := os.Stat(filepath.Join(home, ".claude", "plugins", "kitatlas", "skills", "kitatlas", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatal("Claude adapter must NOT write a duplicate SKILL.md inside plugins/kitatlas/skills/")
	}
	claudeSettings := mustRead(t, filepath.Join(home, ".claude", "settings.json"))
	if !strings.Contains(claudeSettings, `"theme": "dark"`) || !strings.Contains(claudeSettings, "echo claude-user-hook") || strings.Count(claudeSettings, "claude-code post-tool") != 1 {
		t.Fatalf("unexpected Claude settings.json:\n%s", claudeSettings)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json.kitatlas.bak")); err != nil {
		t.Fatal("expected .kitatlas.bak for Claude settings.json")
	}

	// Verify Codex AGENTS.md kept user text + added exactly ONE KitAtlas marker block + created .bak.
	codexAgents := mustRead(t, filepath.Join(home, ".codex", "AGENTS.md"))
	if !strings.Contains(codexAgents, "Do not delete me.") || strings.Count(codexAgents, mdStartMarker) != 1 {
		t.Fatalf("unexpected Codex AGENTS.md after 2 passes:\n%s", codexAgents)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "AGENTS.md.kitatlas.bak")); err != nil {
		t.Fatalf("expected .kitatlas.bak for Codex AGENTS.md")
	}

	// Verify Codex hooks kept user-hook.
	codexHooks := mustRead(t, filepath.Join(home, ".codex", "hooks.json"))
	if !strings.Contains(codexHooks, "echo user-hook") || strings.Count(codexHooks, "codex post-tool") != 1 {
		t.Fatalf("unexpected Codex hooks.json:\n%s", codexHooks)
	}

	// Verify Cursor mcp.json preserved user-db alongside kitatlas.
	cursorMCP := mustRead(t, filepath.Join(home, ".cursor", "mcp.json"))
	if !strings.Contains(cursorMCP, "user-db") || !strings.Contains(cursorMCP, "kitatlas") {
		t.Fatalf("unexpected Cursor mcp.json:\n%s", cursorMCP)
	}

	// 3. Unplug all and confirm 100% clean removal + user content intact.
	for _, ad := range All() {
		if _, err := ad.Unplug(opts); err != nil {
			t.Fatalf("unplug (%s): %v", ad.ID(), err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "plugins", "kitatlas")); !os.IsNotExist(err) {
		t.Fatal("antigravity plugin dir should be removed after unplug")
	}
	if got := mustRead(t, filepath.Join(home, ".codex", "AGENTS.md")); strings.TrimSpace(got) != strings.TrimSpace(existingCodexAgents) {
		t.Fatalf("Codex AGENTS.md not cleanly restored:\n%q", got)
	}
	if got := mustRead(t, filepath.Join(home, ".claude", "CLAUDE.md")); strings.TrimSpace(got) != strings.TrimSpace(existingClaudeMD) {
		t.Fatalf("Claude CLAUDE.md not cleanly restored:\n%q", got)
	}
	if got := mustRead(t, filepath.Join(home, ".claude", "settings.json")); !strings.Contains(got, `"theme": "dark"`) || !strings.Contains(got, "echo claude-user-hook") || strings.Contains(got, "kitatlas") {
		t.Fatalf("Claude settings.json not cleanly restored:\n%s", got)
	}
	if got := mustRead(t, filepath.Join(home, ".cursor", "mcp.json")); !strings.Contains(got, "user-db") || strings.Contains(got, "kitatlas") {
		t.Fatalf("Cursor mcp.json not cleanly restored:\n%s", got)
	}

	// 4. Workspace Cursor .mdc plug + unplug, and Workspace Antigravity skips MCP App.
	wsOpts := PlugOptions{HomeDir: home, WorkspaceDir: ws, BinaryPath: "kitatlas"}
	if _, err := (antigravityAdapter{}).Plug(wsOpts); err != nil {
		t.Fatalf("workspace antigravity plug: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, ".agents", "plugins", "kitatlas", "mcp_config.json")); !os.IsNotExist(err) {
		t.Fatal("workspace antigravity plug must NOT generate mcp_config.json without --with-mcp")
	}
	if _, err := (antigravityAdapter{}).Unplug(wsOpts); err != nil {
		t.Fatalf("workspace antigravity unplug: %v", err)
	}
	if _, err := (cursorAdapter{}).Plug(wsOpts); err != nil {
		t.Fatalf("workspace cursor plug: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, ".cursor", "rules", "kitatlas.mdc")); err != nil {
		t.Fatalf("expected workspace kitatlas.mdc")
	}
	if _, err := (cursorAdapter{}).Unplug(wsOpts); err != nil {
		t.Fatalf("workspace cursor unplug: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, ".cursor", "rules", "kitatlas.mdc")); !os.IsNotExist(err) {
		t.Fatal("expected workspace kitatlas.mdc removed on unplug")
	}
}

func TestInspectStatusRespectsCodexHomeAndInferAGYMode(t *testing.T) {
	home := t.TempDir()
	customCodex := filepath.Join(home, "custom-codex")
	t.Setenv("CODEX_HOME", customCodex)

	// 1. Plug Codex into custom CODEX_HOME; InspectStatus must detect & report plugged=true.
	if _, err := (codexAdapter{}).Plug(PlugOptions{HomeDir: home, BinaryPath: "kitatlas"}); err != nil {
		t.Fatalf("plug codex: %v", err)
	}
	var foundCodex *HarnessPlugStatus
	for _, st := range InspectStatus(home) {
		if st.Harness == "codex" {
			cp := st
			foundCodex = &cp
			break
		}
	}
	if foundCodex == nil || !foundCodex.Detected || !foundCodex.Plugged || foundCodex.ConfigAt != customCodex {
		t.Fatalf("expected InspectStatus to honor CODEX_HOME=%q, got %+v", customCodex, foundCodex)
	}

	// 2. InferAntigravityPlugMode preserves --ui-only, --with-mcp, and --no-sidecar across updates.
	base := PlugOptions{HomeDir: home, BinaryPath: "kitatlas", StoreHome: filepath.Join(home, "store")}
	// Default --ui-only
	if _, err := (antigravityAdapter{}).Plug(base); err != nil {
		t.Fatal(err)
	}
	if wm, ns := InferAntigravityPlugMode(home); wm || ns {
		t.Fatalf("default mode inferred (%v,%v), want (false,false)", wm, ns)
	}
	// --with-mcp
	full := base
	full.WithMCP = true
	if _, err := (antigravityAdapter{}).Plug(full); err != nil {
		t.Fatal(err)
	}
	if wm, ns := InferAntigravityPlugMode(home); !wm || ns {
		t.Fatalf("--with-mcp mode inferred (%v,%v), want (true,false)", wm, ns)
	}
	// --no-sidecar
	noSc := base
	noSc.NoSidecar = true
	if _, err := (antigravityAdapter{}).Plug(noSc); err != nil {
		t.Fatal(err)
	}
	if wm, ns := InferAntigravityPlugMode(home); wm || !ns {
		t.Fatalf("--no-sidecar mode inferred (%v,%v), want (false,true)", wm, ns)
	}
}

func TestInspectStatusIgnoresSkillOnlyDirectoriesAndDetectsRealInstalls(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", "")

	// 1. Seed skill-only directories (as created by `npx skills add -g`) without installing any client.
	mustWrite(t, filepath.Join(home, ".codex", "skills", "demo", "SKILL.md"), "---\nname: demo\n---\n")
	mustWrite(t, filepath.Join(home, ".claude", "skills", "demo", "SKILL.md"), "---\nname: demo\n---\n")
	mustWrite(t, filepath.Join(home, ".cursor", "skills", "demo", "SKILL.md"), "---\nname: demo\n---\n")
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity"), 0o755); err != nil {
		t.Fatal(err)
	}

	statusMap := func(list []HarnessPlugStatus) map[string]HarnessPlugStatus {
		m := make(map[string]HarnessPlugStatus, len(list))
		for _, item := range list {
			m[item.Harness] = item
		}
		return m
	}

	// On both macOS and Windows, skill-only ~/.codex, ~/.claude, ~/.cursor MUST report Detected=false.
	for _, goos := range []string{"darwin", "windows"} {
		st := statusMap(inspectStatusWithEnv(home, goos, false, nil))
		if !st["antigravity"].Detected {
			t.Fatalf("%s: expected antigravity detected via .gemini/antigravity", goos)
		}
		for _, h := range []string{"codex", "claude", "cursor"} {
			if st[h].Detected || st[h].Plugged {
				t.Fatalf("%s: skill-only dir must NOT mark %s detected/plugged, got %+v", goos, h, st[h])
			}
		}
	}

	// 2. macOS real installs: nvm codex binary, ~/.claude.json, ~/Library/Application Support/Cursor/User.
	macHome := t.TempDir()
	mustWrite(t, filepath.Join(macHome, ".nvm", "versions", "node", "v22.11.0", "bin", "codex"), "#!/bin/sh\n")
	mustWrite(t, filepath.Join(macHome, ".claude.json"), `{"numStartups":3}`)
	if err := os.MkdirAll(filepath.Join(macHome, "Library", "Application Support", "Cursor", "User"), 0o755); err != nil {
		t.Fatal(err)
	}
	macSt := statusMap(inspectStatusWithEnv(macHome, "darwin", false, nil))
	for _, h := range []string{"codex", "claude", "cursor"} {
		if !macSt[h].Detected || macSt[h].DetectedBy == "" {
			t.Fatalf("darwin: expected %s detected with DetectedBy, got %+v", h, macSt[h])
		}
	}

	// 3. Windows real installs: ~/.codex/config.toml, ~/.claude/settings.json, ~/AppData/Roaming/Cursor/User.
	winHome := t.TempDir()
	mustWrite(t, filepath.Join(winHome, ".codex", "config.toml"), "model = \"o3\"\n")
	mustWrite(t, filepath.Join(winHome, ".claude", "settings.json"), `{"theme":"dark"}`)
	if err := os.MkdirAll(filepath.Join(winHome, "AppData", "Roaming", "Cursor", "User"), 0o755); err != nil {
		t.Fatal(err)
	}
	winSt := statusMap(inspectStatusWithEnv(winHome, "windows", false, nil))
	for _, h := range []string{"codex", "claude", "cursor"} {
		if !winSt[h].Detected || winSt[h].DetectedBy == "" {
			t.Fatalf("windows: expected %s detected with DetectedBy, got %+v", h, winSt[h])
		}
	}

	// 4. Accidentally plugged non-installed Claude Code -> Unplug removes KitAtlas files and drops back to Detected=false.
	uninstHome := t.TempDir()
	if _, err := (claudeAdapter{}).Plug(PlugOptions{HomeDir: uninstHome, BinaryPath: "kitatlas"}); err != nil {
		t.Fatal(err)
	}
	if st := statusMap(inspectStatusWithEnv(uninstHome, "darwin", false, nil)); !st["claude"].Plugged {
		t.Fatalf("expected plugged=true after Plug, got %+v", st["claude"])
	}
	if _, err := (claudeAdapter{}).Unplug(PlugOptions{HomeDir: uninstHome}); err != nil {
		t.Fatal(err)
	}
	if st := statusMap(inspectStatusWithEnv(uninstHome, "darwin", false, nil)); st["claude"].Plugged || st["claude"].Detected {
		t.Fatalf("expected claude to revert to Detected=false & Plugged=false after Unplug, got %+v", st["claude"])
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
