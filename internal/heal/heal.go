package heal

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
)

var reVersionSeg = regexp.MustCompile(`^([A-Za-z_-]*?)v?(\d+(?:\.\d+){1,4})(?:[._-][A-Za-z0-9._-]+)?$`)

// Options controls path drift detection (injectable hooks guarantee deterministic cross-OS tests).
type Options struct {
	HomeDir            string
	GOOS               string
	QueryWinAppsFn     func(ctx context.Context) []sysprobe.InstalledAppEntry
	LookPathFn         func(string) (string, error)
	AllowHostSystemApp *bool
}

// Candidate describes a verified replacement path for a drifted manual asset.
type Candidate struct {
	AssetID        string `json:"asset_id"`
	AssetName      string `json:"asset_name"`
	OldPath        string `json:"old_path"`
	NewPath        string `json:"new_path"`
	NewInstallRoot string `json:"new_install_root,omitempty"`
	NewUninstall   string `json:"new_uninstall,omitempty"`
	Strategy       string `json:"strategy"`   // "sibling_version" | "win_registry" | "macos_app" | "path_lookup"
	Confidence     string `json:"confidence"` // "high" | "medium"
	Reason         string `json:"reason"`
}

// FindCandidates locates verified replacement paths for manual assets whose recorded path no longer exists.
// Fast path: returns immediately with zero OS/disk/registry overhead when no manual asset is missing.
func FindCandidates(ctx context.Context, assets []model.Asset, opts Options) []Candidate {
	var stale []model.Asset
	for _, a := range assets {
		if a.Source != "manual" {
			continue
		}
		if strings.TrimSpace(a.Path) == "" || engine.PathReachable(a.Path) {
			continue
		}
		stale = append(stale, a)
	}
	if len(stale) == 0 {
		return nil
	}

	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	homeDir := strings.TrimSpace(opts.HomeDir)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	allowHost := isRealHostHome(homeDir)
	if opts.AllowHostSystemApp != nil {
		allowHost = *opts.AllowHostSystemApp
	}
	lookPathFn := opts.LookPathFn
	if lookPathFn == nil {
		lookPathFn = exec.LookPath
	}

	var winAppsLoaded bool
	var winApps []sysprobe.InstalledAppEntry
	getWinApps := func() []sysprobe.InstalledAppEntry {
		if !winAppsLoaded {
			winAppsLoaded = true
			if opts.QueryWinAppsFn != nil {
				winApps = opts.QueryWinAppsFn(ctx)
			} else if goos == "windows" && allowHost {
				winApps = sysprobe.QueryInstalledApps(ctx)
			}
		}
		return winApps
	}

	out := make([]Candidate, 0, len(stale))
	for _, a := range stale {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		// Level 1: Sibling version directory drift (e.g. 134.0.1.0 -> 135.0.1.0)
		if cand, ok := probeSiblingVersionPath(a); ok {
			out = append(out, cand)
			continue
		}
		// Level 2: Native OS install source (Windows Uninstall Registry / macOS Applications)
		if goos == "windows" {
			if cand, ok := probeWindowsRegistry(a, getWinApps()); ok {
				out = append(out, cand)
				continue
			}
		} else if goos == "darwin" {
			if cand, ok := probeMacOSApp(a, homeDir, allowHost); ok {
				out = append(out, cand)
				continue
			}
		}
		// Level 3: Executable PATH lookup (CLI tools moved to a new bin directory)
		if allowHost || opts.LookPathFn != nil {
			if cand, ok := probePATH(a, goos, homeDir, allowHost, lookPathFn); ok {
				out = append(out, cand)
				continue
			}
		}
	}
	return out
}

