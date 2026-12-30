# Changelog

All notable changes to **KitAtlas** are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

---

## [0.7.1] - 2026-12-30

### Fixed & Improved
- **Antigravity Plugin MCP Usage Tracking & Parent Plugin Linkage (`internal/scanner`, `internal/usage`)**:
  - Preserved redacted plugin ownership metadata on plugin-bundled MCP assets (`Asset.Ext["plugin"]`) during scanning, with path-based fallback inference for legacy cached snapshots lacking `Ext["plugin"]` (covering direct `plugins/<plugin>/` and nested `plugins/cache/<marketplace>/<plugin>/<version>/` layouts).
  - Added exact right-to-left boundary matching for Antigravity single-underscore eager MCP tool names (`mcp_<plugin>_<server>_<tool>` and `mcp_<server>_<tool>`, e.g. `mcp_agy-fast_fast_apply_edits`) and `call_mcp_tool`, alongside Claude/Codex double-underscore `mcp__<server>__<tool>`, crediting both the MCP asset and its parent plugin (deduplicated per call) while preserving `internalKitAtlasTools` self-noise exclusions.
- **Skill, Shell, and Explicit Trigger Tracking + Automatic Historical Backfill (`internal/usage`)**:
  - Added `~/`, `$HOME/`, `${HOME}/`, `%USERPROFILE%/`, and `$env:USERPROFILE/` home-scoped path expansion when matching transcript path references.
  - Added Claude Code `Skill` tool parsing (`<skill>` and `<plugin>:<skill>` with strict cross-plugin ownership checks — never misattributing skills across plugins or crediting a plugin on zero match).
  - Added bounded zero-secret inspection of shell command arguments for known `SKILL.md` and plugin script paths (excluding non-execution verbs such as `echo`/`grep`/`rg`/`git`/`diff`/`which`/`select-string` and `--flag=<path>` arguments, while unwrapping `sudo`/`env`/`powershell -Command`/`cmd /c`).
  - Added strict word-bounded detection of explicit user `/skill`, `/plugin`, `/plugin:skill`, `$skill`, and `$plugin:skill` triggers (rejecting URLs, filesystem paths, `$HOME`, `tool_result` blocks, `<SYSTEM_MESSAGE>` envelopes including wrapped `<USER_REQUEST>` strings, and Codex `<environment_context>`).
  - Bumped `usage.CacheSchemaVersion` from `3` to `4` so existing stores automatically backfill historical transcripts on next open, while keeping the empty-asset cold-start guard intact.
- **Usage Cache Schema Downgrade Protection (`internal/usage`)**:
  - Guarded `saveCacheLocked` and `RefreshSync` against overwriting an on-disk `usage_cache.json` with a higher `schema_version` during concurrent process upgrades/hot-swaps, while still allowing corrupt JSON caches to self-heal cleanly.
- **Symlink, Windows Junction & Nested Plugin Cache Discovery (`internal/scanner`)**:
  - Updated `scanSkillDir` and shared directory listing (`resolveRealDir` / `listChildDirs`) to safely follow POSIX directory symlinks (e.g. `npx skills add -g` on macOS) and Windows NTFS junctions while rejecting broken links, self-links, parent/cycle loops, and duplicate targets.
  - Unified `scanClaudePlugins` and `scanCodexPlugins` under `scanPluginDir` to discover nested `plugins/cache/<marketplace>/<plugin>/<version>/` layouts and bundled `skills/` with deterministic SemVer/`ModTime`/name selection, direct-over-cache precedence, and strict exclusion of hidden directories, `tmp/`, `backups/`, `marketplaces/`, and `$KITATLAS_HOME/{tmp,backups}`.
- **Environment Isolation & UI Labels (`internal/usage`, `internal/adapter`, `internal/sync`, `internal/ui`)**:
  - Guarded `CODEX_HOME` alongside `ANTIGRAVITY_APP_DATA_DIR` via `isEnvPathInScope` in `DiscoverTranscriptFiles` so tests using `t.TempDir()` never leak real host sessions.
  - Standardized user-facing `Codex CLI` display labels to **`Codex`** across adapters, sync labels, and Dashboard UI (preserving internal `"codex"` IDs and CLI semantics).
  - Added a concise Activity-tab note clarifying that Hook-injected plugins without explicit tool calls may show fewer or zero tracked calls.

---

## [0.7.0] - 2026-12-20

