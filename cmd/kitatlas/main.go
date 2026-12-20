package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/SuperWeili/kitatlas/internal/adapter"
	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/hook"
	"github.com/SuperWeili/kitatlas/internal/mcp"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/store"
	"github.com/SuperWeili/kitatlas/internal/sysprobe"
	"github.com/SuperWeili/kitatlas/internal/ui"
	"github.com/SuperWeili/kitatlas/internal/uninstaller"
	"github.com/SuperWeili/kitatlas/internal/updater"
)

var version = "0.7.0-dev"

func init() {
	version = resolveBuildVersion(version, readMainBuildVersion())
}

func readMainBuildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info == nil {
		return ""
	}
	return info.Main.Version
}

// resolveBuildVersion preserves explicit release ldflags (-X main.version=...)
// while upgrading default "-dev" binaries built via `go install ...@vX.Y.Z`
// to the embedded Go module release version.
func resolveBuildVersion(injected, modVer string) string {
	inj := strings.TrimSpace(injected)
	if inj != "" && inj != "dev" && !strings.HasSuffix(inj, "-dev") {
		return inj
	}
	v := strings.TrimSpace(modVer)
	if v == "" || v == "(devel)" {
		return inj
	}
	clean := strings.TrimPrefix(v, "v")
	if strings.Contains(clean, "+dirty") || strings.Contains(clean, "-0.") || strings.HasPrefix(clean, "0.0.0-") {
		return inj
	}
	return clean
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(rawArgs []string) int {
	homeOverride, args, err := extractGlobalHome(rawArgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}
	if len(args) == 0 {
		printHelp()
		return 0
	}
	cmd := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	switch cmd {
	case "scan":
		return cmdScan(homeOverride, rest)
	case "find", "search", "ls":
		return cmdFind(homeOverride, rest)
	case "show", "info", "get":
		return cmdShow(homeOverride, rest)
	case "uninstall":
		return cmdUninstall(homeOverride, rest)
	case "add", "register":
		return cmdAdd(homeOverride, rest)
	case "rm", "remove", "del":
		return cmdRemove(homeOverride, rest)
	case "audit":
		return cmdAudit(homeOverride, rest)
	case "doctor", "check":
		return cmdDoctor(homeOverride, rest)
	case "plug", "install-plugin":
		return cmdPlug(homeOverride, rest)
	case "unplug", "uninstall-plugin":
		return cmdUnplug(homeOverride, rest)
	case "hook":
		return cmdHook(homeOverride, rest)
	case "mcp":
		return cmdMCP(homeOverride, rest)
	case "ui", "dashboard":
		return cmdUI(homeOverride, rest)
	case "update", "upgrade":
		return cmdUpdate(homeOverride, rest)
	case "usage", "activity":
		return cmdUsage(homeOverride, rest)
	case "check-updates", "outdated":
		return cmdCheckUpdates(homeOverride, rest)
	case "sync":
		return cmdSync(homeOverride, rest)
	case "export":
		return cmdExport(homeOverride, rest)
	case "diff":
		return cmdDiff(homeOverride, rest)
	case "apply":
		return cmdApply(homeOverride, rest)
	case "heal":
		return cmdHeal(homeOverride, rest)
	case "version", "-v", "--version":
		fmt.Printf("kitatlas %s\n", version)
		return 0
	case "help", "-h", "--help":
		printHelp()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\nRun `kitatlas help` to see available commands.\n", cmd)
		return 2
	}
}

func cmdScan(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output raw JSON report")
	ws := fs.String("workspace", "", "Workspace directory to scan (default: current directory)")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return 2
	}

	st, cfg, homeDir, wsDir, err := initContext(homeOverride, *ws)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	res, err := scanner.RunAll(context.Background(), scanner.Options{
		HomeDir:      homeDir,
		WorkspaceDir: wsDir,
		Config:       cfg,
	}, scanner.DefaultScanners())
	if err != nil {
		fmt.Fprintf(os.Stderr, "scan failed: %v\n", err)
		return 1
	}

	if err := st.SaveSnapshot(res.Assets); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not save snapshot: %v\n", err)
	}

	allAssets, err := st.LoadAll()
	if err != nil {
		allAssets = res.Assets
	}
	auditRep := engine.Audit(allAssets)
	docRep := engine.Doctor(allAssets)

	if *asJSON {
		out := map[string]any{
			"version":     version,
			"store_home":  st.HomeDir,
			"duration_ms": res.DurationMS,
			"harnesses":   res.Harnesses,
			"warnings":    res.Warnings,
			"audit":       auditRep,
			"doctor":      docRep,
			"assets":      allAssets,
		}
		printJSON(out, true)
		return 0
	}

	renderScanDashboard(st.HomeDir, res, auditRep, docRep)
	return 0
}

