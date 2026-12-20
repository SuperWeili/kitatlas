package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	mdStartMarker   = "<!-- KITATLAS:START -->"
	mdEndMarker     = "<!-- KITATLAS:END -->"
	tomlStartMarker = "# KITATLAS:START"
	tomlEndMarker   = "# KITATLAS:END"
)

// PlugOptions configures safe plugin installation or clean removal.
type PlugOptions struct {
	HomeDir      string
	WorkspaceDir string // Non-empty enables portable project-level install.
	BinaryPath   string // Absolute path for global install, or "kitatlas" for workspace install.
	StoreHome    string // Pinned KITATLAS_HOME for global install; empty for portable workspace install.
	Version      string
	WithMCP      bool
	NoSidecar    bool // When true, skips generating Antigravity native Web UI sidecar.json.
	DryRun       bool
}

// Action records every planned or executed filesystem change for transparent user feedback and --dry-run.
type Action struct {
	Op      string `json:"op"` // "create" | "update" | "delete" | "backup" | "note"
	Path    string `json:"path,omitempty"`
	Summary string `json:"summary"`
}

// Adapter is the 3-method extension interface for multi-harness plugin distribution.
type Adapter interface {
	ID() string
	Plug(opts PlugOptions) ([]Action, error)
	Unplug(opts PlugOptions) ([]Action, error)
}

// All returns every built-in harness adapter.
func All() []Adapter {
	return []Adapter{
		antigravityAdapter{},
		codexAdapter{},
		claudeAdapter{},
		cursorAdapter{},
	}
}

// Resolve maps a CLI target name ("antigravity"|"agy"|"codex"|"claude"|"claude-code"|"cursor"|"all") to adapters.
func Resolve(target string) ([]Adapter, error) {
	switch strings.ToLower(strings.TrimSpace(target)) {
	case "all":
		return All(), nil
	case "antigravity", "agy":
		return []Adapter{antigravityAdapter{}}, nil
	case "codex":
		return []Adapter{codexAdapter{}}, nil
	case "claude", "claude-code":
		return []Adapter{claudeAdapter{}}, nil
	case "cursor":
		return []Adapter{cursorAdapter{}}, nil
	default:
		return nil, fmt.Errorf("unknown harness %q (valid: antigravity, codex, claude, cursor, all)", target)
	}
}

func (o PlugOptions) effectiveBin() string {
	if strings.TrimSpace(o.BinaryPath) != "" {
		return o.BinaryPath
	}
	return "kitatlas"
}

func (o PlugOptions) versionOrDefault() string {
	if strings.TrimSpace(o.Version) != "" {
		return o.Version
	}
	return "0.7.0"
}

// HarnessPlugStatus reports whether a supported AI tool is genuinely installed on this machine
// and whether KitAtlas auto-recording is enabled for it.
type HarnessPlugStatus struct {
	Harness    string `json:"harness"`
	Label      string `json:"label"`
	Detected   bool   `json:"detected"`
	DetectedBy string `json:"detected_by,omitempty"`
	Plugged    bool   `json:"plugged"`
	ConfigAt   string `json:"config_at,omitempty"`
}

// InspectStatus checks global installation and KitAtlas auto-recording status for all 4 supported harnesses.
// Detection requires concrete executable/app-bundle or native client state evidence — bare ~/.codex, ~/.claude,
// or ~/.cursor directories created by cross-agent skill installers (e.g. `npx skills add`) are never misreported.
func InspectStatus(homeDir string) []HarnessPlugStatus {
	if strings.TrimSpace(homeDir) == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return inspectStatusWithEnv(homeDir, runtime.GOOS, isRealHostHome(homeDir), exec.LookPath)
}