### Added
- **Cross-Harness One-Click Sync (`internal/sync`, `kitatlas sync`, Dashboard「跨端同步」modal)**:
  - **Skill Direct Copy Sync**: Recursively copies full user Skill directories across `Antigravity`, `Codex CLI`, `Claude Code`, and `Cursor` (following directory symlinks created by `npx skills add -g`), automatically skipping builtin/KitAtlas skills, `.git`, temp/backup artifacts, and internal symlink cycles. Stages atomically under `$KITATLAS_HOME/tmp/` with cross-volume Windows (`D:` ↔ `C:`) support, POSIX executable bit preservation, and pre-overwrite backups strictly under `$KITATLAS_HOME/backups/sync/`.
  - **MCP In-Memory Native Translation (JSON ↔ Codex TOML)**: Translates `stdio` (`command`/`args`/`env`) and `HTTP/SSE` (`url`/`serverUrl`/`headers`/`http_headers`) MCP configurations seamlessly between Antigravity/Claude/Cursor JSON and Codex `config.toml` (TOML 1.0 compliant escaping, quoted special keys, comment & sibling-field preservation, adjacent `.kitatlas.bak` backups). Defaults to **local in-memory pass-through** (zero secret persistence to `$KITATLAS_HOME` or UI responses) with an opt-in **「仅同步结构（剥离密钥值）」** placeholder mode.
  - Accessible from Overview, MCP Services & Skills/Plugins toolbars, per-row quick sync icons, and `kitatlas sync --from <h> --to <h> [--all] [--skills ...] [--mcps ...] [--overwrite] [--strip-secrets] [--dry-run]`.
- **Zero-Secret Cross-Device Environment Migration (`internal/bundle`, `kitatlas export|diff|apply`, Dashboard「跨机迁移」modal)**:
  - Exports 100% redacted `kitatlas.bundle.yaml` (`schema_version: 1`) capturing software/runtimes (with cross-OS canonical package IDs), Skills (auto-resolved GitHub `source_repo` via `.skill-lock.json` and `.git/config`), zero-secret MCP skeletons (`env_keys` names only, space-safe command parsing), and portable `~/` watch directories, with active-only / idle-exclusion (`usage.EvaluateAssetUsage`) and category filters.
  - Cross-OS `Diff` engine maps Windows (`winget`/`scoop`) ↔ macOS (`brew`/Cask) + universal managers (`npm`/`pnpm`/`bun`/`uv`/`pipx`/`cargo`/`go`/`npx -y skills add`) with macOS minimal-`PATH` Homebrew fallback and WindowsApps 0-byte Python stub filtering.
  - Dual-mode completion: (a) strictly whitelisted deterministic one-click execution (`bundle.Apply` rejecting arbitrary URLs, flag injection, path traversal, and shell metacharacters, with non-interactive `winget` agreements and placeholder MCP skeleton writes highlighting pending env keys + config paths), and (b) one-click copy of a structured **AI Agent migration prompt** for GUI/custom tools.
- **Path Drift Self-Healing (`internal/heal`, `kitatlas heal`, inline「一键修复路径」)**:
  - Three-tier verified path recovery for auto-updated or relocated manual software records: (1) sibling version directory detection (`134.0.1.0` → `135.0.1.0` picking highest stable version in `< 0.5 ms`), (2) Windows Uninstall Registry (quote-safe, generic-dir protected) & macOS `~/Applications` / `/Applications` `.app` bundles, and (3) cross-platform `PATH` lookup (skipping WindowsApps Python stubs).
  - Zero steady-state overhead: skipped completely when no manual missing-path records exist, lazily loaded by UI keyed on manual stale IDs, and cached server-side against `registry.json` mtime+size.
- **In-Dashboard Add & Edit Asset (`+ 登记软件` / `编辑档案`)**:
  - Added full create/edit modal on `软件与工具` and manual receipt footers supporting `install_root`, `install_cmd`, `~/` home expansion, OS-aware placeholders, real-time path hints, explicit field clearing, metadata preservation (`installed_at`/`harness`/`scope`/`enabled`), and automatic zero-secret redaction feedback.

### Fixed & Hardened
- **Strong Evidence Harness Detection & Precision `kitatlas plug all` (`internal/adapter`, `cmd/kitatlas`, `internal/ui`)**:
  - Upgraded `adapter.InspectStatus` to require real executable / `.app` bundle / native runtime config evidence (supporting macOS Homebrew, `~/.nvm`, `/Applications/*.app`, Windows `npm`/`Programs`), ignoring bare or skill-only `~/.codex`, `~/.claude`, and `~/.cursor` directories created by third-party skill installers.
  - Grouped uninstalled clients cleanly under **「本机未检测到」** (`未安装`) in the AI Auto-Recording modal without misleading connect buttons.
  - Updated `kitatlas plug all` to default to plugging only genuinely detected/plugged harnesses (with `--force` to override), and hardened `CODEX_HOME` test isolation in `adapter` and `scanner`.
- **Same-Harness MCP Duplicate Audit (`internal/engine/audit.go`)**:
  - Aligned duplicate MCP detection with Skill duplicate detection (same-harness grouping), eliminating false duplicate warnings when intentionally sharing an MCP server across Antigravity, Codex, Claude Code, and Cursor.
