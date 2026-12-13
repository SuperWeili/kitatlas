package sysprobe

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// InstalledAppEntry represents a read-only entry from the Windows Uninstall registry.
type InstalledAppEntry struct {
	DisplayName          string `json:"display_name"`
	DisplayVersion       string `json:"display_version,omitempty"`
	InstallLocation      string `json:"install_location,omitempty"`
	UninstallString      string `json:"uninstall_string,omitempty"`
	QuietUninstallString string `json:"quiet_uninstall_string,omitempty"`
	InstallDate          string `json:"install_date,omitempty"`
}

// PreferredUninstallString returns QuietUninstallString if present, otherwise UninstallString.
func (e InstalledAppEntry) PreferredUninstallString() string {
	if s := strings.TrimSpace(e.QuietUninstallString); s != "" {
		return s
	}
	return strings.TrimSpace(e.UninstallString)
}

// ParseUninstallCommand parses a Windows registry UninstallString into a safe, non-shell-injected
// argv slice suitable for direct exec.CommandContext execution.
func ParseUninstallCommand(raw string) ([]string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	if strings.ContainsAny(s, ";&|`$><\r\n") {
		return nil, false
	}

	var args []string
	// Case 1: Quoted executable path at start ("C:\Program Files\...\unins000.exe" /SILENT)
	if strings.HasPrefix(s, `"`) {
		end := strings.IndexByte(s[1:], '"')
		if end <= 0 {
			return nil, false
		}
		exe := strings.TrimSpace(s[1 : end+1])
		if exe == "" {
			return nil, false
		}
		args = append(args, exe)
		rest := strings.TrimSpace(s[end+2:])
		if rest != "" {
			toks, ok := splitSimpleArgs(rest)
			if !ok {
				return nil, false
			}
			args = append(args, toks...)
		}
	} else if fi, err := os.Stat(s); err == nil && !fi.IsDir() {
		// Case 2: Exact existing unquoted file path with spaces (e.g. C:\Program Files\Google\...\uninstall.exe)
		args = []string{s}
	} else if exe, rest, ok := splitByWindowsExeExt(s); ok {
		// Case 3: Unquoted Windows executable path (possibly with spaces) followed by optional flags
		args = append(args, exe)
		if rest != "" {
			toks, tokOK := splitSimpleArgs(rest)
			if !tokOK {
				return nil, false
			}
			args = append(args, toks...)
		}
	} else {
		// Case 4: Bare command name like `msiexec /I {GUID}`
		toks, ok := splitSimpleArgs(s)
		if !ok || len(toks) == 0 {
			return nil, false
		}
		args = toks
	}

	if len(args) == 0 {
		return nil, false
	}
	exe := strings.TrimSpace(args[0])
	if isFlagLikeExe(exe) {
		return nil, false
	}

	// Normalize msiexec /I {GUID} -> /X {GUID} so uninstall never accidentally runs install/repair.
	baseExe := strings.ToLower(baseAnySlash(exe))
	if baseExe == "msiexec" || baseExe == "msiexec.exe" {
		args[0] = "msiexec.exe"
		for i := 1; i < len(args); i++ {
			low := strings.ToLower(args[i])
			if low == "/i" {
				args[i] = "/x"
			} else if strings.HasPrefix(low, "/i{") {
				args[i] = "/x" + args[i][2:]
			}
		}
	}

	return args, true
}

func splitByWindowsExeExt(s string) (string, string, bool) {
	low := strings.ToLower(s)
	for _, ext := range []string{".exe", ".bat", ".cmd"} {
		offset := 0
		for {
			idx := strings.Index(low[offset:], ext)
			if idx < 0 {
				break
			}
			end := offset + idx + len(ext)
			if end == len(s) || s[end] == ' ' || s[end] == '\t' {
				exe := strings.TrimSpace(s[:end])
				rest := strings.TrimSpace(s[end:])
				if !isFlagLikeExe(exe) {
					return exe, rest, true
				}
			}
			offset = end
		}
	}
	return "", "", false
}

func isFlagLikeExe(exe string) bool {
	if exe == "" || strings.HasPrefix(exe, "-") {
		return true
	}
	return strings.HasPrefix(exe, "/") && !strings.Contains(exe[1:], "/")
}

