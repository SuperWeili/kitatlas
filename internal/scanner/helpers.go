package scanner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"gopkg.in/yaml.v3"
)

var reMDLink = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)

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

func cleanMarkdownInline(s string) string {
	s = reMDLink.ReplaceAllString(s, "$1")
	s = strings.NewReplacer("**", "", "__", "", "`", "").Replace(s)
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// extractCleanMarkdownNotes builds a concise, human-readable purpose/usage note from
// YAML frontmatter description and clean prose lines (zero raw tables, fences, or badge noise).
func extractCleanMarkdownNotes(md, frontmatterDesc string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 420
	}
	fmDesc := cleanMarkdownInline(frontmatterDesc)
	if len([]rune(fmDesc)) >= 120 {
		return model.TruncateSummary(fmDesc, maxRunes)
	}

	var paras []string
	var headings []string
	sc := bufio.NewScanner(strings.NewReader(md))
	inFM := false
	inCode := false
	lineNo := 0
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		lineNo++
		if lineNo == 1 && raw == "---" {
			inFM = true
			continue
		}
		if inFM {
			if raw == "---" {
				inFM = false
			}
			continue
		}
		if strings.HasPrefix(raw, "```") {
			inCode = !inCode
			continue
		}
		if inCode || raw == "" || strings.HasPrefix(raw, "|") || strings.HasPrefix(raw, "<!--") || strings.HasPrefix(raw, "![") || raw == "---" || raw == "***" {
			continue
		}
		if strings.HasPrefix(raw, "#") {
			h := cleanMarkdownInline(strings.TrimLeft(raw, "# "))
			if h != "" && len(headings) < 4 {
				headings = append(headings, h)
			}
			continue
		}
		cleaned := raw
		for _, pfx := range []string{"- ", "* ", "• ", "> "} {
			if strings.HasPrefix(cleaned, pfx) {
				cleaned = strings.TrimSpace(cleaned[len(pfx):])
				break
			}
		}
		cleaned = cleanMarkdownInline(cleaned)
		if len([]rune(cleaned)) < 12 {
			continue
		}
		if fmDesc != "" && strings.EqualFold(cleaned, fmDesc) {
			continue
		}
		paras = append(paras, cleaned)
		if len(paras) >= 2 {
			break
		}
	}

	var parts []string
	if fmDesc != "" {
		parts = append(parts, fmDesc)
	}
	if len(paras) > 0 {
		parts = append(parts, strings.Join(paras, "\n"))
	} else if fmDesc == "" && len(headings) > 0 {
		parts = append(parts, strings.Join(headings, " · "))
	}
	joined := strings.TrimSpace(strings.Join(parts, "\n"))
	if joined == "" {
		return ""
	}
	runes := []rune(joined)
	if len(runes) <= maxRunes {
		return joined
	}
	return string(runes[:maxRunes-3]) + "..."
}

func readPluginNotes(pDir, desc string, prompts []string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 440
	}
	base := cleanMarkdownInline(desc)
	if base == "" && strings.TrimSpace(pDir) != "" {
		for _, rn := range []string{"README.md", "readme.md"} {
			if data, err := os.ReadFile(filepath.Join(pDir, rn)); err == nil && len(data) > 0 {
				if len(data) > 16*1024 {
					data = data[:16*1024]
				}
				base = extractCleanMarkdownNotes(string(data), "", 320)
				if base != "" {
					break
				}
			}
		}
	}
	var cleanPrompts []string
	for _, p := range prompts {
		cp := cleanMarkdownInline(p)
		if cp != "" {
			cleanPrompts = append(cleanPrompts, cp)
		}
		if len(cleanPrompts) >= 3 {
			break
		}
	}
	var parts []string
	if base != "" {
		parts = append(parts, base)
	}
	if len(cleanPrompts) > 0 {
		parts = append(parts, "典型用法："+strings.Join(cleanPrompts, " / "))
	}
	out := strings.TrimSpace(strings.Join(parts, "\n"))
	runes := []rune(out)
	if len(runes) <= maxRunes {
		return out
	}
	return string(runes[:maxRunes-3]) + "..."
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
		fm, size, text, err := parseMarkdownMeta(skillFile)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(fm.Name)
		if name == "" {
			name = entry.Name()
		}
		desc := model.TruncateSummary(fm.Description, 140)
		notes := extractCleanMarkdownNotes(text, fm.Description, 480)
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
			Notes:           notes,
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

// parseMCPConfigFile parses standard {"mcpServers": {...}} JSON while discarding all secret values.
func parseMCPConfigFile(path, harness, scope string, enabledOverride *bool) []model.Asset {
	return parseMCPConfigFileWithOpts(path, "", harness, scope, "", enabledOverride)
}

