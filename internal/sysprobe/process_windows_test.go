//go:build windows

package sysprobe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProbeProcessesWin32FastAndAccurate(t *testing.T) {
	InvalidateProcessCache()
	start := time.Now()
	procs := ProbeProcesses(context.Background())
	elapsed := time.Since(start)

	if len(procs) == 0 {
		t.Fatal("expected native Win32 ProbeProcesses to find running user processes")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("native Win32 ProbeProcesses took too long: %v (expected < 500ms)", elapsed)
	}

	selfPID := os.Getpid()
	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	selfExe = filepath.Clean(selfExe)

	found := false
	for _, p := range procs {
		if p.PID == selfPID {
			found = true
			if !strings.EqualFold(filepath.Clean(p.ExecutablePath), selfExe) {
				t.Fatalf("self exe path mismatch: got %q, want %q", p.ExecutablePath, selfExe)
			}
			if p.MemoryBytes <= 0 {
				t.Fatalf("expected positive WorkingSetSize for self process, got %d", p.MemoryBytes)
			}
			break
		}
	}
	if !found {
		t.Fatalf("did not find self PID %d (%s) among %d probed processes", selfPID, selfExe, len(procs))
	}
	t.Logf("native Win32 ProbeProcesses enumerated %d processes in %v", len(procs), elapsed)

	// Canceled context must NOT poison procCache.
	InvalidateProcessCache()
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := ProbeProcesses(cctx); got != nil {
		t.Fatalf("expected nil for canceled ctx, got %d procs", len(got))
	}
	if fresh := ProbeProcesses(context.Background()); len(fresh) == 0 {
		t.Fatal("procCache was poisoned by canceled ctx")
	}
}

func TestQueryInstalledAppsNativeWin32Fast(t *testing.T) {
	start := time.Now()
	apps := QueryInstalledApps(context.Background())
	elapsed := time.Since(start)
	if len(apps) == 0 {
		t.Fatal("expected native advapi32 QueryInstalledApps to find Windows installed apps")
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("native QueryInstalledApps took too long: %v (expected < 200ms)", elapsed)
	}
	t.Logf("native advapi32 QueryInstalledApps enumerated %d apps in %v", len(apps), elapsed)
}