func inspectStatusWithEnv(homeDir, goos string, allowHostProbe bool, lookPathFn func(string) (string, error)) []HarnessPlugStatus {
	codexDir := codexRoot(PlugOptions{HomeDir: homeDir})
	type spec struct {
		id     string
		label  string
		detect func() string
		plugAt []string
		cfgDir string
	}
	specs := []spec{
		{
			id:     "antigravity",
			label:  "Antigravity",
			detect: func() string { return detectAntigravityInstall(homeDir, goos, allowHostProbe, lookPathFn) },
			plugAt: []string{filepath.Join(homeDir, ".gemini", "config", "plugins", "kitatlas", "plugin.json")},
			cfgDir: filepath.Join(homeDir, ".gemini", "config", "plugins", "kitatlas"),
		},
		{
			id:     "codex",
			label:  "Codex CLI",
			detect: func() string { return detectCodexInstall(homeDir, codexDir, goos, allowHostProbe, lookPathFn) },
			plugAt: []string{filepath.Join(codexDir, "skills", "kitatlas", "SKILL.md")},
			cfgDir: codexDir,
		},
		{
			id:     "claude",
			label:  "Claude Code",
			detect: func() string { return detectClaudeInstall(homeDir, goos, allowHostProbe, lookPathFn) },
			plugAt: []string{filepath.Join(homeDir, ".claude", "skills", "kitatlas", "SKILL.md")},
			cfgDir: filepath.Join(homeDir, ".claude"),
		},
		{
			id:     "cursor",
			label:  "Cursor",
			detect: func() string { return detectCursorInstall(homeDir, goos, allowHostProbe, lookPathFn) },
			plugAt: []string{filepath.Join(homeDir, ".cursor", "skills", "kitatlas", "SKILL.md")},
			cfgDir: filepath.Join(homeDir, ".cursor"),
		},
	}

	out := make([]HarnessPlugStatus, 0, len(specs))
	for _, sp := range specs {
		detectedBy := sp.detect()
		plugged := false
		for _, p := range sp.plugAt {
			if _, err := os.Stat(p); err == nil {
				plugged = true
				break
			}
		}
		det := detectedBy != "" || plugged
		out = append(out, HarnessPlugStatus{
			Harness:    sp.id,
			Label:      sp.label,
			Detected:   det,
			DetectedBy: detectedBy,
			Plugged:    plugged,
			ConfigAt:   sp.cfgDir,
		})
	}
	return out
}

func isRealHostHome(homeDir string) bool {
	realHome, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(realHome) == "" || strings.TrimSpace(homeDir) == "" {
		return false
	}
	a := filepath.Clean(strings.TrimSpace(homeDir))
	b := filepath.Clean(strings.TrimSpace(realHome))
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func detectAntigravityInstall(homeDir, goos string, allowHostProbe bool, lookPathFn func(string) (string, error)) string {
	if p := firstExistingDir(filepath.Join(homeDir, ".gemini", "antigravity")); p != "" {
		return p
	}
	if p := firstExistingFile(filepath.Join(homeDir, ".gemini", "config", "mcp_config.json")); p != "" {
		return p
	}
	pluginsDir := filepath.Join(homeDir, ".gemini", "config", "plugins")
	if hasNonEmptySubdir(pluginsDir) {
		return pluginsDir
	}
	if goos == "darwin" {
		if p := firstExistingDir(filepath.Join(homeDir, "Applications", "Antigravity.app")); p != "" {
			return p
		}
		if allowHostProbe {
			if p := firstExistingDir("/Applications/Antigravity.app"); p != "" {
				return p
			}
		}
	}
	if allowHostProbe {
		if appData := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); appData != "" {
			if p := firstExistingDir(appData); p != "" {
				return p
			}
		}
		for _, bin := range []string{"agy", "antigravity"} {
			if p := probeHarnessExecutable(bin, homeDir, goos, true, lookPathFn); p != "" {
				return p
			}
		}
	}
	return ""
}

func detectCodexInstall(homeDir, codexDir, goos string, allowHostProbe bool, lookPathFn func(string) (string, error)) string {
	if p := probeHarnessExecutable("codex", homeDir, goos, allowHostProbe, lookPathFn); p != "" {
		return p
	}
	if goos == "darwin" {
		if p := firstExistingDir(filepath.Join(homeDir, "Applications", "Codex.app")); p != "" {
			return p
		}
		if allowHostProbe {
			if p := firstExistingDir("/Applications/Codex.app"); p != "" {
				return p
			}
		}
	}
	if p := firstExistingFile(
		filepath.Join(codexDir, "config.toml"),
		filepath.Join(codexDir, "auth.json"),
		filepath.Join(codexDir, "version.json"),
	); p != "" {
		return p
	}
	if p := firstExistingDir(filepath.Join(codexDir, "sessions")); p != "" {
		return p
	}
	return ""
}

func detectClaudeInstall(homeDir, goos string, allowHostProbe bool, lookPathFn func(string) (string, error)) string {
	if p := probeHarnessExecutable("claude", homeDir, goos, allowHostProbe, lookPathFn); p != "" {
		return p
	}
	claudeDir := filepath.Join(homeDir, ".claude")
	if p := firstExistingFile(
		filepath.Join(claudeDir, "local", "claude"),
		filepath.Join(homeDir, ".claude.json"),
		filepath.Join(claudeDir, "settings.json"),
	); p != "" {
		return p
	}
	if p := firstExistingDir(
		filepath.Join(claudeDir, "projects"),
		filepath.Join(claudeDir, "statsig"),
	); p != "" {
		return p
	}
	return ""
}

