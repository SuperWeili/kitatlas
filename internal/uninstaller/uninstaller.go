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
	"strings"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
)

// ActionKind identifies the deterministic, non-shell-injected uninstall operation.
type ActionKind string

const (
	ActionTrashDir            ActionKind = "trash_dir"
	ActionTrashFile           ActionKind = "trash_file"
	ActionRemoveMCP           ActionKind = "remove_mcp"
	ActionPkgManager          ActionKind = "pkg_manager"
	ActionOfficialUninstaller ActionKind = "official_uninstaller"
	ActionUnsupported         ActionKind = "unsupported"
)

// CleanupCategory groups individual uninstall checklist steps.
type CleanupCategory string

const (
	CatProcess     CleanupCategory = "process"
	CatPkgManager  CleanupCategory = "pkg_manager"
	CatUninstaller CleanupCategory = "uninstaller"
	CatFiles       CleanupCategory = "files"
	CatMCPConfig   CleanupCategory = "mcp_config"
	CatShortcut    CleanupCategory = "shortcut"
	CatAutostart   CleanupCategory = "autostart"
	CatEnv         CleanupCategory = "env"
	CatAppData     CleanupCategory = "appdata"
)

// CleanupItem represents one transparent, user-selectable cleanup step in a deep uninstall plan.
type CleanupItem struct {
	ID         string          `json:"id"`
	Category   CleanupCategory `json:"category"`
	Label      string          `json:"label"`
	LabelEN    string          `json:"label_en"`
	Detail     string          `json:"detail,omitempty"`
	TargetPath string          `json:"target_path,omitempty"`
	Command    []string        `json:"command,omitempty"`
	EnvName    string          `json:"env_name,omitempty"`
	EnvValue   string          `json:"env_value,omitempty"`
	PID        int             `json:"pid,omitempty"`
	Bytes      int64           `json:"bytes,omitempty"`
	Checked    bool            `json:"checked"`
	Reversible bool            `json:"reversible"`
}

// StepResult records the outcome of one executed CleanupItem.
type StepResult struct {
	ID       string          `json:"id"`
	Category CleanupCategory `json:"category"`
	Label    string          `json:"label"`
	OK       bool            `json:"ok"`
	Error    string          `json:"error,omitempty"`
}

// Options controls path resolution and dependency injection for testing.
type Options struct {
	HomeDir              string
	StoreHome            string
	TrashFn              func(string) error
	ExecFn               func(ctx context.Context, name string, args ...string) ([]byte, error)
	StopProcFn           func(ctx context.Context, root string, pids []int) ([]int, error)
	SkipOSInspect        bool
	SkipProcessProbe     bool
	QueryInstalledAppsFn func(context.Context) []sysprobe.InstalledAppEntry
}

// Plan describes the exact, transparent action(s) that will happen when the user confirms uninstall.
type Plan struct {
	AssetID       string        `json:"asset_id"`
	AssetName     string        `json:"asset_name"`
	CanUninstall  bool          `json:"can_uninstall"`
	Action        ActionKind    `json:"action"`
	Summary       string        `json:"summary"`
	SummaryEN     string        `json:"summary_en"`
	TargetPath    string        `json:"target_path,omitempty"`
	TotalBytes    int64         `json:"total_bytes,omitempty"`
	Command       []string      `json:"command,omitempty"`
	Reversible    bool          `json:"reversible"`
	Items         []CleanupItem `json:"items,omitempty"`
	EnvHint       []string      `json:"env_hint,omitempty"`
	BlockReason   string        `json:"block_reason,omitempty"`
	BlockReasonEN string        `json:"block_reason_en,omitempty"`
}

// Result reports the completed uninstall outcome.
type Result struct {
	AssetID       string       `json:"asset_id"`
	AssetName     string       `json:"asset_name"`
	Action        ActionKind   `json:"action"`
	TargetPath    string       `json:"target_path,omitempty"`
	BackupPath    string       `json:"backup_path,omitempty"`
	EnvBackupPath string       `json:"env_backup_path,omitempty"`
	Message       string       `json:"message"`
	MessageEN     string       `json:"message_en"`
	Output        string       `json:"output,omitempty"`
	EnvHint       []string     `json:"env_hint,omitempty"`
	Steps         []StepResult `json:"steps,omitempty"`
}

var validPkgNameRe = regexp.MustCompile(`^[A-Za-z0-9@._/\-]{1,120}$`)

// BuildPlan computes a fast, deterministic structural uninstall plan (zero OS-wide scans; safe for bulk state rendering).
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

