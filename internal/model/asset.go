package model

import (
	"strings"
	"time"
	"unicode"
)

const CurrentSchemaVersion = 1

// AssetKind classifies every indexed AI extension or local developer asset.
type AssetKind string

const (
	KindSkill   AssetKind = "skill"
	KindMCP     AssetKind = "mcp"
	KindPlugin  AssetKind = "plugin"
	KindRule    AssetKind = "rule"
	KindRuntime AssetKind = "runtime"
	KindApp     AssetKind = "app"
	KindScript  AssetKind = "script"
	KindService AssetKind = "service"
)

// AllKinds lists every supported AssetKind for validation and help output.
var AllKinds = []AssetKind{
	KindSkill, KindMCP, KindPlugin, KindRule,
	KindRuntime, KindApp, KindScript, KindService,
}

// ValidKind reports whether k is a supported AssetKind.
func ValidKind(k string) bool {
	for _, kind := range AllKinds {
		if string(kind) == k {
			return true
		}
	}
	return false
}

// Asset is the unified schema v1 record shared across scanners, registry, CLI, plugins, and UI.
type Asset struct {
	ID              string         `json:"id"`
	SchemaVersion   int            `json:"schema_version"`
	Name            string         `json:"name"`
	Kind            AssetKind      `json:"kind"`
	Source          string         `json:"source"`  // "auto" | "manual"
	Harness         string         `json:"harness"` // "antigravity" | "codex" | "claude-code" | "cursor" | "local"
	Scope           string         `json:"scope"`   // "global" | "workspace" | "system"
	Path            string         `json:"path"`
	InstallRoot     string         `json:"install_root,omitempty"` // True installation root folder (e.g. D:\PhoneBox, D:\platform-tools).
	InstallCmd      string         `json:"install_cmd,omitempty"`  // Redacted original install command captured at install time.
	InstalledAt     string         `json:"installed_at,omitempty"` // First install timestamp (RFC3339).
	Enabled         bool           `json:"enabled"`
	Summary         string         `json:"summary"`
	Usage           string         `json:"usage,omitempty"`
	Uninstall       string         `json:"uninstall,omitempty"`      // Exact cleanup/uninstall steps (never auto-executed blindly).
	InstallMethod   string         `json:"install_method,omitempty"` // winget|scoop|brew|npm-global|pipx|uv-tool|go-install|zip-extract|git-clone|ai-script|manual
	InstalledBy     string         `json:"installed_by,omitempty"`   // antigravity|codex|claude-code|cursor|manual
	Notes           string         `json:"notes,omitempty"`          // Ports, prerequisites, or setup caveats.
	Tags            []string       `json:"tags,omitempty"`
	EnvKeys         []string       `json:"env_keys,omitempty"` // Keys ONLY; values are never stored.
	Endpoints       []string       `json:"endpoints,omitempty"`
	EstimatedTokens int            `json:"estimated_tokens,omitempty"`
	SchemaTokens    int            `json:"schema_tokens,omitempty"` // Full JSON tool schemas + instructions token count (measured from local cache).
	ToolCount       int            `json:"tool_count,omitempty"`    // Exact MCP tool count discovered from local schema cache.
	TokenSource     string         `json:"token_source,omitempty"`  // "measured_lazy" | "measured_full" | "unmeasured"
	Bytes           int64          `json:"bytes,omitempty"`
	Health          string         `json:"health,omitempty"` // "ok" | "missing_path" | "warning"
	Ext             map[string]any `json:"ext,omitempty"`    // Reserved for future external extensions.
	UpdatedAt       string         `json:"updated_at"`
}

// AssetEnvelope wraps persisted JSON files (registry.json and snapshot.auto.json).
type AssetEnvelope struct {
	SchemaVersion int     `json:"schema_version"`
	UpdatedAt     string  `json:"updated_at"`
	Assets        []Asset `json:"assets"`
}

// NowRFC3339 returns the current UTC timestamp in RFC3339 format.
func NowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// MakeID builds a deterministic, URL-safe asset ID such as "antigravity:skill:pdf".
func MakeID(harness string, kind AssetKind, name string) string {
	return slug(harness) + ":" + slug(string(kind)) + ":" + slug(name)
}

func slug(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if out == "" {
		return "unnamed"
	}
	return out
}

// EstimateTokens estimates LLM token usage for mixed ASCII/CJK text without external tokenizers.
// Heuristic: ~4 ASCII characters per token, ~1.5 CJK runes per token.
func EstimateTokens(text string) int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	var asciiChars, cjkRunes int
	for _, r := range trimmed {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			cjkRunes++
		} else {
			asciiChars++
		}
	}
	est := int(float64(asciiChars)/4.0 + float64(cjkRunes)/1.5 + 0.5)
	if est < 1 {
		return 1
	}
	return est
}

// TruncateSummary trims and caps a summary to maxRunes for compact display and token efficiency.
func TruncateSummary(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