func splitSimpleArgs(s string) ([]string, bool) {
	var out []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if inQuote {
		return nil, false
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out, true
}

// ResolveRegistryPaths derives executable path and install root folder from a registry entry.
func ResolveRegistryPaths(e InstalledAppEntry) (exePath string, rootDir string) {
	loc := strings.TrimSpace(strings.Trim(e.InstallLocation, `"'`))
	if loc != "" {
		low := strings.ToLower(loc)
		isFile := strings.HasSuffix(low, ".exe") || strings.HasSuffix(low, ".bat") || strings.HasSuffix(low, ".cmd")
		if !isFile {
			if fi, err := os.Stat(loc); err == nil && !fi.IsDir() {
				isFile = true
			}
		}
		if isFile {
			exePath = loc
			rootDir = dirAnySlash(loc)
		} else {
			rootDir = trimTrailingAnySlash(loc)
		}
	}
	if rootDir == "" {
		if args, ok := ParseUninstallCommand(e.PreferredUninstallString()); ok && len(args) > 0 {
			uExe := args[0]
			uBase := strings.ToLower(baseAnySlash(uExe))
			if uBase != "msiexec.exe" && uBase != "msiexec" && uBase != "rundll32.exe" && uBase != "cmd.exe" {
				d := dirAnySlash(uExe)
				if d != "" && !isGenericSystemDir(d) {
					rootDir = d
				}
			}
		}
	}
	return exePath, rootDir
}

// MatchInstalledApp finds the best matching Windows Uninstall registry entry for a software asset.
func MatchInstalledApp(entries []InstalledAppEntry, name, assetPath, installRoot string) (InstalledAppEntry, bool) {
	entry, _, ok := MatchInstalledAppWithConfidence(entries, name, assetPath, installRoot)
	return entry, ok
}

// MatchInstalledAppWithConfidence matches a software asset against Windows Uninstall registry entries
// and reports whether the match was backed by physical path overlap (strong evidence) vs name-only.
func MatchInstalledAppWithConfidence(entries []InstalledAppEntry, name, assetPath, installRoot string) (InstalledAppEntry, bool, bool) {
	if len(entries) == 0 {
		return InstalledAppEntry{}, false, false
	}

	normRoot := normRegistryPath(installRoot)
	normPath := normRegistryPath(assetPath)
	normPathDir := normRegistryPath(dirAnySlash(assetPath))
	hasAssetPath := (normRoot != "" && !isGenericSystemDir(installRoot)) ||
		(normPathDir != "" && !isGenericSystemDir(dirAnySlash(assetPath)))
	targetNorm := normAppToken(name)
	targetWords := appWordSet(name)

	var best InstalledAppEntry
	bestScore := 0
	bestPathMatched := false

	for _, e := range entries {
		if strings.TrimSpace(e.DisplayName) == "" {
			continue
		}
		if strings.TrimSpace(e.InstallLocation) == "" && strings.TrimSpace(e.PreferredUninstallString()) == "" {
			continue
		}

		score := 0
		pathMatched := false
		exePath, regRoot := ResolveRegistryPaths(e)
		normRegRoot := normRegistryPath(regRoot)
		normRegExe := normRegistryPath(exePath)
		hasRegPath := normRegRoot != "" && !isGenericSystemDir(regRoot)

		// 1. Directory / path containment (highest confidence)
		if hasRegPath {
			if normRoot != "" && !isGenericSystemDir(installRoot) && pathsOverlap(normRegRoot, normRoot) {
				score += 100
				pathMatched = true
			} else if normPathDir != "" && !isGenericSystemDir(dirAnySlash(assetPath)) && pathsOverlap(normRegRoot, normPathDir) {
				score += 95
				pathMatched = true
			}
		}
		if normRegExe != "" && normPath != "" && normRegExe == normPath {
			score += 110
			pathMatched = true
		}

		// Path conflict: both asset and registry entry declare concrete non-system roots that do NOT overlap.
		pathConflict := hasAssetPath && hasRegPath && !pathMatched

		// 2. DisplayName similarity (strictly guarded against short-substring false positives)
		dispNorm := normAppToken(e.DisplayName)
		if targetNorm != "" && dispNorm != "" {
			if dispNorm == targetNorm && len(dispNorm) >= 2 {
				if pathConflict {
					// Even exact name match across distinct concrete roots stays below path-matched confidence
					// unless both names are reasonably specific (>= 5 chars).
					if len(dispNorm) >= 5 {
						score += 65
					}
				} else {
					score += 85
				}
			} else if !pathConflict {
				shortLen, longLen := len(dispNorm), len(targetNorm)
				if shortLen > longLen {
					shortLen, longLen = longLen, shortLen
				}
				if shortLen >= 5 && float64(shortLen)/float64(longLen) >= 0.60 &&
					(strings.Contains(targetNorm, dispNorm) || strings.Contains(dispNorm, targetNorm)) {
					score += 65
				} else {
					dispWords := appWordSet(e.DisplayName)
					ov := overlapScore(targetWords, dispWords)
					minW := len(targetWords)
					if len(dispWords) < minW {
						minW = len(dispWords)
					}
					if ov >= 2 && minW > 0 && ov == minW {
						score += 60
					}
				}
			}
		}

		// Slight preference for entries that actually provide an uninstall command
		if score > 0 && strings.TrimSpace(e.PreferredUninstallString()) != "" {
			score += 5
		}

		if score > bestScore {
			bestScore = score
			best = e
			bestPathMatched = pathMatched
		}
	}

	if bestScore < 60 {
		return InstalledAppEntry{}, false, false
	}
	return best, bestPathMatched, true
}

func pathsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func normRegistryPath(p string) string {
	s := strings.TrimSpace(strings.Trim(p, `"'`))
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, `\`, `/`)
	s = strings.TrimRight(s, `/`)
	return strings.ToLower(s)
}

func dirAnySlash(p string) string {
	s := strings.TrimRight(strings.TrimSpace(strings.Trim(p, `"'`)), `/\`)
	if s == "" {
		return ""
	}
	idx := strings.LastIndexAny(s, `/\`)
	if idx <= 0 {
		return ""
	}
	return s[:idx]
}

func trimTrailingAnySlash(p string) string {
	return strings.TrimRight(strings.TrimSpace(p), `/\`)
}

func baseAnySlash(p string) string {
	s := strings.TrimRight(strings.TrimSpace(p), `/\`)
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		return s[idx+1:]
	}
	return filepath.Base(s)
}

func isGenericSystemDir(p string) bool {
	n := normRegistryPath(p)
	if n == "" || len(n) <= 3 {
		return true
	}
	switch n {
	case "c:/program files", "c:/program files (x86)", "c:/windows", "c:/windows/system32", "c:/users":
		return true
	}
	return false
}

func normAppToken(s string) string {
	words := appWordSlice(s)
	return strings.Join(words, "")
}

func appWordSet(s string) map[string]bool {
	words := appWordSlice(s)
	out := make(map[string]bool, len(words))
	for _, w := range words {
		out[w] = true
	}
	return out
}

func appWordSlice(s string) []string {
	// Split camelCase boundaries (e.g. GoogleDriveSetup -> Google Drive Setup)
	var expanded strings.Builder
	runes := []rune(s)
	for i, r := range runes {
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(runes[i-1]) {
			expanded.WriteByte(' ')
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			expanded.WriteRune(unicode.ToLower(r))
		} else {
			expanded.WriteByte(' ')
		}
	}
	stop := map[string]bool{
		"for": true, "desktop": true, "windows": true, "win": true, "win64": true, "win32": true,
		"x64": true, "amd64": true, "arm64": true, "setup": true, "installer": true, "install": true,
		"the": true, "app": true, "client": true, "edition": true, "exe": true, "msi": true,
	}
	var out []string
	for _, tok := range strings.Fields(expanded.String()) {
		if stop[tok] || len(tok) == 0 {
			continue
		}
		// Skip pure version tokens like "134", "v1"
		allDigit := true
		for _, r := range tok {
			if !unicode.IsDigit(r) && r != 'v' {
				allDigit = false
				break
			}
		}
		if allDigit {
			continue
		}
		out = append(out, tok)
	}
	return out
}

func overlapScore(a, b map[string]bool) int {
	n := 0
	for k := range a {
		if b[k] {
			n++
		}
	}
	return n
}