- **Split-Arg Secret Redaction & Concurrency Hardening (`internal/redact`, `internal/ui`)**:
  - Upgraded `redact.ScrubArgs` (maintaining **100.0%** statement coverage) to scrub adjacent secret values following CLI flags such as `["--api-key", "<secret>"]`.
  - Added dedicated `syncMu` serialization across `sync/apply`, `bundle/apply`, and MCP toggles without blocking `GET /api/state`, and avoided synchronous full-disk recalculation under `s.mu`.

---

## [0.6.3] - 2026-12-20

### Fixed
- **Root-Cause Ghost Capture Prevention (`internal/hook`, `internal/store`, `internal/scanner`)**:
  - Replaced raw multiline regex boundaries in `ClassifyCommand` with a quote-aware top-level shell statement splitter (`splitShellStatements`, supporting Bash & PowerShell quotes, escapes, here-strings, heredocs, and `&` call operators), preventing commit messages, release notes, and printed output from falsely triggering installer captures.
  - Added OS maintenance installer filtering (`isOSMaintenanceInstaller`) to ignore Windows upgrade/system components (`$WINDOWS.~BT`, `$WINDOWS.~WS`, `SetupHost.exe`, `Windows\servicing`, `WinSxS`).
  - Prevented `TryAutoCapture` from persisting unverified bare-name placeholder drafts into `registry.json` when no disk path or uninstall registry entry resolves; unresolved installs now rely cleanly on the single Stop-hook enrichment nudge.
  - Added concrete uninstall-command deduplication in `store.UpsertManual` so auto-captured installer entries merge cleanly into existing curated records instead of creating duplicates.
  - Filtered Windows 0-byte Microsoft Store Python redirector aliases (`%LOCALAPPDATA%\Microsoft\WindowsApps\python*.exe`) in `runtimesScanner` when no real Store Python package is installed, eliminating phantom Python entries after uninstall.
- **Unified Stale Detection & Safe Record Removal (`internal/engine`, `internal/store`, `internal/ui`, `cmd/kitatlas`)**:
  - Exported `engine.PathReachable` as the single source of truth shared across `Doctor`, `Overview.StaleCount`, `POST /api/cleanup/stale`, `DELETE /api/assets`, and `kitatlas rm`, covering both manual registry entries and stale auto-discovered snapshot entries.
  - Upgraded `DELETE /api/assets` and `kitatlas rm` to atomically prune missing-path auto snapshot entries (`store.RemoveSnapshot`) while protecting live auto-discovered assets and KitAtlas itself.
  - Added non-shadowing `AssetView.CanRemoveRecord` (`json:"can_remove_record,omitempty"`).

### Added & Improved
- **Direct Dashboard Record Removal & Stale Filter UX (`internal/ui/index.html`)**:
  - Missing-path (`路径不存在`) rows across Software & Tools, MCP Services, Skills & Plugins, Overview Recent Installs, and Activity now hide non-functional terminal/folder buttons and expose direct one-click **「移除记录」** controls wired to `DELETE /api/assets` (compatible with MCP App, Sidecar, and Browser modes).
  - Expanded receipts display a dedicated **「移除失效记录」** footer for missing-path entries and a sandbox-safe inline two-click **「仅移除记录」** action for live manual records (removes registry metadata without deleting disk files; zero native `window.confirm` dialogs).
  - Added contextual stale-record warning strips with **「仅看失效」** filtering and **「清理全部失效记录」** on list tabs, plus a **「查看失效项」** shortcut on the Overview banner (`~41 KB gzip`, well under the `64 KB` budget).

---

## [0.6.2] - 2026-12-15

### Changed
- **Full-Canvas Native Studio UI Redesign (`internal/ui/index.html`)**:
  - Replaced the card-stacked Bento dashboard layout with a crisp full-canvas hairline workspace (pure light / carbon dark themes) and a sticky single-line top navigation bar compatible with wide desktop browsers, IDE side panes, and `390px` mobile viewports with zero horizontal overflow.
  - **Storage Panorama Overview**: Unified redundant KPI cards and donut charts into an interactive macOS-inspired segmented storage panorama bar (drive/category switching, hover highlight, click drill-down), a 3-column summary strip, and a single strict vertical seam separating recent installs from Top 5 consumers, directory buckets, and AI auto-record status.
  - **Precision 4-Column Asset Directories (`Software & Tools`, `MCP Services`, `Skills & Plugins`)**: Eliminated badge clutter in favor of aligned columns for identity (with bespoke minimal vector icons for Go, Git/GitHub CLI, Python, Node.js, Java, Docker, FFmpeg, SQLite, ADB/Phone, and cloud tools), host/source attribution, semantic status/activity/footprint, and direct controls including tactile one-click toggle switches for MCP services.
  - **MCP Context Summary Strip & Inset Receipts**: Added a live MCP context summary bar above the MCP directory (enabled ratio, honest measured token usage, client breakdown, one-click idle disable) and cleaner inset installation receipt drawers.
  - **Keyboard-Navigable Command Palette & Copy Polish**: Added `↑`/`↓`/`Enter` navigation to Quick Search (`Ctrl K` / `⌘K`), refined `runtime` labeling to `运行环境` to avoid confusion with process state `运行中`, and aligned `<select>` controls cleanly with search inputs.
  - Stayed 100% self-contained with zero external CDNs, zero native dialogs, and compressed payload well within the `64 KB` gzip budget (`~39 KB gzip`).

