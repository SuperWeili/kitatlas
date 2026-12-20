package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type codexAdapter struct{}

func (codexAdapter) ID() string { return "codex" }

func codexRoot(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, ".codex")
	}
	if custom := strings.TrimSpace(os.Getenv("CODEX_HOME")); custom != "" {
		cleanCustom := filepath.Clean(custom)
		if isRealHostHome(opts.HomeDir) || isPathWithin(cleanCustom, opts.HomeDir) {
			return cleanCustom
		}
	}
	return filepath.Join(opts.HomeDir, ".codex")
}

func isPathWithin(path, base string) bool {
	if strings.TrimSpace(base) == "" {
		return false
	}
	cleanPath := filepath.Clean(path)
	cleanBase := filepath.Clean(base)
	if os.PathSeparator == '\\' {
		cleanPath = strings.ToLower(cleanPath)
		cleanBase = strings.ToLower(cleanBase)
	}
	rel, err := filepath.Rel(cleanBase, cleanPath)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

func codexSkillPath(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, ".agents", "skills", "kitatlas", "SKILL.md")
	}
	return filepath.Join(codexRoot(opts), "skills", "kitatlas", "SKILL.md")
}

func codexRulePath(opts PlugOptions) string {
	if opts.WorkspaceDir != "" {
		return filepath.Join(opts.WorkspaceDir, "AGENTS.md")
	}
	return filepath.Join(codexRoot(opts), "AGENTS.md")
}

func (codexAdapter) Plug(opts PlugOptions) ([]Action, error) {
	root := codexRoot(opts)
	var actions []Action

	// 1. Progressive SKILL.md
	a, err := writeOwnedFile(codexSkillPath(opts), []byte(SkillMarkdown("codex", opts)), opts.DryRun, "Write Codex KitAtlas SKILL.md")
	if err != nil {
		return nil, err
	}
	actions = append(actions, a)

	// 2. Non-destructive marked 4-line rule in AGENTS.md
	rActs, err := upsertMarkedBlock(codexRulePath(opts), mdStartMarker, mdEndMarker, RuleMarkdown("codex", opts), opts.DryRun, "Merge 4-line KitAtlas rule block")
	if err != nil {
		return nil, err
	}
	actions = append(actions, rActs...)

	// 3. Non-destructive hooks.json merge
	hActs, err := upsertCodexHooks(filepath.Join(root, "hooks.json"), opts)
	if err != nil {
		return nil, err
	}
	actions = append(actions, hActs...)

	// 4. Optional MCP block in config.toml
	tomlPath := filepath.Join(root, "config.toml")
	if opts.WithMCP {
		argsJSON, _ := json.Marshal(formatMCPArgs(opts))
		block := fmt.Sprintf("[mcp_servers.kitatlas]\ncommand = %q\nargs = %s", opts.effectiveBin(), string(argsJSON))
		tActs, err := upsertMarkedBlock(tomlPath, tomlStartMarker, tomlEndMarker, block, opts.DryRun, "Add optional [mcp_servers.kitatlas] block to Codex config.toml")
		if err != nil {
			return nil, err
		}
		actions = append(actions, tActs...)
	}

	actions = append(actions, Action{
		Op:      "note",
		Summary: "In Codex CLI, run `/hooks` once to review and trust the local KitAtlas hooks.",
	})
	return actions, nil
}

func (codexAdapter) Unplug(opts PlugOptions) ([]Action, error) {
	root := codexRoot(opts)
	var actions []Action

	if act, err := removePathSafe(filepath.Dir(codexSkillPath(opts)), opts.DryRun, "Remove Codex KitAtlas skill"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removeMarkedBlock(codexRulePath(opts), mdStartMarker, mdEndMarker, opts.DryRun, "Remove KitAtlas rule block from AGENTS.md"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removeCodexHooks(filepath.Join(root, "hooks.json"), opts.DryRun); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	if act, err := removeMarkedBlock(filepath.Join(root, "config.toml"), tomlStartMarker, tomlEndMarker, opts.DryRun, "Remove KitAtlas MCP block from config.toml"); err != nil {
		return nil, err
	} else if act != nil {
		actions = append(actions, *act)
	}
	return actions, nil
}

func upsertCodexHooks(path string, opts PlugOptions) ([]Action, error) {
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
		"matcher": "*",
		"hooks": []map[string]any{
			{"type": "command", "command": formatHookCmd(opts, "codex", "post-tool"), "timeout": 5},
		},
	}
	stopEntry := map[string]any{
		"hooks": []map[string]any{
			{"type": "command", "command": formatHookCmd(opts, "codex", "stop"), "timeout": 5},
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
	act, err := writeOwnedFile(path, out, opts.DryRun, "Merge KitAtlas PostToolUse & Stop hooks into Codex hooks.json")
	if err != nil {
		return nil, err
	}
	return append(actions, act), nil
}

func removeCodexHooks(path string, dryRun bool) (*Action, error) {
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
	if len(hooksObj) == 0 && len(root) == 1 {
		return removePathSafe(path, dryRun, "Remove empty Codex hooks.json")
	}
	root["hooks"] = hooksObj
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	act := &Action{Op: "update", Path: path, Summary: "Remove KitAtlas entries from Codex hooks.json"}
	if !dryRun {
		if err := atomicWriteFile(path, out); err != nil {
			return nil, err
		}
	}
	return act, nil
}

func stripKitAtlasHookEntries(raw any) []any {
	slice, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]any, 0, len(slice))
	for _, item := range slice {
		b, _ := json.Marshal(item)
		lower := strings.ToLower(string(b))
		if strings.Contains(lower, "kitatlas") && strings.Contains(lower, " hook ") {
			continue
		}
		out = append(out, item)
	}
	return out
}
