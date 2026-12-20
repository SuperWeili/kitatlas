package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func TestFindRankingAndCompactOutput(t *testing.T) {
	tmp := t.TempDir()
	jdkPath := filepath.Join(tmp, "jdk17")
	if err := os.MkdirAll(jdkPath, 0o755); err != nil {
		t.Fatal(err)
	}

	assets := []model.Asset{
		{
			ID:            "local:runtime:jdk17",
			Name:          "Java 17",
			Kind:          model.KindRuntime,
			Source:        "manual",
			Harness:       "local",
			Path:          jdkPath,
			Enabled:       true,
			Summary:       "JDK 17.0.12 runtime for Maven and Gradle builds",
			Usage:         "Set JAVA_HOME=" + jdkPath,
			Uninstall:     "Remove " + jdkPath + " and clear JAVA_HOME",
			InstallMethod: "zip-extract",
			InstalledBy:   "antigravity",
			Notes:         "Required for legacy Spring Boot builds",
			Tags:          []string{"java", "jdk17", "maven"},
			EnvKeys:       []string{"JAVA_HOME"},
		},
		{
			ID:      "antigravity:skill:pdf",
			Name:    "pdf",
			Kind:    model.KindSkill,
			Source:  "auto",
			Harness: "antigravity",
			Path:    filepath.Join(tmp, "missing-skill.md"),
			Enabled: true,
			Summary: "Extract text from PDF documents",
			Tags:    []string{"pdf", "docs"},
		},
		{
			ID:      "local:runtime:node",
			Name:    "Node.js",
			Kind:    model.KindRuntime,
			Source:  "auto",
			Harness: "local",
			Path:    jdkPath,
			Enabled: true,
			Summary: "JavaScript/TypeScript runtime",
			Tags:    []string{"node", "js"},
		},
	}

	hits, total := Find(assets, FindOptions{Query: "java maven", Limit: 3})
	if total != 1 || len(hits) != 1 || hits[0].ID != "local:runtime:jdk17" {
		t.Fatalf("expected jdk17 hit only (no JavaScript false positive), got total=%d hits=%+v", total, hits)
	}

	// Single-term "java" must also not falsely match "JavaScript" in summary.
	javaHits, javaTotal := Find(assets, FindOptions{Query: "java", Limit: 5})
	if javaTotal != 1 || javaHits[0].ID != "local:runtime:jdk17" {
		t.Fatalf("expected only jdk17 for single-term java, got total=%d hits=%+v", javaTotal, javaHits)
	}

	// Notes and install_method search regression.
	noteHits, _ := Find(assets, FindOptions{Query: "spring boot", Limit: 3})
	if len(noteHits) != 1 || noteHits[0].ID != "local:runtime:jdk17" {
		t.Fatalf("expected Notes search to match jdk17, got %+v", noteHits)
	}
	methodHits, _ := Find(assets, FindOptions{Query: "zip-extract", Limit: 3})
	if len(methodHits) != 1 || methodHits[0].ID != "local:runtime:jdk17" {
		t.Fatalf("expected InstallMethod search to match jdk17, got %+v", methodHits)
	}

	// Chinese punctuation splitting & short CJK term search regression.
	cjkAssets := []model.Asset{
		{
			ID:      "local:script:video",
			Name:    "视频压缩脚本",
			Kind:    model.KindScript,
			Harness: "local",
			Path:    jdkPath,
			Enabled: true,
			Summary: "本地固化，用于视频构建与压制。",
		},
	}
	cjkHits, _ := Find(cjkAssets, FindOptions{Query: "构建", Limit: 3})
	if len(cjkHits) != 1 || cjkHits[0].ID != "local:script:video" {
		t.Fatalf("expected CJK term search to match across full-width punctuation, got %+v", cjkHits)
	}

	compact := ToCompact("java maven", hits, total, false)
	if len(compact.Hits) != 1 || !compact.Hits[0].OK || compact.Hits[0].Harness != "" {
		t.Fatalf("unexpected compact hit: %+v", compact)
	}
	if compact.Hits[0].Uninstall != "" || compact.Hits[0].Notes != "" {
		t.Fatalf("default --ai mode must omit uninstall/notes to save tokens, got %+v", compact.Hits[0])
	}

	fullCompact := ToCompact("java maven", hits, total, true)
	if fullCompact.Hits[0].Uninstall == "" || fullCompact.Hits[0].InstallMethod != "zip-extract" || fullCompact.Hits[0].InstalledBy != "antigravity" {
		t.Fatalf("expected full --ai mode to include lifecycle fields, got %+v", fullCompact.Hits[0])
	}
}

