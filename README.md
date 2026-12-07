# KitAtlas

> **Local-First AI & Dev Asset Atlas** — One tiny Go binary giving humans a unified asset map and AI agents a token-saving local index.

KitAtlas discovers, audits, and indexes all your **AI extensions** (Skills, MCP servers, Plugins, Rules across Antigravity, Codex CLI, Claude Code, and Cursor) alongside your **local developer runtimes, apps, and scripts** — **100% read-only, zero secrets stored, ~3.7 MB single binary**.

## Why KitAtlas?

- **Stop losing track of tools & scripts**: Know exact directories and launch commands for every Skill, MCP, Plugin, Runtime, and custom script across multiple AI harnesses.
- **Cut exploration token waste by 80–95%**: `kitatlas find <query> --ai` returns ultra-compact JSON cards (`~60–200 tokens`) instead of letting AI blindly search your disk or reinstall tools.
- **Zero-Secret Policy**: Only environment variable *names* are indexed (`env_keys`); values and inline tokens (`sk-*`, `ghp_*`, `Bearer`, URL credentials, CLI flags) are scrubbed with 100% unit-test coverage.
- **Blazing Fast & Zero Dependencies**: Single native Go binary (~3.7 MB), millisecond startup, concurrent full-machine scan in `< 100 ms`.

## Quick Start

```bash
# 1. Read-only full-machine scan & X-ray summary
kitatlas scan

# 2. Ultra-low-token search for AI agents (or human table without --ai)
kitatlas find "jdk java" --ai
kitatlas find powertools

# 3. Register a local runtime, app, or reusable script
kitatlas add \
  --name "Java 17 (JDK 17.0.12)" \
  --kind runtime \
  --path "D:\jdk17\jdk-17.0.12" \
  --usage "Set JAVA_HOME=D:\jdk17\jdk-17.0.12" \
  --tags "java,jdk17,maven" \
  --env "JAVA_HOME"

# 4. Audit baseline token bloat & duplicate MCPs
kitatlas audit

# 5. Check broken paths & secret hygiene
kitatlas doctor
```

## Storage Layout (`KITATLAS_HOME`, default `~/.kitatlas`)

KitAtlas cleanly separates configuration, curated entries, and auto-discovered cache:

- `config.yaml` — Custom `watch_dirs`, `disabled_scanners`, `ignore_patterns`, `extra_redact_patterns`
- `registry.json` — Explicitly registered local apps, runtimes, scripts, and launch commands (Git-friendly, zero secrets)
- `snapshot.auto.json` — Ephemeral auto-discovery cache rebuilt by `kitatlas scan`

## Roadmap

- [x] **Stage 1 (`v0.1.0`)**: Go single-binary core (`scan`, `find --ai`, `add`/`rm`, `audit`, `doctor`), 4 AI harness scanners, 100%-covered Zero-Secret redaction
- [ ] **Stage 2 (`v0.2.0`)**: Multi-harness native plugins (`kitatlas plug antigravity|codex|claude|cursor`), read-only install-reminder Hook, optional minimal `--with-mcp` server
- [ ] **Stage 3 (`v0.3.0`)**: Embedded single-file zero-dependency HTML UI powering both `kitatlas ui` browser dashboard and Antigravity native sidecar panel (0 LLM tokens)

## License

MIT
