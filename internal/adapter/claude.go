package adapter

import (
	"encoding/json"
	"path/filepath"
)

type claudeAdapter struct{}

func (claudeAdapter) ID() string { return "claude-code" }

func claudeBase(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, ".claude")
	}
	return filepath.Join(opts.HomeDir, ".claude")
}

func claudeRulePath(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, "CLAUDE.md")
	}
	return filepath.Join(opts.HomeDir, ".claude", "CLAUDE.md")
}

func claudeMCPPath(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, ".mcp.json")
	}
	return filepath.Join(opts.HomeDir, ".claude.json")
}

func (claudeAdapter) Plug(opts PlugOptions) ([]Action, error) {
	base := claudeBase(opts)
	plugDir := filepath.Join(base, "plugins", "kitatlas")
	var actions []Action

	// 1. Native Claude Code plugin bundle (.claude-plugin/plugin.json + hooks/hooks.json + skills/)
	manifest := map[string]any{
		"name":        "kitatlas",
		"version":     opts.versionOrDefault(),
		"description": "Local-First AI & Dev Asset Atlas — low-token lookup & post-install tracking.",
		"repository":  "https://github.com/SuperWeili/kitatlas",
	}
	mBytes, _ := json.MarshalIndent(manifest, "", "  ")
	mBytes = append(mBytes, '\n')
	a, err := writeOwnedFile(filepath.Join(plugDir, ".claude-plugin", "plugin.json"), mBytes, opts.DryRun, "Write Claude Code plugin manifest")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	hooks := map[string]any{
		"hooks": map[string]any{
			"PostToolUse": []map[string]any{
				{
					"matcher": "Bash",
					"hooks": []map[string]any{
						{"type": "command", "command": formatHookCmd(opts, "claude-code", "post-tool"), "timeout": 5},
					},
				},
			},
			"Stop": []map[string]any{
				{
					"hooks": []map[string]any{
						{"type": "command", "command": formatHookCmd(opts, "claude-code", "stop"), "timeout": 5},
					},
				},
			},
		},
	}
	hBytes, _ := json.MarshalIndent(hooks, "", "  ")
	hBytes = append(hBytes, '\n')
	a, err = writeOwnedFile(filepath.Join(plugDir, "hooks", "hooks.json"), hBytes, opts.DryRun, "Write Claude Code PostToolUse & Stop hooks")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	skillContent := []byte(SkillMarkdown("claude-code", opts))
	a, err = writeOwnedFile(filepath.Join(plugDir, "skills", "kitatlas", "SKILL.md"), skillContent, opts.DryRun, "Write Claude plugin SKILL.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 2. Direct skill discovery path (~/.claude/skills/kitatlas/SKILL.md)
	a, err = writeOwnedFile(filepath.Join(base, "skills", "kitatlas", "SKILL.md"), skillContent, opts.DryRun, "Write Claude Code direct SKILL.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 3. Non-destructive marked 4-line rule in CLAUDE.md
	rActs, err := upsertMarkedBlock(claudeRulePath(opts), mdStartMarker, mdEndMarker, RuleMarkdown("claude-code", opts), opts.DryRun, "Merge 4-line KitAtlas rule into CLAUDE.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, rActs...)

	// 4. Optional MCP registration
	if opts.WithMCP {
		mcpActs, err := upsertMCPServerJSON(claudeMCPPath(opts), opts)
		if err != nil {
			return nil, err
		}
		actions = append(actions, mcpActs...)
	}
	return actions, nil
}

func (claudeAdapter) Unplug(opts PlugOptions) ([]Action, error) {
	base := claudeBase(opts)
	var actions []Action

	if act, err := removePathSafe(filepath.Join(base, "plugins", "kitatlas"), opts.DryRun, "Remove Claude Code KitAtlas plugin"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removePathSafe(filepath.Join(base, "skills", "kitatlas"), opts.DryRun, "Remove Claude Code KitAtlas skill"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removeMarkedBlock(claudeRulePath(opts), mdStartMarker, mdEndMarker, opts.DryRun, "Remove KitAtlas rule block from CLAUDE.md"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removeMCPServerJSON(claudeMCPPath(opts), opts.DryRun); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	return actions, nil
}