## [0.6.1] - 2026-12-14

### Fixed
- **P0 Asset Receipt `[object Object]` Shadowing Bug (`internal/ui`)**: Renamed `AssetView.Usage` (`*usage.AssetUsage`) to `UsageStats` (`json:"usage_stats,omitempty"`) so embedded `model.Asset.Usage` command strings are never overwritten during JSON serialization. Assets without launch commands now hide the empty command block instead of displaying filler text.
- **macOS Fresh Cold-Start Cursor Poisoning & Auto-Backfill (`internal/usage`, `internal/ui`)**:
  - Blocked `RefreshSync` and `RefreshAsync` from scanning or advancing transcript cursors when the asset catalog is empty (`len(assets) == 0`), and updated `Warmup()` on fresh stores to scan assets before usage backfill.
  - Upgraded `CacheSchemaVersion` to `3` with `TrackedAssets` self-healing so previously poisoned v2 caches automatically rebuild and recover full history on first open.
  - Added `ANTIGRAVITY_APP_DATA_DIR` support (with strict home-directory isolation), symlink canonicalization (`filepath.EvalSymlinks`) for macOS skill/plugin paths, and canonical CLI binary extraction from `local:*:*` asset IDs (fixing macOS Homebrew/nvm symlink targets like `pnpm.cjs` and `python3.12`).
- **Real-Time Auto-Sync Without Manual Refresh (`internal/ui`, `internal/usage`)**:
  - Broke the `GET /api/state?if_rev=...` deadlock by running a bounded single-flight incremental check (`maybeRefreshUsage` with a 40 ms non-blocking wait window; steady-state idle checks finish in ~8–9 ms with zero disk reads/writes).
  - Replaced fixed 8 s polling with an adaptive scheduler: `600 ms` fast catch-up during cold backfill, `3 s` live sync on the Activity tab (auto-backing off to `10 s` after 30 s idle and snapping back to `3 s` on new events/tab switch/focus), `8 s` on other tabs, plus subtle row highlights when live call counts increment.
- **Honest Local MCP Schema Token Measurement (`internal/scanner`, `internal/model`, `internal/store`)**:
  - Removed the hardcoded `defaultMCPTokenBaseline = 1800` placeholder across all scanners.
  - Measured real `ToolCount`, Antigravity lazy-index baseline tokens (`EstimatedTokens`), and full JSON schema weight (`SchemaTokens`, shown in tooltips) directly from local `<appDataDir>/mcp/<server>/*.json` caches with zero subprocess spawning; uncached MCP servers honestly display `未缓存 Schema`.
- **Ignored-Update Restore Closure (`internal/ui`)**: Fixed ignored-update visibility checks (`a.update && a.update.ignored`) and added one-click restore buttons in both expanded asset receipts and the Updatable view.

### Added & Improved
- **Local Zero-Network "Purpose & Usage Guide" Extraction (`internal/scanner`, `internal/ui`)**:
  - Removed dummy path strings (`Read SKILL.md on demand:...`, `Plugin folder:...`, `Auto-loaded rule file:...`) from `Usage` and automatically extracted clean, redacted purpose guides into `Notes` from local `SKILL.md`, `plugin.json` (`description` + `suggestedPrompts`) / `README.md`, MCP `instructions.md` + tool capability previews, and rule files — displayed in a dedicated full-width receipt section and indexed by Quick Search.
- **Bidirectional AI Auto-Recording (`POST /api/harness/unplug`) & Dedicated Watch-Dir Modal**:
  - Added `POST /api/harness/unplug` (reusing `adapter.Unplug`) with post-plug/unplug snapshot refresh, one-click disconnect for `Codex CLI` / `Claude Code` / `Cursor`, and sandbox-safe two-click inline confirmation for self-hosted `Antigravity`.
  - Decoupled the Settings modal into four clean tabs (`常规 / 监控目录 / 历史与回滚 / 关于`), added a dedicated standalone **「管理监控目录」** modal for the Overview location card, and added `~/` home expansion + directory existence validation to `POST /api/config`.