func detectCursorInstall(homeDir, goos string, allowHostProbe bool, lookPathFn func(string) (string, error)) string {
	if p := probeHarnessExecutable("cursor", homeDir, goos, allowHostProbe, lookPathFn); p != "" {
		return p
	}
	switch goos {
	case "darwin":
		if p := firstExistingDir(
			filepath.Join(homeDir, "Applications", "Cursor.app"),
			filepath.Join(homeDir, "Library", "Application Support", "Cursor", "User"),
		); p != "" {
			return p
		}
		if allowHostProbe {
			if p := firstExistingDir("/Applications/Cursor.app"); p != "" {
				return p
			}
		}
	case "windows":
		if p := firstExistingFile(filepath.Join(homeDir, "AppData", "Local", "Programs", "cursor", "Cursor.exe")); p != "" {
			return p
		}
		if p := firstExistingDir(filepath.Join(homeDir, "AppData", "Roaming", "Cursor", "User")); p != "" {
			return p
		}
		if allowHostProbe {
			if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
				if p := firstExistingFile(filepath.Join(localApp, "Programs", "cursor", "Cursor.exe")); p != "" {
					return p
				}
			}
			if progFiles := strings.TrimSpace(os.Getenv("ProgramFiles")); progFiles != "" {
				if p := firstExistingFile(filepath.Join(progFiles, "cursor", "Cursor.exe")); p != "" {
					return p
				}
			}
			if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
				if p := firstExistingDir(filepath.Join(appData, "Cursor", "User")); p != "" {
					return p
				}
			}
		}
	default:
		if p := firstExistingDir(filepath.Join(homeDir, ".config", "Cursor", "User")); p != "" {
			return p
		}
		if allowHostProbe {
			if p := firstExistingFile("/opt/cursor/cursor"); p != "" {
				return p
			}
		}
	}
	if p := firstExistingFile(
		filepath.Join(homeDir, ".cursor", "mcp.json"),
		filepath.Join(homeDir, ".cursor", "cli-config.json"),
	); p != "" {
		return p
	}
	return ""
}

func probeHarnessExecutable(binName, homeDir, goos string, allowHostProbe bool, lookPathFn func(string) (string, error)) string {
	if allowHostProbe && lookPathFn != nil {
		if lp, err := lookPathFn(binName); err == nil && strings.TrimSpace(lp) != "" {
			return filepath.Clean(lp)
		}
	}
	if goos == "windows" {
		if p := firstExistingFile(
			filepath.Join(homeDir, ".local", "bin", binName+".exe"),
			filepath.Join(homeDir, "AppData", "Roaming", "npm", binName+".cmd"),
			filepath.Join(homeDir, "AppData", "Roaming", "npm", binName+".exe"),
			filepath.Join(homeDir, "AppData", "Local", "Programs", binName, binName+".exe"),
		); p != "" {
			return p
		}
		if allowHostProbe {
			var hostCands []string
			if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
				hostCands = append(hostCands,
					filepath.Join(appData, "npm", binName+".cmd"),
					filepath.Join(appData, "npm", binName+".exe"),
				)
			}
			if nvmSym := strings.TrimSpace(os.Getenv("NVM_SYMLINK")); nvmSym != "" {
				hostCands = append(hostCands,
					filepath.Join(nvmSym, binName+".cmd"),
					filepath.Join(nvmSym, binName+".exe"),
				)
			}
			if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
				hostCands = append(hostCands, filepath.Join(localApp, "Programs", binName, binName+".exe"))
			}
			if p := firstExistingFile(hostCands...); p != "" {
				return p
			}
		}
		return ""
	}

	// POSIX (macOS / Linux): probe common user toolchain dirs first (covers GUI-launched Antigravity with minimal PATH).
	if p := firstExistingFile(
		filepath.Join(homeDir, ".local", "bin", binName),
		filepath.Join(homeDir, ".npm-global", "bin", binName),
		filepath.Join(homeDir, ".volta", "bin", binName),
	); p != "" {
		return p
	}
	// Check ~/.nvm/versions/node/*/bin/<binName> for macOS/Linux nvm users.
	nvmRoot := filepath.Join(homeDir, ".nvm", "versions", "node")
	if entries, err := os.ReadDir(nvmRoot); err == nil {
		for i := len(entries) - 1; i >= 0; i-- {
			if !entries[i].IsDir() || strings.HasPrefix(entries[i].Name(), ".") {
				continue
			}
			if p := firstExistingFile(filepath.Join(nvmRoot, entries[i].Name(), "bin", binName)); p != "" {
				return p
			}
		}
	}
	if allowHostProbe {
		if p := firstExistingFile(
			filepath.Join("/opt/homebrew/bin", binName),
			filepath.Join("/usr/local/bin", binName),
			filepath.Join("/usr/bin", binName),
		); p != "" {
			return p
		}
	}
	return ""
}