// parseMCPConfigFileWithOpts parses standard {"mcpServers": {...}} JSON and measures real local
// MCP schema caches (zero subprocess spawning) when available.
func parseMCPConfigFileWithOpts(path, homeDir, harness, scope, pluginName string, enabledOverride *bool) []model.Asset {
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
		var toolCount, estTokens, schemaTokens int
		var tokenSource, mcpNotes string
		if enabled {
			toolCount, estTokens, schemaTokens, tokenSource, mcpNotes = measureLocalMCPSchema(homeDir, harness, pluginName, name)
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
			Notes:           mcpNotes,
			Tags:            []string{"mcp", harness},
			EnvKeys:         envKeys,
			Endpoints:       endpoints,
			EstimatedTokens: estTokens,
			SchemaTokens:    schemaTokens,
			ToolCount:       toolCount,
			TokenSource:     tokenSource,
			Bytes:           int64(len(data)),
		})
	}
	return assets
}

func normMCPCacheDir(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	return strings.NewReplacer("-", "_", " ", "_", ".", "_").Replace(s)
}

// measureLocalMCPSchema inspects host-persisted MCP tool schema caches without launching any child processes.
// For Antigravity (~/.gemini/antigravity/mcp/<server>/*.json), it computes both the real per-turn
// lazy-index baseline tokens and the full JSON schema token weight. When no local schema cache exists,
// it honestly reports 0 tokens with TokenSource="unmeasured" instead of fabricating a fixed placeholder.
func measureLocalMCPSchema(homeDir, harness, pluginName, serverName string) (toolCount, estTokens, schemaTokens int, tokenSource, notes string) {
	if harness != "antigravity" {
		return 0, 0, 0, "unmeasured", ""
	}

	var mcpRoots []string
	if appData := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); appData != "" {
		realHome, _ := os.UserHomeDir()
		hKey := normKey(homeDir)
		aKey := normKey(appData)
		if hKey == "" || realHome == "" || hKey == normKey(realHome) || aKey == hKey || strings.HasPrefix(aKey, hKey+string(filepath.Separator)) {
			mcpRoots = append(mcpRoots, filepath.Join(appData, "mcp"))
		}
	}
	if strings.TrimSpace(homeDir) != "" {
		defRoot := filepath.Join(homeDir, ".gemini", "antigravity", "mcp")
		if len(mcpRoots) == 0 || normKey(mcpRoots[0]) != normKey(defRoot) {
			mcpRoots = append(mcpRoots, defRoot)
		}
	}

	var candidates []string
	if pn := strings.TrimSpace(pluginName); pn != "" {
		candidates = append(candidates, normMCPCacheDir(pn+"_"+serverName))
	}
	if sn := normMCPCacheDir(serverName); sn != "" {
		candidates = append(candidates, sn)
		candidates = append(candidates, sn+"_"+sn)
	}

	const (
		maxSchemaFiles = 500
		maxSchemaBytes = 4 << 20 // 4 MiB total cap per MCP server
	)

	for _, root := range mcpRoots {
		for _, cand := range candidates {
			if cand == "" {
				continue
			}
			dir := filepath.Join(root, cand)
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) == 0 {
				continue
			}
			var toolNames []string
			var instrText string
			var totalBytes int64
			var fullTok int
			filesRead := 0
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				lower := strings.ToLower(e.Name())
				isJSON := strings.HasSuffix(lower, ".json")
				isInstr := lower == "instructions.md"
				if !isJSON && !isInstr {
					continue
				}
				if isJSON {
					toolNames = append(toolNames, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
				}
				if filesRead < maxSchemaFiles && totalBytes < maxSchemaBytes {
					if data, rerr := os.ReadFile(filepath.Join(dir, e.Name())); rerr == nil {
						totalBytes += int64(len(data))
						filesRead++
						str := string(data)
						fullTok += model.EstimateTokens(str)
						if isInstr {
							instrText = str
						}
					}
				}
			}
			if len(toolNames) == 0 {
				continue
			}
			sort.Strings(toolNames)
			lazyPrompt := "# " + cand + "\nLazy:\n" + strings.Join(toolNames, "\n")
			lazyTok := model.EstimateTokens(lazyPrompt)
			if fullTok < lazyTok {
				fullTok = lazyTok
			}
			var noteParts []string
			if instrSummary := extractCleanMarkdownNotes(instrText, "", 220); instrSummary != "" {
				noteParts = append(noteParts, instrSummary)
			}
			preview := toolNames
			suffix := ""
			if len(preview) > 8 {
				preview = preview[:8]
				suffix = " 等"
			}
			noteParts = append(noteParts, fmt.Sprintf("共提供 %d 个工具：%s%s", len(toolNames), strings.Join(preview, "、"), suffix))
			return len(toolNames), lazyTok, fullTok, "measured_lazy", strings.Join(noteParts, "\n")
		}
	}
	return 0, 0, 0, "unmeasured", ""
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
		Notes:           extractCleanMarkdownNotes(text, fm.Description, 360),
		Tags:            []string{"rule", harness},
		EstimatedTokens: tokens,
		Bytes:           size,
	}
}