- **Full macOS Parity & Cross-Platform System Proxy (`internal/sysprobe`, `internal/scanner`, `internal/hook`, `internal/updater`, `internal/upstream`, `packaging/npm`)**:
  - Added shared zero-dependency system proxy detection (`sysprobe.ResolveHTTPProxy`: env vars → Windows WinINET → macOS `scutil --proxy` + bypass rules) for both `updater` and `upstream`, plus matching `readMacSystemProxy()` in `packaging/npm/bin/kitatlas.js`.
  - Enabled macOS `.app` bundle discovery in `watchDirsScanner` (without recursing into `Contents/`) and native `open <.app>` launching, POSIX executable bit (`0o111`) validation in `watchDirsScanner` and `autocapture`, and macOS `/opt/homebrew/bin` / `/usr/local/bin` / `/Applications/*.app` fallbacks for GUI-launched Antigravity environments.
  - Exposed `platform` in `/api/state` so macOS/Linux dashboards default to the Category donut, replace `/ 盘` with `本机磁盘 (/)`, display `⌘K`, and jump mixed location buckets to the tab with the highest asset match count.

---

## [0.6.0] - 2026-12-13

### Added
- **Usage & Activity Analytics Dashboard (`internal/usage`, dedicated 「活跃分析」 tab, `kitatlas usage`)**:
  - Multi-subagent concurrent-safe telemetry engine with lock-free per-conversation Hook shards (`usage_events/`) and incremental newline-safe byte-cursor parsing of Antigravity, Claude Code, and Codex `transcript.jsonl` logs (strictly skips `transcript_full.jsonl` and stores zero conversation text, arguments, or credentials).
  - Properly unquotes double-JSON-encoded Antigravity `tool_calls[].args`, splits chained shell commands (`\n`, `;`, `&&`, `||`), uses two-pass CLI executable registration (eliminating `Node.js` vs `npm`/`npx` and `Python` vs `Python 3` alias hijacking), tracks plugin directories (`KindPlugin`) and relocated skills, deduplicates dual-source Hook + transcript events via canonical session hashes, and applies a 7-day new-install grace period.
  - Dedicated **Activity & Inactivity** dashboard right beside Overview: clickable KPI cards, Top-6 frequently used assets, idle high-cost asset list (MCP context token overhead + disk footprint), multi-window inactivity filters (`3d` / `7d` / `14d` / `30d+` / `never used` / `updatable`), and **one-click batch in-place disable for idle MCP servers** (`POST /api/mcp/disable-idle`).
- **Upstream Update Center (`internal/upstream`, `kitatlas check-updates`)**:
  - Checks upstream updates for `.skill-lock.json` skills (`~/.agents/` & `~/.claude/`), `.git` repositories, `npm` global packages, and `plugin.json` / GitHub Releases — with repo-level HEAD deduplication, single-call **Git Trees API** per repo (skipping unchanged skills with 0 per-skill commit calls), persistent `ETag` (`304`) caching in separate `updates_etags.json`, in-memory `GITHUB_TOKEN`/`GH_TOKEN`/`gh auth token` reuse (5,000 req/hr, never written to disk), and Windows WinINET proxy auto-detection.
  - Presents clean, human-readable **"What's New" feature highlights** (no raw code diffs) with an opt-in 24-hour auto-check switch (default off to preserve zero-background-network privacy).
  - Fast 6-worker concurrent Skill downloads via Git Trees API (supporting nested skill trees up to 12 levels / 300 files / 50 MB), live in-modal file progress bar (`GET /api/updates/progress`), trusted GitHub download host allowlist, and **self-cleaning rolling rollback backups** (7-day auto-expiry, max 1 backup per asset, max 10 global backups, automatic orphan sweep, plus one-click clear via `POST /api/updates/backups/clear`).

### Fixed & Hardened
- **Filesystem Isolation & Zero-Gap In-Place Sync (`internal/upstream`, `internal/scanner`, `internal/ui`)**:
  - Isolated Skill download staging directories inside `$KITATLAS_HOME/tmp/` (with automatic stale sweep on startup) so downloads never create temporary folders inside live user `skills/` directories or trigger phantom duplicate alerts.
  - Hardened all 6 scanners (`scanSkillDir`, `scanAGYPlugins`, `scanClaudePlugins`, `scanCodexPlugins`, `scanCursorMDC`, `watchDirsScanner`) to ignore dot-prefixed hidden directories/files and `.tmp`/`.bak`/`.old` artifacts; added symlink canonicalization (`filepath.EvalSymlinks`) to eliminate false duplicate alerts on symlinked skills.
  - Switched directory replacement to in-place incremental sync (overwrite/add new files first, then prune obsolete files/dirs) so `SKILL.md` is never missing on disk mid-update.
  - Unified per-asset mutation locks across `Apply`, `Rollback`, and `Uninstall` (`409 Conflict` on concurrent edits) and automatically invalidated disk-size cache + refreshed snapshots after updates/rollbacks.
