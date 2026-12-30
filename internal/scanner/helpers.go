package scanner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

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

type resolvedDir struct {
	name     string
	path     string
	realPath string
}

func isSameOrAncestorDir(candidate, target string) bool {
	cand := normKey(candidate)
	targ := normKey(target)
	if cand == "" || targ == "" {
		return false
	}
	rel, err := filepath.Rel(cand, targ)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func isExcludedPluginDirName(name string) bool {
	lower := strings.ToLower(name)
	return lower == "tmp" || lower == "backups"
}

func isExcludedKitAtlasDir(p, homeDir string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	var roots []string
	if h := strings.TrimSpace(homeDir); h != "" {
		roots = append(roots, filepath.Join(h, ".kitatlas"))
	}
	if kh := strings.TrimSpace(os.Getenv("KITATLAS_HOME")); kh != "" {
		cleanKH := filepath.Clean(kh)
		h := strings.TrimSpace(homeDir)
		if h == "" {
			roots = append(roots, cleanKH)
		} else {
			realHome, _ := os.UserHomeDir()
			sameHome := realHome != "" && normKey(h) == normKey(realHome)
			if sameHome || isSameOrAncestorDir(h, cleanKH) {
				roots = append(roots, cleanKH)
			}
		}
	}
	for _, root := range roots {
		for _, sub := range []string{"tmp", "backups"} {
			ex := filepath.Join(root, sub)
			if realEx, err := filepath.EvalSymlinks(ex); err == nil && realEx != "" {
				ex = realEx
			}
			if isSameOrAncestorDir(ex, p) {
				return true
			}
		}
	}
	return false
}

// resolveRealDir resolves symlinks (and Windows NTFS junctions, which filepath.EvalSymlinks leaves unexpanded).
func resolveRealDir(p string) (string, os.FileInfo, error) {
	cur := p
	if runtime.GOOS == "windows" {
		seen := make(map[string]bool)
		resolved := false
		for i := 0; i < 40; i++ {
			eval, err := filepath.EvalSymlinks(cur)
			if err != nil || eval == "" {
				return "", nil, err
			}
			cur = eval
			k := normKey(cur)
			if seen[k] {
				return "", nil, os.ErrInvalid
			}
			seen[k] = true
			target, rerr := os.Readlink(cur)
			if rerr != nil || target == "" {
				resolved = true
				break
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(cur), target)
			}
			if normKey(target) == k {
				return "", nil, os.ErrInvalid
			}
			cur = target
		}
		if !resolved {
			return "", nil, os.ErrInvalid
		}
	} else {
		eval, err := filepath.EvalSymlinks(cur)
		if err != nil || eval == "" {
			return "", nil, err
		}
		cur = eval
	}
	info, err := os.Stat(cur)
	if err != nil {
		return "", nil, err
	}
	return cur, info, nil
}

// listChildDirs returns visible child directories, following directory symlinks (and Windows
// junctions) safely while filtering broken links, symlink loops, self/ancestor references, and
// duplicate targets. Real directories are processed before links so canonical paths win.
func listChildDirs(dir string) []resolvedDir {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	realParent := dir
	if rp, _, rerr := resolveRealDir(dir); rerr == nil && rp != "" {
		realParent = rp
	}
	var realEntries, linkEntries []os.DirEntry
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if entry.IsDir() {
			realEntries = append(realEntries, entry)
			continue
		}
		t := entry.Type()
		if t&os.ModeSymlink != 0 || (runtime.GOOS == "windows" && t&os.ModeIrregular != 0) {
			linkEntries = append(linkEntries, entry)
		}
	}
	visited := make(map[string]bool, len(realEntries)+len(linkEntries))
	visitedInfos := make([]os.FileInfo, 0, len(realEntries)+len(linkEntries))
	out := make([]resolvedDir, 0, len(realEntries)+len(linkEntries))
	resolveAndAppend := func(entry os.DirEntry) {
		entryPath := filepath.Join(dir, entry.Name())
		realDir, info, err := resolveRealDir(entryPath)
		if err != nil || !info.IsDir() {
			return
		}
		if isSameOrAncestorDir(realDir, realParent) {
			return
		}
		key := normKey(realDir)
		if visited[key] {
			return
		}
		for _, prev := range visitedInfos {
			if os.SameFile(prev, info) {
				return
			}
		}
		visited[key] = true
		visitedInfos = append(visitedInfos, info)
		out = append(out, resolvedDir{
			name:     entry.Name(),
			path:     entryPath,
			realPath: realDir,
		})
	}
	for _, e := range realEntries {
		resolveAndAppend(e)
	}
	for _, e := range linkEntries {
		resolveAndAppend(e)
	}
	return out
}

