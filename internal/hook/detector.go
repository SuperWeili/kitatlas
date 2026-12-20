package hook

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
)

// EventKind categorizes a shell command observed during PostToolUse.
type EventKind string

const (
	EventNone      EventKind = ""
	EventInstall   EventKind = "install"
	EventUninstall EventKind = "uninstall"
	EventRecorded  EventKind = "recorded"
)

// Detection holds a high-signal machine-level install/uninstall capture with zero secrets.
type Detection struct {
	Kind               EventKind `json:"kind"`
	Method             string    `json:"method,omitempty"`
	Target             string    `json:"target,omitempty"`
	InstallRoot        string    `json:"install_root,omitempty"`
	ResolvedPath       string    `json:"resolved_path,omitempty"`
	AutoCaptured       bool      `json:"auto_captured,omitempty"`
	SuggestedUninstall string    `json:"suggested_uninstall,omitempty"`
	Command            string    `json:"command,omitempty"`
}

var (
	// Matches `kitatlas add`, `"D:\...\kitatlas.exe" add`, `'...\kitatlas.exe' --home D:\foo add`, etc. at statement start.
	reKitAtlasLedger = regexp.MustCompile(`(?i)^(?:"[^"\r\n]*[/\\]kitatlas(?:\.exe)?"|'[^'\r\n]*[/\\]kitatlas(?:\.exe)?'|[^\s"']*[/\\]kitatlas(?:\.exe)?|kitatlas(?:\.exe)?)(?:\s+--home(?:=|\s+)(?:"[^"]+"|'[^']+'|\S+))*\s+(?:add|register|rm|remove|del|uninstall\b[^\n]*--clean-record)\b`)

	// Global package manager installs (matched strictly at the head of each top-level shell statement).
	reWingetInstall = regexp.MustCompile(`(?i)^(?:sudo\s+)?winget(?:\.exe)?\s+install\b(.*)$`)
	reScoopInstall  = regexp.MustCompile(`(?i)^scoop\s+install\b(.*)$`)
	reChocoInstall  = regexp.MustCompile(`(?i)^choco(?:\.exe)?\s+install\b(.*)$`)
	reBrewInstall   = regexp.MustCompile(`(?i)^brew\s+install\b(.*)$`)
	reNPMGlobal     = regexp.MustCompile(`(?i)^(?:sudo\s+)?npm(?:\.cmd)?\s+(?:(-g|--global)\s+)?(?:i|install|add)\b(.*)$`)
	rePNPMGlobal    = regexp.MustCompile(`(?i)^(?:sudo\s+)?pnpm(?:\.cmd)?\s+(?:(-g|--global)\s+)?(?:i|install|add)\b(.*)$`)
	reBunGlobal     = regexp.MustCompile(`(?i)^(?:sudo\s+)?bun(?:\.exe)?\s+(?:(-g|--global)\s+)?(?:i|install|add)\b(.*)$`)
	rePipxInstall   = regexp.MustCompile(`(?i)^pipx\s+install\b(.*)$`)
	reUVToolInstall = regexp.MustCompile(`(?i)^uv(?:\.exe)?\s+tool\s+install\b(.*)$`)
	reGoInstall     = regexp.MustCompile(`(?i)^(?:[A-Z_][A-Z0-9_]*=\S+\s+)*go(?:\.exe)?\s+install\b(.*)$`)
	reCargoInstall  = regexp.MustCompile(`(?i)^cargo(?:\.exe)?\s+install\b(.*)$`)

	// AI extension / plugin / MCP installs
	reAGYPlugin    = regexp.MustCompile(`(?i)^agy(?:\.exe)?\s+plugin\s+install\b(.*)$`)
	reClaudePlugin = regexp.MustCompile(`(?i)^claude(?:\.exe)?\s+plugin\s+install\b(.*)$`)
	reCodexMCP     = regexp.MustCompile(`(?i)^codex(?:\.exe)?\s+mcp\s+add\b(.*)$`)
	reClaudeMCP    = regexp.MustCompile(`(?i)^claude(?:\.exe)?\s+mcp\s+add\b(.*)$`)
	reSkillsAdd    = regexp.MustCompile(`(?i)^(?:npx\s+(?:-y\s+)?skills|git\s+skill)\s+add\b(.*)$`)
	reArchiveDest  = regexp.MustCompile(`(?i)^(?:Expand-Archive|\[System\.IO\.Compression\.ZipFile\]::ExtractToDirectory|tar(?:\.exe)?\s+-[a-z]*x[a-z]*f)\b(.*)$`)
	reMsiExec      = regexp.MustCompile(`(?i)^msiexec(?:\.exe)?\s+.*?/i\s+("[^"]+"|'[^']+'|[^\s]+)(.*)$`)
	reSetupExec    = regexp.MustCompile(`(?i)^(?:Start-Process\s+(?:-FilePath\s+)?)?("[^"\r\n]*(?:setup|installer)[^"\r\n]*\.(?:exe|msi)"|'[^'\r\n]*(?:setup|installer)[^'\r\n]*\.(?:exe|msi)'|[^\s"']*(?:setup|installer)[^\s"']*\.(?:exe|msi))(?:\s+(.*)|$)`)
	reDirectExeDL  = regexp.MustCompile(`(?i)^(?:Invoke-WebRequest|iwr|curl(?:\.exe)?)\b(.*)$`)

	// Uninstalls (mirrors every supported global install manager + AI extensions, anchored to statement start)
	reUninstall = regexp.MustCompile(`(?i)^(?:sudo\s+)?(?:(winget|scoop|choco|brew|pipx|cargo)\s+uninstall\b(.*)$|(uv\s+tool)\s+uninstall\b(.*)$|(npm|pnpm|bun)\s+(?:(-g|--global)\s+)?(?:uninstall|rm|remove)\b(.*)$|(agy\s+plugin\s+uninstall|claude\s+plugin\s+uninstall|codex\s+mcp\s+remove|claude\s+mcp\s+remove)\b(.*)$)`)

	reHeredocStart = regexp.MustCompile(`<<(-?)\s*['"]?([A-Za-z_][A-Za-z0-9_-]*)['"]?`)

	reDestFlag     = regexp.MustCompile(`(?i)(?:-DestinationPath|-C)\s+("[^"]+"|'[^']+'|[^\s;&|]+)`)
	reOutFileFlag  = regexp.MustCompile(`(?i)(?:-OutFile|-o|--output)\s+("[^"]+"|'[^']+'|[^\s;&|]+)`)
	reInstallDir   = regexp.MustCompile(`(?i)(?:INSTALLDIR|TARGETDIR|APPDIR|/DIR|/D)=("[^"]+"|'[^']+'|[^\s;&|]+)`)
	reLocationFlag = regexp.MustCompile(`(?i)(?:--location|-l)(?:=|\s+)("[^"]+"|'[^']+'|[^\s;&|]+)`)
	reExtractPair  = regexp.MustCompile(`(?i)ExtractToDirectory\s*\([^,]+,\s*("[^"]+"|'[^']+'|[^)\s]+)`)

	reAddNameFlag = regexp.MustCompile(`(?i)--name(?:=|\s+)("[^"]+"|'[^']+'|[^\s;&|]+)`)
	reAddPathFlag = regexp.MustCompile(`(?i)--path(?:=|\s+)("[^"]+"|'[^']+'|[^\s;&|]+)`)
	reRmArg       = regexp.MustCompile(`(?i)\b(?:rm|remove|del|uninstall)\s+("[^"]+"|'[^']+'|[^\s;&|-][^\s;&|]*)`)
)

