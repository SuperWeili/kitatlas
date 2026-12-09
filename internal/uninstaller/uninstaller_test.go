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