// BuildDeepPlan enriches BuildPlan with real disk footprint, running processes, shortcuts, autostart,
// User PATH/Env entries, and optional AppData residuals for the interactive uninstall modal & CLI preview.
func BuildDeepPlan(ctx context.Context, a model.Asset, opts Options) Plan {
	plan := BuildPlan(a, opts)
	if !plan.CanUninstall {
		return plan
	}

	var items []CleanupItem
	switch plan.Action {
	case ActionTrashDir, ActionTrashFile:
		sz := sysprobe.DirSizeBytes(plan.TargetPath, 400*time.Millisecond)
		plan.TotalBytes = sz

		// Inspect OS footprint only for software/runtime/service directories (not single scripts or tiny skills).
		var osItems []CleanupItem
		if plan.Action == ActionTrashDir && (a.Kind == model.KindApp || a.Kind == model.KindRuntime || a.Kind == model.KindService) {
			osItems = inspectOSFootprint(ctx, a, plan.TargetPath, opts)
		}

		// Order: 1. Running processes -> 2. Official uninstaller -> 3. Root dir/file -> 4. Shortcuts/Autostart/Env/AppData.
		for _, it := range osItems {
			if it.Category == CatProcess || it.Category == CatUninstaller {
				items = append(items, it)
			}
		}

		label := "整目录移入系统回收站"
		labelEN := "Move entire folder to Recycle Bin / Trash"
		if plan.Action == ActionTrashFile {
			label = "文件移入系统回收站"
			labelEN = "Move file to Recycle Bin / Trash"
		}
		items = append(items, CleanupItem{
			ID:         "root",
			Category:   CatFiles,
			Label:      fmt.Sprintf("%s：%s", label, plan.TargetPath),
			LabelEN:    fmt.Sprintf("%s: %s", labelEN, plan.TargetPath),
			Detail:     plan.TargetPath,
			TargetPath: plan.TargetPath,
			Bytes:      sz,
			Checked:    true,
			Reversible: true,
		})

		for _, it := range osItems {
			if it.Category != CatProcess && it.Category != CatUninstaller {
				items = append(items, it)
			}
		}

	case ActionPkgManager:
		home := strings.TrimSpace(opts.HomeDir)
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		rootRes := sysprobe.ResolveInstallRoot(a, home, opts.StoreHome)
		if rootRes.Exists && !rootRes.IsProtected && rootRes.IsDir {
			plan.TotalBytes = sysprobe.DirSizeBytes(rootRes.Root, 300*time.Millisecond)
			for _, it := range inspectOSFootprint(ctx, a, rootRes.Root, opts) {
				if it.Category == CatProcess {
					items = append(items, it)
				}
			}
		}
		items = append(items, CleanupItem{
			ID:         "pkg_manager",
			Category:   CatPkgManager,
			Label:      plan.Summary,
			LabelEN:    plan.SummaryEN,
			Detail:     strings.Join(plan.Command, " "),
			Command:    plan.Command,
			Checked:    true,
			Reversible: false,
		})

	case ActionOfficialUninstaller:
		if len(plan.Command) > 0 {
			items = append(items, CleanupItem{
				ID:         "uninstaller:official",
				Category:   CatUninstaller,
				Label:      fmt.Sprintf("运行官方卸载程序：%s", a.Name),
				LabelEN:    fmt.Sprintf("Run official uninstaller: %s", a.Name),
				Detail:     strings.TrimSpace(a.Uninstall),
				TargetPath: plan.Command[0],
				Command:    plan.Command,
				Checked:    true,
				Reversible: false,
			})
		}

	case ActionRemoveMCP:
		items = append(items, CleanupItem{
			ID:         "mcp_config",
			Category:   CatMCPConfig,
			Label:      plan.Summary,
			LabelEN:    plan.SummaryEN,
			Detail:     plan.TargetPath,
			TargetPath: plan.TargetPath,
			Checked:    true,
			Reversible: true,
		})
	}

	plan.Items = items
	return plan
}

// Execute runs all default-checked items of the uninstall plan safely.
func Execute(ctx context.Context, a model.Asset, opts Options) (Result, error) {
	return ExecuteSelected(ctx, a, nil, opts)
}

// ExecuteSelected runs ONLY the server-verified CleanupItems matching selectedIDs (or all default-checked items if selectedIDs is empty).
func ExecuteSelected(ctx context.Context, a model.Asset, selectedIDs []string, opts Options) (Result, error) {
	plan := BuildDeepPlan(ctx, a, opts)
	return executePlan(ctx, a, plan, selectedIDs, opts)
}

