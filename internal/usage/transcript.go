package usage

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
)

// AssetMatcher maps observed tool calls (skill paths, plugin dirs, MCP server names, CLI basenames)
// and explicit user slash/namespace triggers to tracked KitAtlas asset IDs while filtering
// KitAtlas's own internal polling noise.
type AssetMatcher struct {
	userHomeRaw          string              // un-lowercased OS user home override for ~/ expansion + EvalSymlinks
	userHomeNorm         string              // normalized lowercase homeDir prefix without trailing /
	skillFileToID        map[string]string   // normalized full path -> asset ID
	skillDirToID         map[string]string   // normalized dir prefix (with trailing /) -> asset ID
	skillDirs            []string            // sorted longest-first for accurate prefix matching
	skillNameToID        map[string]string   // unique lowercase skill name -> asset ID (empty string marks ambiguous duplicate)
	skillParentPlugin    map[string]string   // skill asset ID -> parent plugin asset ID
	pluginDirToID        map[string]string   // normalized plugin root dir (with trailing /) -> asset ID
	pluginDirs           []string            // sorted longest-first
	pluginByHarnessKey   map[string]string   // harness\x00normPluginKey -> plugin asset ID
	pluginUniqueNameToID map[string]string   // unique normPluginKey -> plugin asset ID (empty marks ambiguous duplicate)
	pluginSkillToID      map[string]string   // normPluginKey\x00skillName -> skill asset ID
	mcpNameToIDs         map[string][]string // raw/normalized MCP server alias -> [mcpID, (optional) pluginID]
	mcpNormToIDs         map[string][]string // underscore-normalized MCP prefix -> [mcpID, (optional) pluginID]
	cliExeToID           map[string]string
	symlinkCache         map[string]string // raw normalized path -> resolved real normalized path (macOS/Linux symlinks)
	hasTriggers          bool              // true when at least one skill or plugin trigger can match user input
}

// IsSelfKitAtlasAsset reports whether an asset represents KitAtlas itself and should be
// excluded from user inactivity / idle-MCP cleanup targets.
func IsSelfKitAtlasAsset(a model.Asset) bool {
	n := strings.ToLower(strings.TrimSpace(a.Name))
	if n == "kitatlas" || n == "kitatlas_kitatlas" {
		return true
	}
	return a.Kind == model.KindMCP && strings.Contains(n, "kitatlas")
}

var genericShellExes = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "fish": true,
	"cmd": true, "powershell": true, "pwsh": true,
	"echo": true, "printf": true, "cd": true, "ls": true, "dir": true,
	"cat": true, "type": true, "mkdir": true, "rm": true, "del": true,
	"cp": true, "copy": true, "mv": true, "move": true, "pwd": true,
	"set": true, "export": true, "env": true, "true": true, "false": true,
	"test": true, "find": true, "grep": true, "awk": true, "sed": true,
	"head": true, "tail": true, "sort": true, "wc": true, "which": true,
	"where": true, "where.exe": true, "explorer": true, "start": true,
	"open": true, "xdg-open": true, "sudo": true, "env.exe": true,
	"get-childitem": true, "get-content": true, "set-location": true,
	"select-string": true, "write-output": true, "remove-item": true,
	"new-item": true, "copy-item": true, "push-location": true, "pop-location": true,
	"kitatlas": true, // Exclude KitAtlas's own hook/CLI invocations from polluting user rankings.
}

var internalKitAtlasTools = map[string]bool{
	"kitatlas_ui_api":    true,
	"kitatlas_app_api":   true,
	"kitatlas_dashboard": true,
}

// NewAssetMatcher builds fast lookup indices from the current asset catalog without reading host env vars.
func NewAssetMatcher(assets []model.Asset) *AssetMatcher {
	return NewAssetMatcherWithHome(assets, "")
}

