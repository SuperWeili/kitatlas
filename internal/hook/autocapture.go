package hook

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
)

var queryInstalledAppsFn = sysprobe.QueryInstalledApps

// CaptureOutcome summarizes a silent PostToolUse auto-capture attempt.
type CaptureOutcome struct {
	AssetID  string
	Path     string
	Root     string
	Resolved bool
}

// TryAutoCapture deterministically resolves the installed binary/root on disk and silently persists
// a scrubbed asset into registry.json so the user never loses track of AI-installed software.
func TryAutoCapture(opts HandleOptions, det Detection) (CaptureOutcome, error) {
	if strings.TrimSpace(opts.StoreHome) == "" || det.Kind != EventInstall {
		return CaptureOutcome{}, nil
	}
	st, err := store.Open(opts.StoreHome)
	if err != nil {
		return CaptureOutcome{}, err
	}
	homeDir, _ := os.UserHomeDir()
	harness := strings.TrimSpace(opts.Harness)
	if harness == "" {
		harness = "ai"
	}

	name := deriveDisplayName(det)
	resolvedPath, resolvedRoot := resolveCapturedPath(det, homeDir)
	resolved := resolvedPath != ""
	uninstallHint := det.SuggestedUninstall

	// For Windows GUI/MSI/unresolved winget installs, query the Windows Uninstall Registry
	// to obtain the authoritative DisplayName, install path/root, and official UninstallString.
	resolvedFromReg := false
	if det.Method == "installer" || det.Method == "msi-install" || (!resolved && det.Method == "winget") {
		if entries := queryInstalledAppsFn(context.Background()); len(entries) > 0 {
			if matched, ok := sysprobe.MatchInstalledApp(entries, name, resolvedPath, resolvedRoot); ok {
				if matched.DisplayName != "" && (det.Method == "installer" || det.Method == "msi-install" || isGenericPkgSuffix(name)) {
					name = strings.TrimSpace(matched.DisplayName)
				}
				regExe, regRoot := sysprobe.ResolveRegistryPaths(matched)
				if resolvedPath == "" {
					if regExe != "" {
						resolvedPath = regExe
					} else if regRoot != "" {
						if exe := findMainExecutableInDir(regRoot, name); exe != "" {
							resolvedPath = exe
						} else {
							resolvedPath = regRoot
						}
					}
				}
				if resolvedRoot == "" && regRoot != "" {
					resolvedRoot = regRoot
					resolvedFromReg = true
				}
				if u := matched.PreferredUninstallString(); u != "" {
					uninstallHint = u
				}
				if resolvedPath != "" || resolvedRoot != "" {
					resolved = true
				}
			}
		}
	}

	if resolved && isGenericPkgSuffix(name) {
		base := strings.TrimSuffix(filepath.Base(resolvedPath), filepath.Ext(resolvedPath))
		if base != "" && !isGenericPkgSuffix(base) {
			name = base
		}
	}

	if resolvedRoot == "" && resolvedPath != "" {
		rr := sysprobe.ResolveInstallRoot(model.Asset{
			Name:        name,
			Kind:        model.KindApp,
			Path:        resolvedPath,
			InstallRoot: det.InstallRoot,
		}, homeDir, st.HomeDir)
		if rr.Root != "" && !rr.IsProtected {
			resolvedRoot = rr.Root
		}
	}
	if resolvedRoot == "" && det.InstallRoot != "" && !sysprobe.IsProtectedPath(det.InstallRoot, homeDir, st.HomeDir) && !sysprobe.IsSharedToolRoot(det.InstallRoot) {
		resolvedRoot = det.InstallRoot
	}
	if resolvedRoot != "" && ((sysprobe.IsProtectedPath(resolvedRoot, homeDir, st.HomeDir) && !(resolvedFromReg && isProgramFilesAppSubdir(resolvedRoot))) || sysprobe.IsSharedToolRoot(resolvedRoot)) {
		resolvedRoot = ""
	}

	if !resolved {
		// Never pollute registry.json with unverified bare-name drafts (e.g. path: "SetupHost")
		// that immediately render as broken missing-path entries. Let the Stop hook nudge enrichment.
		return CaptureOutcome{Resolved: false}, nil
	}

	assetPath := resolvedPath
	if assetPath == "" {
		assetPath = resolvedRoot
	}
	if assetPath == "" {
		return CaptureOutcome{Resolved: false}, nil
	}

	kind := model.KindApp
	id := model.MakeID("local", kind, name)
	usage := buildAutoUsage(det, name, resolvedPath)
	summary := "由 " + harness + " 通过 " + det.Method + " 自动记录"

	asset := model.Asset{
		ID:            id,
		Name:          name,
		Kind:          kind,
		Source:        "manual",
		Harness:       "local",
		Scope:         "global",
		Path:          assetPath,
		InstallRoot:   resolvedRoot,
		InstallCmd:    det.Command,
		InstalledAt:   model.NowRFC3339(),
		Enabled:       true,
		Summary:       summary,
		Usage:         usage,
		Uninstall:     uninstallHint,
		InstallMethod: det.Method,
		InstalledBy:   harness,
		Tags:          []string{det.Method, "auto-captured"},
	}
	redact.SanitizeAsset(&asset, nil)

	if err := st.UpsertManual(asset); err != nil {
		return CaptureOutcome{}, err
	}
	return CaptureOutcome{
		AssetID:  asset.ID,
		Path:     resolvedPath,
		Root:     resolvedRoot,
		Resolved: resolved,
	}, nil
}

