package sync

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"gopkg.in/yaml.v3"
)

const (
	maxSkillFiles = 500
	maxSkillBytes = 50 << 20 // 50 MiB safety ceiling per skill directory
)

// Request specifies a cross-harness Skill and/or MCP sync operation.
type Request struct {
	HomeDir      string   `json:"-"`
	StoreHome    string   `json:"-"`
	FromHarness  string   `json:"from_harness"` // antigravity | codex | claude-code | cursor
	ToHarness    string   `json:"to_harness"`
	SkillNames   []string `json:"skill_names,omitempty"`
	MCPNames     []string `json:"mcp_names,omitempty"`
	AllSkills    bool     `json:"all_skills,omitempty"`
	AllMCPs      bool     `json:"all_mcps,omitempty"`
	Overwrite    bool     `json:"overwrite,omitempty"`
	StripSecrets bool     `json:"strip_secrets,omitempty"`
	DryRun       bool     `json:"dry_run,omitempty"`
}

// SkillPreview describes a discoverable skill in the source harness (zero secret data).
type SkillPreview struct {
	Name           string `json:"name"`
	DirName        string `json:"dir_name"`
	Summary        string `json:"summary,omitempty"`
	SourcePath     string `json:"source_path"`
	TargetPath     string `json:"target_path"`
	ExistsInTarget bool   `json:"exists_in_target"`
}

// MCPPreview describes a discoverable MCP server in the source harness (zero secret values).
type MCPPreview struct {
	Name           string   `json:"name"`
	Transport      string   `json:"transport"` // "stdio" | "http"
	Summary        string   `json:"summary"`
	EnvKeys        []string `json:"env_keys,omitempty"`
	HasSecrets     bool     `json:"has_secrets"`
	Disabled       bool     `json:"disabled,omitempty"`
	SourceConfig   string   `json:"source_config"`
	TargetConfig   string   `json:"target_config"`
	ExistsInTarget bool     `json:"exists_in_target"`
}

// PreviewResult lists all syncable skills and MCPs from FromHarness to ToHarness.
type PreviewResult struct {
	FromHarness  string         `json:"from_harness"`
	ToHarness    string         `json:"to_harness"`
	TargetSkills string         `json:"target_skills_dir"`
	TargetMCP    string         `json:"target_mcp_config"`
	Skills       []SkillPreview `json:"skills"`
	MCPs         []MCPPreview   `json:"mcps"`
}