// NewAssetMatcherWithHome builds fast lookup indices using an explicit homeDir for ~/, $HOME/,
// and %USERPROFILE%/ expansion so callers and tests stay strictly isolated from host env vars.
// Uses multi-pass registration: plugins first (for parent linkage), then skills & MCP servers,
// then two-pass CLI registration so dedicated assets (e.g. npm, python3) always claim their
// primary executables before broader runtime aliases (e.g. Node.js, Python) fill fallbacks.
func NewAssetMatcherWithHome(assets []model.Asset, homeDir string) *AssetMatcher {
	rawHome := strings.TrimRight(strings.TrimSpace(strings.Trim(homeDir, `"'`)), `/\`)
	normHome := normSlashPath(rawHome)
	m := &AssetMatcher{
		userHomeRaw:          rawHome,
		userHomeNorm:         normHome,
		skillFileToID:        make(map[string]string),
		skillDirToID:         make(map[string]string),
		skillNameToID:        make(map[string]string),
		skillParentPlugin:    make(map[string]string),
		pluginDirToID:        make(map[string]string),
		pluginByHarnessKey:   make(map[string]string),
		pluginUniqueNameToID: make(map[string]string),
		pluginSkillToID:      make(map[string]string),
		mcpNameToIDs:         make(map[string][]string),
		mcpNormToIDs:         make(map[string][]string),
		cliExeToID:           make(map[string]string),
		symlinkCache:         make(map[string]string),
	}
	registerSkillPath := func(rawPath, id string) {
		np := normSlashPathWithHome(rawPath, m.userHomeNorm)
		if np == "" {
			return
		}
		m.skillFileToID[np] = id
		dir := np
		if strings.HasSuffix(dir, "/skill.md") {
			dir = strings.TrimSuffix(dir, "skill.md")
		} else if !strings.HasSuffix(dir, "/") {
			dir += "/"
		}
		if dir != "" && dir != "/" {
			if _, exists := m.skillDirToID[dir]; !exists {
				m.skillDirToID[dir] = id
				m.skillDirs = append(m.skillDirs, dir)
			}
		}
	}
	registerPluginDir := func(rawPath, id string) {
		np := normSlashPathWithHome(rawPath, m.userHomeNorm)
		if np == "" {
			return
		}
		dir := np
		if !strings.HasSuffix(dir, "/") {
			dir += "/"
		}
		if dir != "/" {
			if _, exists := m.pluginDirToID[dir]; !exists {
				m.pluginDirToID[dir] = id
				m.pluginDirs = append(m.pluginDirs, dir)
			}
		}
	}
	registerPluginKey := func(harness, rawKey, id string) {
		k := normMCPKey(rawKey)
		if k == "" || k == "kitatlas" {
			return
		}
		h := strings.ToLower(strings.TrimSpace(harness))
		if h != "" {
			hk := h + "\x00" + k
			if _, exists := m.pluginByHarnessKey[hk]; !exists {
				m.pluginByHarnessKey[hk] = id
			}
		}
		if prev, exists := m.pluginUniqueNameToID[k]; !exists {
			m.pluginUniqueNameToID[k] = id
		} else if prev != id {
			m.pluginUniqueNameToID[k] = "" // Ambiguous duplicate plugin name across harnesses.
		}
		m.hasTriggers = true
	}

	var cliAssets []model.Asset
	pluginKeysByID := make(map[string][]string)

	// Pass 1: index plugins first so skills and plugin-bundled MCP servers can always link to
	// their parent plugin regardless of catalog ordering.
	for _, a := range assets {
		if a.Kind != model.KindPlugin || IsSelfKitAtlasAsset(a) {
			continue
		}
		registerPluginDir(a.Path, a.ID)
		if realPath, err := filepath.EvalSymlinks(expandRawHomePath(a.Path, m.userHomeRaw)); err == nil && realPath != "" {
			registerPluginDir(realPath, a.ID)
		}
		var pKeys []string
		for _, cand := range []string{a.Name, pluginNameFromPath(a.Path, false), assetIDSuffix(a.ID)} {
			if k := normMCPKey(cand); k != "" && k != "kitatlas" {
				registerPluginKey(a.Harness, k, a.ID)
				pKeys = appendUniqueStr(pKeys, k)
			}
		}
		if base := filepath.Base(strings.TrimSpace(a.Path)); base != "" && base != "." && base != "/" && pluginNameFromPath(a.Path, false) == "" {
			if k := normMCPKey(base); k != "" && k != "kitatlas" {
				registerPluginKey(a.Harness, k, a.ID)
				pKeys = appendUniqueStr(pKeys, k)
			}
		}
		pluginKeysByID[a.ID] = pKeys
	}
	sort.Slice(m.pluginDirs, func(i, j int) bool {
		return len(m.pluginDirs[i]) > len(m.pluginDirs[j])
	})

	// Pass 2: index skills, MCP servers (with parent plugin linkage), and collect CLI assets.
	for _, a := range assets {
		switch a.Kind {
		case model.KindSkill:
			registerSkillPath(a.Path, a.ID)
			if realPath, err := filepath.EvalSymlinks(expandRawHomePath(a.Path, m.userHomeRaw)); err == nil && realPath != "" {
				registerSkillPath(realPath, a.ID)
			}
			sname := strings.ToLower(strings.TrimSpace(a.Name))
			if sname != "" && sname != "kitatlas" {
				if prev, exists := m.skillNameToID[sname]; !exists {
					m.skillNameToID[sname] = a.ID
				} else if prev != a.ID {
					m.skillNameToID[sname] = "" // Ambiguous duplicate skill name: disable name fallback.
				}
				m.hasTriggers = true
			}
			parentID := m.findParentPluginByPath(a.Path)
			if parentID == "" {
				if pn := pluginNameFromPath(a.Path, true); pn != "" {
					parentID = m.lookupParentPlugin(a.Harness, normMCPKey(pn))
				}
			}
			if parentID != "" {
				m.skillParentPlugin[a.ID] = parentID
				if sname != "" && sname != "kitatlas" {
					for _, pk := range pluginKeysByID[parentID] {
						psk := pk + "\x00" + sname
						if _, exists := m.pluginSkillToID[psk]; !exists {
							m.pluginSkillToID[psk] = a.ID
						}
					}
				}
			}
			if pn := pluginNameFromPath(a.Path, true); pn != "" && sname != "" && sname != "kitatlas" {
				psk := normMCPKey(pn) + "\x00" + sname
				if _, exists := m.pluginSkillToID[psk]; !exists {
					m.pluginSkillToID[psk] = a.ID
				}
			}

		case model.KindMCP:
			pluginName := pluginNameFromMCPAsset(a)
			var parentID string
			if pluginName != "" && !IsSelfKitAtlasAsset(a) {
				parentID = m.lookupParentPlugin(a.Harness, normMCPKey(pluginName))
			}
			if parentID == "" && !IsSelfKitAtlasAsset(a) {
				parentID = m.findParentPluginByPath(a.Path)
			}
			addMCPKey := func(key string) {
				if key == "" {
					return
				}
				m.mcpNameToIDs[key] = appendUniqueStr(m.mcpNameToIDs[key], a.ID)
				if parentID != "" {
					m.mcpNameToIDs[key] = appendUniqueStr(m.mcpNameToIDs[key], parentID)
				}
				nk := normMCPKey(key)
				if nk != "" {
					m.mcpNormToIDs[nk] = appendUniqueStr(m.mcpNormToIDs[nk], a.ID)
					if parentID != "" {
						m.mcpNormToIDs[nk] = appendUniqueStr(m.mcpNormToIDs[nk], parentID)
					}
				}
			}
			for _, key := range mcpAliases(a.Name) {
				addMCPKey(key)
			}
			if pluginName != "" {
				pRaw := strings.ToLower(strings.TrimSpace(pluginName))
				sRaw := strings.ToLower(strings.TrimSpace(a.Name))
				pNorm := normMCPKey(pRaw)
				sNorm := normMCPKey(sRaw)
				if pNorm != "" && sNorm != "" && !strings.HasPrefix(sNorm, pNorm+"_") {
					addMCPKey(pRaw + "_" + sRaw)
					addMCPKey(pNorm + "_" + sNorm)
				}
			}

		case model.KindApp, model.KindRuntime, model.KindScript, model.KindService:
			cliAssets = append(cliAssets, a)
		}
	}

	// Pass 3a: register primary/exact executables first so dedicated assets (npm, python3, etc.)
	// are never hijacked by broader runtime aliases.
	for _, a := range cliAssets {
		for _, exe := range extractPrimaryExeNames(a) {
			if exe != "" && !genericShellExes[exe] {
				if _, exists := m.cliExeToID[exe]; !exists {
					m.cliExeToID[exe] = a.ID
				}
			}
		}
	}
	// Pass 3b: register secondary/fallback runtime aliases only if unclaimed.
	for _, a := range cliAssets {
		for _, exe := range extractAliasExeNames(a) {
			if exe != "" && !genericShellExes[exe] {
				if _, exists := m.cliExeToID[exe]; !exists {
					m.cliExeToID[exe] = a.ID
				}
			}
		}
	}

	sort.Slice(m.skillDirs, func(i, j int) bool {
		return len(m.skillDirs[i]) > len(m.skillDirs[j])
	})
	return m
}

func (m *AssetMatcher) findParentPluginByPath(rawPath string) string {
	np := normSlashPathWithHome(rawPath, m.userHomeNorm)
	if np == "" {
		return ""
	}
	for _, pdir := range m.pluginDirs {
		if strings.HasPrefix(np, pdir) {
			return m.pluginDirToID[pdir]
		}
	}
	return ""
}

func (m *AssetMatcher) lookupParentPlugin(harness, normPluginKey string) string {
	if normPluginKey == "" || normPluginKey == "kitatlas" {
		return ""
	}
	h := strings.ToLower(strings.TrimSpace(harness))
	if h != "" {
		if id := m.pluginByHarnessKey[h+"\x00"+normPluginKey]; id != "" {
			return id
		}
	}
	return m.pluginUniqueNameToID[normPluginKey]
}

func (m *AssetMatcher) MatchSkillPath(rawPath string) string {
	np := normSlashPathWithHome(rawPath, m.userHomeNorm)
	if np == "" {
		return ""
	}
	return m.matchNormalizedSkillPath(np)
}

func (m *AssetMatcher) matchNormalizedSkillPath(np string) string {
	if id, ok := m.skillFileToID[np]; ok {
		return id
	}
	for _, dir := range m.skillDirs {
		if strings.HasPrefix(np, dir) {
			return m.skillDirToID[dir]
		}
	}
	// Relocated/symlinked skill fallback: match unique skill name when reading ".../skills/<name>/SKILL.md".
	if strings.HasSuffix(np, "/skill.md") {
		if idx := strings.LastIndex(np, "/skills/"); idx >= 0 {
			rest := np[idx+len("/skills/"):]
			if slash := strings.IndexByte(rest, '/'); slash > 0 && rest[slash:] == "/skill.md" {
				name := rest[:slash]
				if id := m.skillNameToID[name]; id != "" {
					return id
				}
			}
		}
	}
	return ""
}

// MatchSkillName matches explicit skill invocations such as Claude Code's Skill tool
// ("ponytail-review" or "ponytail:ponytail-review"), returning the skill ID and its parent
// plugin ID (deduped) when known.
func (m *AssetMatcher) MatchSkillName(raw string) []string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || s == "kitatlas" {
		return nil
	}
	var ids []string
	if idx := strings.IndexByte(s, ':'); idx > 0 && idx+1 < len(s) {
		pluginPart := strings.TrimSpace(s[:idx])
		skillPart := strings.TrimSpace(s[idx+1:])
		if pluginPart == "kitatlas" || skillPart == "kitatlas" {
			return nil
		}
		pk := normMCPKey(pluginPart)
		if sid := m.pluginSkillToID[pk+"\x00"+skillPart]; sid != "" {
			ids = appendUniqueStr(ids, sid)
			if pid := m.skillParentPlugin[sid]; pid != "" {
				ids = appendUniqueStr(ids, pid)
			} else if pid := m.pluginUniqueNameToID[pk]; pid != "" {
				ids = appendUniqueStr(ids, pid)
			}
			return ids
		}
		// Only fall back to an unowned standalone skill (never credit a skill owned by a different plugin).
		if sid := m.skillNameToID[skillPart]; sid != "" && m.skillParentPlugin[sid] == "" {
			ids = appendUniqueStr(ids, sid)
			if pid := m.pluginUniqueNameToID[pk]; pid != "" {
				ids = appendUniqueStr(ids, pid)
			}
			return ids
		}
		return nil
	}
	if sid := m.skillNameToID[s]; sid != "" {
		ids = appendUniqueStr(ids, sid)
		if pid := m.skillParentPlugin[sid]; pid != "" {
			ids = appendUniqueStr(ids, pid)
		}
	}
	return ids
}

// MatchPathAssets returns all matching Skill and parent Plugin IDs for a file path read.
func (m *AssetMatcher) MatchPathAssets(rawPath string) []string {
	np := normSlashPathWithHome(rawPath, m.userHomeNorm)
	if np == "" {
		return nil
	}
	ids := m.matchNormalizedPathAssets(np)
	if len(ids) > 0 {
		return ids
	}
	// Resolve macOS/Linux symlinks lazily (e.g. /var -> /private/var or symlinked skill folders) with caching.
	realNP, cached := m.symlinkCache[np]
	if !cached {
		cleaned := expandRawHomePath(strings.TrimSpace(strings.Trim(rawPath, `"'`)), m.userHomeRaw)
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
			realNP = normSlashPathWithHome(resolved, m.userHomeNorm)
		}
		m.symlinkCache[np] = realNP
	}
	if realNP != "" && realNP != np {
		return m.matchNormalizedPathAssets(realNP)
	}
	return nil
}

