# KitAtlas — AI Agent Installation & Uninstallation Runbook

This guide is designed for AI coding agents (**Antigravity**, **Claude Code**, **Codex CLI**, **Cursor**, etc.) installing, updating, or uninstalling **KitAtlas** on behalf of a user.

## Non-Negotiable Safety Rules

1. **Zero Admin / Zero Root**: Never request `sudo`, UAC elevation, or write into `C:\Program Files`, `/usr/bin`, or other protected OS directories.
2. **Preserve Everything Else**: Never delete, overwrite, or disable other plugins, accounts, chat transcripts, or unrelated MCP/Skill configs. (`kitatlas plug` automatically creates `.kitatlas.bak` backups before editing shared config files.)
3. **Never Force-Quit the Host IDE**: Do **not** run `taskkill`, `pkill`, `killall`, or restart the user's running Antigravity / Cursor / Claude / Codex client during installation. Finish installation cleanly and remind the user at the end if a reload/restart is needed.
4. **Verify SHA-256**: When downloading a pre-built release archive from GitHub Releases, always verify its SHA-256 hash against `checksums.txt` before extracting.
5. **Zero Secrets**: Never pass raw API keys, tokens, or passwords to any `kitatlas` command.

---

## Step 1 — Detect OS, Architecture & Existing Binary

Determine the host OS (`windows`, `darwin`, `linux`) and CPU architecture (`amd64`, `arm64`).

Check whether `kitatlas` is already installed:
- If `kitatlas` is already on `PATH` and works (`kitatlas version`), you can upgrade in place with `kitatlas update` (or follow Step 2 to overwrite the existing binary cleanly) without changing its directory or `--home` data folder.

---

## Step 2 — Install the Single Binary (Zero Dependencies)

KitAtlas is a self-contained Go binary (~9 MB). It requires **no Node.js**, **no Python**, and **no `npm install`**.

### Preferred Method: Pre-Built Release Binary + SHA-256 Verification

1. Fetch the latest release tag (e.g. `v0.6.0`) from:
   - `https://api.github.com/repos/SuperWeili/kitatlas/releases/latest` (or `gh release view --repo SuperWeili/kitatlas --json tagName` if `gh` is available).
2. Download the matching archive and `checksums.txt` from:
   - Windows: `kitatlas_<version>_windows_<amd64|arm64>.zip`
   - macOS: `kitatlas_<version>_darwin_<amd64|arm64>.tar.gz`
   - Linux: `kitatlas_<version>_linux_<amd64|arm64>.tar.gz`
   - Checksums: `checksums.txt`
   *(Note: `<version>` has no leading `v`, e.g. `kitatlas_0.6.0_windows_amd64.zip`.)*
3. Verify the archive SHA-256 matches the corresponding line in `checksums.txt`:
   - Windows (PowerShell): `(Get-FileHash <archive> -Algorithm SHA256).Hash.ToLower()`
   - macOS / Linux: `shasum -a 256 <archive>` or `sha256sum <archive>`
   - **Abort immediately if the checksum does not match.**
4. Extract `kitatlas` (or `kitatlas.exe`) into a clean user-owned directory:
   - **Windows**: Prefer a user-owned non-system directory (e.g. `D:\Tools\kitatlas` if `D:\` exists and the user keeps tools on `D:\`, otherwise `%LOCALAPPDATA%\kitatlas\bin`) and add that directory to the **User** `PATH` if not already present.
   - **macOS / Linux**: Place in `~/.local/bin/kitatlas`, run `chmod +x ~/.local/bin/kitatlas`, and ensure `~/.local/bin` is on `PATH`.

### Fallback Methods (If Direct Release Download Is Blocked)

- **Go 1.24+ already installed**:
  ```bash
  go install github.com/SuperWeili/kitatlas/cmd/kitatlas@latest
  ```
- **Zero-install evaluation via `npx` (Node.js 18+)**:
  ```bash
  npx -y kitatlas scan
  npx -y kitatlas ui
  ```

---

## Step 3 — Connect Detected AI Harnesses

1. Preview planned file writes first (read-only dry run):
   ```bash
   kitatlas plug all --dry-run
   ```
   *(If the user requested a custom data directory such as `D:\DevHub\kitatlas`, pass `--home "<dir>"` to both `plug` and `scan`.)*
2. Apply native integration (connects all detected harnesses — Antigravity, Claude Code, Codex CLI, Cursor — without touching unrelated entries):
   ```bash
   kitatlas plug all
   ```
   - Or target a single harness if the user asked for one: `kitatlas plug antigravity` / `codex` / `claude` / `cursor`.
   - For **Antigravity**, `kitatlas plug antigravity` installs the official SEP-1865 MCP App (`--ui-only`, ~35 tokens), `SKILL.md`, 4-line `rules/AGENTS.md`, and `hooks.json`.

---

## Step 4 — Verify & Report Back

Run both verification commands and report the exact output to the user:

```bash
kitatlas version
kitatlas scan
```

Your final message to the user **must** include:
1. Installed KitAtlas **version** and exact **binary path** (plus data directory if `--home` was used).
2. Which AI harnesses were connected (`antigravity`, `claude`, `codex`, `cursor`).
3. A reminder:
   - **Antigravity**: Reload/restart the client (or refresh MCP servers) so the **KitAtlas** panel appears in the sidebar.
   - **Browser UI**: They can also open the dashboard anytime via `kitatlas ui`.

---

## Updating KitAtlas

- **Via CLI**: Run `kitatlas update` (checks GitHub Releases, verifies SHA-256, replaces binary atomically, and refreshes plugged harness manifests while preserving user flags).
- **Via Dashboard**: Open KitAtlas → Settings (`⚙`) → **About & Updates** → **Check for Updates** → **One-Click Update**.

---

## Clean Uninstallation

When asked to uninstall KitAtlas:

1. Disconnect all harness plugins cleanly (removes only KitAtlas-owned files/blocks and restores clean configs; **zero impact on chat history, accounts, or other plugins**):
   ```bash
   kitatlas unplug all
   ```
2. Delete the `kitatlas` / `kitatlas.exe` binary (and remove its directory from User `PATH` if dedicated to KitAtlas).
3. **Personal Data Preservation**: By default, keep `$KITATLAS_HOME` (`~/.kitatlas` or the user's `--home` folder) so the user's install ledger and backups are not lost. Only remove `$KITATLAS_HOME` if the user explicitly asks to delete all KitAtlas data.
