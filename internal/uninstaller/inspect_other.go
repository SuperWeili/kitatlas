//go:build !windows

package uninstaller

import (
	"context"
	"fmt"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
)

func inspectOSFootprint(ctx context.Context, _ model.Asset, installRoot string, opts Options) []CleanupItem {
	if strings.TrimSpace(installRoot) == "" || opts.SkipProcessProbe {
		return nil
	}
	procs := sysprobe.MatchProcessesInRoot(sysprobe.ProbeProcesses(ctx), installRoot)
	var items []CleanupItem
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
	return items
}

func removeAutostartEntry(_ context.Context, _ string) error {
	return nil
}

func removeUserEnvItems(_ context.Context, _ string, _ []CleanupItem) (string, error) {
	return "", nil
}