func executePlan(ctx context.Context, a model.Asset, plan Plan, selectedIDs []string, opts Options) (Result, error) {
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
	stopProcFn := opts.StopProcFn
	if stopProcFn == nil {
		stopProcFn = sysprobe.StopProcessesInRoot
	}

	selectedSet := make(map[string]bool, len(selectedIDs))
	for _, id := range selectedIDs {
		selectedSet[strings.TrimSpace(id)] = true
	}
	isSelected := func(it CleanupItem) bool {
		if len(selectedIDs) == 0 {
			return it.Checked
		}
		return selectedSet[it.ID]
	}

	var chosen []CleanupItem
	for _, it := range plan.Items {
		if isSelected(it) {
			chosen = append(chosen, it)
		}
	}
	if len(chosen) == 0 {
		return Result{}, fmt.Errorf("no cleanup items selected")
	}

	res := Result{
		AssetID:    a.ID,
		AssetName:  a.Name,
		Action:     plan.Action,
		TargetPath: plan.TargetPath,
		EnvHint:    plan.EnvHint,
	}

	// Execute in strict safe order:
	// Phase 1: Stop processes inside installRoot
	var procPIDs []int
	var procItems []CleanupItem
	for _, it := range chosen {
		if it.Category == CatProcess && it.PID > 0 {
			procPIDs = append(procPIDs, it.PID)
			procItems = append(procItems, it)
		}
	}
	if len(procPIDs) > 0 {
		procRoot := plan.TargetPath
		if plan.Action == ActionPkgManager {
			home := strings.TrimSpace(opts.HomeDir)
			if home == "" {
				home, _ = os.UserHomeDir()
			}
			if rr := sysprobe.ResolveInstallRoot(a, home, opts.StoreHome); rr.Root != "" && !rr.IsProtected {
				procRoot = rr.Root
			}
		}
		_, err := stopProcFn(ctx, procRoot, procPIDs)
		for _, it := range procItems {
			sr := StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: err == nil}
			if err != nil {
				sr.Error = err.Error()
			}
			res.Steps = append(res.Steps, sr)
		}
	}

	// Phase 2: Package manager or official uninstaller
	for _, it := range chosen {
		if it.Category == CatPkgManager && len(it.Command) > 0 {
			tctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			out, err := execFn(tctx, it.Command[0], it.Command[1:]...)
			cancel()
			res.Output = strings.TrimSpace(string(out))
			sr := StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: err == nil}
			if err != nil {
				if res.Output != "" {
					sr.Error = fmt.Sprintf("%s failed: %s", it.Command[0], firstLine(res.Output))
				} else {
					sr.Error = fmt.Sprintf("%s failed: %v", it.Command[0], err)
				}
				res.Steps = append(res.Steps, sr)
				return res, errors.New(sr.Error)
			}
			res.Steps = append(res.Steps, sr)
		} else if it.Category == CatUninstaller && (len(it.Command) > 0 || it.TargetPath != "") {
			tctx, cancel := context.WithTimeout(ctx, 120*time.Second)
			var (
				out []byte
				err error
			)
			if len(it.Command) > 0 {
				out, err = execFn(tctx, it.Command[0], it.Command[1:]...)
			} else {
				out, err = execFn(tctx, it.TargetPath, "/SILENT")
			}
			cancel()
			res.Output = strings.TrimSpace(string(out))
			sr := StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: err == nil}
			if err != nil {
				sr.Error = err.Error()
				res.Steps = append(res.Steps, sr)
				if plan.Action == ActionOfficialUninstaller {
					return res, errors.New(sr.Error)
				}
			} else {
				res.Steps = append(res.Steps, sr)
			}
		}
	}

	// Phase 3: Remove autostart & shortcuts
	for _, it := range chosen {
		if it.Category == CatAutostart {
			err := removeAutostartEntry(ctx, it.EnvName)
			sr := StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: err == nil}
			if err != nil {
				sr.Error = err.Error()
			}
			res.Steps = append(res.Steps, sr)
		} else if it.Category == CatShortcut && it.TargetPath != "" {
			err := trashFn(it.TargetPath)
			sr := StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: err == nil}
			if err != nil {
				sr.Error = err.Error()
			}
			res.Steps = append(res.Steps, sr)
		}
	}

	// Phase 4: Clean User PATH / Env vars in one backed-up batch
	var envItems []CleanupItem
	for _, it := range chosen {
		if it.Category == CatEnv {
			envItems = append(envItems, it)
		}
	}
	if len(envItems) > 0 {
		bakPath, err := removeUserEnvItems(ctx, opts.StoreHome, envItems)
		res.EnvBackupPath = bakPath
		for _, it := range envItems {
			sr := StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: err == nil}
			if err != nil {
				sr.Error = err.Error()
			}
			res.Steps = append(res.Steps, sr)
		}
	}

	// Phase 5: MCP config removal OR Recycle Bin deletion of install root + selected AppData
	for _, it := range chosen {
		switch it.Category {
		case CatMCPConfig:
			bakPath, err := removeMCPServerEntry(it.TargetPath, a.Name)
			if err != nil {
				return res, err
			}
			res.BackupPath = bakPath
			res.Steps = append(res.Steps, StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: true})

		case CatFiles:
			// If an official uninstaller already deleted the root folder, treat as clean success.
			if _, serr := os.Stat(it.TargetPath); os.IsNotExist(serr) {
				res.Steps = append(res.Steps, StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: true})
				continue
			}
			if err := trashFn(it.TargetPath); err != nil {
				return res, err
			}
			sysprobe.InvalidateSizeCache(it.TargetPath)
			res.Steps = append(res.Steps, StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: true})

		case CatAppData:
			if _, serr := os.Stat(it.TargetPath); os.IsNotExist(serr) {
				res.Steps = append(res.Steps, StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: true})
				continue
			}
			err := trashFn(it.TargetPath)
			sr := StepResult{ID: it.ID, Category: it.Category, Label: it.Label, OK: err == nil}
			if err != nil {
				sr.Error = err.Error()
			} else {
				sysprobe.InvalidateSizeCache(it.TargetPath)
			}
			res.Steps = append(res.Steps, sr)
		}
	}

	// Compose concise human-friendly summary message.
	okSteps := 0
	for _, s := range res.Steps {
		if s.OK {
			okSteps++
		}
	}
	switch plan.Action {
	case ActionRemoveMCP:
		res.Message = fmt.Sprintf("已从配置中移除 MCP「%s」（已自动备份原配置）", a.Name)
		res.MessageEN = fmt.Sprintf("Removed MCP %q from config (backup saved)", a.Name)
	case ActionPkgManager:
		res.Message = fmt.Sprintf("已通过 %s 卸载 %s", plan.Command[0], a.Name)
		res.MessageEN = fmt.Sprintf("Uninstalled %s via %s", a.Name, plan.Command[0])
	case ActionOfficialUninstaller:
		res.Message = fmt.Sprintf("已运行官方卸载程序卸载 %s", a.Name)
		res.MessageEN = fmt.Sprintf("Ran official uninstaller for %s", a.Name)
	default:
		if okSteps > 1 {
			res.Message = fmt.Sprintf("已彻底卸载 %s（完成 %d 项清理，文件已移入回收站）", a.Name, okSteps)
			res.MessageEN = fmt.Sprintf("Cleanly uninstalled %s (%d cleanup steps completed)", a.Name, okSteps)
		} else {
			res.Message = fmt.Sprintf("已卸载 %s（已移入系统回收站）", a.Name)
			res.MessageEN = fmt.Sprintf("Uninstalled %s (moved to Trash / Recycle Bin)", a.Name)
		}
	}
	// Persist a zero-secret summary to history.json for transparent audit & 1-click env rollback.
	if strings.TrimSpace(opts.StoreHome) != "" && okSteps > 0 {
		rec := UninstallRecord{
			AssetID:       a.ID,
			AssetName:     a.Name,
			Kind:          a.Kind,
			TargetPath:    plan.TargetPath,
			EnvBackupPath: res.EnvBackupPath,
			RemovedAt:     model.NowRFC3339(),
		}
		okByID := make(map[string]bool, len(res.Steps))
		for _, s := range res.Steps {
			if s.OK {
				okByID[s.ID] = true
			}
		}
		for _, it := range chosen {
			if !okByID[it.ID] {
				continue
			}
			switch it.Category {
			case CatFiles, CatAppData, CatShortcut:
				if it.TargetPath != "" {
					rec.TrashedPaths = append(rec.TrashedPaths, it.TargetPath)
				}
				rec.ReclaimedBytes += it.Bytes
			case CatEnv:
				if strings.EqualFold(it.EnvName, "Path") && strings.TrimSpace(it.EnvValue) != "" {
					rec.RemovedPath = append(rec.RemovedPath, it.EnvValue)
				} else if strings.TrimSpace(it.EnvName) != "" {
					if rec.RemovedEnv == nil {
						rec.RemovedEnv = make(map[string]string)
					}
					rec.RemovedEnv[it.EnvName] = it.EnvValue
				}
			}
		}
		_ = AppendHistory(opts.StoreHome, rec)
	}

	return res, nil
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
	res := sysprobe.ResolveInstallRoot(a, home, storeHome)
	target := res.Root
	if !isUnderSegment(target, "skills") || res.IsProtected {
		p.BlockReason = "路径不在受管技能目录下，为安全起见已拦截"
		p.BlockReasonEN = "Path is outside a managed skills directory."
		return p
	}
	if !res.Exists {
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
	if !isUnderSegment(clean, "plugins") || sysprobe.IsProtectedPath(clean, home, storeHome) {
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

	res := sysprobe.ResolveInstallRoot(a, home, storeHome)
	if !res.Exists {
		p.BlockReason = "本地路径已不存在于磁盘"
		p.BlockReasonEN = "Path no longer exists on disk."
		return p
	}
	if res.IsProtected {
		if cmd, ok := resolveOfficialUninstaller(a); ok {
			p.CanUninstall = true
			p.Action = ActionOfficialUninstaller
			p.Command = cmd
			p.TargetPath = cmd[0]
			p.Reversible = false
			p.Summary = fmt.Sprintf("将运行官方卸载程序卸载 %s（受保护目录不会被直接删除）", a.Name)
			p.SummaryEN = fmt.Sprintf("Runs the official uninstaller for %s (protected directory is never trashed directly).", a.Name)
			return p
		}
		p.BlockReason = "系统受保护或共享工具目录，为防误删已拦截"
		p.BlockReasonEN = "Protected system or shared toolchain directory cannot be deleted."
		return p
	}

	p.CanUninstall = true
	p.TargetPath = res.Root
	p.Reversible = true
	if res.IsDir {
		p.Action = ActionTrashDir
		p.Summary = "将把该软件完整目录及关联项一并清理（文件移入系统回收站可还原）"
		p.SummaryEN = "Cleanly uninstalls this folder and detected leftovers (moved to Recycle Bin / Trash)."
	} else {
		p.Action = ActionTrashFile
		p.Summary = "将把该文件移入系统回收站（可随时在回收站还原）"
		p.SummaryEN = "Moves this file to the OS Trash / Recycle Bin (reversible)."
	}
	return p
}

func resolvePkgManagerUninstall(a model.Asset) ([]string, string) {
	method := strings.ToLower(strings.TrimSpace(a.InstallMethod))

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
	case "choco":
		return []string{"choco", "uninstall", pkg, "-y"}, "choco"
	case "brew":
		return []string{"brew", "uninstall", pkg}, "brew"
	case "npm-global":
		return []string{"npm", "uninstall", "-g", pkg}, "npm"
	case "pnpm-global":
		return []string{"pnpm", "remove", "-g", pkg}, "pnpm"
	case "bun-global":
		return []string{"bun", "remove", "-g", pkg}, "bun"
	case "cargo-install":
		return []string{"cargo", "uninstall", pkg}, "cargo"
	case "uv-tool":
		return []string{"uv", "tool", "uninstall", pkg}, "uv"
	case "pipx":
		return []string{"pipx", "uninstall", pkg}, "pipx"
	default:
		return nil, ""
	}
}

