package uninstaller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
)

// ActionKind identifies the deterministic, non-shell-injected uninstall operation.
type ActionKind string

const (
	ActionTrashDir    ActionKind = "trash_dir"
	ActionTrashFile   ActionKind = "trash_file"
	ActionRemoveMCP   ActionKind = "remove_mcp"
	ActionPkgManager  ActionKind = "pkg_manager"
	ActionUnsupported ActionKind = "unsupported"
)

// Options controls path resolution and dependency injection for testing.
type Options struct {
	HomeDir   string
	StoreHome string
	TrashFn   func(string) error
	ExecFn    func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Plan describes the exact, transparent action that will happen when the user confirms uninstall.
type Plan struct {
	AssetID       string     `json:"asset_id"`
	AssetName     string     `json:"asset_name"`
	CanUninstall  bool       `json:"can_uninstall"`
	Action        ActionKind `json:"action"`
	Summary       string     `json:"summary"`
	SummaryEN     string     `json:"summary_en"`
	TargetPath    string     `json:"target_path,omitempty"`
	Command       []string   `json:"command,omitempty"`
	Reversible    bool       `json:"reversible"`
	EnvHint       []string   `json:"env_hint,omitempty"`
	BlockReason   string     `json:"block_reason,omitempty"`
	BlockReasonEN string     `json:"block_reason_en,omitempty"`
}

// Result reports the completed uninstall outcome.
type Result struct {
	AssetID    string     `json:"asset_id"`
	AssetName  string     `json:"asset_name"`
	Action     ActionKind `json:"action"`
	TargetPath string     `json:"target_path,omitempty"`
	BackupPath string     `json:"backup_path,omitempty"`
	Message    string     `json:"message"`
	MessageEN  string     `json:"message_en"`
	Output     string     `json:"output,omitempty"`
	EnvHint    []string   `json:"env_hint,omitempty"`
}

var validPkgNameRe = regexp.MustCompile(`^[A-Za-z0-9@._/\-]{1,120}$`)

// BuildPlan computes a safe, deterministic uninstall plan for any KitAtlas asset without requiring manual user input.
func BuildPlan(a model.Asset, opts Options) Plan {
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	base := Plan{
		AssetID:   a.ID,
		AssetName: a.Name,
		Action:    ActionUnsupported,
		EnvHint:   filterNotableEnvKeys(a.EnvKeys),
	}

	switch a.Kind {
	case model.KindSkill:
		return planSkill(a, base, home, opts.StoreHome)
	case model.KindPlugin:
		return planPlugin(a, base, home, opts.StoreHome)
	case model.KindMCP:
		return planMCP(a, base)
	case model.KindRule:
		base.BlockReason = "规则文件通常是你的个人或项目提示词配置，暂不支持直接删除，请打开目录手动调整"
		base.BlockReasonEN = "Rule files hold your custom agent instructions; open the folder to edit them directly."
		return base
	default:
		return planSoftwareOrScript(a, base, home, opts.StoreHome)
	}
}

// Execute runs a verified uninstall plan safely and returns a structured result.
func Execute(ctx context.Context, a model.Asset, opts Options) (Result, error) {
	plan := BuildPlan(a, opts)
	if !plan.CanUninstall {
		reason := plan.BlockReasonEN
		if reason == "" {
			reason = "asset cannot be uninstalled automatically"
		}
		return Result{}, errors.New(reason)
	}

	trashFn := opts.TrashFn
	if trashFn == nil {
		trashFn = MoveToTrash
	}
	execFn := opts.ExecFn
	if execFn == nil {
		execFn = func(c context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(c, name, args...).CombinedOutput()
		}
	}

	res := Result{
		AssetID:    a.ID,
		AssetName:  a.Name,
		Action:     plan.Action,
		TargetPath: plan.TargetPath,
		EnvHint:    plan.EnvHint,
	}

	switch plan.Action {
	case ActionTrashDir, ActionTrashFile:
		if err := trashFn(plan.TargetPath); err != nil {
			return Result{}, err
		}
		res.Message = fmt.Sprintf("已卸载 %s（已移入系统回收站）", a.Name)
		res.MessageEN = fmt.Sprintf("Uninstalled %s (moved to Trash / Recycle Bin)", a.Name)
		return res, nil

	case ActionRemoveMCP:
		bakPath, err := removeMCPServerEntry(plan.TargetPath, a.Name)
		if err != nil {
			return Result{}, err
		}
		res.BackupPath = bakPath
		res.Message = fmt.Sprintf("已从配置中移除 MCP「%s」（已自动备份原配置）", a.Name)
		res.MessageEN = fmt.Sprintf("Removed MCP %q from config (backup saved)", a.Name)
		return res, nil

	case ActionPkgManager:
		if len(plan.Command) == 0 {
			return Result{}, fmt.Errorf("empty package manager command")
		}
		tctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		out, err := execFn(tctx, plan.Command[0], plan.Command[1:]...)
		res.Output = strings.TrimSpace(string(out))
		if err != nil {
			if res.Output != "" {
				return res, fmt.Errorf("%s failed: %s", plan.Command[0], firstLine(res.Output))
			}
			return res, fmt.Errorf("%s failed: %w", plan.Command[0], err)
		}
		res.Message = fmt.Sprintf("已通过 %s 卸载 %s", plan.Command[0], a.Name)
		res.MessageEN = fmt.Sprintf("Uninstalled %s via %s", a.Name, plan.Command[0])
		return res, nil

	default:
		return Result{}, fmt.Errorf("unsupported uninstall action: %s", plan.Action)
	}
}

func planSkill(a model.Asset, p Plan, home, storeHome string) Plan {
	raw := strings.TrimSpace(a.Path)
	if raw == "" {
		p.BlockReason = "未记录技能路径"
		p.BlockReasonEN = "Skill path is missing."
		return p
	}
	clean := filepath.Clean(raw)
	if isBuiltinPath(clean) {
		p.BlockReason = "客户端内置技能，不可卸载"
		p.BlockReasonEN = "Built-in skill cannot be uninstalled."
		return p
	}
	// Skill path is typically .../<skills>/<name>/SKILL.md; target the skill directory itself.
	target := clean
	if fi, err := os.Stat(clean); err == nil && !fi.IsDir() {
		target = filepath.Dir(clean)
	} else if strings.EqualFold(filepath.Base(clean), "SKILL.md") {
		target = filepath.Dir(clean)
	}
	if !isUnderSegment(target, "skills") || isProtectedPath(target, home, storeHome) {
		p.BlockReason = "路径不在受管技能目录下，为安全起见已拦截"
		p.BlockReasonEN = "Path is outside a managed skills directory."
		return p
	}
	if _, err := os.Stat(target); err != nil {
		p.BlockReason = "技能目录已不存在于磁盘"
		p.BlockReasonEN = "Skill folder no longer exists on disk."
		return p
	}
	p.CanUninstall = true
	p.Action = ActionTrashDir
	p.TargetPath = target
	p.Reversible = true
	p.Summary = "将把该技能目录移入系统回收站（可随时在回收站还原）"
	p.SummaryEN = "Moves this skill folder to the OS Trash / Recycle Bin (reversible)."
	return p
}

func planPlugin(a model.Asset, p Plan, home, storeHome string) Plan {
	raw := strings.TrimSpace(a.Path)
	if raw == "" {
		p.BlockReason = "未记录插件路径"
		p.BlockReasonEN = "Plugin path is missing."
		return p
	}
	clean := filepath.Clean(raw)
	if isBuiltinPath(clean) {
		p.BlockReason = "客户端内置插件，不可卸载"
		p.BlockReasonEN = "Built-in plugin cannot be uninstalled."
		return p
	}
	if strings.EqualFold(filepath.Base(clean), "kitatlas") || strings.EqualFold(a.Name, "kitatlas") {
		p.BlockReason = "这是 KitAtlas 自身插件，如需卸载请在终端执行 kitatlas unplug antigravity"
		p.BlockReasonEN = "This is KitAtlas itself. Run `kitatlas unplug antigravity` in your terminal to remove it."
		return p
	}
	if !isUnderSegment(clean, "plugins") || isProtectedPath(clean, home, storeHome) {
		p.BlockReason = "路径不在受管插件目录下，为安全起见已拦截"
		p.BlockReasonEN = "Path is outside a managed plugins directory."
		return p
	}
	if _, err := os.Stat(clean); err != nil {
		p.BlockReason = "插件目录已不存在于磁盘"
		p.BlockReasonEN = "Plugin folder no longer exists on disk."
		return p
	}
	p.CanUninstall = true
	p.Action = ActionTrashDir
	p.TargetPath = clean
	p.Reversible = true
	p.Summary = "将把该插件目录移入系统回收站（可随时在回收站还原）"
	p.SummaryEN = "Moves this plugin folder to the OS Trash / Recycle Bin (reversible)."
	return p
}

func planMCP(a model.Asset, p Plan) Plan {
	cfgPath := filepath.Clean(strings.TrimSpace(a.Path))
	if cfgPath == "" || cfgPath == "." {
		p.BlockReason = "未定位到该 MCP 的配置文件"
		p.BlockReasonEN = "MCP config file path is missing."
		return p
	}
	ext := strings.ToLower(filepath.Ext(cfgPath))
	if ext != ".json" && ext != ".toml" {
		p.BlockReason = "暂仅支持 JSON / TOML 格式的 MCP 配置移除"
		p.BlockReasonEN = "Only JSON and TOML MCP config files are supported."
		return p
	}
	if _, err := os.Stat(cfgPath); err != nil {
		p.BlockReason = "配置文件已不存在"
		p.BlockReasonEN = "Config file no longer exists."
		return p
	}
	p.CanUninstall = true
	p.Action = ActionRemoveMCP
	p.TargetPath = cfgPath
	p.Reversible = true
	p.Summary = fmt.Sprintf("将从配置文件中移除「%s」并自动生成 .kitatlas.bak 备份", a.Name)
	p.SummaryEN = fmt.Sprintf("Removes %q from the config file (automatic .kitatlas.bak backup).", a.Name)
	return p
}

func planSoftwareOrScript(a model.Asset, p Plan, home, storeHome string) Plan {
	// 1. Check explicit package manager method OR auto-detected Scoop/Homebrew paths.
	if cmd, methodLabel := resolvePkgManagerUninstall(a); len(cmd) > 0 {
		p.CanUninstall = true
		p.Action = ActionPkgManager
		p.Command = cmd
		p.TargetPath = a.Path
		p.Reversible = false
		p.Summary = fmt.Sprintf("将调用 %s 卸载 %s", methodLabel, a.Name)
		p.SummaryEN = fmt.Sprintf("Runs %s to uninstall %s.", methodLabel, a.Name)
		return p
	}

	raw := strings.TrimSpace(a.Path)
	lower := strings.ToLower(raw)
	if raw == "" || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		p.BlockReason = "远程服务或无本地路径，无法从本地磁盘卸载"
		p.BlockReasonEN = "Remote endpoint has no local installation to uninstall."
		return p
	}

	// Auto-probed system PATH runtimes (e.g. Node under NVM, Git for Windows) shouldn't be blindly folder-trashed.
	if a.Source == "auto" && a.Scope == "system" {
		p.BlockReason = "系统环境或独立安装程序，建议通过包管理器或系统「已安装的应用」卸载"
		p.BlockReasonEN = "System runtime or standalone installer; uninstall via its package manager or OS Installed Apps."
		return p
	}

	clean := filepath.Clean(raw)
	fi, err := os.Stat(clean)
	if err != nil {
		p.BlockReason = "本地路径已不存在于磁盘"
		p.BlockReasonEN = "Path no longer exists on disk."
		return p
	}

	// Smart portable root detection: e.g. D:\Tools\gh\bin\gh.exe -> D:\Tools\gh, D:\PhoneBox\app\PhoneBoxAgent.exe -> D:\PhoneBox.
	target := clean
	isDir := fi.IsDir()
	if !isDir && a.Kind != model.KindScript {
		parent := filepath.Dir(clean)
		parentBase := strings.ToLower(filepath.Base(parent))
		if parentBase == "bin" || parentBase == "app" {
			grand := filepath.Dir(parent)
			if !isProtectedPath(grand, home, storeHome) && !isSharedToolBinRoot(grand) {
				if gfi, gerr := os.Stat(grand); gerr == nil && gfi.IsDir() {
					target = grand
					isDir = true
				}
			}
		}
	}

	if isProtectedPath(target, home, storeHome) || isSharedToolBinRoot(target) {
		p.BlockReason = "系统受保护或共享工具目录，为防误删已拦截"
		p.BlockReasonEN = "Protected system or shared toolchain directory cannot be deleted."
		return p
	}

	p.CanUninstall = true
	p.TargetPath = target
	p.Reversible = true
	if isDir {
		p.Action = ActionTrashDir
		p.Summary = "将把该软件目录移入系统回收站（可随时在回收站还原）"
		p.SummaryEN = "Moves this folder to the OS Trash / Recycle Bin (reversible)."
	} else {
		p.Action = ActionTrashFile
		p.Summary = "将把该文件移入系统回收站（可随时在回收站还原）"
		p.SummaryEN = "Moves this file to the OS Trash / Recycle Bin (reversible)."
	}
	return p
}

