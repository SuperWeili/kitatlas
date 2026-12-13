# Security Policy

## Security Guarantees

KitAtlas is designed as a **local-first, Zero-Secret** developer tool:

- **Zero Secrets Stored**: Scanners, hooks, backups, and registry exports only retain environment variable *names* and redact token/key/password patterns via `internal/redact` (enforced at **100.0%** statement coverage in CI).
- **Localhost-Only UI**: `kitatlas ui` binds strictly to `127.0.0.1` with an ephemeral session token, strict `Host`/`Origin` validation, and `Content-Security-Policy`.
- **Safe Reversible Uninstall**: Protected OS and shared toolchain directories are blocked from deletion; file removals move targets to the OS Recycle Bin / Trash rather than permanent `rm -rf`.
- **Verified Binary Updates**: Both `kitatlas update` and the `npx` launcher verify SHA-256 checksums against `checksums.txt` over HTTPS before executing downloaded binaries.

## Supported Versions

Security fixes are applied to the latest minor release line (`v0.5.x`) and `main`.

## Reporting a Vulnerability

Please **do not** disclose security vulnerabilities in public GitHub issues.

1. Use **GitHub Security Advisories** ("Report a vulnerability") on [SuperWeili/kitatlas](https://github.com/SuperWeili/kitatlas/security/advisories/new).
2. Include the affected KitAtlas version, operating system, reproduction steps, and potential impact.
3. Never attach real API keys, tokens, or unredacted environment backups.

We aim to acknowledge reports within **48 hours** and release a verified fix as quickly as possible.
