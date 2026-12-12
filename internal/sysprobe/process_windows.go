//go:build windows

package sysprobe

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/SuperWeili/kitatlas/internal/model"
)

const (
	winProcessQueryLimitedInformation = 0x1000
	winTH32CSSnapProcess              = 0x00000002
)

var (
	kernel32DLL                    = syscall.NewLazyDLL("kernel32.dll")
	psapiDLL                       = syscall.NewLazyDLL("psapi.dll")
	procQueryFullProcessImageNameW = kernel32DLL.NewProc("QueryFullProcessImageNameW")
	procK32GetProcessMemoryInfo    = kernel32DLL.NewProc("K32GetProcessMemoryInfo")
	procGetProcessMemoryInfo       = psapiDLL.NewProc("GetProcessMemoryInfo")

	procCacheMu      sync.RWMutex
	procCache        []ProcessInfo
	procCacheExpires time.Time
)

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

const procCacheTTL = 5 * time.Second

// InvalidateProcessCache forces the next ProbeProcesses call to query live OS processes.
func InvalidateProcessCache() {
	procCacheMu.Lock()
	procCache = nil
	procCacheExpires = time.Time{}
	procCacheMu.Unlock()
}

// ProbeProcesses returns all running Windows user processes that have an ExecutablePath, cached for 5s.
// Uses native Win32 APIs (CreateToolhelp32Snapshot + QueryFullProcessImageNameW + K32GetProcessMemoryInfo)
// with zero PowerShell/WMI process spawning (~2-5 ms, zero external dependencies).
func ProbeProcesses(ctx context.Context) []ProcessInfo {
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	now := time.Now()
	procCacheMu.RLock()
	if procCache != nil && now.Before(procCacheExpires) {
		out := make([]ProcessInfo, len(procCache))
		copy(out, procCache)
		procCacheMu.RUnlock()
		return out
	}
	procCacheMu.RUnlock()

	parsed := probeProcessesWin32(ctx)
	if (ctx == nil || ctx.Err() == nil) && parsed != nil {
		procCacheMu.Lock()
		procCache = parsed
		procCacheExpires = time.Now().Add(procCacheTTL)
		procCacheMu.Unlock()
	}

	out := make([]ProcessInfo, len(parsed))
	copy(out, parsed)
	return out
}

func probeProcessesWin32(ctx context.Context) []ProcessInfo {
	snap, err := syscall.CreateToolhelp32Snapshot(winTH32CSSnapProcess, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = syscall.CloseHandle(snap) }()

	var pe syscall.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := syscall.Process32First(snap, &pe); err != nil {
		return nil
	}

	memProc := procK32GetProcessMemoryInfo
	if err := memProc.Find(); err != nil {
		memProc = procGetProcessMemoryInfo
	}
	hasMemProc := memProc.Find() == nil

	out := make([]ProcessInfo, 0, 128)
	pathBuf := make([]uint16, 1024)

	for {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		pid := pe.ProcessID
		if pid > 4 {
			if h, oerr := syscall.OpenProcess(winProcessQueryLimitedInformation, false, pid); oerr == nil {
				sz := uint32(len(pathBuf))
				r1, _, _ := procQueryFullProcessImageNameW.Call(
					uintptr(h),
					0,
					uintptr(unsafe.Pointer(&pathBuf[0])),
					uintptr(unsafe.Pointer(&sz)),
				)
				if r1 != 0 && sz > 0 {
					exePath := filepath.Clean(syscall.UTF16ToString(pathBuf[:sz]))
					var memBytes int64
					if hasMemProc {
						var pmc processMemoryCounters
						pmc.CB = uint32(unsafe.Sizeof(pmc))
						if mr, _, _ := memProc.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); mr != 0 {
							memBytes = int64(pmc.WorkingSetSize)
						}
					}
					name := syscall.UTF16ToString(pe.ExeFile[:])
					if name == "" {
						name = filepath.Base(exePath)
					}
					out = append(out, ProcessInfo{
						PID:            int(pid),
						Name:           name,
						ExecutablePath: exePath,
						MemoryBytes:    memBytes,
					})
				}
				_ = syscall.CloseHandle(h)
			}
		}
		if err := syscall.Process32Next(snap, &pe); err != nil {
			break
		}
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