func (m *AssetMatcher) matchNormalizedPathAssets(np string) []string {
	var ids []string
	if sid := m.matchNormalizedSkillPath(np); sid != "" {
		ids = appendUniqueStr(ids, sid)
		if pid := m.skillParentPlugin[sid]; pid != "" {
			ids = appendUniqueStr(ids, pid)
		}
	}
	for _, pdir := range m.pluginDirs {
		if strings.HasPrefix(np, pdir) {
			ids = appendUniqueStr(ids, m.pluginDirToID[pdir])
			break
		}
	}
	return ids
}

func isInternalKitAtlasSubTool(sub string) bool {
	return sub == "" || internalKitAtlasTools[sub] ||
		strings.HasPrefix(sub, "kitatlas_ui") ||
		strings.HasPrefix(sub, "kitatlas_app") ||
		sub == "kitatlas_dashboard"
}

func isInternalKitAtlasCall(serverName, subTool string) bool {
	sn := normMCPKey(serverName)
	sub := strings.ToLower(strings.TrimSpace(subTool))
	if internalKitAtlasTools[sub] {
		return true
	}
	if sn == "kitatlas" || sn == "kitatlas_kitatlas" {
		return isInternalKitAtlasSubTool(sub)
	}
	return false
}

func (m *AssetMatcher) lookupMCPServer(serverName string) []string {
	sn := strings.ToLower(strings.TrimSpace(serverName))
	if sn == "" {
		return nil
	}
	if ids := m.mcpNameToIDs[sn]; len(ids) > 0 {
		return ids
	}
	for _, key := range mcpAliases(sn) {
		if ids := m.mcpNameToIDs[key]; len(ids) > 0 {
			return ids
		}
		if nk := normMCPKey(key); nk != "" {
			if ids := m.mcpNormToIDs[nk]; len(ids) > 0 {
				return ids
			}
		}
	}
	if nk := normMCPKey(sn); nk != "" {
		if ids := m.mcpNormToIDs[nk]; len(ids) > 0 {
			return ids
		}
	}
	return nil
}

func (m *AssetMatcher) MatchMCP(serverName, toolName string) []string {
	tn := strings.ToLower(strings.TrimSpace(toolName))
	if internalKitAtlasTools[tn] {
		return nil
	}
	sn := strings.ToLower(strings.TrimSpace(serverName))
	// Ignore KitAtlas UI/dashboard internal polling calls even when dispatched via call_mcp_tool.
	if sn != "" && isInternalKitAtlasCall(sn, tn) {
		return nil
	}
	if ids := m.lookupMCPServer(sn); len(ids) > 0 {
		return ids
	}
	// Handle Claude/Codex double-underscore MCP tool names like "mcp__github__list_issues".
	if strings.HasPrefix(tn, "mcp__") {
		rest := strings.TrimPrefix(tn, "mcp__")
		if idx := strings.Index(rest, "__"); idx > 0 {
			srv := rest[:idx]
			subTool := rest[idx+2:]
			if isInternalKitAtlasCall(srv, subTool) {
				return nil
			}
			if ids := m.lookupMCPServer(srv); len(ids) > 0 {
				return ids
			}
		}
		return nil
	}
	// Handle Antigravity single-underscore eager MCP tool names:
	// "mcp_<plugin>_<server>_<tool>" and "mcp_<server>_<tool>".
	// Scan underscore boundaries right-to-left for exact longest-prefix matching in O(#underscores).
	if strings.HasPrefix(tn, "mcp_") {
		restNorm := normMCPKey(strings.TrimPrefix(tn, "mcp_"))
		if isInternalKitAtlasSubTool(restNorm) ||
			strings.HasPrefix(restNorm, "kitatlas_ui") ||
			strings.HasPrefix(restNorm, "kitatlas_app") ||
			restNorm == "kitatlas_dashboard" ||
			strings.HasPrefix(restNorm, "kitatlas_kitatlas_ui") ||
			strings.HasPrefix(restNorm, "kitatlas_kitatlas_app") ||
			restNorm == "kitatlas_kitatlas_dashboard" {
			return nil
		}
		for end := strings.LastIndexByte(restNorm, '_'); end > 0; end = strings.LastIndexByte(restNorm[:end], '_') {
			prefix := restNorm[:end]
			if ids := m.mcpNormToIDs[prefix]; len(ids) > 0 {
				subTool := restNorm[end+1:]
				if isInternalKitAtlasCall(prefix, subTool) {
					return nil
				}
				return ids
			}
		}
	}
	return nil
}

