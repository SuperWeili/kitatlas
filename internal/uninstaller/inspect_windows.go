//go:build windows

package uninstaller

import (
	"context"
	"encoding/json"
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

type winInspection struct {
	Shortcuts   []winShortcut `json:"shortcuts"`
	RunEntries  []winRunEntry `json:"run_entries"`
	PathEntries []string      `json:"path_entries"`
	EnvVars     []winEnvEntry `json:"env_vars"`
	AppDataDirs []string      `json:"appdata_dirs"`
	Uninstalls  []string      `json:"uninstalls"`
}

type winShortcut struct {
	LnkPath    string `json:"lnk_path"`
	TargetPath string `json:"target_path"`
}

type winRunEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type winEnvEntry struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

var reAppDataHint = regexp.MustCompile(`(?i)%(APPDATA|LOCALAPPDATA)%\\([A-Za-z0-9._\- ]+)`)

// inspectOSFootprint runs a single fast read-only Windows inspection for shortcuts, autostart, User PATH/Env, and AppData residuals.
func inspectOSFootprint(ctx context.Context, a model.Asset, installRoot string, opts Options) []CleanupItem {
	if strings.TrimSpace(installRoot) == "" {
		return nil
	}

	var items []CleanupItem
	// 1. Live processes strictly inside installRoot
	if opts.SkipProcessProbe {
		// skipped in synthetic unit tests
	} else {
		procs := sysprobe.MatchProcessesInRoot(sysprobe.ProbeProcesses(ctx), installRoot)
		for _, p := range procs {
			items = append(items, CleanupItem{
				ID:         fmt.Sprintf("proc:%d", p.PID),
				Category:   CatProcess,
				Label:      fmt.Sprintf("结束运行中进程：%s (PID %d)", p.Name, p.PID),
				LabelEN:    fmt.Sprintf("Stop running process: %s (PID %d)", p.Name, p.PID),
				Detail:     p.ExecutablePath,
				Bytes:      p.MemoryBytes,
				Checked:    true,
				Reversible: false,
				PID:        p.PID,
			})
		}
	}

	// 2. Check for official unins*.exe inside installRoot (shallow)
	foundLocalUninstaller := false
	if entries, err := os.ReadDir(installRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ln := strings.ToLower(e.Name())
			if (strings.HasPrefix(ln, "unins") || ln == "uninstall.exe") && strings.HasSuffix(ln, ".exe") {
				full := filepath.Join(installRoot, e.Name())
				items = append(items, CleanupItem{
					ID:         "uninstaller:" + ln,
					Category:   CatUninstaller,
					Label:      fmt.Sprintf("运行官方卸载程序：%s", e.Name()),
					LabelEN:    fmt.Sprintf("Run official uninstaller: %s", e.Name()),
					Detail:     full,
					TargetPath: full,
					Checked:    false,
					Reversible: false,
				})
				foundLocalUninstaller = true
				break
			}
		}
	}

	if opts.SkipOSInspect {
		return items
	}

	// 2b. Fallback: query Windows Uninstall Registry for GUI/MSI installers (e.g. Program Files apps or cross-drive cache roots)
	if !foundLocalUninstaller {
		queryFn := opts.QueryInstalledAppsFn
		if queryFn == nil {
			queryFn = sysprobe.QueryInstalledApps
		}
		if regEntries := queryFn(ctx); len(regEntries) > 0 {
			if matched, pathMatched, ok := sysprobe.MatchInstalledAppWithConfidence(regEntries, a.Name, a.Path, installRoot); ok {
				isPortable := strings.EqualFold(a.InstallMethod, "zip-extract") || strings.EqualFold(a.InstallMethod, "direct-download")
				if !isPortable || pathMatched {
					rawCmd := matched.PreferredUninstallString()
					if cmdArgs, ok := sysprobe.ParseUninstallCommand(rawCmd); ok && len(cmdArgs) > 0 {
						disp := strings.TrimSpace(matched.DisplayName)
						if ver := strings.TrimSpace(matched.DisplayVersion); ver != "" && !strings.Contains(disp, ver) {
							disp += " (" + ver + ")"
						}
						items = append(items, CleanupItem{
							ID:         "uninstaller:registry",
							Category:   CatUninstaller,
							Label:      fmt.Sprintf("运行官方卸载程序：%s", disp),
							LabelEN:    fmt.Sprintf("Run official uninstaller: %s", disp),
							Detail:     rawCmd,
							TargetPath: cmdArgs[0],
							Command:    cmdArgs,
							Checked:    pathMatched,
							Reversible: false,
						})
					}
				}
			}
		}
	}

	// 3. Single PowerShell inspection for Shortcuts, HKCU Run, User PATH & Env Vars
	qctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	escRoot := strings.ReplaceAll(filepath.Clean(installRoot), "'", "''")
	script := fmt.Sprintf(`
$ErrorActionPreference = 'SilentlyContinue'
$root = '%s'.TrimEnd('\').ToLowerInvariant()
function UnderRoot([string]$p) {
  if ([string]::IsNullOrWhiteSpace($p)) { return $false }
  $c = $p.Trim('"').Trim("'").TrimEnd('\').ToLowerInvariant()
  return ($c -eq $root) -or $c.StartsWith($root + '\')
}
$shortcuts = @()
$ws = New-Object -ComObject WScript.Shell
$scanDirs = @(
  [Environment]::GetFolderPath('Desktop'),
  [Environment]::GetFolderPath('CommonDesktopDirectory'),
  [Environment]::GetFolderPath('Programs'),
  [Environment]::GetFolderPath('Startup')
) | Where-Object { $_ -and (Test-Path -LiteralPath $_) } | Select-Object -Unique
foreach ($dir in $scanDirs) {
  Get-ChildItem -LiteralPath $dir -Filter '*.lnk' -Recurse -Depth 2 -File | ForEach-Object {
    try {
      $sc = $ws.CreateShortcut($_.FullName)
      if (UnderRoot $sc.TargetPath) {
        $shortcuts += [PSCustomObject]@{ lnk_path = $_.FullName; target_path = $sc.TargetPath }
      }
    } catch {}
  }
}
$runs = @()
$runKey = Get-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
if ($runKey) {
  foreach ($prop in $runKey.PSObject.Properties) {
    if ($prop.Name -like 'PS*') { continue }
    $val = [string]$prop.Value
    if ($val.ToLowerInvariant().Contains($root + '\') -or $val.ToLowerInvariant().Contains($root + '"') -or (UnderRoot $val)) {
      $runs += [PSCustomObject]@{ name = $prop.Name; value = $val }
    }
  }
}
$pathEntries = @()
$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($userPath) {
  foreach ($seg in ($userPath -split ';')) {
    $t = $seg.Trim()
    if ($t -and (UnderRoot $t)) { $pathEntries += $t }
  }
}
$envVars = @()
$uEnvs = [Environment]::GetEnvironmentVariables('User')
foreach ($k in $uEnvs.Keys) {
  if ($k -ieq 'Path') { continue }
  $v = [string]$uEnvs[$k]
  if (UnderRoot $v) {
    $envVars += [PSCustomObject]@{ name = [string]$k; value = $v }
  }
}
[PSCustomObject]@{
  shortcuts    = @($shortcuts)
  run_entries  = @($runs)
  path_entries = @($pathEntries)
  env_vars     = @($envVars)
} | ConvertTo-Json -Depth 4 -Compress
`, escRoot)

	raw, err := exec.CommandContext(qctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		var insp winInspection
		if jerr := json.Unmarshal(raw, &insp); jerr == nil {
			for i, sc := range insp.Shortcuts {
				if strings.TrimSpace(sc.LnkPath) == "" {
					continue
				}
				items = append(items, CleanupItem{
					ID:         fmt.Sprintf("shortcut:%d", i),
					Category:   CatShortcut,
					Label:      fmt.Sprintf("清理快捷方式：%s", filepath.Base(sc.LnkPath)),
					LabelEN:    fmt.Sprintf("Remove shortcut: %s", filepath.Base(sc.LnkPath)),
					Detail:     sc.LnkPath,
					TargetPath: sc.LnkPath,
					Checked:    true,
					Reversible: true,
				})
			}
			for i, re := range insp.RunEntries {
				items = append(items, CleanupItem{
					ID:         fmt.Sprintf("autostart:%d", i),
					Category:   CatAutostart,
					Label:      fmt.Sprintf("清理开机自启：HKCU\\...\\Run\\%s", re.Name),
					LabelEN:    fmt.Sprintf("Remove autostart: HKCU\\...\\Run\\%s", re.Name),
					Detail:     re.Value,
					EnvName:    re.Name,
					Checked:    true,
					Reversible: false,
				})
			}
			for i, pe := range insp.PathEntries {
				items = append(items, CleanupItem{
					ID:         fmt.Sprintf("path:%d", i),
					Category:   CatEnv,
					Label:      fmt.Sprintf("从用户 PATH 移除：%s", pe),
					LabelEN:    fmt.Sprintf("Remove from User PATH: %s", pe),
					Detail:     pe,
					EnvName:    "Path",
					EnvValue:   pe,
					Checked:    true,
					Reversible: true,
				})
			}
			for i, ev := range insp.EnvVars {
				items = append(items, CleanupItem{
					ID:         fmt.Sprintf("env:%d", i),
					Category:   CatEnv,
					Label:      fmt.Sprintf("清理用户环境变量：%s", ev.Name),
					LabelEN:    fmt.Sprintf("Remove User Env Var: %s", ev.Name),
					Detail:     fmt.Sprintf("%s=%s", ev.Name, ev.Value),
					EnvName:    ev.Name,
					EnvValue:   ev.Value,
					Checked:    true,
					Reversible: true,
				})
			}
		}
	}

	// 4. Detect existing %APPDATA% / %LOCALAPPDATA% residual folders (unchecked by default!).
	appDirs := findWindowsAppDataDirs(a, installRoot)
	for i, dir := range appDirs {
		sz := sysprobe.DirSizeBytes(dir, 200*time.Millisecond)
		items = append(items, CleanupItem{
			ID:         fmt.Sprintf("appdata:%d", i),
			Category:   CatAppData,
			Label:      fmt.Sprintf("同时清理应用数据：%s", shortenAppDataLabel(dir)),
			LabelEN:    fmt.Sprintf("Also remove app data: %s", shortenAppDataLabel(dir)),
			Detail:     dir,
			TargetPath: dir,
			Bytes:      sz,
			Checked:    false,
			Reversible: true,
		})
	}

	return items
}

