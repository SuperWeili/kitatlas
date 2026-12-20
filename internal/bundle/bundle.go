package bundle

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	kitsync "github.com/SuperWeili/kitatlas/internal/sync"
	"github.com/SuperWeili/kitatlas/internal/usage"
	"gopkg.in/yaml.v3"
)

const (
	CurrentSchemaVersion = 1
	defaultItemTimeout   = 120 * time.Second
)

var (
	reSafePkg     = regexp.MustCompile(`^[A-Za-z0-9@][A-Za-z0-9@._/+-]{0,159}$`)
	reSafeRepo    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	reSafeSkill   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
	reGitHubURL   = regexp.MustCompile(`(?m)github\.com[:/]([A-Za-z0-9][A-Za-z0-9_.-]*/[A-Za-z0-9][A-Za-z0-9_.-]*?)(?:\.git)?(?:[/#?].*)?$`)
	allowedCmdBin = map[string]bool{
		"npx":    true,
		"brew":   true,
		"winget": true,
		"scoop":  true,
		"choco":  true,
		"npm":    true,
		"pnpm":   true,
		"bun":    true,
		"uv":     true,
		"pipx":   true,
		"cargo":  true,
		"go":     true,
	}
)

func isSafePackageArg(pkg string) bool {
	s := strings.TrimSpace(pkg)
	if s == "" || strings.HasPrefix(s, "-") || strings.Contains(s, "..") {
		return false
	}
	low := strings.ToLower(s)
	if strings.Contains(low, "://") || strings.HasPrefix(low, "file:") || strings.HasPrefix(low, "git+") || strings.HasPrefix(low, "http:") || strings.HasPrefix(low, "https:") || strings.HasPrefix(low, "ssh:") {
		return false
	}
	return reSafePkg.MatchString(s)
}

// Bundle is the portable, 100% zero-secret environment manifest (kitatlas.bundle.yaml).
type Bundle struct {
	SchemaVersion int              `yaml:"schema_version" json:"schema_version"`
	ExportedAt    string           `yaml:"exported_at" json:"exported_at"`
	SourceOS      string           `yaml:"source_os" json:"source_os"`
	KitAtlasVer   string           `yaml:"kitatlas_version" json:"kitatlas_version"`
	Software      []SoftwareItem   `yaml:"software,omitempty" json:"software,omitempty"`
	Skills        []SkillItem      `yaml:"skills,omitempty" json:"skills,omitempty"`
	MCPs          []MCPItem        `yaml:"mcps,omitempty" json:"mcps,omitempty"`
	WatchDirs     []model.WatchDir `yaml:"watch_dirs,omitempty" json:"watch_dirs,omitempty"`
}

