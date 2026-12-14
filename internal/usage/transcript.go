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
// to tracked KitAtlas asset IDs while filtering KitAtlas's own internal polling noise.
type AssetMatcher struct {
	skillFileToID map[string]string // normalized full path -> asset ID
	skillDirToID  map[string]string // normalized dir prefix (with trailing /) -> asset ID
	skillDirs     []string          // sorted longest-first for accurate prefix matching
	skillNameToID map[string]string // unique lowercase skill name -> asset ID (empty string marks ambiguous duplicate)
	pluginDirToID map[string]string // normalized plugin root dir (with trailing /) -> asset ID
	pluginDirs    []string          // sorted longest-first
	mcpNameToIDs  map[string][]string
	cliExeToID    map[string]string
	symlinkCache  map[string]string // raw normalized path -> resolved real normalized path (macOS/Linux symlinks)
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

// NewAssetMatcher builds fast lookup indices from the current asset catalog.
// Uses two-pass CLI registration so dedicated assets (e.g. npm, python3) always claim
// their primary executables before broader runtime aliases (e.g. Node.js, Python) fill fallbacks.
func NewAssetMatcher(assets []model.Asset) *AssetMatcher {
	m := &AssetMatcher{
		skillFileToID: make(map[string]string),
		skillDirToID:  make(map[string]string),
		skillNameToID: make(map[string]string),
		pluginDirToID: make(map[string]string),
		mcpNameToIDs:  make(map[string][]string),
		cliExeToID:    make(map[string]string),
		symlinkCache:  make(map[string]string),
	}
	registerSkillPath := func(rawPath, id string) {
		np := normSlashPath(rawPath)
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
		np := normSlashPath(rawPath)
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
	var cliAssets []model.Asset
	for _, a := range assets {
		switch a.Kind {
		case model.KindSkill:
			registerSkillPath(a.Path, a.ID)
			if realPath, err := filepath.EvalSymlinks(a.Path); err == nil && realPath != "" {
				registerSkillPath(realPath, a.ID)
			}
			sname := strings.ToLower(strings.TrimSpace(a.Name))
			if sname != "" && sname != "kitatlas" {
				if prev, exists := m.skillNameToID[sname]; !exists {
					m.skillNameToID[sname] = a.ID
				} else if prev != a.ID {
					m.skillNameToID[sname] = "" // Ambiguous duplicate skill name: disable name fallback.
				}
			}

		case model.KindPlugin:
			if IsSelfKitAtlasAsset(a) {
				continue
			}
			registerPluginDir(a.Path, a.ID)
			if realPath, err := filepath.EvalSymlinks(a.Path); err == nil && realPath != "" {
				registerPluginDir(realPath, a.ID)
			}

		case model.KindMCP:
			for _, key := range mcpAliases(a.Name) {
				m.mcpNameToIDs[key] = appendUniqueStr(m.mcpNameToIDs[key], a.ID)
			}

		case model.KindApp, model.KindRuntime, model.KindScript, model.KindService:
			cliAssets = append(cliAssets, a)
		}
	}

	// Pass 1: register primary/exact executables first so dedicated assets (npm, python3, etc.)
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
	// Pass 2: register secondary/fallback runtime aliases only if unclaimed.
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
	sort.Slice(m.pluginDirs, func(i, j int) bool {
		return len(m.pluginDirs[i]) > len(m.pluginDirs[j])
	})
	return m
}

func (m *AssetMatcher) MatchSkillPath(rawPath string) string {
	np := normSlashPath(rawPath)
	if np == "" {
		return ""
	}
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

// MatchPathAssets returns all matching Skill and parent Plugin IDs for a file path read.
func (m *AssetMatcher) MatchPathAssets(rawPath string) []string {
	np := normSlashPath(rawPath)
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
		cleaned := strings.TrimSpace(strings.Trim(rawPath, `"'`))
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
			realNP = normSlashPath(resolved)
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
	if sid := m.MatchSkillPath(np); sid != "" {
		ids = append(ids, sid)
	}
	for _, pdir := range m.pluginDirs {
		if strings.HasPrefix(np, pdir) {
			ids = appendUniqueStr(ids, m.pluginDirToID[pdir])
			break
		}
	}
	return ids
}

func (m *AssetMatcher) MatchMCP(serverName, toolName string) []string {
	tn := strings.ToLower(strings.TrimSpace(toolName))
	if internalKitAtlasTools[tn] {
		return nil
	}
	sn := strings.ToLower(strings.TrimSpace(serverName))
	// Ignore KitAtlas UI/dashboard internal polling calls even when dispatched via call_mcp_tool.
	if (sn == "kitatlas" || sn == "kitatlas_kitatlas") && (tn == "" || strings.HasPrefix(tn, "kitatlas_ui") || strings.HasPrefix(tn, "kitatlas_app") || tn == "kitatlas_dashboard") {
		return nil
	}
	for _, key := range mcpAliases(sn) {
		if ids := m.mcpNameToIDs[key]; len(ids) > 0 {
			return ids
		}
	}
	// Handle Claude/Codex prefixed MCP tool names like "mcp__github__list_issues" or "mcp_chrome_devtools_click".
	if strings.HasPrefix(tn, "mcp__") {
		rest := strings.TrimPrefix(tn, "mcp__")
		if idx := strings.Index(rest, "__"); idx > 0 {
			srv := rest[:idx]
			for _, key := range mcpAliases(srv) {
				if ids := m.mcpNameToIDs[key]; len(ids) > 0 {
					return ids
				}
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

func mcpAliases(name string) []string {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return nil
	}
	out := []string{n}
	norm := strings.NewReplacer("-", "_", " ", "_").Replace(n)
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

func normSlashPath(p string) string {
	s := strings.TrimSpace(strings.Trim(p, `"'`))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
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
		realHome, _ := os.UserHomeDir()
		uNorm := normSlashPath(userHome)
		aNorm := normSlashPath(appData)
		if realHome == "" || uNorm == normSlashPath(realHome) || aNorm == uNorm || strings.HasPrefix(aNorm, uNorm+"/") {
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

	// 3. Codex CLI: ~/.codex/sessions/<YYYY>/<MM>/<DD>/*.jsonl
	codexBase := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexBase == "" {
		codexBase = filepath.Join(userHome, ".codex")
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

func lineHasToolSignal(line []byte) bool {
	for _, needle := range fastSignalNeedles {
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

		if len(line) <= maxSingleLine && lineHasToolSignal(line) {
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
		Type      string `json:"type"`
		CreatedAt string `json:"created_at"`
		Timestamp string `json:"timestamp"`
		// Antigravity PLANNER_RESPONSE format
		ToolCalls []struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"tool_calls"`
		// Claude Code message.content[] format
		Message *struct {
			Content []struct {
				Type  string         `json:"type"`
				Name  string         `json:"name"`
				Input map[string]any `json:"input"`
			} `json:"content"`
		} `json:"message"`
		// Codex function_call / payload format
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Payload   *struct {
			Type      string `json:"type"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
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
	if rec.Message != nil {
		for _, blk := range rec.Message.Content {
			if strings.EqualFold(blk.Type, "tool_use") {
				matchToolInvocation(blk.Name, blk.Input, matcher, emit)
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

	return out
}

func matchToolInvocation(toolName string, args map[string]any, matcher *AssetMatcher, emit func(string)) {
	tn := strings.ToLower(strings.TrimSpace(toolName))
	if tn == "" || internalKitAtlasTools[tn] {
		return
	}
	switch tn {
	case "read_file", "view_file", "read":
		for _, key := range []string{"Path", "AbsolutePath", "file_path", "path"} {
			if p := strArg(args, key); p != "" {
				if ids := matcher.MatchPathAssets(p); len(ids) > 0 {
					for _, id := range ids {
						emit(id)
					}
					return
				}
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
			emit(id)
		}
	case "run_command", "bash", "shell", "exec_command":
		for _, key := range []string{"CommandLine", "command", "cmd"} {
			if cmd := strArg(args, key); cmd != "" {
				for _, id := range matcher.MatchCommands(cmd) {
					emit(id)
				}
				return
			}
		}
	default:
		// Direct MCP tool calls (e.g. Claude `mcp__server__tool` or eager MCP tools).
		for _, id := range matcher.MatchMCP("", tn) {
			emit(id)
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