func firstExistingFile(paths ...string) string {
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return filepath.Clean(p)
		}
	}
	return ""
}

func firstExistingDir(paths ...string) string {
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return filepath.Clean(p)
		}
	}
	return ""
}

func hasNonEmptySubdir(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			return true
		}
	}
	return false
}

// InferAntigravityPlugMode inspects an existing Antigravity KitAtlas plugin installation to preserve
// the user's chosen MCP/sidebar mode (--with-mcp vs default --ui-only vs --no-sidecar) across updates.
func InferAntigravityPlugMode(homeDir string) (withMCP, noSidecar bool) {
	if strings.TrimSpace(homeDir) == "" {
		homeDir, _ = os.UserHomeDir()
	}
	plugDir := agyPluginDir(PlugOptions{HomeDir: homeDir})
	if _, err := os.Stat(filepath.Join(plugDir, "plugin.json")); err != nil {
		return false, false
	}
	mcpPath := filepath.Join(plugDir, "mcp_config.json")
	data, err := os.ReadFile(mcpPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, true
		}
		return false, false
	}
	var root struct {
		MCPServers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return false, false
	}
	srv, ok := root.MCPServers["kitatlas"]
	if !ok {
		return false, false
	}
	for _, arg := range srv.Args {
		if strings.TrimSpace(arg) == "--ui-only" {
			return false, false
		}
	}
	return true, false
}

func quoteArg(s string) string {
	if strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}

func formatHookCmd(opts PlugOptions, harness, event string) string {
	parts := []string{quoteArg(opts.effectiveBin()), "hook", harness, event}
	if opts.WorkspaceDir == "" && strings.TrimSpace(opts.StoreHome) != "" {
		parts = append(parts, "--home", quoteArg(opts.StoreHome))
	}
	return strings.Join(parts, " ")
}

func formatMCPArgs(opts PlugOptions) []string {
	return formatMCPArgsWithUIOnly(opts, false)
}

func formatMCPArgsWithUIOnly(opts PlugOptions, uiOnly bool) []string {
	args := []string{"mcp"}
	if uiOnly {
		args = append(args, "--ui-only")
	}
	if opts.WorkspaceDir == "" && strings.TrimSpace(opts.StoreHome) != "" {
		args = append(args, "--home", opts.StoreHome)
	}
	return args
}

func formatSidecarArgs(opts PlugOptions) []string {
	args := []string{"ui", "--sidecar"}
	if opts.WorkspaceDir == "" && strings.TrimSpace(opts.StoreHome) != "" {
		args = append(args, "--home", opts.StoreHome)
	}
	return args
}

func backupOnce(path string, dryRun bool) (*Action, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, nil
	}
	bakPath := path + ".kitatlas.bak"
	if _, err := os.Stat(bakPath); err == nil {
		return nil, nil // Preserve original backup; never overwrite it.
	}
	act := &Action{Op: "backup", Path: bakPath, Summary: "Backup original file before first edit"}
	if dryRun {
		return act, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := atomicWriteFile(bakPath, data); err != nil {
		return nil, err
	}
	return act, nil
}

func writeOwnedFile(path string, data []byte, dryRun bool, summary string) (Action, error) {
	op := "create"
	if _, err := os.Stat(path); err == nil {
		op = "update"
	}
	act := Action{Op: op, Path: path, Summary: summary}
	if dryRun {
		return act, nil
	}
	return act, atomicWriteFile(path, data)
}

func removePathSafe(path string, dryRun bool, summary string) (*Action, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	act := &Action{Op: "delete", Path: path, Summary: summary}
	if dryRun {
		return act, nil
	}
	return act, os.RemoveAll(path)
}