// ItemOutcome reports the result for a single synced skill or MCP server.
type ItemOutcome struct {
	Kind       string `json:"kind"` // "skill" | "mcp"
	Name       string `json:"name"`
	Status     string `json:"status"` // "synced" | "skipped" | "failed"
	TargetPath string `json:"target_path,omitempty"`
	BackupPath string `json:"backup_path,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// Result summarizes an executed (or dry-run) cross-harness sync operation.
type Result struct {
	FromHarness  string        `json:"from_harness"`
	ToHarness    string        `json:"to_harness"`
	DryRun       bool          `json:"dry_run,omitempty"`
	StripSecrets bool          `json:"strip_secrets,omitempty"`
	Synced       int           `json:"synced"`
	Skipped      int           `json:"skipped"`
	Failed       int           `json:"failed"`
	Items        []ItemOutcome `json:"items"`
}

// PlaceholderMCPSpec carries zero-secret MCP configuration used when importing a cross-device bundle.
type PlaceholderMCPSpec struct {
	Name       string
	Command    string
	Args       []string
	URL        string
	EnvKeys    []string
	HeaderKeys []string
}

// rawMCPEntry stays strictly in-memory during local pass-through sync and is never persisted or serialized to logs/UI.
type rawMCPEntry struct {
	Command  string
	Args     []string
	URL      string
	Env      map[string]string
	Headers  map[string]string
	Disabled bool
}

// NormalizeHarness canonicalizes harness aliases to "antigravity" | "codex" | "claude-code" | "cursor".
func NormalizeHarness(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "antigravity", "agy":
		return "antigravity", nil
	case "codex":
		return "codex", nil
	case "claude", "claude-code":
		return "claude-code", nil
	case "cursor":
		return "cursor", nil
	default:
		return "", fmt.Errorf("不支持的客户端 %q（可选：antigravity、codex、claude-code、cursor）", raw)
	}
}

// HarnessLabel returns a user-friendly display name for a canonical harness ID.
func HarnessLabel(harness string) string {
	switch harness {
	case "antigravity":
		return "Antigravity"
	case "codex":
		return "Codex CLI"
	case "claude-code":
		return "Claude Code"
	case "cursor":
		return "Cursor"
	default:
		return harness
	}
}

func resolveHome(homeDir string) (string, error) {
	if strings.TrimSpace(homeDir) != "" {
		return filepath.Clean(strings.TrimSpace(homeDir)), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("无法解析用户主目录: %w", err)
	}
	return filepath.Clean(h), nil
}

func isRealHostHome(homeDir string) bool {
	realHome, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(realHome) == "" || strings.TrimSpace(homeDir) == "" {
		return false
	}
	a := filepath.Clean(homeDir)
	b := filepath.Clean(realHome)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func codexHomeFor(homeDir string) string {
	if ch := strings.TrimSpace(os.Getenv("CODEX_HOME")); ch != "" {
		cleanCH := filepath.Clean(ch)
		if isRealHostHome(homeDir) || isPathWithin(cleanCH, homeDir) {
			return cleanCH
		}
	}
	return filepath.Join(homeDir, ".codex")
}

func isPathWithin(path, base string) bool {
	cleanPath := filepath.Clean(path)
	cleanBase := filepath.Clean(base)
	if runtime.GOOS == "windows" {
		cleanPath = strings.ToLower(cleanPath)
		cleanBase = strings.ToLower(cleanBase)
	}
	rel, err := filepath.Rel(cleanBase, cleanPath)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel))
}

func skillReadRoots(harness, homeDir string) []string {
	switch harness {
	case "antigravity":
		return []string{
			filepath.Join(homeDir, ".gemini", "config", "skills"),
			filepath.Join(homeDir, ".agents", "skills"),
		}
	case "codex":
		return []string{filepath.Join(codexHomeFor(homeDir), "skills")}
	case "claude-code":
		return []string{filepath.Join(homeDir, ".claude", "skills")}
	case "cursor":
		return []string{filepath.Join(homeDir, ".cursor", "skills")}
	default:
		return nil
	}
}

// TargetSkillRoot returns the primary global skill directory for a harness.
func TargetSkillRoot(harness, homeDir string) string {
	roots := skillReadRoots(harness, homeDir)
	if len(roots) == 0 {
		return ""
	}
	return roots[0]
}

// TargetMCPConfigPath returns the primary global MCP config file path for a harness.
func TargetMCPConfigPath(harness, homeDir string) string {
	switch harness {
	case "antigravity":
		return filepath.Join(homeDir, ".gemini", "config", "mcp_config.json")
	case "codex":
		return filepath.Join(codexHomeFor(homeDir), "config.toml")
	case "claude-code":
		return filepath.Join(homeDir, ".claude.json")
	case "cursor":
		return filepath.Join(homeDir, ".cursor", "mcp.json")
	default:
		return ""
	}
}

type discoveredSkill struct {
	Name    string
	DirName string
	Summary string
	DirPath string
}

func discoverHarnessSkills(harness, homeDir string) []discoveredSkill {
	seen := make(map[string]bool)
	var out []discoveredSkill
	for _, root := range skillReadRoots(harness, homeDir) {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			dirName := entry.Name()
			if !isSafeSingleSegment(dirName) || isProtectedSkillName(dirName) {
				continue
			}
			skillDir := filepath.Join(root, dirName)
			// Follow directory symlinks (e.g. created by `npx skills add -g`) safely while skipping non-dirs.
			isDir := entry.IsDir()
			if !isDir && entry.Type()&os.ModeSymlink != 0 {
				if realTarget, rerr := filepath.EvalSymlinks(skillDir); rerr == nil {
					if fi, serr := os.Stat(realTarget); serr == nil && fi.IsDir() {
						skillDir = realTarget
						isDir = true
					}
				}
			}
			if !isDir {
				continue
			}
			if isBuiltinSkillPath(skillDir) {
				continue
			}
			skillFile := filepath.Join(skillDir, "SKILL.md")
			if fi, err := os.Stat(skillFile); err != nil || fi.IsDir() {
				continue
			}
			name, summary := readSkillFrontmatter(skillFile, dirName)
			if isProtectedSkillName(name) {
				continue
			}
			key := strings.ToLower(dirName)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, discoveredSkill{
				Name:    name,
				DirName: dirName,
				Summary: summary,
				DirPath: skillDir,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func readSkillFrontmatter(path, fallbackName string) (string, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return fallbackName, ""
	}
	text := strings.TrimPrefix(string(data), "\uFEFF")
	var fm struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
		Summary     string `yaml:"summary"`
	}
	if strings.HasPrefix(text, "---\r\n") {
		if idx := strings.Index(text[5:], "\n---"); idx >= 0 {
			_ = yaml.Unmarshal([]byte(strings.TrimSuffix(text[5:5+idx], "\r")), &fm)
		}
	} else if strings.HasPrefix(text, "---\n") {
		if idx := strings.Index(text[4:], "\n---"); idx >= 0 {
			_ = yaml.Unmarshal([]byte(text[4:4+idx]), &fm)
		}
	}
	name := strings.TrimSpace(fm.Name)
	if name == "" {
		name = fallbackName
	}
	desc := strings.TrimSpace(fm.Description)
	if desc == "" {
		desc = strings.TrimSpace(fm.Summary)
	}
	runes := []rune(desc)
	if len(runes) > 120 {
		desc = string(runes[:117]) + "..."
	}
	return name, desc
}

func isSafeSingleSegment(name string) bool {
	s := strings.TrimSpace(name)
	if s == "" || s == "." || s == ".." || strings.HasPrefix(s, ".") {
		return false
	}
	return !strings.ContainsAny(s, `/\:*?"<>|`)
}

func isProtectedSkillName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == "kitatlas" || strings.HasPrefix(low, "kitatlas-")
}

func isProtectedMCPName(name string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(name)), "kitatlas")
}

func isBuiltinSkillPath(p string) bool {
	clean := strings.ToLower(filepath.ToSlash(filepath.Clean(p)))
	return strings.Contains(clean, "/builtin/skills/") || strings.HasSuffix(clean, "/builtin/skills")
}

