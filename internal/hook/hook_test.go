package hook

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestClassifyCommandPrecision(t *testing.T) {
	// Project-level installs MUST NOT trigger false positives!
	ignored := []string{
		"npm install",
		"npm install express lodash",
		"npm ci",
		"pnpm install",
		"pnpm add zod",
		"yarn install",
		"pip install -r requirements.txt",
		"go test ./...",
		"go get gopkg.in/yaml.v3",
		"cargo build --release",
		"npm uninstall express",
	}
	for _, cmd := range ignored {
		if det := ClassifyCommand(cmd); det.Kind != EventNone {
			t.Fatalf("expected EventNone for project cmd %q, got %+v", cmd, det)
		}
	}

	// Global / machine-level installs MUST be detected with inferred uninstall hints.
	cases := []struct {
		cmd           string
		wantKind      EventKind
		wantMethod    string
		wantTarget    string
		wantUninstall string
	}{
		{"winget install --id Gyan.FFmpeg -e", EventInstall, "winget", "Gyan.FFmpeg", "winget uninstall Gyan.FFmpeg"},
		{"npm install -g @openai/codex", EventInstall, "npm-global", "@openai/codex", "npm uninstall -g @openai/codex"},
		{"uv tool install ruff", EventInstall, "uv-tool", "ruff", "uv tool uninstall ruff"},
		{"brew install --cask raycast", EventInstall, "brew", "raycast", "brew uninstall raycast"},
		{"codex mcp add github -- npx -y @mcp/github", EventInstall, "codex-mcp", "github", "codex mcp remove github"},
		{"Expand-Archive -Path D:\\tmp\\tool.zip -DestinationPath D:\\Tools\\mytool", EventInstall, "zip-extract", "D:\\Tools\\mytool", "Delete D:\\Tools\\mytool"},
		{"winget uninstall Gyan.FFmpeg", EventUninstall, "uninstall", "Gyan.FFmpeg", ""},
		{"kitatlas add --name FFmpeg --path D:\\Tools\\ffmpeg", EventRecorded, "", "", ""},
	}
	for _, tc := range cases {
		det := ClassifyCommand(tc.cmd)
		if det.Kind != tc.wantKind || det.Method != tc.wantMethod || det.Target != tc.wantTarget {
			t.Fatalf("ClassifyCommand(%q) got %+v, want kind=%q method=%q target=%q",
				tc.cmd, det, tc.wantKind, tc.wantMethod, tc.wantTarget)
		}
		if tc.wantUninstall != "" && !strings.Contains(det.SuggestedUninstall, tc.wantUninstall) {
			t.Fatalf("ClassifyCommand(%q) uninstall=%q, want substring %q", tc.cmd, det.SuggestedUninstall, tc.wantUninstall)
		}
	}
}

func TestTwoStageHookLifecycleAntigravityAndClaude(t *testing.T) {
	storeHome := t.TempDir()

	// 1. Failed command must be ignored.
	var out bytes.Buffer
	_ = Handle("antigravity", "post-tool", storeHome,
		strings.NewReader(`{"conversationId":"conv-1","error":"exit 1","toolCall":{"name":"run_command","args":{"CommandLine":"winget install foo"}}}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("post-tool must output {}, got %q", out.String())
	}

	// 2. Successful global install silently records debt (still outputs {}).
	out.Reset()
	_ = Handle("antigravity", "post-tool", storeHome,
		strings.NewReader(`{"conversationId":"conv-1","toolCall":{"name":"run_command","args":{"CommandLine":"winget install Gyan.FFmpeg"}}}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("post-tool must NEVER overwrite stdout, got %q", out.String())
	}

	// 3. USER_CANCELED stop must NOT block or nudge!
	out.Reset()
	_ = Handle("antigravity", "stop", storeHome,
		strings.NewReader(`{"conversationId":"conv-1","terminationReason":"USER_CANCELED","continuationActive":false}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("USER_CANCELED must return {}, got %q", out.String())
	}

	// 4. Normal NO_TOOL_CALL stop triggers ONE clean continue nudge with uninstall hint.
	out.Reset()
	_ = Handle("antigravity", "stop", storeHome,
		strings.NewReader(`{"conversationId":"conv-1","terminationReason":"NO_TOOL_CALL","continuationActive":false}`),
		&out)
	var resp map[string]string
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON from stop: %v (%s)", err, out.String())
	}
	if resp["decision"] != "continue" || !strings.Contains(resp["reason"], "winget uninstall Gyan.FFmpeg") {
		t.Fatalf("unexpected AGY stop response: %+v", resp)
	}

	// 5. Anti-loop guarantee: a second stop (even without continuationActive) returns {} because Nudged=true.
	out.Reset()
	_ = Handle("antigravity", "stop", storeHome,
		strings.NewReader(`{"conversationId":"conv-1","terminationReason":"NO_TOOL_CALL","continuationActive":false}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("second stop must return {} to prevent loops, got %q", out.String())
	}

	// 6. When agent obeys rules and calls kitatlas add BEFORE stop, debt clears and Stop stays 100% silent.
	out.Reset()
	_ = Handle("claude-code", "post-tool", storeHome,
		strings.NewReader(`{"session_id":"sess-2","tool_name":"Bash","tool_input":{"command":"npm install -g @openai/codex"}}`),
		&out)
	_ = Handle("claude-code", "post-tool", storeHome,
		strings.NewReader(`{"session_id":"sess-2","tool_name":"Bash","tool_input":{"command":"kitatlas add --name Codex --path /usr/local/bin/codex"}}`),
		&out)
	out.Reset()
	_ = Handle("claude-code", "stop", storeHome,
		strings.NewReader(`{"session_id":"sess-2","stop_hook_active":false}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected silent stop after kitatlas add cleared debt, got %q", out.String())
	}
}
