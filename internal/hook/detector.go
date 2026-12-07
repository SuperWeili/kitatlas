package hook

import (
	"regexp"
	"strings"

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
	SuggestedUninstall string    `json:"suggested_uninstall,omitempty"`
	Command            string    `json:"command,omitempty"`
}

var (
	reKitAtlasLedger = regexp.MustCompile(`(?i)\bkitatlas(?:\.exe)?\s+(?:add|register|rm|remove|del|uninstall\b[^\n]*--clean-record)\b`)

	// Global package manager installs (strictly excludes local project dependency installs).
	reWingetInstall = regexp.MustCompile(`(?i)\bwinget\s+install\b([^\n;&|]+)`)
	reScoopInstall  = regexp.MustCompile(`(?i)\bscoop\s+install\b([^\n;&|]+)`)
	reChocoInstall  = regexp.MustCompile(`(?i)\bchoco\s+install\b([^\n;&|]+)`)
	reBrewInstall   = regexp.MustCompile(`(?i)\bbrew\s+install\b([^\n;&|]+)`)
	reNPMGlobal     = regexp.MustCompile(`(?i)\bnpm\s+(?:i|install|add)\b([^\n;&|]+)`)
	rePNPMGlobal    = regexp.MustCompile(`(?i)\bpnpm\s+(?:i|install|add)\b([^\n;&|]+)`)
	reBunGlobal     = regexp.MustCompile(`(?i)\bbun\s+(?:i|install|add)\b([^\n;&|]+)`)
	rePipxInstall   = regexp.MustCompile(`(?i)\bpipx\s+install\b([^\n;&|]+)`)
	reUVToolInstall = regexp.MustCompile(`(?i)\buv\s+tool\s+install\b([^\n;&|]+)`)
	reGoInstall     = regexp.MustCompile(`(?i)\bgo\s+install\b([^\n;&|]+)`)
	reCargoInstall  = regexp.MustCompile(`(?i)\bcargo\s+install\b([^\n;&|]+)`)

	// AI extension / plugin / MCP installs
	reAGYPlugin   = regexp.MustCompile(`(?i)\bagy\s+plugin\s+install\b([^\n;&|]+)`)
	reCodexMCP    = regexp.MustCompile(`(?i)\bcodex\s+mcp\s+add\b([^\n;&|]+)`)
	reClaudeMCP   = regexp.MustCompile(`(?i)\bclaude\s+mcp\s+add\b([^\n;&|]+)`)
	reSkillsAdd   = regexp.MustCompile(`(?i)\b(?:npx\s+skills|git\s+skill)\s+add\b([^\n;&|]+)`)
	reArchiveDest = regexp.MustCompile(`(?i)(?:Expand-Archive|ExtractToDirectory|tar(?:\.exe)?\s+-[a-z]*x[a-z]*f)\b([^\n;&|]+)`)

	// Uninstalls (so KitAtlas can remind the AI to clean stale registry entries)
	reUninstall = regexp.MustCompile(`(?i)\b(winget|scoop|choco|brew|pipx|cargo)\s+uninstall\b([^\n;&|]+)|\b(uv\s+tool)\s+uninstall\b([^\n;&|]+)|\bnpm\s+(?:uninstall|rm|remove)\b([^\n;&|]+)|\b(agy\s+plugin\s+uninstall|codex\s+mcp\s+remove|claude\s+mcp\s+remove)\b([^\n;&|]+)`)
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

	safeCmd := redact.ScrubText(cmd, nil)
	if len(safeCmd) > 200 {
		safeCmd = safeCmd[:197] + "..."
	}

	// 1. Uninstall commands
	if m := reUninstall.FindStringSubmatch(cmd); len(m) > 0 {
		// For npm uninstall, only trigger if -g/--global is present.
		if m[5] != "" && !hasGlobalFlag(m[5]) {
			return Detection{}
		}
		target := firstNonEmptyArg(m[2], m[4], m[5], m[7])
		if target == "" {
			target = "package"
		}
		return Detection{
			Kind:    EventUninstall,
			Method:  "uninstall",
			Target:  target,
			Command: safeCmd,
		}
	}

	// 2. Global package manager installs
	if m := reWingetInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("winget", pkg, "winget uninstall "+pkg, safeCmd)
	}
	if m := reScoopInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("scoop", pkg, "scoop uninstall "+pkg, safeCmd)
	}
	if m := reChocoInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("choco", pkg, "choco uninstall "+pkg, safeCmd)
	}
	if m := reBrewInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("brew", pkg, "brew uninstall "+pkg, safeCmd)
	}
	if m := reNPMGlobal.FindStringSubmatch(cmd); len(m) > 1 && hasGlobalFlag(m[1]) {
		pkg := extractPkgName(m[1])
		return installDet("npm-global", pkg, "npm uninstall -g "+pkg, safeCmd)
	}
	if m := rePNPMGlobal.FindStringSubmatch(cmd); len(m) > 1 && hasGlobalFlag(m[1]) {
		pkg := extractPkgName(m[1])
		return installDet("pnpm-global", pkg, "pnpm remove -g "+pkg, safeCmd)
	}
	if m := reBunGlobal.FindStringSubmatch(cmd); len(m) > 1 && hasGlobalFlag(m[1]) {
		pkg := extractPkgName(m[1])
		return installDet("bun-global", pkg, "bun remove -g "+pkg, safeCmd)
	}
	if m := rePipxInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("pipx", pkg, "pipx uninstall "+pkg, safeCmd)
	}
	if m := reUVToolInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("uv-tool", pkg, "uv tool uninstall "+pkg, safeCmd)
	}
	if m := reGoInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("go-install", pkg, "Remove binary installed by `go install` from GOPATH/bin", safeCmd)
	}
	if m := reCargoInstall.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("cargo-install", pkg, "cargo uninstall "+pkg, safeCmd)
	}

	// 3. AI extensions / MCP / Skills
	if m := reAGYPlugin.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("agy-plugin", pkg, "agy plugin uninstall "+pkg, safeCmd)
	}
	if m := reCodexMCP.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("codex-mcp", pkg, "codex mcp remove "+pkg, safeCmd)
	}
	if m := reClaudeMCP.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("claude-mcp", pkg, "claude mcp remove "+pkg, safeCmd)
	}
	if m := reSkillsAdd.FindStringSubmatch(cmd); len(m) > 1 {
		pkg := extractPkgName(m[1])
		return installDet("skill-install", pkg, "Remove installed skill folder from ~/.agents/skills or workspace .agents/skills", safeCmd)
	}

	// 4. Archive extraction to a durable (non-temp) destination path
	if m := reArchiveDest.FindStringSubmatch(cmd); len(m) > 1 {
		dest := extractArchiveDestination(cmd)
		lowerDest := strings.ToLower(dest)
		if dest != "" &&
			!strings.Contains(lowerDest, `\tmp`) && !strings.Contains(lowerDest, `/tmp`) &&
			!strings.Contains(lowerDest, `\temp`) && !strings.Contains(lowerDest, `/temp`) &&
			!strings.Contains(lowerDest, `node_modules`) {
			return installDet("zip-extract", dest, "Delete "+dest+" and revert any PATH/env changes", safeCmd)
		}
	}

	return Detection{}
}

var (
	reDestFlag    = regexp.MustCompile(`(?i)(?:-DestinationPath|-C)\s+("[^"]+"|'[^']+'|[^\s;&|]+)`)
	reExtractPair = regexp.MustCompile(`(?i)ExtractToDirectory\s*\([^,]+,\s*("[^"]+"|'[^']+'|[^)\s]+)`)
)

func extractArchiveDestination(cmd string) string {
	if m := reDestFlag.FindStringSubmatch(cmd); len(m) > 1 {
		return strings.Trim(m[1], `"'`)
	}
	if m := reExtractPair.FindStringSubmatch(cmd); len(m) > 1 {
		return strings.Trim(m[1], `"'`)
	}
	return ""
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