func findPluginManifest(pDir string, manifestRels []string) string {
	for _, rel := range manifestRels {
		cand := filepath.Join(pDir, rel)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}

type parsedVersion struct {
	nums       []int
	prerelease []string
}

func parsePluginVersion(raw string) (parsedVersion, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return parsedVersion{}, false
	}
	if s[0] == 'v' || s[0] == 'V' {
		s = s[1:]
	}
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre []string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		prePart := s[idx+1:]
		s = s[:idx]
		if prePart == "" {
			return parsedVersion{}, false
		}
		pre = strings.Split(prePart, ".")
		for _, id := range pre {
			if id == "" {
				return parsedVersion{}, false
			}
		}
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || (len(parts) == 1 && len(parts[0]) > 4) {
		return parsedVersion{}, false
	}
	nums := make([]int, len(parts))
	for i, part := range parts {
		if part == "" {
			return parsedVersion{}, false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return parsedVersion{}, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return parsedVersion{}, false
		}
		nums[i] = n
	}
	return parsedVersion{nums: nums, prerelease: pre}, true
}

func compareParsedVersions(a, b parsedVersion) int {
	maxLen := len(a.nums)
	if len(b.nums) > maxLen {
		maxLen = len(b.nums)
	}
	for i := 0; i < maxLen; i++ {
		av, bv := 0, 0
		if i < len(a.nums) {
			av = a.nums[i]
		}
		if i < len(b.nums) {
			bv = b.nums[i]
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	if len(a.prerelease) == 0 && len(b.prerelease) == 0 {
		return 0
	}
	if len(a.prerelease) == 0 {
		return 1
	}
	if len(b.prerelease) == 0 {
		return -1
	}
	minPre := len(a.prerelease)
	if len(b.prerelease) < minPre {
		minPre = len(b.prerelease)
	}
	for i := 0; i < minPre; i++ {
		ap, bp := a.prerelease[i], b.prerelease[i]
		if ap == bp {
			continue
		}
		an, aErr := strconv.Atoi(ap)
		bn, bErr := strconv.Atoi(bp)
		switch {
		case aErr == nil && bErr == nil:
			if an < bn {
				return -1
			}
			return 1
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		default:
			if ap < bp {
				return -1
			}
			return 1
		}
	}
	if len(a.prerelease) < len(b.prerelease) {
		return -1
	}
	if len(a.prerelease) > len(b.prerelease) {
		return 1
	}
	return 0
}

type versionCandidate struct {
	rd       resolvedDir
	manifest string
	ver      parsedVersion
	isSemver bool
	modTime  time.Time
}

func pickLatestPluginVersion(pluginDir string, manifestRels []string, homeDir string, visitedContainers map[string]bool) (versionCandidate, bool) {
	var best versionCandidate
	hasBest := false
	for _, verRD := range listChildDirs(pluginDir) {
		if isExcludedPluginDirName(verRD.name) || isExcludedKitAtlasDir(verRD.realPath, homeDir) || visitedContainers[normKey(verRD.realPath)] {
			continue
		}
		mp := findPluginManifest(verRD.path, manifestRels)
		if mp == "" {
			continue
		}
		ver, isSemver := parsePluginVersion(verRD.name)
		var modTime time.Time
		if info, err := os.Stat(mp); err == nil {
			modTime = info.ModTime()
		}
		cand := versionCandidate{
			rd:       verRD,
			manifest: mp,
			ver:      ver,
			isSemver: isSemver,
			modTime:  modTime,
		}
		if !hasBest {
			best = cand
			hasBest = true
			continue
		}
		better := false
		switch {
		case cand.isSemver && best.isSemver:
			if c := compareParsedVersions(cand.ver, best.ver); c != 0 {
				better = c > 0
			} else if !cand.modTime.Equal(best.modTime) {
				better = cand.modTime.After(best.modTime)
			} else {
				better = cand.rd.name > best.rd.name
			}
		case cand.isSemver != best.isSemver:
			better = cand.isSemver
		case !cand.modTime.Equal(best.modTime):
			better = cand.modTime.After(best.modTime)
		default:
			better = cand.rd.name > best.rd.name
		}
		if better {
			best = cand
		}
	}
	return best, hasBest
}

// scanPluginDir discovers plugins in direct (<dir>/<plugin>) and nested cache
// (<dir>/cache/<marketplace>/<plugin>/<version>) layouts along with bundled skills/,
// picking the latest valid version per cached plugin and avoiding duplicates or tmp/backups.
func scanPluginDir(dir, homeDir, harness, scope string, manifestRels []string, disabledSkills map[string]bool) []model.Asset {
	realRoot := dir
	if rp, _, rerr := resolveRealDir(dir); rerr == nil && rp != "" {
		realRoot = rp
	}
	if isExcludedKitAtlasDir(realRoot, homeDir) {
		return nil
	}
	var out []model.Asset
	visitedPlugins := make(map[string]bool)
	seenPluginID := make(map[string]bool)
	visitedContainers := map[string]bool{normKey(realRoot): true}

	emitPlugin := func(rd resolvedDir, manifestPath, fallbackName string) {
		if isExcludedKitAtlasDir(rd.realPath, homeDir) {
			return
		}
		key := normKey(rd.realPath)
		if visitedPlugins[key] {
			return
		}
		p := readManifestPluginWithFallback(manifestPath, harness, scope, fallbackName)
		if p == nil || seenPluginID[p.ID] {
			return
		}
		visitedPlugins[key] = true
		seenPluginID[p.ID] = true
		out = append(out, *p)
		out = append(out, scanSkillDir(filepath.Join(p.Path, "skills"), harness, scope, disabledSkills)...)
	}

	var cacheDirs []resolvedDir
	for _, rd := range listChildDirs(dir) {
		if strings.EqualFold(rd.name, "cache") {
			cacheDirs = append(cacheDirs, rd)
			continue
		}
		if isExcludedPluginDirName(rd.name) || isExcludedKitAtlasDir(rd.realPath, homeDir) {
			continue
		}
		if mp := findPluginManifest(rd.path, manifestRels); mp != "" {
			emitPlugin(rd, mp, rd.name)
		}
	}

	for _, cacheRD := range cacheDirs {
		if isExcludedKitAtlasDir(cacheRD.realPath, homeDir) || visitedContainers[normKey(cacheRD.realPath)] {
			continue
		}
		visitedContainers[normKey(cacheRD.realPath)] = true
		for _, mktRD := range listChildDirs(cacheRD.path) {
			if isExcludedPluginDirName(mktRD.name) || isExcludedKitAtlasDir(mktRD.realPath, homeDir) || visitedContainers[normKey(mktRD.realPath)] {
				continue
			}
			visitedContainers[normKey(mktRD.realPath)] = true
			for _, plugRD := range listChildDirs(mktRD.path) {
				if isExcludedPluginDirName(plugRD.name) || isExcludedKitAtlasDir(plugRD.realPath, homeDir) || visitedContainers[normKey(plugRD.realPath)] {
					continue
				}
				if best, ok := pickLatestPluginVersion(plugRD.path, manifestRels, homeDir, visitedContainers); ok {
					emitPlugin(best.rd, best.manifest, plugRD.name)
					continue
				}
				if mp := findPluginManifest(plugRD.path, manifestRels); mp != "" {
					emitPlugin(plugRD, mp, plugRD.name)
				}
			}
		}
	}
	return out
}

// scanSkillDir discovers <dir>/<skill>/SKILL.md entries, safely following directory symlinks.
func scanSkillDir(dir, harness, scope string, disabled map[string]bool) []model.Asset {
	dirs := listChildDirs(dir)
	if len(dirs) == 0 {
		return nil
	}
	var assets []model.Asset
	for _, rd := range dirs {
		skillFile := filepath.Join(rd.path, "SKILL.md")
		sfInfo, err := os.Stat(skillFile)
		if err != nil || sfInfo.IsDir() {
			continue
		}
		fm, size, text, err := parseMarkdownMeta(skillFile)
		if err != nil {
			continue
		}
		name := strings.TrimSpace(fm.Name)
		if name == "" {
			name = rd.name
		}
		desc := model.TruncateSummary(fm.Description, 140)
		notes := extractCleanMarkdownNotes(text, fm.Description, 480)
		enabled := true
		realSkillFile := filepath.Join(rd.realPath, "SKILL.md")
		if disabled != nil && (disabled[normKey(skillFile)] || disabled[normKey(realSkillFile)] || disabled[strings.ToLower(name)]) {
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
		var ext map[string]any
		if pn := strings.TrimSpace(pluginName); pn != "" {
			ext = map[string]any{"plugin": redact.ScrubText(pn, nil)}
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
			Ext:             ext,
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
