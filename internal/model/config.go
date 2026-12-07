package model

import "strings"

// WatchDir declares a user-managed directory for shallow asset discovery.
type WatchDir struct {
	Path     string    `yaml:"path" json:"path"`
	Kind     AssetKind `yaml:"kind" json:"kind"`           // "app" | "script" | "runtime" | "service"
	MaxDepth int       `yaml:"max_depth" json:"max_depth"` // Default: 2
}

// Config lives at $KITATLAS_HOME/config.yaml and enables zero-code scanner & redaction customization.
type Config struct {
	SchemaVersion       int        `yaml:"schema_version" json:"schema_version"`
	WatchDirs           []WatchDir `yaml:"watch_dirs,omitempty" json:"watch_dirs,omitempty"`
	DisabledScanners    []string   `yaml:"disabled_scanners,omitempty" json:"disabled_scanners,omitempty"`
	IgnorePatterns      []string   `yaml:"ignore_patterns,omitempty" json:"ignore_patterns,omitempty"`
	ExtraRedactPatterns []string   `yaml:"extra_redact_patterns,omitempty" json:"extra_redact_patterns,omitempty"`
}

// DefaultConfig returns clean cross-platform defaults with zero personal paths hardcoded.
func DefaultConfig() Config {
	return Config{
		SchemaVersion: CurrentSchemaVersion,
		IgnorePatterns: []string{
			".git",
			"node_modules",
			"__pycache__",
			".venv",
			"venv",
			"dist",
			"target",
		},
	}
}

// IsScannerDisabled reports whether a scanner ID is explicitly disabled in config.yaml.
func (c Config) IsScannerDisabled(id string) bool {
	for _, disabled := range c.DisabledScanners {
		if strings.EqualFold(strings.TrimSpace(disabled), id) {
			return true
		}
	}
	return false
}
