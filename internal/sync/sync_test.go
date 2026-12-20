package sync

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestSkillDirectCopySyncAndOverwriteBackup(t *testing.T) {
	home := t.TempDir()
	storeHome := t.TempDir()

	// Seed Antigravity skills: one normal skill with nested script & junk files, plus protected kitatlas skill.
	pdfDir := filepath.Join(home, ".agents", "skills", "pdf")
	if err := os.MkdirAll(filepath.Join(pdfDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pdfDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(pdfDir, "SKILL.md"), []byte("---\nname: pdf\ndescription: Read and manipulate PDF files\n---\n# PDF\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pdfDir, "scripts", "extract.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755)
	_ = os.WriteFile(filepath.Join(pdfDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pdfDir, ".DS_Store"), []byte("junk"), 0o644)
	_ = os.WriteFile(filepath.Join(pdfDir, "scratch.tmp"), []byte("tmp"), 0o644)

	kitDir := filepath.Join(home, ".gemini", "config", "skills", "kitatlas")
	_ = os.MkdirAll(kitDir, 0o755)
	_ = os.WriteFile(filepath.Join(kitDir, "SKILL.md"), []byte("---\nname: kitatlas\n---\n"), 0o644)

	// Preview must discover pdf and exclude kitatlas.
	prev, err := Preview(Request{
		HomeDir:     home,
		StoreHome:   storeHome,
		FromHarness: "antigravity",
		ToHarness:   "codex",
	})
	if err != nil {
		t.Fatalf("Preview failed: %v", err)
	}
	if len(prev.Skills) != 1 || prev.Skills[0].Name != "pdf" || prev.Skills[0].ExistsInTarget {
		t.Fatalf("unexpected skill preview: %+v", prev.Skills)
	}

	// Apply direct copy sync to Codex.
	res, err := Apply(Request{
		HomeDir:     home,
		StoreHome:   storeHome,
		FromHarness: "antigravity",
		ToHarness:   "codex",
		SkillNames:  []string{"pdf", "kitatlas"},
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if res.Synced != 1 || res.Skipped != 1 || res.Failed != 0 {
		t.Fatalf("unexpected sync counts: %+v", res)
	}

	copiedSkill := filepath.Join(home, ".codex", "skills", "pdf", "SKILL.md")
	if _, err := os.Stat(copiedSkill); err != nil {
		t.Fatalf("expected copied SKILL.md at %s: %v", copiedSkill, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "skills", "pdf", "scripts", "extract.sh")); err != nil {
		t.Fatalf("expected nested script to be copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "skills", "pdf", ".git")); !os.IsNotExist(err) {
		t.Fatalf(".git directory must be excluded from copy")
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "skills", "pdf", ".DS_Store")); !os.IsNotExist(err) {
		t.Fatalf(".DS_Store must be excluded from copy")
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "skills", "pdf", "scratch.tmp")); !os.IsNotExist(err) {
		t.Fatalf(".tmp file must be excluded from copy")
	}
	// Ensure staging tmp dir left zero residue.
	if entries, _ := os.ReadDir(filepath.Join(storeHome, "tmp")); len(entries) != 0 {
		t.Fatalf("expected clean staging tmp dir, found %v", entries)
	}

	// Second sync without Overwrite skips existing target.
	res2, err := Apply(Request{
		HomeDir:     home,
		StoreHome:   storeHome,
		FromHarness: "antigravity",
		ToHarness:   "codex",
		SkillNames:  []string{"pdf"},
	})
	if err != nil || res2.Skipped != 1 || res2.Synced != 0 {
		t.Fatalf("expected skip on duplicate without overwrite, got %+v err=%v", res2, err)
	}

	// Modify source and sync WITH Overwrite: verifies backup under $KITATLAS_HOME/backups/sync/.
	_ = os.WriteFile(filepath.Join(pdfDir, "SKILL.md"), []byte("---\nname: pdf\ndescription: Updated v2\n---\n# PDF v2\n"), 0o644)
	res3, err := Apply(Request{
		HomeDir:     home,
		StoreHome:   storeHome,
		FromHarness: "antigravity",
		ToHarness:   "codex",
		SkillNames:  []string{"pdf"},
		Overwrite:   true,
	})
	if err != nil || res3.Synced != 1 || res3.Items[0].BackupPath == "" {
		t.Fatalf("expected overwrite with backup, got %+v err=%v", res3, err)
	}
	if !strings.HasPrefix(filepath.Clean(res3.Items[0].BackupPath), filepath.Join(storeHome, "backups", "sync")) {
		t.Fatalf("backup must live strictly under $KITATLAS_HOME/backups/sync, got %s", res3.Items[0].BackupPath)
	}
	gotContent, _ := os.ReadFile(copiedSkill)
	if !strings.Contains(string(gotContent), "Updated v2") {
		t.Fatalf("expected updated skill content, got %s", string(gotContent))
	}
}

func TestMCPBidirectionalJSONAndCodexTOMLSync(t *testing.T) {
	home := t.TempDir()
	storeHome := t.TempDir()

	// Seed Antigravity JSON with stdio MCP (with secret env), HTTP MCP (serverUrl + header), and protected kitatlas MCP.
	agyCfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	_ = os.MkdirAll(filepath.Dir(agyCfgPath), 0o755)
	agyJSON := `{
  "theme": "light",
  "mcpServers": {
    "github": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"],
      "env": {
        "GITHUB_PERSONAL_ACCESS_TOKEN": "ghp_realSuperSecretTokenValue9999999"
      }
    },
    "my.remote": {
      "serverUrl": "https://mcp.example.com/sse",
      "headers": {
        "Authorization": "Bearer live-secret-header-token-8888"
      }
    },
    "kitatlas": {
      "command": "kitatlas",
      "args": ["mcp", "--ui-only"]
    }
  }
}`
	if err := os.WriteFile(agyCfgPath, []byte(agyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pre-populate Codex config.toml with user comments & unrelated settings to verify preservation.
	codexCfgPath := filepath.Join(home, ".codex", "config.toml")
	_ = os.MkdirAll(filepath.Dir(codexCfgPath), 0o755)
	origCodex := "# User custom Codex settings\nmodel = \"o3\"\n\n[mcp_servers.existing]\ncommand = \"echo\"\nargs = [\"hello\"]\n"
	if err := os.WriteFile(codexCfgPath, []byte(origCodex), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Preview MUST NEVER expose raw secret values.
	prev, err := Preview(Request{
		HomeDir:     home,
		StoreHome:   storeHome,
		FromHarness: "antigravity",
		ToHarness:   "codex",
	})
	if err != nil {
		t.Fatalf("Preview failed: %v", err)
	}
	prevJSON, _ := json.Marshal(prev)
	if strings.Contains(string(prevJSON), "ghp_realSuperSecretTokenValue") || strings.Contains(string(prevJSON), "live-secret-header-token") {
		t.Fatalf("Preview leaked raw secrets: %s", string(prevJSON))
	}
	if len(prev.MCPs) != 2 {
		t.Fatalf("expected 2 non-kitatlas MCPs in preview, got %+v", prev.MCPs)
	}

	// 2. Apply local memory pass-through (StripSecrets=false): secrets land in Codex TOML, NEVER in Result or $KITATLAS_HOME.
	res, err := Apply(Request{
		HomeDir:     home,
		StoreHome:   storeHome,
		FromHarness: "antigravity",
		ToHarness:   "codex",
		AllMCPs:     true,
	})
	if err != nil || res.Synced != 2 || res.Failed != 0 {
		t.Fatalf("Apply AGY->Codex failed: %+v err=%v", res, err)
	}
	resJSON, _ := json.Marshal(res)
	if strings.Contains(string(resJSON), "ghp_realSuperSecretTokenValue") || strings.Contains(string(resJSON), "live-secret-header-token") {
		t.Fatalf("Result leaked raw secrets: %s", string(resJSON))
	}
	// Verify zero files under $KITATLAS_HOME contain secrets.
	if entries, _ := os.ReadDir(storeHome); len(entries) != 0 {
		t.Fatalf("MCP sync must not persist anything under $KITATLAS_HOME, found %v", entries)
	}

	codexBytes, err := os.ReadFile(codexCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	codexText := string(codexBytes)
	if !strings.Contains(codexText, "# User custom Codex settings") || !strings.Contains(codexText, `model = "o3"`) {
		t.Fatalf("existing Codex comments/keys were not preserved:\n%s", codexText)
	}
	var parsed map[string]any
	if err := toml.Unmarshal(codexBytes, &parsed); err != nil {
		t.Fatalf("resulting Codex TOML failed to parse: %v\n%s", err, codexText)
	}
	if !strings.Contains(codexText, "ghp_realSuperSecretTokenValue9999999") {
		t.Fatalf("expected local pass-through token in Codex TOML:\n%s", codexText)
	}
	if !strings.Contains(codexText, `[mcp_servers."my.remote"]`) {
		t.Fatalf("expected dotted MCP key to be TOML-quoted:\n%s", codexText)
	}

	// 3. Reverse sync: Codex TOML -> Claude JSON WITH StripSecrets=true (only placeholders written).
	claudeCfgPath := filepath.Join(home, ".claude.json")
	_ = os.WriteFile(claudeCfgPath, []byte(`{"numStartups": 7, "mcpServers": {}}`), 0o600)

	resBack, err := Apply(Request{
		HomeDir:      home,
		StoreHome:    storeHome,
		FromHarness:  "codex",
		ToHarness:    "claude-code",
		MCPNames:     []string{"github", "my.remote"},
		StripSecrets: true,
	})
	if err != nil || resBack.Synced != 2 {
		t.Fatalf("Apply Codex->Claude (strip_secrets) failed: %+v err=%v", resBack, err)
	}
	claudeBytes, err := os.ReadFile(claudeCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	claudeText := string(claudeBytes)
	if strings.Contains(claudeText, "ghp_realSuperSecretTokenValue") || strings.Contains(claudeText, "live-secret-header-token") {
		t.Fatalf("StripSecrets=true must never copy raw secrets:\n%s", claudeText)
	}
	if !strings.Contains(claudeText, "<SET_GITHUB_PERSONAL_ACCESS_TOKEN>") || !strings.Contains(claudeText, `"numStartups": 7`) {
		t.Fatalf("expected placeholder env and preserved sibling JSON key:\n%s", claudeText)
	}
	if !strings.Contains(claudeText, `"url": "https://mcp.example.com/sse"`) {
		t.Fatalf("expected url field for Claude HTTP MCP:\n%s", claudeText)
	}
}

func TestWritePlaceholderMCP(t *testing.T) {
	home := t.TempDir()
	out, err := WritePlaceholderMCP("cursor", home, t.TempDir(), PlaceholderMCPSpec{
		Name:    "supabase",
		Command: "npx",
		Args:    []string{"-y", "@supabase/mcp-server"},
		EnvKeys: []string{"SUPABASE_ACCESS_TOKEN"},
	}, false, false)
	if err != nil || out.Status != "synced" {
		t.Fatalf("WritePlaceholderMCP failed: %+v err=%v", out, err)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".cursor", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<SET_SUPABASE_ACCESS_TOKEN>") {
		t.Fatalf("expected placeholder in cursor mcp.json: %s", string(raw))
	}
}

func TestSyncSecurityRegressionsSplitArgsAndTOMLEdgeCases(t *testing.T) {
	home := t.TempDir()
	storeHome := t.TempDir()

	// CRITICAL-2 regression: split-element secret args ["--api-key", "opaqueSecretValue99"] MUST NOT leak in Preview or StripSecrets=true.
	agyCfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	_ = os.MkdirAll(filepath.Dir(agyCfgPath), 0o755)
	_ = os.WriteFile(agyCfgPath, []byte(`{
  "mcpServers": {
    "a]b": {
      "command": "npx",
      "args": ["-y", "mcp-foo", "--api-key", "opaqueSecretValue99"],
      "env": { "CTRL_VAL": "ok\u0007bell" }
    }
  }
}`), 0o600)

	prev, err := Preview(Request{HomeDir: home, StoreHome: storeHome, FromHarness: "antigravity", ToHarness: "codex"})
	if err != nil {
		t.Fatalf("Preview failed: %v", err)
	}
	prevRaw, _ := json.Marshal(prev)
	if strings.Contains(string(prevRaw), "opaqueSecretValue99") {
		t.Fatalf("CRITICAL-2 regression: Preview leaked split-arg secret: %s", string(prevRaw))
	}

	// MEDIUM-1 regression: key containing `]` + control byte \a must produce valid TOML 1.0 and cleanly overwrite.
	res, err := Apply(Request{
		HomeDir:      home,
		StoreHome:    storeHome,
		FromHarness:  "antigravity",
		ToHarness:    "codex",
		AllMCPs:      true,
		StripSecrets: true,
	})
	if err != nil || res.Synced != 1 {
		t.Fatalf("Apply with special key & StripSecrets failed: %+v err=%v", res, err)
	}
	codexRaw, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(codexRaw), "opaqueSecretValue99") {
		t.Fatalf("CRITICAL-2 regression: StripSecrets=true leaked split-arg secret into TOML:\n%s", string(codexRaw))
	}
	// Overwrite second time with control byte (StripSecrets=false) to verify TOML 1.0 \u0007 escaping & `]` header stripping.
	res2, err := Apply(Request{
		HomeDir:     home,
		StoreHome:   storeHome,
		FromHarness: "antigravity",
		ToHarness:   "codex",
		AllMCPs:     true,
		Overwrite:   true,
	})
	if err != nil || res2.Synced != 1 {
		t.Fatalf("Overwrite TOML with control byte & `]` key failed: %+v err=%v", res2, err)
	}
	codexRaw2, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	var parsed map[string]any
	if err := toml.Unmarshal(codexRaw2, &parsed); err != nil {
		t.Fatalf("Overwritten Codex TOML failed to parse: %v\n%s", err, string(codexRaw2))
	}
}