- **Official SEP-1865 MCP App Cold-Start & Self-Healing (`internal/ui`)**:
  - Added `0 ms` first-frame skeleton screen (`~30.0 KB gzip` total UI payload), fast 4 s handshake retry, exponential-backoff auto-reconnect (`0.5 s`..`5 s`), `focus`/`visibilitychange` self-recovery when `state == null`, actionable retry error card, and prioritized `Warmup` first-frame pre-caching.
  - Fixed `<button data-jump="...">详情</button>` click interception in the Activity table and unified `IsSelfKitAtlasAsset` filtering (`kitatlas` / `kitatlas_kitatlas`).
- **Keyless npm OIDC Trusted Publishing (`.github/workflows/release.yml`)**: Switched automated npm releases to Node 24 / npm 11 OIDC Trusted Publishing with cryptographic provenance and zero long-lived npm tokens.

---

## [0.5.5] - 2026-12-13

### Performance
- **Pre-Compressed `gzip` + `ETag` (`304`) Embedded UI Delivery (`internal/ui`)**: Replaced raw uncompressed `GET /` responses with `sync.Once` lazy pre-compressed `gzip` (`~22 KB` wire payload, `-72.5%`) and strong `ETag` (`304 Not Modified` on reload) while keeping `0 ms` startup overhead for CLI commands (`find`/`hook`/`scan`) and preserving `Cache-Control: no-store` on `/api/*` and `/preload.js`. Removed the rigid `80 KB` raw-source test cap in favor of a `<= 64 KB` compressed payload + zero-CDN offline gate.
- **Zero-Copy MCP App HTML Resource (`internal/mcp`)**: Added read-only `ui.IndexHTMLString()` and switched `resources/read` to zero-copy delivery, eliminating ~162 KB of repeated per-open heap allocations and cutting cold `mcp --ui-only` end-to-end startup to `~19 ms`.

### Fixed
- **Self-Update Preserves Antigravity Mode (`internal/adapter`, `cmd/kitatlas`, `internal/ui`)**: Added `InferAntigravityPlugMode()` so `kitatlas update` preserves existing `--with-mcp`, `--no-sidecar`, or `--ui-only` selections when refreshing installed plugin manifests.
- **Honor `CODEX_HOME` in Status Inspection (`internal/adapter`)**: Updated `InspectStatus` to resolve Codex paths via `codexRoot()` consistently with `adapter/codex.go` and `scanner/codex.go`.
- **Deterministic Concurrent Scanning (`internal/scanner`)**: Collected concurrent scanner outputs into indexed slots matching `DefaultScanners()` priority and sorted MCP config map keys before iteration to eliminate ID jitter on name collisions.
- **Non-Blocking Dashboard During Deep Uninstall (`internal/ui`)**: Isolated long-running uninstalls behind a dedicated `uninstallMu` (`TryLock`, returning `409 Conflict` on concurrent uninstall attempts) so concurrent `GET /api/state` reads never block.
- **Accurate `go install ...@vX.Y.Z` Version Reporting (`cmd/kitatlas`)**: Read `debug.ReadBuildInfo().Main.Version` on startup so Go-installed release binaries report the exact tag version instead of `-dev`.
- **Hardened `npx kitatlas` Launcher (`packaging/npm`)**: Added zero-dependency `HTTPS_PROXY`/`HTTP_PROXY`/`NO_PROXY` + Windows WinINET system proxy HTTP `CONNECT` TLS tunnel support (zero credential logging), `20 s` connect / `180 s` total timeouts, and atomic `.stage-*` directory extraction safe under concurrent first runs.
- **CLI Help Completeness (`cmd/kitatlas`)**: Documented `kitatlas update [--check] [--json]` in `kitatlas help`.

### Release & Community
- **Automated Release Notes & Optional npm Publishing (`.github/workflows/release.yml`)**: Automatically extracts the matching `CHANGELOG.md` section for GitHub Release notes and publishes `packaging/npm` with provenance when `NPM_TOKEN` is configured.
- **Open-Source Community Standards**: Added `SECURITY.md` and structured GitHub Issue templates (`.github/ISSUE_TEMPLATE/`).

---

## [0.5.4] - 2026-12-13

### Security
- **Zero-Secret User Env Backup Sanitization (`internal/uninstaller`)**: Filtered secret-shaped environment variable names (`*KEY*`, `*TOKEN*`, `*SECRET*`, `*PASS*`, etc.) and suspicious secret values via `redact.HasSuspiciousSecret` before writing `$KITATLAS_HOME/backups/env-*.json`.
- **Complete Secret Audit Coverage (`internal/engine`)**: Extended `kitatlas doctor` (`SUSPICIOUS_SECRET`) to inspect `InstallCmd` and `InstallRoot` in addition to `Usage`, `Notes`, `Path`, and `EnvKeys`.

