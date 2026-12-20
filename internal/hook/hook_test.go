package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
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
		`gh repo edit SuperWeili/kitatlas --description "local-first Go install manager"`,
		`git commit -m "fix winget install and brew install detection"`,
		"git commit -m \"release note\n\\\"C:\\My Downloads\\Google Drive Setup.exe\\\" in reSetupExec\nwinget install foo\"",
		"gh release create v0.6.2 --notes @\"\n- fixed \"C:\\My Downloads\\Google Drive Setup.exe\" matching\n\"@",
		`Write-Output '=== C:\$WINDOWS.~BT\Sources\SetupHost.exe ==='`,
		`C:\$WINDOWS.~BT\Sources\SetupHost.exe /auto upgrade`,
		`echo "run scoop install jq"`,
		"cat <<EOF\nwinget install Gyan.FFmpeg\nC:\\Downloads\\DemoSetup.exe\nEOF",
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
		{"npm install -g @openai/codex@latest", EventInstall, "npm-global", "@openai/codex", "npm uninstall -g @openai/codex"},
		{`& "C:\My Downloads\Google Drive Setup.exe" --silent`, EventInstall, "installer", "Google Drive", "uninstaller"},
		{"npm -g install typescript", EventInstall, "npm-global", "typescript", "npm uninstall -g typescript"},
		{"uv tool install ruff", EventInstall, "uv-tool", "ruff", "uv tool uninstall ruff"},
		{"brew install --cask raycast", EventInstall, "brew", "raycast", "brew uninstall raycast"},
		{"codex mcp add github -- npx -y @mcp/github", EventInstall, "codex-mcp", "github", "codex mcp remove github"},
		{"claude plugin install demo-kit", EventInstall, "claude-plugin", "demo-kit", "claude plugin uninstall demo-kit"},
		{"Expand-Archive -Path D:\\tmp\\tool.zip -DestinationPath D:\\Tools\\mytool", EventInstall, "zip-extract", "D:\\Tools\\mytool", "Delete D:\\Tools\\mytool"},
		{"msiexec /i D:\\Downloads\\MyApp-setup.msi INSTALLDIR=D:\\MyApp /qn", EventInstall, "msi-install", "MyApp", "msiexec /x"},
		{"Invoke-WebRequest -Uri https://example.com/tool.exe -OutFile D:\\Tools\\mycli.exe", EventInstall, "direct-download", "D:\\Tools\\mycli.exe", "Delete D:\\Tools\\mycli.exe"},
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
			Harness:            harness,
			Event:              event,
			StoreHome:          storeHome,
			BinaryPath:         `D:\gopath\bin\kitatlas.exe`,
			PinHome:            true,
			DisableAutoCapture: true,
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