// Apply atomically updates the drifted manual asset's Path (and matched InstallRoot/Uninstall)
// after re-verifying the candidate path exists on disk.
func Apply(st *store.Store, assetID string, cand Candidate) (model.Asset, error) {
	if st == nil {
		return model.Asset{}, fmt.Errorf("store is required")
	}
	newPath := filepath.Clean(strings.TrimSpace(cand.NewPath))
	if newPath == "" || newPath == "." {
		return model.Asset{}, fmt.Errorf("候选新路径不能为空")
	}
	if _, err := os.Stat(newPath); err != nil {
		return model.Asset{}, fmt.Errorf("候选路径在磁盘上不存在: %s", newPath)
	}

	reg, err := st.LoadRegistry()
	if err != nil {
		return model.Asset{}, err
	}
	idx := -1
	for i := range reg {
		if reg[i].ID == assetID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return model.Asset{}, fmt.Errorf("未在手动档案中找到记录 %q", assetID)
	}

	updated := reg[idx]
	updated.Path = newPath
	if root := strings.TrimSpace(cand.NewInstallRoot); root != "" {
		if _, err := os.Stat(root); err == nil {
			updated.InstallRoot = filepath.Clean(root)
		}
	} else if updated.InstallRoot != "" && !engine.PathReachable(updated.InstallRoot) {
		if fi, err := os.Stat(newPath); err == nil {
			if fi.IsDir() {
				updated.InstallRoot = newPath
			} else {
				updated.InstallRoot = filepath.Dir(newPath)
			}
		}
	}
	if uninst := strings.TrimSpace(cand.NewUninstall); uninst != "" {
		var extra []*regexp.Regexp
		if cfg, cerr := st.LoadConfig(); cerr == nil {
			extra, _ = redact.CompileExtra(cfg.ExtraRedactPatterns)
		}
		updated.Uninstall = redact.ScrubText(uninst, extra)
	}
	updated.UpdatedAt = model.NowRFC3339()

	reg[idx] = updated
	if err := st.SaveRegistry(reg); err != nil {
		return model.Asset{}, err
	}
	sysprobe.InvalidateSizeCache("")
	return updated, nil
}

type versionMatch struct {
	dirName    string
	nums       []int
	prerelease string
}

func probeSiblingVersionPath(a model.Asset) (Candidate, bool) {
	cleanOld := filepath.Clean(strings.TrimSpace(a.Path))
	if cleanOld == "" || cleanOld == "." {
		return Candidate{}, false
	}
	expectFile := hasExecutableExt(filepath.Base(cleanOld))

	// Walk upward from cleanOld looking for a directory segment shaped like a version (e.g., 134.0.1.0, v1.2.3, jdk-17.0.12).
	cur := cleanOld
	var relParts []string
	for depth := 0; depth < 6; depth++ {
		base := filepath.Base(cur)
		parent := filepath.Dir(cur)
		if parent == cur || base == "" || base == "." || base == string(filepath.Separator) {
			break
		}
		if prefix, oldNums, _, ok := parseVersionSegment(base); ok {
			// Check if parent exists on disk and inspect its immediate sibling directories.
			entries, err := os.ReadDir(parent)
			if err == nil && len(entries) > 0 {
				var matches []versionMatch
				for _, e := range entries {
					if !e.IsDir() || strings.EqualFold(e.Name(), base) {
						continue
					}
					p2, nums2, pre2, ok2 := parseVersionSegment(e.Name())
					if !ok2 || !strings.EqualFold(prefix, p2) {
						continue
					}
					matches = append(matches, versionMatch{dirName: e.Name(), nums: nums2, prerelease: pre2})
				}
				// Prefer highest version first (stable beats prerelease on equal numeric tuple).
				sort.Slice(matches, func(i, j int) bool {
					if cmp := compareVersionNums(matches[i].nums, matches[j].nums); cmp != 0 {
						return cmp > 0
					}
					if (matches[i].prerelease == "") != (matches[j].prerelease == "") {
						return matches[i].prerelease == ""
					}
					return matches[i].prerelease > matches[j].prerelease
				})
				for _, m := range matches {
					candParts := append([]string{parent, m.dirName}, relParts...)
					candPath := filepath.Join(candParts...)
					if fi, serr := os.Stat(candPath); serr == nil && (!expectFile || !fi.IsDir()) {
						newRoot := ""
						if strings.TrimSpace(a.InstallRoot) != "" {
							if strings.Contains(strings.ToLower(a.InstallRoot), strings.ToLower(base)) {
								replaced := replaceSegmentCaseInsensitive(filepath.Clean(a.InstallRoot), base, m.dirName)
								if _, rerr := os.Stat(replaced); rerr == nil {
									newRoot = replaced
								}
							}
						}
						if newRoot == "" && len(relParts) > 0 {
							newRoot = filepath.Join(parent, m.dirName)
						}
						verDir := "升级"
						if compareVersionNums(m.nums, oldNums) < 0 {
							verDir = "切换"
						}
						return Candidate{
							AssetID:        a.ID,
							AssetName:      a.Name,
							OldPath:        a.Path,
							NewPath:        candPath,
							NewInstallRoot: newRoot,
							Strategy:       "sibling_version",
							Confidence:     "high",
							Reason:         fmt.Sprintf("检测到同目录版本%s：%s → %s", verDir, base, m.dirName),
						}, true
					}
				}
			}
		}
		relParts = append([]string{base}, relParts...)
		cur = parent
	}
	return Candidate{}, false
}

