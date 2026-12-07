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
			ID:      "local:runtime:jdk17",
			Name:    "Java 17",
			Kind:    model.KindRuntime,
			Source:  "manual",
			Harness: "local",
			Path:    jdkPath,
			Enabled: true,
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
			ID:              "codex:mcp:github",
			Name:            "github",
			Kind:            model.KindMCP,
			Harness:         "codex",
			Path:            existingFile,
			Enabled:         true,
			EstimatedTokens: 1800,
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
	}

	rep := Audit(assets)
	if len(rep.DuplicateMCPs) != 1 || rep.DuplicateMCPs[0].Name != "github" {
		t.Fatalf("expected duplicate github MCP, got %+v", rep.DuplicateMCPs)
	}
	if len(rep.OversizedRules) != 1 {
		t.Fatalf("expected 1 oversized rule, got %+v", rep.OversizedRules)
	}
	if rep.TotalBaselineTokens != 10100 {
		t.Fatalf("expected 10100 total baseline tokens, got %d", rep.TotalBaselineTokens)
	}

	doc := Doctor(assets)
	foundMissing, foundSecret := false, false
	for _, iss := range doc.Issues {
		if iss.Code == "MISSING_PATH" {
			foundMissing = true
		}
		if iss.Code == "SUSPICIOUS_SECRET" {
			foundSecret = true
		}
	}
	if !foundMissing || !foundSecret {
		t.Fatalf("expected MISSING_PATH and SUSPICIOUS_SECRET issues, got %+v", doc.Issues)
	}
}
