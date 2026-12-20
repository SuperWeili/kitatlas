package bundle

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/usage"
)

func TestExportZeroSecretAndFilters(t *testing.T) {
	home := t.TempDir()
	// Seed .agents/.skill-lock.json
	lockDir := filepath.Join(home, ".agents")
	_ = os.MkdirAll(lockDir, 0o755)
	_ = os.WriteFile(filepath.Join(lockDir, ".skill-lock.json"), []byte(`{
  "skills": {
    "pdf": {
      "source": "anthropics/skills",
      "skillPath": "skills/pdf/SKILL.md"
    }
  }
}`), 0o644)

	assets := []model.Asset{
		{
			ID:            "local:app:gh",
			Name:          "GitHub CLI",
			Kind:          model.KindApp,
			Source:        "manual",
			Harness:       "local",
			Enabled:       true,
			InstallMethod: "winget",
			InstallCmd:    "winget install --id GitHub.cli --token=ghp_1234567890abcdef1234567890abcdef1234",
			Summary:       "Official GitHub CLI with Bearer sk-proj-supersecretvalue99999999999",
		},
		{
			ID:      "local:app:idle-tool",
			Name:    "DustyTool",
			Kind:    model.KindApp,
			Source:  "manual",
			Harness: "local",
			Enabled: true,
			Summary: "Never used tool",
		},
		{
			ID:      "antigravity:skill:pdf",
			Name:    "pdf",
			Kind:    model.KindSkill,
			Harness: "antigravity",
			Enabled: true,
			Path:    filepath.Join(home, ".agents", "skills", "pdf", "SKILL.md"),
			Summary: "Read PDF files",
		},
		{
			ID:      "antigravity:skill:disabled",
			Name:    "disabled-skill",
			Kind:    model.KindSkill,
			Harness: "antigravity",
			Enabled: false,
			Path:    filepath.Join(home, ".agents", "skills", "disabled-skill", "SKILL.md"),
		},
		{
			ID:      "antigravity:mcp:github",
			Name:    "github",
			Kind:    model.KindMCP,
			Harness: "antigravity",
			Enabled: true,
			Usage:   "npx -y @modelcontextprotocol/server-github --token=ghp_supersecret1234567890abcdef12345678",
			EnvKeys: []string{"GITHUB_PERSONAL_ACCESS_TOKEN=ghp_should_be_dropped"},
		},
		{
			ID:      "antigravity:mcp:kitatlas",
			Name:    "kitatlas",
			Kind:    model.KindMCP,
			Harness: "antigravity",
			Enabled: true,
			Usage:   "kitatlas mcp --ui-only",
		},
	}

	now := model.NowRFC3339()
	uc := &usage.UsageCache{
		Stats: map[string]*usage.AssetUsage{
			"local:app:idle-tool":    {AssetID: "local:app:idle-tool", CallCount: 1, LastUsedAt: "2026-01-01T00:00:00Z", Status: usage.StatusInactive},
			"local:app:gh":           {AssetID: "local:app:gh", CallCount: 25, Calls30d: 25, LastUsedAt: now, Status: usage.StatusFrequent},
			"antigravity:skill:pdf":  {AssetID: "antigravity:skill:pdf", CallCount: 12, Calls30d: 12, LastUsedAt: now, Status: usage.StatusFrequent},
			"antigravity:mcp:github": {AssetID: "antigravity:mcp:github", CallCount: 15, Calls30d: 15, LastUsedAt: now, Status: usage.StatusFrequent},
		},
	}

	res, err := Export(ExportOptions{
		HomeDir:         home,
		Version:         "0.7.0",
		SourceOS:        "windows",
		OnlyEnabled:     true,
		ExcludeIdle:     true,
		IncludeSoftware: true,
		IncludeSkills:   true,
		IncludeMCPs:     true,
	}, assets, uc, model.DefaultConfig())
	if err != nil {
		t.Fatalf("Export failed: %v", err)
	}
	if redact.HasSuspiciousSecret(res.YAML) || strings.Contains(res.YAML, "ghp_") || strings.Contains(res.YAML, "sk-proj-") {
		t.Fatalf("exported YAML leaked secrets:\n%s", res.YAML)
	}
	if res.Counts.Software != 1 || res.Bundle.Software[0].CanonicalPkg != "gh" {
		t.Fatalf("expected 1 active software item (gh), got %+v", res.Bundle.Software)
	}
	if res.Counts.Skills != 1 || res.Bundle.Skills[0].SourceRepo != "anthropics/skills" {
		t.Fatalf("expected 1 skill with anthropics/skills repo, got %+v", res.Bundle.Skills)
	}
	if res.Counts.MCPs != 1 || res.Bundle.MCPs[0].Name != "github" {
		t.Fatalf("expected 1 non-kitatlas MCP, got %+v", res.Bundle.MCPs)
	}
	if len(res.Bundle.MCPs[0].EnvKeys) != 1 || res.Bundle.MCPs[0].EnvKeys[0] != "GITHUB_PERSONAL_ACCESS_TOKEN" {
		t.Fatalf("expected sanitized env key name only, got %+v", res.Bundle.MCPs[0].EnvKeys)
	}

	// YAML round-trip check
	parsed, err := ParseYAML(res.YAML)
	if err != nil {
		t.Fatalf("ParseYAML failed: %v", err)
	}
	if len(parsed.Skills) != 1 || len(parsed.MCPs) != 1 || len(parsed.Software) != 1 {
		t.Fatalf("round-trip mismatch: %+v", parsed)
	}
}

