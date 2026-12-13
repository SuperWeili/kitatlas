package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
	"github.com/SuperWeili/kitatlas/internal/redact"
)

// Issue describes one health, drift, or safety finding discovered by `kitatlas doctor`.
type Issue struct {
	Severity string `json:"severity"` // "error" | "warn"
	AssetID  string `json:"asset_id"`
	Name     string `json:"name"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// DoctorReport summarizes path reachability and hygiene checks across all assets.
type DoctorReport struct {
	Checked int     `json:"checked"`
	Healthy int     `json:"healthy"`
	Issues  []Issue `json:"issues,omitempty"`
}

// Doctor verifies physical path existence, duplicate IDs, usage completeness, and secret hygiene.
func Doctor(assets []model.Asset) DoctorReport {
	rep := DoctorReport{Checked: len(assets)}
	seenID := make(map[string]bool, len(assets))

	for _, a := range assets {
		hasError := false

		if seenID[a.ID] {
			rep.Issues = append(rep.Issues, Issue{
				Severity: "warn",
				AssetID:  a.ID,
				Name:     a.Name,
				Code:     "DUPLICATE_ID",
				Message:  "Duplicate asset ID detected across store layers.",
			})
		}
		seenID[a.ID] = true

		if !pathReachable(a.Path) {
			hasError = true
			rep.Issues = append(rep.Issues, Issue{
				Severity: "error",
				AssetID:  a.ID,
				Name:     a.Name,
				Code:     "MISSING_PATH",
				Message:  fmt.Sprintf("Path does not exist on disk: %s", a.Path),
			})
		}

		if assetHasSuspiciousSecret(a) {
			hasError = true
			rep.Issues = append(rep.Issues, Issue{
				Severity: "error",
				AssetID:  a.ID,
				Name:     a.Name,
				Code:     "SUSPICIOUS_SECRET",
				Message:  "Potential unredacted secret detected; re-save or sanitize this entry immediately.",
			})
		}

		if a.Source == "manual" && strings.TrimSpace(a.Usage) == "" &&
			(a.Kind == model.KindScript || a.Kind == model.KindApp || a.Kind == model.KindService) {
			rep.Issues = append(rep.Issues, Issue{
				Severity: "warn",
				AssetID:  a.ID,
				Name:     a.Name,
				Code:     "MISSING_USAGE",
				Message:  "Manual asset has no usage/launch hint; add `--usage` so humans and AI know how to start it.",
			})
		}

		if !hasError {
			rep.Healthy++
		}
	}

	sort.Slice(rep.Issues, func(i, j int) bool {
		if rep.Issues[i].Severity != rep.Issues[j].Severity {
			return rep.Issues[i].Severity < rep.Issues[j].Severity // "error" before "warn"
		}
		return rep.Issues[i].AssetID < rep.Issues[j].AssetID
	})
	return rep
}

func assetHasSuspiciousSecret(a model.Asset) bool {
	for _, field := range []string{a.Name, a.Summary, a.Usage, a.Uninstall, a.Notes, a.Path, a.InstallRoot, a.InstallCmd} {
		if redact.HasSuspiciousSecret(field) {
			return true
		}
	}
	for _, ep := range a.Endpoints {
		if redact.HasSuspiciousSecret(ep) {
			return true
		}
	}
	for _, tag := range a.Tags {
		if redact.HasSuspiciousSecret(tag) {
			return true
		}
	}
	for _, ek := range a.EnvKeys {
		if strings.Contains(ek, "=") || redact.HasSuspiciousSecret(ek) {
			return true
		}
	}
	return false
}
