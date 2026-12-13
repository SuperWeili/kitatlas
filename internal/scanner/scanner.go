package scanner

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
)

// Options carries read-only scan context shared across every Scanner implementation.
type Options struct {
	HomeDir      string
	WorkspaceDir string
	Config       model.Config
}

// Scanner is the 2-method extension contract for discovering AI or local assets.
// Adding a new harness (e.g. Windsurf, Zed, OpenCode) only requires one ~80-line file implementing Scanner.
type Scanner interface {
	ID() string
	Scan(ctx context.Context, opts Options) ([]model.Asset, error)
}

// Result holds the aggregated, redacted, deduplicated scan outcome.
type Result struct {
	Assets     []model.Asset
	Harnesses  []string
	Warnings   []string
	DurationMS int64
}

// DefaultScanners returns all built-in read-only scanners.
func DefaultScanners() []Scanner {
	return []Scanner{
		antigravityScanner{},
		codexScanner{},
		claudeScanner{},
		cursorScanner{},
		runtimesScanner{},
		watchDirsScanner{},
	}
}

// RunAll executes all enabled scanners concurrently with per-scanner timeouts and enforces Zero-Secret redaction.
func RunAll(ctx context.Context, opts Options, scanners []Scanner) (Result, error) {
	start := time.Now()
	extraRedact, err := redact.CompileExtra(opts.Config.ExtraRedactPatterns)
	if err != nil {
		return Result{}, fmt.Errorf("invalid extra_redact_patterns: %w", err)
	}

	var wg sync.WaitGroup
	perScanner := make([][]model.Asset, len(scanners))
	perWarn := make([]string, len(scanners))

	for idx, sc := range scanners {
		if opts.Config.IsScannerDisabled(sc.ID()) {
			continue
		}
		wg.Add(1)
		go func(i int, s Scanner) {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			found, serr := s.Scan(sctx, opts)
			if serr != nil {
				perWarn[i] = fmt.Sprintf("scanner %s: %v", s.ID(), serr)
			}
			perScanner[i] = found
		}(idx, sc)
	}
	wg.Wait()

	var (
		raw      []model.Asset
		warnings []string
	)
	for i := range perScanner {
		if perWarn[i] != "" {
			warnings = append(warnings, perWarn[i])
		}
		raw = append(raw, perScanner[i]...)
	}

	now := model.NowRFC3339()
	seenID := make(map[string]struct{}, len(raw))
	seenPathKind := make(map[string]struct{}, len(raw))
	harnessSet := make(map[string]struct{})
	out := make([]model.Asset, 0, len(raw))

	for i := range raw {
		a := raw[i]
		a.SchemaVersion = model.CurrentSchemaVersion
		if a.Source == "" {
			a.Source = "auto"
		}
		if a.ID == "" {
			a.ID = model.MakeID(a.Harness, a.Kind, a.Name)
		}
		if a.UpdatedAt == "" {
			a.UpdatedAt = now
		}
		if a.Health == "" {
			a.Health = "ok"
		}
		// Enforce Zero-Secret Policy centrally on every single discovered asset.
		redact.SanitizeAsset(&a, extraRedact)

		pk := string(a.Kind) + "|" + a.Harness + "|" + canonicalPathKey(a.Path)
		if a.Kind == model.KindMCP {
			// Multiple MCP servers legitimately share one config file (mcp_config.json / config.toml).
			pk = string(a.Kind) + "|" + a.Harness + "|" + strings.ToLower(strings.TrimSpace(a.Name)) + "|" + canonicalPathKey(a.Path)
		}
		if a.Path != "" {
			if _, dup := seenPathKind[pk]; dup {
				continue
			}
			seenPathKind[pk] = struct{}{}
		}
		if _, dup := seenID[a.ID]; dup {
			a.ID = a.ID + "-" + shortHash(a.Path)
		}
		seenID[a.ID] = struct{}{}
		if a.Harness != "" && a.Harness != "local" {
			harnessSet[a.Harness] = struct{}{}
		}
		out = append(out, a)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Harness != out[j].Harness {
			return out[i].Harness < out[j].Harness
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})

	harnesses := make([]string, 0, len(harnessSet))
	for h := range harnessSet {
		harnesses = append(harnesses, h)
	}
	sort.Strings(harnesses)
	sort.Strings(warnings)

	return Result{
		Assets:     out,
		Harnesses:  harnesses,
		Warnings:   warnings,
		DurationMS: time.Since(start).Milliseconds(),
	}, nil
}

func canonicalPathKey(p string) string {
	lower := strings.ToLower(strings.TrimSpace(p))
	if lower == "" || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return normKey(p)
	}
	if realPath, err := filepath.EvalSymlinks(p); err == nil && realPath != "" {
		return normKey(realPath)
	}
	return normKey(p)
}

func normKey(p string) string {
	if p == "" {
		return ""
	}
	lower := strings.ToLower(strings.TrimSpace(p))
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return lower
	}
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func shortHash(s string) string {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return fmt.Sprintf("%04x", h&0xffff)
}
