package engine

import (
	"os"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/SuperWeili/kitatlas/internal/model"
)

// FindOptions controls asset filtering and ranking.
type FindOptions struct {
	Query           string
	Kind            string
	Harness         string
	Limit           int
	IncludeDisabled bool
}

// CompactHit is the ultra-low-token card returned by `kitatlas find --ai`.
// Lifecycle fields (uninstall/install_method/installed_by/notes) are omitted by default to save tokens,
// and populated only when full=true (`find --ai --full` or `show <id> --ai`).
type CompactHit struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	Harness       string   `json:"harness,omitempty"`
	Path          string   `json:"path"`
	Usage         string   `json:"usage,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	Env           []string `json:"env,omitempty"`
	Uninstall     string   `json:"uninstall,omitempty"`
	InstallRoot   string   `json:"install_root,omitempty"`
	InstallCmd    string   `json:"install_cmd,omitempty"`
	InstallMethod string   `json:"install_method,omitempty"`
	InstalledBy   string   `json:"installed_by,omitempty"`
	InstalledAt   string   `json:"installed_at,omitempty"`
	Notes         string   `json:"notes,omitempty"`
	OK            bool     `json:"ok"`
}

// CompactResult is the top-level JSON payload for `--ai` mode.
type CompactResult struct {
	Query string       `json:"q"`
	Hits  []CompactHit `json:"hits"`
	Total int          `json:"total"`
}

type scoredAsset struct {
	asset   model.Asset
	score   int
	fullAND bool
}

// Find searches assets by multi-term weighted relevance with optional kind/harness filters.
// When multiple terms are provided and at least one asset matches ALL terms, partial-only hits are suppressed
// to maximize signal and minimize --ai token consumption.
func Find(assets []model.Asset, opts FindOptions) ([]model.Asset, int) {
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(opts.Query)))
	kindFilter := strings.ToLower(strings.TrimSpace(opts.Kind))
	harnessFilter := strings.ToLower(strings.TrimSpace(opts.Harness))

	scored := make([]scoredAsset, 0, len(assets))
	hasFullAND := false
	for _, a := range assets {
		if !opts.IncludeDisabled && !a.Enabled {
			continue
		}
		if kindFilter != "" && strings.ToLower(string(a.Kind)) != kindFilter {
			continue
		}
		if harnessFilter != "" && strings.ToLower(a.Harness) != harnessFilter {
			continue
		}
		if len(terms) == 0 {
			bonus := 1
			if a.Source == "manual" {
				bonus = 5
			}
			scored = append(scored, scoredAsset{asset: a, score: bonus, fullAND: true})
			continue
		}
		s, matched := scoreAsset(a, terms)
		if s > 0 {
			full := matched == len(terms)
			if full {
				hasFullAND = true
			}
			scored = append(scored, scoredAsset{asset: a, score: s, fullAND: full})
		}
	}

	if hasFullAND && len(terms) > 1 {
		filtered := scored[:0]
		for _, sa := range scored {
			if sa.fullAND {
				filtered = append(filtered, sa)
			}
		}
		scored = filtered
	}

	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return strings.ToLower(scored[i].asset.Name) < strings.ToLower(scored[j].asset.Name)
	})

	total := len(scored)
	limit := opts.Limit
	if limit > 0 && len(scored) > limit {
		scored = scored[:limit]
	}

	out := make([]model.Asset, len(scored))
	for i, sa := range scored {
		out[i] = sa.asset
	}
	return out, total
}

func scoreAsset(a model.Asset, terms []string) (int, int) {
	name := strings.ToLower(a.Name)
	id := strings.ToLower(a.ID)
	kind := strings.ToLower(string(a.Kind))
	harness := strings.ToLower(a.Harness)
	summary := strings.ToLower(a.Summary)
	usage := strings.ToLower(a.Usage)
	path := strings.ToLower(a.Path)
	notes := strings.ToLower(a.Notes)
	uninstall := strings.ToLower(a.Uninstall)
	method := strings.ToLower(a.InstallMethod)
	installedBy := strings.ToLower(a.InstalledBy)

	nameWords := splitWords(name)
	summaryWords := splitWords(summary)

	total := 0
	matchedTerms := 0
	for _, term := range terms {
		termScore := 0
		termIsCJK := containsCJK(term)
		termRunes := utf8.RuneCountInString(term)

		switch {
		case name == term || id == term:
			termScore += 100
		case hasWord(nameWords, term):
			termScore += 70
		case strings.HasPrefix(name, term):
			termScore += 55
		case strings.Contains(name, term):
			termScore += 35
		}
		for _, tag := range a.Tags {
			lt := strings.ToLower(tag)
			if lt == term {
				termScore += 35
				break
			}
			if strings.Contains(lt, term) {
				termScore += 20
				break
			}
		}
		if kind == term || harness == term {
			termScore += 18
		}
		if hasWord(summaryWords, term) {
			termScore += 18
		} else if (termIsCJK || termRunes >= 5) && strings.Contains(summary, term) {
			termScore += 12
		}
		if method == term || installedBy == term {
			termScore += 14
		}
		if strings.Contains(usage, term) || strings.Contains(path, term) {
			termScore += 8
		}
		if (termIsCJK || termRunes >= 3) && (strings.Contains(notes, term) || strings.Contains(uninstall, term)) {
			termScore += 6
		}
		if termScore > 0 {
			matchedTerms++
			total += termScore
		}
	}
	if matchedTerms == 0 {
		return 0, 0
	}
	if matchedTerms == len(terms) && len(terms) > 1 {
		total += 40
	}
	if a.Source == "manual" {
		total += 10
	}
	return total, matchedTerms
}

func splitWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r))
	})
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}

func hasWord(words []string, term string) bool {
	for _, w := range words {
		if w == term {
			return true
		}
	}
	return false
}

// ToCompact converts matched assets into ultra-low-token AI cards with live path sanity check.
// Set full=true to include uninstall instructions, install metadata, and notes.
func ToCompact(query string, assets []model.Asset, total int, full bool) CompactResult {
	hits := make([]CompactHit, 0, len(assets))
	for _, a := range assets {
		ok := PathReachable(a.Path)
		hit := CompactHit{
			ID:      a.ID,
			Kind:    string(a.Kind),
			Harness: a.Harness,
			Path:    a.Path,
			Usage:   model.TruncateSummary(a.Usage, 140),
			Summary: model.TruncateSummary(a.Summary, 80),
			Env:     a.EnvKeys,
			OK:      ok,
		}
		if hit.Harness == "local" {
			hit.Harness = ""
		}
		if full {
			hit.Uninstall = model.TruncateSummary(a.Uninstall, 200)
			hit.InstallRoot = a.InstallRoot
			hit.InstallCmd = model.TruncateSummary(a.InstallCmd, 180)
			hit.InstallMethod = a.InstallMethod
			hit.InstalledBy = a.InstalledBy
			hit.InstalledAt = a.InstalledAt
			hit.Notes = model.TruncateSummary(a.Notes, 160)
		}
		hits = append(hits, hit)
	}
	return CompactResult{
		Query: query,
		Hits:  hits,
		Total: total,
	}
}

// PathReachable reports whether a local asset path currently exists on disk (or is an HTTP/HTTPS endpoint).
func PathReachable(p string) bool {
	p = strings.TrimSpace(p)
	if p == "" {
		return false
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return true
	}
	_, err := os.Stat(p)
	return err == nil
}
