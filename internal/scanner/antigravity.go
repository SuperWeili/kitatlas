package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
)

type antigravityScanner struct{}

func (antigravityScanner) ID() string { return "antigravity" }

func (antigravityScanner) Scan(_ context.Context, opts Options) ([]model.Asset, error) {
	var assets []model.Asset
	configRoot := filepath.Join(opts.HomeDir, ".gemini", "config")

	// 1. Global skills (~/.gemini/config/skills & ~/.agents/skills)
	assets = append(assets, scanSkillDir(filepath.Join(configRoot, "skills"), "antigravity", "global", nil)...)
	assets = append(assets, scanSkillDir(filepath.Join(opts.HomeDir, ".agents", "skills"), "antigravity", "global", nil)...)

	// 2. Global MCP config
	assets = append(assets, parseMCPConfigFileWithOpts(filepath.Join(configRoot, "mcp_config.json"), opts.HomeDir, "antigravity", "global", "", nil)...)

	// 3. Global plugins (~/.gemini/config/plugins/*) + plugin enabled overrides from config.json
	pluginOverrides := readAGYPluginOverrides(filepath.Join(configRoot, "config.json"))
	assets = append(assets, scanAGYPlugins(filepath.Join(configRoot, "plugins"), opts.HomeDir, "global", pluginOverrides)...)

	// 4. Global rule if present
	if r := scanRuleFile(filepath.Join(opts.HomeDir, ".gemini", "GEMINI.md"), "antigravity", "global", "GEMINI.md", true); r != nil {
		assets = append(assets, *r)
	}

	// 5. Workspace-scoped Antigravity assets
	if opts.WorkspaceDir != "" {
		for _, root := range []string{".agents", ".agent"} {
			wsRoot := filepath.Join(opts.WorkspaceDir, root)
			assets = append(assets, scanSkillDir(filepath.Join(wsRoot, "skills"), "antigravity", "workspace", nil)...)
			assets = append(assets, scanAGYPlugins(filepath.Join(wsRoot, "plugins"), opts.HomeDir, "workspace", pluginOverrides)...)
		}
		for _, ruleName := range []string{"GEMINI.md", "AGENTS.md"} {
			if r := scanRuleFile(filepath.Join(opts.WorkspaceDir, ruleName), "antigravity", "workspace", ruleName, true); r != nil {
				assets = append(assets, *r)
			}
		}
	}
	return assets, nil
}

func readAGYPluginOverrides(configPath string) map[string]bool {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil
	}
	var cfg struct {
		Plugins map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil
	}
	out := make(map[string]bool, len(cfg.Plugins))
	for k, v := range cfg.Plugins {
		if v.Enabled != nil {
			out[k] = *v.Enabled
		}
	}
	return out
}

func scanAGYPlugins(pluginsDir, homeDir, scope string, overrides map[string]bool) []model.Asset {
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		return nil
	}
	var assets []model.Asset
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		pDir := filepath.Join(pluginsDir, entry.Name())
		var data []byte
		for _, rel := range []string{
			"plugin.json",
			filepath.Join(".antigravity-plugin", "plugin.json"),
			filepath.Join(".gemini-plugin", "plugin.json"),
		} {
			if b, rerr := os.ReadFile(filepath.Join(pDir, rel)); rerr == nil {
				data = b
				break
			}
		}
		if len(data) == 0 {
			continue
		}
		var manifest struct {
			Name             string   `json:"name"`
			DisplayName      string   `json:"displayName"`
			Description      string   `json:"description"`
			Version          string   `json:"version"`
			Disabled         bool     `json:"disabled"`
			SuggestedPrompts []string `json:"suggestedPrompts"`
		}
		_ = json.Unmarshal(data, &manifest)

		name := manifest.DisplayName
		if name == "" {
			name = manifest.Name
		}
		if name == "" {
			name = entry.Name()
		}
		enabled := !manifest.Disabled
		if ov, ok := overrides[entry.Name()]; ok {
			enabled = ov
		}
		summary := model.TruncateSummary(manifest.Description, 140)
		if summary == "" {
			summary = "Antigravity plugin (" + entry.Name() + ")"
		}
		notes := readPluginNotes(pDir, manifest.Description, manifest.SuggestedPrompts, 440)
		tags := []string{"plugin", "antigravity"}
		if manifest.Version != "" {
			tags = append(tags, "v"+manifest.Version)
		}
		assets = append(assets, model.Asset{
			ID:      model.MakeID("antigravity", model.KindPlugin, entry.Name()),
			Name:    name,
			Kind:    model.KindPlugin,
			Source:  "auto",
			Harness: "antigravity",
			Scope:   scope,
			Path:    pDir,
			Enabled: enabled,
			Summary: summary,
			Notes:   notes,
			Tags:    tags,
			Bytes:   int64(len(data)),
		})

		// Also surface plugin-bundled skills and MCP servers (respecting plugin enabled state).
		if enabled {
			assets = append(assets, scanSkillDir(filepath.Join(pDir, "skills"), "antigravity", scope, nil)...)
		}
		assets = append(assets, parseMCPConfigFileWithOpts(filepath.Join(pDir, "mcp_config.json"), homeDir, "antigravity", scope, entry.Name(), &enabled)...)
	}
	return assets
}
