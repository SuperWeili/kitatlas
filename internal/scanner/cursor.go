package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
)

type cursorScanner struct{}

func (cursorScanner) ID() string { return "cursor" }

func (cursorScanner) Scan(_ context.Context, opts Options) ([]model.Asset, error) {
	var assets []model.Asset
	cursorHome := filepath.Join(opts.HomeDir, ".cursor")

	// 1. Global Cursor skills & MCP
	assets = append(assets, scanSkillDir(filepath.Join(cursorHome, "skills"), "cursor", "global", nil)...)
	assets = append(assets, parseMCPConfigFile(filepath.Join(cursorHome, "mcp.json"), "cursor", "global", nil)...)

	// 2. Workspace Cursor rules (.cursorrules + .cursor/rules/*.mdc), skills, MCP, and plugin
	if opts.WorkspaceDir != "" {
		wsCursor := filepath.Join(opts.WorkspaceDir, ".cursor")
		assets = append(assets, scanSkillDir(filepath.Join(wsCursor, "skills"), "cursor", "workspace", nil)...)
		assets = append(assets, parseMCPConfigFile(filepath.Join(wsCursor, "mcp.json"), "cursor", "workspace", nil)...)

		if r := scanRuleFile(filepath.Join(opts.WorkspaceDir, ".cursorrules"), "cursor", "workspace", ".cursorrules", true); r != nil {
			assets = append(assets, *r)
		}
		assets = append(assets, scanCursorMDC(filepath.Join(wsCursor, "rules"))...)
		if p := readManifestPlugin(filepath.Join(opts.WorkspaceDir, ".cursor-plugin", "plugin.json"), "cursor", "workspace"); p != nil {
			assets = append(assets, *p)
		}
	}
	return assets, nil
}

func scanCursorMDC(rulesDir string) []model.Asset {
	entries, err := os.ReadDir(rulesDir)
	if err != nil {
		return nil
	}
	var out []model.Asset
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(strings.ToLower(entry.Name()), ".mdc") {
			continue
		}
		path := filepath.Join(rulesDir, entry.Name())
		fm, size, text, err := parseMarkdownMeta(path)
		if err != nil {
			continue
		}
		alwaysOn := fm.AlwaysApply != nil && *fm.AlwaysApply
		if r := buildRuleAsset(path, "cursor", "workspace", entry.Name(), alwaysOn, fm, size, text); r != nil {
			out = append(out, *r)
		}
	}
	return out
}