func TestSilentAutoCaptureZeroPerception(t *testing.T) {
	storeHome := t.TempDir()

	// 1. Direct TryAutoCapture on an extracted archive folder with main exe + uninstaller decoy.
	installDir := filepath.Join(t.TempDir(), "DemoDesk")
	exeName := "DemoDesk"
	if filepath.Separator == '\\' {
		exeName += ".exe"
	}
	exePath := filepath.Join(installDir, "app", exeName)
	if err := os.MkdirAll(filepath.Dir(exePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exePath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(installDir, "unins000.exe"), []byte("unins"), 0o644)

	capRes, err := TryAutoCapture(HandleOptions{Harness: "antigravity", StoreHome: storeHome}, Detection{
		Kind:               EventInstall,
		Method:             "zip-extract",
		Target:             installDir,
		InstallRoot:        installDir,
		SuggestedUninstall: "Delete " + installDir,
		Command:            "Expand-Archive -Path demo.zip -DestinationPath " + installDir,
	})
	if err != nil || !capRes.Resolved || capRes.Path != exePath || capRes.Root != installDir {
		t.Fatalf("TryAutoCapture zip-extract failed: res=%+v err=%v", capRes, err)
	}

	// 2. End-to-end Handle: scoop install whose binary exists on PATH -> silently persisted AND Stop returns {}!
	fakeBinDir := t.TempDir()
	fakeBinName := "kitdemo99"
	if filepath.Separator == '\\' {
		fakeBinName += ".exe"
	}
	fakeBin := filepath.Join(fakeBinDir, fakeBinName)
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var out bytes.Buffer
	if err := Handle(HandleOptions{Harness: "antigravity", Event: "post-tool", StoreHome: storeHome},
		strings.NewReader(`{"conversationId":"conv-silent-1","toolCall":{"name":"run_command","args":{"CommandLine":"scoop install kitdemo99"}}}`),
		&out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("post-tool must output {}, got %q", out.String())
	}
	out.Reset()
	_ = Handle(HandleOptions{Harness: "antigravity", Event: "stop", StoreHome: storeHome},
		strings.NewReader(`{"conversationId":"conv-silent-1","terminationReason":"NO_TOOL_CALL"}`), &out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("resolved silent auto-capture must NOT interrupt Stop, got %q", out.String())
	}

	st, err := store.Open(storeHome)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := st.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg) != 2 {
		t.Fatalf("expected 2 auto-captured entries (DemoDesk + kitdemo99), got %+v", reg)
	}

	// 3. Unresolvable package install -> MUST NOT pollute registry.json with a broken placeholder draft,
	//    while still queueing a single scrubbed Stop enrichment nudge!
	out.Reset()
	_ = Handle(HandleOptions{Harness: "antigravity", Event: "post-tool", StoreHome: storeHome, BinaryPath: "kitatlas"},
		strings.NewReader(`{"conversationId":"conv-silent-2","toolCall":{"name":"run_command","args":{"CommandLine":"winget install --id NonExistentVendor.MysteryApp999 --token ghp_1234567890abcdefghijklmnop"}}}`),
		&out)
	reg, _ = st.LoadRegistry()
	if len(reg) != 2 {
		t.Fatalf("unresolved install must NOT pollute registry.json with broken ghost draft, got %d items: %+v", len(reg), reg)
	}
	out.Reset()
	_ = Handle(HandleOptions{Harness: "antigravity", Event: "stop", StoreHome: storeHome, BinaryPath: "kitatlas"},
		strings.NewReader(`{"conversationId":"conv-silent-2","terminationReason":"NO_TOOL_CALL"}`), &out)
	if !strings.Contains(out.String(), "MysteryApp999") {
		t.Fatalf("unresolved install should trigger single Stop enrichment nudge, got %q", out.String())
	}
	if strings.Contains(out.String(), "ghp_1234567890") {
		t.Fatalf("stop nudge leaked secret: %q", out.String())
	}

	// 4. Uninstall command automatically removes matching entry from registry.json without nagging!
	out.Reset()
	_ = Handle(HandleOptions{Harness: "antigravity", Event: "post-tool", StoreHome: storeHome},
		strings.NewReader(`{"conversationId":"conv-silent-3","toolCall":{"name":"run_command","args":{"CommandLine":"scoop uninstall kitdemo99"}}}`),
		&out)
	reg, _ = st.LoadRegistry()
	if len(reg) != 1 {
		t.Fatalf("expected silent auto-remove of kitdemo99, got %+v", reg)
	}
	out.Reset()
	_ = Handle(HandleOptions{Harness: "antigravity", Event: "stop", StoreHome: storeHome},
		strings.NewReader(`{"conversationId":"conv-silent-3","terminationReason":"NO_TOOL_CALL"}`), &out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("auto-removed uninstall should not nag Stop, got %q", out.String())
	}
}

func TestClassifyCommandExtractsMatchedSubcommandOnly(t *testing.T) {
	det := ClassifyCommand(`Set-Location D:\ideaRep\kitatlas; go test ./...; winget install GitHub.cli --silent`)
	if det.Kind != EventInstall || det.Method != "winget" {
		t.Fatalf("unexpected detection: %+v", det)
	}
	if strings.Contains(det.Command, "Set-Location") || strings.Contains(det.Command, "go test") {
		t.Fatalf("expected only matched install subcommand, got %q", det.Command)
	}
	if det.Command != "winget install GitHub.cli --silent" {
		t.Fatalf("got command %q, want %q", det.Command, "winget install GitHub.cli --silent")
	}
}

