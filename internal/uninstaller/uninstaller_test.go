package uninstaller

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func TestPlanAndExecuteSkillAndPluginTrash(t *testing.T) {
	home := t.TempDir()
	skillDir := filepath.Join(home, ".agents", "skills", "demo-skill")
	skillFile := filepath.Join(skillDir, "SKILL.md")
	mustMkWrite(t, skillFile, "---\nname: demo-skill\n---\n")

	pluginDir := filepath.Join(home, ".gemini", "config", "plugins", "other-plugin")
	mustMkWrite(t, filepath.Join(pluginDir, "plugin.json"), `{"name":"other-plugin"}`)

	selfPluginDir := filepath.Join(home, ".gemini", "config", "plugins", "kitatlas")
	mustMkWrite(t, filepath.Join(selfPluginDir, "plugin.json"), `{"name":"kitatlas"}`)

	builtinSkill := filepath.Join(home, ".gemini", "antigravity", "builtin", "skills", "core", "SKILL.md")
	mustMkWrite(t, builtinSkill, "core")

	var trashed []string
	opts := Options{
		HomeDir: home,
		TrashFn: func(p string) error {
			trashed = append(trashed, p)
			return os.RemoveAll(p)
		},
	}

	// 1. User skill resolves to skill directory (not just SKILL.md) and uninstalls cleanly.
	skillAsset := model.Asset{ID: "antigravity:skill:demo-skill", Name: "demo-skill", Kind: model.KindSkill, Path: skillFile}
	pSkill := BuildPlan(skillAsset, opts)
	if !pSkill.CanUninstall || pSkill.Action != ActionTrashDir || pSkill.TargetPath != skillDir || !pSkill.Reversible {
		t.Fatalf("unexpected skill plan: %+v", pSkill)
	}
	if _, err := Execute(context.Background(), skillAsset, opts); err != nil {
		t.Fatalf("execute skill uninstall: %v", err)
	}
	if _, err := os.Stat(skillDir); !os.IsNotExist(err) {
		t.Fatal("expected skillDir removed")
	}

	// 2. Third-party plugin uninstalls cleanly; self kitatlas & builtin skill are blocked.
	plugAsset := model.Asset{ID: "antigravity:plugin:other-plugin", Name: "other-plugin", Kind: model.KindPlugin, Path: pluginDir}
	pPlug := BuildPlan(plugAsset, opts)
	if !pPlug.CanUninstall || pPlug.Action != ActionTrashDir || pPlug.TargetPath != pluginDir {
		t.Fatalf("unexpected plugin plan: %+v", pPlug)
	}
	if _, err := Execute(context.Background(), plugAsset, opts); err != nil {
		t.Fatalf("execute plugin uninstall: %v", err)
	}

	selfPlan := BuildPlan(model.Asset{ID: "antigravity:plugin:kitatlas", Name: "KitAtlas", Kind: model.KindPlugin, Path: selfPluginDir}, opts)
	if selfPlan.CanUninstall {
		t.Fatalf("kitatlas self-plugin must be blocked from one-click uninstall: %+v", selfPlan)
	}

	builtinPlan := BuildPlan(model.Asset{ID: "antigravity:skill:core", Name: "core", Kind: model.KindSkill, Path: builtinSkill}, opts)
	if builtinPlan.CanUninstall {
		t.Fatalf("builtin skill must be blocked: %+v", builtinPlan)
	}

	if len(trashed) != 2 {
		t.Fatalf("expected 2 trashed dirs, got %v", trashed)
	}
}