func probeWindowsRegistry(a model.Asset, entries []sysprobe.InstalledAppEntry) (Candidate, bool) {
	if len(entries) == 0 {
		return Candidate{}, false
	}
	entry, ok := sysprobe.MatchInstalledApp(entries, a.Name, a.Path, a.InstallRoot)
	if !ok {
		return Candidate{}, false
	}
	oldBase := filepath.Base(filepath.Clean(a.Path))
	oldHasExe := strings.HasSuffix(strings.ToLower(oldBase), ".exe")

	// 1. Check InstallLocation (trim surrounding quotes, prefer matching leaf .exe, reject generic system dirs)
	if loc := strings.Trim(strings.TrimSpace(entry.InstallLocation), `"'`); loc != "" {
		cleanLoc := filepath.Clean(loc)
		if oldHasExe {
			exeCand := filepath.Join(cleanLoc, oldBase)
			if fi, err := os.Stat(exeCand); err == nil && !fi.IsDir() {
				return Candidate{
					AssetID:        a.ID,
					AssetName:      a.Name,
					OldPath:        a.Path,
					NewPath:        exeCand,
					NewInstallRoot: cleanLoc,
					NewUninstall:   entry.PreferredUninstallString(),
					Strategy:       "win_registry",
					Confidence:     "high",
					Reason:         fmt.Sprintf("匹配到系统已安装程序「%s」的新目录", entry.DisplayName),
				}, true
			}
		}
		if !isGenericInstallDir(cleanLoc) {
			if fi, err := os.Stat(cleanLoc); err == nil && fi.IsDir() {
				return Candidate{
					AssetID:        a.ID,
					AssetName:      a.Name,
					OldPath:        a.Path,
					NewPath:        cleanLoc,
					NewInstallRoot: cleanLoc,
					NewUninstall:   entry.PreferredUninstallString(),
					Strategy:       "win_registry",
					Confidence:     "medium",
					Reason:         fmt.Sprintf("匹配到系统已安装程序「%s」的安装目录", entry.DisplayName),
				}, true
			}
		}
	}

	// 2. Fallback: extract parent dir from UninstallString executable
	if args, ok := sysprobe.ParseUninstallCommand(entry.PreferredUninstallString()); ok && len(args) > 0 {
		uninstExe := filepath.Clean(args[0])
		if fi, err := os.Stat(uninstExe); err == nil && !fi.IsDir() {
			dir := filepath.Dir(uninstExe)
			if oldHasExe {
				exeCand := filepath.Join(dir, oldBase)
				if efi, eerr := os.Stat(exeCand); eerr == nil && !efi.IsDir() {
					return Candidate{
						AssetID:        a.ID,
						AssetName:      a.Name,
						OldPath:        a.Path,
						NewPath:        exeCand,
						NewInstallRoot: dir,
						NewUninstall:   entry.PreferredUninstallString(),
						Strategy:       "win_registry",
						Confidence:     "high",
						Reason:         fmt.Sprintf("从系统卸载信息定位到「%s」新版路径", entry.DisplayName),
					}, true
				}
			}
		}
	}
	return Candidate{}, false
}

func probeMacOSApp(a model.Asset, homeDir string, allowHost bool) (Candidate, bool) {
	roots := []string{filepath.Join(homeDir, "Applications")}
	if allowHost {
		roots = append(roots, "/Applications")
	}
	targetNorm := normalizeAppMatchKey(a.Name)
	oldBaseNorm := normalizeAppMatchKey(trimSuffixFold(filepath.Base(a.Path), ".app"))
	if targetNorm == "" && oldBaseNorm == "" {
		return Candidate{}, false
	}

	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".app") {
				continue
			}
			appKey := normalizeAppMatchKey(trimSuffixFold(e.Name(), ".app"))
			if appKey == "" {
				continue
			}
			if appKey == targetNorm || (oldBaseNorm != "" && appKey == oldBaseNorm) {
				full := filepath.Join(root, e.Name())
				return Candidate{
					AssetID:        a.ID,
					AssetName:      a.Name,
					OldPath:        a.Path,
					NewPath:        full,
					NewInstallRoot: full,
					Strategy:       "macos_app",
					Confidence:     "high",
					Reason:         fmt.Sprintf("在 %s 定位到 %s", root, e.Name()),
				}, true
			}
		}
	}
	return Candidate{}, false
}