func resolvePkgManagerUninstall(a model.Asset) ([]string, string) {
	method := strings.ToLower(strings.TrimSpace(a.InstallMethod))

	// Auto-detect Scoop or Homebrew paths even when install_method wasn't manually recorded.
	if method == "" {
		sl := filepath.ToSlash(strings.ToLower(a.Path))
		if idx := strings.Index(sl, "/scoop/apps/"); idx >= 0 {
			rest := sl[idx+len("/scoop/apps/"):]
			if pkg := strings.Split(rest, "/")[0]; validPkgNameRe.MatchString(pkg) && pkg != "scoop" {
				return []string{"scoop", "uninstall", pkg}, "scoop"
			}
		}
		if idx := strings.Index(sl, "/cellar/"); idx >= 0 {
			rest := sl[idx+len("/cellar/"):]
			if pkg := strings.Split(rest, "/")[0]; validPkgNameRe.MatchString(pkg) {
				return []string{"brew", "uninstall", pkg}, "brew"
			}
		}
		return nil, ""
	}

	pkg := extractPackageTarget(a)
	if !validPkgNameRe.MatchString(pkg) {
		return nil, ""
	}
	switch method {
	case "winget":
		return []string{"winget", "uninstall", "--id", pkg, "--silent", "--accept-source-agreements"}, "winget"
	case "scoop":
		return []string{"scoop", "uninstall", pkg}, "scoop"
	case "brew":
		return []string{"brew", "uninstall", pkg}, "brew"
	case "npm-global":
		return []string{"npm", "uninstall", "-g", pkg}, "npm"
	case "uv-tool":
		return []string{"uv", "tool", "uninstall", pkg}, "uv"
	case "pipx":
		return []string{"pipx", "uninstall", pkg}, "pipx"
	default:
		return nil, ""
	}
}

