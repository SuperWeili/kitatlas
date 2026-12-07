package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/store"
)

var version = "0.1.0-dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printHelp()
		return 0
	}
	cmd := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]

	switch cmd {
	case "scan":
		return cmdScan(rest)
	case "find", "search", "ls":
		return cmdFind(rest)
	case "add", "register":
		return cmdAdd(rest)
	case "rm", "remove", "del":
		return cmdRemove(rest)
	case "audit":
		return cmdAudit(rest)
	case "doctor", "check":
		return cmdDoctor(rest)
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

func cmdScan(args []string) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output raw JSON report")
	ws := fs.String("workspace", "", "Workspace directory to scan (default: current directory)")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return 2
	}

	st, cfg, homeDir, wsDir, err := initContext(*ws)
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

func cmdFind(args []string) int {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	aiMode := fs.Bool("ai", false, "Ultra-compact JSON output optimized for minimal LLM token usage")
	asJSON := fs.Bool("json", false, "Full JSON output")
	kind := fs.String("kind", "", "Filter by kind (skill|mcp|plugin|rule|runtime|app|script|service)")
	harness := fs.String("harness", "", "Filter by harness (antigravity|codex|claude-code|cursor|local)")
	limit := fs.Int("limit", 0, "Max results (default: 5 in --ai mode, 25 in human mode)")
	all := fs.Bool("all", false, "Include disabled assets")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"ai": true, "json": true, "all": true})); err != nil {
		return 2
	}

	assets, err := loadAssetsOrQuickScan()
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
		printJSON(engine.ToCompact(query, hits, total), false)
		return 0
	}
	if *asJSON {
		printJSON(map[string]any{"query": query, "total": total, "hits": hits}, true)
		return 0
	}

	renderFindTable(query, hits, total)
	return 0
}

func cmdAdd(args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	name := fs.String("name", "", "Asset display name (required)")
	kind := fs.String("kind", "app", "Asset kind (runtime|app|script|service|skill|mcp|plugin|rule)")
	path := fs.String("path", "", "Physical path or URL (required)")
	summary := fs.String("summary", "", "Short one-line description")
	usage := fs.String("usage", "", "Exact launch/usage command")
	tags := fs.String("tags", "", "Comma-separated search tags")
	envKeys := fs.String("env", "", "Comma-separated required env var NAMES (never values)")
	harness := fs.String("harness", "local", "Owner harness (default: local)")
	id := fs.String("id", "", "Optional custom stable ID")
	if err := fs.Parse(reorderFlags(args, nil)); err != nil {
		return 2
	}

	if strings.TrimSpace(*name) == "" || strings.TrimSpace(*path) == "" {
		fmt.Fprintln(os.Stderr, "error: --name and --path are required")
		fmt.Fprintln(os.Stderr, "example: kitatlas add --name \"JDK 17\" --kind runtime --path \"D:\\jdk17\\jdk-17.0.12\" --usage \"Set JAVA_HOME\" --tags java,jdk")
		return 2
	}
	if !model.ValidKind(*kind) {
		fmt.Fprintf(os.Stderr, "error: invalid --kind %q (valid: skill, mcp, plugin, rule, runtime, app, script, service)\n", *kind)
		return 2
	}

	st, cfg, _, _, err := initContext("")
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

	asset := model.Asset{
		ID:            assetID,
		SchemaVersion: model.CurrentSchemaVersion,
		Name:          strings.TrimSpace(*name),
		Kind:          model.AssetKind(*kind),
		Source:        "manual",
		Harness:       strings.TrimSpace(*harness),
		Scope:         "global",
		Path:          cleanPath,
		Enabled:       true,
		Summary:       model.TruncateSummary(sum, 140),
		Usage:         strings.TrimSpace(*usage),
		Tags:          splitCSV(*tags),
		EnvKeys:       splitCSV(*envKeys),
		UpdatedAt:     model.NowRFC3339(),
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

func cmdRemove(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kitatlas rm <asset-id-or-name>")
		return 2
	}
	st, err := store.Open("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	removedID, ok, err := st.RemoveManual(strings.Join(args, " "))
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if !ok {
		fmt.Fprintf(os.Stderr, "No manual registry entry matched %q (auto-discovered items come from live configs).\n", strings.Join(args, " "))
		return 1
	}
	fmt.Printf("%s Removed %s from registry.json\n", cGreen("✔"), removedID)
	return 0
}

func cmdAudit(args []string) int {
	fs := flag.NewFlagSet("audit", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON audit report")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return 2
	}
	assets, err := loadAssetsOrQuickScan()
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

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON health report")
	if err := fs.Parse(reorderFlags(args, map[string]bool{"json": true})); err != nil {
		return 2
	}
	assets, err := loadAssetsOrQuickScan()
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
	if len(rep.Issues) > 0 {
		for _, iss := range rep.Issues {
			if iss.Severity == "error" {
				return 1
			}
		}
	}
	return 0
}

func initContext(workspaceFlag string) (*store.Store, model.Config, string, string, error) {
	st, err := store.Open("")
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

func loadAssetsOrQuickScan() ([]model.Asset, error) {
	st, cfg, homeDir, wsDir, err := initContext("")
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
	// First-run convenience: execute a fast read-only scan in memory if no snapshot exists yet.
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
				if !boolFlags[name] && i+1 < len(args) {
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