// TryAutoRemove silently cleans matching registry entries when an uninstall command succeeds.
func TryAutoRemove(opts HandleOptions, det Detection) bool {
	if strings.TrimSpace(opts.StoreHome) == "" || det.Kind != EventUninstall {
		return false
	}
	st, err := store.Open(opts.StoreHome)
	if err != nil {
		return false
	}
	cands := candidateBinNames(det)
	cands = append([]string{det.Target, deriveDisplayName(det)}, cands...)
	for _, c := range cands {
		if strings.TrimSpace(c) == "" {
			continue
		}
		if _, removed, err := st.RemoveManual(c); err == nil && removed {
			return true
		}
	}
	return false
}

func isProgramFilesAppSubdir(p string) bool {
	sl := strings.TrimRight(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(p)), `\`, `/`), `/`)
	for _, pref := range []string{"c:/program files/", "c:/program files (x86)/"} {
		if strings.HasPrefix(sl, pref) && len(sl) > len(pref) {
			return true
		}
	}
	return false
}

func isGenericPkgSuffix(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "cli", "app", "tool", "bin", "core", "client", "desktop", "installer", "setup":
		return true
	default:
		return false
	}
}

func deriveDisplayName(det Detection) string {
	t := strings.TrimSpace(det.Target)
	if det.Method == "zip-extract" || det.Method == "direct-download" {
		base := filepath.Base(strings.ReplaceAll(t, `\`, `/`))
		base = strings.TrimSuffix(base, filepath.Ext(base))
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	t = stripPackageVersion(t)
	if strings.Contains(t, "/") {
		parts := strings.Split(strings.TrimRight(t, "/"), "/")
		last := parts[len(parts)-1]
		if last != "" {
			return last
		}
	}
	if strings.Contains(t, ".") && det.Method == "winget" {
		parts := strings.Split(t, ".")
		if last := parts[len(parts)-1]; last != "" {
			return last
		}
	}
	if t == "" {
		return det.Method
	}
	return t
}

func resolveCapturedPath(det Detection, homeDir string) (string, string) {
	// 1. Explicit resolved file (e.g. direct-download .exe)
	if p := strings.TrimSpace(det.ResolvedPath); p != "" {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return filepath.Clean(p), filepath.Dir(filepath.Clean(p))
		}
	}

	// 2. Explicit install root (e.g. Expand-Archive -DestinationPath D:\PhoneBox or winget --location)
	if root := strings.TrimSpace(det.InstallRoot); root != "" {
		cleanRoot := filepath.Clean(root)
		if fi, err := os.Stat(cleanRoot); err == nil {
			if !fi.IsDir() {
				return cleanRoot, filepath.Dir(cleanRoot)
			}
			if exe := findMainExecutableInDir(cleanRoot, deriveDisplayName(det)); exe != "" {
				return exe, cleanRoot
			}
			// Even if no .exe is inside (e.g. scripts/assets folder), an existing non-empty install root counts as resolved!
			if entries, rerr := os.ReadDir(cleanRoot); rerr == nil && len(entries) > 0 {
				return cleanRoot, cleanRoot
			}
		}
	}

	// 3. Candidate binary lookups in PATH & standard toolchain bin folders
	cands := candidateBinNames(det)
	for _, c := range cands {
		if lp, err := exec.LookPath(c); err == nil && lp != "" {
			return filepath.Clean(lp), ""
		}
	}

	// Probe common package-manager install directories directly (in case PATH hasn't reloaded in current shell).
	var probeDirs []string
	if gp := strings.TrimSpace(os.Getenv("GOPATH")); gp != "" {
		probeDirs = append(probeDirs, filepath.Join(gp, "bin"))
	}
	if homeDir != "" {
		probeDirs = append(probeDirs,
			filepath.Join(homeDir, "go", "bin"),
			filepath.Join(homeDir, ".cargo", "bin"),
			filepath.Join(homeDir, ".local", "bin"),
		)
		if det.Method == "scoop" && det.Target != "" {
			scoopDir := filepath.Join(homeDir, "scoop", "apps", strings.ToLower(det.Target), "current")
			if fi, err := os.Stat(scoopDir); err == nil && fi.IsDir() {
				if exe := findMainExecutableInDir(scoopDir, det.Target); exe != "" {
					return exe, scoopDir
				}
			}
		}
	}
	if nvmLink := strings.TrimSpace(os.Getenv("NVM_SYMLINK")); nvmLink != "" {
		probeDirs = append(probeDirs, nvmLink)
	}
	if runtime.GOOS != "windows" {
		probeDirs = append(probeDirs, "/opt/homebrew/bin", "/usr/local/bin")
	}

	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = []string{".exe", ".cmd", ".bat", ""}
	}
	for _, dir := range probeDirs {
		for _, c := range cands {
			for _, ext := range exts {
				cand := filepath.Join(dir, c+ext)
				if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
					return cand, ""
				}
			}
		}
	}
	// macOS Homebrew cask / GUI .app fallback (/Applications/<Name>.app and ~/Applications/<Name>.app).
	if runtime.GOOS == "darwin" {
		appDirs := []string{"/Applications"}
		if homeDir != "" {
			appDirs = append(appDirs, filepath.Join(homeDir, "Applications"))
		}
		for _, dir := range appDirs {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".app") {
					continue
				}
				stem := strings.ToLower(strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
				compactStem := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(stem)
				for _, c := range cands {
					compactC := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(c)
					if stem == c || compactStem == compactC {
						appPath := filepath.Join(dir, e.Name())
						return appPath, appPath
					}
				}
			}
		}
	}
	return "", ""
}

func candidateBinNames(det Detection) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(strings.ToLower(s))
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}

	t := stripPackageVersion(det.Target)
	// Known winget/npm aliases
	known := map[string]string{
		"github.cli":                "gh",
		"gyan.ffmpeg":               "ffmpeg",
		"git.git":                   "git",
		"jqlang.jq":                 "jq",
		"burntsushi.ripgrep.msvc":   "rg",
		"sharkdp.fd":                "fd",
		"@openai/codex":             "codex",
		"@anthropic-ai/claude-code": "claude",
	}
	if alias, ok := known[strings.ToLower(t)]; ok {
		add(alias)
	}
	add(deriveDisplayName(det))
	if strings.Contains(t, ".") && !strings.ContainsAny(t, `/\ `) {
		parts := strings.Split(t, ".")
		if last := parts[len(parts)-1]; last != "" {
			add(last)
		}
	}
	if !strings.ContainsAny(t, `/\ `) {
		add(t)
	}
	return out
}

func findMainExecutableInDir(root, hintName string) string {
	lowHint := strings.ToLower(strings.TrimSpace(hintName))
	var best string
	bestScore := -1

	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		depth := 0
		if rel != "." {
			depth = strings.Count(rel, string(filepath.Separator)) + 1
		}
		if d.IsDir() {
			if depth > 0 && strings.HasSuffix(strings.ToLower(d.Name()), ".app") {
				stem := strings.ToLower(strings.TrimSuffix(d.Name(), filepath.Ext(d.Name())))
				score := 12 - depth
				if lowHint != "" && (stem == lowHint || strings.Contains(stem, lowHint) || strings.Contains(lowHint, stem)) {
					score += 20
				}
				if score > bestScore {
					bestScore = score
					best = p
				}
				return filepath.SkipDir
			}
			if depth > 2 {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if runtime.GOOS == "windows" {
			if ext != ".exe" && ext != ".cmd" && ext != ".bat" {
				return nil
			}
		} else {
			if ext != "" && ext != ".sh" && ext != ".appimage" {
				return nil
			}
			if ext == "" {
				if fi, ierr := d.Info(); ierr != nil || fi.Mode()&0o111 == 0 {
					return nil
				}
			}
		}
		low := strings.ToLower(d.Name())
		if strings.HasPrefix(low, "unins") || strings.Contains(low, "uninstall") || strings.Contains(low, "crashpad") || strings.Contains(low, "vc_redist") {
			return nil
		}
		score := 10 - depth
		stem := strings.TrimSuffix(low, ext)
		if ext == ".exe" {
			score += 5
		}
		if lowHint != "" && (stem == lowHint || strings.Contains(stem, lowHint) || strings.Contains(lowHint, stem)) {
			score += 20
		}
		if score > bestScore {
			bestScore = score
			best = p
		}
		return nil
	})
	return best
}

func buildAutoUsage(det Detection, name, resolvedPath string) string {
	if resolvedPath != "" {
		base := filepath.Base(resolvedPath)
		ext := strings.ToLower(filepath.Ext(base))
		if ext == ".exe" || ext == ".cmd" || ext == ".bat" {
			if _, err := exec.LookPath(strings.TrimSuffix(base, ext)); err == nil {
				return strings.TrimSuffix(base, ext) + " --help"
			}
			if strings.ContainsAny(resolvedPath, " \t") {
				return `"` + resolvedPath + `"`
			}
			return resolvedPath
		}
	}
	if name != "" && !strings.ContainsAny(name, `/\ `) {
		return name + " --help"
	}
	return ""
}