// ExtractExecutables extracts deduplicated, secret-free executable basenames across
// multi-line and chained shell commands (`;`, `&&`, `||`, newline).
func ExtractExecutables(cmdLine string) []string {
	var out []string
	seen := make(map[string]bool)
	lines := strings.Split(strings.ReplaceAll(cmdLine, "\r\n", "\n"), "\n")
	if len(lines) > 10 {
		lines = lines[:10]
	}
	segsChecked := 0
	for _, line := range lines {
		for _, seg := range splitShellChain(line) {
			segsChecked++
			if segsChecked > 24 {
				return out
			}
			exe := ExtractLeadingExecutable(seg)
			if exe == "" || genericShellExes[exe] || seen[exe] {
				continue
			}
			seen[exe] = true
			out = append(out, exe)
		}
	}
	return out
}

func splitShellChain(line string) []string {
	// Normalize `&&` and `||` to `;` outside quotes-free simple command lines for fast splitting.
	r := strings.NewReplacer("&&", ";", "||", ";")
	return strings.Split(r.Replace(line), ";")
}

func (m *AssetMatcher) MatchCommands(cmdLine string) []string {
	var ids []string
	seen := make(map[string]bool)
	for _, exe := range ExtractExecutables(cmdLine) {
		if id := m.cliExeToID[exe]; id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

func (m *AssetMatcher) MatchCommand(cmdLine string) string {
	ids := m.MatchCommands(cmdLine)
	if len(ids) > 0 {
		return ids[0]
	}
	return ""
}

func (m *AssetMatcher) MatchExe(exe string) string {
	clean := cleanExeToken(exe)
	if clean == "" || genericShellExes[clean] {
		return ""
	}
	return m.cliExeToID[clean]
}

// ExtractLeadingExecutable extracts only the normalized executable basename from a shell command.
// Arguments, flags, paths, and potential secrets are discarded immediately.
func ExtractLeadingExecutable(cmdLine string) string {
	s := strings.TrimSpace(cmdLine)
	if s == "" {
		return ""
	}
	// Strip leading PowerShell call operator `& ` or common wrappers.
	for strings.HasPrefix(s, "& ") || strings.HasPrefix(s, "&\t") {
		s = strings.TrimSpace(s[1:])
	}
	// Only inspect the first command segment before `;`, `|`, `&&`, newline.
	if idx := strings.IndexAny(s, "\r\n;|&"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if s == "" || strings.HasPrefix(s, "#") {
		return ""
	}
	var token string
	if s[0] == '"' || s[0] == '\'' {
		q := s[0]
		if end := strings.IndexByte(s[1:], q); end >= 0 {
			token = s[1 : 1+end]
		} else {
			token = s[1:]
		}
	} else {
		fields := strings.Fields(s)
		// Skip leading VAR=val env assignments (e.g. GOOS=linux go build).
		for _, f := range fields {
			if strings.Contains(f, "=") && !strings.HasPrefix(f, "-") && !strings.ContainsAny(f, `/\`) {
				continue
			}
			token = f
			break
		}
	}
	return cleanExeToken(token)
}

func cleanExeToken(token string) string {
	t := strings.TrimSpace(strings.Trim(token, `"'`))
	if t == "" || strings.HasPrefix(t, "$") || strings.HasPrefix(t, "-") {
		return ""
	}
	// Extract basename across both Windows and POSIX separators.
	t = strings.ReplaceAll(t, "\\", "/")
	if idx := strings.LastIndexByte(t, '/'); idx >= 0 {
		t = t[idx+1:]
	}
	t = strings.ToLower(strings.TrimSpace(t))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1", ".sh"} {
		t = strings.TrimSuffix(t, ext)
	}
	// Strictly allow safe identifier characters only (Zero-Secret guarantee).
	if len(t) == 0 || len(t) > 48 {
		return ""
	}
	for _, r := range t {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.') {
			return ""
		}
	}
	return t
}

func extractPrimaryExeNames(a model.Asset) []string {
	var out []string
	// For curated auto-probed local runtimes/CLIs (e.g. local:runtime:pnpm, local:app:brew, local:runtime:python3),
	// preserve the canonical command token from a.ID even when macOS Homebrew/nvm EvalSymlinks resolves
	// the binary path to a versioned or .cjs/.js target (e.g. pnpm.cjs, python3.12).
	if a.Source == "auto" && a.Harness == "local" {
		if idx := strings.LastIndexByte(a.ID, ':'); idx >= 0 && idx+1 < len(a.ID) {
			if tok := cleanExeToken(a.ID[idx+1:]); tok != "" && !strings.Contains(tok, ".") {
				out = appendUniqueStr(out, tok)
			}
		}
	}
	if p := strings.TrimSpace(a.Path); p != "" {
		base := cleanExeToken(p)
		if base != "" && !strings.Contains(base, ".") {
			out = append(out, base)
		} else if strings.HasSuffix(strings.ToLower(p), ".exe") || strings.HasSuffix(strings.ToLower(p), ".cmd") || strings.HasSuffix(strings.ToLower(p), ".bat") {
			if base != "" {
				out = append(out, base)
			}
		}
	}
	// Also inspect the first executable token of a.Usage (e.g. "gh pr status", "ffmpeg -version").
	if u := strings.TrimSpace(a.Usage); u != "" {
		for _, seg := range strings.Split(u, "|") {
			if exe := ExtractLeadingExecutable(seg); exe != "" {
				out = appendUniqueStr(out, exe)
				break
			}
		}
	}
	// Exact primary runtime names when Path points to an install root directory (e.g. D:\nvm\nodejs, D:\go).
	lname := strings.ToLower(strings.TrimSpace(a.Name))
	switch {
	case lname == "npm":
		out = appendUniqueStr(out, "npm")
		out = appendUniqueStr(out, "npx")
	case lname == "node.js" || lname == "node":
		out = appendUniqueStr(out, "node")
	case lname == "python 3" || lname == "python3":
		out = appendUniqueStr(out, "python3")
	case lname == "python":
		out = appendUniqueStr(out, "python")
	case strings.HasPrefix(lname, "go ") || lname == "go":
		out = appendUniqueStr(out, "go")
	case strings.Contains(lname, "java") || strings.Contains(lname, "jdk"):
		out = appendUniqueStr(out, "java")
	}
	return out
}

func extractAliasExeNames(a model.Asset) []string {
	var out []string
	lname := strings.ToLower(strings.TrimSpace(a.Name))
	switch {
	case lname == "npm":
		out = appendUniqueStr(out, "npx")
	case strings.Contains(lname, "java") || strings.Contains(lname, "jdk"):
		out = appendUniqueStr(out, "java")
		out = appendUniqueStr(out, "javac")
	case strings.HasPrefix(lname, "go ") || lname == "go":
		out = appendUniqueStr(out, "go")
	case strings.Contains(lname, "node"):
		out = appendUniqueStr(out, "node")
		// Fallback only when no standalone npm asset is registered.
		out = appendUniqueStr(out, "npm")
		out = appendUniqueStr(out, "npx")
	case strings.Contains(lname, "python"):
		out = appendUniqueStr(out, "python")
		// Fallback only when no standalone Python 3 asset is registered.
		out = appendUniqueStr(out, "python3")
	}
	return out
}

var nonUsagePathVerbs = map[string]bool{
	"rm": true, "del": true, "erase": true, "rmdir": true, "rd": true,
	"remove-item": true, "ls": true, "dir": true, "get-childitem": true,
	"mkdir": true, "md": true, "new-item": true, "stat": true, "test": true,
	"mv": true, "move": true, "move-item": true, "cp": true, "copy": true,
	"copy-item": true, "rename-item": true, "chmod": true, "chown": true,
	"echo": true, "printf": true, "write-output": true,
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "ripgrep": true,
	"ag": true, "ack": true, "select-string": true,
	"git": true, "diff": true, "cmp": true, "wc": true,
	"which": true, "where": true, "where.exe": true,
	"file": true, "find": true, "readlink": true, "realpath": true,
	"basename": true, "dirname": true, "du": true, "df": true, "touch": true,
}

var shellVerbWrappers = map[string]bool{
	"sudo": true, "env": true, "command": true, "time": true, "nohup": true, "nice": true, "exec": true,
}

func effectiveShellVerb(seg string) string {
	s := strings.TrimSpace(seg)
	for strings.HasPrefix(s, "& ") || strings.HasPrefix(s, "&\t") {
		s = strings.TrimSpace(s[1:])
	}
	fields := strings.Fields(s)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		// Skip leading VAR=val env assignments.
		if strings.Contains(f, "=") && !strings.HasPrefix(f, "-") && !strings.ContainsAny(f, `/\`) {
			continue
		}
		tok := cleanExeToken(f)
		if tok == "" {
			if strings.HasPrefix(f, "-") {
				continue
			}
			return ""
		}
		if shellVerbWrappers[tok] {
			continue
		}
		if (tok == "powershell" || tok == "pwsh") && i+2 < len(fields) {
			flag := strings.ToLower(fields[i+1])
			if flag == "-command" || flag == "-c" {
				inner := strings.TrimSpace(strings.Trim(strings.Join(fields[i+2:], " "), `"'`))
				return effectiveShellVerb(inner)
			}
		}
		if tok == "cmd" && i+2 < len(fields) && strings.EqualFold(fields[i+1], "/c") {
			inner := strings.TrimSpace(strings.Trim(strings.Join(fields[i+2:], " "), `"'`))
			return effectiveShellVerb(inner)
		}
		return tok
	}
	return ""
}

var pluginScriptExts = []string{
	".py", ".sh", ".bash", ".zsh", ".js", ".mjs", ".cjs", ".ts",
	".ps1", ".bat", ".cmd", ".rb", ".pl", ".go",
}

// MatchCommandAssetPaths inspects shell command tokens for known SKILL.md paths or script paths
// inside installed plugin directories. Commands are never stored; only matched asset IDs return.
func (m *AssetMatcher) MatchCommandAssetPaths(cmdLine string) []string {
	if len(m.skillFileToID) == 0 && len(m.skillDirs) == 0 && len(m.pluginDirs) == 0 {
		return nil
	}
	const maxCmdInspectBytes = 8 * 1024
	if len(cmdLine) > maxCmdInspectBytes {
		cmdLine = cmdLine[:maxCmdInspectBytes]
	}
	var ids []string
	tokensChecked := 0
	const maxTokens = 64
	lines := strings.Split(strings.ReplaceAll(cmdLine, "\r\n", "\n"), "\n")
	if len(lines) > 10 {
		lines = lines[:10]
	}
	for _, line := range lines {
		for _, seg := range splitShellChain(line) {
			verb := effectiveShellVerb(seg)
			skipScripts := nonUsagePathVerbs[verb]
			if skipScripts {
				continue
			}
			for _, tok := range extractShellPathTokens(seg) {
				tokensChecked++
				if tokensChecked > maxTokens {
					return ids
				}
				// Skip --flag=<path> / -flag=<path> options (e.g. --exclude=.../scripts/foo.py).
				if strings.HasPrefix(tok, "-") && strings.ContainsRune(tok, '=') {
					continue
				}
				tok = strings.TrimSpace(strings.Trim(tok, `"'`))
				if tok == "" || (!strings.ContainsRune(tok, '/') && !strings.ContainsRune(tok, '\\')) {
					continue
				}
				ltok := strings.ToLower(tok)
				if strings.HasPrefix(ltok, "http://") || strings.HasPrefix(ltok, "https://") || strings.HasPrefix(ltok, "ftp://") {
					continue
				}
				np := normSlashPathWithHome(tok, m.userHomeNorm)
				if np == "" {
					continue
				}
				if strings.HasSuffix(np, "/skill.md") {
					if matched := m.MatchPathAssets(tok); len(matched) > 0 {
						for _, id := range matched {
							ids = appendUniqueStr(ids, id)
						}
					}
					continue
				}
				for _, pdir := range m.pluginDirs {
					if strings.HasPrefix(np, pdir) && len(np) > len(pdir) {
						rel := np[len(pdir):]
						if isPluginScriptRelPath(rel) {
							ids = appendUniqueStr(ids, m.pluginDirToID[pdir])
						}
						break
					}
				}
			}
		}
	}
	return ids
}

func isPluginScriptRelPath(rel string) bool {
	for _, prefix := range []string{"scripts/", "bin/", "hooks/", "tools/"} {
		if strings.HasPrefix(rel, prefix) && len(rel) > len(prefix) {
			return true
		}
	}
	for _, ext := range pluginScriptExts {
		if strings.HasSuffix(rel, ext) {
			return true
		}
	}
	return false
}

func extractShellPathTokens(seg string) []string {
	var out []string
	var quote byte
	start := -1
	flush := func(end int) {
		if start >= 0 && end > start {
			tok := strings.TrimRight(seg[start:end], `,;)}`)
			if tok != "" {
				out = append(out, tok)
			}
		}
		start = -1
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if quote != 0 {
			if c == quote {
				flush(i)
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			flush(i)
			quote = c
			start = i + 1
			continue
		}
		if c == ' ' || c == '\t' || c == '|' || c == '<' || c == '>' || c == '(' || c == ')' {
			flush(i)
			continue
		}
		if start < 0 {
			start = i
		}
	}
	flush(len(seg))
	return out
}

// MatchUserTriggers detects explicit slash/namespace invocations such as /ponytail,
// /ponytail-review, or $ponytail:ponytail-review inside user-authored text.
// Only known installed skill/plugin names match, with strict token boundaries so URLs,
// filesystem paths (/api/state, /Users/foo/bar), and normal prose never false-match.
func (m *AssetMatcher) MatchUserTriggers(text string) []string {
	if !m.hasTriggers || text == "" {
		return nil
	}
	var ids []string
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c != '/' && c != '$' {
			continue
		}
		if i > 0 && !isValidTriggerPrefix(text[i-1]) {
			continue
		}
		start := i + 1
		if start >= len(text) || !isTriggerStartChar(text[start]) {
			continue
		}
		j := start + 1
		colonIdx := -1
		for j < len(text) {
			b := text[j]
			if isTriggerBodyChar(b) {
				j++
				continue
			}
			if b == ':' && colonIdx < 0 && j+1 < len(text) && isTriggerStartChar(text[j+1]) {
				colonIdx = j
				j += 2
				continue
			}
			break
		}
		tok := text[start:j]
		if len(tok) < 2 {
			continue
		}
		if !isValidTriggerSuffix(text, j) {
			continue
		}
		// Avoid matching all-uppercase shell env vars like $HOME, $PATH, $USER.
		if c == '$' && colonIdx < 0 && isAllUpperASCII(tok) {
			continue
		}
		if colonIdx >= 0 {
			for _, id := range m.MatchSkillName(tok) {
				ids = appendUniqueStr(ids, id)
			}
		} else {
			low := strings.ToLower(tok)
			if sid := m.skillNameToID[low]; sid != "" {
				ids = appendUniqueStr(ids, sid)
				if pid := m.skillParentPlugin[sid]; pid != "" {
					ids = appendUniqueStr(ids, pid)
				}
			}
			if pid := m.pluginUniqueNameToID[normMCPKey(low)]; pid != "" {
				ids = appendUniqueStr(ids, pid)
			}
		}
		i = j - 1
	}
	return ids
}

func isValidTriggerPrefix(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '(', '[', '{', '`', '"', '\'':
		return true
	default:
		return false
	}
}

func isTriggerStartChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isTriggerBodyChar(b byte) bool {
	return isTriggerStartChar(b) || b == '-' || b == '_'
}

func isValidTriggerSuffix(text string, j int) bool {
	if j >= len(text) {
		return true
	}
	switch text[j] {
	case ' ', '\t', '\r', '\n', ',', ';', '!', '?', ')', ']', '}', '`', '"', '\'':
		return true
	case '.':
		// Allow sentence-ending period only when followed by EOF or whitespace (rejects /ponytail.go).
		if j+1 >= len(text) {
			return true
		}
		n := text[j+1]
		return n == ' ' || n == '\t' || n == '\r' || n == '\n'
	default:
		return false
	}
}

func isAllUpperASCII(s string) bool {
	hasLetter := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 'a' && b <= 'z' {
			return false
		}
		if b >= 'A' && b <= 'Z' {
			hasLetter = true
		}
	}
	return hasLetter
}