func findWindowsAppDataDirs(a model.Asset, installRoot string) []string {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if appData == "" && localAppData == "" {
		return nil
	}

	seen := make(map[string]struct{})
	var candidates []string
	addCand := func(p string) {
		p = filepath.Clean(strings.TrimSpace(p))
		if p == "" || p == "." {
			return
		}
		k := sysprobe.NormKey(p)
		if _, ok := seen[k]; ok {
			return
		}
		// Never include installRoot itself or protected dirs.
		if sysprobe.PathUnderRoot(p, installRoot) || sysprobe.PathUnderRoot(installRoot, p) {
			return
		}
		seen[k] = struct{}{}
		candidates = append(candidates, p)
	}

	// 1. Explicit hints from Uninstall / Notes (e.g. %APPDATA%\PhoneBox, %LOCALAPPDATA%\PhoneBox)
	for _, txt := range []string{a.Uninstall, a.Notes} {
		for _, m := range reAppDataHint.FindAllStringSubmatch(txt, -1) {
			envName := strings.ToUpper(m[1])
			sub := strings.TrimSpace(strings.TrimRight(m[2], ".,;)"))
			if sub == "" || strings.Contains(sub, "..") {
				continue
			}
			if envName == "APPDATA" && appData != "" {
				addCand(filepath.Join(appData, sub))
			} else if envName == "LOCALAPPDATA" && localAppData != "" {
				addCand(filepath.Join(localAppData, sub))
			}
		}
	}

	// 2. Derived from clean folder name and asset name (minimum 4 chars to avoid false matches like "go" or "gh").
	names := []string{filepath.Base(installRoot), strings.TrimSpace(a.Name)}
	for _, raw := range names {
		n := strings.TrimSpace(raw)
		if len(n) < 4 || strings.ContainsAny(n, `\/:*?"<>|()`) {
			continue
		}
		low := strings.ToLower(n)
		if low == "tools" || low == "apps" || low == "bin" || low == "microsoft" || low == "windows" || low == "google" || low == "packages" {
			continue
		}
		if appData != "" {
			addCand(filepath.Join(appData, n))
		}
		if localAppData != "" {
			addCand(filepath.Join(localAppData, n))
		}
	}

	var existing []string
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && fi.IsDir() {
			existing = append(existing, c)
		}
	}
	return existing
}