func TestAuditAndDoctor(t *testing.T) {
	tmp := t.TempDir()
	existingFile := filepath.Join(tmp, "ok.md")
	if err := os.WriteFile(existingFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	assets := []model.Asset{
		{
			ID:              "antigravity:mcp:github",
			Name:            "github",
			Kind:            model.KindMCP,
			Harness:         "antigravity",
			Path:            existingFile,
			Enabled:         true,
			EstimatedTokens: 1800,
		},
		{
			ID:              "antigravity:mcp:github-workspace",
			Name:            "github",
			Kind:            model.KindMCP,
			Harness:         "antigravity",
			Path:            filepath.Join(tmp, "ws-mcp.json"),
			Enabled:         true,
			EstimatedTokens: 1800,
		},
		{
			ID:              "codex:mcp:github",
			Name:            "github",
			Kind:            model.KindMCP,
			Harness:         "codex",
			Path:            existingFile,
			Enabled:         true,
			EstimatedTokens: 1800,
		},
		{
			ID:              "codex:mcp:context7",
			Name:            "context7",
			Kind:            model.KindMCP,
			Harness:         "codex",
			Path:            existingFile,
			Enabled:         true,
			EstimatedTokens: 600,
		},
		{
			ID:              "claude-code:mcp:context7",
			Name:            "context7",
			Kind:            model.KindMCP,
			Harness:         "claude-code",
			Path:            existingFile,
			Enabled:         true,
			EstimatedTokens: 600,
		},
		{
			ID:              "antigravity:rule:huge",
			Name:            "GEMINI.md",
			Kind:            model.KindRule,
			Harness:         "antigravity",
			Path:            filepath.Join(tmp, "does-not-exist.md"),
			Enabled:         true,
			Bytes:           30000,
			EstimatedTokens: 6500,
		},
		{
			ID:      "local:script:leaky",
			Name:    "leaky",
			Kind:    model.KindScript,
			Source:  "manual",
			Harness: "local",
			Path:    existingFile,
			Enabled: true,
			Usage:   "curl -H 'Authorization: Bearer supersecretvalue12345' https://api.example.com",
		},
		{
			ID:      "local:app:envleak",
			Name:    "envleak",
			Kind:    model.KindApp,
			Source:  "manual",
			Harness: "local",
			Path:    existingFile,
			Enabled: true,
			Usage:   "run",
			EnvKeys: []string{"API_KEY=raw_leaked_secret"},
		},
		{
			ID:         "local:app:cmdleak",
			Name:       "cmdleak",
			Kind:       model.KindApp,
			Source:     "manual",
			Harness:    "local",
			Path:       existingFile,
			InstallCmd: "curl -H 'Authorization: Bearer sk-proj-1234567890abcdef1234567890' https://example.com",
			Enabled:    true,
			Usage:      "run",
		},
		{
			ID:              "antigravity:skill:dup-skill-1",
			Name:            "harness-creator",
			Kind:            model.KindSkill,
			Harness:         "antigravity",
			Path:            existingFile,
			Enabled:         true,
			EstimatedTokens: 60,
		},
		{
			ID:              "antigravity:skill:dup-skill-2",
			Name:            "harness-creator",
			Kind:            model.KindSkill,
			Harness:         "antigravity",
			Path:            filepath.Join(tmp, "second-skill.md"),
			Enabled:         true,
			EstimatedTokens: 60,
		},
	}

	rep := Audit(assets)
	// Same-harness duplicate (antigravity: github x2) is flagged; cross-harness shared MCP (context7 in codex + claude-code) is NOT flagged.
	if len(rep.DuplicateMCPs) != 1 || rep.DuplicateMCPs[0].Name != "github" || len(rep.DuplicateMCPs[0].Harnesses) != 1 || rep.DuplicateMCPs[0].Harnesses[0] != "antigravity" {
		t.Fatalf("expected only same-harness duplicate github MCP in antigravity, got %+v", rep.DuplicateMCPs)
	}
	if len(rep.DuplicateSkills) != 1 || rep.DuplicateSkills[0].Name != "harness-creator" {
		t.Fatalf("expected duplicate harness-creator skill, got %+v", rep.DuplicateSkills)
	}
	if len(rep.OversizedRules) != 1 {
		t.Fatalf("expected 1 oversized rule, got %+v", rep.OversizedRules)
	}
	if rep.TotalBaselineTokens != 13220 {
		t.Fatalf("expected 13220 total baseline tokens, got %d", rep.TotalBaselineTokens)
	}

	doc := Doctor(assets)
	foundMissing, secretCount := false, 0
	for _, iss := range doc.Issues {
		if iss.Code == "MISSING_PATH" {
			foundMissing = true
		}
		if iss.Code == "SUSPICIOUS_SECRET" {
			secretCount++
		}
	}
	if !foundMissing || secretCount < 3 {
		t.Fatalf("expected MISSING_PATH and >=3 SUSPICIOUS_SECRET issues (usage + env_keys + install_cmd), got %+v", doc.Issues)
	}
}