func mcpAliases(name string) []string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return nil
	}
	out := []string{n}
	norm := normMCPKey(n)
	out = appendUniqueStr(out, norm)
	// Handle Antigravity prefixed names like "kitatlas_kitatlas" or "plugin_server".
	if idx := strings.IndexByte(norm, '_'); idx > 0 && idx+1 < len(norm) {
		prefix := norm[:idx]
		suffix := norm[idx+1:]
		if prefix == suffix {
			out = appendUniqueStr(out, suffix)
		}
	}
	return out
}

var mcpKeyReplacer = strings.NewReplacer("-", "_", " ", "_", ":", "_")

func normMCPKey(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return ""
	}
	return mcpKeyReplacer.Replace(n)
}

func pluginNameFromMCPAsset(a model.Asset) string {
	if a.Ext != nil {
		if v, ok := a.Ext["plugin"].(string); ok {
			if p := strings.TrimSpace(v); p != "" {
				return p
			}
		}
	}
	return pluginNameFromPath(a.Path, true)
}

func pluginNameFromPath(rawPath string, requireSubpath bool) string {
	np := normSlashPath(rawPath)
	idx := strings.LastIndex(np, "/plugins/")
	if idx < 0 {
		return ""
	}
	rest := np[idx+len("/plugins/"):]
	segs := strings.Split(rest, "/")
	if requireSubpath && len(segs) < 2 {
		return ""
	}
	if len(segs) == 0 || segs[0] == "" {
		return ""
	}
	// Nested Claude/Codex cache layout:
	//   .../plugins/cache/<marketplace>/<plugin>/<version>/...
	//   .../plugins/cache/<marketplace>/<plugin> (unversioned fallback)
	if segs[0] == "cache" {
		if len(segs) >= 3 && (!requireSubpath || len(segs) >= 4) && segs[2] != "" {
			return segs[2]
		}
		return ""
	}
	return segs[0]
}