// SoftwareItem describes a portable software/runtime/CLI tool entry without host-specific secrets.
type SoftwareItem struct {
	Name          string   `yaml:"name" json:"name"`
	Kind          string   `yaml:"kind" json:"kind"`
	InstallMethod string   `yaml:"install_method,omitempty" json:"install_method,omitempty"`
	CanonicalPkg  string   `yaml:"canonical_pkg,omitempty" json:"canonical_pkg,omitempty"`
	PackageID     string   `yaml:"package_id,omitempty" json:"package_id,omitempty"`
	InstallCmd    string   `yaml:"install_cmd,omitempty" json:"install_cmd,omitempty"`
	Summary       string   `yaml:"summary,omitempty" json:"summary,omitempty"`
	Tags          []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// SkillItem describes a portable AI Skill entry with upstream installation metadata.
type SkillItem struct {
	Name       string `yaml:"name" json:"name"`
	Harness    string `yaml:"harness,omitempty" json:"harness,omitempty"`
	SourceRepo string `yaml:"source_repo,omitempty" json:"source_repo,omitempty"`
	SkillPath  string `yaml:"skill_path,omitempty" json:"skill_path,omitempty"`
	Summary    string `yaml:"summary,omitempty" json:"summary,omitempty"`
}

// MCPItem describes a 100% zero-secret MCP server entry (EnvKeys contain key names ONLY).
type MCPItem struct {
	Name      string   `yaml:"name" json:"name"`
	Harness   string   `yaml:"harness,omitempty" json:"harness,omitempty"`
	Transport string   `yaml:"transport" json:"transport"` // "stdio" | "http"
	Command   string   `yaml:"command,omitempty" json:"command,omitempty"`
	Args      []string `yaml:"args,omitempty" json:"args,omitempty"`
	URL       string   `yaml:"url,omitempty" json:"url,omitempty"`
	EnvKeys   []string `yaml:"env_keys,omitempty" json:"env_keys,omitempty"`
	Summary   string   `yaml:"summary,omitempty" json:"summary,omitempty"`
}

// ExportOptions controls what goes into a zero-secret bundle export.
type ExportOptions struct {
	HomeDir            string `json:"-"`
	Version            string `json:"-"`
	SourceOS           string `json:"-"`
	OnlyEnabled        bool   `json:"only_enabled"`
	ExcludeIdle        bool   `json:"exclude_idle"`
	IncludeSoftware    bool   `json:"include_software"`
	IncludeSkills      bool   `json:"include_skills"`
	IncludeMCPs        bool   `json:"include_mcps"`
	IncludeWatchDirs   bool   `json:"include_watch_dirs"`
	ExplicitCategories bool   `json:"explicit_categories,omitempty"`
}

// ExportResult bundles the structured manifest alongside its verified zero-secret YAML serialization.
type ExportResult struct {
	Bundle Bundle `json:"bundle"`
	YAML   string `json:"yaml"`
	Counts struct {
		Software  int `json:"software"`
		Skills    int `json:"skills"`
		MCPs      int `json:"mcps"`
		WatchDirs int `json:"watch_dirs"`
	} `json:"counts"`
}

// DiffOptions configures cross-device comparison on a target machine.
type DiffOptions struct {
	TargetOS      string
	TargetHarness string
	LookPathFn    func(string) (string, error)
}

// DiffItem represents one asset from the bundle compared against the current machine.
type DiffItem struct {
	ID             string   `json:"id"`
	Category       string   `json:"category"` // "software" | "skill" | "mcp"
	Name           string   `json:"name"`
	Status         string   `json:"status"`      // "installed" | "installable" | "manual_only"
	ActionType     string   `json:"action_type"` // "none" | "command" | "mcp_config" | "manual"
	Command        []string `json:"command,omitempty"`
	CommandDisplay string   `json:"command_display,omitempty"`
	TargetHarness  string   `json:"target_harness,omitempty"`
	MissingEnvKeys []string `json:"missing_env_keys,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	MCP            *MCPItem `json:"mcp,omitempty"`
}

// DiffReport summarizes what is present, automatically installable, or manual-only on the target machine.
type DiffReport struct {
	SourceOS       string     `json:"source_os"`
	TargetOS       string     `json:"target_os"`
	TargetHarness  string     `json:"target_harness"`
	Installed      int        `json:"installed"`
	Installable    int        `json:"installable"`
	ManualOnly     int        `json:"manual_only"`
	Items          []DiffItem `json:"items"`
	AvailableTools []string   `json:"available_tools"`
	AgentPrompt    string     `json:"agent_prompt"`
}

// ApplyRequest specifies which installable items from a DiffReport to execute deterministically.
type ApplyRequest struct {
	SelectedIDs   []string
	TargetHarness string
	HomeDir       string
	StoreHome     string
	OverwriteMCP  bool
	ExecFn        func(ctx context.Context, name string, args ...string) (string, error)
}

// ApplyOutcome reports the result of applying one bundle item.
type ApplyOutcome struct {
	ID             string   `json:"id"`
	Category       string   `json:"category"`
	Name           string   `json:"name"`
	Status         string   `json:"status"` // "applied" | "skipped" | "failed"
	Detail         string   `json:"detail,omitempty"`
	ConfigPath     string   `json:"config_path,omitempty"`
	PendingEnvKeys []string `json:"pending_env_keys,omitempty"`
}

// ApplyResult aggregates all apply outcomes.
type ApplyResult struct {
	Applied int            `json:"applied"`
	Skipped int            `json:"skipped"`
	Failed  int            `json:"failed"`
	Items   []ApplyOutcome `json:"items"`
}

type pkgMapping struct {
	Canonical string
	Bin       string
	Winget    string
	Scoop     string
	Brew      string
	BrewCask  bool
	Aliases   []string
}

var crossPlatformPackages = []pkgMapping{
	{Canonical: "gh", Bin: "gh", Winget: "GitHub.cli", Scoop: "gh", Brew: "gh", Aliases: []string{"github cli", "github-cli", "github.cli"}},
	{Canonical: "ffmpeg", Bin: "ffmpeg", Winget: "Gyan.FFmpeg", Scoop: "ffmpeg", Brew: "ffmpeg", Aliases: []string{"gyan.ffmpeg"}},
	{Canonical: "jq", Bin: "jq", Winget: "jqlang.jq", Scoop: "jq", Brew: "jq", Aliases: []string{"jqlang.jq", "stedolan.jq"}},
	{Canonical: "ripgrep", Bin: "rg", Winget: "BurntSushi.ripgrep.MSVC", Scoop: "ripgrep", Brew: "ripgrep", Aliases: []string{"rg", "burntsushi.ripgrep.msvc", "burntsushi.ripgrep.gnu"}},
	{Canonical: "fd", Bin: "fd", Winget: "sharkdp.fd", Scoop: "fd", Brew: "fd", Aliases: []string{"sharkdp.fd", "fd-find"}},
	{Canonical: "git", Bin: "git", Winget: "Git.Git", Scoop: "git", Brew: "git", Aliases: []string{"git.git"}},
	{Canonical: "go", Bin: "go", Winget: "GoLang.Go", Scoop: "go", Brew: "go", Aliases: []string{"golang", "golang.go"}},
	{Canonical: "node", Bin: "node", Winget: "OpenJS.NodeJS.LTS", Scoop: "nodejs-lts", Brew: "node", Aliases: []string{"nodejs", "node.js", "openjs.nodejs", "openjs.nodejs.lts"}},
	{Canonical: "python", Bin: "python3", Winget: "Python.Python.3.12", Scoop: "python", Brew: "python", Aliases: []string{"python3", "python.python"}},
	{Canonical: "uv", Bin: "uv", Winget: "astral-sh.uv", Scoop: "uv", Brew: "uv", Aliases: []string{"astral-sh.uv"}},
	{Canonical: "pnpm", Bin: "pnpm", Winget: "pnpm.pnpm", Scoop: "pnpm", Brew: "pnpm", Aliases: []string{"pnpm.pnpm"}},
	{Canonical: "bun", Bin: "bun", Winget: "Oven-sh.Bun", Scoop: "bun", Brew: "oven-sh/tap/bun", Aliases: []string{"oven-sh.bun"}},
	{Canonical: "docker", Bin: "docker", Winget: "Docker.DockerDesktop", Brew: "docker", BrewCask: true, Aliases: []string{"docker desktop", "docker.dockerdesktop"}},
	{Canonical: "kubectl", Bin: "kubectl", Winget: "Kubernetes.kubectl", Scoop: "kubectl", Brew: "kubectl", Aliases: []string{"kubernetes.kubectl"}},
	{Canonical: "sqlite", Bin: "sqlite3", Winget: "SQLite.SQLite", Scoop: "sqlite", Brew: "sqlite", Aliases: []string{"sqlite3", "sqlite.sqlite"}},
	{Canonical: "ollama", Bin: "ollama", Winget: "Ollama.Ollama", Brew: "ollama", Aliases: []string{"ollama.ollama"}},
	{Canonical: "fzf", Bin: "fzf", Winget: "junegunn.fzf", Scoop: "fzf", Brew: "fzf", Aliases: []string{"junegunn.fzf"}},
	{Canonical: "bat", Bin: "bat", Winget: "sharkdp.bat", Scoop: "bat", Brew: "bat", Aliases: []string{"sharkdp.bat"}},
	{Canonical: "yq", Bin: "yq", Winget: "MikeFarah.yq", Scoop: "yq", Brew: "yq", Aliases: []string{"mikefarah.yq"}},
	{Canonical: "adb", Bin: "adb", Winget: "Google.PlatformTools", Scoop: "adb", Brew: "android-platform-tools", BrewCask: true, Aliases: []string{"android platform-tools", "platform-tools", "google.platformtools"}},
	{Canonical: "scrcpy", Bin: "scrcpy", Winget: "Genymobile.scrcpy", Scoop: "scrcpy", Brew: "scrcpy", Aliases: []string{"genymobile.scrcpy"}},
	{Canonical: "aria2", Bin: "aria2c", Winget: "aria2.aria2", Scoop: "aria2", Brew: "aria2", Aliases: []string{"aria2c", "aria2.aria2"}},
	{Canonical: "cmake", Bin: "cmake", Winget: "Kitware.CMake", Scoop: "cmake", Brew: "cmake", Aliases: []string{"kitware.cmake"}},
}

// Export builds a 100% zero-secret portable YAML manifest from the current asset catalog.
func Export(opts ExportOptions, assets []model.Asset, usageCache *usage.UsageCache, cfg model.Config) (ExportResult, error) {
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	sourceOS := strings.TrimSpace(opts.SourceOS)
	if sourceOS == "" {
		sourceOS = runtime.GOOS
	}
	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = "0.7.0"
	}

	// If caller left all include flags false without ExplicitCategories, enable all categories by default.
	if !opts.ExplicitCategories && !opts.IncludeSoftware && !opts.IncludeSkills && !opts.IncludeMCPs && !opts.IncludeWatchDirs {
		opts.IncludeSoftware = true
		opts.IncludeSkills = true
		opts.IncludeMCPs = true
		opts.IncludeWatchDirs = true
	}

	b := Bundle{
		SchemaVersion: CurrentSchemaVersion,
		ExportedAt:    model.NowRFC3339(),
		SourceOS:      sourceOS,
		KitAtlasVer:   ver,
	}

	extra, _ := redact.CompileExtra(cfg.ExtraRedactPatterns)
	idleDays := cfg.EffectiveIdleThresholdDays()
	now := time.Now().UTC()

	skillLock := loadSkillLockMap(homeDir)
	seenSoft := make(map[string]bool)
	seenSkill := make(map[string]bool)
	seenMCP := make(map[string]bool)

	for _, raw := range assets {
		if opts.OnlyEnabled && !raw.Enabled {
			continue
		}
		if opts.ExcludeIdle && isIdleAsset(raw, usageCache, idleDays, now) {
			continue
		}
		a := raw
		if len(raw.Tags) > 0 {
			a.Tags = append([]string(nil), raw.Tags...)
		}
		if len(raw.Endpoints) > 0 {
			a.Endpoints = append([]string(nil), raw.Endpoints...)
		}
		if len(raw.EnvKeys) > 0 {
			a.EnvKeys = append([]string(nil), raw.EnvKeys...)
		}
		redact.SanitizeAsset(&a, extra)
		if isSelfKitAtlas(a) {
			continue
		}

		switch a.Kind {
		case model.KindApp, model.KindRuntime, model.KindService, model.KindScript:
			if !opts.IncludeSoftware {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(a.Name))
			if key == "" || seenSoft[key] {
				continue
			}
			seenSoft[key] = true
			canon, pkgID := inferPackageIdentity(a)
			b.Software = append(b.Software, SoftwareItem{
				Name:          a.Name,
				Kind:          string(a.Kind),
				InstallMethod: strings.TrimSpace(a.InstallMethod),
				CanonicalPkg:  canon,
				PackageID:     pkgID,
				InstallCmd:    redact.ScrubText(a.InstallCmd, extra),
				Summary:       redact.ScrubText(a.Summary, extra),
				Tags:          a.Tags,
			})

		case model.KindSkill:
			if !opts.IncludeSkills || isBuiltinAssetPath(a.Path) {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(a.Name))
			if key == "" || seenSkill[key] {
				continue
			}
			seenSkill[key] = true
			repo, skillPath := resolveSkillSource(a, skillLock)
			b.Skills = append(b.Skills, SkillItem{
				Name:       a.Name,
				Harness:    a.Harness,
				SourceRepo: repo,
				SkillPath:  skillPath,
				Summary:    redact.ScrubText(a.Summary, extra),
			})

		case model.KindMCP:
			if !opts.IncludeMCPs {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(a.Name))
			if key == "" || seenMCP[key] {
				continue
			}
			seenMCP[key] = true
			mcpItem := buildSafeMCPItem(a, extra)
			b.MCPs = append(b.MCPs, mcpItem)
		}
	}

	if opts.IncludeWatchDirs && len(cfg.WatchDirs) > 0 {
		for _, wd := range cfg.WatchDirs {
			b.WatchDirs = append(b.WatchDirs, model.WatchDir{
				Path:     portabilizePath(wd.Path, homeDir),
				Kind:     wd.Kind,
				MaxDepth: wd.MaxDepth,
			})
		}
	}

	sort.Slice(b.Software, func(i, j int) bool { return strings.ToLower(b.Software[i].Name) < strings.ToLower(b.Software[j].Name) })
	sort.Slice(b.Skills, func(i, j int) bool { return strings.ToLower(b.Skills[i].Name) < strings.ToLower(b.Skills[j].Name) })
	sort.Slice(b.MCPs, func(i, j int) bool { return strings.ToLower(b.MCPs[i].Name) < strings.ToLower(b.MCPs[j].Name) })

	rawYAML, err := yaml.Marshal(&b)
	if err != nil {
		return ExportResult{}, fmt.Errorf("序列化 YAML 清单失败: %w", err)
	}
	yamlText := string(rawYAML)
	// Final defense-in-depth redaction gate: guarantee 0 raw secrets (builtin + custom patterns) can ever leave.
	scrubbedYAML := redact.ScrubText(yamlText, extra)
	if scrubbedYAML != yamlText || redact.HasSuspiciousSecret(yamlText) {
		yamlText = scrubbedYAML
		var recheck Bundle
		if yaml.Unmarshal([]byte(yamlText), &recheck) == nil {
			b = recheck
		}
	}

	header := "# KitAtlas Portable Environment Bundle (Zero-Secret)\n# Safe to version-control or transfer across Windows / macOS / Linux.\n# Import via `kitatlas diff <file>` / `kitatlas apply <file>` or the KitAtlas Dashboard.\n\n"
	var res ExportResult
	res.Bundle = b
	res.YAML = header + yamlText
	res.Counts.Software = len(b.Software)
	res.Counts.Skills = len(b.Skills)
	res.Counts.MCPs = len(b.MCPs)
	res.Counts.WatchDirs = len(b.WatchDirs)
	return res, nil
}

// ParseYAML decodes and validates a kitatlas.bundle.yaml payload.
func ParseYAML(raw string) (Bundle, error) {
	if strings.TrimSpace(raw) == "" {
		return Bundle{}, fmt.Errorf("清单内容不能为空")
	}
	var b Bundle
	if err := yaml.Unmarshal([]byte(raw), &b); err != nil {
		return Bundle{}, fmt.Errorf("YAML 格式解析失败: %w", err)
	}
	if b.SchemaVersion == 0 {
		b.SchemaVersion = CurrentSchemaVersion
	}
	if b.SchemaVersion > CurrentSchemaVersion {
		return Bundle{}, fmt.Errorf("不支持的清单版本 schema_version=%d（当前最高支持 v%d）", b.SchemaVersion, CurrentSchemaVersion)
	}
	return b, nil
}

// Diff compares a portable Bundle against assets installed on the current machine and proposes
// deterministic cross-OS install commands plus an AI Agent migration prompt.
func Diff(b Bundle, currentAssets []model.Asset, opts DiffOptions) DiffReport {
	targetOS := strings.TrimSpace(opts.TargetOS)
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	targetHarness := strings.TrimSpace(opts.TargetHarness)
	if norm, err := kitsync.NormalizeHarness(targetHarness); err == nil {
		targetHarness = norm
	} else {
		targetHarness = "antigravity"
	}
	lookPathFn := opts.LookPathFn
	if lookPathFn == nil {
		lookPathFn = func(bin string) (string, error) {
			return smartLookPath(bin, targetOS)
		}
	}

	avail := detectAvailableManagers(targetOS, lookPathFn)
	availList := make([]string, 0, len(avail))
	for k := range avail {
		availList = append(availList, k)
	}
	sort.Strings(availList)

	// Index currently installed assets for fast matching.
	softNames := make(map[string]bool)
	skillNames := make(map[string]bool)
	mcpNames := make(map[string]bool)
	for _, a := range currentAssets {
		low := strings.ToLower(strings.TrimSpace(a.Name))
		switch a.Kind {
		case model.KindApp, model.KindRuntime, model.KindService, model.KindScript:
			if a.Health != "missing_path" {
				softNames[low] = true
				if c, _ := inferPackageIdentity(a); c != "" {
					softNames[c] = true
				}
			}
		case model.KindSkill:
			skillNames[low] = true
		case model.KindMCP:
			mcpNames[low] = true
		}
	}

	rep := DiffReport{
		SourceOS:       b.SourceOS,
		TargetOS:       targetOS,
		TargetHarness:  targetHarness,
		Items:          make([]DiffItem, 0, len(b.Software)+len(b.Skills)+len(b.MCPs)),
		AvailableTools: availList,
	}

	// 1. Skills
	for _, sk := range b.Skills {
		id := "skill:" + strings.ToLower(strings.TrimSpace(sk.Name))
		item := DiffItem{
			ID:            id,
			Category:      "skill",
			Name:          sk.Name,
			TargetHarness: targetHarness,
			Summary:       sk.Summary,
		}
		if skillNames[strings.ToLower(strings.TrimSpace(sk.Name))] {
			item.Status = "installed"
			item.ActionType = "none"
			item.Reason = "本机已存在同名 Skill"
			rep.Installed++
		} else if reSafeRepo.MatchString(sk.SourceRepo) && reSafeSkill.MatchString(sk.Name) && avail["npx"] {
			cmd := []string{"npx", "-y", "skills", "add", sk.SourceRepo, "--skill", sk.Name, "-g", "-y"}
			item.Status = "installable"
			item.ActionType = "command"
			item.Command = cmd
			item.CommandDisplay = strings.Join(cmd, " ")
			item.Reason = fmt.Sprintf("可从 %s 自动安装", sk.SourceRepo)
			rep.Installable++
		} else {
			item.Status = "manual_only"
			item.ActionType = "manual"
			if sk.SourceRepo != "" && !avail["npx"] {
				item.Reason = fmt.Sprintf("缺少 npx（来源 %s），请先安装 Node.js 或交由 AI 助手处理", sk.SourceRepo)
			} else {
				item.Reason = "本地自建 Skill（无公开 GitHub 源），建议通过复制目录或交由 AI 助手迁移"
			}
			rep.ManualOnly++
		}
		rep.Items = append(rep.Items, item)
	}

	// 2. MCPs
	for _, m := range b.MCPs {
		mcpCopy := m
		id := "mcp:" + strings.ToLower(strings.TrimSpace(m.Name))
		item := DiffItem{
			ID:             id,
			Category:       "mcp",
			Name:           m.Name,
			TargetHarness:  targetHarness,
			MissingEnvKeys: m.EnvKeys,
			Summary:        m.Summary,
			MCP:            &mcpCopy,
		}
		if mcpNames[strings.ToLower(strings.TrimSpace(m.Name))] {
			item.Status = "installed"
			item.ActionType = "none"
			item.Reason = "本机已配置同名 MCP"
			rep.Installed++
		} else if m.Command != "" || m.URL != "" {
			item.Status = "installable"
			item.ActionType = "mcp_config"
			specPreview := m.URL
			if specPreview == "" {
				specPreview = strings.TrimSpace(m.Command + " " + strings.Join(redact.ScrubArgs(m.Args, nil), " "))
			} else {
				specPreview = redact.ScrubText(specPreview, nil)
			}
			item.CommandDisplay = fmt.Sprintf("写入 %s 配置：%s", kitsync.HarnessLabel(targetHarness), truncateSingleLine(specPreview, 96))
			if len(m.EnvKeys) > 0 {
				item.Reason = fmt.Sprintf("写入配置骨架（密钥置占位符），随后补填 %d 项：%s", len(m.EnvKeys), strings.Join(m.EnvKeys, ", "))
			} else {
				item.Reason = "写入配置骨架（无需本地密钥）"
			}
			rep.Installable++
		} else {
			item.Status = "manual_only"
			item.ActionType = "manual"
			item.Reason = "清单中缺少 command/url，需手动配置"
			rep.ManualOnly++
		}
		rep.Items = append(rep.Items, item)
	}

	// 3. Software & Runtimes
	for _, sw := range b.Software {
		id := "software:" + strings.ToLower(strings.TrimSpace(sw.Name))
		item := DiffItem{
			ID:       id,
			Category: "software",
			Name:     sw.Name,
			Summary:  sw.Summary,
		}
		low := strings.ToLower(strings.TrimSpace(sw.Name))
		canon := strings.ToLower(strings.TrimSpace(sw.CanonicalPkg))
		if canon == "" {
			canon = matchCanonicalName(sw.Name, sw.PackageID)
		}
		already := softNames[low] || (canon != "" && softNames[canon])
		if !already && canon != "" {
			if pm, ok := findPkgMapping(canon); ok && pm.Bin != "" {
				if p, err := lookPathFn(pm.Bin); err == nil && strings.TrimSpace(p) != "" {
					already = true
				}
			}
		}

		if already {
			item.Status = "installed"
			item.ActionType = "none"
			item.Reason = "本机已安装"
			rep.Installed++
		} else if cmd, reason := planSoftwareInstallCmd(sw, canon, targetOS, avail); len(cmd) > 0 {
			item.Status = "installable"
			item.ActionType = "command"
			item.Command = cmd
			item.CommandDisplay = strings.Join(cmd, " ")
			item.Reason = reason
			rep.Installable++
		} else {
			item.Status = "manual_only"
			item.ActionType = "manual"
			if sw.InstallCmd != "" {
				item.Reason = fmt.Sprintf("无法跨平台自动执行（原方式 %s），建议使用 Agent 补齐指令按本机规范安装", firstNonEmpty(sw.InstallMethod, "manual"))
			} else {
				item.Reason = "绿色解压包或桌面 GUI 软件，建议使用 Agent 补齐指令或官网下载安装"
			}
			rep.ManualOnly++
		}
		rep.Items = append(rep.Items, item)
	}

	rep.AgentPrompt = buildAgentMigrationPrompt(b, rep)
	return rep
}

// Apply deterministically executes only the user-selected whitelisted installable items from a DiffReport.
func Apply(ctx context.Context, rep DiffReport, req ApplyRequest) ApplyResult {
	selected := make(map[string]bool, len(req.SelectedIDs))
	for _, id := range req.SelectedIDs {
		selected[strings.TrimSpace(id)] = true
	}
	targetHarness := strings.TrimSpace(req.TargetHarness)
	if targetHarness == "" {
		targetHarness = rep.TargetHarness
	}
	execFn := req.ExecFn
	if execFn == nil {
		execFn = runWhitelistedCommand
	}

	res := ApplyResult{Items: []ApplyOutcome{}}
	if len(selected) == 0 {
		return res
	}
	for _, item := range rep.Items {
		if !selected[item.ID] {
			continue
		}
		if item.Status != "installable" {
			res.Items = append(res.Items, ApplyOutcome{
				ID:       item.ID,
				Category: item.Category,
				Name:     item.Name,
				Status:   "skipped",
				Detail:   item.Reason,
			})
			res.Skipped++
			continue
		}

		switch item.ActionType {
		case "mcp_config":
			if item.MCP == nil {
				res.Items = append(res.Items, ApplyOutcome{ID: item.ID, Category: "mcp", Name: item.Name, Status: "failed", Detail: "缺少 MCP 规格"})
				res.Failed++
				continue
			}
			out, err := kitsync.WritePlaceholderMCP(targetHarness, req.HomeDir, req.StoreHome, kitsync.PlaceholderMCPSpec{
				Name:    item.MCP.Name,
				Command: item.MCP.Command,
				Args:    item.MCP.Args,
				URL:     item.MCP.URL,
				EnvKeys: item.MCP.EnvKeys,
			}, req.OverwriteMCP, false)
			if err != nil || out.Status == "failed" {
				msg := out.Detail
				if err != nil {
					msg = err.Error()
				}
				res.Items = append(res.Items, ApplyOutcome{ID: item.ID, Category: "mcp", Name: item.Name, Status: "failed", Detail: msg})
				res.Failed++
				continue
			}
			if out.Status == "skipped" {
				res.Items = append(res.Items, ApplyOutcome{ID: item.ID, Category: "mcp", Name: item.Name, Status: "skipped", Detail: out.Detail, ConfigPath: out.TargetPath})
				res.Skipped++
				continue
			}
			res.Items = append(res.Items, ApplyOutcome{
				ID:             item.ID,
				Category:       "mcp",
				Name:           item.Name,
				Status:         "applied",
				Detail:         out.Detail,
				ConfigPath:     out.TargetPath,
				PendingEnvKeys: item.MCP.EnvKeys,
			})
			res.Applied++

		case "command":
			if err := validateWhitelistedCmd(item.Command); err != nil {
				res.Items = append(res.Items, ApplyOutcome{ID: item.ID, Category: item.Category, Name: item.Name, Status: "failed", Detail: err.Error()})
				res.Failed++
				continue
			}
			stepCtx, cancel := context.WithTimeout(ctx, defaultItemTimeout)
			output, err := execFn(stepCtx, item.Command[0], item.Command[1:]...)
			cancel()
			if err != nil {
				detail := fmt.Sprintf("执行失败: %v", err)
				if trimmed := strings.TrimSpace(output); trimmed != "" {
					detail += " (" + truncateSingleLine(redact.ScrubText(trimmed, nil), 140) + ")"
				}
				res.Items = append(res.Items, ApplyOutcome{ID: item.ID, Category: item.Category, Name: item.Name, Status: "failed", Detail: detail})
				res.Failed++
				continue
			}
			res.Items = append(res.Items, ApplyOutcome{
				ID:       item.ID,
				Category: item.Category,
				Name:     item.Name,
				Status:   "applied",
				Detail:   "已执行: " + item.CommandDisplay,
			})
			res.Applied++

		default:
			res.Items = append(res.Items, ApplyOutcome{ID: item.ID, Category: item.Category, Name: item.Name, Status: "skipped", Detail: item.Reason})
			res.Skipped++
		}
	}
	return res
}

func validateWhitelistedCmd(cmd []string) error {
	if len(cmd) < 2 {
		return fmt.Errorf("非法安装命令（参数不完整）")
	}
	bin := strings.ToLower(strings.TrimSpace(cmd[0]))
	if !allowedCmdBin[bin] {
		return fmt.Errorf("安全拦截：命令 %q 不在允许的包管理器白名单内", cmd[0])
	}
	for _, arg := range cmd[1:] {
		if strings.ContainsAny(arg, "\r\n;|&`$<>") {
			return fmt.Errorf("安全拦截：命令参数包含非法 shell 元字符")
		}
		low := strings.ToLower(strings.TrimSpace(arg))
		if strings.Contains(low, "://") || strings.HasPrefix(low, "file:") || strings.HasPrefix(low, "git+") || strings.Contains(low, "..") {
			return fmt.Errorf("安全拦截：禁止从任意远程 URL 或相对穿越路径安装 (%q)", arg)
		}
	}
	return nil
}