func cmdFind(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	aiMode := fs.Bool("ai", false, "Ultra-compact JSON output optimized for minimal LLM token usage")
	full := fs.Bool("full", false, "Include uninstall steps, install method, installed_by, and notes in --ai mode")
	fresh := fs.Bool("fresh", false, "Run a live read-only scan before searching")
	asJSON := fs.Bool("json", false, "Full JSON output")
	kind := fs.String("kind", "", "Filter by kind (skill|mcp|plugin|rule|runtime|app|script|service)")
	harness := fs.String("harness", "", "Filter by harness (antigravity|codex|claude-code|cursor|local)")
	limit := fs.Int("limit", 0, "Max results (default: 5 in --ai mode, 25 in human mode)")
	all := fs.Bool("all", false, "Include disabled assets")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"ai": true, "full": true, "fresh": true, "json": true, "all": true})); err != nil {
		return 2
	}

	var (
		assets []model.Asset
		err    error
	)
	if *fresh {
		assets, err = loadFreshAssets(homeOverride)
	} else {
		assets, err = loadAssetsOrQuickScan(homeOverride)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	maxHits := *limit
	if maxHits <= 0 {
		if *aiMode {
			maxHits = 5
		} else {
			maxHits = 25
		}
	}

	hits, total := engine.Find(assets, engine.FindOptions{
		Query:           query,
		Kind:            *kind,
		Harness:         *harness,
		Limit:           maxHits,
		IncludeDisabled: *all,
	})

	if *aiMode {
		printJSON(engine.ToCompact(query, hits, total, *full), false)
		return 0
	}
	if *asJSON {
		printJSON(map[string]any{"query": query, "total": total, "hits": hits}, true)
		return 0
	}

	renderFindTable(query, hits, total)
	return 0
}

func cmdShow(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	aiMode := fs.Bool("ai", false, "Compact JSON including uninstall steps & lifecycle metadata")
	asJSON := fs.Bool("json", false, "Full JSON record")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"ai": true, "json": true})); err != nil {
		return 2
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, "usage: kitatlas show <id-or-name> [--ai]")
		return 2
	}
	asset, err := resolveSingleAsset(homeOverride, query)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if *aiMode {
		printJSON(engine.ToCompact(query, []model.Asset{*asset}, 1, true), false)
		return 0
	}
	if *asJSON {
		printJSON(asset, true)
		return 0
	}
	renderAssetDetail(*asset)
	return 0
}

