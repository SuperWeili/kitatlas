package hook

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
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
		"pnpm remove zod",
	}
	for _, cmd := range ignored {
		if det := ClassifyCommand(cmd); det.Kind != EventNone {
			t.Fatalf("expected EventNone for project cmd %q, got %+v", cmd, det)
		}
	}

	// Global / machine-level installs, uninstalls, and quoted/leading-home ledger commands.
	cases := []struct {
		cmd           string
		wantKind      EventKind
		wantMethod    string
		wantTarget    string
		wantUninstall string
	}{
		{"winget install --id Gyan.FFmpeg -e", EventInstall, "winget", "Gyan.FFmpeg", "winget uninstall Gyan.FFmpeg"},
		{"npm install -g @openai/codex", EventInstall, "npm-global", "@openai/codex", "npm uninstall -g @openai/codex"},
		{"npm -g install typescript", EventInstall, "npm-global", "typescript", "npm uninstall -g typescript"},
		{"uv tool install ruff", EventInstall, "uv-tool", "ruff", "uv tool uninstall ruff"},
		{"brew install --cask raycast", EventInstall, "brew", "raycast", "brew uninstall raycast"},
		{"codex mcp add github -- npx -y @mcp/github", EventInstall, "codex-mcp", "github", "codex mcp remove github"},
		{"Expand-Archive -Path D:\\tmp\\tool.zip -DestinationPath D:\\Tools\\mytool", EventInstall, "zip-extract", "D:\\Tools\\mytool", "Delete D:\\Tools\\mytool"},
		{"winget uninstall Gyan.FFmpeg", EventUninstall, "uninstall", "Gyan.FFmpeg", ""},
		{"pnpm remove -g @openai/codex", EventUninstall, "uninstall", "@openai/codex", ""},
		{"npm -g uninstall typescript", EventUninstall, "uninstall", "typescript", ""},
		{"codex mcp remove github", EventUninstall, "ext-uninstall", "github", ""},
		{"kitatlas add --name FFmpeg --path D:\\Tools\\ffmpeg", EventRecorded, "", "", ""},
		{`"D:\gopath\bin\kitatlas.exe" add --name FFmpeg --path D:\Tools\ffmpeg`, EventRecorded, "", "", ""},
		{`& 'D:\gopath\bin\kitatlas.exe' --home D:\DevHub\kitatlas add --name FFmpeg --path D:\Tools\ffmpeg`, EventRecorded, "", "", ""},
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

	// UTF-8 rune-safe truncation check for long Chinese command.
	longCJK := "Expand-Archive -Path D:\\tmp\\a.zip -DestinationPath D:\\工具目录\\" + strings.Repeat("测试中文文件夹", 40)
	det := ClassifyCommand(longCJK)
	if !utf8.ValidString(det.Command) {
		t.Fatalf("truncated command corrupted UTF-8: %q", det.Command)
	}
}

func TestTwoStageHookPerItemDebtAndPinnedHome(t *testing.T) {
	storeHome := t.TempDir()
	extRefreshCount := 0

	makeOpts := func(harness, event string) HandleOptions {
		return HandleOptions{
			Harness:    harness,
			Event:      event,
			StoreHome:  storeHome,
			BinaryPath: `D:\gopath\bin\kitatlas.exe`,
			PinHome:    true,
			OnExtensionChange: func() {
				extRefreshCount++
			},
		}
	}

	// 1. Failed command must be ignored.
	var out bytes.Buffer
	_ = Handle(makeOpts("antigravity", "post-tool"),
		strings.NewReader(`{"conversationId":"conv-1","error":"exit 1","toolCall":{"name":"run_command","args":{"CommandLine":"winget install foo"}}}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("post-tool must output {}, got %q", out.String())
	}

	// 2. Install TWO tools in one turn (ffmpeg + codex MCP); verify AI extension callback fires for codex MCP.
	out.Reset()
	_ = Handle(makeOpts("antigravity", "post-tool"),
		strings.NewReader(`{"conversationId":"conv-1","toolCall":{"name":"run_command","args":{"CommandLine":"winget install --id Gyan.FFmpeg -e"}}}`),
		&out)
	_ = Handle(makeOpts("antigravity", "post-tool"),
		strings.NewReader(`{"conversationId":"conv-1","toolCall":{"name":"run_command","args":{"CommandLine":"codex mcp add github -- npx -y @mcp/github"}}}`),
		&out)
	if extRefreshCount != 1 {
		t.Fatalf("expected OnExtensionChange to fire once for codex mcp add, got %d", extRefreshCount)
	}

	// 3. Agent records ONLY ffmpeg (using quoted exe path + leading --home). Debt for github MCP MUST remain!
	_ = Handle(makeOpts("antigravity", "post-tool"),
		strings.NewReader(`{"conversationId":"conv-1","toolCall":{"name":"run_command","args":{"CommandLine":"\"D:\\gopath\\bin\\kitatlas.exe\" --home D:\\DevHub\\kitatlas add --name \"FFmpeg\" --path D:\\Tools\\ffmpeg"}}}`),
		&out)

	// 4. USER_CANCELED stop must NOT block.
	out.Reset()
	_ = Handle(makeOpts("antigravity", "stop"),
		strings.NewReader(`{"conversationId":"conv-1","terminationReason":"USER_CANCELED","continuationActive":false}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("USER_CANCELED must return {}, got %q", out.String())
	}

	// 5. Normal Stop reminds ONLY about the unrecorded `github` MCP (NOT ffmpeg) AND includes pinned binary & --home!
	out.Reset()
	_ = Handle(makeOpts("antigravity", "stop"),
		strings.NewReader(`{"conversationId":"conv-1","terminationReason":"NO_TOOL_CALL","continuationActive":false}`),
		&out)
	var resp map[string]string
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON from stop: %v (%s)", err, out.String())
	}
	if resp["decision"] != "continue" {
		t.Fatalf("expected continue decision, got %+v", resp)
	}
	if strings.Contains(resp["reason"], "FFmpeg") {
		t.Fatalf("already-recorded FFmpeg should have been settled, got: %s", resp["reason"])
	}
	if !strings.Contains(resp["reason"], "github") || !strings.Contains(resp["reason"], `D:\gopath\bin\kitatlas.exe`) || !strings.Contains(resp["reason"], "--home") {
		t.Fatalf("expected pinned binary, --home, and remaining github debt in stop reason, got: %s", resp["reason"])
	}

	// 6. Anti-loop guarantee: second stop returns {}.
	out.Reset()
	_ = Handle(makeOpts("antigravity", "stop"),
		strings.NewReader(`{"conversationId":"conv-1","terminationReason":"NO_TOOL_CALL","continuationActive":false}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("second stop must return {} to prevent loops, got %q", out.String())
	}

	// 7. Claude Code session where agent records everything -> silent stop.
	out.Reset()
	_ = Handle(makeOpts("claude-code", "post-tool"),
		strings.NewReader(`{"session_id":"sess-2","tool_name":"Bash","tool_input":{"command":"npm install -g @openai/codex"}}`),
		&out)
	_ = Handle(makeOpts("claude-code", "post-tool"),
		strings.NewReader(`{"session_id":"sess-2","tool_name":"Bash","tool_input":{"command":"kitatlas add --name codex --path /usr/local/bin/codex"}}`),
		&out)
	out.Reset()
	_ = Handle(makeOpts("claude-code", "stop"),
		strings.NewReader(`{"session_id":"sess-2","stop_hook_active":false}`),
		&out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected silent stop after kitatlas add cleared debt, got %q", out.String())
	}
}