func runWhitelistedCommand(ctx context.Context, name string, args ...string) (string, error) {
	resolved := name
	if lp, err := smartLookPath(name, runtime.GOOS); err == nil && strings.TrimSpace(lp) != "" {
		resolved = lp
	}
	c := exec.CommandContext(ctx, resolved, args...)
	out, err := c.CombinedOutput()
	return string(out), err
}

func smartLookPath(bin, targetOS string) (string, error) {
	if lp, err := exec.LookPath(bin); err == nil && strings.TrimSpace(lp) != "" {
		if targetOS != "windows" || !isWindowsAppsPythonStub(lp) {
			return lp, nil
		}
		if alt := findNonStubInPathWindows(bin); alt != "" {
			return alt, nil
		}
		return "", os.ErrNotExist
	}
	if targetOS == "darwin" || targetOS == "linux" {
		homeDir, _ := os.UserHomeDir()
		var cands []string
		if targetOS == "darwin" {
			cands = append(cands, filepath.Join("/opt/homebrew/bin", bin))
		}
		cands = append(cands, filepath.Join("/usr/local/bin", bin))
		if homeDir != "" {
			cands = append(cands,
				filepath.Join(homeDir, ".local", "bin", bin),
				filepath.Join(homeDir, ".cargo", "bin", bin),
				filepath.Join(homeDir, ".bun", "bin", bin),
				filepath.Join(homeDir, ".volta", "bin", bin),
			)
			if entries, err := os.ReadDir(filepath.Join(homeDir, ".nvm", "versions", "node")); err == nil {
				for i := len(entries) - 1; i >= 0; i-- {
					if entries[i].IsDir() && !strings.HasPrefix(entries[i].Name(), ".") {
						cands = append(cands, filepath.Join(homeDir, ".nvm", "versions", "node", entries[i].Name(), "bin", bin))
					}
				}
			}
		}
		for _, c := range cands {
			if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
				return c, nil
			}
		}
	}
	return "", os.ErrNotExist
}

