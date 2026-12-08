package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func claudeSettingsPath(opts PlugOptions) string {
	return filepath.Join(claudeBase(opts), "settings.json")
}

func (claudeAdapter) Plug(opts PlugOptions) ([]Action, error) {
	base := claudeBase(opts)
	plugDir := filepath.Join(base, "plugins", "kitatlas")
	var actions []Action

	// 1. Standard Claude Code plugin manifest (without duplicating SKILL.md inside plugins/skills/)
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

	// 2. Single SKILL.md in direct discovery path (~/.claude/skills/kitatlas/SKILL.md) to prevent duplicate discovery
	a, err = writeOwnedFile(filepath.Join(base, "skills", "kitatlas", "SKILL.md"), []byte(SkillMarkdown("claude-code", opts)), opts.DryRun, "Write single Claude Code SKILL.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 3. Non-destructive merge of PostToolUse & Stop hooks into settings.json (activates immediately out-of-the-box)
	hActs, err := upsertClaudeSettingsHooks(claudeSettingsPath(opts), opts)
	if err != nil {
		return nil, err
	}
	actions = append(actions, hActs...)

	// 4. Non-destructive marked 4-line rule in CLAUDE.md
	rActs, err := upsertMarkedBlock(claudeRulePath(opts), mdStartMarker, mdEndMarker, RuleMarkdown("claude-code", opts), opts.DryRun, "Merge 4-line KitAtlas rule into CLAUDE.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, rActs...)

	// 5. Optional MCP registration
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

	if act, err := removePathSafe(filepath.Join(base, "plugins", "kitatlas"), opts.DryRun, "Remove Claude Code KitAtlas plugin manifest"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removePathSafe(filepath.Join(base, "skills", "kitatlas"), opts.DryRun, "Remove Claude Code KitAtlas skill"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removeClaudeSettingsHooks(claudeSettingsPath(opts), opts.DryRun); err != nil {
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

func upsertClaudeSettingsHooks(path string, opts PlugOptions) ([]Action, error) {
	var actions []Action
	root := make(map[string]any)
	if data, err := os.ReadFile(path); err == nil {
		if bak, berr := backupOnce(path, opts.DryRun); berr != nil {
			return nil, berr
		} else if bak != nil {
			actions = append(actions, *bak)
		}
		if len(strings.TrimSpace(string(data))) > 0 {
			if err := json.Unmarshal(data, &root); err != nil {
				return nil, fmt.Errorf("cannot parse existing %s: %w", path, err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	hooksObj, _ := root["hooks"].(map[string]any)
	if hooksObj == nil {
		hooksObj = make(map[string]any)
	}

	postEntry := map[string]any{
		"matcher": "Bash",
		"hooks": []map[string]any{
			{"type": "command", "command": formatHookCmd(opts, "claude-code", "post-tool"), "timeout": 5},
		},
	}
	stopEntry := map[string]any{
		"hooks": []map[string]any{
			{"type": "command", "command": formatHookCmd(opts, "claude-code", "stop"), "timeout": 5},
		},
	}

	hooksObj["PostToolUse"] = append(stripKitAtlasHookEntries(hooksObj["PostToolUse"]), postEntry)
	hooksObj["Stop"] = append(stripKitAtlasHookEntries(hooksObj["Stop"]), stopEntry)
	root["hooks"] = hooksObj

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	act, err := writeOwnedFile(path, out, opts.DryRun, "Merge KitAtlas PostToolUse & Stop hooks into Claude settings.json")
	if err != nil {
		return nil, err
	}
	return append(actions, act), nil
}

func removeClaudeSettingsHooks(path string, dryRun bool) (*Action, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	root := make(map[string]any)
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, nil
	}
	hooksObj, ok := root["hooks"].(map[string]any)
	if !ok {
		return nil, nil
	}
	changed := false
	for _, ev := range []string{"PostToolUse", "Stop"} {
		orig, _ := hooksObj[ev].([]any)
		cleaned := stripKitAtlasHookEntries(orig)
		if len(cleaned) != len(orig) {
			changed = true
			if len(cleaned) == 0 {
				delete(hooksObj, ev)
			} else {
				hooksObj[ev] = cleaned
			}
		}
	}
	if !changed {
		return nil, nil
	}
	if len(hooksObj) == 0 {
		delete(root, "hooks")
	} else {
		root["hooks"] = hooksObj
	}
	if len(root) == 0 {
		return removePathSafe(path, dryRun, "Remove empty Claude settings.json")
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	act := &Action{Op: "update", Path: path, Summary: "Remove KitAtlas hook entries from Claude settings.json"}
	if !dryRun {
		if err := atomicWriteFile(path, out); err != nil {
			return nil, err
		}
	}
	return act, nil
}