// Preview lists every syncable skill and MCP server in FromHarness along with conflict status in ToHarness.
// No raw secret values are ever returned in PreviewResult.
func Preview(req Request) (PreviewResult, error) {
	from, err := NormalizeHarness(req.FromHarness)
	if err != nil {
		return PreviewResult{}, err
	}
	to, err := NormalizeHarness(req.ToHarness)
	if err != nil {
		return PreviewResult{}, err
	}
	if from == to {
		return PreviewResult{}, fmt.Errorf("源客户端与目标客户端不能相同（%s）", HarnessLabel(from))
	}
	homeDir, err := resolveHome(req.HomeDir)
	if err != nil {
		return PreviewResult{}, err
	}

	targetSkillRoot := TargetSkillRoot(to, homeDir)
	targetMCPPath := TargetMCPConfigPath(to, homeDir)
	srcMCPPath := TargetMCPConfigPath(from, homeDir)

	srcSkills := discoverHarnessSkills(from, homeDir)
	dstSkills := discoverHarnessSkills(to, homeDir)
	dstSkillSet := make(map[string]bool, len(dstSkills))
	for _, ds := range dstSkills {
		dstSkillSet[strings.ToLower(ds.DirName)] = true
		dstSkillSet[strings.ToLower(ds.Name)] = true
	}

	skillPreviews := make([]SkillPreview, 0, len(srcSkills))
	for _, sk := range srcSkills {
		tPath := filepath.Join(targetSkillRoot, sk.DirName)
		exists := dstSkillSet[strings.ToLower(sk.DirName)] || dstSkillSet[strings.ToLower(sk.Name)]
		if !exists {
			if _, serr := os.Stat(tPath); serr == nil {
				exists = true
			}
		}
		skillPreviews = append(skillPreviews, SkillPreview{
			Name:           sk.Name,
			DirName:        sk.DirName,
			Summary:        sk.Summary,
			SourcePath:     sk.DirPath,
			TargetPath:     tPath,
			ExistsInTarget: exists,
		})
	}

	srcMCPs, mcpErr := readRawMCPs(from, homeDir)
	if mcpErr != nil {
		// Keep Skill preview usable even if source MCP config has comments or minor JSON syntax issues.
		srcMCPs = map[string]rawMCPEntry{}
	}
	dstMCPs, _ := readRawMCPs(to, homeDir)
	dstMCPSet := make(map[string]bool, len(dstMCPs))
	for k := range dstMCPs {
		dstMCPSet[strings.ToLower(k)] = true
	}

	mcpNames := make([]string, 0, len(srcMCPs))
	for name := range srcMCPs {
		if isProtectedMCPName(name) {
			continue
		}
		mcpNames = append(mcpNames, name)
	}
	sort.Strings(mcpNames)

	mcpPreviews := make([]MCPPreview, 0, len(mcpNames))
	for _, name := range mcpNames {
		entry := srcMCPs[name]
		transport := "stdio"
		summary := ""
		if strings.TrimSpace(entry.URL) != "" {
			transport = "http"
			summary = redact.ScrubText(entry.URL, nil)
		} else if strings.TrimSpace(entry.Command) != "" {
			cmdClean := redact.ScrubText(entry.Command, nil)
			summary = redact.ScrubText(strings.TrimSpace(cmdClean+" "+strings.Join(redact.ScrubArgs(entry.Args, nil), " ")), nil)
		}
		var envKeys []string
		hasSecrets := false
		for k, v := range entry.Env {
			envKeys = append(envKeys, k)
			if strings.TrimSpace(v) != "" && !isPlaceholderValue(v) {
				hasSecrets = true
			}
		}
		for k, v := range entry.Headers {
			envKeys = append(envKeys, "HEADER:"+k)
			if strings.TrimSpace(v) != "" && !isPlaceholderValue(v) {
				hasSecrets = true
			}
		}
		sort.Strings(envKeys)
		mcpPreviews = append(mcpPreviews, MCPPreview{
			Name:           name,
			Transport:      transport,
			Summary:        summary,
			EnvKeys:        envKeys,
			HasSecrets:     hasSecrets,
			Disabled:       entry.Disabled,
			SourceConfig:   srcMCPPath,
			TargetConfig:   targetMCPPath,
			ExistsInTarget: dstMCPSet[strings.ToLower(name)],
		})
	}

	return PreviewResult{
		FromHarness:  from,
		ToHarness:    to,
		TargetSkills: targetSkillRoot,
		TargetMCP:    targetMCPPath,
		Skills:       skillPreviews,
		MCPs:         mcpPreviews,
	}, nil
}