func isWindowsAppsPythonStub(p string) bool {
	low := strings.ToLower(filepath.ToSlash(p))
	if !strings.Contains(low, "/microsoft/windowsapps/") {
		return false
	}
	base := strings.ToLower(filepath.Base(p))
	if !strings.HasPrefix(base, "python") {
		return false
	}
	fi, err := os.Stat(p)
	return err != nil || fi.Size() == 0
}

func findNonStubInPathWindows(bin string) string {
	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		return ""
	}
	exts := []string{".exe", ".cmd", ".bat"}
	if strings.Contains(bin, ".") {
		exts = []string{""}
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		dir = strings.TrimSpace(strings.Trim(dir, `"`))
		if dir == "" || strings.Contains(strings.ToLower(filepath.ToSlash(dir)), "/microsoft/windowsapps") {
			continue
		}
		for _, ext := range exts {
			cand := filepath.Join(dir, bin+ext)
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func detectAvailableManagers(targetOS string, lookPathFn func(string) (string, error)) map[string]bool {
	avail := make(map[string]bool)
	candidates := []string{"npx", "npm", "pnpm", "bun", "uv", "pipx", "cargo", "go"}
	switch targetOS {
	case "windows":
		candidates = append(candidates, "winget", "scoop", "choco")
	case "darwin":
		candidates = append(candidates, "brew")
	default:
		candidates = append(candidates, "brew")
	}
	for _, bin := range candidates {
		if p, err := lookPathFn(bin); err == nil && strings.TrimSpace(p) != "" {
			avail[bin] = true
		}
	}
	return avail
}

func planSoftwareInstallCmd(sw SoftwareItem, canon, targetOS string, avail map[string]bool) ([]string, string) {
	method := strings.ToLower(strings.TrimSpace(sw.InstallMethod))
	pkg := strings.TrimSpace(sw.PackageID)

	// 1. Universal language/runtime package managers work cleanly across Windows / macOS / Linux.
	if isSafePackageArg(pkg) {
		switch method {
		case "npm-global":
			if avail["npm"] {
				return []string{"npm", "install", "-g", pkg}, "跨平台 npm 全局安装"
			}
		case "pnpm-global":
			if avail["pnpm"] {
				return []string{"pnpm", "add", "-g", pkg}, "跨平台 pnpm 全局安装"
			}
		case "bun-global":
			if avail["bun"] {
				return []string{"bun", "add", "-g", pkg}, "跨平台 bun 全局安装"
			}
		case "uv-tool":
			if avail["uv"] {
				return []string{"uv", "tool", "install", pkg}, "跨平台 uv tool 安装"
			}
		case "pipx":
			if avail["pipx"] {
				return []string{"pipx", "install", pkg}, "跨平台 pipx 安装"
			}
		case "cargo-install":
			if avail["cargo"] {
				return []string{"cargo", "install", pkg}, "跨平台 cargo 安装"
			}
		case "go-install":
			if avail["go"] {
				return []string{"go", "install", pkg}, "跨平台 go install 安装"
			}
		}
	}

	// 2. Same-OS native package manager direct passthrough (validated package ID only).
	if isSafePackageArg(pkg) {
		if targetOS == "windows" {
			if method == "winget" && avail["winget"] {
				return []string{"winget", "install", "--id", pkg, "-e", "--accept-source-agreements", "--accept-package-agreements"}, "Windows winget 安装"
			}
			if method == "scoop" && avail["scoop"] {
				return []string{"scoop", "install", pkg}, "Windows scoop 安装"
			}
		} else if targetOS == "darwin" && method == "brew" && avail["brew"] {
			return []string{"brew", "install", pkg}, "macOS Homebrew 安装"
		}
	}

	// 3. Cross-OS canonical package mapping (e.g. Windows winget/scoop <-> macOS brew).
	if canon != "" {
		if pm, ok := findPkgMapping(canon); ok {
			switch targetOS {
			case "darwin":
				if pm.Brew != "" && avail["brew"] {
					if pm.BrewCask {
						return []string{"brew", "install", "--cask", pm.Brew}, "跨平台映射 → Homebrew Cask"
					}
					return []string{"brew", "install", pm.Brew}, "跨平台映射 → Homebrew"
				}
			case "windows":
				if pm.Winget != "" && avail["winget"] {
					return []string{"winget", "install", "--id", pm.Winget, "-e", "--accept-source-agreements", "--accept-package-agreements"}, "跨平台映射 → winget"
				}
				if pm.Scoop != "" && avail["scoop"] {
					return []string{"scoop", "install", pm.Scoop}, "跨平台映射 → scoop"
				}
			default:
				if pm.Brew != "" && !pm.BrewCask && avail["brew"] {
					return []string{"brew", "install", pm.Brew}, "跨平台映射 → Homebrew"
				}
			}
		}
	}
	return nil, ""
}

func findPkgMapping(canon string) (pkgMapping, bool) {
	low := strings.ToLower(strings.TrimSpace(canon))
	for _, pm := range crossPlatformPackages {
		if pm.Canonical == low {
			return pm, true
		}
	}
	return pkgMapping{}, false
}

func matchCanonicalName(name, pkgID string) string {
	probes := []string{strings.ToLower(strings.TrimSpace(pkgID)), strings.ToLower(strings.TrimSpace(name))}
	for _, p := range probes {
		if p == "" {
			continue
		}
		tokens := splitNameTokens(p)
		for _, pm := range crossPlatformPackages {
			if p == pm.Canonical || p == pm.Bin || strings.EqualFold(p, pm.Winget) || strings.EqualFold(p, pm.Scoop) || strings.EqualFold(p, pm.Brew) {
				return pm.Canonical
			}
			if tokens[pm.Canonical] || (len(pm.Bin) >= 3 && tokens[pm.Bin]) {
				return pm.Canonical
			}
			for _, alias := range pm.Aliases {
				if p == alias || tokens[alias] {
					return pm.Canonical
				}
				// Allow multi-word phrase match (e.g. "github cli", "android platform-tools"), never short 2-char substrings like "rg".
				if len(alias) >= 5 && strings.Contains(alias, " ") && strings.Contains(p, alias) {
					return pm.Canonical
				}
			}
		}
	}
	return ""
}

func splitNameTokens(s string) map[string]bool {
	out := make(map[string]bool)
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out[cur.String()] = true
			cur.Reset()
		}
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func inferPackageIdentity(a model.Asset) (canonical string, pkgID string) {
	pkgID = extractPackageIDFromCmd(a.InstallMethod, a.InstallCmd)
	canonical = matchCanonicalName(a.Name, pkgID)
	if canonical == "" && strings.TrimSpace(a.Path) != "" {
		base := strings.TrimSuffix(strings.ToLower(filepath.Base(a.Path)), ".exe")
		canonical = matchCanonicalName(base, "")
	}
	return canonical, pkgID
}

func extractPackageIDFromCmd(method, cmd string) string {
	fields := strings.Fields(strings.TrimSpace(cmd))
	if len(fields) < 2 {
		return ""
	}
	m := strings.ToLower(strings.TrimSpace(method))
	// Check --id <pkg> (winget)
	for i := 0; i < len(fields)-1; i++ {
		if fields[i] == "--id" || fields[i] == "-i" {
			cand := strings.Trim(fields[i+1], `"'`)
			if isSafePackageArg(cand) {
				return cand
			}
		}
	}
	// Take last non-flag token for standard package managers
	switch m {
	case "winget", "scoop", "brew", "npm-global", "pnpm-global", "bun-global", "uv-tool", "pipx", "cargo-install", "go-install":
		for i := len(fields) - 1; i >= 1; i-- {
			tok := strings.Trim(fields[i], `"'`)
			if tok == "" || strings.HasPrefix(tok, "-") || tok == "install" || tok == "add" || tok == "tool" {
				continue
			}
			if isSafePackageArg(tok) {
				return tok
			}
		}
	}
	return ""
}

type skillLockEntry struct {
	Source    string `json:"source"`
	SourceURL string `json:"sourceUrl"`
	SkillPath string `json:"skillPath"`
}

func loadSkillLockMap(homeDir string) map[string]skillLockEntry {
	out := make(map[string]skillLockEntry)
	if strings.TrimSpace(homeDir) == "" {
		return out
	}
	for _, p := range []string{
		filepath.Join(homeDir, ".agents", ".skill-lock.json"),
		filepath.Join(homeDir, ".claude", ".skill-lock.json"),
	} {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var lf struct {
			Skills map[string]skillLockEntry `json:"skills"`
		}
		if err := json.Unmarshal(data, &lf); err != nil {
			continue
		}
		for name, e := range lf.Skills {
			key := strings.ToLower(strings.TrimSpace(name))
			if key != "" {
				out[key] = e
			}
		}
	}
	return out
}

func resolveSkillSource(a model.Asset, lockMap map[string]skillLockEntry) (repo string, skillPath string) {
	if e, ok := lockMap[strings.ToLower(strings.TrimSpace(a.Name))]; ok {
		repo = parseGitHubRepo(e.Source)
		if repo == "" {
			repo = parseGitHubRepo(e.SourceURL)
		}
		skillPath = strings.TrimSpace(e.SkillPath)
		if repo != "" {
			return repo, skillPath
		}
	}
	// Fallback: check .git/config inside the skill directory.
	if strings.TrimSpace(a.Path) != "" {
		skillDir := filepath.Dir(a.Path)
		if data, err := os.ReadFile(filepath.Join(skillDir, ".git", "config")); err == nil {
			if r := parseGitHubRepo(string(data)); r != "" {
				return r, ""
			}
		}
	}
	return "", ""
}

func parseGitHubRepo(s string) string {
	trimmed := strings.TrimSpace(s)
	if reSafeRepo.MatchString(trimmed) {
		return trimmed
	}
	if m := reGitHubURL.FindStringSubmatch(trimmed); len(m) == 2 && reSafeRepo.MatchString(m[1]) {
		return m[1]
	}
	return ""
}

func buildSafeMCPItem(a model.Asset, extra []*regexp.Regexp) MCPItem {
	item := MCPItem{
		Name:    a.Name,
		Harness: a.Harness,
		Summary: redact.ScrubText(a.Summary, extra),
		EnvKeys: append([]string(nil), a.EnvKeys...),
	}
	if len(a.Endpoints) > 0 && strings.TrimSpace(a.Endpoints[0]) != "" {
		item.Transport = "http"
		item.URL = redact.ScrubText(a.Endpoints[0], extra)
		return item
	}
	usageStr := strings.TrimSpace(a.Usage)
	for _, pfx := range []string{"Streamable HTTP MCP:", "HTTP MCP:"} {
		if strings.HasPrefix(usageStr, pfx) {
			item.Transport = "http"
			item.URL = redact.ScrubText(strings.TrimSpace(strings.TrimPrefix(usageStr, pfx)), extra)
			return item
		}
	}
	item.Transport = "stdio"
	if usageStr != "" {
		cmd, args := splitCommandAndArgs(usageStr)
		if cmd != "" {
			item.Command = redact.ScrubText(cmd, extra)
			if len(args) > 0 {
				item.Args = redact.ScrubArgs(args, extra)
			}
		}
	}
	return item
}

// splitCommandAndArgs handles quoted paths and unquoted Windows executable paths with spaces
// (e.g. `C:\Program Files\nodejs\npx.cmd -y @pkg/mcp`) without truncating at the first space.
func splitCommandAndArgs(raw string) (string, []string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	// 1. Quoted command at start: `"C:\Program Files\...\npx.cmd" -y @pkg/mcp`
	if s[0] == '"' || s[0] == '\'' {
		q := s[0]
		if end := strings.IndexByte(s[1:], q); end > 0 {
			cmd := s[1 : end+1]
			rest := strings.TrimSpace(s[end+2:])
			return cmd, splitQuotedArgs(rest)
		}
	}
	// 2. Unquoted Windows path containing spaces up to known executable suffix (.exe/.cmd/.bat)
	low := strings.ToLower(s)
	if len(s) >= 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		for _, ext := range []string{".exe", ".cmd", ".bat"} {
			if idx := strings.Index(low, ext); idx > 0 {
				after := idx + len(ext)
				if after == len(s) || s[after] == ' ' || s[after] == '\t' {
					return s[:after], splitQuotedArgs(strings.TrimSpace(s[after:]))
				}
			}
		}
	}
	parts := splitQuotedArgs(s)
	if len(parts) == 0 {
		return "", nil
	}
	return parts[0], parts[1:]
}

func splitQuotedArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote != 0 {
			if ch == inQuote {
				inQuote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == ' ' || ch == '\t' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func buildAgentMigrationPrompt(b Bundle, rep DiffReport) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "请帮我将来自 %s 的开发环境清单（KitAtlas Bundle v%d）补齐到当前 %s 机器（目标客户端：%s）。\n",
		firstNonEmpty(b.SourceOS, "原设备"), b.SchemaVersion, rep.TargetOS, kitsync.HarnessLabel(rep.TargetHarness))
	sb.WriteString("请遵循以下约束：不要写入或打印任何硬编码密钥；优先按本机常用包管理器安装，完成后使用 `kitatlas add` 登记手动安装的软件。\n")

	var installable, manual, mcpPending []DiffItem
	for _, it := range rep.Items {
		switch it.Status {
		case "installable":
			installable = append(installable, it)
			if it.Category == "mcp" && len(it.MissingEnvKeys) > 0 {
				mcpPending = append(mcpPending, it)
			}
		case "manual_only":
			manual = append(manual, it)
		}
	}

	if len(installable) > 0 {
		sb.WriteString("\n## 一、可自动安装的缺失项\n")
		for _, it := range installable {
			if it.CommandDisplay != "" {
				fmt.Fprintf(&sb, "- [%s] %s：`%s`\n", it.Category, it.Name, it.CommandDisplay)
			} else {
				fmt.Fprintf(&sb, "- [%s] %s（%s）\n", it.Category, it.Name, it.Reason)
			}
		}
	}
	if len(manual) > 0 {
		sb.WriteString("\n## 二、需按目标系统适配或手动安装的软件/Skill\n")
		for _, it := range manual {
			fmt.Fprintf(&sb, "- [%s] %s：%s", it.Category, it.Name, firstNonEmpty(it.Summary, it.Reason))
			sb.WriteString("\n")
		}
	}
	if len(mcpPending) > 0 {
		sb.WriteString("\n## 三、MCP 本地密钥提醒（仅键名，请向我索取或在本地配置填入）\n")
		for _, it := range mcpPending {
			fmt.Fprintf(&sb, "- MCP `%s` 需要配置环境变量/请求头：%s\n", it.Name, strings.Join(it.MissingEnvKeys, ", "))
		}
	}
	if len(b.WatchDirs) > 0 {
		sb.WriteString("\n## 四、原设备监控目录参考（请按目标设备路径习惯调整）\n")
		for _, wd := range b.WatchDirs {
			fmt.Fprintf(&sb, "- `%s`（类型：%s，原平台：%s）\n", wd.Path, wd.Kind, firstNonEmpty(b.SourceOS, "unknown"))
		}
	}
	if len(installable) == 0 && len(manual) == 0 {
		sb.WriteString("\n当前机器已包含清单中的全部软件、Skill 与 MCP，无需补装。\n")
	}
	return strings.TrimSpace(sb.String()) + "\n"
}

func isIdleAsset(a model.Asset, cache *usage.UsageCache, idleDays int, now time.Time) bool {
	u := usage.EvaluateAssetUsage(cache, a, idleDays, now)
	return u.Status == usage.StatusInactive || u.Status == usage.StatusNever
}

func isSelfKitAtlas(a model.Asset) bool {
	low := strings.ToLower(strings.TrimSpace(a.Name))
	return low == "kitatlas" || strings.HasPrefix(low, "kitatlas-") || strings.Contains(strings.ToLower(a.ID), ":kitatlas")
}

func isBuiltinAssetPath(p string) bool {
	clean := strings.ToLower(filepath.ToSlash(filepath.Clean(p)))
	return strings.Contains(clean, "/builtin/skills/")
}

func portabilizePath(p, homeDir string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if homeDir != "" {
		cleanHome := filepath.Clean(homeDir)
		match := false
		if runtime.GOOS == "windows" {
			lc, lh := strings.ToLower(clean), strings.ToLower(cleanHome)
			match = lc == lh || (strings.HasPrefix(lc, lh) && len(clean) > len(cleanHome) && clean[len(cleanHome)] == filepath.Separator)
		} else {
			match = clean == cleanHome || (strings.HasPrefix(clean, cleanHome) && len(clean) > len(cleanHome) && clean[len(cleanHome)] == filepath.Separator)
		}
		if match {
			rel := strings.TrimPrefix(clean[len(cleanHome):], string(filepath.Separator))
			if rel == "" {
				return "~"
			}
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return clean
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func truncateSingleLine(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-3]) + "..."
}
