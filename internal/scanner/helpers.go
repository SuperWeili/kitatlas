package scanner

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"gopkg.in/yaml.v3"
)

type frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Summary     string `yaml:"summary"`
	AlwaysApply *bool  `yaml:"alwaysApply"`
}

// parseMarkdownMeta reads optional YAML frontmatter and returns metadata, full byte size, and full text.
func parseMarkdownMeta(path string) (frontmatter, int64, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return frontmatter{}, 0, "", err
	}
	text := string(data)
	var fm frontmatter
	trimmed := strings.TrimPrefix(text, "\uFEFF")
	if strings.HasPrefix(trimmed, "---\r\n") {
		rest := trimmed[5:]
		if idx := strings.Index(rest, "\n---"); idx >= 0 {
			rawFM := strings.TrimSuffix(rest[:idx], "\r")
			_ = yaml.Unmarshal([]byte(rawFM), &fm)
		}
	} else if strings.HasPrefix(trimmed, "---\n") {
		rest := trimmed[4:]
		if idx := strings.Index(rest, "\n---"); idx >= 0 {
			rawFM := rest[:idx]
			_ = yaml.Unmarshal([]byte(rawFM), &fm)
		}
	}
	if fm.Description == "" && fm.Summary != "" {
		fm.Description = fm.Summary
	}
	if fm.Description == "" {
		fm.Description = firstProseLine(trimmed)
	}
	return fm, int64(len(data)), trimmed, nil
}

func firstProseLine(md string) string {
	sc := bufio.NewScanner(strings.NewReader(md))
	inFM := false
	lineNo := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		lineNo++
		if lineNo == 1 && line == "---" {
			inFM = true
			continue
		}
		if inFM {
			if line == "---" {
				inFM = false
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "---") {
			continue
		}
		return model.TruncateSummary(line, 120)
	}
	return ""
}

// scanSkillDir discovers <dir>/<skill>/SKILL.md entries.
func scanSkillDir(dir, harness, scope string, disabled map[string]bool) []model.Asset {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var assets []model.Asset
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		skillFile := filepath.Join(dir, entry.Name(), "SKILL.md")
		if _, err := os.Stat(skillFile); err != nil {
			continue
		}
		fm, size, _, err := parseMarkdownMeta(skillFile)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(fm.Name)
		if name == "" {
			name = entry.Name()
		}
		desc := model.TruncateSummary(fm.Description, 140)
		enabled := true
		if disabled != nil && (disabled[normKey(skillFile)] || disabled[strings.ToLower(name)]) {
			enabled = false
		}
		// Skills use progressive disclosure: only name + description are injected into baseline context.
		metaTokens := model.EstimateTokens(name + " " + fm.Description)
		assets = append(assets, model.Asset{
			ID:              model.MakeID(harness, model.KindSkill, name),
			Name:            name,
			Kind:            model.KindSkill,
			Source:          "auto",
			Harness:         harness,
			Scope:           scope,
			Path:            skillFile,
			Enabled:         enabled,
			Summary:         desc,
			Usage:           "Read SKILL.md on demand: " + skillFile,
			Tags:            []string{"skill", harness},
			EstimatedTokens: metaTokens,
			Bytes:           size,
		})
	}
	return assets
}

type mcpServerEntry struct {
	Command   string         `json:"command"`
	Args      []string       `json:"args"`
	URL       string         `json:"url"`
	ServerURL string         `json:"serverUrl"`
	Env       map[string]any `json:"env"`
	Headers   map[string]any `json:"headers"`
	Disabled  bool           `json:"disabled"`
}

// defaultMCPTokenBaseline is a conservative per-server schema token estimate when live handshake isn't run.
const defaultMCPTokenBaseline = 1800

// parseMCPConfigFile parses standard {"mcpServers": {...}} JSON while discarding all secret values.
func parseMCPConfigFile(path, harness, scope string, enabledOverride *bool) []model.Asset {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var root struct {
		MCPServers map[string]mcpServerEntry `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &root); err != nil || len(root.MCPServers) == 0 {
		return nil
	}
	names := make([]string, 0, len(root.MCPServers))
	for name := range root.MCPServers {
		names = append(names, name)
	}
	sort.Strings(names)
	var assets []model.Asset
	for _, name := range names {
		srv := root.MCPServers[name]
		enabled := !srv.Disabled
		if enabledOverride != nil && !*enabledOverride {
			enabled = false
		}
		var usage string
		var endpoints []string
		endpoint := srv.URL
		if endpoint == "" {
			endpoint = srv.ServerURL
		}
		if endpoint != "" {
			usage = "Streamable HTTP MCP: " + redact.ScrubText(endpoint, nil)
			endpoints = []string{redact.ScrubText(endpoint, nil)}
		} else if srv.Command != "" {
			scrubbedArgs := redact.ScrubArgs(srv.Args, nil)
			usage = strings.TrimSpace(srv.Command + " " + strings.Join(scrubbedArgs, " "))
		}
		// Extract keys ONLY from env and headers; drop every single value immediately.
		envKeys := redact.EnvKeysFromAny(srv.Env)
		for _, hk := range redact.EnvKeysFromAny(srv.Headers) {
			envKeys = append(envKeys, "HEADER:"+hk)
		}
		estTokens := 0
		if enabled {
			estTokens = defaultMCPTokenBaseline
		}
		summary := "MCP server (" + harness + ")"
		if endpoint != "" {
			summary = "Remote HTTP MCP server (" + harness + ")"
		} else if srv.Command != "" {
			summary = "Local Stdio MCP via " + filepath.Base(srv.Command)
		}
		assets = append(assets, model.Asset{
			ID:              model.MakeID(harness, model.KindMCP, name),
			Name:            name,
			Kind:            model.KindMCP,
			Source:          "auto",
			Harness:         harness,
			Scope:           scope,
			Path:            path,
			Enabled:         enabled,
			Summary:         summary,
			Usage:           usage,
			Tags:            []string{"mcp", harness},
			EnvKeys:         envKeys,
			Endpoints:       endpoints,
			EstimatedTokens: estTokens,
			Bytes:           int64(len(data)),
		})
	}
	return assets
}

func scanRuleFile(path, harness, scope, displayName string, alwaysOn bool) *model.Asset {
	fm, size, text, err := parseMarkdownMeta(path)
	if err != nil {
		return nil
	}
	return buildRuleAsset(path, harness, scope, displayName, alwaysOn, fm, size, text)
}

func buildRuleAsset(path, harness, scope, displayName string, alwaysOn bool, fm frontmatter, size int64, text string) *model.Asset {
	summary := model.TruncateSummary(fm.Description, 140)
	if summary == "" {
		summary = "Instruction rule file (" + displayName + ")"
	}
	tokens := 0
	if alwaysOn {
		tokens = model.EstimateTokens(text)
	}
	return &model.Asset{
		ID:              model.MakeID(harness, model.KindRule, displayName+"-"+scope),
		Name:            displayName,
		Kind:            model.KindRule,
		Source:          "auto",
		Harness:         harness,
		Scope:           scope,
		Path:            path,
		Enabled:         alwaysOn,
		Summary:         summary,
		Usage:           "Auto-loaded rule file: " + path,
		Tags:            []string{"rule", harness},
		EstimatedTokens: tokens,
		Bytes:           size,
	}
}
