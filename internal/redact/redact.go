package redact

import (
	"regexp"
	"sort"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
)

const Placeholder = "<REDACTED>"

type rule struct {
	re   *regexp.Regexp
	repl string
}

// Built-in zero-secret patterns ordered from most specific to generic key/value pairs.
var builtinRules = []rule{
	// Provider-specific high-confidence secret formats
	{regexp.MustCompile(`\bsk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_\-]{12,}\b`), Placeholder},
	{regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{16,}\b`), Placeholder},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`), Placeholder},
	{regexp.MustCompile(`\bAIza[0-9A-Za-z\-_]{20,}\b`), Placeholder},
	{regexp.MustCompile(`\bxox[baprs]-[0-9A-Za-z\-]{10,}\b`), Placeholder},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), Placeholder},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`), Placeholder},
	// URL basic-auth credentials: https://user:secret@host
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+\-.]*://[^:/@\s]+:)([^@\s]+)(@)`), "${1}" + Placeholder + "${3}"},
	// Authorization headers / bearer tokens / x-api-key headers
	{regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9\-\._~\+\/]{8,}=*`), "${1} " + Placeholder},
	{regexp.MustCompile(`(?i)\b(x-api-key)\s*[:=]\s*("[^"]+"|'[^']+'|[^\s"';,]+)`), "${1}: " + Placeholder},
	// CLI flag secrets: --api-key=xxx, --token xxx (anchored to start/whitespace so hyphenated prose like "low-token tool" is never mangled)
	{regexp.MustCompile(`(?i)((?:^|[\s(["'])--?(?:api[-_]?key|access[-_]?token|auth[-_]?token|token|secret|password|passwd|client[-_]?secret)(?:=|\s+))("[^"]+"|'[^']+'|[^\s"']+)`), "${1}" + Placeholder},
	// Inline env assignment: OPENAI_API_KEY=xxx
	{regexp.MustCompile(`(?i)\b([A-Z0-9_]*(?:API_KEY|ACCESS_KEY|SECRET|TOKEN|PASSWORD|PASSWD|PRIVATE_KEY|CREDENTIAL)[A-Z0-9_]*)=("[^"]+"|'[^']+'|[^\s"';,]+)`), "${1}=" + Placeholder},
}

// CompileExtra compiles user-defined regex patterns from config.yaml.
func CompileExtra(patterns []string) ([]*regexp.Regexp, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}

// EnvKeysOnly extracts sorted environment variable names and discards every value.
func EnvKeysOnly(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		k = strings.TrimSpace(k)
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// EnvKeysFromAny extracts sorted keys from generic JSON/TOML maps while discarding all values.
func EnvKeysFromAny(env map[string]any) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		k = strings.TrimSpace(k)
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// ScrubText replaces any detected credential or secret pattern with <REDACTED>.
func ScrubText(s string, extra []*regexp.Regexp) string {
	if s == "" {
		return s
	}
	out := s
	for _, r := range builtinRules {
		out = r.re.ReplaceAllString(out, r.repl)
	}
	for _, re := range extra {
		out = re.ReplaceAllString(out, Placeholder)
	}
	return out
}

var reSecretFlagName = regexp.MustCompile(`(?i)^--?(?:api[-_]?key|access[-_]?token|auth[-_]?token|token|secret|password|passwd|client[-_]?secret)$`)

// ScrubArgs returns a new slice with every argument scrubbed, including adjacent value arguments
// following secret CLI flags (e.g. ["--api-key", "raw_secret"]).
func ScrubArgs(args []string, extra []*regexp.Regexp) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, len(args))
	redactNext := false
	for i, arg := range args {
		if redactNext {
			out[i] = Placeholder
			redactNext = false
			continue
		}
		out[i] = ScrubText(arg, extra)
		if reSecretFlagName.MatchString(strings.TrimSpace(arg)) {
			redactNext = true
		}
	}
	return out
}

// SanitizeAsset enforces the Zero-Secret Policy on all text fields of an Asset before persistence.
func SanitizeAsset(a *model.Asset, extra []*regexp.Regexp) {
	if a == nil {
		return
	}
	a.Name = ScrubText(a.Name, extra)
	a.Summary = ScrubText(a.Summary, extra)
	a.Usage = ScrubText(a.Usage, extra)
	a.Uninstall = ScrubText(a.Uninstall, extra)
	a.Notes = ScrubText(a.Notes, extra)
	a.Path = ScrubText(a.Path, extra)
	a.InstallRoot = ScrubText(a.InstallRoot, extra)
	a.InstallCmd = ScrubText(a.InstallCmd, extra)
	for i, ep := range a.Endpoints {
		a.Endpoints[i] = ScrubText(ep, extra)
	}
	for i, tag := range a.Tags {
		a.Tags[i] = ScrubText(tag, extra)
	}
	if len(a.EnvKeys) > 0 {
		seen := make(map[string]struct{}, len(a.EnvKeys))
		cleaned := make([]string, 0, len(a.EnvKeys))
		for _, k := range a.EnvKeys {
			// Guard against accidental "KEY=VALUE" input by keeping only the key part.
			if idx := strings.IndexByte(k, '='); idx >= 0 {
				k = k[:idx]
			}
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				cleaned = append(cleaned, k)
			}
		}
		sort.Strings(cleaned)
		a.EnvKeys = cleaned
	}
}

// HasSuspiciousSecret reports whether s still matches any built-in secret pattern.
func HasSuspiciousSecret(s string) bool {
	if s == "" {
		return false
	}
	return ScrubText(s, nil) != s
}