func extractPackageTarget(a model.Asset) string {
	// 1. Check structured uninstall hint recorded by Hook or AI (e.g. "winget uninstall Gyan.FFmpeg").
	if u := strings.TrimSpace(a.Uninstall); u != "" {
		fields := strings.Fields(u)
		for i := 0; i < len(fields); i++ {
			f := strings.ToLower(fields[i])
			if f == "uninstall" || f == "remove" {
				for j := i + 1; j < len(fields); j++ {
					cand := strings.Trim(fields[j], `"'`)
					if strings.HasPrefix(cand, "-") {
						continue
					}
					if validPkgNameRe.MatchString(cand) {
						return cand
					}
					break
				}
			}
		}
	}
	// 2. Fallback to asset name if it is already a clean single package token.
	name := strings.TrimSpace(a.Name)
	if validPkgNameRe.MatchString(name) {
		return name
	}
	return ""
}

func removeMCPServerEntry(cfgPath, serverName string) (string, error) {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return "", err
	}
	bakPath, err := ensureBackup(cfgPath, data)
	if err != nil {
		return "", err
	}

	ext := strings.ToLower(filepath.Ext(cfgPath))
	var updated []byte
	switch ext {
	case ".json":
		updated, err = removeMCPFromJSON(data, serverName)
	case ".toml":
		updated, err = removeMCPFromTOML(data, serverName)
	default:
		return "", fmt.Errorf("unsupported config format: %s", ext)
	}
	if err != nil {
		return "", err
	}
	if err := atomicWrite(cfgPath, updated); err != nil {
		return "", err
	}
	return bakPath, nil
}

