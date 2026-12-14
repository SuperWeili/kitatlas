//go:build !windows

package sysprobe

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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

// ProbeProcesses returns running user processes with executable paths, cached for 5s.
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

	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	raw, err := exec.CommandContext(qctx, "ps", "-eo", "pid=,rss=,comm=").Output()
	if err != nil {
		return nil
	}
	var parsed []ProcessInfo
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil || pid <= 0 {
			continue
		}
		rssKB, _ := strconv.ParseInt(fields[1], 10, 64)
		comm := strings.Join(fields[2:], " ")
		exePath := comm
		if runtime.GOOS == "linux" {
			if resolved, rerr := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); rerr == nil && resolved != "" {
				exePath = resolved
			}
		}
		parsed = append(parsed, ProcessInfo{
			PID:            pid,
			Name:           filepath.Base(exePath),
			ExecutablePath: exePath,
			MemoryBytes:    rssKB * 1024,
		})
	}

	procCacheMu.Lock()
	procCache = parsed
	procCacheExpires = time.Now().Add(procCacheTTL)
	procCacheMu.Unlock()

	out := make([]ProcessInfo, len(parsed))
	copy(out, parsed)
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
		proc, err := os.FindProcess(p.PID)
		if err != nil {
			lastErr = err
			continue
		}
		if err := proc.Kill(); err != nil {
			lastErr = err
		} else {
			stopped = append(stopped, p.PID)
		}
	}
	InvalidateProcessCache()
	return stopped, lastErr
}

// LaunchAsset safely starts a verified local executable file without shell interpretation.
func LaunchAsset(a model.Asset) error {
	clean := filepath.Clean(strings.TrimSpace(a.Path))
	if clean == "" || clean == "." || isRemoteURL(clean) {
		return fmt.Errorf("asset does not have a launchable local executable path")
	}
	fi, err := os.Stat(clean)
	if err != nil {
		return fmt.Errorf("executable not found on disk: %w", err)
	}
	if fi.IsDir() {
		if runtime.GOOS == "darwin" && strings.HasSuffix(strings.ToLower(clean), ".app") {
			if err := exec.Command("open", clean).Start(); err != nil {
				return fmt.Errorf("failed to launch %s: %w", filepath.Base(clean), err)
			}
			InvalidateProcessCache()
			return nil
		}
		return fmt.Errorf("asset path is a directory; use Open Folder or Open Terminal instead")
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
	if clean == "" || clean == "." || isRemoteURL(clean) {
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
	if runtime.GOOS == "darwin" {
		return exec.Command("open", "-a", "Terminal", dir).Start()
	}
	for _, term := range []string{"x-terminal-emulator", "gnome-terminal", "konsole", "xterm"} {
		if bin, err := exec.LookPath(term); err == nil {
			cmd := exec.Command(bin)
			cmd.Dir = dir
			return cmd.Start()
		}
	}
	return fmt.Errorf("no supported terminal emulator found")
}