func probePATH(a model.Asset, goos, homeDir string, allowHost bool, lookPathFn func(string) (string, error)) (Candidate, bool) {
	if lookPathFn == nil {
		return Candidate{}, false
	}
	var probes []string
	base := strings.TrimSpace(filepath.Base(filepath.Clean(a.Path)))
	if base != "" && base != "." && base != string(filepath.Separator) && !strings.Contains(base, " ") {
		probes = append(probes, base)
		if goos == "windows" {
			probes = append(probes, trimSuffixFold(base, ".exe"))
		}
	}
	if name := strings.TrimSpace(a.Name); name != "" && !strings.ContainsAny(name, " \t/\\") && len(name) <= 32 {
		probes = append(probes, strings.ToLower(name))
	}

	seen := make(map[string]bool)
	for _, p := range probes {
		key := strings.ToLower(p)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		found, err := lookPathFn(p)
		if err == nil && strings.TrimSpace(found) != "" && isWindowsAppsPythonStub(found) {
			if alt := findNonStubInPathWindows(p); alt != "" {
				found = alt
			} else {
				found = ""
			}
		}
		if (err != nil || strings.TrimSpace(found) == "") && allowHost && (goos == "darwin" || goos == "linux") {
			found = probePosixCommonBins(p, goos, homeDir)
		}
		if strings.TrimSpace(found) == "" {
			continue
		}
		cleanFound := filepath.Clean(found)
		if strings.EqualFold(cleanFound, filepath.Clean(a.Path)) {
			continue
		}
		if isWindowsAppsPythonStub(cleanFound) {
			continue
		}
		if fi, serr := os.Stat(cleanFound); serr != nil || fi.IsDir() {
			continue
		}
		return Candidate{
			AssetID:    a.ID,
			AssetName:  a.Name,
			OldPath:    a.Path,
			NewPath:    cleanFound,
			Strategy:   "path_lookup",
			Confidence: "medium",
			Reason:     fmt.Sprintf("在系统 PATH 中定位到可执行文件 %s", filepath.Base(cleanFound)),
		}, true
	}
	return Candidate{}, false
}

func parseVersionSegment(seg string) (string, []int, string, bool) {
	trimmed := strings.TrimSpace(seg)
	m := reVersionSeg.FindStringSubmatch(trimmed)
	if len(m) != 3 {
		return "", nil, "", false
	}
	parts := strings.Split(m[2], ".")
	nums := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return "", nil, "", false
		}
		nums = append(nums, n)
	}
	pre := ""
	if idx := strings.Index(trimmed, m[2]); idx >= 0 {
		pre = strings.TrimLeft(trimmed[idx+len(m[2]):], "._-")
	}
	return m[1], nums, pre, len(nums) >= 2
}

func compareVersionNums(a, b []int) int {
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	for i := 0; i < maxLen; i++ {
		av, bv := 0, 0
		if i < len(a) {
			av = a[i]
		}
		if i < len(b) {
			bv = b[i]
		}
		if av != bv {
			if av > bv {
				return 1
			}
			return -1
		}
	}
	return 0
}

func replaceSegmentCaseInsensitive(fullPath, oldSeg, newSeg string) string {
	sep := string(filepath.Separator)
	parts := strings.Split(fullPath, sep)
	for i := len(parts) - 1; i >= 0; i-- {
		if strings.EqualFold(parts[i], oldSeg) {
			parts[i] = newSeg
			break
		}
	}
	return strings.Join(parts, sep)
}

func normalizeAppMatchKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isWindowsAppsPythonStub(p string) bool {
	if !strings.Contains(strings.ToLower(filepath.ToSlash(p)), "/microsoft/windowsapps/") {
		return false
	}
	if !strings.HasPrefix(strings.ToLower(filepath.Base(p)), "python") {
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

func probePosixCommonBins(bin, goos, homeDir string) string {
	var dirs []string
	if goos == "darwin" {
		dirs = append(dirs, "/opt/homebrew/bin")
	}
	dirs = append(dirs, "/usr/local/bin")
	if homeDir != "" {
		dirs = append(dirs, filepath.Join(homeDir, ".local", "bin"), filepath.Join(homeDir, ".cargo", "bin"))
	}
	for _, d := range dirs {
		cand := filepath.Join(d, bin)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

func trimSuffixFold(s, suffix string) string {
	if len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix) {
		return s[:len(s)-len(suffix)]
	}
	return s
}

func hasExecutableExt(base string) bool {
	low := strings.ToLower(base)
	for _, ext := range []string{".exe", ".cmd", ".bat", ".sh", ".ps1"} {
		if strings.HasSuffix(low, ext) {
			return true
		}
	}
	return false
}

func isGenericInstallDir(dir string) bool {
	norm := strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Clean(dir)), "/"))
	switch norm {
	case "", ".", "/", "/applications", "/usr", "/usr/local", "/usr/bin", "/opt", "/opt/homebrew",
		"c:", "d:", "e:", "c:/program files", "c:/program files (x86)", "c:/windows", "c:/windows/system32":
		return true
	}
	return false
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