func assetIDSuffix(id string) string {
	if idx := strings.LastIndexByte(id, ':'); idx >= 0 && idx+1 < len(id) {
		return strings.TrimSpace(id[idx+1:])
	}
	return ""
}

func expandRawHomePath(raw, rawHome string) string {
	if rawHome == "" || raw == "" {
		return raw
	}
	if raw == "~" || strings.EqualFold(raw, "$HOME") || strings.EqualFold(raw, "${HOME}") || strings.EqualFold(raw, "%USERPROFILE%") || strings.EqualFold(raw, "$env:USERPROFILE") {
		return rawHome
	}
	for _, pfx := range []string{"~/", "~\\", "$HOME/", "$HOME\\", "${HOME}/", "${HOME}\\", "%USERPROFILE%/", "%USERPROFILE%\\", "$env:USERPROFILE/", "$env:USERPROFILE\\"} {
		if len(raw) >= len(pfx) && strings.EqualFold(raw[:len(pfx)], pfx) {
			return rawHome + raw[len(pfx)-1:]
		}
	}
	return raw
}

func normSlashPath(p string) string {
	return normSlashPathWithHome(p, "")
}

func normSlashPathWithHome(p, homeNorm string) string {
	s := strings.TrimSpace(strings.Trim(p, `"'`))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	if homeNorm != "" {
		switch {
		case s == "~" || strings.EqualFold(s, "$HOME") || strings.EqualFold(s, "${HOME}") || strings.EqualFold(s, "%USERPROFILE%") || strings.EqualFold(s, "$env:USERPROFILE"):
			s = homeNorm
		default:
			for _, pfx := range []string{"~/", "$HOME/", "${HOME}/", "%USERPROFILE%/", "$env:USERPROFILE/"} {
				if len(s) >= len(pfx) && strings.EqualFold(s[:len(pfx)], pfx) {
					s = homeNorm + s[len(pfx)-1:]
					break
				}
			}
		}
	}
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	return strings.ToLower(strings.TrimRight(s, "/"))
}

