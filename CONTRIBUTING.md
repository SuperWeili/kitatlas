# Contributing to KitAtlas

Thank you for helping make **KitAtlas** the fastest, cleanest local asset atlas for AI coding agents and developers!

## Core Engineering Principles

Before opening a PR, please keep KitAtlas's core design guardrails in mind:

1. **Stay Tiny & Fast**: Prefer Go's standard library. Avoid introducing heavy third-party dependencies or bloated frameworks.
2. **Zero-Secret Policy**: Never store or print environment variable values, API tokens, or credentials. All new scanners must extract *key names only* (`redact.EnvKeysOnly` / `redact.EnvKeysFromAny`) and pass assets through `RunAll`'s centralized sanitization. `internal/redact` must stay at **100% statement coverage**.
3. **Read-Only by Default**: Scanners must never modify user IDE/agent configuration files.
4. **Cross-Platform**: Always use `filepath.Join` / `filepath.Clean` and verify behavior on Windows, macOS, and Linux.

---

## How to Add a New Harness Scanner (~20 Minutes)

Adding support for a new AI tool (e.g., Windsurf, Zed, OpenCode, Gemini CLI) only requires one ~80-line file implementing the 2-method `Scanner` interface:

```go
type Scanner interface {
    ID() string
    Scan(ctx context.Context, opts Options) ([]model.Asset, error)
}
```

### Steps

1. Create `internal/scanner/<harness>.go` implementing `ID()` and `Scan(ctx, opts)`.
2. Reuse shared helpers in `internal/scanner/helpers.go` (`scanSkillDir`, `parseMCPConfigFile`, `scanRuleFile`, `readManifestPlugin`).
3. Register your scanner in `DefaultScanners()` inside `internal/scanner/scanner.go`.
4. Add a unit test using `t.TempDir()` verifying discovery **and** that synthetic secrets inside config files are stripped to `<REDACTED>` or dropped.
5. Run the local verification checks:

```bash
go test -v ./...
go test -coverprofile=redact.out ./internal/redact && go tool cover -func=redact.out
go build -ldflags="-s -w" -o bin/kitatlas ./cmd/kitatlas
```

---

## Pull Request Checklist

- [ ] `go test ./...` passes cleanly
- [ ] `internal/redact` retains `100.0%` coverage
- [ ] No personal absolute paths hardcoded
- [ ] Code formatted with `gofmt`
