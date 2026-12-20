package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/adapter"
	"github.com/SuperWeili/kitatlas/internal/engine"
	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/scanner"
	"github.com/SuperWeili/kitatlas/internal/uninstaller"
)

func useColor() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

func wrap(code, s string) string {
	if !useColor() {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func cBold(s string) string   { return wrap("1", s) }
func cDim(s string) string    { return wrap("2", s) }
func cCyan(s string) string   { return wrap("36", s) }
func cGreen(s string) string  { return wrap("32", s) }
func cYellow(s string) string { return wrap("33", s) }
func cRed(s string) string    { return wrap("31", s) }

func printHelp() {
	fmt.Printf(`%s  %s
Local-First AI & Dev Asset Atlas — fast discovery, zero secrets, minimal tokens.

%s
  kitatlas scan [--json] [--workspace DIR]       Read-only full scan & X-ray summary
  kitatlas find [QUERY] [--ai] [--full] [--fresh] Fast lookup (--ai = ~65 token JSON)
  kitatlas show <ID|NAME> [--ai]                 Full asset details (usage, uninstall, notes)
  kitatlas uninstall <ID|NAME> [--yes]           Preview or execute safe one-click uninstall (Trash / .bak)
  kitatlas add --name N --path P [OPTIONS]       Register app/runtime/script (+ --uninstall)
  kitatlas rm <ID|NAME>                          Remove a manually registered entry
  kitatlas audit [--json]                        Inspect baseline token bloat & duplicate MCPs
  kitatlas doctor [--json]                       Check broken paths & secret hygiene
  kitatlas plug <agy|codex|claude|cursor|all>    Install native AI plugin (--dry-run, --force, --with-mcp, --no-sidecar)
  kitatlas unplug <agy|codex|claude|cursor|all>  Cleanly remove KitAtlas plugin
  kitatlas sync --from A --to B [OPTIONS]        Sync Skills (direct copy) & MCPs (JSON<->TOML) across harnesses
  kitatlas export [-o bundle.yaml] [OPTIONS]     Export zero-secret portable environment manifest
  kitatlas diff <bundle.yaml> [--prompt]         Compare bundle against this machine & generate Agent prompt
  kitatlas apply <bundle.yaml> [--yes]           Execute whitelisted cross-OS installs & MCP placeholders
  kitatlas heal [--yes]                          Detect & repair drifted software version paths
  kitatlas ui [--port N] [--no-open] [--sidecar] Launch embedded local dashboard (0 LLM tokens)
  kitatlas mcp                                   Run optional minimal 2-tool stdio MCP server
  kitatlas update [--check] [--json]             Check or install SHA-256 verified GitHub Release
  kitatlas usage [--idle-days N] [--json]        Analyze asset usage frequency & idle context overhead
  kitatlas check-updates [--force] [--json]      Check upstream updates & What's New for skills/plugins/npm
  kitatlas version                               Print version

%s
  --home DIR       Override store directory (takes precedence over KITATLAS_HOME)
  KITATLAS_HOME    Custom data directory (default: ~/.kitatlas)
  NO_COLOR         Disable ANSI colors
`, cBold(cCyan("KitAtlas")), cDim("v"+version), cBold("COMMANDS"), cBold("GLOBAL FLAGS & ENV"))
}

func renderScanDashboard(storeHome string, res scanner.Result, audit engine.AuditReport, doc engine.DoctorReport) {
	line := strings.Repeat("─", 70)
	fmt.Printf("\n  %s %s  %s\n", cBold(cCyan("KitAtlas")), cDim("v"+version), cDim("• Local-First AI & Dev Asset Atlas"))
	fmt.Printf("  %s\n", cDim(line))

	harnessesText := "none detected (local runtimes only)"
	if len(res.Harnesses) > 0 {
		harnessesText = strings.Join(res.Harnesses, ", ")
	}
	fmt.Printf("  %s Harnesses: %s\n", cGreen("✔"), cBold(harnessesText))
	fmt.Printf("  %s Indexed %s assets in %dms %s\n",
		cGreen("✔"), cBold(fmt.Sprintf("%d", audit.TotalAssets)), res.DurationMS,
		cDim("(100% Read-Only • Zero Secrets Stored)"))
	fmt.Printf("  %s Store: %s\n\n", cDim("•"), cDim(storeHome))

	errCount := 0
	for _, iss := range doc.Issues {
		if iss.Severity == "error" {
			errCount++
		}
	}

	// Pad plain strings BEFORE applying ANSI bold escapes so columns align identically in color & plain terminals.
	fmt.Printf("  %s  %s\n", cBold(fmt.Sprintf("%-34s", "ASSET SUMMARY")), cBold("TOKEN & HEALTH AUDIT"))
	fmt.Printf("  ├─ Skills ............. %-10d  %s Rules (always-on):  ~%d tokens/turn\n",
		audit.CountsByKind[model.KindSkill], cYellow("•"), audit.TotalRuleTokens)
	fmt.Printf("  ├─ MCP Servers ........ %-10d  %s MCP baseline est.:  ~%d tokens/session\n",
		audit.CountsByKind[model.KindMCP], cYellow("•"), audit.TotalMCPTokens)
	fmt.Printf("  ├─ Plugins & Rules .... %-10d  %s Skill metadata:     ~%d tokens/turn\n",
		audit.CountsByKind[model.KindPlugin]+audit.CountsByKind[model.KindRule], cCyan("•"), audit.TotalSkillMetaTokens)
	fmt.Printf("  ├─ Local Runtimes ..... %-10d  %s Duplicate MCP/Skill: %d / %d\n",
		audit.CountsByKind[model.KindRuntime], statusMark(len(audit.DuplicateMCPs) == 0 && len(audit.DuplicateSkills) == 0),
		len(audit.DuplicateMCPs), len(audit.DuplicateSkills))
	fmt.Printf("  └─ Apps/Scripts/Svcs .. %-10d  %s Broken/Error paths: %d\n\n",
		audit.CountsByKind[model.KindApp]+audit.CountsByKind[model.KindScript]+audit.CountsByKind[model.KindService],
		statusMark(errCount == 0), errCount)

	if len(res.Warnings) > 0 {
		for _, w := range res.Warnings {
			fmt.Printf("  %s %s\n", cYellow("⚠"), w)
		}
		fmt.Println()
	}

	fmt.Printf("  %s\n", cDim("Next:  kitatlas ui  |  kitatlas find <query> [--ai]  |  kitatlas plug antigravity --dry-run"))
	fmt.Println()
}

func statusMark(ok bool) string {
	if ok {
		return cGreen("✔")
	}
	return cRed("✖")
}

func renderFindTable(query string, hits []model.Asset, total int) {
	if len(hits) == 0 {
		fmt.Printf("No matching assets for %q. Try `kitatlas scan` or `kitatlas add`.\n", query)
		return
	}
	header := fmt.Sprintf("Found %d asset(s)", total)
	if query != "" {
		header += fmt.Sprintf(" matching %q", query)
	}
	if len(hits) < total {
		header += fmt.Sprintf(" (showing top %d)", len(hits))
	}
	fmt.Printf("\n%s\n%s\n", cBold(header), cDim(strings.Repeat("─", 70)))

	for _, a := range hits {
		badge := fmt.Sprintf("[%s/%s]", a.Harness, a.Kind)
		status := cGreen("●")
		if !a.Enabled {
			status = cDim("○")
		}
		fmt.Printf("%s %s %s  %s\n", status, cBold(a.Name), cCyan(badge), cDim(a.ID))
		if a.Summary != "" {
			fmt.Printf("  %s\n", a.Summary)
		}
		fmt.Printf("  %s %s\n", cDim("Path     :"), a.Path)
		if a.Usage != "" {
			fmt.Printf("  %s %s\n", cDim("Usage    :"), a.Usage)
		}
		if a.Uninstall != "" {
			fmt.Printf("  %s %s\n", cDim("Uninstall:"), a.Uninstall)
		}
		if len(a.EnvKeys) > 0 {
			fmt.Printf("  %s %s\n", cDim("Env      :"), strings.Join(a.EnvKeys, ", "))
		}
		fmt.Println()
	}
}

func renderAssetDetail(a model.Asset) {
	fmt.Printf("\n%s %s  %s\n%s\n", cBold(cCyan(a.Name)), cDim("["+a.Harness+"/"+string(a.Kind)+"]"), cDim(a.ID), cDim(strings.Repeat("─", 70)))
	fmt.Printf("  %-14s %s\n", cDim("Source:"), a.Source+" ("+a.Scope+")")
	fmt.Printf("  %-14s %s\n", cDim("Path:"), a.Path)
	if a.InstallRoot != "" && a.InstallRoot != a.Path {
		fmt.Printf("  %-14s %s\n", cDim("Install Root:"), a.InstallRoot)
	}
	if a.InstallCmd != "" {
		fmt.Printf("  %-14s %s\n", cDim("Install Cmd:"), a.InstallCmd)
	}
	if a.Summary != "" {
		fmt.Printf("  %-14s %s\n", cDim("Summary:"), a.Summary)
	}
	if a.Usage != "" {
		fmt.Printf("  %-14s %s\n", cDim("Usage:"), a.Usage)
	}
	if a.Uninstall != "" {
		fmt.Printf("  %-14s %s\n", cDim("Uninstall:"), a.Uninstall)
	}
	if a.InstallMethod != "" {
		fmt.Printf("  %-14s %s\n", cDim("Method:"), a.InstallMethod)
	}
	if a.InstalledBy != "" {
		fmt.Printf("  %-14s %s\n", cDim("Installed By:"), a.InstalledBy)
	}
	if len(a.EnvKeys) > 0 {
		fmt.Printf("  %-14s %s\n", cDim("Env Keys:"), strings.Join(a.EnvKeys, ", "))
	}
	if len(a.Tags) > 0 {
		fmt.Printf("  %-14s %s\n", cDim("Tags:"), strings.Join(a.Tags, ", "))
	}
	if a.Notes != "" {
		fmt.Printf("  %-14s %s\n", cDim("Notes:"), a.Notes)
	}
	fmt.Printf("  %-14s %s\n\n", cDim("Updated:"), a.UpdatedAt)
}

func renderUninstallGuide(a model.Asset, plan uninstaller.Plan) {
	fmt.Printf("\n%s %s\n%s\n", cBold(cYellow("KitAtlas Safe Uninstall Guide:")), cBold(a.Name), cDim(strings.Repeat("─", 70)))
	fmt.Printf("  %-15s %s\n", cDim("Asset ID:"), a.ID)
	fmt.Printf("  %-15s %s\n", cDim("Location:"), a.Path)
	if a.InstallMethod != "" {
		fmt.Printf("  %-15s %s\n", cDim("Install Method:"), a.InstallMethod)
	}
	if a.InstalledBy != "" {
		fmt.Printf("  %-15s %s\n", cDim("Installed By:"), a.InstalledBy)
	}
	if len(a.EnvKeys) > 0 {
		fmt.Printf("  %-15s %s\n", cDim("Env to Review:"), strings.Join(a.EnvKeys, ", "))
	}
	fmt.Printf("\n  %s\n", cBold("One-Click Uninstall Plan:"))
	if plan.CanUninstall {
		fmt.Printf("    %s\n", plan.SummaryEN)
		if len(plan.Items) > 0 {
			for _, it := range plan.Items {
				box := "[x]"
				if !it.Checked {
					box = "[ ]"
				}
				fmt.Printf("    %s %s\n", cDim(box), it.LabelEN)
			}
		} else if len(plan.Command) > 0 {
			fmt.Printf("    %s %s\n", cDim("Command:"), strings.Join(plan.Command, " "))
		} else if plan.TargetPath != "" {
			fmt.Printf("    %s %s\n", cDim("Target:"), plan.TargetPath)
		}
		fmt.Printf("\n  %s Execute now: %s\n\n",
			cDim("Run:"), cCyan("kitatlas uninstall \""+a.ID+"\" --yes"))
	} else {
		fmt.Printf("    %s\n", cYellow(plan.BlockReasonEN))
		if a.Uninstall != "" {
			fmt.Printf("    %s %s\n", cDim("Recorded steps:"), a.Uninstall)
		}
		fmt.Println()
	}
}

func renderPlugActions(harness string, actions []adapter.Action, dryRun, isUnplug bool) {
	verb := "Plugged"
	if isUnplug {
		verb = "Unplugged"
	}
	if dryRun {
		verb = "[DRY-RUN] Plan for"
	}
	fmt.Printf("\n%s %s\n%s\n", cBold(cCyan(verb)), cBold(harness), cDim(strings.Repeat("─", 70)))
	if len(actions) == 0 {
		fmt.Printf("  %s Nothing to change.\n\n", cDim("•"))
		return
	}
	for _, act := range actions {
		badge := cGreen("+ " + act.Op)
		switch act.Op {
		case "update":
			badge = cCyan("~ update")
		case "delete":
			badge = cRed("- delete")
		case "backup":
			badge = cYellow("↺ backup")
		case "note":
			badge = cYellow("ℹ note  ")
		}
		if act.Path != "" {
			fmt.Printf("  %s  %s\n            %s\n", badge, act.Path, cDim(act.Summary))
		} else {
			fmt.Printf("  %s  %s\n", badge, act.Summary)
		}
	}
	fmt.Println()
}

func renderAuditReport(rep engine.AuditReport) {
	fmt.Printf("\n%s\n%s\n", cBold(cCyan("KitAtlas Token & Bloat Audit")), cDim(strings.Repeat("─", 70)))
	fmt.Printf("Total Assets: %d (%d enabled)  |  Est. Baseline Context: %s\n\n",
		rep.TotalAssets, rep.EnabledAssets, cBold(fmt.Sprintf("~%d tokens", rep.TotalBaselineTokens)))

	if len(rep.Harnesses) > 0 {
		fmt.Printf("%s %6s %5s %7s %5s %10s %10s %10s\n",
			cBold(fmt.Sprintf("%-14s", "HARNESS")), "SKILLS", "MCPS", "PLUGINS", "RULES", "RULE_TOK", "MCP_EST", "TOTAL_EST")
		for _, h := range rep.Harnesses {
			fmt.Printf("%-14s %6d %5d %7d %5d %10d %10d %10d\n",
				h.Harness, h.Skills, h.MCPs, h.Plugins, h.Rules, h.RuleTokens, h.MCPTokens, h.TotalBaselineTokens)
		}
		fmt.Println()
	}

	if len(rep.DuplicateMCPs) > 0 {
		fmt.Printf("%s\n", cBold(cYellow("Duplicate MCP Servers")))
		for _, d := range rep.DuplicateMCPs {
			fmt.Printf("  %s %s (%dx: %s)\n", cYellow("⚠"), d.Name, d.Count, strings.Join(d.Harnesses, ", "))
		}
		fmt.Println()
	}

	if len(rep.DuplicateSkills) > 0 {
		fmt.Printf("%s\n", cBold(cYellow("Duplicate / Shadowed Skills")))
		for _, d := range rep.DuplicateSkills {
			fmt.Printf("  %s %s (%dx in %s)\n", cYellow("⚠"), d.Name, d.Count, strings.Join(d.Harnesses, ", "))
			for _, p := range d.Paths {
				fmt.Printf("      %s\n", cDim(p))
			}
		}
		fmt.Println()
	}

	if len(rep.OversizedRules) > 0 {
		fmt.Printf("%s\n", cBold(cRed("Oversized Always-On Rules (>24KB or >4,000 tokens)")))
		for _, r := range rep.OversizedRules {
			fmt.Printf("  %s %s (%s, %d bytes, ~%d tokens)\n", cRed("✖"), r.Path, r.Harness, r.Bytes, r.EstimatedTokens)
		}
		fmt.Println()
	}

	fmt.Printf("%s\n", cBold("Recommendations"))
	for _, rec := range rep.Recommendations {
		fmt.Printf("  • %s\n", rec)
	}
	fmt.Println()
}

func renderDoctorReport(rep engine.DoctorReport) {
	fmt.Printf("\n%s\n%s\n", cBold(cCyan("KitAtlas Doctor")), cDim(strings.Repeat("─", 70)))
	fmt.Printf("Checked: %d  |  Healthy: %s  |  Issues: %d\n\n",
		rep.Checked, cGreen(fmt.Sprintf("%d", rep.Healthy)), len(rep.Issues))

	if len(rep.Issues) == 0 {
		fmt.Printf("%s All indexed asset paths and secret hygiene checks passed!\n\n", cGreen("✔"))
		return
	}
	for _, iss := range rep.Issues {
		tag := cYellow("WARN ")
		if iss.Severity == "error" {
			tag = cRed("ERROR")
		}
		fmt.Printf("  %s [%s] %s (%s)\n        %s\n", tag, iss.Code, cBold(iss.Name), cDim(iss.AssetID), iss.Message)
	}
	fmt.Println()
}