func removeMCPFromJSON(data []byte, serverName string) ([]byte, error) {
	root := make(map[string]any)
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse MCP JSON: %w", err)
	}
	servers, ok := root["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		return nil, fmt.Errorf("no mcpServers section in JSON")
	}
	foundKey := ""
	for k := range servers {
		if k == serverName || strings.EqualFold(k, serverName) {
			foundKey = k
			break
		}
	}
	if foundKey == "" {
		return nil, fmt.Errorf("MCP server %q not found in JSON", serverName)
	}
	delete(servers, foundKey)
	root["mcpServers"] = servers

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// removeMCPFromTOML removes [mcp_servers.<name>] and its nested sub-tables while preserving comments and sibling MCPs.
func removeMCPFromTOML(data []byte, serverName string) ([]byte, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	skipping := false
	removed := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "[[") {
			if end := strings.IndexByte(trimmed, ']'); end > 1 {
				header := strings.TrimSpace(trimmed[1:end])
				if matchesTOMLMCPHeader(header, serverName) {
					skipping = true
					removed = true
					continue
				}
				skipping = false
			}
		}
		if skipping {
			continue
		}
		out = append(out, line)
	}
	if !removed {
		return nil, fmt.Errorf("MCP server %q not found in TOML", serverName)
	}

	// Trim excess consecutive blank lines left by removed section.
	cleaned := make([]string, 0, len(out))
	prevBlank := false
	for _, l := range out {
		blank := strings.TrimSpace(l) == ""
		if blank && prevBlank {
			continue
		}
		cleaned = append(cleaned, l)
		prevBlank = blank
	}
	res := strings.TrimRight(strings.Join(cleaned, "\n"), "\n") + "\n"
	return []byte(res), nil
}

