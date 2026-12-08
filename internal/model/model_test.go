package model

import (
	"strings"
	"testing"
)

func TestValidKindAndMakeID(t *testing.T) {
	for _, k := range AllKinds {
		if !ValidKind(string(k)) {
			t.Fatalf("expected ValidKind(%q) = true", k)
		}
	}
	if ValidKind("unknown-kind") || ValidKind("") {
		t.Fatal("invalid kind should return false")
	}

	cases := []struct {
		harness, name string
		kind          AssetKind
		want          string
	}{
		{"antigravity", "PDF Tool", KindSkill, "antigravity:skill:pdf-tool"},
		{"local", "Java 17 (JDK 17.0.12)", KindRuntime, "local:runtime:java-17-jdk-17.0.12"},
		{"local", "   ", KindApp, "local:app:unnamed"},
		{"codex", "中文脚本_v1", KindScript, "codex:script:中文脚本_v1"},
	}
	for _, tc := range cases {
		if got := MakeID(tc.harness, tc.kind, tc.name); got != tc.want {
			t.Fatalf("MakeID(%q,%q,%q) = %q, want %q", tc.harness, tc.kind, tc.name, got, tc.want)
		}
	}
}

func TestEstimateTokensAndTruncateSummary(t *testing.T) {
	if EstimateTokens("") != 0 || EstimateTokens("   \n\t ") != 0 {
		t.Fatal("empty text should estimate 0 tokens")
	}
	if EstimateTokens("a") != 1 {
		t.Fatalf("single char should estimate >= 1 token, got %d", EstimateTokens("a"))
	}
	// 40 ASCII chars ~= 10 tokens; 15 Han chars ~= 10 tokens.
	asciiEst := EstimateTokens(strings.Repeat("a", 40))
	if asciiEst < 8 || asciiEst > 12 {
		t.Fatalf("unexpected ASCII estimate: %d", asciiEst)
	}
	cjkEst := EstimateTokens("本地固化构建环境与工具路径整理归纳")
	if cjkEst < 8 || cjkEst > 15 {
		t.Fatalf("unexpected CJK estimate: %d", cjkEst)
	}

	if got := TruncateSummary("  hello   world  ", 0); got != "hello world" {
		t.Fatalf("TruncateSummary unlimited: %q", got)
	}
	if got := TruncateSummary("abcdef", 3); got != "abc" {
		t.Fatalf("TruncateSummary max<=3: %q", got)
	}
	if got := TruncateSummary("本地工具箱路径记录测试", 7); got != "本地工具..." {
		t.Fatalf("TruncateSummary CJK rune-safe: %q", got)
	}
	if NowRFC3339() == "" {
		t.Fatal("NowRFC3339 returned empty string")
	}
}

func TestDefaultConfigAndIsScannerDisabled(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.SchemaVersion != CurrentSchemaVersion || len(cfg.IgnorePatterns) == 0 {
		t.Fatalf("unexpected DefaultConfig: %+v", cfg)
	}
	cfg.DisabledScanners = []string{" Runtimes ", "cursor"}
	if !cfg.IsScannerDisabled("runtimes") || !cfg.IsScannerDisabled("CURSOR") {
		t.Fatal("expected case-insensitive scanner disable match")
	}
	if cfg.IsScannerDisabled("antigravity") {
		t.Fatal("antigravity should not be disabled")
	}
}