func TestAutoCaptureNeverDegradesCuratedAsset(t *testing.T) {
	storeHome := t.TempDir()
	binDir := filepath.Join(t.TempDir(), "gh", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binName := "gh"
	if os.PathSeparator == '\\' {
		binName = "gh.exe"
	}
	binPath := filepath.Join(binDir, binName)
	if err := os.WriteFile(binPath, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	st, err := store.Open(storeHome)
	if err != nil {
		t.Fatal(err)
	}
	origTime := "2026-12-07T14:25:16Z"
	curated := model.Asset{
		ID:          "local:app:github-cli-gh",
		Name:        "GitHub CLI (gh)",
		Kind:        model.KindApp,
		Source:      "manual",
		Harness:     "local",
		Path:        binPath,
		InstalledAt: origTime,
		UpdatedAt:   origTime,
		Summary:     "Official GitHub command-line tool",
		Usage:       "gh status | gh repo list",
		InstalledBy: "antigravity",
		Tags:        []string{"github", "cli"},
	}
	if err := st.UpsertManual(curated); err != nil {
		t.Fatal(err)
	}

	det := ClassifyCommand("winget install GitHub.cli")
	if _, err := TryAutoCapture(HandleOptions{Harness: "antigravity", StoreHome: storeHome}, det); err != nil {
		t.Fatalf("TryAutoCapture failed: %v", err)
	}

	reg, err := st.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg) != 1 {
		t.Fatalf("expected 1 merged asset, got %d: %+v", len(reg), reg)
	}
	got := reg[0]
	if got.Name != "GitHub CLI (gh)" {
		t.Fatalf("curated Name was overwritten: got %q", got.Name)
	}
	if got.Summary != "Official GitHub command-line tool" {
		t.Fatalf("curated Summary was overwritten: got %q", got.Summary)
	}
	if got.InstalledAt != origTime {
		t.Fatalf("curated InstalledAt was overwritten: got %q, want %q", got.InstalledAt, origTime)
	}
	if got.Uninstall == "" {
		t.Fatalf("expected missing Uninstall field to be backfilled")
	}
}

func TestAutoCaptureEnrichesGUIInstallerFromWindowsRegistry(t *testing.T) {
	origFn := queryInstalledAppsFn
	defer func() { queryInstalledAppsFn = origFn }()
	queryInstalledAppsFn = func(ctx context.Context) []sysprobe.InstalledAppEntry {
		return []sysprobe.InstalledAppEntry{
			{
				DisplayName:     "Google Drive",
				DisplayVersion:  "134.0.1.0",
				InstallLocation: `C:\Program Files\Google\Drive File Stream\134.0.1.0\GoogleDriveFS.exe`,
				UninstallString: `C:\Program Files\Google\Drive File Stream\134.0.1.0\uninstall.exe`,
			},
		}
	}

	storeHome := t.TempDir()
	det := ClassifyCommand(`D:\Downloads\GoogleDriveSetup.exe --silent`)
	if det.Kind != EventInstall || det.Method != "installer" {
		t.Fatalf("unexpected detection: %+v", det)
	}
	outcome, err := TryAutoCapture(HandleOptions{Harness: "antigravity", StoreHome: storeHome}, det)
	if err != nil {
		t.Fatalf("TryAutoCapture failed: %v", err)
	}
	if !outcome.Resolved {
		t.Fatalf("expected GUI installer to be resolved via registry, got %+v", outcome)
	}

	st, err := store.Open(storeHome)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := st.LoadRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if len(reg) != 1 {
		t.Fatalf("expected 1 asset, got %d", len(reg))
	}
	if reg[0].Name != "Google Drive" {
		t.Fatalf("expected DisplayName 'Google Drive', got %q", reg[0].Name)
	}
	if reg[0].Uninstall != `C:\Program Files\Google\Drive File Stream\134.0.1.0\uninstall.exe` {
		t.Fatalf("unexpected UninstallString: %q", reg[0].Uninstall)
	}
	if reg[0].InstallRoot != `C:\Program Files\Google\Drive File Stream\134.0.1.0` {
		t.Fatalf("expected registry InstallRoot preserved for Program Files app, got %q", reg[0].InstallRoot)
	}
}
