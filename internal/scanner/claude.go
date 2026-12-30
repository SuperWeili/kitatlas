package scanner

import (
	"context"
	"path/filepath"

	"github.com/SuperWeili/kitatlas/internal/model"
)

type claudeScanner struct{}

func (claudeScanner) ID() string { return "claude-code" }

func (claudeScanner) Scan(_ context.Context, opts Options) ([]model.Asset, error) {
	var assets []model.Asset
	claudeHome := filepath.Join(opts.HomeDir, ".claude")

	// 1. Global Claude skills, plugins, MCP, and CLAUDE.md
	assets = append(assets, scanSkillDir(filepath.Join(claudeHome, "skills"), "claude-code", "global", nil)...)
	assets = append(assets, scanClaudePlugins(filepath.Join(claudeHome, "plugins"), opts.HomeDir, "global")...)
	assets = append(assets, parseMCPConfigFile(filepath.Join(opts.HomeDir, ".claude.json"), "claude-code", "global", nil)...)
	if r := scanRuleFile(filepath.Join(claudeHome, "CLAUDE.md"), "claude-code", "global", "CLAUDE.md", true); r != nil {
		assets = append(assets, *r)
	}

	// 2. Workspace Claude skills, plugins, .mcp.json, and CLAUDE.md
	if opts.WorkspaceDir != "" {
		wsClaude := filepath.Join(opts.WorkspaceDir, ".claude")
		assets = append(assets, scanSkillDir(filepath.Join(wsClaude, "skills"), "claude-code", "workspace", nil)...)
		assets = append(assets, scanClaudePlugins(filepath.Join(wsClaude, "plugins"), opts.HomeDir, "workspace")...)
		assets = append(assets, parseMCPConfigFile(filepath.Join(opts.WorkspaceDir, ".mcp.json"), "claude-code", "workspace", nil)...)
		if r := scanRuleFile(filepath.Join(opts.WorkspaceDir, "CLAUDE.md"), "claude-code", "workspace", "CLAUDE.md", true); r != nil {
			assets = append(assets, *r)
		}
		if p := readManifestPlugin(filepath.Join(opts.WorkspaceDir, ".claude-plugin", "plugin.json"), "claude-code", "workspace"); p != nil {
			assets = append(assets, *p)
		}
	}
	return assets, nil
}

func scanClaudePlugins(dir, homeDir, scope string) []model.Asset {
	return scanPluginDir(dir, homeDir, "claude-code", scope, []string{
		filepath.Join(".claude-plugin", "plugin.json"),
		"plugin.json",
	}, nil)
}