func shortenAppDataLabel(dir string) string {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if appData != "" && sysprobe.PathUnderRoot(dir, appData) && !strings.EqualFold(dir, appData) {
		rel, err := filepath.Rel(appData, dir)
		if err == nil {
			return `%APPDATA%\` + rel
		}
	}
	if localAppData != "" && sysprobe.PathUnderRoot(dir, localAppData) && !strings.EqualFold(dir, localAppData) {
		rel, err := filepath.Rel(localAppData, dir)
		if err == nil {
			return `%LOCALAPPDATA%\` + rel
		}
	}
	return dir
}

// removeAutostartEntry deletes a single named value under HKCU:\Software\Microsoft\Windows\CurrentVersion\Run.
func removeAutostartEntry(ctx context.Context, name string) error {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return fmt.Errorf("empty autostart name")
	}
	esc := strings.ReplaceAll(clean, "'", "''")
	script := fmt.Sprintf(`Remove-ItemProperty -Path 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run' -Name '%s' -ErrorAction Stop`, esc)
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(qctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("remove autostart %q: %s", clean, firstLine(string(out)))
	}
	return nil
}

// removeUserEnvItems backs up current User environment variables to <storeHome>/backups/env-*.json,
// then removes selected PATH segments and User env vars and broadcasts WM_SETTINGCHANGE.
func removeUserEnvItems(ctx context.Context, storeHome string, items []CleanupItem) (string, error) {
	if len(items) == 0 {
		return "", nil
	}

	// 1. Snapshot current non-secret User environment before making any change (Zero-Secret compliant).
	backupPath := ""
	if strings.TrimSpace(storeHome) != "" {
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		raw, err := exec.CommandContext(qctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
			`[Environment]::GetEnvironmentVariables('User') | ConvertTo-Json -Compress`).Output()
		cancel()
		if err == nil && len(strings.TrimSpace(string(raw))) > 0 {
			var rawMap map[string]string
			if jerr := json.Unmarshal(raw, &rawMap); jerr == nil {
				safeMap := sanitizeEnvBackupMap(rawMap)
				if safeBytes, merr := json.MarshalIndent(safeMap, "", "  "); merr == nil {
					backupDir := filepath.Join(storeHome, "backups")
					_ = os.MkdirAll(backupDir, 0o755)
					backupPath = filepath.Join(backupDir, fmt.Sprintf("env-%s.json", time.Now().Format("20060102-150405")))
					_ = atomicWrite(backupPath, append(safeBytes, '\n'))
				}
			}
		}
	}

	// 2. Build safe PowerShell mutations using single-quoted literals.
	var removePathSegs []string
	var removeVarNames []string
	for _, it := range items {
		if strings.EqualFold(it.EnvName, "Path") && strings.TrimSpace(it.EnvValue) != "" {
			removePathSegs = append(removePathSegs, it.EnvValue)
		} else if strings.TrimSpace(it.EnvName) != "" {
			removeVarNames = append(removeVarNames, it.EnvName)
		}
	}

	var b strings.Builder
	b.WriteString("$ErrorActionPreference = 'Stop'\n")
	if len(removePathSegs) > 0 {
		b.WriteString("$drop = @(")
		for i, seg := range removePathSegs {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString("'")
			b.WriteString(strings.ReplaceAll(strings.TrimRight(filepath.Clean(seg), `\`), "'", "''"))
			b.WriteString("'.ToLowerInvariant()")
		}
		b.WriteString(")\n")
		b.WriteString(`$cur = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($cur) {
  $kept = @()
  foreach ($s in ($cur -split ';')) {
    $t = $s.Trim()
    if (-not $t) { continue }
    $norm = $t.TrimEnd('\').ToLowerInvariant()
    if ($drop -contains $norm) { continue }
    $kept += $t
  }
  [Environment]::SetEnvironmentVariable('Path', ($kept -join ';'), 'User')
}
`)
	}
	for _, vn := range removeVarNames {
		esc := strings.ReplaceAll(vn, "'", "''")
		b.WriteString(fmt.Sprintf("[Environment]::SetEnvironmentVariable('%s', $null, 'User')\n", esc))
	}

	qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(qctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", b.String()).CombinedOutput()
	if err != nil {
		return backupPath, fmt.Errorf("update User environment failed: %s", firstLine(string(out)))
	}
	return backupPath, nil
}