func upsertMarkedBlock(path, startMarker, endMarker, body string, dryRun bool, summary string) ([]Action, error) {
	var actions []Action
	block := startMarker + "\n" + strings.TrimSpace(body) + "\n" + endMarker + "\n"

	existingBytes, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if errors.Is(err, os.ErrNotExist) {
		act, werr := writeOwnedFile(path, []byte(block), dryRun, summary)
		return append(actions, act), werr
	}

	if bak, berr := backupOnce(path, dryRun); berr != nil {
		return nil, berr
	} else if bak != nil {
		actions = append(actions, *bak)
	}

	existing := string(existingBytes)
	var updated string
	sIdx := strings.Index(existing, startMarker)
	eIdx := strings.Index(existing, endMarker)
	if sIdx >= 0 && eIdx > sIdx {
		after := existing[eIdx+len(endMarker):]
		after = strings.TrimPrefix(after, "\r\n")
		after = strings.TrimPrefix(after, "\n")
		updated = existing[:sIdx] + block + after
	} else {
		sep := ""
		if len(existing) > 0 && !strings.HasSuffix(existing, "\n") {
			sep = "\n\n"
		} else if len(existing) > 0 && !strings.HasSuffix(existing, "\n\n") {
			sep = "\n"
		}
		updated = existing + sep + block
	}

	act := Action{Op: "update", Path: path, Summary: summary}
	if !dryRun {
		if err := atomicWriteFile(path, []byte(updated)); err != nil {
			return nil, err
		}
	}
	return append(actions, act), nil
}

func removeMarkedBlock(path, startMarker, endMarker string, dryRun bool, summary string) (*Action, error) {
	existingBytes, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	existing := string(existingBytes)
	sIdx := strings.Index(existing, startMarker)
	eIdx := strings.Index(existing, endMarker)
	if sIdx < 0 || eIdx <= sIdx {
		return nil, nil
	}
	before := strings.TrimRight(existing[:sIdx], " \t\r\n")
	after := strings.TrimLeft(existing[eIdx+len(endMarker):], "\r\n")
	var cleaned string
	if before != "" && after != "" {
		cleaned = before + "\n\n" + after
	} else if before != "" {
		cleaned = before + "\n"
	} else if after != "" {
		cleaned = after
	}

	if strings.TrimSpace(cleaned) == "" {
		return removePathSafe(path, dryRun, summary+" (removed empty file)")
	}
	act := &Action{Op: "update", Path: path, Summary: summary}
	if !dryRun {
		if err := atomicWriteFile(path, []byte(cleaned)); err != nil {
			return nil, err
		}
	}
	return act, nil
}

func upsertMCPServerJSON(path string, opts PlugOptions) ([]Action, error) {
	return upsertMCPServerJSONMode(path, opts, false, "Register optional 2-tool KitAtlas MCP server")
}

func upsertMCPServerJSONMode(path string, opts PlugOptions, uiOnly bool, summary string) ([]Action, error) {
	var actions []Action
	root := make(map[string]any)

	if data, err := os.ReadFile(path); err == nil {
		if bak, berr := backupOnce(path, opts.DryRun); berr != nil {
			return nil, berr
		} else if bak != nil {
			actions = append(actions, *bak)
		}
		if len(strings.TrimSpace(string(data))) > 0 {
			if err := json.Unmarshal(data, &root); err != nil {
				return nil, fmt.Errorf("cannot parse existing JSON %s: %w", path, err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	servers, ok := root["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = make(map[string]any)
	}
	servers["kitatlas"] = map[string]any{
		"command": opts.effectiveBin(),
		"args":    formatMCPArgsWithUIOnly(opts, uiOnly),
	}
	root["mcpServers"] = servers

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	act, err := writeOwnedFile(path, out, opts.DryRun, summary)
	if err != nil {
		return nil, err
	}
	return append(actions, act), nil
}

func removeMCPServerJSON(path string, dryRun bool) (*Action, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	root := make(map[string]any)
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, nil
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok {
		return nil, nil
	}
	if _, exists := servers["kitatlas"]; !exists {
		return nil, nil
	}
	delete(servers, "kitatlas")
	if len(servers) == 0 && len(root) == 1 {
		return removePathSafe(path, dryRun, "Remove KitAtlas MCP config")
	}
	root["mcpServers"] = servers
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	out = append(out, '\n')
	act := &Action{Op: "update", Path: path, Summary: "Remove kitatlas entry from mcpServers"}
	if !dryRun {
		if err := atomicWriteFile(path, out); err != nil {
			return nil, err
		}
	}
	return act, nil
}

func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".kitatlas-plug-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