func resolveOfficialUninstaller(a model.Asset) ([]string, bool) {
	raw := strings.TrimSpace(a.Uninstall)
	if raw == "" {
		return nil, false
	}
	args, ok := sysprobe.ParseUninstallCommand(raw)
	if !ok || len(args) == 0 {
		return nil, false
	}
	exe := strings.TrimSpace(args[0])
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(exe, `\`, `/`)))
	if base == "msiexec.exe" {
		hasX := false
		for _, arg := range args[1:] {
			low := strings.ToLower(strings.TrimSpace(arg))
			if low == "/x" || strings.HasPrefix(low, "/x{") {
				hasX = true
				break
			}
		}
		if hasX && len(args) >= 2 {
			return args, true
		}
		return nil, false
	}
	switch base {
	case "cmd.exe", "powershell.exe", "pwsh.exe", "rundll32.exe", "explorer.exe", "reg.exe", "wscript.exe", "cscript.exe", "sh", "bash":
		return nil, false
	}
	if !filepath.IsAbs(exe) || !strings.EqualFold(filepath.Ext(exe), ".exe") {
		return nil, false
	}
	fi, err := os.Stat(exe)
	if err != nil || fi.IsDir() {
		return nil, false
	}
	return args, true
}

func extractPackageTarget(a model.Asset) string {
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

func isProtectedPath(target, homeDir, storeHome string) bool {
	return sysprobe.IsProtectedPath(target, homeDir, storeHome)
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
