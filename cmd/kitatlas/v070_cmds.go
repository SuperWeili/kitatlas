package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/adapter"
	"github.com/SuperWeili/kitatlas/internal/bundle"
	"github.com/SuperWeili/kitatlas/internal/heal"
	kitsync "github.com/SuperWeili/kitatlas/internal/sync"
	"github.com/SuperWeili/kitatlas/internal/usage"
)

func cmdSync(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	from := fs.String("from", "", "Source AI harness (antigravity|codex|claude|cursor)")
	to := fs.String("to", "", "Target AI harness (antigravity|codex|claude|cursor)")
	skillsCSV := fs.String("skills", "", "Comma-separated Skill names to sync")
	mcpsCSV := fs.String("mcps", "", "Comma-separated MCP server names to sync")
	allFlag := fs.Bool("all", false, "Sync all eligible Skills and MCPs from source to target")
	allSkills := fs.Bool("all-skills", false, "Sync all eligible Skills from source to target")
	allMCPs := fs.Bool("all-mcps", false, "Sync all eligible MCPs from source to target")
	overwrite := fs.Bool("overwrite", false, "Overwrite existing target entries (backs up originals first)")
	stripSecrets := fs.Bool("strip-secrets", false, "Strip MCP secret values and write placeholders only")
	dryRun := fs.Bool("dry-run", false, "Preview sync changes without writing to disk")
	asJSON := fs.Bool("json", false, "Output JSON result")

	boolFlags := map[string]bool{
		"all": true, "all-skills": true, "all-mcps": true,
		"overwrite": true, "strip-secrets": true, "dry-run": true, "json": true,
	}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return 2
	}
	if strings.TrimSpace(*from) == "" || strings.TrimSpace(*to) == "" {
		fmt.Fprintln(os.Stderr, "usage: kitatlas sync --from <agy|codex|claude|cursor> --to <agy|codex|claude|cursor> [--skills a,b] [--mcps x,y] [--all] [--overwrite] [--strip-secrets] [--dry-run] [--json]")
		return 2
	}

	st, _, homeDir, _, err := initContext(homeOverride, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	skillList := splitCSV(*skillsCSV)
	mcpList := splitCSV(*mcpsCSV)
	wantAllSkills := *allFlag || *allSkills
	wantAllMCPs := *allFlag || *allMCPs

	if !wantAllSkills && !wantAllMCPs && len(skillList) == 0 && len(mcpList) == 0 {
		prev, err := kitsync.Preview(kitsync.Request{
			HomeDir:     homeDir,
			StoreHome:   st.HomeDir,
			FromHarness: *from,
			ToHarness:   *to,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(prev, true)
			return 0
		}
		fmt.Printf("\n  Sync Preview: %s -> %s\n", kitsync.HarnessLabel(prev.FromHarness), kitsync.HarnessLabel(prev.ToHarness))
		fmt.Printf("  Skills (%d) -> %s\n", len(prev.Skills), prev.TargetSkills)
		for _, sk := range prev.Skills {
			tag := "new"
			if sk.ExistsInTarget {
				tag = "exists"
			}
			fmt.Printf("    - %-24s [%s]\n", sk.Name, tag)
		}
		fmt.Printf("  MCPs (%d) -> %s\n", len(prev.MCPs), prev.TargetMCP)
		for _, m := range prev.MCPs {
			tag := "new"
			if m.ExistsInTarget {
				tag = "exists"
			}
			fmt.Printf("    - %-24s [%s, %s]\n", m.Name, m.Transport, tag)
		}
		fmt.Println("\n  Pass --all, --skills <names>, or --mcps <names> to execute sync.")
		return 0
	}

	res, err := kitsync.Apply(kitsync.Request{
		HomeDir:      homeDir,
		StoreHome:    st.HomeDir,
		FromHarness:  *from,
		ToHarness:    *to,
		SkillNames:   skillList,
		MCPNames:     mcpList,
		AllSkills:    wantAllSkills,
		AllMCPs:      wantAllMCPs,
		Overwrite:    *overwrite,
		StripSecrets: *stripSecrets,
		DryRun:       *dryRun,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if !*dryRun && res.Synced > 0 {
		refreshSnapshotQuiet(homeOverride)
	}
	if *asJSON {
		printJSON(res, true)
		if res.Failed > 0 {
			return 1
		}
		return 0
	}
	mode := "SYNC"
	if *dryRun {
		mode = "DRY-RUN"
	}
	fmt.Printf("\n  [%s] %s -> %s: %d synced, %d skipped, %d failed\n",
		mode, kitsync.HarnessLabel(res.FromHarness), kitsync.HarnessLabel(res.ToHarness), res.Synced, res.Skipped, res.Failed)
	for _, it := range res.Items {
		fmt.Printf("    [%s] (%s) %-22s %s\n", it.Status, it.Kind, it.Name, it.Detail)
	}
	if res.Failed > 0 {
		return 1
	}
	return 0
}

func cmdExport(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	outFile := fs.String("o", "", "Write zero-secret YAML bundle to file path (default: stdout)")
	onlyEnabled := fs.Bool("only-enabled", true, "Export only enabled assets")
	excludeIdle := fs.Bool("exclude-idle", false, "Exclude inactive/never-used assets")
	asJSON := fs.Bool("json", false, "Output JSON export summary + bundle")

	boolFlags := map[string]bool{"only-enabled": true, "exclude-idle": true, "json": true}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return 2
	}

	st, cfg, homeDir, _, err := initContext(homeOverride, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	assets, err := loadAssetsOrQuickScan(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	uc, _ := usage.LoadCached(st.HomeDir)

	exp, err := bundle.Export(bundle.ExportOptions{
		HomeDir:          homeDir,
		Version:          version,
		OnlyEnabled:      *onlyEnabled,
		ExcludeIdle:      *excludeIdle,
		IncludeSoftware:  true,
		IncludeSkills:    true,
		IncludeMCPs:      true,
		IncludeWatchDirs: true,
	}, assets, uc, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	if target := strings.TrimSpace(*outFile); target != "" {
		clean := filepath.Clean(target)
		if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "error creating output dir: %v\n", err)
			return 1
		}
		if err := os.WriteFile(clean, []byte(exp.YAML), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "error writing %s: %v\n", clean, err)
			return 1
		}
		if *asJSON {
			printJSON(map[string]any{"ok": true, "path": clean, "counts": exp.Counts}, true)
			return 0
		}
		fmt.Printf("Exported zero-secret bundle to %s (software=%d, skills=%d, mcps=%d, watch_dirs=%d)\n",
			clean, exp.Counts.Software, exp.Counts.Skills, exp.Counts.MCPs, exp.Counts.WatchDirs)
		return 0
	}

	if *asJSON {
		printJSON(exp, true)
		return 0
	}
	fmt.Print(exp.YAML)
	return 0
}

func cmdDiff(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	targetOS := fs.String("target-os", "", "Override target OS for cross-platform preview (windows|darwin|linux)")
	targetHarness := fs.String("target-harness", "", "Target AI harness for MCP/Skill placement (default: auto-detected)")
	promptOnly := fs.Bool("prompt", false, "Print only the structured AI Agent migration prompt")
	asJSON := fs.Bool("json", false, "Output JSON diff report")

	boolFlags := map[string]bool{"prompt": true, "json": true}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return 2
	}
	if len(fs.Args()) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kitatlas diff <bundle.yaml> [--target-os OS] [--target-harness H] [--prompt] [--json]")
		return 2
	}
	resolvedHarness, err := resolveCLITargetHarness(*targetHarness)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}

	raw, err := os.ReadFile(fs.Args()[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "error reading bundle: %v\n", err)
		return 1
	}
	b, err := bundle.ParseYAML(string(raw))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	assets, err := loadAssetsOrQuickScan(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	rep := bundle.Diff(b, assets, bundle.DiffOptions{
		TargetOS:      *targetOS,
		TargetHarness: resolvedHarness,
	})
	if *asJSON {
		printJSON(rep, true)
		return 0
	}
	if *promptOnly {
		fmt.Print(rep.AgentPrompt)
		return 0
	}
	fmt.Printf("\n  Bundle Diff (%s -> %s, harness=%s): %d installed, %d installable, %d manual\n",
		rep.SourceOS, rep.TargetOS, rep.TargetHarness, rep.Installed, rep.Installable, rep.ManualOnly)
	for _, it := range rep.Items {
		extra := it.Reason
		if it.CommandDisplay != "" {
			extra = it.CommandDisplay
		}
		fmt.Printf("    [%-11s] (%-8s) %-22s %s\n", it.Status, it.Category, it.Name, extra)
	}
	fmt.Println("\n  Run `kitatlas apply <bundle.yaml> --yes` to execute installable items, or `kitatlas diff <bundle.yaml> --prompt` for an AI Agent prompt.")
	return 0
}

