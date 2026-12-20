package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
)

type codexScanner struct{}

func (codexScanner) ID() string { return "codex" }

type codexConfig struct {
	MCPServers map[string]struct {
		Command string         `toml:"command"`
		Args    []string       `toml:"args"`
		URL     string         `toml:"url"`
		Env     map[string]any `toml:"env"`
		Enabled *bool          `toml:"enabled"`
	} `toml:"mcp_servers"`
	Skills struct {
		Config []struct {
			Path    string `toml:"path"`
			Enabled *bool  `toml:"enabled"`
		} `toml:"config"`
	} `toml:"skills"`
}

func (codexScanner) Scan(_ context.Context, opts Options) ([]model.Asset, error) {
	codexHome := filepath.Join(opts.HomeDir, ".codex")
	if ch := strings.TrimSpace(os.Getenv("CODEX_HOME")); ch != "" {
		cleanCH := filepath.Clean(ch)
		realHome, _ := os.UserHomeDir()
		sameHome := realHome != "" && strings.EqualFold(filepath.Clean(opts.HomeDir), filepath.Clean(realHome))
		rel, rerr := filepath.Rel(filepath.Clean(opts.HomeDir), cleanCH)
		inHome := rerr == nil && (rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)))
		if sameHome || inHome {
			codexHome = cleanCH
		}
	}

	var assets []model.Asset
	disabledSkills := make(map[string]bool)

	// 1. Parse ~/.codex/config.toml (read-only; drop all secret env values)
	globalCfgPath := filepath.Join(codexHome, "config.toml")
	assets = append(assets, parseCodexToml(globalCfgPath, "global", disabledSkills)...)

	// 2. Global Codex skills, plugins, and AGENTS.md
	assets = append(assets, scanSkillDir(filepath.Join(codexHome, "skills"), "codex", "global", disabledSkills)...)
	assets = append(assets, scanCodexPlugins(filepath.Join(codexHome, "plugins"), "global")...)
	if r := scanRuleFile(filepath.Join(codexHome, "AGENTS.md"), "codex", "global", "AGENTS.md", true); r != nil {
		assets = append(assets, *r)
	}

	// 3. Workspace Codex config, skills, and plugin
	if opts.WorkspaceDir != "" {
		wsCfgPath := filepath.Join(opts.WorkspaceDir, ".codex", "config.toml")
		assets = append(assets, parseCodexToml(wsCfgPath, "workspace", disabledSkills)...)
		assets = append(assets, scanSkillDir(filepath.Join(opts.WorkspaceDir, ".codex", "skills"), "codex", "workspace", disabledSkills)...)
		if p := readManifestPlugin(filepath.Join(opts.WorkspaceDir, ".codex-plugin", "plugin.json"), "codex", "workspace"); p != nil {
			assets = append(assets, *p)
		}
	}
	return assets, nil
}

func parseCodexToml(path, scope string, disabledSkills map[string]bool) []model.Asset {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cfg codexConfig
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return nil
	}
	for _, sc := range cfg.Skills.Config {
		if sc.Enabled != nil && !*sc.Enabled && sc.Path != "" {
			disabledSkills[normKey(sc.Path)] = true
		}
	}
	names := make([]string, 0, len(cfg.MCPServers))
	for name := range cfg.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	var assets []model.Asset
	for _, name := range names {
		srv := cfg.MCPServers[name]
		enabled := true
		if srv.Enabled != nil {
			enabled = *srv.Enabled
		}
		var usage string
		var endpoints []string
		if srv.URL != "" {
			usage = "HTTP MCP: " + redact.ScrubText(srv.URL, nil)
			endpoints = []string{redact.ScrubText(srv.URL, nil)}
		} else if srv.Command != "" {
			usage = strings.TrimSpace(srv.Command + " " + strings.Join(redact.ScrubArgs(srv.Args, nil), " "))
		}
		tokenSource := ""
		if enabled {
			tokenSource = "unmeasured"
		}
		assets = append(assets, model.Asset{
			ID:              model.MakeID("codex", model.KindMCP, name),
			Name:            name,
			Kind:            model.KindMCP,
			Source:          "auto",
			Harness:         "codex",
			Scope:           scope,
			Path:            path,
			Enabled:         enabled,
			Summary:         "Codex MCP server (" + name + ")",
			Usage:           usage,
			Tags:            []string{"mcp", "codex"},
			EnvKeys:         redact.EnvKeysFromAny(srv.Env),
			Endpoints:       endpoints,
			EstimatedTokens: 0,
			TokenSource:     tokenSource,
			Bytes:           int64(len(data)),
		})
	}
	return assets
}

func scanCodexPlugins(dir, scope string) []model.Asset {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []model.Asset
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		pDir := filepath.Join(dir, entry.Name())
		for _, rel := range []string{filepath.Join(".codex-plugin", "plugin.json"), "plugin.json"} {
			if p := readManifestPlugin(filepath.Join(pDir, rel), "codex", scope); p != nil {
				out = append(out, *p)
				break
			}
		}
	}
	return out
}

func readManifestPlugin(manifestPath, harness, scope string) *model.Asset {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil
	}
	var m struct {
		Name             string   `json:"name"`
		Description      string   `json:"description"`
		SuggestedPrompts []string `json:"suggestedPrompts"`
	}
	_ = json.Unmarshal(data, &m)
	pDir := filepath.Dir(manifestPath)
	if strings.HasPrefix(filepath.Base(pDir), ".") {
		pDir = filepath.Dir(pDir)
	}
	name := m.Name
	if name == "" {
		name = filepath.Base(pDir)
	}
	summary := model.TruncateSummary(m.Description, 140)
	if summary == "" {
		summary = harness + " plugin (" + name + ")"
	}
	return &model.Asset{
		ID:      model.MakeID(harness, model.KindPlugin, name),
		Name:    name,
		Kind:    model.KindPlugin,
		Source:  "auto",
		Harness: harness,
		Scope:   scope,
		Path:    pDir,
		Enabled: true,
		Summary: summary,
		Notes:   readPluginNotes(pDir, m.Description, m.SuggestedPrompts, 440),
		Tags:    []string{"plugin", harness},
		Bytes:   int64(len(data)),
	}
}