func cmdUninstall(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	execYes := fs.Bool("yes", false, "Execute the safe uninstall plan immediately (moves files to OS Trash / backs up MCP configs)")
	cleanRecord := fs.Bool("clean-record", false, "Remove the manual registry entry after you have uninstalled the software")
	asJSON := fs.Bool("json", false, "Output uninstall plan/result as JSON")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"yes": true, "clean-record": true, "json": true})); err != nil {
		return 2
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		fmt.Fprintln(os.Stderr, "usage: kitatlas uninstall <id-or-name> [--yes] [--clean-record]")
		return 2
	}

	asset, err := resolveSingleAsset(homeOverride, query)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	st, err := store.Open(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	homeDir, _ := os.UserHomeDir()
	uOpts := uninstaller.Options{HomeDir: homeDir, StoreHome: st.HomeDir}
	plan := uninstaller.BuildDeepPlan(context.Background(), *asset, uOpts)

	if *execYes {
		res, uerr := uninstaller.Execute(context.Background(), *asset, uOpts)
		if uerr != nil {
			fmt.Fprintf(os.Stderr, "uninstall failed: %v\n", uerr)
			return 1
		}
		_, _, _ = st.RemoveManual(asset.ID)
		refreshSnapshotQuiet(homeOverride)
		if *asJSON {
			printJSON(map[string]any{"ok": true, "plan": plan, "result": res}, true)
			return 0
		}
		fmt.Printf("%s %s\n", cGreen("✔"), res.MessageEN)
		if res.BackupPath != "" {
			fmt.Printf("  %s %s\n", cDim("Backup:"), res.BackupPath)
		}
		if res.EnvBackupPath != "" {
			fmt.Printf("  %s %s\n", cDim("Env Backup:"), res.EnvBackupPath)
		}
		if len(res.Steps) > 0 {
			for _, step := range res.Steps {
				mark := cGreen("✔")
				if !step.OK {
					mark = cRed("✖")
				}
				fmt.Printf("  %s %s\n", mark, step.Label)
			}
		}
		if len(res.EnvHint) > 0 {
			fmt.Printf("  %s Review env var(s): %s\n", cYellow("!"), strings.Join(res.EnvHint, ", "))
		}
		return 0
	}

	cleaned := false
	removedID := ""
	if *cleanRecord {
		removedID, cleaned, err = st.RemoveManual(asset.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error cleaning record: %v\n", err)
			return 1
		}
	}

	if *asJSON {
		payload := map[string]any{
			"id":             asset.ID,
			"name":           asset.Name,
			"path":           asset.Path,
			"install_method": asset.InstallMethod,
			"installed_by":   asset.InstalledBy,
			"uninstall":      asset.Uninstall,
			"env_keys":       asset.EnvKeys,
			"notes":          asset.Notes,
			"plan":           plan,
		}
		if *cleanRecord {
			payload["cleaned_record"] = cleaned
			if removedID != "" {
				payload["removed_id"] = removedID
			}
		}
		printJSON(payload, true)
		return 0
	}

	renderUninstallGuide(*asset, plan)
	if *cleanRecord {
		if cleaned {
			fmt.Printf("%s Removed %s from registry.json\n", cGreen("✔"), removedID)
		} else {
			fmt.Printf("%s Entry %s is auto-discovered; run `kitatlas scan` after uninstalling to refresh the snapshot.\n", cDim("•"), asset.ID)
		}
	}
	return 0
}