func TestRemoveMCPFromJSONAndCodexTOML(t *testing.T) {
	dir := t.TempDir()

	// 1. JSON MCP config preserves sibling MCP & creates .kitatlas.bak.
	jsonPath := filepath.Join(dir, "mcp_config.json")
	mustMkWrite(t, jsonPath, `{
  "mcpServers": {
    "keep-me": {"command": "node", "args": ["keep.js"]},
    "drop-me": {"command": "npx", "args": ["drop"]}
  }
}
`)
	mcpJSON := model.Asset{ID: "antigravity:mcp:drop-me", Name: "drop-me", Kind: model.KindMCP, Path: jsonPath}
	resJSON, err := Execute(context.Background(), mcpJSON, Options{HomeDir: dir})
	if err != nil {
		t.Fatalf("JSON MCP uninstall failed: %v", err)
	}
	if resJSON.BackupPath == "" {
		t.Fatal("expected .kitatlas.bak backup path")
	}
	afterJSON := mustReadStr(t, jsonPath)
	if strings.Contains(afterJSON, "drop-me") || !strings.Contains(afterJSON, "keep-me") {
		t.Fatalf("unexpected JSON after MCP removal:\n%s", afterJSON)
	}
	if _, err := os.Stat(jsonPath + ".kitatlas.bak"); err != nil {
		t.Fatal("expected JSON backup file")
	}

	// 2. Codex TOML MCP config removes target section + nested .env subtable while keeping comments & sibling MCP.
	tomlPath := filepath.Join(dir, "config.toml")
	mustMkWrite(t, tomlPath, `# User comment preserved
model = "o3"

[mcp_servers.rea]
command = "rea-mcp"

[mcp_servers.node_repl]
command = "node"
args = ["repl.js"]

[mcp_servers.node_repl.env]
DEBUG = "1"

[features]
codex_hooks = true
`)
	mcpTOML := model.Asset{ID: "codex:mcp:node_repl", Name: "node_repl", Kind: model.KindMCP, Path: tomlPath}
	if _, err := Execute(context.Background(), mcpTOML, Options{HomeDir: dir}); err != nil {
		t.Fatalf("TOML MCP uninstall failed: %v", err)
	}
	afterTOML := mustReadStr(t, tomlPath)
	if strings.Contains(afterTOML, "node_repl") || strings.Contains(afterTOML, `DEBUG = "1"`) {
		t.Fatalf("target TOML MCP section not removed:\n%s", afterTOML)
	}
	if !strings.Contains(afterTOML, "# User comment preserved") || !strings.Contains(afterTOML, "[mcp_servers.rea]") || !strings.Contains(afterTOML, "codex_hooks = true") {
		t.Fatalf("sibling TOML content damaged:\n%s", afterTOML)
	}
}

