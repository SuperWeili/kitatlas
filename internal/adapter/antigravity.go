package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type antigravityAdapter struct{}

func (antigravityAdapter) ID() string { return "antigravity" }

func agyPluginDir(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, ".agents", "plugins", "kitatlas")
	}
	return filepath.Join(opts.HomeDir, ".gemini", "config", "plugins", "kitatlas")
}

func (antigravityAdapter) Plug(opts PlugOptions) ([]Action, error) {
	dir := agyPluginDir(opts)
	var actions []Action

	// 1. plugin.json (native Antigravity plugin manifest; toggleable in AGY UI)
	manifest := map[string]any{
		"name":        "kitatlas",
		"displayName": "KitAtlas",
		"version":     opts.versionOrDefault(),
		"description": "Local-First AI install manager & asset atlas — auto-record every AI software/MCP/skill install, inspect disk & usage receipts, and one-click deep uninstall.",
		"logo":        "assets/logo.svg",
		"author":      "SuperWeili",
		"homepage":    "https://github.com/SuperWeili/kitatlas",
		"repository":  "https://github.com/SuperWeili/kitatlas",
		"suggestedPrompts": []string{
			"打开 KitAtlas 安装管理看板",
			"查看本机通过 AI 安装了哪些软件和工具，以及各占多少硬盘空间",
			"检查本机重复或失效的 MCP 和 Skill 并给出清理建议",
		},
	}
	mBytes, _ := json.MarshalIndent(manifest, "", "  ")
	mBytes = append(mBytes, '\n')
	a, err := writeOwnedFile(filepath.Join(dir, "plugin.json"), mBytes, opts.DryRun, "Write Antigravity plugin manifest (with logo & starter prompts)")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 1b. assets/logo.svg (dual-theme square icon for Antigravity Plugins UI)
	a, err = writeOwnedFile(filepath.Join(dir, "assets", "logo.svg"), []byte(kitAtlasLogoSVG), opts.DryRun, "Write KitAtlas plugin SVG logo")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 2. hooks.json at plugin ROOT (strictly required by Antigravity native plugin discovery)
	hooks := map[string]any{
		"kitatlas-tracker": map[string]any{
			"PostToolUse": []map[string]any{
				{
					"matcher": "run_command",
					"hooks": []map[string]any{
						{
							"type":    "command",
							"command": formatHookCmd(opts, "antigravity", "post-tool"),
							"timeout": 5,
						},
					},
				},
			},
			"Stop": []map[string]any{
				{
					"type":    "command",
					"command": formatHookCmd(opts, "antigravity", "stop"),
					"timeout": 5,
				},
			},
		},
	}
	hBytes, _ := json.MarshalIndent(hooks, "", "  ")
	hBytes = append(hBytes, '\n')
	a, err = writeOwnedFile(filepath.Join(dir, "hooks.json"), hBytes, opts.DryRun, "Write two-stage anti-forgetting hooks (PostToolUse + Stop)")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 3. rules/AGENTS.md (4-line discipline rule; auto-disabled if plugin is toggled off)
	a, err = writeOwnedFile(filepath.Join(dir, "rules", "AGENTS.md"), []byte(RuleMarkdown("antigravity", opts)), opts.DryRun, "Write 4-line asset discipline rule")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 4. skills/kitatlas/SKILL.md (~60-token progressive skill)
	a, err = writeOwnedFile(filepath.Join(dir, "skills", "kitatlas", "SKILL.md"), []byte(SkillMarkdown("antigravity", opts)), opts.DryRun, "Write progressive KitAtlas SKILL.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 5. Native Antigravity MCP App (provides official left-sidebar "global" + side-pane "aux_pane" entrypoints).
	// Global install enables --ui-only MCP App by default (~35 tokens to model, 0 tokens for app-only UI bridge);
	// passing --with-mcp also exposes kitatlas_find & kitatlas_register to the model.
	// Skipped for --workspace plugins or when --no-sidecar is passed without --with-mcp.
	mcpPath := filepath.Join(dir, "mcp_config.json")
	if opts.WithMCP {
		mcpActs, err := upsertMCPServerJSONMode(mcpPath, opts, false, "Register KitAtlas MCP App + CLI lookup tools (left sidebar + side pane)")
		if err != nil {
			return nil, err
		}
		actions = append(actions, mcpActs...)
	} else if opts.WorkspaceDir == "" && !opts.NoSidecar {
		mcpActs, err := upsertMCPServerJSONMode(mcpPath, opts, true, "Register KitAtlas native MCP App (left sidebar global + side pane, ~35 tokens)")
		if err != nil {
			return nil, err
		}
		actions = append(actions, mcpActs...)
	} else if rem, err := removePathSafe(mcpPath, opts.DryRun, "Remove disabled KitAtlas MCP App config"); err != nil {
		return nil, err
	} else if rem != nil {
		actions = append(actions, *rem)
	}

	// 6. Clean up legacy sidecars/kitatlas directory (superseded by official MCP App global + aux_pane entrypoints)
	// so Antigravity never shows duplicate "KitAtlas" entries or runs two background processes.
	// Delete sidecar.json first so Windows doesn't fail the upgrade if the exiting sidecar still holds the folder CWD.
	legacySidecarDir := filepath.Join(dir, "sidecars")
	legacySidecarJSON := filepath.Join(legacySidecarDir, "kitatlas", "sidecar.json")
	if rem, err := removePathSafe(legacySidecarJSON, opts.DryRun, "Remove superseded legacy sidecar.json (replaced by MCP App)"); err != nil {
		return nil, err
	} else if rem != nil {
		actions = append(actions, *rem)
	}
	if _, err := os.Stat(legacySidecarDir); err == nil {
		if opts.DryRun {
			actions = append(actions, Action{Op: "delete", Path: legacySidecarDir, Summary: "Remove superseded legacy sidecar directory"})
		} else if rerr := os.RemoveAll(legacySidecarDir); rerr == nil {
			actions = append(actions, Action{Op: "delete", Path: legacySidecarDir, Summary: "Remove superseded legacy sidecar directory"})
		} else {
			actions = append(actions, Action{Op: "note", Path: legacySidecarDir, Summary: "Legacy sidecar.json removed; empty sidecars folder will unlock after Antigravity reloads"})
		}
	}

	return actions, nil
}

func (antigravityAdapter) Unplug(opts PlugOptions) ([]Action, error) {
	dir := agyPluginDir(opts)
	act, err := removePathSafe(dir, opts.DryRun, "Remove Antigravity KitAtlas plugin directory")
	if err != nil || act == nil {
		return nil, err
	}
	return []Action{*act}, nil
}
