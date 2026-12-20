package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/SuperWeili/kitatlas/internal/model"
)

const (
	// OversizedRuleBytes mirrors Antigravity's 24 KB per-rule cap.
	OversizedRuleBytes  = 24000
	OversizedRuleTokens = 4000
)

// HarnessAudit summarizes baseline context consumption for one AI harness.
type HarnessAudit struct {
	Harness             string `json:"harness"`
	Skills              int    `json:"skills"`
	MCPs                int    `json:"mcps"`
	Plugins             int    `json:"plugins"`
	Rules               int    `json:"rules"`
	RuleTokens          int    `json:"rule_tokens"`
	SkillMetaTokens     int    `json:"skill_meta_tokens"`
	MCPTokens           int    `json:"mcp_tokens"`
	TotalBaselineTokens int    `json:"total_baseline_tokens"`
}

// DuplicateGroup highlights an MCP server or Skill configured redundantly across configs or roots.
type DuplicateGroup struct {
	Name      string   `json:"name"`
	Harnesses []string `json:"harnesses"`
	Paths     []string `json:"paths,omitempty"`
	Count     int      `json:"count"`
}

// AuditReport captures full-machine asset distribution and token-bloat diagnostics.
type AuditReport struct {
	TotalAssets          int                     `json:"total_assets"`
	EnabledAssets        int                     `json:"enabled_assets"`
	CountsByKind         map[model.AssetKind]int `json:"counts_by_kind"`
	Harnesses            []HarnessAudit          `json:"harnesses"`
	TotalRuleTokens      int                     `json:"total_rule_tokens"`
	TotalSkillMetaTokens int                     `json:"total_skill_meta_tokens"`
	TotalMCPTokens       int                     `json:"total_mcp_tokens"`
	TotalBaselineTokens  int                     `json:"total_baseline_tokens"`
	DuplicateMCPs        []DuplicateGroup        `json:"duplicate_mcps,omitempty"`
	DuplicateSkills      []DuplicateGroup        `json:"duplicate_skills,omitempty"`
	OversizedRules       []model.Asset           `json:"oversized_rules,omitempty"`
	Recommendations      []string                `json:"recommendations,omitempty"`
}