func appendUniqueStr(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

type transcriptFile struct {
	Path      string
	SessionID string
	Size      int64
	ModUnix   int64
}

func isEnvPathInScope(envPath, userHome string) bool {
	realHome, _ := os.UserHomeDir()
	uNorm := normSlashPath(userHome)
	eNorm := normSlashPath(envPath)
	return realHome == "" || uNorm == normSlashPath(realHome) || eNorm == uNorm || strings.HasPrefix(eNorm, uNorm+"/")
}

// DiscoverTranscriptFiles finds compact JSONL transcripts across Antigravity, Claude Code, and Codex
// without traversing oversized media/artifact subdirectories.
func DiscoverTranscriptFiles(userHome string) []transcriptFile {
	if strings.TrimSpace(userHome) == "" {
		return nil
	}
	var out []transcriptFile

	// 1. Antigravity: <appDataDir>/brain/<convID>/.system_generated/logs/transcript.jsonl
	// Honors ANTIGRAVITY_APP_DATA_DIR when scanning the live OS home (or when it resides under userHome)
	// and always checks <userHome>/.gemini/antigravity/brain.
	// Strictly skips transcript_full.jsonl and scratch/media folders.
	var agyBrains []string
	if appData := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); appData != "" {
		if isEnvPathInScope(appData, userHome) {
			agyBrains = append(agyBrains, filepath.Join(appData, "brain"))
		}
	}
	agyBrains = append(agyBrains, filepath.Join(userHome, ".gemini", "antigravity", "brain"))
	seenPaths := make(map[string]bool)
	for _, agyBrain := range agyBrains {
		entries, err := os.ReadDir(agyBrain)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(agyBrain, e.Name(), ".system_generated", "logs", "transcript.jsonl")
			key := normSlashPath(p)
			if seenPaths[key] {
				continue
			}
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > 0 {
				seenPaths[key] = true
				out = append(out, transcriptFile{
					Path:      p,
					SessionID: canonicalSessionHash("antigravity", e.Name()),
					Size:      fi.Size(),
					ModUnix:   fi.ModTime().Unix(),
				})
			}
		}
	}

	// 2. Claude Code: ~/.claude/projects/<project>/*.jsonl
	claudeProj := filepath.Join(userHome, ".claude", "projects")
	if projs, err := os.ReadDir(claudeProj); err == nil {
		for _, pdir := range projs {
			if !pdir.IsDir() {
				continue
			}
			sub := filepath.Join(claudeProj, pdir.Name())
			files, err := os.ReadDir(sub)
			if err != nil {
				continue
			}
			for _, f := range files {
				if f.IsDir() || !strings.HasSuffix(strings.ToLower(f.Name()), ".jsonl") {
					continue
				}
				fp := filepath.Join(sub, f.Name())
				if fi, err := f.Info(); err == nil && fi.Size() > 0 {
					out = append(out, transcriptFile{
						Path:      fp,
						SessionID: canonicalSessionHash("claude-code", strings.TrimSuffix(f.Name(), ".jsonl")),
						Size:      fi.Size(),
						ModUnix:   fi.ModTime().Unix(),
					})
				}
			}
		}
	}

	// 3. Codex: ~/.codex/sessions/<YYYY>/<MM>/<DD>/*.jsonl
	codexBase := filepath.Join(userHome, ".codex")
	if ch := strings.TrimSpace(os.Getenv("CODEX_HOME")); ch != "" && isEnvPathInScope(ch, userHome) {
		codexBase = ch
	}
	codexSessions := filepath.Join(codexBase, "sessions")
	if _, err := os.Stat(codexSessions); err == nil {
		_ = filepath.WalkDir(codexSessions, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".jsonl") {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.Size() > 0 {
				out = append(out, transcriptFile{
					Path:      p,
					SessionID: canonicalSessionHash("codex", strings.TrimSuffix(d.Name(), ".jsonl")),
					Size:      fi.Size(),
					ModUnix:   fi.ModTime().Unix(),
				})
			}
			return nil
		})
	}

	return out
}

func canonicalSessionHash(harness, convID string) string {
	h := strings.ToLower(strings.TrimSpace(harness))
	switch h {
	case "antigravity", "agy":
		h = "agy"
	case "claude-code", "claude":
		h = "claude"
	case "codex", "codex-cli":
		h = "codex"
	}
	return shortSessionHash(h + ":" + strings.TrimSpace(convID))
}

func shortSessionHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:6])
}

type observedEvent struct {
	AssetID   string
	SessionID string
	At        time.Time
}

// fastSignalNeedles lets us skip 95%+ of pure chat/thinking lines before invoking json.Unmarshal.
var fastSignalNeedles = [][]byte{
	[]byte("tool_calls"),
	[]byte("tool_use"),
	[]byte("function_call"),
	[]byte("call_mcp_tool"),
	[]byte("SKILL.md"),
	[]byte("skill.md"),
}

var (
	userTypeNeedles = [][]byte{
		[]byte("USER_INPUT"),
		[]byte("USER_MESSAGE"),
		[]byte("user_message"),
		[]byte(`"type":"user"`),
		[]byte(`"type": "user"`),
	}
	toolResultNeedle = []byte(`"tool_result"`)
)

func lineHasToolSignal(line []byte) bool {
	for _, needle := range fastSignalNeedles {
		if bytes.Contains(line, needle) {
			return true
		}
	}
	return false
}

func lineHasTriggerSignal(line []byte) bool {
	if bytes.IndexByte(line, '/') < 0 && bytes.IndexByte(line, '$') < 0 {
		return false
	}
	if bytes.Contains(line, toolResultNeedle) {
		return false
	}
	for _, needle := range userTypeNeedles {
		if bytes.Contains(line, needle) {
			return true
		}
	}
	return false
}

// scanTranscriptIncremental reads ONLY complete newline-terminated lines starting at startOffset.
// Any incomplete trailing line written by an active subagent is left unread for the next pass.
func scanTranscriptIncremental(path, sessionID string, startOffset int64, fileMod time.Time, matcher *AssetMatcher, maxBytes int64) (newOffset int64, bytesRead int64, events []observedEvent, err error) {
	f, err := os.Open(path)
	if err != nil {
		return startOffset, 0, nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return startOffset, 0, nil, err
	}
	// If file was truncated/rotated, safely reset cursor to 0.
	if fi.Size() < startOffset {
		startOffset = 0
	}
	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			return startOffset, 0, nil, err
		}
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	offset := startOffset
	const maxSingleLine = 2 << 20 // 2 MiB guard against pathological lines

	for {
		if maxBytes > 0 && bytesRead >= maxBytes {
			break
		}
		line, readErr := reader.ReadBytes('\n')
		if len(line) == 0 && readErr != nil {
			break
		}
		// Critical partial-line guard: if EOF reached without trailing '\n', an active subagent
		// may still be flushing this JSON line. Do NOT advance offset past it!
		if !bytes.HasSuffix(line, []byte{'\n'}) {
			break
		}
		offset += int64(len(line))
		bytesRead += int64(len(line))

		if len(line) <= maxSingleLine && (lineHasToolSignal(line) || (matcher.hasTriggers && lineHasTriggerSignal(line))) {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				events = append(events, parseTranscriptLine(trimmed, sessionID, fileMod, matcher)...)
			}
		}
		if readErr != nil {
			break
		}
	}
	return offset, bytesRead, events, nil
}