func matchesTOMLMCPHeader(header, target string) bool {
	parts := splitTOMLKeyPath(header)
	if len(parts) < 2 {
		return false
	}
	return parts[0] == "mcp_servers" && (parts[1] == target || strings.EqualFold(parts[1], target))
}

func splitTOMLKeyPath(header string) []string {
	var parts []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(header); i++ {
		ch := header[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == '.' {
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		parts = append(parts, strings.TrimSpace(cur.String()))
	}
	return parts
}

func ensureBackup(path string, data []byte) (string, error) {
	bak := path + ".kitatlas.bak"
	if _, err := os.Stat(bak); err == nil {
		return bak, nil
	}
	if err := atomicWrite(bak, data); err != nil {
		return "", err
	}
	return bak, nil
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".kitatlas-un-*.tmp")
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

func isBuiltinPath(p string) bool {
	sl := filepath.ToSlash(strings.ToLower(p))
	return strings.Contains(sl, "/antigravity/builtin/") || strings.Contains(sl, "/builtin/skills/") || strings.Contains(sl, "/builtin/plugins/")
}

func isUnderSegment(target, seg string) bool {
	parts := strings.Split(filepath.ToSlash(strings.ToLower(filepath.Clean(target))), "/")
	for i := 0; i < len(parts)-1; i++ {
		if parts[i] == seg {
			return true
		}
	}
	return false
}

func isSharedToolBinRoot(p string) bool {
	sl := strings.TrimRight(filepath.ToSlash(strings.ToLower(filepath.Clean(p))), "/")
	for _, suffix := range []string{
		"/nvm", "/nvm/nodejs", "/gopath", "/gopath/bin", "/.cargo", "/.cargo/bin",
		"/appdata/roaming/npm", "/.local/bin", "/usr/local", "/usr/local/bin", "/opt/homebrew", "/opt/homebrew/bin",
	} {
		if sl == suffix || strings.HasSuffix(sl, suffix) {
			return true
		}
	}
	return false
}

func isProtectedPath(target, homeDir, storeHome string) bool {
	clean := filepath.Clean(strings.TrimSpace(target))
	if clean == "" || clean == "." {
		return true
	}
	if strings.HasPrefix(clean, `\\`) || strings.HasPrefix(clean, "//") {
		return true
	}
	// Drive root or filesystem root (e.g. C:\, D:\, /).
	if filepath.Dir(clean) == clean {
		return true
	}

	norm := func(s string) string {
		if s == "" {
			return ""
		}
		c := filepath.ToSlash(filepath.Clean(s))
		if runtime.GOOS == "windows" {
			c = strings.ToLower(c)
		}
		return strings.TrimRight(c, "/")
	}
	nt := norm(clean)
	slLower := strings.ToLower(filepath.ToSlash(clean))

	// Block OS protected trees.
	for _, prefix := range []string{
		"c:/windows", "c:/program files", "c:/program files (x86)", "c:/programdata",
		"/system", "/library", "/bin", "/sbin", "/usr", "/etc", "/var",
	} {
		if slLower == prefix || strings.HasPrefix(slLower, prefix+"/") {
			return true
		}
	}
	if slLower == "c:/users" || slLower == "/users" || slLower == "/home" {
		return true
	}

	// Block home directory itself and top-level user/harness roots.
	if nh := norm(homeDir); nh != "" {
		if nt == nh {
			return true
		}
		for _, rel := range []string{
			"desktop", "documents", "downloads", "appdata", "appdata/roaming", "appdata/local",
			".gemini", ".gemini/config", ".gemini/config/skills", ".gemini/config/plugins", ".gemini/antigravity",
			".agents", ".agents/skills", ".agents/plugins",
			".codex", ".codex/skills", ".codex/plugins",
			".claude", ".claude/skills", ".claude/plugins",
			".cursor", ".cursor/skills",
			"scoop", "scoop/apps",
		} {
			if nt == nh+"/"+rel {
				return true
			}
		}
	}

	if ns := norm(storeHome); ns != "" && nt == ns {
		return true
	}
	return false
}

func filterNotableEnvKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if t := strings.TrimSpace(k); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func firstLine(s string) string {
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return s
}