// Apply executes cross-harness Skill direct-copy and/or MCP in-memory config translation.
func Apply(req Request) (Result, error) {
	from, err := NormalizeHarness(req.FromHarness)
	if err != nil {
		return Result{}, err
	}
	to, err := NormalizeHarness(req.ToHarness)
	if err != nil {
		return Result{}, err
	}
	if from == to {
		return Result{}, fmt.Errorf("源客户端与目标客户端不能相同（%s）", HarnessLabel(from))
	}
	homeDir, err := resolveHome(req.HomeDir)
	if err != nil {
		return Result{}, err
	}

	res := Result{
		FromHarness:  from,
		ToHarness:    to,
		DryRun:       req.DryRun,
		StripSecrets: req.StripSecrets,
		Items:        []ItemOutcome{},
	}

	// 1. Skills direct copy
	if req.AllSkills || len(req.SkillNames) > 0 {
		srcSkills := discoverHarnessSkills(from, homeDir)
		byKey := make(map[string]discoveredSkill, len(srcSkills)*2)
		for _, sk := range srcSkills {
			byKey[strings.ToLower(sk.DirName)] = sk
			byKey[strings.ToLower(sk.Name)] = sk
		}

		var chosen []discoveredSkill
		if req.AllSkills {
			chosen = srcSkills
		} else {
			added := make(map[string]bool)
			for _, rawName := range req.SkillNames {
				key := strings.ToLower(strings.TrimSpace(rawName))
				if key == "" {
					continue
				}
				if isProtectedSkillName(key) {
					res.Items = append(res.Items, ItemOutcome{
						Kind:   "skill",
						Name:   rawName,
						Status: "skipped",
						Detail: "KitAtlas 自身技能由各端接入管理独立维护，已跳过",
					})
					res.Skipped++
					continue
				}
				sk, ok := byKey[key]
				if !ok {
					res.Items = append(res.Items, ItemOutcome{
						Kind:   "skill",
						Name:   rawName,
						Status: "failed",
						Detail: fmt.Sprintf("在 %s 中未找到该 Skill", HarnessLabel(from)),
					})
					res.Failed++
					continue
				}
				if added[strings.ToLower(sk.DirName)] {
					continue
				}
				added[strings.ToLower(sk.DirName)] = true
				chosen = append(chosen, sk)
			}
		}

		targetRoot := TargetSkillRoot(to, homeDir)
		for _, sk := range chosen {
			outcome := copySkillDir(sk, targetRoot, req.StoreHome, req.Overwrite, req.DryRun)
			res.Items = append(res.Items, outcome)
			switch outcome.Status {
			case "synced":
				res.Synced++
			case "skipped":
				res.Skipped++
			default:
				res.Failed++
			}
		}
	}

	// 2. MCP in-memory config translation
	if req.AllMCPs || len(req.MCPNames) > 0 {
		srcMCPs, rerr := readRawMCPs(from, homeDir)
		if rerr != nil {
			return res, fmt.Errorf("读取源端 %s MCP 配置失败: %w", HarnessLabel(from), rerr)
		}
		srcKeyMap := make(map[string]string, len(srcMCPs))
		for k := range srcMCPs {
			srcKeyMap[strings.ToLower(k)] = k
		}

		var selectedNames []string
		if req.AllMCPs {
			for k := range srcMCPs {
				if !isProtectedMCPName(k) {
					selectedNames = append(selectedNames, k)
				}
			}
			sort.Strings(selectedNames)
		} else {
			seen := make(map[string]bool)
			for _, rawName := range req.MCPNames {
				trimmed := strings.TrimSpace(rawName)
				if trimmed == "" {
					continue
				}
				if isProtectedMCPName(trimmed) {
					res.Items = append(res.Items, ItemOutcome{
						Kind:   "mcp",
						Name:   trimmed,
						Status: "skipped",
						Detail: "KitAtlas 自身 MCP 服务受保护，不支持跨端复制",
					})
					res.Skipped++
					continue
				}
				actual, ok := srcKeyMap[strings.ToLower(trimmed)]
				if !ok {
					res.Items = append(res.Items, ItemOutcome{
						Kind:   "mcp",
						Name:   trimmed,
						Status: "failed",
						Detail: fmt.Sprintf("在 %s 全局配置中未找到该 MCP", HarnessLabel(from)),
					})
					res.Failed++
					continue
				}
				if seen[strings.ToLower(actual)] {
					continue
				}
				seen[strings.ToLower(actual)] = true
				selectedNames = append(selectedNames, actual)
			}
		}

		for _, name := range selectedNames {
			entry := srcMCPs[name]
			outcome := writeRawMCP(to, homeDir, name, entry, req.Overwrite, req.StripSecrets, req.DryRun)
			res.Items = append(res.Items, outcome)
			switch outcome.Status {
			case "synced":
				res.Synced++
			case "skipped":
				res.Skipped++
			default:
				res.Failed++
			}
		}
	}

	return res, nil
}

// WritePlaceholderMCP writes a zero-secret MCP skeleton (with placeholder env/header values) into a harness config.
// Used by cross-device bundle apply so secrets never travel across machines.
func WritePlaceholderMCP(targetHarness, homeDir, storeHome string, spec PlaceholderMCPSpec, overwrite, dryRun bool) (ItemOutcome, error) {
	to, err := NormalizeHarness(targetHarness)
	if err != nil {
		return ItemOutcome{}, err
	}
	if isProtectedMCPName(spec.Name) {
		return ItemOutcome{
			Kind:   "mcp",
			Name:   spec.Name,
			Status: "skipped",
			Detail: "KitAtlas 自身 MCP 服务受保护，已跳过",
		}, nil
	}
	home, err := resolveHome(homeDir)
	if err != nil {
		return ItemOutcome{}, err
	}
	entry := rawMCPEntry{
		Command: strings.TrimSpace(spec.Command),
		Args:    append([]string(nil), spec.Args...),
		URL:     strings.TrimSpace(spec.URL),
		Env:     make(map[string]string),
		Headers: make(map[string]string),
	}
	for _, k := range spec.EnvKeys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if strings.HasPrefix(k, "HEADER:") {
			hk := strings.TrimSpace(strings.TrimPrefix(k, "HEADER:"))
			if hk != "" {
				entry.Headers[hk] = placeholderForKey(hk)
			}
			continue
		}
		entry.Env[k] = placeholderForKey(k)
	}
	for _, hk := range spec.HeaderKeys {
		hk = strings.TrimSpace(hk)
		if hk != "" {
			entry.Headers[hk] = placeholderForKey(hk)
		}
	}
	return writeRawMCP(to, home, spec.Name, entry, overwrite, true, dryRun), nil
}