func TestPortableToolRootAndProtectedBlocklist(t *testing.T) {
	home := t.TempDir()
	storeHome := filepath.Join(home, "kitatlas-store")
	ghBin := filepath.Join(home, "Tools", "gh", "bin", "gh.exe")
	mustMkWrite(t, ghBin, "exe")

	opts := Options{
		HomeDir:   home,
		StoreHome: storeHome,
		TrashFn:   func(p string) error { return os.RemoveAll(p) },
	}

	// Portable zip-extract binary inside <tool>/bin/<exe> resolves up to <tool> folder.
	ghAsset := model.Asset{
		ID:            "local:app:gh",
		Name:          "GitHub CLI (gh)",
		Kind:          model.KindApp,
		Source:        "manual",
		Path:          ghBin,
		InstallMethod: "zip-extract",
		EnvKeys:       []string{"PATH"},
	}
	plan := BuildPlan(ghAsset, opts)
	wantRoot := filepath.Join(home, "Tools", "gh")
	if !plan.CanUninstall || plan.Action != ActionTrashDir || plan.TargetPath != wantRoot {
		t.Fatalf("expected portable root %q, got %+v", wantRoot, plan)
	}

	// System auto-probed runtime is blocked from blind folder trash.
	sysNode := model.Asset{ID: "local:runtime:node", Name: "Node.js", Kind: model.KindRuntime, Source: "auto", Scope: "system", Path: ghBin}
	if p := BuildPlan(sysNode, opts); p.CanUninstall {
		t.Fatalf("system auto runtime should be blocked: %+v", p)
	}

	// Protected paths must ALWAYS be blocked.
	for _, bad := range []string{
		home,
		storeHome,
		filepath.Join(home, ".gemini"),
		filepath.Join(home, "Desktop"),
		`C:\`,
		`C:\Windows\System32\cmd.exe`,
		`C:\Program Files\Git\cmd\git.exe`,
		`\\evil\share\foo.exe`,
	} {
		if !isProtectedPath(bad, home, storeHome) {
			t.Errorf("expected protected path %q to be blocked", bad)
		}
	}
}

func TestPackageManagerWhitelistAndInjectionRejection(t *testing.T) {
	var ran []string
	opts := Options{
		HomeDir: t.TempDir(),
		ExecFn: func(_ context.Context, name string, args ...string) ([]byte, error) {
			ran = append([]string{name}, args...)
			return []byte("Successfully uninstalled"), nil
		},
	}

	good := model.Asset{
		ID:            "local:app:ffmpeg",
		Name:          "FFmpeg",
		Kind:          model.KindApp,
		Source:        "manual",
		Path:          `D:\Tools\ffmpeg`,
		InstallMethod: "winget",
		Uninstall:     "winget uninstall Gyan.FFmpeg",
	}
	plan := BuildPlan(good, opts)
	wantCmd := []string{"winget", "uninstall", "--id", "Gyan.FFmpeg", "--silent", "--accept-source-agreements"}
	if !plan.CanUninstall || plan.Action != ActionPkgManager || !reflect.DeepEqual(plan.Command, wantCmd) {
		t.Fatalf("unexpected winget plan: %+v", plan)
	}
	if _, err := Execute(context.Background(), good, opts); err != nil {
		t.Fatalf("execute winget failed: %v", err)
	}
	if !reflect.DeepEqual(ran, wantCmd) {
		t.Fatalf("executed %v, want %v", ran, wantCmd)
	}

	// Malicious shell injection in Uninstall field must NOT become a pkg_manager command.
	bad := model.Asset{
		ID:            "local:app:evil",
		Name:          "bad; rm -rf /",
		Kind:          model.KindApp,
		Source:        "manual",
		Path:          "https://example.com",
		InstallMethod: "npm-global",
		Uninstall:     "npm uninstall -g foo;calc.exe",
	}
	if p := BuildPlan(bad, opts); p.CanUninstall {
		t.Fatalf("injection payload must be blocked, got %+v", p)
	}
}

func TestBuildDeepPlanAndSelectedExecution(t *testing.T) {
	home := t.TempDir()
	storeHome := filepath.Join(home, "kitatlas-store")
	appRoot := filepath.Join(home, "PhoneBox")
	appExe := filepath.Join(appRoot, "app", "PhoneBoxAgent.exe")
	mustMkWrite(t, appExe, strings.Repeat("A", 4096))

	var trashed []string
	opts := Options{
		HomeDir:          home,
		StoreHome:        storeHome,
		SkipOSInspect:    true,
		SkipProcessProbe: true,
		TrashFn: func(p string) error {
			trashed = append(trashed, p)
			return os.RemoveAll(p)
		},
	}

	asset := model.Asset{
		ID:            "local:app:phonebox",
		Name:          "PhoneBox",
		Kind:          model.KindApp,
		Source:        "manual",
		Path:          appExe,
		InstallMethod: "zip-extract",
	}
	deep := BuildDeepPlan(context.Background(), asset, opts)
	if !deep.CanUninstall || deep.TargetPath != appRoot || deep.TotalBytes != 4096 {
		t.Fatalf("unexpected deep plan: %+v", deep)
	}
	if len(deep.Items) == 0 || deep.Items[0].ID != "root" || deep.Items[0].Bytes != 4096 || !deep.Items[0].Checked {
		t.Fatalf("unexpected deep items: %+v", deep.Items)
	}

	// Executing with unknown/non-existent IDs must fail safely without deleting anything.
	if _, err := ExecuteSelected(context.Background(), asset, []string{"bogus-id"}, opts); err == nil {
		t.Fatal("expected error when no valid items selected")
	}
	if len(trashed) != 0 {
		t.Fatalf("nothing should be trashed on bogus selection: %v", trashed)
	}

	// Executing with verified "root" ID trashes the entire appRoot (not just .exe).
	res, err := ExecuteSelected(context.Background(), asset, []string{"root"}, opts)
	if err != nil {
		t.Fatalf("ExecuteSelected failed: %v", err)
	}
	if len(trashed) != 1 || trashed[0] != appRoot {
		t.Fatalf("expected entire root %q trashed, got %v", appRoot, trashed)
	}
	if len(res.Steps) != 1 || !res.Steps[0].OK {
		t.Fatalf("unexpected steps: %+v", res.Steps)
	}

	// Verify ExecuteSelected automatically recorded history.json with reclaimed bytes.
	hist, err := LoadHistory(storeHome)
	if err != nil || len(hist) != 1 || hist[0].AssetName != "PhoneBox" || hist[0].ReclaimedBytes != 4096 {
		t.Fatalf("expected 1 history record for PhoneBox, got err=%v hist=%+v", err, hist)
	}
}

func TestToggleMCPJSONAndTOML(t *testing.T) {
	dir := t.TempDir()

	// 1. JSON toggle preserves local env secret untouched and toggles "disabled" cleanly.
	jsonCfg := filepath.Join(dir, "mcp_config.json")
	mustMkWrite(t, jsonCfg, `{
  "otherKey": 123,
  "mcpServers": {
    "demo": {
      "command": "npx",
      "args": ["-y", "demo-mcp"],
      "env": {"API_KEY": "sk-local-only-keep-intact"}
    },
    "kitatlas": {
      "command": "kitatlas"
    }
  }
}`)
	demo := model.Asset{ID: "antigravity:mcp:demo", Name: "demo", Kind: model.KindMCP, Path: jsonCfg}
	if _, err := ToggleMCP(demo, false); err != nil {
		t.Fatalf("disable JSON MCP failed: %v", err)
	}
	afterDisable := mustReadStr(t, jsonCfg)
	if !strings.Contains(afterDisable, `"disabled": true`) || !strings.Contains(afterDisable, "sk-local-only-keep-intact") || !strings.Contains(afterDisable, `"otherKey": 123`) {
		t.Fatalf("unexpected JSON after disable:\n%s", afterDisable)
	}
	if _, err := ToggleMCP(demo, true); err != nil {
		t.Fatalf("enable JSON MCP failed: %v", err)
	}
	afterEnable := mustReadStr(t, jsonCfg)
	if strings.Contains(afterEnable, `"disabled"`) || !strings.Contains(afterEnable, "sk-local-only-keep-intact") {
		t.Fatalf("unexpected JSON after re-enable:\n%s", afterEnable)
	}

	// 2. Self-protection: KitAtlas MCP cannot be disabled from the dashboard.
	self := model.Asset{ID: "antigravity:mcp:kitatlas", Name: "kitatlas", Kind: model.KindMCP, Path: jsonCfg}
	if _, err := ToggleMCP(self, false); err == nil {
		t.Fatal("expected error blocking disabling kitatlas MCP")
	}

	// 3. Codex TOML toggle preserves comments and sibling servers.
	tomlCfg := filepath.Join(dir, "config.toml")
	mustMkWrite(t, tomlCfg, `# Codex config
[mcp_servers.alpha]
command = "npx"
args = ["-y", "alpha"]

[mcp_servers.beta]
command = "uvx"
enabled = true
`)
	alpha := model.Asset{ID: "codex:mcp:alpha", Name: "alpha", Kind: model.KindMCP, Path: tomlCfg}
	if _, err := ToggleMCP(alpha, false); err != nil {
		t.Fatalf("disable TOML MCP failed: %v", err)
	}
	tomlDisabled := mustReadStr(t, tomlCfg)
	if !strings.Contains(tomlDisabled, "enabled = false") || !strings.Contains(tomlDisabled, "# Codex config") || !strings.Contains(tomlDisabled, "[mcp_servers.beta]") {
		t.Fatalf("unexpected TOML after disable:\n%s", tomlDisabled)
	}
	if _, err := ToggleMCP(alpha, true); err != nil {
		t.Fatalf("enable TOML MCP failed: %v", err)
	}
	tomlEnabled := mustReadStr(t, tomlCfg)
	if strings.Contains(tomlEnabled, "enabled = false") || !strings.Contains(tomlEnabled, "enabled = true") {
		t.Fatalf("unexpected TOML after re-enable:\n%s", tomlEnabled)
	}
}

func TestUninstallHistoryZeroSecret(t *testing.T) {
	storeHome := t.TempDir()
	err := AppendHistory(storeHome, UninstallRecord{
		AssetName:   "DemoJDK",
		Kind:        model.KindRuntime,
		RemovedPath: []string{`D:\jdk17\bin`},
		RemovedEnv: map[string]string{
			"JAVA_HOME":      `D:\jdk17\jdk-17.0.12`,
			"OPENAI_API_KEY": "sk-proj-secret12345678901234567890",
			"CUSTOM_VAR":     "ghp_1234567890abcdefghijklmnopqrstuv",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := LoadHistory(storeHome)
	if err != nil || len(list) != 1 {
		t.Fatalf("unexpected history: %v %+v", err, list)
	}
	if list[0].RemovedEnv["JAVA_HOME"] != `D:\jdk17\jdk-17.0.12` {
		t.Fatalf("expected non-secret JAVA_HOME kept, got %+v", list[0].RemovedEnv)
	}
	if _, leaked := list[0].RemovedEnv["OPENAI_API_KEY"]; leaked {
		t.Fatal("OPENAI_API_KEY must never be stored in history.json")
	}
	if _, leaked := list[0].RemovedEnv["CUSTOM_VAR"]; leaked {
		t.Fatal("suspicious token value must never be stored in history.json")
	}
}

func TestExecutePlanRunsRegistryUninstallerCommand(t *testing.T) {
	root := filepath.Join(t.TempDir(), "DemoApp")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	asset := model.Asset{ID: "local:app:demo", Name: "DemoApp", Kind: model.KindApp, Path: root, InstallRoot: root}
	plan := Plan{
		AssetID:      asset.ID,
		AssetName:    asset.Name,
		CanUninstall: true,
		Action:       ActionTrashDir,
		TargetPath:   root,
		Items: []CleanupItem{
			{
				ID:         "uninstaller:registry",
				Category:   CatUninstaller,
				Label:      "运行官方卸载程序：DemoApp",
				TargetPath: `C:\Program Files\DemoApp\uninstall.exe`,
				Command:    []string{`C:\Program Files\DemoApp\uninstall.exe`, "/S"},
				Checked:    true,
			},
			{
				ID:         "root",
				Category:   CatFiles,
				Label:      "整目录移入回收站",
				TargetPath: root,
				Checked:    true,
			},
		},
	}

	var gotName string
	var gotArgs []string
	var trashed string
	res, err := executePlan(context.Background(), asset, plan, nil, Options{
		StoreHome: t.TempDir(),
		ExecFn: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			gotName = name
			gotArgs = args
			return []byte("ok"), nil
		},
		TrashFn: func(p string) error {
			trashed = p
			return os.RemoveAll(p)
		},
	})
	if err != nil {
		t.Fatalf("ExecutePlan failed: %v", err)
	}
	if gotName != `C:\Program Files\DemoApp\uninstall.exe` || len(gotArgs) != 1 || gotArgs[0] != "/S" {
		t.Fatalf("unexpected uninstaller invocation: name=%q args=%v", gotName, gotArgs)
	}
	if trashed != root || len(res.Steps) != 2 {
		t.Fatalf("unexpected trash/steps: trashed=%q steps=%+v", trashed, res.Steps)
	}
}

func TestSanitizeEnvBackupMapZeroSecret(t *testing.T) {
	safe := sanitizeEnvBackupMap(map[string]string{
		"Path":              `D:\Tools\gh\bin;D:\go\bin`,
		"JAVA_HOME":         `D:\jdk17\jdk-17.0.12`,
		"OPENAI_API_KEY":    "sk-proj-secret12345678901234567890",
		"MY_CUSTOM_TOKEN":   "plain-but-secret-key-name",
		"UNEXPECTED_HEADER": "ghp_1234567890abcdefghijklmnopqrstuv",
	})
	if safe["Path"] == "" || safe["JAVA_HOME"] != `D:\jdk17\jdk-17.0.12` {
		t.Fatalf("expected non-secret env vars preserved, got %+v", safe)
	}
	for _, k := range []string{"OPENAI_API_KEY", "MY_CUSTOM_TOKEN", "UNEXPECTED_HEADER"} {
		if _, leaked := safe[k]; leaked {
			t.Fatalf("secret env var %q must be stripped from backup snapshot", k)
		}
	}
}

func TestProtectedDirOfficialUninstallerFallback(t *testing.T) {
	home := t.TempDir()
	storeHome := filepath.Join(home, "kitatlas-store")
	// Simulate an asset whose path is under protected storeHome (works identically on all OSes without touching C:\Program Files).
	protectedExe := filepath.Join(storeHome, "app.exe")
	fakeUnins := filepath.Join(t.TempDir(), "uninstall.exe")
	mustMkWrite(t, protectedExe, "app")
	mustMkWrite(t, fakeUnins, "unins")

	// 1. Without a valid official uninstaller, protected path stays strictly blocked.
	blockedAsset := model.Asset{
		ID:          "local:app:prot-blocked",
		Name:        "ProtBlocked",
		Kind:        model.KindApp,
		Source:      "manual",
		Path:        protectedExe,
		InstallRoot: storeHome,
		Uninstall:   "Delete " + storeHome,
	}
	if p := BuildPlan(blockedAsset, Options{HomeDir: home, StoreHome: storeHome}); p.CanUninstall {
		t.Fatalf("protected asset with prose uninstall must stay blocked: %+v", p)
	}

	// 2. With a real verified official uninstaller .exe (or msiexec /x), ActionOfficialUninstaller is planned with ZERO CatFiles steps.
	var ran []string
	var trashed []string
	opts := Options{
		HomeDir:          home,
		StoreHome:        storeHome,
		SkipOSInspect:    true,
		SkipProcessProbe: true,
		ExecFn: func(_ context.Context, name string, args ...string) ([]byte, error) {
			ran = append([]string{name}, args...)
			return []byte("ok"), nil
		},
		TrashFn: func(p string) error {
			trashed = append(trashed, p)
			return nil
		},
	}
	officialAsset := model.Asset{
		ID:            "local:app:prot-official",
		Name:          "ProtOfficial",
		Kind:          model.KindApp,
		Source:        "manual",
		Path:          protectedExe,
		InstallRoot:   storeHome,
		InstallMethod: "installer",
		Uninstall:     `"` + fakeUnins + `" /S`,
	}
	deep := BuildDeepPlan(context.Background(), officialAsset, opts)
	if !deep.CanUninstall || deep.Action != ActionOfficialUninstaller || len(deep.Items) != 1 || deep.Items[0].Category != CatUninstaller {
		t.Fatalf("unexpected official uninstaller deep plan: %+v", deep)
	}
	if _, err := Execute(context.Background(), officialAsset, opts); err != nil {
		t.Fatalf("execute official uninstaller failed: %v", err)
	}
	if len(trashed) != 0 {
		t.Fatalf("official uninstaller must NEVER trash protected directory, got %v", trashed)
	}
	if !reflect.DeepEqual(ran, []string{fakeUnins, "/S"}) {
		t.Fatalf("executed %v, want %v", ran, []string{fakeUnins, "/S"})
	}

	// 3. msiexec /I {GUID} normalized to /x works too; cmd.exe is rejected.
	msiAsset := model.Asset{
		ID:          "local:app:prot-msi",
		Name:        "ProtMSI",
		Kind:        model.KindApp,
		Source:      "manual",
		Path:        protectedExe,
		InstallRoot: storeHome,
		Uninstall:   "msiexec /I {12345678-1234-1234-1234-1234567890AB} /qn",
	}
	msiPlan := BuildPlan(msiAsset, opts)
	if !msiPlan.CanUninstall || msiPlan.Action != ActionOfficialUninstaller || !reflect.DeepEqual(msiPlan.Command, []string{"msiexec.exe", "/x", "{12345678-1234-1234-1234-1234567890AB}", "/qn"}) {
		t.Fatalf("unexpected msiexec plan: %+v", msiPlan)
	}
}

func TestAdditionalPkgManagersAndPkgManagerStopRoot(t *testing.T) {
	home := t.TempDir()
	cases := []struct {
		method    string
		uninstall string
		wantCmd   []string
	}{
		{"choco", "choco uninstall jq", []string{"choco", "uninstall", "jq", "-y"}},
		{"pnpm-global", "pnpm remove -g @openai/codex", []string{"pnpm", "remove", "-g", "@openai/codex"}},
		{"bun-global", "bun remove -g tsx", []string{"bun", "remove", "-g", "tsx"}},
		{"cargo-install", "cargo uninstall ripgrep", []string{"cargo", "uninstall", "ripgrep"}},
	}
	for _, tc := range cases {
		a := model.Asset{
			ID:            "local:app:" + tc.method,
			Name:          "demo",
			Kind:          model.KindApp,
			Source:        "manual",
			InstallMethod: tc.method,
			Uninstall:     tc.uninstall,
		}
		p := BuildPlan(a, Options{HomeDir: home})
		if !p.CanUninstall || p.Action != ActionPkgManager || !reflect.DeepEqual(p.Command, tc.wantCmd) {
			t.Fatalf("method %s: got plan %+v, want cmd %v", tc.method, p, tc.wantCmd)
		}
	}

	// Verify ActionPkgManager passes resolved install root (not single exe file) to StopProcFn.
	pkgRoot := filepath.Join(home, "scoop", "apps", "demo", "current")
	pkgExe := filepath.Join(pkgRoot, "bin", "demo.exe")
	mustMkWrite(t, pkgExe, "bin")

	var stoppedRoot string
	pkgAsset := model.Asset{
		ID:            "local:app:demo-scoop",
		Name:          "demo",
		Kind:          model.KindApp,
		Source:        "manual",
		Path:          pkgExe,
		InstallMethod: "scoop",
		Uninstall:     "scoop uninstall demo",
	}
	plan := BuildPlan(pkgAsset, Options{HomeDir: home})
	plan.Items = []CleanupItem{
		{ID: "proc:999", Category: CatProcess, Label: "worker", PID: 999, Checked: true},
		{ID: "pkg_manager", Category: CatPkgManager, Label: "scoop", Command: plan.Command, Checked: true},
	}
	_, err := executePlan(context.Background(), pkgAsset, plan, nil, Options{
		HomeDir: home,
		StopProcFn: func(_ context.Context, root string, pids []int) ([]int, error) {
			stoppedRoot = root
			return pids, nil
		},
		ExecFn: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return []byte("ok"), nil
		},
	})
	if err != nil {
		t.Fatalf("executePlan failed: %v", err)
	}
	if stoppedRoot != pkgRoot {
		t.Fatalf("StopProcFn got root %q, want %q", stoppedRoot, pkgRoot)
	}
}

func mustMkWrite(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustReadStr(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