// ClassifyCommand inspects a completed shell command with high precision and zero project-dependency false positives.
// Multi-line strings, commit messages, heredocs, and PowerShell here-strings are parsed quote-aware so
// embedded prose or example commands never trigger false install/uninstall detections.
func ClassifyCommand(rawCmd string) Detection {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return Detection{}
	}
	stmts := splitShellStatements(cmd)
	for _, stmt := range stmts {
		if reKitAtlasLedger.MatchString(stmt) {
			return Detection{Kind: EventRecorded}
		}
	}
	for _, stmt := range stmts {
		if det := classifyStatement(stmt); det.Kind != EventNone {
			return det
		}
	}
	return Detection{}
}

func classifyStatement(cmd string) Detection {
	if cmd == "" {
		return Detection{}
	}

	// 1. Uninstall commands
	if m := reUninstall.FindStringSubmatch(cmd); len(m) > 0 {
		// Group 5 = npm|pnpm|bun; require -g/--global either before (m[6]) or after (m[7]) subcommand.
		if m[5] != "" && m[6] == "" && !hasGlobalFlag(m[7]) {
			return Detection{}
		}
		method := "uninstall"
		if m[8] != "" {
			method = "ext-uninstall"
		}
		target := firstNonEmptyArg(m[2], m[4], m[7], m[9])
		if target == "" {
			target = "package"
		}
		return Detection{
			Kind:    EventUninstall,
			Method:  method,
			Target:  target,
			Command: sanitizeMatchedCmd(m[0]),
		}
	}

	// 2. Global package manager installs
	if m := reWingetInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		det := installDet("winget", pkg, "winget uninstall "+pkg, sanitizeMatchedCmd(m[0]))
		if loc := extractLocationFlag(m[1]); loc != "" {
			det.InstallRoot = loc
		}
		return det
	}
	if m := reScoopInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("scoop", pkg, "scoop uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reChocoInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("choco", pkg, "choco uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reBrewInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("brew", pkg, "brew uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reNPMGlobal.FindStringSubmatch(cmd); len(m) > 2 && (m[1] != "" || hasGlobalFlag(m[2])) {
		pkg := stripPackageVersion(extractPkgName(m[2]))
		return installDet("npm-global", pkg, "npm uninstall -g "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := rePNPMGlobal.FindStringSubmatch(cmd); len(m) > 2 && (m[1] != "" || hasGlobalFlag(m[2])) {
		pkg := stripPackageVersion(extractPkgName(m[2]))
		return installDet("pnpm-global", pkg, "pnpm remove -g "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reBunGlobal.FindStringSubmatch(cmd); len(m) > 2 && (m[1] != "" || hasGlobalFlag(m[2])) {
		pkg := stripPackageVersion(extractPkgName(m[2]))
		return installDet("bun-global", pkg, "bun remove -g "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := rePipxInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("pipx", pkg, "pipx uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reUVToolInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("uv-tool", pkg, "uv tool uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reGoInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("go-install", pkg, "Remove binary installed by `go install` from GOPATH/bin", sanitizeMatchedCmd(m[0]))
	}
	if m := reCargoInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("cargo-install", pkg, "cargo uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}

	// 3. AI extensions / MCP / Skills
	if m := reAGYPlugin.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("agy-plugin", pkg, "agy plugin uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reClaudePlugin.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("claude-plugin", pkg, "claude plugin uninstall "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reCodexMCP.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("codex-mcp", pkg, "codex mcp remove "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reClaudeMCP.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("claude-mcp", pkg, "claude mcp remove "+pkg, sanitizeMatchedCmd(m[0]))
	}
	if m := reSkillsAdd.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("skill-install", pkg, "Remove installed skill folder from ~/.agents/skills or workspace .agents/skills", sanitizeMatchedCmd(m[0]))
	}

	// 4. Archive extraction to a durable (non-temp) destination path
	if m := reArchiveDest.FindStringSubmatch(cmd); len(m) > 1 {
		dest := extractArchiveDestination(cmd)
		if isDurableDest(dest) {
			det := installDet("zip-extract", dest, "Delete "+dest+" and revert any PATH/env changes", sanitizeMatchedCmd(m[0]))
			det.InstallRoot = dest
			return det
		}
	}

	// 5. MSI / setup installer execution
	if m := reMsiExec.FindStringSubmatch(cmd); len(m) > 1 {
		msi := strings.Trim(m[1], `"'`)
		if isOSMaintenanceInstaller(msi) {
			return Detection{}
		}
		target := cleanInstallerBaseName(msi)
		det := installDet("msi-install", target, "Uninstall via Windows Installed Apps or msiexec /x "+msi, sanitizeMatchedCmd(m[0]))
		if len(m) > 2 {
			if dir := extractInstallDirFlag(m[2]); dir != "" {
				det.InstallRoot = dir
			}
		}
		return det
	}
	if m := reSetupExec.FindStringSubmatch(cmd); len(m) > 1 {
		exe := strings.Trim(m[1], `"'`)
		if isOSMaintenanceInstaller(exe) {
			return Detection{}
		}
		target := cleanInstallerBaseName(exe)
		det := installDet("installer", target, "Run the application's uninstaller or remove via Windows Installed Apps", sanitizeMatchedCmd(m[0]))
		if len(m) > 2 {
			if dir := extractInstallDirFlag(m[2]); dir != "" {
				det.InstallRoot = dir
			}
		}
		return det
	}

	// 6. Direct binary download (.exe) into a durable (non-temp) folder
	if m := reDirectExeDL.FindStringSubmatch(cmd); len(m) > 1 {
		if om := reOutFileFlag.FindStringSubmatch(m[1]); len(om) > 1 {
			outFile := strings.Trim(om[1], `"'`)
			if strings.EqualFold(filepath.Ext(outFile), ".exe") && isDurableDest(outFile) {
				det := installDet("direct-download", outFile, "Delete "+outFile, sanitizeMatchedCmd(m[0]))
				det.ResolvedPath = outFile
				det.InstallRoot = filepath.Dir(outFile)
				return det
			}
		}
	}

	return Detection{}
}

// splitShellStatements splits a POSIX or PowerShell command into top-level executable statements
// while respecting single/double quotes, escape pairs, PowerShell here-strings, and POSIX heredocs.
func splitShellStatements(raw string) []string {
	var stmts []string
	var cur strings.Builder

	flush := func() {
		s := stripStatementPrefix(cur.String())
		cur.Reset()
		if s != "" {
			stmts = append(stmts, s)
		}
	}

	inSingle := false
	inDouble := false
	hereStrQuote := byte(0) // '"' for @"..."@ or '\'' for @'...'@
	heredocDelim := ""
	heredocStripTabs := false
	inHeredocBody := false
	atLineStart := true

	n := len(raw)
	for i := 0; i < n; {
		// 1. Inside PowerShell here-string (@"..."@ or @'...'@): ends only on a line starting with "@ or '@.
		if hereStrQuote != 0 {
			if atLineStart && i+1 < n && raw[i] == hereStrQuote && raw[i+1] == '@' {
				cur.WriteByte(raw[i])
				cur.WriteByte(raw[i+1])
				hereStrQuote = 0
				atLineStart = false
				i += 2
				continue
			}
			ch := raw[i]
			cur.WriteByte(ch)
			atLineStart = ch == '\n'
			i++
			continue
		}

		// 2. Inside POSIX heredoc body: consume entire lines until a line matches heredocDelim.
		if inHeredocBody {
			lineEnd := i
			for lineEnd < n && raw[lineEnd] != '\n' {
				lineEnd++
			}
			line := strings.TrimSuffix(raw[i:lineEnd], "\r")
			check := line
			if heredocStripTabs {
				check = strings.TrimLeft(check, "\t")
			}
			if check == heredocDelim {
				heredocDelim = ""
				heredocStripTabs = false
				inHeredocBody = false
			}
			if lineEnd < n {
				i = lineEnd + 1
			} else {
				i = n
			}
			atLineStart = true
			continue
		}

		ch := raw[i]

		// 3. Inside single quotes: literal except PowerShell doubled '' (handled naturally by toggle).
		if inSingle {
			cur.WriteByte(ch)
			if ch == '\'' {
				inSingle = false
			}
			atLineStart = ch == '\n'
			i++
			continue
		}

		// 4. Inside double quotes: respect Bash \" / \\ and PowerShell `" / `` escapes.
		if inDouble {
			if (ch == '\\' || ch == '`') && i+1 < n {
				next := raw[i+1]
				if next == '"' || next == ch {
					cur.WriteByte(ch)
					cur.WriteByte(next)
					atLineStart = false
					i += 2
					continue
				}
			}
			cur.WriteByte(ch)
			if ch == '"' {
				inDouble = false
			}
			atLineStart = ch == '\n'
			i++
			continue
		}

		// 5. Top-level (outside quotes): detect PowerShell here-string start (@" or @' followed by newline).
		if ch == '@' && i+1 < n && (raw[i+1] == '"' || raw[i+1] == '\'') {
			j := i + 2
			for j < n && (raw[j] == ' ' || raw[j] == '\t') {
				j++
			}
			if j < n && (raw[j] == '\n' || (raw[j] == '\r' && j+1 < n && raw[j+1] == '\n')) {
				hereStrQuote = raw[i+1]
				if raw[j] == '\r' {
					j++
				}
				cur.WriteString(raw[i : j+1])
				atLineStart = true
				i = j + 1
				continue
			}
		}

		// 6. Top-level POSIX heredoc marker (<<EOF / <<'EOF' / <<-EOF).
		if ch == '<' && i+1 < n && raw[i+1] == '<' && (i+2 >= n || raw[i+2] != '<') && heredocDelim == "" {
			if m := reHeredocStart.FindStringSubmatchIndex(raw[i:]); m != nil && m[0] == 0 {
				heredocStripTabs = raw[i+m[2]:i+m[3]] == "-"
				heredocDelim = raw[i+m[4] : i+m[5]]
				cur.WriteString(raw[i : i+m[1]])
				atLineStart = false
				i += m[1]
				continue
			}
		}

		if ch == '\'' {
			inSingle = true
			cur.WriteByte(ch)
			atLineStart = false
			i++
			continue
		}
		if ch == '"' {
			inDouble = true
			cur.WriteByte(ch)
			atLineStart = false
			i++
			continue
		}

		// 7. Top-level statement separators: newline, ;, &&, ||, |, and trailing/infix &.
		if ch == '\r' || ch == '\n' {
			flush()
			if ch == '\r' && i+1 < n && raw[i+1] == '\n' {
				i += 2
			} else {
				i++
			}
			if heredocDelim != "" {
				inHeredocBody = true
			}
			atLineStart = true
			continue
		}
		if ch == ';' {
			flush()
			atLineStart = false
			i++
			continue
		}
		if ch == '|' {
			flush()
			if i+1 < n && raw[i+1] == '|' {
				i += 2
			} else {
				i++
			}
			atLineStart = false
			continue
		}
		if ch == '&' {
			if i+1 < n && raw[i+1] == '&' {
				flush()
				atLineStart = false
				i += 2
				continue
			}
			// Preserve redirection (2>&1, >&2) and PowerShell leading call operator (& "setup.exe").
			prevIsRedirect := i > 0 && raw[i-1] == '>'
			hasContent := strings.TrimSpace(cur.String()) != ""
			if !prevIsRedirect && hasContent {
				flush()
				atLineStart = false
				i++
				continue
			}
		}

		cur.WriteByte(ch)
		atLineStart = false
		i++
	}
	flush()
	return stmts
}

func stripStatementPrefix(s string) string {
	s = strings.TrimSpace(s)
	for {
		if strings.HasPrefix(s, "&") && len(s) > 1 && (s[1] == ' ' || s[1] == '\t' || s[1] == '"' || s[1] == '\'') {
			s = strings.TrimSpace(s[1:])
			continue
		}
		if strings.HasPrefix(s, ". ") || strings.HasPrefix(s, ".\t") {
			s = strings.TrimSpace(s[1:])
			continue
		}
		break
	}
	return s
}

func isOSMaintenanceInstaller(p string) bool {
	sl := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(p), `\`, `/`))
	if sl == "" {
		return true
	}
	base := filepath.Base(sl)
	if base == "setuphost.exe" || base == "setupprep.exe" || base == "windowsupdatebox.exe" || base == "tiworker.exe" {
		return true
	}
	for _, seg := range []string{
		"/$windows.~bt/", "/$windows.~ws/",
		"c:/windows/servicing/", "c:/windows/winsxs/", "c:/windows/softwaredistribution/",
	} {
		if strings.Contains(sl, seg) {
			return true
		}
	}
	return false
}

// IsAIExtensionEvent reports whether a detection represents an AI Skill/MCP/Plugin install or removal
// that warrants refreshing snapshot.auto.json so subsequent `find --ai` calls stay fresh.
func sanitizeMatchedCmd(rawMatch string) string {
	s := strings.TrimSpace(rawMatch)
	s = strings.TrimLeft(s, ";&|\r\n \t")
	s = strings.TrimSpace(s)
	return model.TruncateSummary(redact.ScrubText(s, nil), 200)
}

func IsAIExtensionEvent(det Detection) bool {
	switch det.Method {
	case "agy-plugin", "claude-plugin", "codex-mcp", "claude-mcp", "skill-install", "ext-uninstall":
		return true
	default:
		return false
	}
}

// ExtractLedgerTargets extracts candidate asset names/paths from a `kitatlas add` or `kitatlas rm` command
// for per-item debt settlement.
func ExtractLedgerTargets(rawCmd string) []string {
	var targets []string
	addTok := func(raw string) {
		clean := strings.TrimSpace(strings.Trim(raw, `"'`))
		if clean == "" {
			return
		}
		targets = append(targets, strings.ToLower(clean))
		base := strings.TrimSuffix(filepath.Base(clean), filepath.Ext(clean))
		if base != "" && base != "." && base != string(filepath.Separator) {
			targets = append(targets, strings.ToLower(base))
		}
	}
	for _, m := range reAddNameFlag.FindAllStringSubmatch(rawCmd, -1) {
		addTok(m[1])
	}
	for _, m := range reAddPathFlag.FindAllStringSubmatch(rawCmd, -1) {
		addTok(m[1])
	}
	for _, m := range reRmArg.FindAllStringSubmatch(rawCmd, -1) {
		addTok(m[1])
	}
	return targets
}

func extractArchiveDestination(cmd string) string {
	if m := reDestFlag.FindStringSubmatch(cmd); len(m) > 1 {
		return strings.Trim(m[1], `"'`)
	}
	if m := reExtractPair.FindStringSubmatch(cmd); len(m) > 1 {
		return strings.Trim(m[1], `"'`)
	}
	return ""
}

func extractLocationFlag(argStr string) string {
	if m := reLocationFlag.FindStringSubmatch(argStr); len(m) > 1 {
		return strings.Trim(m[1], `"'`)
	}
	return ""
}

func extractInstallDirFlag(argStr string) string {
	if m := reInstallDir.FindStringSubmatch(argStr); len(m) > 1 {
		return strings.Trim(m[1], `"'`)
	}
	return ""
}

func isDurableDest(dest string) bool {
	d := strings.TrimSpace(dest)
	if d == "" {
		return false
	}
	low := strings.ToLower(strings.ReplaceAll(d, `\`, `/`))
	for _, skip := range []string{"/tmp", "/temp", "node_modules", "/downloads/", "appdata/local/temp"} {
		if strings.Contains(low, skip) {
			return false
		}
	}
	return true
}

func cleanInstallerBaseName(p string) string {
	base := filepath.Base(strings.ReplaceAll(p, `\`, `/`))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	for _, suffix := range []string{"-setup", "_setup", "setup", "-installer", "_installer", "installer", "-x64", "-amd64", "-win64"} {
		low := strings.ToLower(base)
		if strings.HasSuffix(low, suffix) && len(base) > len(suffix)+1 {
			base = base[:len(base)-len(suffix)]
		}
	}
	base = strings.Trim(base, "-_. ")
	if base == "" {
		return "installer"
	}
	return base
}

func installDet(method, target, uninstall, cmd string) Detection {
	if target == "" {
		target = method
	}
	return Detection{
		Kind:               EventInstall,
		Method:             method,
		Target:             target,
		SuggestedUninstall: strings.TrimSpace(uninstall),
		Command:            cmd,
	}
}

func hasGlobalFlag(args string) bool {
	for _, tok := range strings.Fields(args) {
		if tok == "-g" || tok == "--global" {
			return true
		}
	}
	return false
}

func stripPackageVersion(pkg string) string {
	t := strings.TrimSpace(pkg)
	if idx := strings.LastIndex(t, "@"); idx > 0 {
		return t[:idx]
	}
	return t
}

func firstNonEmptyArg(parts ...string) string {
	for _, p := range parts {
		if pkg := extractPkgName(p); pkg != "" {
			return pkg
		}
	}
	return ""
}

func extractPkgName(argStr string) string {
	fields := strings.Fields(argStr)
	skipNext := false
	takeNext := false
	for _, f := range fields {
		clean := strings.Trim(f, `"'`)
		if takeNext {
			return clean
		}
		if skipNext {
			skipNext = false
			continue
		}
		if clean == "" {
			continue
		}
		if strings.HasPrefix(clean, "-") {
			switch strings.ToLower(clean) {
			case "--id", "-i":
				takeNext = true
				continue
			case "-e", "--exact", "-y", "--yes", "-g", "--global", "--cask", "--accept-package-agreements", "--accept-source-agreements", "--silent":
				continue
			case "--source", "-s", "--location", "-l", "--version", "-v", "--scope", "--transport":
				skipNext = true
				continue
			default:
				if strings.HasPrefix(strings.ToLower(clean), "--id=") {
					return strings.Trim(clean[5:], `"'`)
				}
				continue
			}
		}
		return clean
	}
	return ""
}