func cmdApply(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	targetHarness := fs.String("target-harness", "", "Target AI harness for MCP config placeholders (default: auto-detected)")
	overwriteMCP := fs.Bool("overwrite-mcp", false, "Overwrite existing MCP config entries when applying")
	yes := fs.Bool("yes", false, "Execute all whitelisted installable items (required for actual execution)")
	asJSON := fs.Bool("json", false, "Output JSON result")

	boolFlags := map[string]bool{"overwrite-mcp": true, "yes": true, "json": true}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return 2
	}
	if len(fs.Args()) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kitatlas apply <bundle.yaml> [--target-harness H] [--overwrite-mcp] [--yes] [--json]")
		return 2
	}
	resolvedHarness, err := resolveCLITargetHarness(*targetHarness)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}

	raw, err := os.ReadFile(fs.Args()[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "error reading bundle: %v\n", err)
		return 1
	}
	b, err := bundle.ParseYAML(string(raw))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	st, _, homeDir, _, err := initContext(homeOverride, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	assets, err := loadAssetsOrQuickScan(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	rep := bundle.Diff(b, assets, bundle.DiffOptions{
		TargetHarness: resolvedHarness,
	})
	if !*yes {
		if *asJSON {
			printJSON(map[string]any{"dry_run": true, "diff": rep}, true)
			return 0
		}
		fmt.Printf("Preview only (%d installable, %d manual). Re-run with --yes to execute whitelisted installs.\n", rep.Installable, rep.ManualOnly)
		return 0
	}

	var ids []string
	for _, it := range rep.Items {
		if it.Status == "installable" {
			ids = append(ids, it.ID)
		}
	}
	res := bundle.Apply(context.Background(), rep, bundle.ApplyRequest{
		SelectedIDs:   ids,
		TargetHarness: resolvedHarness,
		HomeDir:       homeDir,
		StoreHome:     st.HomeDir,
		OverwriteMCP:  *overwriteMCP,
	})
	if res.Applied > 0 {
		refreshSnapshotQuiet(homeOverride)
	}
	if *asJSON {
		printJSON(res, true)
		if res.Failed > 0 {
			return 1
		}
		return 0
	}
	fmt.Printf("Bundle apply finished: %d applied, %d skipped, %d failed\n", res.Applied, res.Skipped, res.Failed)
	for _, it := range res.Items {
		fmt.Printf("  [%s] (%s) %-22s %s\n", it.Status, it.Category, it.Name, it.Detail)
		if len(it.PendingEnvKeys) > 0 {
			fmt.Printf("       -> Fill local secrets in %s: %s\n", it.ConfigPath, strings.Join(it.PendingEnvKeys, ", "))
		}
	}
	if res.Failed > 0 {
		return 1
	}
	return 0
}

func cmdHeal(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("heal", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "Apply all detected path healing candidates immediately")
	asJSON := fs.Bool("json", false, "Output JSON result")

	boolFlags := map[string]bool{"yes": true, "json": true}
	if err := fs.Parse(reorderFlags(args, boolFlags)); err != nil {
		return 2
	}

	st, _, homeDir, _, err := initContext(homeOverride, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	assets, err := loadAssetsOrQuickScan(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	cands := heal.FindCandidates(context.Background(), assets, heal.Options{HomeDir: homeDir})
	if cands == nil {
		cands = []heal.Candidate{}
	}
	if !*yes {
		if *asJSON {
			printJSON(map[string]any{"candidates": cands, "applied": 0}, true)
			return 0
		}
		if len(cands) == 0 {
			fmt.Println("No drifted manual asset paths detected.")
			return 0
		}
		fmt.Printf("Found %d drifted path candidate(s):\n", len(cands))
		for _, c := range cands {
			fmt.Printf("  - %s (%s)\n    Old: %s\n    New: %s\n    Why: %s\n", c.AssetName, c.Confidence, c.OldPath, c.NewPath, c.Reason)
		}
		fmt.Println("Re-run with `kitatlas heal --yes` to update registry paths.")
		return 0
	}

	applied := 0
	failed := 0
	for _, c := range cands {
		if _, err := heal.Apply(st, c.AssetID, c); err != nil {
			failed++
			if !*asJSON {
				fmt.Fprintf(os.Stderr, "  [failed] %s: %v\n", c.AssetName, err)
			}
			continue
		}
		applied++
		if !*asJSON {
			fmt.Printf("  [healed] %s -> %s\n", c.AssetName, c.NewPath)
		}
	}
	if *asJSON {
		printJSON(map[string]any{"candidates": cands, "applied": applied, "failed": failed}, true)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

func resolveCLITargetHarness(raw string) (string, error) {
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		return kitsync.NormalizeHarness(trimmed)
	}
	homeDir, _ := os.UserHomeDir()
	for _, ps := range adapter.InspectStatus(homeDir) {
		if ps.Plugged || ps.Detected {
			if norm, err := kitsync.NormalizeHarness(ps.Harness); err == nil {
				return norm, nil
			}
		}
	}
	return "antigravity", nil
}