// Audit computes per-harness token footprint, duplicate MCPs, and oversized always-on rules.
func Audit(assets []model.Asset) AuditReport {
	rep := AuditReport{
		TotalAssets:  len(assets),
		CountsByKind: make(map[model.AssetKind]int),
	}

	byHarness := make(map[string]*HarnessAudit)
	type dupAcc struct {
		name      string
		harnesses []string
		paths     []string
	}
	mcpGroups := make(map[string]*dupAcc)
	skillGroups := make(map[string]*dupAcc)

	for _, a := range assets {
		rep.CountsByKind[a.Kind]++
		if a.Enabled {
			rep.EnabledAssets++
		}
		if a.Harness != "" && a.Harness != "local" {
			ha, ok := byHarness[a.Harness]
			if !ok {
				ha = &HarnessAudit{Harness: a.Harness}
				byHarness[a.Harness] = ha
			}
			switch a.Kind {
			case model.KindSkill:
				ha.Skills++
				if a.Enabled {
					ha.SkillMetaTokens += a.EstimatedTokens
					rep.TotalSkillMetaTokens += a.EstimatedTokens
					skey := a.Harness + "|" + strings.ToLower(strings.TrimSpace(a.Name))
					acc, ok := skillGroups[skey]
					if !ok {
						acc = &dupAcc{name: strings.ToLower(strings.TrimSpace(a.Name))}
						skillGroups[skey] = acc
					}
					acc.harnesses = append(acc.harnesses, a.Harness)
					acc.paths = append(acc.paths, a.Path)
				}
			case model.KindMCP:
				ha.MCPs++
				if a.Enabled {
					ha.MCPTokens += a.EstimatedTokens
					rep.TotalMCPTokens += a.EstimatedTokens
					nameLower := strings.ToLower(strings.TrimSpace(a.Name))
					key := a.Harness + "|" + nameLower
					acc, ok := mcpGroups[key]
					if !ok {
						acc = &dupAcc{name: nameLower}
						mcpGroups[key] = acc
					}
					acc.harnesses = append(acc.harnesses, a.Harness)
					acc.paths = append(acc.paths, a.Path)
				}
			case model.KindPlugin:
				ha.Plugins++
			case model.KindRule:
				ha.Rules++
				if a.Enabled {
					ha.RuleTokens += a.EstimatedTokens
					rep.TotalRuleTokens += a.EstimatedTokens
					if a.Bytes > OversizedRuleBytes || a.EstimatedTokens > OversizedRuleTokens {
						rep.OversizedRules = append(rep.OversizedRules, a)
					}
				}
			}
		}
	}

	for _, ha := range byHarness {
		ha.TotalBaselineTokens = ha.RuleTokens + ha.SkillMetaTokens + ha.MCPTokens
		rep.Harnesses = append(rep.Harnesses, *ha)
	}
	sort.Slice(rep.Harnesses, func(i, j int) bool {
		if rep.Harnesses[i].TotalBaselineTokens != rep.Harnesses[j].TotalBaselineTokens {
			return rep.Harnesses[i].TotalBaselineTokens > rep.Harnesses[j].TotalBaselineTokens
		}
		return rep.Harnesses[i].Harness < rep.Harnesses[j].Harness
	})
	rep.TotalBaselineTokens = rep.TotalRuleTokens + rep.TotalSkillMetaTokens + rep.TotalMCPTokens

	for _, acc := range mcpGroups {
		if len(acc.harnesses) < 2 {
			continue
		}
		sort.Strings(acc.paths)
		rep.DuplicateMCPs = append(rep.DuplicateMCPs, DuplicateGroup{
			Name:      acc.name,
			Harnesses: []string{acc.harnesses[0]},
			Paths:     acc.paths,
			Count:     len(acc.harnesses),
		})
	}
	sort.Slice(rep.DuplicateMCPs, func(i, j int) bool {
		if rep.DuplicateMCPs[i].Name != rep.DuplicateMCPs[j].Name {
			return rep.DuplicateMCPs[i].Name < rep.DuplicateMCPs[j].Name
		}
		return rep.DuplicateMCPs[i].Harnesses[0] < rep.DuplicateMCPs[j].Harnesses[0]
	})

	for _, acc := range skillGroups {
		if len(acc.paths) < 2 {
			continue
		}
		sort.Strings(acc.paths)
		rep.DuplicateSkills = append(rep.DuplicateSkills, DuplicateGroup{
			Name:      acc.name,
			Harnesses: []string{acc.harnesses[0]},
			Paths:     acc.paths,
			Count:     len(acc.paths),
		})
	}
	sort.Slice(rep.DuplicateSkills, func(i, j int) bool {
		if rep.DuplicateSkills[i].Name != rep.DuplicateSkills[j].Name {
			return rep.DuplicateSkills[i].Name < rep.DuplicateSkills[j].Name
		}
		return rep.DuplicateSkills[i].Harnesses[0] < rep.DuplicateSkills[j].Harnesses[0]
	})

	if len(rep.OversizedRules) > 0 {
		rep.Recommendations = append(rep.Recommendations,
			fmt.Sprintf("%d always-on rule file(s) exceed 24 KB or 4,000 tokens; move rarely used sections into on-demand SKILL.md files.", len(rep.OversizedRules)))
	}
	if len(rep.DuplicateMCPs) > 0 {
		rep.Recommendations = append(rep.Recommendations,
			fmt.Sprintf("%d MCP server(s) are duplicated within the same harness; disable unused copies or scope them per workspace.", len(rep.DuplicateMCPs)))
	}
	if len(rep.DuplicateSkills) > 0 {
		rep.Recommendations = append(rep.Recommendations,
			fmt.Sprintf("%d skill(s) exist in multiple discovery roots within the same harness (higher priority shadows lower); remove stale copies.", len(rep.DuplicateSkills)))
	}
	if rep.TotalMCPTokens >= 7200 {
		rep.Recommendations = append(rep.Recommendations,
			fmt.Sprintf("Active MCP servers consume an estimated ~%d baseline tokens; prefer progressive CLI skills for infrequently used tools.", rep.TotalMCPTokens))
	}
	if len(rep.Recommendations) == 0 {
		rep.Recommendations = append(rep.Recommendations,
			"Baseline context footprint looks lean. Use `kitatlas find <query> --ai` to keep tool discovery token-efficient.")
	}
	return rep
}
