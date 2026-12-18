package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

const organizationPlanOrigin = "obstudio.organization-rules"

// Plans describe required proof; they never supply a verification result.
func linkOrganizationVerification(section organizationAuditSection, raw json.RawMessage, retainedScenarioIDs ...string) (map[string]any, error) {
	verification := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &verification); err != nil {
			return nil, fmt.Errorf("read verification plan: %w", err)
		}
	}
	if verification == nil {
		verification = map[string]any{}
	}
	generated := map[string][]map[string]any{"environments": {}, "scenarios": {}}
	members := map[string][]organizationFinding{}
	for _, finding := range section.Findings {
		if len(finding.Checks) > 0 {
			members[finding.ID] = finding.Checks
		} else {
			members[finding.ID] = []organizationFinding{finding}
		}
	}
	environments := map[string]bool{}
	for _, finding := range section.AuditFindings {
		id, _ := finding["id"].(string)
		batches := map[string][]organizationFinding{}
		for _, member := range members[id] {
			key, _ := json.Marshal([]string{member.Target.ID, member.Case})
			batches[string(key)] = append(batches[string(key)], member)
		}
		keys := make([]string, 0, len(batches))
		for key := range batches {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		refs := []string{}
		for _, key := range keys {
			checks := batches[key]
			sort.Slice(checks, func(i, j int) bool { return checks[i].RuleID < checks[j].RuleID })
			first := checks[0]
			written := first.Rule.Check["type"] == "guidance"
			contract := []organizationrules.Rule{}
			for _, check := range checks {
				contract = append(contract, check.Rule)
			}
			identity, _ := json.Marshal([]any{id, first.Target.ServiceID, first.Target.Service, first.Target.ID, first.Target.Method, first.Target.Route, first.Case, contract})
			scenarioID := "org.check." + organizationrules.Digest(identity)[:24]
			environmentKey, _ := json.Marshal([]any{first.Target.ServiceID, first.Target.Service, written})
			environmentID := "org.environment." + organizationrules.Digest(environmentKey)[:16]
			sources := append([]string{}, first.Target.Code...)
			if len(sources) == 0 {
				for _, citation := range first.Evidence {
					sources = append(sources, fmt.Sprintf("%s:%d", citation.Path, citation.Line))
				}
			}
			if len(sources) == 0 && first.Location.Path != "" {
				sources = append(sources, fmt.Sprintf("%s:%d", first.Location.Path, first.Location.Line))
			}
			entrypoint := strings.Join(sources, "; ")
			if entrypoint == "" {
				return nil, fmt.Errorf("organization finding %s has no verification entrypoint", id)
			}
			if !environments[environmentID] {
				environments[environmentID] = true
				runner := "Use the application's existing launcher and project test runner"
				prerequisites := "Supply reviewed runtime configuration, request fixtures, and a local telemetry receiver before executing these checks"
				if written {
					runner = "Review the final source and configuration against the complete written instruction"
					prerequisites = "Inspect every applicable clause and obtain any required external evidence or owner decision"
				}
				generated["environments"] = append(generated["environments"], map[string]any{
					"id": environmentID, "origin": organizationPlanOrigin,
					"surface":         "Organization checks for " + first.Target.Service,
					"config_evidence": entrypoint, "runner": runner,
					"scope": "Organization requirements for the affected application", "prerequisites": prerequisites,
				})
			}
			trigger := strings.TrimSpace(first.Target.Method + " " + first.Target.Route)
			if trigger == "" {
				trigger = first.Target.Service
			}
			if first.Case != "" {
				trigger += " (" + first.Case + ")"
			}
			proof := "full runtime"
			acceptance := "Every listed rule must pass for this target and case on the final code, at the required signal and attribute location. Evidence from another target or case cannot replace these checks."
			if written {
				trigger, proof = "Review organization instruction "+first.RuleID, "focused call-site"
				acceptance = "Account for every applicable clause with current source citations and required external evidence. Unresolved requirements remain unfinished."
			}
			definition, _ := json.Marshal(contract)
			generated["scenarios"] = append(generated["scenarios"], map[string]any{
				"id": scenarioID, "origin": organizationPlanOrigin,
				"trigger": trigger, "entrypoint": entrypoint,
				"expected_signals": "Meet these exact organization rules: " + string(definition),
				"proof_level":      proof, "acceptance_criteria": acceptance,
				"environments": []string{environmentID},
			})
			refs = append(refs, scenarioID)
		}
		if len(refs) == 0 {
			return nil, fmt.Errorf("organization finding %s has no verification checks", id)
		}
		finding["verification_scenarios"] = refs
	}
	sharedScenarios := map[string]bool{}
	for _, id := range retainedScenarioIDs {
		sharedScenarios[id] = true
	}
	for _, field := range []string{"environments", "scenarios"} {
		existing := []map[string]any{}
		if value, ok := verification[field]; ok {
			encoded, _ := json.Marshal(value)
			if err := json.Unmarshal(encoded, &existing); err != nil {
				return nil, fmt.Errorf("verification.%s must be an array of objects", field)
			}
		}
		rows := []map[string]any{}
		ids := map[string]bool{}
		retained := map[string]map[string]any{}
		wanted := map[string]bool{}
		for _, row := range generated[field] {
			wanted[row["id"].(string)] = true
		}
		for _, row := range existing {
			id, _ := row["id"].(string)
			if id == "" || ids[id] {
				return nil, fmt.Errorf("duplicate verification.%s ID %s", field, id)
			}
			ids[id] = true
			// The canonical renderer preserves IDs but removes extra metadata.
			// The generated ID format keeps compiler-owned plans identifiable.
			if row["origin"] == organizationPlanOrigin ||
				(field == "scenarios" && organizationGeneratedPlanID(id, "org.check.", 24)) ||
				(field == "environments" && organizationGeneratedPlanID(id, "org.environment.", 16)) {
				retained[id] = row
				// Authored scenarios can share an environment with organization
				// checks. Keep that setup when the original repair is no longer open.
				if !wanted[id] && (field == "environments" || sharedScenarios[id]) {
					rows = append(rows, row)
				}
				continue
			}
			rows = append(rows, row)
		}
		for _, row := range generated[field] {
			id := row["id"].(string)
			previous, managed := retained[id]
			if ids[id] && !managed {
				return nil, fmt.Errorf("organization verification plan conflicts with existing %s ID %s", field, id)
			}
			if managed {
				if field == "environments" {
					// Audit authors fill in the actual launcher, fixtures and prerequisites.
					row = previous
				} else {
					for _, key := range []string{"trigger", "expected_signals", "proof_level", "acceptance_criteria"} {
						text, _ := previous[key].(string)
						if text != row[key] {
							return nil, fmt.Errorf("organization verification scenario %s changed generated field %s; restore that field, or remove this scenario from verification.scenarios and rerun rules audit to regenerate it", id, key)
						}
					}
					// Keep authored fixture details and environment references, while
					// refreshing the source location from the current audit.
					previous["entrypoint"] = row["entrypoint"]
					row = previous
				}
			}
			ids[id] = true
			rows = append(rows, row)
		}
		verification[field] = rows
	}
	return verification, nil
}

func organizationGeneratedPlanID(id, prefix string, length int) bool {
	value, found := strings.CutPrefix(id, prefix)
	return found && len(value) == length && strings.Trim(value, "0123456789abcdef") == ""
}
