package adapter

import (
	"encoding/json"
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
		"description": "Local-First AI and Dev Asset Atlas - low-token tool lookup and automatic post-install tracking.",
		"repository":  "https://github.com/SuperWeili/kitatlas",
	}
	mBytes, _ := json.MarshalIndent(manifest, "", "  ")
	mBytes = append(mBytes, '\n')
	a, err := writeOwnedFile(filepath.Join(dir, "plugin.json"), mBytes, opts.DryRun, "Write Antigravity plugin manifest")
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

	// 5. Optional mcp_config.json (only created when --with-mcp is explicitly requested)
	mcpPath := filepath.Join(dir, "mcp_config.json")
	if opts.WithMCP {
		mcpActs, err := upsertMCPServerJSON(mcpPath, opts)
		if err != nil {
			return nil, err
		}
		actions = append(actions, mcpActs...)
	} else if rem, err := removePathSafe(mcpPath, opts.DryRun, "Remove unused optional MCP config"); err != nil {
		return nil, err
	} else if rem != nil {
		actions = append(actions, *rem)
	}

	// 6. Native Antigravity Auxiliary Sidecar Panel (global install only; 0 LLM tokens, ~6 MB idle RAM).
	// Skipped for --workspace plugins so shared Git repos never auto-spawn local background servers.
	sidecarDir := filepath.Join(dir, "sidecars", "kitatlas")
	if opts.WorkspaceDir == "" && !opts.NoSidecar {
		sidecar := map[string]any{
			"command":        opts.effectiveBin(),
			"args":           formatSidecarArgs(opts),
			"restart_policy": "always",
			"display_name":   "KitAtlas",
			"description":    "Local-First AI and Dev Asset Atlas - visual dashboard for Skills, MCPs, Runtimes, token bloat audit, and safe uninstall guides.",
			"has_web_ui":     true,
			"agent_permissions": map[string]any{
				"allows_user_interactions": false,
			},
			"ui_config": map[string]any{
				"display_name": "KitAtlas",
				"views": []map[string]any{
					{
						"path":       "/",
						"entrypoint": "SIDECAR_UI_ENTRYPOINT_AUX_PANE",
						"title":      "KitAtlas",
					},
				},
			},
		}
		sBytes, _ := json.MarshalIndent(sidecar, "", "  ")
		sBytes = append(sBytes, '\n')
		a, err := writeOwnedFile(filepath.Join(sidecarDir, "sidecar.json"), sBytes, opts.DryRun, "Write Antigravity native Web UI sidecar manifest (0 LLM tokens)")
		if err != nil {
			return nil, err
		}
		actions = append(actions, a)
	} else if opts.WorkspaceDir == "" && opts.NoSidecar {
		if rem, err := removePathSafe(sidecarDir, opts.DryRun, "Remove disabled Antigravity sidecar directory"); err != nil {
			return nil, err
		} else if rem != nil {
			actions = append(actions, *rem)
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
