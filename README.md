<div align="center">

<img src="./docs/assets/logo.svg" alt="KitAtlas logo" width="84" height="84" />

# KitAtlas

**Never lose track of what your AI installed.**

*A local-first, single-binary Go asset atlas & install manager for AI coding agents (**Antigravity**, **Claude Code**, **Codex CLI**, **Cursor**).*  
*Silent zero-perception install tracking · Cross-harness Skill & MCP sync · Zero-secret cross-device migration · Path self-healing · Activity analytics · One-click deep uninstall · Ultra-low-token AI memory.*

[![CI](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml/badge.svg)](https://github.com/SuperWeili/kitatlas/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/SuperWeili/kitatlas?color=3b82f6)](https://github.com/SuperWeili/kitatlas/releases)
[![npm](https://img.shields.io/npm/v/kitatlas?color=cb3837&logo=npm)](https://www.npmjs.com/package/kitatlas)
[![Go](https://img.shields.io/badge/Go-1.24%2B-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)
[![Zero Secrets](https://img.shields.io/badge/Security-100%25%20Zero--Secret-10b981)](#security--privacy-guarantees)

**English** | [简体中文](./README_zh.md) | [Changelog](./CHANGELOG.md)

</div>

<br />

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/dashboard-dark.png" />
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/dashboard-light.png" />
    <img src="./docs/assets/dashboard-light.png" alt="KitAtlas Dashboard Overview" width="940" />
  </picture>
</p>

---

## Why KitAtlas?

If you work with AI coding agents every day, software and extensions pile up fast:

- **Invisible clutter**: Your AI installs CLIs, portable apps, runtimes, MCP servers, plugins, and skills across `C:\`, `D:\`, `~/.gemini`, `~/.claude`, `~/.codex`, and `~/.cursor` — weeks later, neither you nor the AI remembers where anything lives or how to launch it.
- **Wasted tokens on every new session**: Switching directories, starting a fresh chat, or moving from Antigravity to Codex/Cursor forces the agent to blindly search your disk (`1,500–5,000+` tokens) or reinstall tools you already have.
- **Painful cleanup**: Removing a tool often leaves behind running processes, desktop shortcuts, autostart registry keys, stale `PATH` entries, or unused MCP servers quietly burning context tokens.

**KitAtlas fixes the entire lifecycle in one stripped native Go binary (`~9 MB`, `< 50 ms` cold dashboard open, `~15 MB` idle RAM, zero `node_modules`, zero databases, zero telemetry):**

---

## Key Features

### 1. Zero-Perception Silent Auto-Capture (`~50 ms`)
When your AI runs an install command (`winget`, `scoop`, `choco`, `brew`, `npm/pnpm/bun -g`, `pipx`, `uv tool`, `go install`, `cargo install`, `msiexec`, `setup.exe`, archive extraction, direct `.exe` downloads, or MCP/Skill/Plugin installs), KitAtlas's `PostToolUse` hook resolves the true binary & install root on disk (including native Windows Uninstall Registry lookup for GUI/MSI installers), scrubs all secrets, and writes the full install receipt directly into `registry.json` — **zero extra AI turns, zero nagging, zero missed installs**.
- **Anti-Degrade & Quote Protection**: Existing curated records are never overwritten by automatic captures, project-local dependency installs (`npm install`, `pip install -r`, `go get`, `cargo build`) are strictly ignored, and `kitatlas add` rejects unquoted space-split path fragments.
- Add custom portable-app folders (e.g. `D:\Tools`) via **Watch Directories** to auto-discover manually unpacked tools while filtering out `unins*.exe` noise.

### 2. Full-Canvas Native Studio Dashboard + Antigravity Left-Sidebar MCP App (`< 50 ms` Open)
- **Storage Panorama Overview**: Interactive macOS-inspired segmented **Storage Panorama Bar** (`Drive` / `Category` toggle with hover highlights and click drill-down), 3-column summary strip, **Top 5 Disk Consumers** with warm-amber `C:` drive warnings, recent AI installs with **24h `New` badges** & exact local timestamps, strong-evidence AI harness plug status, and clickable folder distribution.
- **In-Dashboard Add, Edit & Path Self-Healing**: Register or edit local apps/runtimes/services/scripts right in the dashboard (`+ Register Software` / `Edit Record` with automatic `~/` expansion and secret scrubbing); when auto-updated apps drift versions (e.g. `134.0.1.0` → `135.0.1.0`), KitAtlas surfaces an inline **One-Click Path Repair** button with zero steady-state overhead.
- **Native Antigravity Integration (Zero Hacks / Zero CDP Injection)**: Ships an official **SEP-1865 MCP App** (`kitatlas mcp --ui-only`) adding **KitAtlas** directly to Antigravity's left sidebar (`global`) and side pane (`aux_pane`) at **~35 model tokens**, with automatic Light/Dark host theme sync and instant hot-refresh (`if_rev`) whenever AI installs new software.
- **Featherweight Native Performance**: Pure Win32 APIs (`kernel32.dll` + `advapi32.dll`, zero PowerShell spawning on dashboard open), persisted `sizecache.json` with Stale-While-Revalidate background refresh, concurrent MCP dispatch, **`~15–17 MB`** resident RAM, and **`0%` hidden idle CPU/disk I/O**.
- **Standalone Browser Mode**: Run `kitatlas ui` anytime for the exact same zero-build embedded dashboard on `127.0.0.1` (pre-compressed `gzip` transfer `<= 64 KB`, `ETag` caching, zero external CDNs, zero native dialogs, ephemeral session token).
- **Instant Actions**: Launch apps, open live local Web UIs, stop running processes, open folder or terminal at the install root, copy launch commands, and press `Ctrl+K` / `⌘K` for keyboard-navigable instant search.

### 3. Geek-Grade Multi-Step Deep Uninstall & Safe Env Rollback
No more dropping a single `.exe` into the bin and leaving a mess behind. Clicking **Uninstall** runs a transparent, interactive checklist in safe order:
1. Terminate running processes strictly inside the install root
2. Invoke path-verified official uninstaller (auto-discovered via local `unins*.exe` or native Windows Uninstall Registry) / package manager when applicable
3. Move the **entire install root** to the OS Recycle Bin / Trash (always reversible; OS & shared toolchain dirs are strictly protected)
4. Clean Desktop / Start Menu `.lnk` shortcuts and `HKCU\...\Run` autostart entries
5. Clean matching User `PATH` segments & tool env vars — with **one-click incremental Env Rollback** in the History modal (restores only removed entries, never clobbers newer `PATH` changes)
6. Optional `%APPDATA%` / `%LOCALAPPDATA%` cleanup (**unchecked by default** to prevent accidental data loss)

<details>
<summary><b>Preview: Deep Uninstall Checklist, In-Place MCP Toggle & Cross-Harness Sync</b></summary>

<br />

<p align="center">
  <img src="./docs/assets/deep-uninstall.png" alt="Multi-step deep uninstall checklist" width="760" />
</p>

<p align="center">
  <img src="./docs/assets/mcp-toggle.png" alt="In-place MCP enable/disable toggle" width="760" />
</p>

<p align="center">
  <img src="./docs/assets/cross-harness-sync.png" alt="Cross-harness one-click Skill & MCP sync" width="760" />
</p>

</details>

### 4. In-Place MCP Enable / Disable (Zero-Secret-Copy)
Pause noisy MCP servers to save context tokens without deleting your configuration or touching credentials. KitAtlas toggles `"disabled": true` (JSON: Antigravity / Claude / Cursor) or `enabled = false` (TOML: Codex) **in place** with automatic `.kitatlas.bak` backups — **no secret ever leaves your original config file**.

### 5. Activity & Inactivity Analytics (`kitatlas usage`)
Know which Skills, MCP servers, Plugins, and CLI tools you actually use — and which ones are quietly wasting context tokens or disk space:
- **Multi-subagent safe & 100% private**: Incrementally parses local Antigravity / Claude Code / Codex transcripts and per-conversation Hook shards into anonymous counters only (zero prompts, zero command arguments, zero secrets ever stored).
- **Dedicated Activity Dashboard**: Multi-window inactivity filters (`3d` / `7d` / `14d` / `30d+` / `never used`), Top-6 frequent assets, high-cost idle list, and **one-click batch in-place disable for idle MCPs**.

### 6. Upstream Update Center (`kitatlas check-updates`)
Stay up to date on GitHub-hosted Skills (`.skill-lock.json`), Git repos, global `npm` packages, and Plugins without noisy background traffic:
- **Opt-in & quota-smart**: Manual on-demand checks by default (optional 24h auto-check toggle), single-call Git Trees repo deduplication + `ETag` (`304`) caching + in-memory `gh auth token` reuse (`5,000 req/hr`).
- **Clean "What's New" highlights + safe concurrent updates**: Shows distilled feature highlights (zero raw code diffs), 6-worker concurrent downloads with a live progress bar, isolated staging under `$KITATLAS_HOME/tmp/`, and automatic 7-day rolling rollback backups.

### 7. Cross-Harness One-Click Sync (`kitatlas sync`) & Zero-Secret Cross-Device Migration (`kitatlas export|diff|apply`)
- **Cross-Harness Sync (Skills & MCP JSON ↔ Codex TOML)**: Copy user Skills cleanly across `Antigravity`, `Codex CLI`, `Claude Code`, and `Cursor` (staged under `$KITATLAS_HOME/tmp/`, skipping `.git`/builtin/KitAtlas skills, with backups under `$KITATLAS_HOME/backups/sync/`), and translate `stdio` / `HTTP` MCP configs in-memory between JSON and Codex TOML (default local pass-through without persisting secrets to KitAtlas, or opt-in `--strip-secrets` placeholder mode).
- **Zero-Secret Cross-Device Migration (`kitatlas.bundle.yaml`)**: Export a 100% redacted portable environment manifest (filterable by active/non-idle assets and categories, with auto-resolved `.skill-lock.json` / `.git/config` repos and Windows ↔ macOS canonical package mapping). On your new Mac or Windows machine, inspect the diff, run strictly whitelisted package-manager installs & MCP skeleton writes, or copy a structured **AI Agent migration prompt** in one click.
- **Path Drift Self-Healing (`kitatlas heal`)**: Automatically locates upgraded sibling version directories (`134.0.1.0` → `135.0.1.0`), Windows Uninstall Registry moves, macOS `.app` bundles, and relocated `PATH` binaries for missing-path manual entries — with explicit user confirmation and zero cost on healthy machines.

### 8. Ultra-Low-Token Cross-Session AI Memory (`~65 tokens`)
```bash
$ kitatlas find "jdk java" --ai
{"q":"jdk java","hits":[{"id":"local:runtime:java-17-jdk-17.0.12","kind":"runtime","path":"D:\\jdk17\\jdk-17.0.12","usage":"Set JAVA_HOME=D:\\jdk17\\jdk-17.0.12; run bin\\java.exe -version","summary":"Fixed local JDK 17 runtime for Maven/Gradle builds","env":["JAVA_HOME"],"ok":true}],"total":1}
```

| Strategy | Idle Cost / Turn | Lookup Cost | Cross-Agent Sharing |
| :--- | :--- | :--- | :--- |
| No index (agent searches disk blindly) | `0` | `1,500–5,000+` tokens | None (frequently reinstalls) |
| Dump full inventory into global Rules | `2,000–5,000+` tokens | `0` (paid every turn) | Bloats context window |
| **KitAtlas (`SKILL.md` + `find --ai` + Hook)** | **`~60` tokens** | **`~65–200` tokens** | **Shared local ledger across all 4 harnesses** |

---

## Installation & Uninstall

**Requirements**: Single self-contained native Go binary — **no Node.js, no admin/sudo privileges, zero runtime dependencies** (Windows / macOS / Linux `amd64` & `arm64`). If connecting Antigravity, launch Antigravity at least once first.

### Option 1: Let Your AI Agent Install It (Recommended)

Paste this prompt directly into **Antigravity**, **Claude Code**, **Codex CLI**, or **Cursor**:

> Please install KitAtlas for me: https://github.com/SuperWeili/kitatlas . Read the README and docs/INSTALL_AGENT.md first, download the matching pre-built binary from GitHub Releases and verify its SHA-256 checksum (no admin privileges), place it in a user directory on PATH, and run `kitatlas plug all` to connect detected AI harnesses. Preserve all other plugins, account settings, and chat history, and do not force-quit the running client. Verify with `kitatlas version` and `kitatlas scan`, report the result, and remind me if a reload/restart is needed.

See the full machine-readable runbook in [docs/INSTALL_AGENT.md](./docs/INSTALL_AGENT.md).

### Option 2: Command-Line Install / Zero-Install `npx`

**1. Zero-install tryout via `npx` (SHA-256 verified thin launcher)**
```bash
npx -y kitatlas scan
npx -y kitatlas ui
```

**2. Pre-built single binary (recommended for daily use)**  
Download the archive for your OS/arch from [GitHub Releases](https://github.com/SuperWeili/kitatlas/releases), verify `checksums.txt`, and place `kitatlas` on your `PATH`; or install via Go 1.24+:
```bash
go install github.com/SuperWeili/kitatlas/cmd/kitatlas@latest
```

<details>
<summary><b>Build from Source</b></summary>

```bash
git clone https://github.com/SuperWeili/kitatlas.git
cd kitatlas
go build -trimpath -ldflags="-s -w" -o kitatlas ./cmd/kitatlas
```

</details>

**3. Connect Your AI Harnesses (One Command)**
```bash
# Preview changes first (zero writes)
kitatlas plug all --dry-run

# Connect all detected harnesses (Antigravity, Codex CLI, Claude Code, Cursor)
kitatlas plug all
# Or target a single harness: kitatlas plug antigravity | codex | claude | cursor
```

**4. Open the Dashboard**
- **In Antigravity**: Reload/restart the client and click **KitAtlas** in the left sidebar (or `+` side pane).
- **In any browser**: Run `kitatlas ui` anytime.

### Update & Uninstall

- **In-App / CLI Update**: Open KitAtlas → Settings (`⚙`) → **About & Updates** → **Check for Updates** → **One-Click Update** (SHA-256 verified, preserves your plug mode), or run `kitatlas update`.
- **Clean Uninstall**: Disconnect all harness integrations (leaves chat history, accounts, and other plugins completely untouched) and delete the `kitatlas` binary:
  ```bash
  kitatlas unplug all
  ```
  *(Your personal ledger under `$KITATLAS_HOME` is preserved by default; delete that folder manually only if you want to wipe all records.)*

---

## Supported AI Harnesses & Discovery Layers

| Harness / Layer | Auto-Discovered Paths (100% Read-Only) | Auto-Capture Hook |
| :--- | :--- | :---: |
| **Antigravity** | `~/.gemini/config/{skills,plugins,mcp_config.json,config.json}`, `~/.agents/skills`, workspace `.agents/`, `GEMINI.md`, `AGENTS.md` | Yes (+ Sidebar MCP App) |
| **Claude Code** | `~/.claude/{skills,plugins,CLAUDE.md}`, `~/.claude.json`, workspace `.claude/`, `.mcp.json`, `CLAUDE.md` | Yes |
| **Codex CLI** | `~/.codex/config.toml` (or `$CODEX_HOME`), `~/.codex/{skills,plugins}`, workspace `.codex/` | Yes |
| **Cursor** | `~/.cursor/{skills,mcp.json}`, workspace `.cursor/{rules/*.mdc,skills,mcp.json}`, `.cursorrules` | Rules + Skill |
| **Local Runtimes** | Curated dev toolchains (`node`/`nvm`, `java`, `go`, `python`/`uv`, `rust`/`cargo`, `git`, `gh`, `docker`, `ffmpeg`, `adb`, `kubectl`, etc.) | — |
| **Watch Directories** | User-configured local folders (e.g. `D:\Tools`) with automatic uninstaller-noise filtering | Auto-scan |

---

## CLI Reference

```bash
# Concurrent read-only scan + terminal summary
kitatlas scan [--json] [--workspace DIR]

# Fast search (human cards by default; compact AI JSON with --ai)
kitatlas find [QUERY] [--ai] [--full] [--kind KIND] [--harness HARNESS] [--limit N]

# Launch embedded local dashboard (127.0.0.1 + ephemeral token)
kitatlas ui [--port N] [--no-open]

# Connect / disconnect native AI harness plugins (automatic .kitatlas.bak backups; `plug all` auto-skips uninstalled clients unless --force)
kitatlas plug <antigravity|codex|claude|cursor|all> [--dry-run] [--force] [--with-mcp] [--workspace]
kitatlas unplug <antigravity|codex|claude|cursor|all> [--dry-run] [--workspace]

# Cross-harness Skill (direct copy) & MCP (JSON <-> Codex TOML) one-click sync
kitatlas sync --from antigravity --to codex [--all | --skills a,b --mcps x,y] [--overwrite] [--strip-secrets] [--dry-run]

# Zero-secret cross-device environment migration (Windows <-> macOS <-> Linux)
kitatlas export [-o kitatlas.bundle.yaml] [--only-enabled] [--exclude-idle]
kitatlas diff kitatlas.bundle.yaml [--target-os darwin] [--prompt] [--json]
kitatlas apply kitatlas.bundle.yaml [--target-harness codex] [--yes]

# Detect and repair drifted software version paths (e.g. 134.0.1.0 -> 135.0.1.0)
kitatlas heal [--yes] [--json]

# Register, inspect, or safely remove entries
kitatlas add --name "My CLI" --kind app --path "/path/to/bin" --root "/path/to/app" --usage "mycli --help"
kitatlas show <id-or-name> [--ai]
kitatlas uninstall <id-or-name> [--clean-record]
kitatlas rm <id-or-name>

# Audit baseline context tokens, duplicate MCP/Skills, broken paths, and secret hygiene
kitatlas audit [--json]
kitatlas doctor [--json]

# Run stdio MCP server (--ui-only exposes only the ~35-token Antigravity MCP App)
kitatlas mcp [--ui-only]

# Inspect asset activity, inactivity windows, and idle MCP token overhead (privacy-safe local counters)
kitatlas usage [--idle] [--idle-days N] [--json]

# Check upstream updates for Skills (.skill-lock.json), Git repos, npm packages, and Plugins
kitatlas check-updates [--force] [--json]

# Check for a newer GitHub Release or self-update (SHA-256 verified, opt-in only)
kitatlas update [--check] [--json]
```

*(Pass `--home <dir>` or set `KITATLAS_HOME` to store your atlas on any drive, e.g. `D:\DevHub\kitatlas`.)*

---

## Local-First Storage Layout

```text
$KITATLAS_HOME/          # Default: ~/.kitatlas
├── config.yaml          # Watch directories, ignored patterns, auto-check toggle, idle threshold, custom redaction rules
├── registry.json        # Auto-captured & registered installs (Git-friendly, zero secrets)
├── snapshot.auto.json   # Ephemeral discovery cache rebuilt by `kitatlas scan`
├── sizecache.json       # Persisted directory footprint cache (15m TTL + mtime check, zero secrets)
├── usage_cache.json     # Anonymous local usage counters & incremental log byte cursors (zero chat text/secrets)
├── updates_cache.json   # Compact upstream "What's New" status cache (ETags stored separately in updates_etags.json)
├── history.json         # Recent uninstall audit & non-secret env rollback entries (max 50)
├── tmp/                 # Isolated download & sync staging dir (auto-pruned; never touches live skills/ folders)
└── backups/             # Automatic env snapshots, sync overwrite backups (backups/sync/), and 7-day rolling pre-update backups (backups/updates/)
```

---

## Security & Privacy Guarantees

- **100% Local-First & Zero Telemetry**: Never phones home, never uploads paths or analytics.
- **Zero-Secret Policy (`100.0%` statement coverage on `internal/redact`, enforced in CI)**:
  - MCP `env` / `headers` are parsed for **key names only**; raw values are discarded immediately.
  - Provider keys (`sk-*`, `ghp_*`, `github_pat_*`, `AIza*`, `xox*`, `AKIA*`, JWTs), `Bearer`/`Basic` auth, CLI secret flags, inline `KEY=value` secrets, and URL credentials are scrubbed to `<REDACTED>` before touching disk.
  - Uninstall history filters out secret-shaped env variable names and suspicious values before persistence.
- **Hardened Local Web Server**: Binds strictly to `127.0.0.1`, enforces `Host`, `Origin`, strict CSP, and constant-time session token verification.
- **Protected Path Blocklist**: Refuses destructive deletion on OS roots, drive roots, user home roots, and shared toolchain parent folders (`D:\Tools`, `D:\nvm`, `D:\gopath`, etc.).

---

## Roadmap

- [x] **v0.1.0 — Ultra-Lean Go Core**: Concurrent 4-harness scanner, `find --ai`, `audit`/`doctor`, 100%-covered Zero-Secret engine
- [x] **v0.2.0 — Multi-Harness Plugins & Hook**: `plug`/`unplug`, Asset ID Card, two-stage Hook, minimal stdio MCP server
- [x] **v0.3.0 — Embedded Visual Dashboard**: Single-file zero-framework UI (`//go:embed`) + 6-target Release pipeline + `npx` thin launcher
- [x] **v0.4.0–v0.4.2 — AI Install Manager & Native Sidebar**: Real install-root & disk-size engine, Geek-grade multi-step Deep Uninstall, official SEP-1865 Antigravity left-sidebar MCP App, pure-SVG Donut & semantic Light/Dark dashboard
- [x] **v0.5.0–v0.5.1 — Zero-Perception Loop & Self-Updater**: `~50 ms` silent `PostToolUse` auto-capture, Watch Directories UI & noise filtering, uninstall history + incremental Env Rollback, native in-place Zero-Secret MCP Enable/Disable, SHA-256 self-updater, and `< 0.2 ms` `if_rev` auto hot-sync
- [x] **v0.5.2–v0.5.5 — Extreme Native Performance, Pre-Compressed UI & Keyless npm OIDC**: Native Win32 process & Uninstall Registry APIs, persistent `sizecache.json` SWR, pre-compressed `gzip` + `ETag` UI delivery, zero-copy MCP HTML, proxy-hardened `npx` launcher, and keyless npm OIDC Trusted Publishing
- [x] **v0.6.0–v0.6.3 — Activity Analytics, Upstream Update Center, Studio UI & Stale Remediation**: Multi-subagent usage analytics (`kitatlas usage`), Git Trees upstream update center (`kitatlas check-updates`) with 7-day rolling rollback backups, Full-Canvas Studio UI with Storage Panorama & honest local MCP token measurement, full macOS parity + cross-platform proxy detection, and root-cause ghost-capture & stale-record remediation
- [x] **v0.7.0 — Cross-Harness Sync, Zero-Secret Cross-Device Migration & Path Self-Healing**: One-click Skill direct copy & MCP JSON↔Codex TOML in-memory sync (`kitatlas sync`), portable zero-secret `kitatlas.bundle.yaml` export/diff/whitelisted apply + AI migration prompt (`export`/`diff`/`apply`), 3-tier path drift self-healing (`kitatlas heal`), in-dashboard Add/Edit asset modal, strong-evidence client detection + precision `plug all`, and same-harness MCP duplicate audit — see [CHANGELOG.md](./CHANGELOG.md)

---

## Contributing & License

Contributions (especially new harness scanners — see [internal/scanner/scanner.go](internal/scanner/scanner.go)) are welcome! Check [CONTRIBUTING.md](./CONTRIBUTING.md) to get started.

Licensed under the [MIT License](./LICENSE).