func parseTranscriptLine(raw []byte, sessionID string, fallbackTime time.Time, matcher *AssetMatcher) []observedEvent {
	var rec struct {
		Type      string          `json:"type"`
		CreatedAt string          `json:"created_at"`
		Timestamp string          `json:"timestamp"`
		Text      string          `json:"text"`
		Content   json.RawMessage `json:"content"`
		// Antigravity PLANNER_RESPONSE format
		ToolCalls []struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"tool_calls"`
		// Claude Code message.content[] format (either string or content block array)
		Message *struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		// Codex function_call / event_msg user_message payload format
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Payload   *struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Message   string `json:"message"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil
	}

	at := parseEventTime(rec.CreatedAt, rec.Timestamp, fallbackTime)
	var out []observedEvent
	emit := func(assetID string) {
		if assetID != "" {
			out = append(out, observedEvent{AssetID: assetID, SessionID: sessionID, At: at})
		}
	}

	// 1. Antigravity tool_calls
	for _, tc := range rec.ToolCalls {
		matchToolInvocation(tc.Name, tc.Args, matcher, emit)
	}

	// 2. Claude Code assistant message.content[] tool_use blocks
	if rec.Message != nil && len(rec.Message.Content) > 0 {
		trimmedContent := bytes.TrimSpace(rec.Message.Content)
		if len(trimmedContent) > 0 && trimmedContent[0] == '[' {
			var blocks []struct {
				Type  string         `json:"type"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
				Text  string         `json:"text"`
			}
			if json.Unmarshal(trimmedContent, &blocks) == nil {
				for _, blk := range blocks {
					if strings.EqualFold(blk.Type, "tool_use") {
						matchToolInvocation(blk.Name, blk.Input, matcher, emit)
					}
				}
			}
		}
	}

	// 3. Codex function_call (top-level or nested in payload)
	if strings.EqualFold(rec.Type, "function_call") && rec.Name != "" {
		args := decodeJSONStringMap(rec.Arguments)
		matchToolInvocation(rec.Name, args, matcher, emit)
	}
	if rec.Payload != nil && strings.EqualFold(rec.Payload.Type, "function_call") && rec.Payload.Name != "" {
		args := decodeJSONStringMap(rec.Payload.Arguments)
		matchToolInvocation(rec.Payload.Name, args, matcher, emit)
	}

	// 4. Explicit user-authored slash/namespace triggers (strictly excludes tool_result and system messages).
	if matcher.hasTriggers {
		var userTexts []string
		if strings.EqualFold(rec.Type, "USER_INPUT") || strings.EqualFold(rec.Type, "USER_MESSAGE") {
			if rec.Text != "" {
				userTexts = append(userTexts, extractUserRequestBody(rec.Text))
			} else if t := extractUserTextJSON(rec.Content); t != "" {
				userTexts = append(userTexts, extractUserRequestBody(t))
			}
		} else if strings.EqualFold(rec.Type, "user") && rec.Message != nil && (rec.Message.Role == "" || strings.EqualFold(rec.Message.Role, "user")) {
			if t := extractUserTextJSON(rec.Message.Content); t != "" {
				userTexts = append(userTexts, t)
			}
		} else if rec.Payload != nil && strings.EqualFold(rec.Payload.Type, "user_message") && rec.Payload.Message != "" {
			userTexts = append(userTexts, rec.Payload.Message)
		}
		if len(userTexts) > 0 {
			var seenLine []string
			for _, ut := range userTexts {
				for _, id := range matcher.MatchUserTriggers(ut) {
					if !containsStr(seenLine, id) {
						seenLine = append(seenLine, id)
						emit(id)
					}
				}
			}
		}
	}

	return out
}

func extractUserRequestBody(s string) string {
	const openTag = "<USER_REQUEST>"
	const closeTag = "</USER_REQUEST>"
	sysIdx := strings.Index(s, "<SYSTEM_MESSAGE>")
	start := strings.Index(s, openTag)
	if sysIdx >= 0 && (start < 0 || sysIdx < start) {
		return ""
	}
	if start >= 0 {
		rest := s[start+len(openTag):]
		if end := strings.Index(rest, closeTag); end >= 0 {
			return rest[:end]
		}
		return rest
	}
	return s
}

func extractUserTextJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	if trimmed[0] == '[' {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &blocks) != nil {
			return ""
		}
		var b strings.Builder
		for _, blk := range blocks {
			if blk.Type == "" || strings.EqualFold(blk.Type, "text") || strings.EqualFold(blk.Type, "input_text") {
				if blk.Text != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(blk.Text)
				}
			}
		}
		return b.String()
	}
	return ""
}

func containsStr(slice []string, val string) bool {
	for _, s := range slice {
		if s == val {
			return true
		}
	}
	return false
}

func matchToolInvocation(toolName string, args map[string]any, matcher *AssetMatcher, emit func(string)) {
	tn := strings.ToLower(strings.TrimSpace(toolName))
	if tn == "" || internalKitAtlasTools[tn] {
		return
	}
	var seen []string
	emitOnce := func(id string) {
		if id != "" && !containsStr(seen, id) {
			seen = append(seen, id)
			emit(id)
		}
	}
	switch tn {
	case "read_file", "view_file", "read":
		for _, key := range []string{"Path", "AbsolutePath", "file_path", "path"} {
			if p := strArg(args, key); p != "" {
				if ids := matcher.MatchPathAssets(p); len(ids) > 0 {
					for _, id := range ids {
						emitOnce(id)
					}
					return
				}
			}
		}
	case "skill":
		for _, key := range []string{"skill", "skill_name"} {
			if sk := strArg(args, key); sk != "" {
				for _, id := range matcher.MatchSkillName(sk) {
					emitOnce(id)
				}
				return
			}
		}
	case "call_mcp_tool":
		srv := strArg(args, "ServerName")
		if srv == "" {
			srv = strArg(args, "server_name")
		}
		subTool := strArg(args, "ToolName")
		if subTool == "" {
			subTool = strArg(args, "tool_name")
		}
		for _, id := range matcher.MatchMCP(srv, subTool) {
			emitOnce(id)
		}
	case "run_command", "bash", "shell", "exec_command":
		for _, key := range []string{"CommandLine", "command", "cmd"} {
			if cmd := strArg(args, key); cmd != "" {
				for _, id := range matcher.MatchCommands(cmd) {
					emitOnce(id)
				}
				for _, id := range matcher.MatchCommandAssetPaths(cmd) {
					emitOnce(id)
				}
				return
			}
		}
	default:
		// Direct MCP tool calls (Claude/Codex `mcp__server__tool` or Antigravity eager `mcp_<plugin>_<server>_<tool>`).
		for _, id := range matcher.MatchMCP("", tn) {
			emitOnce(id)
		}
	}
}

func strArg(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return unquoteJSONString(v)
	}
	return ""
}

// unquoteJSONString decodes double-JSON-encoded string arguments produced by Antigravity
// transcripts (e.g. `"\"go test ./...\""` or `"\"rea\""`) while leaving standard
// Claude Code / Codex string values untouched.
func unquoteJSONString(s string) string {
	t := strings.TrimSpace(s)
	if len(t) >= 2 && t[0] == '"' && t[len(t)-1] == '"' {
		var unq string
		if json.Unmarshal([]byte(t), &unq) == nil {
			return unq
		}
	}
	return s
}

func decodeJSONStringMap(raw string) map[string]any {
	s := strings.TrimSpace(raw)
	if s == "" || s[0] != '{' {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

func parseEventTime(primary, secondary string, fallback time.Time) time.Time {
	for _, s := range []string{primary, secondary} {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	}
	if !fallback.IsZero() {
		return fallback.UTC()
	}
	return time.Now().UTC()
}
