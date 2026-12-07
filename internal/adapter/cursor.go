package adapter

import "path/filepath"

type cursorAdapter struct{}

func (cursorAdapter) ID() string { return "cursor" }

func cursorBase(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, ".cursor")
	}
	return filepath.Join(opts.HomeDir, ".cursor")
}

func (cursorAdapter) Plug(opts PlugOptions) ([]Action, error) {
	base := cursorBase(opts)
	var actions []Action

	// 1. Progressive SKILL.md
	a, err := writeOwnedFile(filepath.Join(base, "skills", "kitatlas", "SKILL.md"), []byte(SkillMarkdown("cursor", opts)), opts.DryRun, "Write Cursor KitAtlas SKILL.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 2. Dedicated .mdc rule (workspace mode) — isolated file, zero collision with user rules
	if opts.WorkspaceDir != "" {
		a, err = writeOwnedFile(filepath.Join(base, "rules", "kitatlas.mdc"), []byte(CursorMDCRule(opts)), opts.DryRun, "Write Cursor alwaysApply .mdc rule")
		if err != nil {
			return nil, err
		}
		actions = append(actions, a)
	} else {
		actions = append(actions, Action{
			Op:      "note",
			Summary: "For workspace-scoped Cursor alwaysApply rules, also run `kitatlas plug cursor --workspace` inside a repo.",
		})
	}

	// 3. Optional MCP registration
	if opts.WithMCP {
		mcpActs, err := upsertMCPServerJSON(filepath.Join(base, "mcp.json"), opts)
		if err != nil {
			return nil, err
		}
		actions = append(actions, mcpActs...)
	}
	return actions, nil
}

func (cursorAdapter) Unplug(opts PlugOptions) ([]Action, error) {
	base := cursorBase(opts)
	var actions []Action

	if act, err := removePathSafe(filepath.Join(base, "skills", "kitatlas"), opts.DryRun, "Remove Cursor KitAtlas skill"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if opts.WorkspaceDir != "" {
		if act, err := removePathSafe(filepath.Join(base, "rules", "kitatlas.mdc"), opts.DryRun, "Remove Cursor kitatlas.mdc rule"); err != nil {
			return nil, err
		} else if act != nil {
			actions = append(actions, *act)
		}
	}
	if act, err := removeMCPServerJSON(filepath.Join(base, "mcp.json"), opts.DryRun); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	return actions, nil
}