func cmdAdd(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	name := fs.String("name", "", "Asset display name (required)")
	kind := fs.String("kind", "app", "Asset kind (runtime|app|script|service|skill|mcp|plugin|rule)")
	path := fs.String("path", "", "Physical path or URL (required)")
	rootDir := fs.String("root", "", "True installation root folder (auto-inferred if omitted)")
	installCmd := fs.String("install-cmd", "", "Original install command (automatically redacted)")
	summary := fs.String("summary", "", "Short one-line description")
	usage := fs.String("usage", "", "Exact launch/usage command")
	uninstall := fs.String("uninstall", "", "Exact cleanup/uninstall steps (never auto-executed blindly)")
	method := fs.String("method", "", "Install method (winget|scoop|brew|npm-global|uv-tool|zip-extract|git-clone|ai-script|manual)")
	installedBy := fs.String("installed-by", "", "Who installed it (antigravity|codex|claude-code|cursor|manual)")
	notes := fs.String("notes", "", "Extra setup notes, ports, or prerequisites")
	tags := fs.String("tags", "", "Comma-separated search tags")
	envKeys := fs.String("env", "", "Comma-separated required env var NAMES (never values)")
	harness := fs.String("harness", "local", "Owner harness (default: local)")
	id := fs.String("id", "", "Optional custom stable ID")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
		return 2
	}
	if extra := fs.Args(); len(extra) > 0 {
		fmt.Fprintf(os.Stderr, "error: unexpected extra arguments %q — wrap paths or values containing spaces in quotes (e.g. --uninstall \"C:\\Program Files\\...\\uninstall.exe\")\n", strings.Join(extra, " "))
		return 2
	}

	if strings.TrimSpace(*name) == "" || strings.TrimSpace(*path) == "" {
		fmt.Fprintln(os.Stderr, "error: --name and --path are required")
		fmt.Fprintln(os.Stderr, "example: kitatlas add --name \"FFmpeg\" --kind app --path \"D:\\Tools\\ffmpeg\" --usage \"ffmpeg -version\" --uninstall \"Delete D:\\Tools\\ffmpeg\"")
		return 2
	}
	if !model.ValidKind(*kind) {
		fmt.Fprintf(os.Stderr, "error: invalid --kind %q (valid: skill, mcp, plugin, rule, runtime, app, script, service)\n", *kind)
		return 2
	}

	st, cfg, homeDir, _, err := initContext(homeOverride, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	extraRedact, err := redact.CompileExtra(cfg.ExtraRedactPatterns)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: invalid extra_redact_patterns: %v\n", err)
		return 1
	}

	assetID := strings.TrimSpace(*id)
	if assetID == "" {
		assetID = model.MakeID(*harness, model.AssetKind(*kind), *name)
	}
	sum := strings.TrimSpace(*summary)
	if sum == "" {
		sum = *name + " (" + *kind + ")"
	}

	cleanPath := strings.TrimSpace(*path)
	if !strings.HasPrefix(cleanPath, "http://") && !strings.HasPrefix(cleanPath, "https://") {
		cleanPath = filepath.Clean(cleanPath)
	}
	cleanRoot := strings.TrimSpace(*rootDir)
	if cleanRoot != "" && !strings.HasPrefix(cleanRoot, "http://") && !strings.HasPrefix(cleanRoot, "https://") {
		cleanRoot = filepath.Clean(cleanRoot)
	}

	nowTS := model.NowRFC3339()
	asset := model.Asset{
		ID:            assetID,
		SchemaVersion: model.CurrentSchemaVersion,
		Name:          strings.TrimSpace(*name),
		Kind:          model.AssetKind(*kind),
		Source:        "manual",
		Harness:       strings.TrimSpace(*harness),
		Scope:         "global",
		Path:          cleanPath,
		InstallRoot:   cleanRoot,
		InstallCmd:    strings.TrimSpace(*installCmd),
		InstalledAt:   nowTS,
		Enabled:       true,
		Summary:       model.TruncateSummary(sum, 140),
		Usage:         strings.TrimSpace(*usage),
		Uninstall:     strings.TrimSpace(*uninstall),
		InstallMethod: strings.TrimSpace(*method),
		InstalledBy:   strings.TrimSpace(*installedBy),
		Notes:         strings.TrimSpace(*notes),
		Tags:          splitCSV(*tags),
		EnvKeys:       splitCSV(*envKeys),
		UpdatedAt:     nowTS,
	}
	if asset.InstallRoot == "" {
		res := sysprobe.ResolveInstallRoot(asset, homeDir, st.HomeDir)
		if res.IsDir && !res.IsProtected && res.Root != "" {
			asset.InstallRoot = res.Root
		}
	}
	redact.SanitizeAsset(&asset, extraRedact)

	if err := st.UpsertManual(asset); err != nil {
		fmt.Fprintf(os.Stderr, "error saving registry: %v\n", err)
		return 1
	}

	fmt.Printf("%s Registered %s (%s)\n", cGreen("✔"), cBold(asset.ID), asset.Path)
	if _, serr := os.Stat(asset.Path); serr != nil && !strings.HasPrefix(asset.Path, "http") {
		fmt.Printf("%s Note: path does not currently exist on disk.\n", cYellow("⚠"))
	}
	return 0
}