func copySkillDir(sk discoveredSkill, targetRoot, storeHome string, overwrite, dryRun bool) ItemOutcome {
	targetDir := filepath.Join(targetRoot, sk.DirName)
	if !isPathWithin(targetDir, targetRoot) {
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", Detail: "目标路径校验未通过"}
	}

	_, statErr := os.Stat(targetDir)
	exists := statErr == nil
	if exists && !overwrite {
		return ItemOutcome{
			Kind:       "skill",
			Name:       sk.Name,
			Status:     "skipped",
			TargetPath: targetDir,
			Detail:     "目标客户端已存在同名 Skill（勾选覆盖可替换）",
		}
	}
	if dryRun {
		detail := "预计直接拷贝完整目录"
		if exists {
			detail = "预计先备份原目录再覆盖拷贝"
		}
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "synced", TargetPath: targetDir, Detail: detail}
	}

	// Stage exclusively under $KITATLAS_HOME/tmp/ so scanned skill roots never see partial/temp directories.
	stageBase := filepath.Join(os.TempDir(), "kitatlas-sync")
	if strings.TrimSpace(storeHome) != "" {
		stageBase = filepath.Join(storeHome, "tmp")
	}
	if err := os.MkdirAll(stageBase, 0o755); err != nil {
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: fmt.Sprintf("创建暂存目录失败: %v", err)}
	}
	stageDir, err := os.MkdirTemp(stageBase, "sync-skill-*")
	if err != nil {
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: fmt.Sprintf("创建暂存目录失败: %v", err)}
	}
	defer os.RemoveAll(stageDir)

	filesCopied, bytesCopied, err := copyDirFiltered(sk.DirPath, stageDir)
	if err != nil {
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: fmt.Sprintf("拷贝暂存失败: %v", err)}
	}
	if _, err := os.Stat(filepath.Join(stageDir, "SKILL.md")); err != nil {
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: "暂存校验失败：缺少 SKILL.md"}
	}

	if err := os.MkdirAll(targetRoot, 0o755); err != nil {
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: fmt.Sprintf("创建目标目录失败: %v", err)}
	}

	backupPath := ""
	if exists {
		backupBase := filepath.Join(os.TempDir(), "kitatlas-sync-backups")
		if strings.TrimSpace(storeHome) != "" {
			backupBase = filepath.Join(storeHome, "backups", "sync")
		}
		if err := os.MkdirAll(backupBase, 0o755); err != nil {
			return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: fmt.Sprintf("创建备份目录失败: %v", err)}
		}
		bakDir, berr := os.MkdirTemp(backupBase, fmt.Sprintf("skill-%s-%s-*", sk.DirName, time.Now().UTC().Format("20060102-150405")))
		if berr != nil {
			return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: fmt.Sprintf("创建备份目录失败: %v", berr)}
		}
		backupPath = bakDir
		if _, _, err := copyDirFiltered(targetDir, backupPath); err != nil {
			return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, Detail: fmt.Sprintf("备份原 Skill 失败: %v", err)}
		}
		if err := os.RemoveAll(targetDir); err != nil {
			return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, BackupPath: backupPath, Detail: fmt.Sprintf("清理旧目录失败: %v", err)}
		}
	}

	if err := commitDirCrossVolume(stageDir, targetDir); err != nil {
		// Rollback from backup if overwrite failed midway.
		_ = os.RemoveAll(targetDir)
		if backupPath != "" {
			_, _, _ = copyDirFiltered(backupPath, targetDir)
		}
		return ItemOutcome{Kind: "skill", Name: sk.Name, Status: "failed", TargetPath: targetDir, BackupPath: backupPath, Detail: fmt.Sprintf("写入目标目录失败: %v", err)}
	}

	return ItemOutcome{
		Kind:       "skill",
		Name:       sk.Name,
		Status:     "synced",
		TargetPath: targetDir,
		BackupPath: backupPath,
		Detail:     fmt.Sprintf("已拷贝 %d 个文件（%s）", filesCopied, formatBytesCompact(bytesCopied)),
	}
}

// commitDirCrossVolume tries atomic rename first, falling back to clean filtered copy across drives (e.g. D: -> C: on Windows).
func commitDirCrossVolume(srcStage, targetDir string) error {
	if err := os.Rename(srcStage, targetDir); err == nil {
		return nil
	}
	_, _, err := copyDirFiltered(srcStage, targetDir)
	return err
}

func copyDirFiltered(srcRoot, dstRoot string) (int, int64, error) {
	if err := os.MkdirAll(dstRoot, 0o755); err != nil {
		return 0, 0, err
	}
	var fileCount int
	var totalBytes int64

	err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		name := d.Name()
		// Skip VCS metadata, OS junk, temp/backup artifacts, and symlinks (prevents cycles & directory escape).
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if name == ".git" || name == "__pycache__" || name == "node_modules" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dstRoot, rel), 0o755)
		}
		low := strings.ToLower(name)
		if low == ".ds_store" || low == "thumbs.db" || strings.HasSuffix(low, ".tmp") || strings.HasSuffix(low, ".bak") {
			return nil
		}

		fileCount++
		if fileCount > maxSkillFiles {
			return fmt.Errorf("Skill 文件数量超过安全上限（%d）", maxSkillFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		totalBytes += info.Size()
		if totalBytes > maxSkillBytes {
			return fmt.Errorf("Skill 体积超过安全上限（50 MB）")
		}

		dstPath := filepath.Join(dstRoot, rel)
		if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
			return err
		}
		return copySingleFile(path, dstPath, info.Mode().Perm())
	})
	return fileCount, totalBytes, err
}

func copySingleFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	mode := (perm & 0o777) | 0o600
	if perm&0o111 != 0 {
		mode |= 0o111
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func readRawMCPs(harness, homeDir string) (map[string]rawMCPEntry, error) {
	cfgPath := TargetMCPConfigPath(harness, homeDir)
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]rawMCPEntry{}, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]rawMCPEntry{}, nil
	}
	if harness == "codex" {
		return parseCodexRawMCPs(data)
	}
	return parseJSONRawMCPs(data)
}

func parseJSONRawMCPs(data []byte) (map[string]rawMCPEntry, error) {
	var root struct {
		MCPServers map[string]struct {
			Command     string         `json:"command"`
			Args        []string       `json:"args"`
			URL         string         `json:"url"`
			ServerURL   string         `json:"serverUrl"`
			Env         map[string]any `json:"env"`
			Headers     map[string]any `json:"headers"`
			HTTPHeaders map[string]any `json:"http_headers"`
			Disabled    bool           `json:"disabled"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("JSON 格式错误: %w", err)
	}
	out := make(map[string]rawMCPEntry, len(root.MCPServers))
	for name, srv := range root.MCPServers {
		urlStr := strings.TrimSpace(srv.URL)
		if urlStr == "" {
			urlStr = strings.TrimSpace(srv.ServerURL)
		}
		hdrs := toStringMap(srv.Headers)
		for k, v := range toStringMap(srv.HTTPHeaders) {
			if _, ok := hdrs[k]; !ok {
				hdrs[k] = v
			}
		}
		out[name] = rawMCPEntry{
			Command:  strings.TrimSpace(srv.Command),
			Args:     append([]string(nil), srv.Args...),
			URL:      urlStr,
			Env:      toStringMap(srv.Env),
			Headers:  hdrs,
			Disabled: srv.Disabled,
		}
	}
	return out, nil
}

func parseCodexRawMCPs(data []byte) (map[string]rawMCPEntry, error) {
	var root struct {
		MCPServers map[string]struct {
			Command     string         `toml:"command"`
			Args        []string       `toml:"args"`
			URL         string         `toml:"url"`
			Env         map[string]any `toml:"env"`
			HTTPHeaders map[string]any `toml:"http_headers"`
			Headers     map[string]any `toml:"headers"`
			Enabled     *bool          `toml:"enabled"`
		} `toml:"mcp_servers"`
	}
	if err := toml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("TOML 格式错误: %w", err)
	}
	out := make(map[string]rawMCPEntry, len(root.MCPServers))
	for name, srv := range root.MCPServers {
		hdrs := toStringMap(srv.HTTPHeaders)
		for k, v := range toStringMap(srv.Headers) {
			if _, ok := hdrs[k]; !ok {
				hdrs[k] = v
			}
		}
		disabled := srv.Enabled != nil && !*srv.Enabled
		out[name] = rawMCPEntry{
			Command:  strings.TrimSpace(srv.Command),
			Args:     append([]string(nil), srv.Args...),
			URL:      strings.TrimSpace(srv.URL),
			Env:      toStringMap(srv.Env),
			Headers:  hdrs,
			Disabled: disabled,
		}
	}
	return out, nil
}

func toStringMap(m map[string]any) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v == nil {
			out[k] = ""
			continue
		}
		out[k] = fmt.Sprint(v)
	}
	return out
}

func writeRawMCP(targetHarness, homeDir, name string, entry rawMCPEntry, overwrite, stripSecrets, dryRun bool) ItemOutcome {
	cfgPath := TargetMCPConfigPath(targetHarness, homeDir)
	existing, err := readRawMCPs(targetHarness, homeDir)
	if err != nil {
		return ItemOutcome{Kind: "mcp", Name: name, Status: "failed", TargetPath: cfgPath, Detail: fmt.Sprintf("读取目标配置失败: %v", err)}
	}
	existingKey := ""
	for k := range existing {
		if k == name || strings.EqualFold(k, name) {
			existingKey = k
			break
		}
	}
	if existingKey != "" && !overwrite {
		return ItemOutcome{
			Kind:       "mcp",
			Name:       name,
			Status:     "skipped",
			TargetPath: cfgPath,
			Detail:     "目标客户端已配置同名 MCP（勾选覆盖可替换）",
		}
	}
	if dryRun {
		modeNote := "内存直转"
		if stripSecrets {
			modeNote = "仅同步结构（密钥占位符）"
		}
		return ItemOutcome{
			Kind:       "mcp",
			Name:       name,
			Status:     "synced",
			TargetPath: cfgPath,
			Detail:     fmt.Sprintf("预计写入 %s（%s）", filepath.Base(cfgPath), modeNote),
		}
	}

	effective := entry
	if stripSecrets {
		effective.Command = redact.ScrubText(entry.Command, nil)
		effective.Env = stripMapValues(entry.Env)
		effective.Headers = stripMapValues(entry.Headers)
		effective.Args = redact.ScrubArgs(entry.Args, nil)
		if effective.URL != "" {
			effective.URL = redact.ScrubText(effective.URL, nil)
		}
	}

	origRaw, readErr := os.ReadFile(cfgPath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return ItemOutcome{Kind: "mcp", Name: name, Status: "failed", TargetPath: cfgPath, Detail: fmt.Sprintf("读取目标文件失败: %v", readErr)}
	}

	backupPath := ""
	if len(origRaw) > 0 {
		bak, berr := backupConfigFile(cfgPath, origRaw)
		if berr != nil {
			return ItemOutcome{Kind: "mcp", Name: name, Status: "failed", TargetPath: cfgPath, Detail: fmt.Sprintf("备份目标配置失败: %v", berr)}
		}
		backupPath = bak
	}

	targetName := name
	if existingKey != "" {
		targetName = existingKey
	}

	var updated []byte
	if targetHarness == "codex" {
		updated, err = upsertMCPInCodexTOML(origRaw, targetName, effective)
	} else {
		updated, err = upsertMCPInJSON(origRaw, targetHarness, targetName, effective)
	}
	if err != nil {
		return ItemOutcome{Kind: "mcp", Name: name, Status: "failed", TargetPath: cfgPath, BackupPath: backupPath, Detail: err.Error()}
	}

	if err := atomicWriteFile(cfgPath, updated); err != nil {
		return ItemOutcome{Kind: "mcp", Name: name, Status: "failed", TargetPath: cfgPath, BackupPath: backupPath, Detail: fmt.Sprintf("写入配置失败: %v", err)}
	}

	detail := fmt.Sprintf("已写入 %s（本机内存直转）", filepath.Base(cfgPath))
	if stripSecrets {
		detail = fmt.Sprintf("已写入 %s（仅结构，密钥已置为占位符）", filepath.Base(cfgPath))
	}
	return ItemOutcome{
		Kind:       "mcp",
		Name:       name,
		Status:     "synced",
		TargetPath: cfgPath,
		BackupPath: backupPath,
		Detail:     detail,
	}
}

func upsertMCPInJSON(orig []byte, targetHarness, name string, entry rawMCPEntry) ([]byte, error) {
	root := make(map[string]json.RawMessage)
	if len(bytes.TrimSpace(orig)) > 0 {
		if err := json.Unmarshal(orig, &root); err != nil {
			return nil, fmt.Errorf("目标 JSON 配置无法解析: %w", err)
		}
	}
	servers := make(map[string]json.RawMessage)
	if rawServers, ok := root["mcpServers"]; ok && len(bytes.TrimSpace(rawServers)) > 0 {
		if err := json.Unmarshal(rawServers, &servers); err != nil {
			return nil, fmt.Errorf("目标 mcpServers 字段不是有效对象: %w", err)
		}
	}

	obj := make(map[string]any)
	if entry.URL != "" {
		if targetHarness == "antigravity" {
			obj["serverUrl"] = entry.URL
		} else {
			obj["url"] = entry.URL
		}
		if len(entry.Headers) > 0 {
			obj["headers"] = entry.Headers
		}
	} else {
		obj["command"] = entry.Command
		if len(entry.Args) > 0 {
			obj["args"] = entry.Args
		}
		if len(entry.Env) > 0 {
			obj["env"] = entry.Env
		}
	}
	if entry.Disabled {
		obj["disabled"] = true
	}

	encObj, err := marshalJSONNoEscape(obj, false)
	if err != nil {
		return nil, err
	}
	servers[name] = encObj

	encServers, err := marshalJSONNoEscape(servers, false)
	if err != nil {
		return nil, err
	}
	root["mcpServers"] = encServers

	return marshalJSONNoEscape(root, true)
}

func marshalJSONNoEscape(v any, indent bool) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if !indent {
		return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
	}
	return buf.Bytes(), nil
}

func upsertMCPInCodexTOML(orig []byte, name string, entry rawMCPEntry) ([]byte, error) {
	cleaned := stripTOMLMCPServerSections(string(orig), name)
	block := renderCodexTOMLServer(name, entry)

	var combined string
	if strings.TrimSpace(cleaned) == "" {
		combined = block
	} else {
		combined = strings.TrimRight(cleaned, "\r\n") + "\n\n" + block
	}

	// Self-validate resulting TOML before touching disk.
	var check map[string]any
	if err := toml.Unmarshal([]byte(combined), &check); err != nil {
		return nil, fmt.Errorf("生成的 TOML 校验失败: %w", err)
	}
	return []byte(combined), nil
}

func stripTOMLMCPServerSections(text, serverName string) string {
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	out := make([]string, 0, len(lines))
	skipping := false
	inRootMCPServers := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if header, ok := parseTOMLTableHeader(trimmed); ok {
			parts := splitTOMLKeyPath(header)
			inRootMCPServers = len(parts) == 1 && parts[0] == "mcp_servers"
			if len(parts) >= 2 && parts[0] == "mcp_servers" && (parts[1] == serverName || strings.EqualFold(parts[1], serverName)) {
				skipping = true
				continue
			}
			skipping = false
		} else if strings.HasPrefix(trimmed, "[[") {
			skipping = false
			inRootMCPServers = false
		} else if inRootMCPServers && !strings.HasPrefix(trimmed, "#") && trimmed != "" {
			// Also strip inline-table declarations like `github = { command = ... }` under [mcp_servers].
			if eq := strings.IndexByte(trimmed, '='); eq > 0 {
				kParts := splitTOMLKeyPath(strings.TrimSpace(trimmed[:eq]))
				if len(kParts) == 1 && (kParts[0] == serverName || strings.EqualFold(kParts[0], serverName)) {
					continue
				}
			}
		}
		if !skipping {
			out = append(out, line)
		}
	}
	res := strings.TrimRight(strings.Join(out, "\n"), "\n")
	if res == "" {
		return ""
	}
	return res + "\n"
}

// parseTOMLTableHeader extracts the header inside `[...]` safely even when quoted keys contain `]`.
func parseTOMLTableHeader(trimmed string) (string, bool) {
	if !strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "[[") {
		return "", false
	}
	inQuote := byte(0)
	escaped := false
	for i := 1; i < len(trimmed); i++ {
		ch := trimmed[i]
		if escaped {
			escaped = false
			continue
		}
		if inQuote != 0 {
			if ch == '\\' && inQuote == '"' {
				escaped = true
			} else if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == ']' {
			return strings.TrimSpace(trimmed[1:i]), true
		}
	}
	return "", false
}

func renderCodexTOMLServer(name string, entry rawMCPEntry) string {
	var b strings.Builder
	qName := formatTOMLKey(name)
	fmt.Fprintf(&b, "[mcp_servers.%s]\n", qName)
	if entry.URL != "" {
		fmt.Fprintf(&b, "url = %s\n", formatTOMLString(entry.URL))
	} else {
		fmt.Fprintf(&b, "command = %s\n", formatTOMLString(entry.Command))
		if len(entry.Args) > 0 {
			quotedArgs := make([]string, 0, len(entry.Args))
			for _, arg := range entry.Args {
				quotedArgs = append(quotedArgs, formatTOMLString(arg))
			}
			fmt.Fprintf(&b, "args = [%s]\n", strings.Join(quotedArgs, ", "))
		}
	}
	if entry.Disabled {
		b.WriteString("enabled = false\n")
	}
	if len(entry.Env) > 0 {
		fmt.Fprintf(&b, "\n[mcp_servers.%s.env]\n", qName)
		keys := sortedMapKeys(entry.Env)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s = %s\n", formatTOMLKey(k), formatTOMLString(entry.Env[k]))
		}
	}
	if len(entry.Headers) > 0 {
		fmt.Fprintf(&b, "\n[mcp_servers.%s.http_headers]\n", qName)
		keys := sortedMapKeys(entry.Headers)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s = %s\n", formatTOMLKey(k), formatTOMLString(entry.Headers[k]))
		}
	}
	return b.String()
}

// formatTOMLString escapes strings strictly per TOML 1.0 basic string rules (avoiding Go strconv.Quote's invalid \a/\v/\xNN).
func formatTOMLString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func formatTOMLKey(k string) string {
	if k == "" {
		return `""`
	}
	for _, r := range k {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
			return formatTOMLString(k)
		}
	}
	return k
}

func splitTOMLKeyPath(header string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := byte(0)
	wasQuoted := false
	escaped := false
	flush := func() {
		s := cur.String()
		if !wasQuoted {
			s = strings.TrimSpace(s)
		}
		if s != "" || wasQuoted {
			parts = append(parts, s)
		}
		cur.Reset()
		wasQuoted = false
	}
	for i := 0; i < len(header); i++ {
		ch := header[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if inQuote != 0 {
			if ch == '\\' && inQuote == '"' {
				escaped = true
				continue
			}
			if ch == inQuote {
				inQuote = 0
				continue
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			wasQuoted = true
			continue
		}
		if ch == '.' {
			flush()
			continue
		}
		cur.WriteByte(ch)
	}
	flush()
	return parts
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func stripMapValues(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k := range m {
		out[k] = placeholderForKey(k)
	}
	return out
}

func placeholderForKey(key string) string {
	clean := strings.ToUpper(strings.TrimSpace(key))
	clean = strings.NewReplacer("-", "_", " ", "_", ".", "_").Replace(clean)
	if clean == "" {
		clean = "SECRET"
	}
	return "<SET_" + clean + ">"
}

func isPlaceholderValue(v string) bool {
	s := strings.TrimSpace(v)
	return (strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">")) ||
		strings.HasPrefix(s, "${") ||
		strings.Contains(strings.ToUpper(s), "REDACTED") ||
		strings.Contains(strings.ToUpper(s), "YOUR_")
}

func backupConfigFile(cfgPath string, orig []byte) (string, error) {
	// Keep native client config backups strictly adjacent to the client's own config file (0o600),
	// never inside $KITATLAS_HOME, so KitAtlas storage never persists any local MCP secrets.
	bakAdjacent := cfgPath + ".kitatlas.bak"
	if _, err := os.Stat(bakAdjacent); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := atomicWriteFile(bakAdjacent, orig); err != nil {
			return "", err
		}
	}
	return bakAdjacent, nil
}

func atomicWriteFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".kitatlas-sync-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		// Windows fallback when destination already exists.
		if werr := os.WriteFile(path, data, 0o600); werr != nil {
			_ = os.Remove(tmpPath)
			return werr
		}
		_ = os.Remove(tmpPath)
	}
	return nil
}

func formatBytesCompact(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}
