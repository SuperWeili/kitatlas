//go:build windows

package sysprobe

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
)

var (
	procCacheMu      sync.RWMutex
	procCache        []ProcessInfo
	procCacheExpires time.Time
)

const procCacheTTL = 5 * time.Second

// InvalidateProcessCache forces the next ProbeProcesses call to query live OS processes.
func InvalidateProcessCache() {
	procCacheMu.Lock()
	procCache = nil
	procCacheExpires = time.Time{}
	procCacheMu.Unlock()
}

// ProbeProcesses returns all running Windows user processes that have an ExecutablePath, cached for 5s.
func ProbeProcesses(ctx context.Context) []ProcessInfo {
	now := time.Now()
	procCacheMu.RLock()
	if procCache != nil && now.Before(procCacheExpires) {
		out := make([]ProcessInfo, len(procCache))
		copy(out, procCache)
		procCacheMu.RUnlock()
		return out
	}
	procCacheMu.RUnlock()

	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	// Single lightweight CIM query returns PID, Name, ExecutablePath, WorkingSetSize in JSON.
	script := `Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath } | Select-Object ProcessId,Name,ExecutablePath,WorkingSetSize | ConvertTo-Json -Compress`
	raw, err := exec.CommandContext(qctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).Output()
	if err != nil {
		return nil
	}
	parsed := parseWinProcessesJSON(raw)

	procCacheMu.Lock()
	procCache = parsed
	procCacheExpires = time.Now().Add(procCacheTTL)
	procCacheMu.Unlock()

	out := make([]ProcessInfo, len(parsed))
	copy(out, parsed)
	return out
}

func parseWinProcessesJSON(raw []byte) []ProcessInfo {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	type winProc struct {
		ProcessId      int    `json:"ProcessId"`
		Name           string `json:"Name"`
		ExecutablePath string `json:"ExecutablePath"`
		WorkingSetSize int64  `json:"WorkingSetSize"`
	}
	var list []winProc
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil
		}
	} else {
		var single winProc
		if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
			return nil
		}
		list = []winProc{single}
	}
	out := make([]ProcessInfo, 0, len(list))
	for _, wp := range list {
		if wp.ProcessId <= 0 || strings.TrimSpace(wp.ExecutablePath) == "" {
			continue
		}
		out = append(out, ProcessInfo{
			PID:            wp.ProcessId,
			Name:           wp.Name,
			ExecutablePath: filepath.Clean(wp.ExecutablePath),
			MemoryBytes:    wp.WorkingSetSize,
		})
	}
	return out
}

// MatchProcessesInRoot returns running processes whose executable path is strictly inside installRoot.
func MatchProcessesInRoot(procs []ProcessInfo, installRoot string) []ProcessInfo {
	if strings.TrimSpace(installRoot) == "" || len(procs) == 0 {
		return nil
	}
	var matched []ProcessInfo
	for _, p := range procs {
		if PathUnderRoot(p.ExecutablePath, installRoot) {
			matched = append(matched, p)
		}
	}
	return matched
}

// StopProcessesInRoot safely terminates only verified processes whose live ExecutablePath is inside installRoot.
func StopProcessesInRoot(ctx context.Context, installRoot string, requestedPIDs []int) ([]int, error) {
	if strings.TrimSpace(installRoot) == "" {
		return nil, fmt.Errorf("empty install root")
	}
	InvalidateProcessCache()
	live := MatchProcessesInRoot(ProbeProcesses(ctx), installRoot)
	if len(live) == 0 {
		return nil, nil
	}

	allow := make(map[int]bool, len(requestedPIDs))
	for _, pid := range requestedPIDs {
		allow[pid] = true
	}

	var stopped []int
	var lastErr error
	for _, p := range live {
		if len(requestedPIDs) > 0 && !allow[p.PID] {
			continue
		}
		tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := exec.CommandContext(tctx, "taskkill.exe", "/PID", strconv.Itoa(p.PID), "/T", "/F").CombinedOutput()
		cancel()
		if err != nil {
			if proc, ferr := os.FindProcess(p.PID); ferr == nil {
				err = proc.Kill()
			}
		}
		if err != nil {
			lastErr = err
		} else {
			stopped = append(stopped, p.PID)
		}
	}
	InvalidateProcessCache()
	if len(stopped) > 0 {
		// Brief grace wait so Windows releases file locks before moving directory to Recycle Bin.
		time.Sleep(250 * time.Millisecond)
	}
	return stopped, lastErr
}

// LaunchAsset safely starts a verified local executable file without shell interpretation.
func LaunchAsset(a model.Asset) error {
	clean := filepath.Clean(strings.TrimSpace(a.Path))
	if clean == "" || clean == "." || isRemoteURL(clean) || strings.HasPrefix(clean, `\\`) {
		return fmt.Errorf("asset does not have a launchable local executable path")
	}
	fi, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("executable not found on disk: %w", err)
	}
	if fi.IsDir() {
		return fmt.Errorf("asset path is a directory; use Open Folder or Open Terminal instead")
	}
	ext := strings.ToLower(filepath.Ext(clean))
	if ext != ".exe" && ext != ".bat" && ext != ".cmd" && ext != ".lnk" {
		return fmt.Errorf("unsupported launch file type %q", ext)
	}
	cmd := exec.Command(clean)
	cmd.Dir = filepath.Dir(clean)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to launch %s: %w", filepath.Base(clean), err)
	}
	InvalidateProcessCache()
	return nil
}

// OpenInTerminal opens an interactive terminal window located at dir (or parent directory of a file).
func OpenInTerminal(targetPath string) error {
	clean := filepath.Clean(strings.TrimSpace(targetPath))
	if clean == "" || clean == "." || isRemoteURL(clean) || strings.HasPrefix(clean, `\\`) {
		return fmt.Errorf("invalid local path for terminal")
	}
	fi, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("path not found on disk: %w", err)
	}
	dir := clean
	if !fi.IsDir() {
		dir = filepath.Dir(clean)
	}

	if wt, err := exec.LookPath("wt.exe"); err == nil {
		cmd := exec.Command(wt, "-d", dir)
		return cmd.Start()
	}
	// Inherit cmd.Dir with zero shell string interpolation.
	cmd := exec.Command("cmd.exe", "/c", "start", "", "powershell.exe", "-NoExit")
	cmd.Dir = dir
	return cmd.Start()
}