func cmdRemove(homeOverride string, args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kitatlas rm <asset-id-or-name>")
		return 2
	}
	st, err := store.Open(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	query := strings.TrimSpace(strings.Join(args, " "))
	removedID, ok, err := st.RemoveManual(query)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if ok {
		// Also prune any stale auto snapshot entry sharing the same ID so it does not ghost-reappear.
		if snap, serr := st.LoadSnapshot(); serr == nil {
			for _, a := range snap {
				if a.ID == removedID && !engine.PathReachable(a.Path) {
					_, _, _ = st.RemoveSnapshot(a.ID)
					break
				}
			}
		}
		fmt.Printf("%s Removed %s from registry.json\n", cGreen("✔"), removedID)
		return 0
	}

	// Fallback: allow removing stale (missing-path) auto-discovered snapshot entries.
	if snap, serr := st.LoadSnapshot(); serr == nil {
		var matched *model.Asset
		for i := range snap {
			if snap[i].ID == query {
				matched = &snap[i]
				break
			}
		}
		if matched == nil {
			for i := range snap {
				if strings.EqualFold(snap[i].Name, query) {
					matched = &snap[i]
					break
				}
			}
		}
		if matched != nil {
			if !engine.PathReachable(matched.Path) {
				if _, removed, rerr := st.RemoveSnapshot(matched.ID); rerr != nil {
					fmt.Fprintf(os.Stderr, "error: %v\n", rerr)
					return 1
				} else if removed {
					fmt.Printf("%s Removed stale snapshot entry %s from snapshot.auto.json\n", cGreen("✔"), matched.ID)
					return 0
				}
			}
			fmt.Fprintf(os.Stderr, "Entry %q is auto-discovered and still exists on disk (%s); uninstall it first or adjust scan directories.\n", matched.ID, matched.Path)
			return 1
		}
	}

	fmt.Fprintf(os.Stderr, "No manual registry entry matched %q (auto-discovered items come from live configs).\n", query)
	return 1
}

func cmdAudit(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON audit report")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return 2
	}
	assets, err := loadAssetsOrQuickScan(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	rep := engine.Audit(assets)
	if *asJSON {
		printJSON(rep, true)
		return 0
	}
	renderAuditReport(rep)
	return 0
}

func cmdDoctor(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON health report")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return 2
	}
	assets, err := loadAssetsOrQuickScan(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	rep := engine.Doctor(assets)
	if *asJSON {
		printJSON(rep, true)
		return 0
	}
	renderDoctorReport(rep)
	for _, iss := range rep.Issues {
		if iss.Severity == "error" {
			return 1
		}
	}
	return 0
}

func cmdPlug(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("plug", flag.ContinueOnError)
	withMCP := fs.Bool("with-mcp", false, "Also register optional 2-tool stdio MCP server")
	noSidecar := fs.Bool("no-sidecar", false, "Skip Antigravity native Web UI sidecar panel")
	workspace := fs.Bool("workspace", false, "Install portable workspace-level plugin into current project")
	force := fs.Bool("force", false, "When using `plug all`, also configure harnesses not detected on this machine")
	dryRun := fs.Bool("dry-run", false, "Preview all planned file changes without writing to disk")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"with-mcp": true, "no-sidecar": true, "workspace": true, "force": true, "dry-run": true})); err != nil {
		return 2
	}
	if len(fs.Args()) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kitatlas plug <antigravity|codex|claude|cursor|all> [--with-mcp] [--no-sidecar] [--workspace] [--force] [--dry-run]")
		return 2
	}

	target := strings.ToLower(strings.TrimSpace(fs.Args()[0]))
	adapters, err := adapter.Resolve(target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}

	opts, err := buildPlugOptions(homeOverride, *workspace, *withMCP, *noSidecar, *dryRun)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	if target == "all" && !*workspace && !*force {
		statuses := inspectPlugStatus(opts.HomeDir)
		detectedMap := make(map[string]adapter.HarnessPlugStatus, len(statuses))
		for _, st := range statuses {
			detectedMap[normalizePlugKey(st.Harness)] = st
		}
		var filtered []adapter.Adapter
		var skipped []string
		for _, ad := range adapters {
			st, ok := detectedMap[normalizePlugKey(ad.ID())]
			if ok && (st.Detected || st.Plugged) {
				filtered = append(filtered, ad)
			} else {
				skipped = append(skipped, ad.ID())
			}
		}
		if len(skipped) > 0 {
			fmt.Printf("Skipped %d harness(es) not detected on this machine: %s (pass --force or plug individually to override)\n", len(skipped), strings.Join(skipped, ", "))
		}
		if len(filtered) == 0 {
			fmt.Println("No supported AI harnesses detected on this machine. Run `kitatlas plug <antigravity|codex|claude|cursor>` or `kitatlas plug all --force` to configure explicitly.")
			return 0
		}
		adapters = filtered
	}

	for _, ad := range adapters {
		acts, err := ad.Plug(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error plugging %s: %v\n", ad.ID(), err)
			return 1
		}
		renderPlugActions(ad.ID(), acts, *dryRun, false)
	}
	return 0
}

