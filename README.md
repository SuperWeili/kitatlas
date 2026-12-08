<div align="center">

# 🗺️ KitAtlas

**Local-First AI & Dev Asset Atlas**  
*One single native Go binary (`~7.3–8.0 MB`) giving humans a unified visual asset map and AI agents a token-saving local index + automatic post-install tracker.*

[![CI](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml/badge.svg)](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Zero Secrets](https://img.shields.io/badge/Security-Zero--Secret%20Policy-brightgreen)](#security--privacy-guarantees)

**English** | [简体中文](./README_zh.md)

</div>

---

## Why KitAtlas?

If you use AI coding agents (**Antigravity**, **Codex CLI**, **Claude Code**, **Cursor**) every day, your machine quickly turns into an unindexed maze:

- **Skills, Plugins, MCP servers, and Rules** scatter across `~/.gemini`, `~/.agents`, `~/.codex`, `~/.claude`, `~/.cursor`, and dozens of project folders.
- **Local runtimes, portable apps, and AI-written utility scripts** accumulate on disk until neither you nor your AI remembers where they live or how to launch them.
- **Hidden Token Tax**: Always-on rules and duplicate MCP servers quietly burn thousands of context tokens every session, while agents waste **1,500–5,000+ tokens** blindly searching directories or reinstalling tools you already have.

**KitAtlas solves both sides with a single `~7.3–8.0 MB` native Go binary — zero external runtimes, zero `node_modules`, zero databases, zero telemetry:**

1. **10-Second Machine X-Ray (`kitatlas scan`)** — Concurrently discovers AI extensions across 4 harnesses + curated developer runtimes + your custom directories in `~20 ms`.
2. **Ultra-Low-Token Lookup for AI (`kitatlas find <query> --ai`)** — Returns a laser-focused JSON card (`~60–200 tokens`, `~17 ms`) with exact paths, launch commands, and required env keys.
3. **Anti-Forgetting Multi-Harness Plugins (`kitatlas plug`)** — Installs native Skills, 4-line rules, and a `~18 ms` two-stage Hook (`PostToolUse` + `Stop`) across Antigravity, Codex CLI, Claude Code, and Cursor so every newly installed tool is recorded with launch & safe uninstall steps.
4. **Embedded Dual-Mode Visual Dashboard (`kitatlas ui`)** — One `< 60 KB` zero-framework HTML dashboard embedded via `//go:embed` powering both a full local browser workbench AND a native Antigravity Auxiliary Sidecar Panel (**0 LLM tokens**, ~6 MB idle RAM).
5. **Token Bloat & Drift Auditor (`audit` & `doctor`)** — Surfaces duplicate MCPs, shadowed skills, oversized always-on rules (`> 24 KB`), broken paths, and secret hygiene issues.

---

## Real-Machine X-Ray Output

```text
  KitAtlas v0.3.0  • Local-First AI & Dev Asset Atlas
  ──────────────────────────────────────────────────────────────────────
  ✔ Harnesses: antigravity, codex
  ✔ Indexed 52 assets in 19ms (100% Read-Only • Zero Secrets Stored)
  • Store: ~/.kitatlas

  ASSET SUMMARY                       TOKEN & HEALTH AUDIT
  ├─ Skills ............. 31          • Rules (always-on):  ~410 tokens/turn
  ├─ MCP Servers ........ 3           • MCP baseline est.:  ~2700 tokens/session
  ├─ Plugins & Rules .... 6           • Skill metadata:     ~3240 tokens/turn
  ├─ Local Runtimes ..... 7           ✖ Duplicate MCP/Skill: 0 / 2
  └─ Apps/Scripts/Svcs .. 5           ✔ Broken/Error paths: 0

  Next:  kitatlas ui  |  kitatlas find <query> [--ai]  |  kitatlas plug antigravity --dry-run
```

### AI-Optimized Compact Lookup (`~17 ms`, `~65 tokens`)

```bash
$ kitatlas find "jdk java" --ai
{"q":"jdk java","hits":[{"id":"local:runtime:java-17-jdk-17.0.12","kind":"runtime","path":"D:\\jdk17\\jdk-17.0.12","usage":"Set JAVA_HOME=D:\\jdk17\\jdk-17.0.12; run bin\\java.exe -version","summary":"Fixed local JDK 17 runtime for Maven/Gradle builds","env":["JAVA_HOME"],"ok":true}],"total":1}
```

### Why It Saves 80–95% of Discovery Tokens

| Strategy | Idle Cost / Turn | Cost When Looking Up a Tool | Risk of Drift / Reinstall |
| :--- | :--- | :--- | :--- |
| No index (agent guesses & searches disk) | `0` | `1,500–5,000+` tokens | High (frequently reinstalls tools) |
| Dump full inventory into global Rules | `2,000–5,000+` tokens | `0` (already paid every turn) | High (hits 24 KB rule caps) |
| **KitAtlas (`SKILL.md` + `find --ai`)** | **`~60` tokens** | **`~65–200` tokens (1 hit)** | **Low (`scan` + `doctor` + Hook)** |

---

## Supported AI Harnesses & Asset Types

| Harness / Layer | Auto-Discovered Paths (100% Read-Only) |
| :--- | :--- |
| **Antigravity** | `~/.gemini/config/{skills,plugins,mcp_config.json,config.json}`, `~/.agents/skills`, workspace `.agents/`, `GEMINI.md`, `AGENTS.md` |
| **Codex CLI** | `~/.codex/config.toml` (or `$CODEX_HOME`), `~/.codex/{skills,plugins}`, workspace `.codex/`, `.codex-plugin/plugin.json` |
| **Claude Code** | `~/.claude/{skills,plugins,CLAUDE.md}`, `~/.claude.json`, workspace `.claude/`, `.mcp.json`, `CLAUDE.md`, `.claude-plugin/plugin.json` |
| **Cursor** | `~/.cursor/{skills,mcp.json}`, workspace `.cursor/{rules/*.mdc,skills,mcp.json}`, `.cursorrules`, `.cursor-plugin/plugin.json` |
| **Local Runtimes** | Curated ~25 high-signal dev toolchains (`node`/`nvm`, `java`/`JAVA_HOME`, `go`/`GOROOT`, `python`/`uv`, `rust`/`cargo`, `git`, `gh`, `docker`, `ffmpeg`, `kubectl`, etc.) — zero consumer-app noise |
| **Custom Watch Dirs** | User-configured `watch_dirs` in `config.yaml` (auto-extracts script header comments as summaries) |

---

## Installation

### Option 1: Zero-Install via `npx` (SHA-256 Verified Thin Launcher)

```bash
npx kitatlas scan
npx kitatlas ui
```

*(Downloads the exact pre-built native Go binary for Windows / macOS / Linux from GitHub Releases on first run, verifies its SHA-256 checksum, and caches it locally in `$KITATLAS_HOME/bin`.)*

### Option 2: Pre-Built Single Binary (GitHub Releases)

Download the archive for your OS/CPU (`windows`/`darwin`/`linux`, `amd64`/`arm64`) from [GitHub Releases](https://github.com/SuperWeili/kitatlas/releases), verify `checksums.txt`, and place `kitatlas` on your `PATH`.

### Option 3: Build from Source (Go 1.24+)

```bash
git clone https://github.com/SuperWeili/kitatlas.git
cd kitatlas
go build -trimpath -ldflags="-s -w" -o bin/kitatlas ./cmd/kitatlas
```

---

## Commands

```bash
# Full concurrent read-only scan + X-ray dashboard
kitatlas scan [--json] [--workspace DIR]

# Fast search (human cards by default; ultra-compact JSON with --ai; add --full for uninstall/notes)
kitatlas find [QUERY] [--ai] [--full] [--json] [--kind KIND] [--harness HARNESS] [--limit N] [--all]

# Inspect full Asset ID Card or print 100% safe read-only uninstall steps
kitatlas show <id-or-name> [--ai]
kitatlas uninstall <id-or-name> [--clean-record]

# Register a local app, runtime, service, or reusable script (+ uninstall steps)
kitatlas add --name "My Tool" --kind script --path "/path/to/tool.py" \
  --summary "Batch compress videos" \
  --usage "python /path/to/tool.py --crf 24 <input>" \
  --uninstall "Delete /path/to/tool.py" \
  --method "ai-script" --installed-by "antigravity" \
  --tags "video,ffmpeg" \
  --env "FFMPEG_PATH"

# Launch embedded local dashboard (opens 127.0.0.1 with ephemeral session token; zero daemon)
kitatlas ui [--port N] [--no-open]

# Install/remove native plugins (Skill + 4-line rule + 18ms Hook + Antigravity Sidecar UI + optional MCP)
kitatlas plug <antigravity|codex|claude|cursor|all> [--dry-run] [--with-mcp] [--no-sidecar] [--workspace]
kitatlas unplug <antigravity|codex|claude|cursor|all> [--dry-run] [--workspace]

# Remove a manually registered asset
kitatlas rm <id-or-name>

# Audit baseline context tokens, duplicate MCPs, and oversized rules
kitatlas audit [--json]

# Verify path reachability, usage completeness, and secret hygiene
kitatlas doctor [--json]
```

---

## Local-First Storage Layout

Data lives in `$KITATLAS_HOME` (default `~/.kitatlas`) and strictly separates user configuration, curated entries, and auto-discovery cache so scans never overwrite your notes:

```text
$KITATLAS_HOME/
├── config.yaml          # Custom watch_dirs, disabled_scanners, ignore_patterns, extra_redact_patterns
├── registry.json        # Explicitly registered local apps/runtimes/scripts (Git-friendly, zero secrets)
└── snapshot.auto.json   # Ephemeral auto-discovery cache rebuilt by `kitatlas scan`
```

Example `config.yaml`:

```yaml
schema_version: 1
watch_dirs:
  - path: "D:\\Tools"
    kind: app
    max_depth: 2
  - path: "D:\\DevHub\\scripts"
    kind: script
    max_depth: 2
disabled_scanners: []
ignore_patterns: [".git", "node_modules", "__pycache__", ".venv"]
extra_redact_patterns: []
```

---

## Security & Privacy Guarantees

- **100% Local-First & Zero Telemetry**: Never sends network requests or analytics.
- **Strictly Read-Only Discovery**: `scan`, `find`, `audit`, and `doctor` never modify your IDE or Agent configs.
- **Zero-Secret Policy (`100.0%` unit-test coverage on `internal/redact`)**:
  - Parses `env` / `headers` maps for **key names only** (`env_keys`) and discards values immediately in memory.
  - Scrubs provider tokens (`sk-*`, `ghp_*`, `github_pat_*`, `AIza*`, `xox*`, `AKIA*`, JWTs), `Bearer`/`Basic` auth, CLI `--token`/`--api-key`/`--password` flags, inline `KEY=value` assignments, and URL basic-auth credentials into `<REDACTED>`.
  - `kitatlas doctor` additionally alerts if a manually edited file contains any suspicious secret pattern.

---

## Clean Architecture & Extensibility

KitAtlas intentionally stays lean (**only 2 external Go parsing dependencies**, zero heavy CLI or frontend frameworks) while leaving clean extension seams:

- **`Scanner` interface** ([internal/scanner/scanner.go](internal/scanner/scanner.go)): Just 2 methods (`ID()`, `Scan(ctx, opts)`). Add support for Windsurf, Zed, OpenCode, or Nix in a single ~80-line `.go` file.
- **Declarative `config.yaml`**: Extend watched folders and custom redaction regexes with zero code changes.
- **Versioned `schema_version: 1` + `ext` map**: Forward-compatible JSON contract for future multi-harness plugins, visual dashboards, and external subprocess extensions.

See [CONTRIBUTING.md](./CONTRIBUTING.md) to add a new scanner in 20 minutes.

---

## Roadmap

- [x] **Stage 1 (`v0.1.0`) — Ultra-Lean Go Core**: `scan`, `find [--ai]`, `add`/`rm`, `audit`, `doctor`; Antigravity / Codex / Claude Code / Cursor / Runtimes / WatchDirs scanners; 100%-covered Zero-Secret redaction (~3.7 MB binary, `< 20 ms` lookup)
- [x] **Stage 2 (`v0.2.0`) — Native Multi-Harness AI Plugins**: Asset ID Card (`uninstall`/`install_method`/`installed_by`/`notes` + safe `show`/`uninstall`), `kitatlas plug`/`unplug` for Antigravity / Codex / Claude Code / Cursor (`--dry-run`, `.kitatlas.bak` backups), ~18 ms two-stage anti-forgetting Hook (`PostToolUse` silent capture + `Stop` 1-shot anti-loop nudge), and optional minimal 2-tool stdio MCP server (~3.88 MB single binary, zero new deps)
- [x] **Stage 3 (`v0.3.0`) — Embedded Dual-Mode Visualization & Launch Kit**: Single zero-framework HTML UI (`< 60 KB`, `//go:embed`, bilingual zh/en, Dark/Light & Antigravity host theme sync) powering both `kitatlas ui` local browser workbench and native Antigravity Auxiliary Sidecar Panel (`0` LLM tokens) + 6-target GitHub Releases workflow & SHA-256-verified thin `npx kitatlas` launcher

---

## License

[MIT](./LICENSE)