### Fixed
- **Official Uninstaller Fallback for Protected `C:\Program Files\*` Apps**: Preserved the strict `IsProtectedPath` trash blocklist while allowing path-verified official uninstallers (`msiexec /x` or existing non-shell `.exe`) to run via `ActionOfficialUninstaller` with zero directory-trash steps; preserved Windows Uninstall Registry `InstallRoot` during `PostToolUse` auto-capture.
- **Package-Manager Uninstall Coverage & Process Stop Scope**: Added `choco`, `pnpm-global`, `bun-global`, and `cargo-install` to `resolvePkgManagerUninstall`; passed the resolved install root (instead of a single executable path) when stopping running processes during package-manager uninstall.
- **Hook Detection & Scoped npm Version Parsing**: Enabled `reSetupExec` to capture quoted installer paths containing spaces (e.g. `& "C:\My Downloads\Google Drive Setup.exe"`); stripped `@version` suffixes from scoped npm packages (e.g. `@openai/codex@latest` → `@openai/codex` / `codex`).
- **Dashboard UX, IME Composition & MCP Bridge Timeouts**:
  - Fixed the Overview "Recent Installs → View All" (`查看全部`) button click handler.
  - Aligned MCP App bridge timeouts with backend self-update (`210 s`) and deep-uninstall (`150 s`) durations instead of prematurely timing out at `30 s`.
  - Updated `#list-search` to re-render only `.list-card` rows in place so Chinese IME composition is never interrupted.
- **Cache Preservation & Dual-Stack Localhost Probe**: Stopped `handleMCPToggle` and non-rescan `handleConfig` saves from flushing the entire disk-size cache; added parallel IPv4/IPv6 (`127.0.0.1` + `[::1]`) probing for `localhost` URLs within the existing `40 ms` budget.

---

## [0.5.3] - 2026-12-12

### Performance & Zero-Idle Hardware Efficiency
- **Native Win32 Process Enumeration (`13 ms` vs `500–3,000 ms`)**: Replaced `powershell.exe Get-CimInstance Win32_Process` with pure Go standard-library Win32 syscalls (`CreateToolhelp32Snapshot`, `QueryFullProcessImageNameW`, `K32GetProcessMemoryInfo`) — zero child processes, zero WMI spikes, zero Defender AMSI scans, and zero external dependencies.
- **Native Win32 Uninstall Registry Reader (`18 ms` vs `~550 ms`)**: Replaced PowerShell registry polling with direct `advapi32.dll` calls (`RegOpenKeyExW`, `RegEnumKeyExW`, `RegQueryValueExW`) across HKLM 64-bit, HKLM WOW64 32-bit, and HKCU — cutting deep-uninstall modal preview latency by **58%** (`1.1–1.4 s` → `0.46–0.57 s`).
- **Persistent Disk-Size Cache & Stale-While-Revalidate (`$KITATLAS_HOME/sizecache.json`)**: Cached directory footprints survive IDE/OS restarts (15-minute TTL + directory `mtime` validation). Cold dashboard opens serve cached sizes in `< 1 ms` with zero recursive disk walks; stale/new directories refresh silently in a deduplicated 2-worker background queue without flickering to `0`.
- **Concurrent MCP Server Dispatch & Halved IPC Payload**: Dispatched `kitatlas_dashboard` / `kitatlas_app_api` concurrently so lightweight RPCs (`resources/read`, `ping`, `tools/list`) are never blocked; removed duplicate 50 KB JSON text mirroring in `kitatlas_app_api` (`107 KB` → `50 KB` per state payload); added startup warmup and a 3-second server state micro-cache.
- **Zero-Idle Frontend Sync & Memory Cap**: Added `debug.SetMemoryLimit(48 MiB)` for resident `mcp`/`ui` servers (`~15–17 MB` real working set); deduplicated initial MCP App boot fetch against host-pushed `tool-result` (including preventing early `focus` race); eliminated unnecessary 40 ms TCP dials on stopped desktop apps while preserving offline `web_url` metadata in receipts; paused polling completely when hidden (`0%` idle CPU/IPC).

### Added
- **Windows Uninstall Registry Integration (`internal/sysprobe`)**:
  - Automatically resolves official `DisplayName`, install path/root, and `UninstallString` for GUI/MSI installers (e.g. `GoogleDriveSetup.exe`, `msiexec /i`) during silent `PostToolUse` capture.
  - Safely parses quoted paths, unquoted Windows paths containing spaces (e.g. `C:\Program Files\...\uninstall.exe`), and normalizes `msiexec /I` → `/X` while strictly rejecting shell metacharacters.
  - Exposes path-verified official uninstallers transparently in the Deep Uninstall modal.