var inspectPlugStatus = adapter.InspectStatus

func normalizePlugKey(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "agy", "antigravity":
		return "antigravity"
	case "claude", "claude-code":
		return "claude"
	default:
		return strings.ToLower(strings.TrimSpace(id))
	}
}

func cmdUnplug(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("unplug", flag.ContinueOnError)
	workspace := fs.Bool("workspace", false, "Remove workspace-level plugin from current project")
	dryRun := fs.Bool("dry-run", false, "Preview all planned removals without touching disk")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"workspace": true, "dry-run": true})); err != nil {
		return 2
	}
	if len(fs.Args()) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kitatlas unplug <antigravity|codex|claude|cursor|all> [--workspace] [--dry-run]")
		return 2
	}

	adapters, err := adapter.Resolve(fs.Args()[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 2
	}

	opts, err := buildPlugOptions(homeOverride, *workspace, false, false, *dryRun)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	for _, ad := range adapters {
		acts, err := ad.Unplug(opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error unplugging %s: %v\n", ad.ID(), err)
			return 1
		}
		renderPlugActions(ad.ID(), acts, *dryRun, true)
	}
	return 0
}

func cmdHook(homeOverride string, args []string) int {
	if len(args) < 2 {
		_, _ = fmt.Fprintln(os.Stdout, "{}")
		return 0
	}
	st, err := store.Open(homeOverride)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stdout, "{}")
		return 0
	}
	_ = hook.Handle(hook.HandleOptions{
		Harness:    args[0],
		Event:      args[1],
		StoreHome:  st.HomeDir,
		BinaryPath: currentExecutablePath(),
		PinHome:    strings.TrimSpace(homeOverride) != "",
		OnExtensionChange: func() {
			refreshSnapshotQuiet(homeOverride)
		},
	}, os.Stdin, os.Stdout)
	return 0
}

func currentExecutablePath() string {
	exe, err := os.Executable()
	if err != nil {
		return "kitatlas"
	}
	if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = realExe
	}
	return filepath.Clean(exe)
}

func refreshSnapshotQuiet(homeOverride string) {
	st, cfg, homeDir, wsDir, err := initContext(homeOverride, "")
	if err != nil {
		return
	}
	res, err := scanner.RunAll(context.Background(), scanner.Options{
		HomeDir:      homeDir,
		WorkspaceDir: wsDir,
		Config:       cfg,
	}, scanner.DefaultScanners())
	if err != nil {
		return
	}
	_ = st.SaveSnapshot(res.Assets)
}

func cmdMCP(homeOverride string, args []string) int {
	debug.SetMemoryLimit(48 << 20)
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	uiOnly := fs.Bool("ui-only", false, "Expose only the MCP App dashboard entrypoint (~35 tokens) and app-only UI bridge (0 model tokens)")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"ui-only": true})); err != nil {
		return 2
	}
	st, err := store.Open(homeOverride)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if err := mcp.ServeWithOptions(mcp.ServeOptions{
		StoreHome: st.HomeDir,
		Version:   version,
		UIOnly:    *uiOnly,
	}, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "mcp error: %v\n", err)
		return 1
	}
	return 0
}

