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
	// Matches `kitatlas add`, `"D:\...\kitatlas.exe" add`, `& '...\kitatlas.exe' --home D:\foo add`, etc.
	reKitAtlasLedger = regexp.MustCompile(`(?i)\bkitatlas(?:\.exe)?["']?(?:\s+--home(?:=|\s+)(?:"[^"]+"|'[^']+'|\S+))*\s+(?:add|register|rm|remove|del|uninstall\b[^\n]*--clean-record)\b`)

	// Global package manager installs (anchored to shell command boundaries; never matches prose inside flags/commit messages).
	reWingetInstall = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:sudo\s+)?winget(?:\.exe)?\s+install\b([^\n;&|]+)`)
	reScoopInstall  = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)scoop\s+install\b([^\n;&|]+)`)
	reChocoInstall  = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)choco(?:\.exe)?\s+install\b([^\n;&|]+)`)
	reBrewInstall   = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)brew\s+install\b([^\n;&|]+)`)
	reNPMGlobal     = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:sudo\s+)?npm(?:\.cmd)?\s+(?:(-g|--global)\s+)?(?:i|install|add)\b([^\n;&|]+)`)
	rePNPMGlobal    = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:sudo\s+)?pnpm(?:\.cmd)?\s+(?:(-g|--global)\s+)?(?:i|install|add)\b([^\n;&|]+)`)
	reBunGlobal     = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:sudo\s+)?bun(?:\.exe)?\s+(?:(-g|--global)\s+)?(?:i|install|add)\b([^\n;&|]+)`)
	rePipxInstall   = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)pipx\s+install\b([^\n;&|]+)`)
	reUVToolInstall = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)uv(?:\.exe)?\s+tool\s+install\b([^\n;&|]+)`)
	reGoInstall     = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:[A-Z_][A-Z0-9_]*=\S+\s+)*go(?:\.exe)?\s+install\b([^\n;&|]+)`)
	reCargoInstall  = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)cargo(?:\.exe)?\s+install\b([^\n;&|]+)`)

	// AI extension / plugin / MCP installs
	reAGYPlugin    = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)agy(?:\.exe)?\s+plugin\s+install\b([^\n;&|]+)`)
	reClaudePlugin = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)claude(?:\.exe)?\s+plugin\s+install\b([^\n;&|]+)`)
	reCodexMCP     = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)codex(?:\.exe)?\s+mcp\s+add\b([^\n;&|]+)`)
	reClaudeMCP    = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)claude(?:\.exe)?\s+mcp\s+add\b([^\n;&|]+)`)
	reSkillsAdd    = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:npx\s+skills|git\s+skill)\s+add\b([^\n;&|]+)`)
	reArchiveDest  = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:Expand-Archive|\[System\.IO\.Compression\.ZipFile\]::ExtractToDirectory|tar(?:\.exe)?\s+-[a-z]*x[a-z]*f)\b([^\n;&|]+)`)
	reMsiExec      = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)msiexec(?:\.exe)?\s+[^;&|\n]*?/i\s+("[^"]+"|'[^']+'|[^\s;&|]+)([^\n;&|]*)`)
	reSetupExec    = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:Start-Process\s+(?:-FilePath\s+)?)?("[^"\r\n;&|]*(?:setup|installer)[^"\r\n;&|]*\.(?:exe|msi)"|'[^'\r\n;&|]*(?:setup|installer)[^'\r\n;&|]*\.(?:exe|msi)'|[^\s"';&|]*(?:setup|installer)[^\s"';&|]*\.(?:exe|msi))([^\n;&|]*)`)
	reDirectExeDL  = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:Invoke-WebRequest|iwr|curl(?:\.exe)?)\b([^\n;&|]*)`)

	// Uninstalls (mirrors every supported global install manager + AI extensions, anchored to command start)
	reUninstall = regexp.MustCompile(`(?i)(?:^|[;&|\n]\s*)(?:sudo\s+)?(?:(winget|scoop|choco|brew|pipx|cargo)\s+uninstall\b([^\n;&|]+)|(uv\s+tool)\s+uninstall\b([^\n;&|]+)|(npm|pnpm|bun)\s+(?:(-g|--global)\s+)?(?:uninstall|rm|remove)\b([^\n;&|]+)|(agy\s+plugin\s+uninstall|claude\s+plugin\s+uninstall|codex\s+mcp\s+remove|claude\s+mcp\s+remove)\b([^\n;&|]+))`)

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
func ClassifyCommand(rawCmd string) Detection {
	cmd := strings.TrimSpace(rawCmd)
	if cmd == "" {
		return Detection{}
	}
	if reKitAtlasLedger.MatchString(cmd) {
		return Detection{Kind: EventRecorded}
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
