package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

// Source assessments describe code coverage. Runtime attempts remain in the
// verifier report and never supply a missing-instrumentation assessment.
type organizationSourceReview struct {
	RulesHash string                   `json:"rulesHash"`
	CodeHash  string                   `json:"codeHash"`
	Items     []organizationSourceItem `json:"items"`
}

type organizationSourceDiscovery struct {
	Complete    bool     `json:"complete"`
	Limitations []string `json:"limitations,omitempty"`
}

type organizationSourceItem struct {
	RequiredInputs []organizationConfigurationInput `json:"requiredInputs,omitempty"`
	Impact         string                           `json:"impact,omitempty"`
	// AttributeGaps lists the unsatisfied assertions when the whole gap is attribute-only.
	AttributeGaps []string                             `json:"attributeGaps,omitempty"`
	RuleID        string                               `json:"ruleId"`
	Targets       []string                             `json:"targets"`
	Cases         []string                             `json:"cases"`
	Status        string                               `json:"status"`
	Reason        string                               `json:"reason"`
	Gap           string                               `json:"gap,omitempty"`
	Fix           string                               `json:"requiredFix,omitempty"`
	Evidence      []organizationrules.GuidanceEvidence `json:"evidence"`
	Location      organizationrules.GuidanceEvidence   `json:"changeLocation,omitempty"`
}

type organizationConfigurationInput struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

var organizationInputKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,127}$`)

type organizationSourceResult struct {
	RuleID   string                               `json:"ruleId"`
	Target   organizationrules.Target             `json:"target"`
	Case     string                               `json:"case,omitempty"`
	Status   string                               `json:"status"`
	Reason   string                               `json:"reason"`
	Evidence []organizationrules.GuidanceEvidence `json:"evidence,omitempty"`
}

func sourceAssessmentKey(rule, target, testCase string) string {
	raw, _ := json.Marshal([]string{rule, target, testCase})
	return string(raw)
}

func validateOrganizationSourceItem(root *os.Root, item organizationSourceItem) bool {
	if len(item.RequiredInputs) > 30 {
		return false
	}
	seenInputs := map[string]bool{}
	for _, input := range item.RequiredInputs {
		if !organizationInputKey.MatchString(input.Key) || seenInputs[input.Key] || strings.TrimSpace(input.Label) == "" || len(input.Label) > 200 || strings.TrimSpace(input.Description) == "" || len(input.Description) > 1000 || strings.ContainsFunc(input.Label+input.Description, unicode.IsControl) {
			return false
		}
		seenInputs[input.Key] = true
	}
	if strings.TrimSpace(item.Reason) == "" || len(item.Reason) > 2000 || len(item.Evidence) > 30 {
		return false
	}
	switch item.Status {
	case "missing", "partial":
		if strings.TrimSpace(item.Gap) == "" || strings.TrimSpace(item.Fix) == "" || item.Location.Path == "" || item.Location.Line < 1 {
			return false
		}
	case "covered", "not_applicable":
	case "not_assessed":
		return true
	default:
		return false
	}
	if len(item.Evidence) == 0 {
		return false
	}
	locationFound := false
	for _, e := range item.Evidence {
		clean := filepath.ToSlash(filepath.Clean(e.Path))
		if !filepath.IsLocal(e.Path) || clean != e.Path || strings.Contains(e.Path, "\\") || strings.HasPrefix(clean, ".observe/") || strings.HasPrefix(clean, ".obstudio/") || strings.HasPrefix(clean, ".git/") || e.Line < 1 || strings.TrimSpace(e.Quote) == "" || len(e.Quote) > 1000 {
			return false
		}
		info, excluded, err := organizationrules.SourceFileInfo(root, e.Path)
		if err != nil || excluded || !info.Mode().IsRegular() || info.Size() > organizationrules.MaxBytes {
			return false
		}
		f, err := root.Open(e.Path)
		if err != nil {
			return false
		}
		info, err = f.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() > organizationrules.MaxBytes {
			f.Close()
			return false
		}
		data, err := io.ReadAll(io.LimitReader(f, organizationrules.MaxBytes+1))
		f.Close()
		if err != nil || len(data) > organizationrules.MaxBytes {
			return false
		}
		lines := strings.Split(string(data), "\n")
		if e.Line > len(lines) || !strings.Contains(lines[e.Line-1], e.Quote) {
			return false
		}
		if e.Path == item.Location.Path && e.Line == item.Location.Line {
			locationFound = true
		}
	}
	return item.Status != "missing" && item.Status != "partial" || locationFound
}

func validOrganizationAttributeGaps(item organizationSourceItem, rule organizationrules.Rule) bool {
	if len(item.AttributeGaps) == 0 {
		return true
	}
	if item.Status != "missing" && item.Status != "partial" {
		return false
	}
	attributes, _ := rule.Check["attributes"].(map[string]any)
	seen := map[string]bool{}
	for _, key := range item.AttributeGaps {
		assertion, ok := attributes[key].(map[string]any)
		_, requiresValue := assertion["type"].(string)
		if !ok || seen[key] || (assertion["present"] != true && assertion["absent"] != true && !requiresValue) {
			return false
		}
		seen[key] = true
	}
	return true
}

func sourceGapGroup(rule organizationrules.Rule, location organizationrules.GuidanceEvidence) string {
	if rule.Check["type"] == "guidance" {
		return "ORG-G-" + rule.ID
	}
	check := map[string]any{}
	for key, value := range rule.Check {
		if key != "attributes" {
			check[key] = value
		}
	}
	cases := append([]string{}, rule.Cases...)
	sort.Strings(cases)
	// The change location and check contract identify the repair. Rule IDs,
	// prose, and the number/order of affected endpoints do not change its ID.
	raw, _ := json.Marshal([]any{location.Path, location.Line, rule.AppliesTo, rule.Target, cases, check})
	return "ORG-" + organizationrules.Digest(raw)[:16]
}

func compileOrganizationSourceAudit(project string, file *organizationrules.File, plan organizationrules.Verification, current json.RawMessage, previous organizationAuditSection) (organizationAuditSection, error) {
	section := organizationAuditSection{Version: 2, Title: "Organization gaps", RulesHash: file.Hash, CodeHash: plan.Bindings.Code, SourceReview: previous.SourceReview, Findings: []organizationFinding{}, Coverage: []organizationSourceResult{}, Guidance: plan.Guidance}
	for _, rule := range file.Rules {
		section.RuleDefinitions = append(section.RuleDefinitions, map[string]any{"id": rule.ID, "description": rule.Description, "definition": rule})
	}
	for _, instruction := range file.Guidance {
		section.RuleDefinitions = append(section.RuleDefinitions, map[string]any{"id": instruction.ID, "description": instruction.Text, "definition": instruction})
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return section, err
	}
	defer root.Close()
	indices := map[string][]organizationSourceItem{}
	valid := map[string]bool{}
	rules := map[string]organizationrules.Rule{}
	for _, rule := range file.Rules {
		rules[rule.ID] = rule
	}
	bound := previous.SourceReview != nil && previous.SourceReview.RulesHash == file.Hash && previous.SourceReview.CodeHash == plan.Bindings.Code
	if bound {
		for _, item := range previous.SourceReview.Items {
			encoded, _ := json.Marshal(item)
			valid[string(encoded)] = validateOrganizationSourceItem(root, item) && validOrganizationAttributeGaps(item, rules[item.RuleID])
			for _, target := range item.Targets {
				for _, testCase := range item.Cases {
					key := sourceAssessmentKey(item.RuleID, target, testCase)
					indices[key] = append(indices[key], item)
				}
			}
			if len(item.Targets) == 0 && len(item.Cases) == 0 {
				key := sourceAssessmentKey(item.RuleID, "", "")
				indices[key] = append(indices[key], item)
			}
		}
	}
	assess := func(ruleID string, target organizationrules.Target, testCase, blocked string) (organizationSourceResult, *organizationSourceItem) {
		result := organizationSourceResult{RuleID: ruleID, Target: target, Case: testCase, Status: "not_assessed", Reason: "Source coverage has not been assessed"}
		if blocked != "" {
			result.Reason = blocked
			return result, nil
		}
		if !bound {
			if previous.SourceReview != nil {
				result.Reason = "Source assessment describes different code or rules; refresh the source audit"
			}
			return result, nil
		}
		items := indices[sourceAssessmentKey(ruleID, target.ID, testCase)]
		if len(items) == 0 {
			return result, nil
		}
		if len(items) != 1 {
			result.Reason = "Multiple source assessments cover this check; resolve the overlap"
			return result, nil
		}
		item := items[0]
		if item.Status == "not_applicable" && target.ID != "" {
			result.Reason = "This typed rule applies to the audited target; assess its source coverage"
			return result, nil
		}
		encoded, _ := json.Marshal(item)
		if !valid[string(encoded)] {
			result.Reason = "Source assessment has invalid fields or source citations"
			return result, nil
		}
		result.Status, result.Reason, result.Evidence = item.Status, item.Reason, item.Evidence
		return result, &item
	}
	add := func(checkID string, rule organizationrules.Rule, target organizationrules.Target, testCase, blocked string) {
		result, item := assess(rule.ID, target, testCase, blocked)
		section.Coverage = append(section.Coverage, result)
		if item == nil || (result.Status != "missing" && result.Status != "partial") {
			return
		}
		groupID := sourceGapGroup(rule, item.Location)
		finding := organizationFinding{ID: checkID, GroupID: groupID, RuleID: rule.ID, Rule: rule, Target: target, Case: testCase, Existing: current, Gap: item.Gap, Fix: item.Fix, Evidence: item.Evidence, Location: item.Location, Status: result.Status, Selected: true}
		finding.AttributeGaps = item.AttributeGaps
		finding.RequiredInputs = item.RequiredInputs
		finding.Impact = strings.TrimSpace(item.Impact)
		if previous.RulesHash == file.Hash {
			for _, old := range previous.Findings {
				if old.GroupID == groupID && !old.Selected {
					finding.Selected = false
				}
			}
		}
		section.Findings = append(section.Findings, finding)
	}
	for _, ruleID := range plan.NotApplicableRules {
		section.Coverage = append(section.Coverage, organizationSourceResult{
			RuleID: ruleID, Status: "not_applicable", Reason: organizationrules.NoMatchingRouteReason,
		})
	}
	for _, check := range plan.Checks {
		add(check.FindingID, check.Rule, check.Target, check.Case, check.Blocked)
	}
	for _, guidance := range plan.Guidance {
		rule := organizationrules.Rule{ID: guidance.ID, Description: guidance.Text, Check: map[string]any{"type": "guidance", "id": guidance.ID}}
		add("ORG-G-"+guidance.ID, rule, organizationrules.Target{}, "", "")
	}

	type inputDefinition struct {
		input     organizationConfigurationInput
		findingID string
		ruleID    string
	}
	inputDefinitions := map[string]inputDefinition{}
	for _, finding := range section.Findings {
		for _, input := range finding.RequiredInputs {
			if prior, exists := inputDefinitions[input.Key]; exists {
				if prior.input != input {
					return section, fmt.Errorf(
						"organization configuration input %s has conflicting definitions in findings %s (rule %s) and %s (rule %s); reuse one definition for the same value or use separate keys for different values",
						input.Key, prior.findingID, prior.ruleID, finding.ID, finding.RuleID,
					)
				}
				continue
			}
			inputDefinitions[input.Key] = inputDefinition{input: input, findingID: finding.ID, ruleID: finding.RuleID}
		}
	}

	sort.Slice(section.Coverage, func(i, j int) bool {
		a, b := section.Coverage[i], section.Coverage[j]
		return sourceAssessmentKey(a.RuleID, a.Target.ID, a.Case) < sourceAssessmentKey(b.RuleID, b.Target.ID, b.Case)
	})
	sort.Slice(section.Findings, func(i, j int) bool {
		a, b := section.Findings[i], section.Findings[j]
		if a.GroupID != b.GroupID {
			return a.GroupID < b.GroupID
		}
		return a.ID < b.ID
	})
	instances := section.Findings
	section.Findings = []organizationFinding{}
	for _, finding := range instances {
		if len(section.Findings) == 0 || section.Findings[len(section.Findings)-1].ID != finding.GroupID {
			group := finding
			group.ID = finding.GroupID
			group.Target = organizationrules.Target{}
			group.Case = ""
			group.Checks = []organizationFinding{}
			section.Findings = append(section.Findings, group)
		}
		group := &section.Findings[len(section.Findings)-1]
		finding.Existing = nil
		group.Checks = append(group.Checks, finding)
		if !finding.Selected {
			group.Selected = false
		}
		if finding.Status == "partial" {
			group.Status = "partial"
		}
	}
	for index := range section.Findings {
		group := &section.Findings[index]
		group.RequiredInputs = organizationRequiredInputs(group.Checks)
	}
	return section, nil
}

func bindOrganizationFindingGroups(report *organizationrules.Verification, section organizationAuditSection) {
	report.AuditVersion = section.Version
	findings := section.Findings
	groups := map[string]string{}
	for _, finding := range findings {
		for _, check := range finding.Checks {
			groups[check.ID] = finding.ID
		}
	}
	for i := range report.Checks {
		if group := groups[report.Checks[i].FindingID]; group != "" {
			report.Checks[i].FindingID = group
		} else if section.Version >= 2 {
			report.Checks[i].FindingID = ""
		}
	}
}

func organizationRequiredInputs(members []organizationFinding) []organizationConfigurationInput {
	definitions := map[string]organizationConfigurationInput{}
	for _, member := range members {
		for _, input := range member.RequiredInputs {
			definitions[input.Key] = input
		}
	}
	keys := make([]string, 0, len(definitions))
	for key := range definitions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var inputs []organizationConfigurationInput
	for _, key := range keys {
		inputs = append(inputs, definitions[key])
	}
	return inputs
}

func groupedOrganizationSelectionFindings(section organizationAuditSection) []map[string]any {
	groups := map[string][]organizationFinding{}
	for _, finding := range section.Findings {
		if finding.GroupID != "" && (finding.Status == "missing" || finding.Status == "partial") {
			groups[finding.ID] = append(groups[finding.ID], finding.Checks...)
		}
	}
	keys := make([]string, 0, len(groups))
	for id := range groups {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	rows := []map[string]any{}
	for _, id := range keys {
		members := groups[id]
		sort.Slice(members, func(i, j int) bool { return members[i].ID < members[j].ID })
		unique := func(values []string) []string {
			sort.Strings(values)
			out := []string{}
			for _, v := range values {
				if v != "" && (len(out) == 0 || out[len(out)-1] != v) {
					out = append(out, v)
				}
			}
			return out
		}
		ruleIDs, targets, gaps, fixes, evidence, constraints, attributes, attributeGaps := []string{}, []string{}, []string{}, []string{}, []string{}, []string{}, []string{}, []string{}
		presenceOnly, allAttributeGaps := true, true
		impacts := []string{}
		for _, member := range members {
			ruleIDs = append(ruleIDs, member.RuleID)
			if member.Target.ID != "" {
				targets = append(targets, member.Target.ID)
			}
			gaps = append(gaps, member.Gap)
			impacts = append(impacts, member.Impact)
			fixes = append(fixes, member.Fix)
			for _, e := range member.Evidence {
				evidence = append(evidence, fmt.Sprintf("%s:%d", e.Path, e.Line))
			}
			constraints = append(constraints, member.RuleID+": "+strings.TrimSpace(member.Rule.Description+" "+member.Fix))
			values, _ := member.Rule.Check["attributes"].(map[string]any)
			for key, raw := range values {
				assertion, _ := raw.(map[string]any)
				if assertion["absent"] != true {
					attributes = append(attributes, key)
				}
			}
			if len(member.AttributeGaps) == 0 {
				allAttributeGaps = false
			}
			for _, key := range member.AttributeGaps {
				attributeGaps = append(attributeGaps, key)
				assertion, _ := values[key].(map[string]any)
				if len(assertion) != 1 || assertion["present"] != true {
					presenceOnly = false
				}
			}
		}
		ruleIDs, targets = unique(ruleIDs), unique(targets)
		kind := fmt.Sprint(members[0].Rule.Check["type"])
		signal := map[string]string{"span.required": "span", "metric.required": "metric", "log.required": "log", "resource.attributes": "resource", "guidance": "configuration"}[kind]
		name := fmt.Sprint(members[0].Rule.Check["name"])
		if kind == "log.required" {
			name = fmt.Sprint(members[0].Rule.Check["eventName"])
		}
		if kind == "span.required" {
			name = "HTTP entry span"
			if selectRule, ok := members[0].Rule.Check["select"].(map[string]any); ok {
				if selected, ok := selectRule["name"].(string); ok {
					name = selected
				}
			}
		}
		if kind == "resource.attributes" {
			name = "Resource attributes"
		}
		if name == "" || name == "<nil>" {
			name = strings.Join(ruleIDs, ", ")
		}
		attributes = unique(attributes)
		attributeGaps = unique(attributeGaps)
		subject := map[string]string{"span.required": name + " spans", "metric.required": "metric " + name, "log.required": "log event " + name, "resource.attributes": "telemetry resources"}[kind]
		if kind == "span.required" && name == "HTTP entry span" {
			subject = "HTTP entry spans"
		}
		title := map[string]string{"span.required": "Spans do not match organization rules: " + name, "metric.required": "Metric does not match organization rules: " + name, "log.required": "Log event does not match organization rules: " + name, "resource.attributes": "Resource attributes do not match organization rules", "guidance": firstOrganizationSentence(members[0].Gap)}[kind]
		gap, fix := strings.Join(unique(gaps), "\n"), strings.Join(unique(fixes), " ")
		outcome := map[string]string{"span.required": "Consistent spans for the affected application paths", "metric.required": "The required measurement is available to monitoring queries", "log.required": "The required event is available in application logs", "resource.attributes": "Telemetry identifies its application and deployment", "guidance": firstOrganizationSentence(members[0].Fix)}[kind]
		impact := map[string]string{"span.required": "Consistent spans let operators follow requests and compare traces across applications.", "metric.required": "Monitoring queries need the required metric and its configured properties.", "log.required": "The required event lets operators find relevant application logs.", "resource.attributes": "Resource attributes identify which application or deployment produced telemetry.", "guidance": "This instruction is part of the organization's requirements for application telemetry."}[kind]
		acceptance := "Verify every affected target and required case against rules " + strings.Join(ruleIDs, ", ") + "."
		if allAttributeGaps && len(attributeGaps) > 0 {
			keys := strings.Join(attributeGaps, ", ")
			title = "Attribute checks are not satisfied on " + subject
			gap = "The instrumentation does not meet the attribute requirements for " + subject + ": " + keys + "."
			if presenceOnly {
				title = "Missing attributes on " + subject
				gap = "Required attributes are missing from " + subject + ": " + keys + "."
			}
			location := members[0].Location
			fix = fmt.Sprintf("Update the shared instrumentation at %s:%d to apply the attribute requirements. Use the per-rule instructions below.", location.Path, location.Line)
			outcome = "The affected telemetry meets the organization's attribute requirements."
			if presenceOnly {
				outcome = "The affected telemetry includes the organization's required dimensions."
			}
			impact = "These attributes let operators filter and compare telemetry using the organization's required dimensions."
			scope := "audited targets"
			if members[0].Target.Route != "" {
				scope = "audited routes"
			}
			acceptance = fmt.Sprintf("Check all %d %s and every required case against the attribute requirements for %s.", len(targets), scope, keys)
		}
		if descriptions := unique(impacts); len(descriptions) == 1 {
			impact = descriptions[0]
		}
		row := map[string]any{
			"id": id, "title": title, "finding_group": "organization-rules",
			"organization_rule_id": ruleIDs[0], "organization_rule_ids": ruleIDs, "organization_targets": targets,
			"priority": "required", "severity": "high", "effort": "small", "status": "proposed",
			"area": "Organization instrumentation " + id, "gap": gap, "impact": impact,
			"product_outcome": outcome, "required_fix": fix, "instrument_mode": "default",
			"verification_scenarios": []string{}, "dependencies": []string{}, "evidence": unique(evidence),
			"acceptance_criteria": []string{acceptance}, "constraints": unique(constraints),
			"expected_telemetry": []map[string]any{{"type": signal, "name": name, "attributes": attributes, "product_view": outcome}},
			"follow_up_actions":  []string{"Select this finding and run $otel-instrument; it runs verification after implementation."},
		}
		if inputs := organizationRequiredInputs(members); len(inputs) > 0 {
			row["required_inputs"] = inputs
		}
		if kind == "guidance" {
			for _, g := range section.Guidance {
				if g.ID == ruleIDs[0] && g.Review == "human" {
					row["selection_blocked_reason"] = "This instruction requires owner review; an agent cannot supply it."
				}
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func firstOrganizationSentence(text string) string {
	text = strings.TrimSpace(text)
	if index := strings.Index(text, ". "); index >= 0 {
		text = text[:index]
	}
	if len(text) > 120 {
		if index := strings.LastIndex(text[:117], " "); index > 0 {
			text = text[:index] + "..."
		}
	}
	return strings.TrimSuffix(text, ".")
}