func cmdUI(homeOverride string, args []string) int {
	debug.SetMemoryLimit(48 << 20)
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	sidecar := fs.Bool("sidecar", false, "Run in Antigravity native sidecar mode (reads ANTIGRAVITY_SIDECAR_WEB_PORT & UI_TOKEN)")
	port := fs.Int("port", 0, "Local loopback port on 127.0.0.1 (default: 0 = ephemeral free port)")
	noOpen := fs.Bool("no-open", false, "Do not auto-open the system browser")
	ws := fs.String("workspace", "", "Default workspace directory for scans")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"sidecar": true, "no-open": true})); err != nil {
		return 2
	}

	listenPort := *port
	token := ""
	if *sidecar {
		if listenPort == 0 {
			p, err := ui.ParseSidecarPort(os.Getenv("ANTIGRAVITY_SIDECAR_WEB_PORT"))
			if err != nil {
				fmt.Fprintf(os.Stderr, "sidecar error: %v (ANTIGRAVITY_SIDECAR_WEB_PORT required)\n", err)
				return 1
			}
			listenPort = p
		}
		token = strings.TrimSpace(os.Getenv("ANTIGRAVITY_SIDECAR_UI_TOKEN"))
		if token == "" {
			fmt.Fprintln(os.Stderr, "sidecar error: ANTIGRAVITY_SIDECAR_UI_TOKEN is required")
			return 1
		}
	}

	wsDir := strings.TrimSpace(*ws)
	if wsDir == "" {
		wsDir, _ = os.Getwd()
	}

	srv, err := ui.NewServer(ui.Options{
		StoreHome:    homeOverride,
		Version:      version,
		Port:         listenPort,
		Token:        token,
		SidecarMode:  *sidecar,
		WorkspaceDir: wsDir,
		NoOpen:       *noOpen || *sidecar,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ui error: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.ListenAndServe(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "ui server error: %v\n", err)
		return 1
	}
	return 0
}

func cmdUpdate(homeOverride string, args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "Only check for a newer GitHub Release without installing")
	asJSON := fs.Bool("json", false, "Output raw JSON result")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"check": true, "json": true})); err != nil {
		return 2
	}

	timeout := 180 * time.Second
	if *checkOnly {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	opts := updater.Options{
		CurrentVersion: version,
		BinaryPath:     currentExecutablePath(),
	}
	if *checkOnly {
		res, err := updater.CheckLatest(ctx, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "update check failed: %v\n", err)
			return 1
		}
		if *asJSON {
			printJSON(res, true)
			return 0
		}
		fmt.Println(res.Message)
		if res.HasUpdate {
			fmt.Printf("Release: %s\nRun `kitatlas update` to install (SHA-256 verified).\n", res.ReleaseURL)
		}
		return 0
	}

	res, err := updater.ApplyUpdate(ctx, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "update failed: %v\n", err)
		return 1
	}
	if res.Updated {
		refreshPluggedHarnesses(homeOverride, res.NewVersion, res.BinaryPath)
	}
	if *asJSON {
		printJSON(res, true)
		return 0
	}
	fmt.Println(res.Message)
	if res.Updated {
		fmt.Printf("Binary:  %s\nRelease: %s\n", res.BinaryPath, res.ReleaseURL)
	}
	return 0
}

func refreshPluggedHarnesses(homeOverride, newVersion, binPath string) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return
	}
	st, err := store.Open(homeOverride)
	if err != nil {
		return
	}
	for _, ps := range adapter.InspectStatus(homeDir) {
		if !ps.Plugged {
			continue
		}
		ads, err := adapter.Resolve(ps.Harness)
		if err != nil {
			continue
		}
		for _, ad := range ads {
			pOpts := adapter.PlugOptions{
				HomeDir:    homeDir,
				BinaryPath: binPath,
				StoreHome:  st.HomeDir,
				Version:    newVersion,
			}
			if ad.ID() == "antigravity" {
				pOpts.WithMCP, pOpts.NoSidecar = adapter.InferAntigravityPlugMode(homeDir)
			}
			_, _ = ad.Plug(pOpts)
		}
	}
}

func buildPlugOptions(homeOverride string, workspace, withMCP, noSidecar, dryRun bool) (adapter.PlugOptions, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return adapter.PlugOptions{}, err
	}
	opts := adapter.PlugOptions{
		HomeDir:   homeDir,
		Version:   version,
		WithMCP:   withMCP,
		NoSidecar: noSidecar,
		DryRun:    dryRun,
	}
	if workspace {
		wsDir, err := os.Getwd()
		if err != nil {
			return adapter.PlugOptions{}, err
		}
		opts.WorkspaceDir = wsDir
		opts.BinaryPath = "kitatlas"
	} else {
		exe, err := os.Executable()
		if err == nil {
			if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
				exe = realExe
			}
			opts.BinaryPath = filepath.Clean(exe)
		} else {
			opts.BinaryPath = "kitatlas"
		}
		st, err := store.Open(homeOverride)
		if err != nil {
			return adapter.PlugOptions{}, err
		}
		opts.StoreHome = st.HomeDir
	}
	return opts, nil
}