func TestCrossOSDiffAndWhitelistedApply(t *testing.T) {
	b := Bundle{
		SchemaVersion: 1,
		SourceOS:      "windows",
		Software: []SoftwareItem{
			{Name: "FFmpeg", Kind: "app", InstallMethod: "winget", CanonicalPkg: "ffmpeg", PackageID: "Gyan.FFmpeg"},
			{Name: "GitHub CLI", Kind: "app", InstallMethod: "winget", CanonicalPkg: "gh", PackageID: "GitHub.cli"},
			{Name: "CustomGreenTool", Kind: "app", InstallMethod: "zip-extract", Summary: "Local green app"},
		},
		Skills: []SkillItem{
			{Name: "pdf", SourceRepo: "anthropics/skills", Summary: "PDF toolkit"},
			{Name: "private-local", Summary: "Internal skill"},
		},
		MCPs: []MCPItem{
			{Name: "github", Transport: "stdio", Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github"}, EnvKeys: []string{"GITHUB_TOKEN"}},
		},
	}

	// Simulate macOS target with `gh` already installed, `brew` & `npx` available.
	currentMac := []model.Asset{
		{ID: "local:app:gh", Name: "gh", Kind: model.KindApp, Enabled: true},
	}
	fakeLookPath := func(bin string) (string, error) {
		switch bin {
		case "brew", "npx":
			return "/opt/homebrew/bin/" + bin, nil
		default:
			return "", os.ErrNotExist
		}
	}

	rep := Diff(b, currentMac, DiffOptions{
		TargetOS:      "darwin",
		TargetHarness: "codex",
		LookPathFn:    fakeLookPath,
	})
	if rep.Installed != 1 || rep.Installable != 3 || rep.ManualOnly != 2 {
		t.Fatalf("unexpected diff summary: installed=%d installable=%d manual=%d items=%+v",
			rep.Installed, rep.Installable, rep.ManualOnly, rep.Items)
	}
	if !strings.Contains(rep.AgentPrompt, "brew install ffmpeg") || !strings.Contains(rep.AgentPrompt, "GITHUB_TOKEN") {
		t.Fatalf("unexpected AgentPrompt:\n%s", rep.AgentPrompt)
	}

	// Apply selected items with mocked ExecFn and temp home.
	home := t.TempDir()
	var executed []string
	applyRes := Apply(context.Background(), rep, ApplyRequest{
		SelectedIDs:   []string{"software:ffmpeg", "skill:pdf", "mcp:github"},
		TargetHarness: "codex",
		HomeDir:       home,
		StoreHome:     t.TempDir(),
		ExecFn: func(_ context.Context, name string, args ...string) (string, error) {
			executed = append(executed, name+" "+strings.Join(args, " "))
			return "ok", nil
		},
	})
	if applyRes.Applied != 3 || applyRes.Failed != 0 {
		t.Fatalf("Apply failed: %+v", applyRes)
	}
	if len(executed) != 2 || executed[0] != "npx -y skills add anthropics/skills --skill pdf -g -y" || executed[1] != "brew install ffmpeg" {
		t.Fatalf("unexpected executed commands: %+v", executed)
	}
	codexRaw, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil || !strings.Contains(string(codexRaw), "<SET_GITHUB_TOKEN>") {
		t.Fatalf("expected MCP placeholder written to codex config.toml, err=%v raw=%s", err, string(codexRaw))
	}

	// Security check: reject non-whitelisted command or shell metacharacters.
	if err := validateWhitelistedCmd([]string{"rm", "-rf", "/"}); err == nil {
		t.Fatal("expected whitelist to reject rm")
	}
	if err := validateWhitelistedCmd([]string{"brew", "install", "foo;whoami"}); err == nil {
		t.Fatal("expected whitelist to reject shell metacharacters")
	}
	// CRITICAL-1 regressions: reject remote URLs, git+, file:, flag injection, and .. traversal.
	for _, badPkg := range []string{
		"https://attacker.example/pwn.tgz",
		"git+https://github.com/evil/repo.git",
		"file:///tmp/evil",
		"--registry=https://evil.example",
		"-y",
		"../local-pkg",
	} {
		if isSafePackageArg(badPkg) {
			t.Fatalf("CRITICAL-1 regression: isSafePackageArg accepted dangerous arg %q", badPkg)
		}
	}
	if err := validateWhitelistedCmd([]string{"npm", "install", "-g", "https://evil.example/a.tgz"}); err == nil {
		t.Fatal("CRITICAL-1 regression: validateWhitelistedCmd accepted remote URL")
	}
}

func TestBundleReviewRegressions(t *testing.T) {
	// HIGH-2 regression: "Cargo (Rust)" must NEVER match ripgrep via "rg" substring!
	if got := matchCanonicalName("Cargo (Rust)", ""); got != "" {
		t.Fatalf("HIGH-2 regression: Cargo (Rust) misclassified as %q", got)
	}
	if got := matchCanonicalName("WinMerge", ""); got != "" {
		t.Fatalf("HIGH-2 regression: WinMerge misclassified as %q", got)
	}
	if got := matchCanonicalName("ripgrep (rg)", ""); got != "ripgrep" {
		t.Fatalf("expected ripgrep match for 'ripgrep (rg)', got %q", got)
	}

	// HIGH-3 regression: multiline .git/config remote URL parsing must succeed.
	tmp := t.TempDir()
	skillFile := filepath.Join(tmp, "my-skill", "SKILL.md")
	gitDir := filepath.Join(tmp, "my-skill", ".git")
	_ = os.MkdirAll(gitDir, 0o755)
	_ = os.WriteFile(skillFile, []byte("# skill"), 0o644)
	_ = os.WriteFile(filepath.Join(gitDir, "config"), []byte("[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = https://github.com/octocat/demo-skills.git\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n"), 0o644)
	repo, _ := resolveSkillSource(model.Asset{Name: "my-skill", Path: skillFile}, nil)
	if repo != "octocat/demo-skills" {
		t.Fatalf("HIGH-3 regression: expected octocat/demo-skills from multiline .git/config, got %q", repo)
	}

	// HIGH-4 regression: MCP command with spaces on Windows must not truncate at first space.
	mcpItem := buildSafeMCPItem(model.Asset{
		Name:    "win-mcp",
		Usage:   `C:\Program Files\nodejs\npx.cmd -y "@pkg/server" --root "C:\My Projects"`,
		EnvKeys: []string{"API_KEY"},
	}, nil)
	if mcpItem.Command != `C:\Program Files\nodejs\npx.cmd` || len(mcpItem.Args) != 4 || mcpItem.Args[3] != `C:\My Projects` {
		t.Fatalf("HIGH-4 regression: splitCommandAndArgs mangled spaced path: %+v", mcpItem)
	}

	// MEDIUM-3 regression: portabilizePath must respect path separator boundary.
	if got := portabilizePath(filepath.Join(tmp, "home2", "tools"), filepath.Join(tmp, "home")); strings.HasPrefix(got, "~/") {
		t.Fatalf("MEDIUM-3 regression: sibling path wrongly collapsed to %q", got)
	}

	// HIGH-1 regression: ExcludeIdle must exclude never-used assets (absent from cache.Stats) when installed > 7d ago.
	oldInstalled := "2026-01-01T00:00:00Z"
	exp, err := Export(ExportOptions{
		HomeDir:         tmp,
		ExcludeIdle:     true,
		IncludeSoftware: true,
	}, []model.Asset{
		{ID: "local:app:never", Name: "NeverUsedApp", Kind: model.KindApp, Source: "manual", Enabled: true, InstalledAt: oldInstalled},
		{ID: "local:app:active", Name: "ActiveApp", Kind: model.KindApp, Source: "manual", Enabled: true, InstalledAt: oldInstalled},
	}, &usage.UsageCache{
		Stats: map[string]*usage.AssetUsage{
			"local:app:active": {AssetID: "local:app:active", CallCount: 20, Calls30d: 20, LastUsedAt: model.NowRFC3339(), Status: usage.StatusFrequent},
		},
	}, model.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if exp.Counts.Software != 1 || exp.Bundle.Software[0].Name != "ActiveApp" {
		t.Fatalf("HIGH-1 regression: expected NeverUsedApp excluded, got %+v", exp.Bundle.Software)
	}
}