- **Dashboard "New Install" (`新装`) Indicator & Explicit Time Labels**:
  - Highlights software installed within the last 24 hours with a subtle emerald `新装` pill.
  - Distinguishes `安装于 ...` vs `发现于 ...` with exact local date-time hover tooltips (`YYYY-MM-DD HH:mm:ss`) and a 1.8 s highlight flash when hot-synced entries arrive.
- **CLI Unquoted-Space Guard (`kitatlas add`)**: Rejects stray unconsumed positional arguments with an actionable quote hint so space-containing paths like `C:\Program Files\...` are never silently truncated to `C:\Program`.

### Fixed
- **Anti-Degrade Auto-Capture & Clean Sub-Command Extraction**: Prevented `PostToolUse` auto-capture from overwriting curated assets' `Name`, `Summary`, `Usage`, `Kind`, or original `InstalledAt`; extracted only the matched install sub-command from chained shell scripts; blocked false merges of distinct executables inside shared containers (`D:\Tools`); merged directory-path manual upserts with existing drafts cleanly.
- **Registry False-Match Safety Guard**: Blocked low-confidence substring matches across distinct install roots and prevented portable (`zip-extract` / `direct-download`) apps from matching unrelated system installers; only path-verified matches default to `Checked: true`.
- **Updater Cross-Border Download Timeout**: Increased archive download timeout from 25 s to 180 s while keeping TLS handshake (15 s) and response header (20 s) fast-fail timeouts.
- **Canceled-Context Process Cache Poisoning**: Prevented aborted `ProbeProcesses(ctx)` calls from caching partial process lists.

---

## [0.5.1] - 2026-12-12

### Added
- **Automatic Dashboard Hot-Sync**: Added `< 0.2 ms` stat-based `store_revision` fast path (`GET /api/state?if_rev=<rev>`) with automatic refresh on tab switch, window focus/visibility, and visible background polling.

---

## [0.5.0] - 2026-12-12

### Added
- **Zero-Perception Silent Auto-Capture (`~50 ms`)**: `PostToolUse` hook resolves installed binaries/roots on disk and writes scrubbed records directly into `registry.json` with zero extra AI turns; supports `msiexec`, `setup/installer` `.exe`, direct `.exe` downloads, archive extractions, global package managers, and AI extensions (`agy`/`claude`/`codex`/`skills`).
- **Watch Directories UI & Noise Filtering**: Configure custom portable folders (e.g. `D:\Tools`) from the topbar gear modal while filtering out `unins*`, `vc_redist*`, `crashpad*`, and updater noise.
- **Uninstall History & Safe Incremental Env Rollback**: Zero-secret `history.json` audit log (max 50 entries) with one-click incremental User `PATH` and non-secret tool env restoration.
- **In-Place Zero-Secret MCP Enable / Disable**: Toggle `"disabled": true` (JSON) or `enabled = false` (Codex TOML) in place with `.kitatlas.bak` backups and self-protection for `kitatlas` MCP.
- **Opt-In SHA-256 Self-Updater & About Modal**: Added `kitatlas update [--check] [--json]` and UI "About & Update" tab verifying `checksums.txt` SHA-256 with atomic Windows hot-swap; zero background phone-home.

### Fixed
- Anchored install/uninstall hook regexes to shell command boundaries so prose inside commit messages or CLI descriptions never triggers false captures.

---

## [0.4.0] - [0.4.2] - 2026-12-12

### Added
- **Official Antigravity Left-Sidebar MCP App (SEP-1865)**: Native `global` sidebar + `aux_pane` integration (`kitatlas mcp --ui-only`, `~35` model tokens) with zero DOM/CDP hacks.
- **Powertools-Grade Visual Overview Dashboard**: 3 KPI cards, pure-SVG Disk & Category Donut chart, Top 5 Disk Consumers with `C:` drive amber warnings, clickable folder distribution, and semantic Light/Dark themes.
- **Geek-Grade Multi-Step Deep Uninstall**: Process stop → official uninstaller / package manager → entire install root to OS Recycle Bin → shortcuts & `HKCU\...\Run` → User `PATH`/env cleanup → optional `%APPDATA%` (unchecked by default).

---

## [0.1.0] - [0.3.1] - 2026-12-08

### Added
- Single-binary Go core (`scan`, `find --ai`, `add`, `show`, `rm`, `audit`, `doctor`, `plug`/`unplug`, `mcp`, `ui`).
- Concurrent 4-harness read-only scanner (Antigravity, Claude Code, Codex CLI, Cursor) + curated runtime probe.
- `100.0%` statement-covered Zero-Secret redaction engine (`internal/redact`) enforced in CI.
- Embedded zero-dependency web dashboard (`//go:embed`) + 6-platform GitHub Release workflow + SHA-256 verified `npx` launcher.