func initContext(homeOverride, workspaceFlag string) (*store.Store, model.Config, string, string, error) {
	st, err := store.Open(homeOverride)
	if err != nil {
		return nil, model.Config{}, "", "", err
	}
	cfg, err := st.LoadConfig()
	if err != nil {
		return nil, model.Config{}, "", "", err
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, model.Config{}, "", "", err
	}
	wsDir := strings.TrimSpace(workspaceFlag)
	if wsDir == "" {
		wsDir, _ = os.Getwd()
	}
	return st, cfg, homeDir, wsDir, nil
}

func loadFreshAssets(homeOverride string) ([]model.Asset, error) {
	st, cfg, homeDir, wsDir, err := initContext(homeOverride, "")
	if err != nil {
		return nil, err
	}
	res, err := scanner.RunAll(context.Background(), scanner.Options{
		HomeDir:      homeDir,
		WorkspaceDir: wsDir,
		Config:       cfg,
	}, scanner.DefaultScanners())
	if err != nil {
		return nil, err
	}
	_ = st.SaveSnapshot(res.Assets)
	all, err := st.LoadAll()
	if err != nil {
		return res.Assets, nil
	}
	return all, nil
}

func loadAssetsOrQuickScan(homeOverride string) ([]model.Asset, error) {
	st, cfg, homeDir, wsDir, err := initContext(homeOverride, "")
	if err != nil {
		return nil, err
	}
	assets, err := st.LoadAll()
	if err != nil {
		return nil, err
	}
	if len(assets) > 0 {
		return assets, nil
	}
	res, err := scanner.RunAll(context.Background(), scanner.Options{
		HomeDir:      homeDir,
		WorkspaceDir: wsDir,
		Config:       cfg,
	}, scanner.DefaultScanners())
	if err != nil {
		return nil, err
	}
	return res.Assets, nil
}

func resolveSingleAsset(homeOverride, query string) (*model.Asset, error) {
	assets, err := loadAssetsOrQuickScan(homeOverride)
	if err != nil {
		return nil, err
	}
	for i := range assets {
		if assets[i].ID == query || strings.EqualFold(assets[i].Name, query) {
			return &assets[i], nil
		}
	}
	hits, _ := engine.Find(assets, engine.FindOptions{Query: query, Limit: 1, IncludeDisabled: true})
	if len(hits) == 0 {
		return nil, fmt.Errorf("no asset matched %q", query)
	}
	return &hits[0], nil
}

// extractGlobalHome parses `--home <dir>` or `--home=<dir>` anywhere in args so all subcommands honor it.
func extractGlobalHome(args []string) (string, []string, error) {
	var home string
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--home" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", nil, fmt.Errorf("--home requires a directory path")
			}
			home = args[i+1]
			i++
			continue
		}
		if strings.HasPrefix(arg, "--home=") {
			home = strings.TrimPrefix(arg, "--home=")
			if strings.TrimSpace(home) == "" {
				return "", nil, fmt.Errorf("--home requires a directory path")
			}
			continue
		}
		out = append(out, arg)
	}
	return strings.TrimSpace(home), out, nil
}

// reorderFlags lets users pass positional arguments before or after flags with Go's stdlib flag package.
func reorderFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			flags = append(flags, arg)
			if !strings.Contains(arg, "=") {
				name := strings.TrimLeft(arg, "-")
				isBool := name == "h" || name == "help" || (boolFlags != nil && boolFlags[name])
				if !isBool && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
		} else {
			pos = append(pos, arg)
		}
	}
	return append(flags, pos...)
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func printJSON(v any, indent bool) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	_ = enc.Encode(v)
}
