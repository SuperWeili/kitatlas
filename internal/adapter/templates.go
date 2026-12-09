package adapter

import (
	"fmt"
	"strings"
)

func homeFlagSuffix(opts PlugOptions) string {
	if opts.WorkspaceDir == "" && strings.TrimSpace(opts.StoreHome) != "" {
		return " --home " + quoteArg(opts.StoreHome)
	}
	return ""
}

// SkillMarkdown generates the ultra-lean (~60 token frontmatter) SKILL.md shared across all 4 harnesses.
func SkillMarkdown(harness string, opts PlugOptions) string {
	bin := quoteArg(opts.effectiveBin())
	hf := homeFlagSuffix(opts)
	return fmt.Sprintf(`---
name: kitatlas
description: >-
  Locate installed local tools, runtimes, scripts, MCP servers, plugins, and skills with minimal tokens,
  and record newly installed software (path, launch usage, uninstall steps) into the shared KitAtlas registry.
---

# KitAtlas Local Asset Index

Use KitAtlas as the shared local asset registry across workspaces, sessions, and AI tools.

## 1. Locate Before Searching or Reinstalling

Never blindly scan disks or reinstall tools that may already exist. Query KitAtlas first:

`+"```bash"+`
%s find "<keywords>" --ai%s
`+"```"+`

Need uninstall steps, install method, or setup notes? Pass `+"`--full`"+` or inspect one item:

`+"```bash"+`
%s show "<id-or-name>" --ai%s
%s uninstall "<id-or-name>"%s
`+"```"+`

## 2. Record Every New Install or Reusable Script

Immediately after installing any software, CLI, runtime, MCP server, plugin, skill, or writing a reusable local script, register its full lifecycle card:

`+"```bash"+`
%s add --name "<Name>" --kind <runtime|app|script|service|mcp|skill|plugin> \
  --path "<AbsoluteExecutableOrEntryPath>" \
  --root "<TrueInstallRootDir>" \
  --install-cmd "<RedactedInstallCommand>" \
  --summary "<One-line purpose>" \
  --usage "<Exact launch/usage command>" \
  --uninstall "<Exact cleanup & env revert steps>" \
  --method "<winget|scoop|brew|npm-global|uv-tool|zip-extract|git-clone|ai-script>" \
  --installed-by "%s" \
  --tags "<comma,tags>" \
  --env "<ENV_KEY_NAMES_ONLY>"%s
`+"```"+`

## 3. Clean Up After Uninstalling

When uninstalling a tracked tool or deleting a tracked script, remove it from the registry:

`+"```bash"+`
%s rm "<id-or-name>"%s
`+"```"+`

> Security rule: pass environment variable **names only** to `+"`--env`"+`; never pass raw API keys or secrets.
`, bin, hf, bin, hf, bin, hf, bin, harness, hf, bin, hf)
}

// RuleMarkdown generates the ultra-compact 4-line discipline rule shared across harnesses.
func RuleMarkdown(harness string, opts PlugOptions) string {
	bin := quoteArg(opts.effectiveBin())
	hf := homeFlagSuffix(opts)
	return fmt.Sprintf(`## KitAtlas Asset Discipline
1. **Locate First**: Before searching disks or installing a tool/runtime/script/MCP/skill, run `+"`%s find \"<keywords>\" --ai%s`"+` to reuse what is already installed.
2. **Record Installs**: After installing any tool/CLI/MCP/skill/plugin or writing a reusable script, run `+"`%s add%s`"+` (`+"`--path`"+`, `+"`--root`"+`, `+"`--install-cmd`"+`, `+"`--usage`"+`, `+"`--uninstall`"+`, `+"`--method`"+`, `+"`--installed-by %s`"+`).
3. **Track Removals**: When asked how to uninstall an asset, check `+"`%s show \"<name>\" --ai%s`"+`; after uninstalling, run `+"`%s rm \"<name>\"%s`"+`.
4. **Zero Secrets**: Never pass raw API keys or passwords to KitAtlas; pass env var names only via `+"`--env`"+`.
`, bin, hf, bin, hf, harness, bin, hf, bin, hf)
}

// CursorMDCRule wraps the 4-line rule in Cursor's modern .mdc frontmatter format.
func CursorMDCRule(opts PlugOptions) string {
	return `---
description: KitAtlas low-token asset lookup and post-install registration discipline
alwaysApply: true
---

` + RuleMarkdown("cursor", opts)
}
