package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/upstream"
	"github.com/SuperWeili/kitatlas/internal/usage"
)

func cmdUsage(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	idleDays := fs.Int("idle-days", 0, "Override long-term inactivity threshold in days (default: config or 30)")
	idleOnly := fs.Bool("idle", false, "Show only inactive / never-used assets")
	asJSON := fs.Bool("json", false, "Output structured JSON")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"idle": true, "json": true})); err != nil {
		return 2
	}

	st, err := store.Open(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	cfg, _ := st.LoadConfig()
	thresh := cfg.EffectiveIdleThresholdDays()
	if *idleDays >= 1 && *idleDays <= 365 {
		thresh = *idleDays
	}
	assets, err := st.LoadAll()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	now := time.Now().UTC()
	cache, res, err := usage.RefreshSync(usage.RefreshOptions{
		HomeDir:           st.HomeDir,
		IdleThresholdDays: thresh,
		Now:               now,
	}, assets)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	summary := usage.ComputeActivitySummary(cache, assets, nil, thresh, now)
	type rowItem struct {
		ID         string          `json:"id"`
		Name       string          `json:"name"`
		Kind       model.AssetKind `json:"kind"`
		Enabled    bool            `json:"enabled"`
		Tokens     int             `json:"estimated_tokens,omitempty"`
		CallCount  int             `json:"call_count"`
		Sessions   int             `json:"session_count"`
		Calls30d   int             `json:"calls_30d"`
		IdleDays   int             `json:"idle_days"`
		Status     string          `json:"status"`
		LastUsedAt string          `json:"last_used_at,omitempty"`
	}
	var items []rowItem
	for _, a := range assets {
		if a.Kind == model.KindRule || usage.IsSelfKitAtlasAsset(a) {
			continue
		}
		u := usage.EvaluateAssetUsage(cache, a, thresh, now)
		if *idleOnly && u.Status != usage.StatusInactive && u.Status != usage.StatusNever {
			continue
		}
		items = append(items, rowItem{
			ID:         a.ID,
			Name:       a.Name,
			Kind:       a.Kind,
			Enabled:    a.Enabled,
			Tokens:     a.EstimatedTokens,
			CallCount:  u.CallCount,
			Sessions:   u.SessionCount,
			Calls30d:   u.Calls30d,
			IdleDays:   u.IdleDays,
			Status:     u.Status,
			LastUsedAt: u.LastUsedAt,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CallCount != items[j].CallCount {
			return items[i].CallCount > items[j].CallCount
		}
		return items[i].Name < items[j].Name
	})

	if *asJSON {
		printJSON(map[string]any{
			"summary":       summary,
			"files_scanned": res.FilesScanned,
			"events_added":  res.EventsAdded,
			"duration_ms":   res.DurationMS,
			"items":         items,
		}, true)
		return 0
	}

	idleMCPLabel := fmt.Sprintf("%d tokens/turn (%d MCPs)", summary.IdleMCPTokens, summary.IdleMCPCount)
	if summary.IdleMCPTokens > 0 && summary.IdleMCPUnmeasured > 0 {
		idleMCPLabel = fmt.Sprintf("%d tokens/turn (%d MCPs, %d unmeasured)", summary.IdleMCPTokens, summary.IdleMCPCount, summary.IdleMCPUnmeasured)
	} else if summary.IdleMCPTokens == 0 && summary.IdleMCPCount > 0 {
		idleMCPLabel = fmt.Sprintf("%d idle MCPs (schema unmeasured)", summary.IdleMCPCount)
	}
	fmt.Printf("\n  %s  %s\n", cBold(cCyan("KitAtlas Usage & Activity")), cDim(fmt.Sprintf("(%dms, %d logs scanned)", res.DurationMS, res.FilesScanned)))
	fmt.Printf("  Active (30d): %s / %d   Inactive (%dd+): %s   Idle MCP overhead: %s\n\n",
		cGreen(fmt.Sprintf("%d", summary.Active30dCount)), summary.TrackedCount,
		thresh,
		cYellow(fmt.Sprintf("%d", summary.InactiveCount)),
		cBold(idleMCPLabel),
	)
	for _, it := range items {
		idleStr := "never"
		if it.CallCount > 0 {
			idleStr = fmt.Sprintf("%dd idle", it.IdleDays)
		}
		fmt.Printf("  %-26s %-8s %-10s %4d calls (%2d sess)  %s\n",
			truncateRunes(it.Name, 26), string(it.Kind), it.Status, it.CallCount, it.Sessions, cDim(idleStr))
	}
	fmt.Println()
	return 0
}

func cmdCheckUpdates(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("check-updates", flag.ContinueOnError)
	force := fs.Bool("force", false, "Bypass 6h cache and query upstream sources now")
	asJSON := fs.Bool("json", false, "Output structured JSON")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"force": true, "json": true})); err != nil {
		return 2
	}

	st, err := store.Open(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	assets, err := st.LoadAll()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cache, err := upstream.CheckAll(ctx, upstream.CheckOptions{
		HomeDir: st.HomeDir,
		Force:   *force,
	}, assets)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	summary := upstream.ComputeSummary(cache, assets)
	var avail []upstream.UpdateInfo
	for _, item := range cache.Items {
		if item.HasUpdate && !item.Ignored {
			avail = append(avail, item)
		}
	}
	sort.Slice(avail, func(i, j int) bool {
		return avail[i].AssetName < avail[j].AssetName
	})

	if *asJSON {
		printJSON(map[string]any{
			"summary":   summary,
			"available": avail,
		}, true)
		return 0
	}

	fmt.Printf("\n  %s  %s\n", cBold(cCyan("KitAtlas Upstream Updates")), cDim(fmt.Sprintf("(%d checked, %d available)", summary.CheckedCount, summary.AvailableCount)))
	if len(avail) == 0 {
		fmt.Printf("  %s All tracked skills, plugins, and packages are up to date.\n\n", cGreen("✔"))
		return 0
	}
	for _, u := range avail {
		fmt.Printf("\n  %s %s  %s\n", cCyan("↑"), cBold(u.AssetName), cDim(u.SummaryTitle))
		for _, h := range u.Highlights {
			fmt.Printf("    • %s\n", h)
		}
		if u.ReleaseURL != "" {
			fmt.Printf("    %s\n", cDim(u.ReleaseURL))
		}
	}
	fmt.Println()
	return 0
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}
