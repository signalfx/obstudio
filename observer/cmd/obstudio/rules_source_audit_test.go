package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func sourceAuditFixture(t *testing.T) (string, *organizationrules.File, organizationrules.Verification, organizationAuditSection) {
	t.Helper()
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "http.go"), []byte("package main\nfunc serve() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f := &organizationrules.File{Hash: "rules"}
	for _, id := range []string{"R1", "R2", "R3", "R4", "R5"} {
		f.Rules = append(f.Rules, organizationrules.Rule{ID: id, Description: "Require a deployment attribute", AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{"type": "span.required", "select": map[string]any{"role": "entry"}, "attributes": map[string]any{"company." + strings.ToLower(id): map[string]any{"present": true}}}})
	}
	i := organizationrules.Inventory{Complete: true, CodeHash: "code", Applications: []organizationrules.Target{{ID: "app", Service: "test-service", Code: []string{"http.go:2"}}}}
	for _, id := range []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine"} {
		i.Routes = append(i.Routes, organizationrules.Target{ID: id, ServiceID: "app", Service: "test-service", Method: "GET", Route: "/" + id, Code: []string{"http.go:2"}})
	}
	b := organizationrules.Bindings{Code: "code", Rules: f.Hash}
	plan := organizationrules.Plan(f, i, b)
	previous := organizationAuditSection{RulesHash: f.Hash, CodeHash: "code", SourceReview: &organizationSourceReview{RulesHash: f.Hash, CodeHash: "code"}}
	for _, rule := range f.Rules {
		targets := []string{}
		for _, r := range i.Routes {
			targets = append(targets, r.ID)
		}
		previous.SourceReview.Items = append(previous.SourceReview.Items, organizationSourceItem{AttributeGaps: []string{"company." + strings.ToLower(rule.ID)}, RuleID: rule.ID, Targets: targets, Cases: []string{"success"}, Status: "missing", Reason: "The shared entry handler has no deployment-attribute wiring", Gap: "HTTP entry spans do not receive deployment attributes", Fix: "Read the configured deployment attributes in the shared entry handler", Location: organizationrules.GuidanceEvidence{Path: "http.go", Line: 2}, Evidence: []organizationrules.GuidanceEvidence{{Path: "http.go", Line: 2, Quote: "func serve() {}"}}})
	}
	return project, f, plan, previous
}

func TestSourceAuditGroupsChangesAndKeepsEndpointChecks(t *testing.T) {
	project, f, plan, previous := sourceAuditFixture(t)
	section, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	rows := organizationSelectionFindings(section)
	if len(rows) != 1 || len(section.Findings) != 1 || len(section.Findings[0].Checks) != 45 || len(section.Coverage) != 45 {
		t.Fatalf("groups=%d targets=%d coverage=%d", len(rows), len(section.Findings), len(section.Coverage))
	}
	if len(rows[0]["organization_targets"].([]string)) != 9 || len(rows[0]["organization_rule_ids"].([]string)) != 5 {
		t.Fatal(rows)
	}
	if strings.Contains(rows[0]["gap"].(string), "verified") {
		t.Fatal("verification state became a gap")
	}
	bindOrganizationFindingGroups(&plan, section)
	checks := map[string]bool{}
	for _, check := range plan.Checks {
		checks[check.ID] = true
		if check.FindingID != rows[0]["id"] {
			t.Fatal("endpoint check lost its repair group")
		}
	}
	if len(checks) != 45 {
		t.Fatal("endpoint-level verification was collapsed")
	}
}

func TestSourceAuditIncludesCompleteRuleDefinitions(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	file.Guidance = []organizationrules.Guidance{{ID: "R6", Text: "Use deployment values in production.\nExcept approved health checks.", RelatedRules: []string{"R1"}}}
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	if len(section.RuleDefinitions) != len(file.Rules)+len(file.Guidance) {
		t.Fatal("coverage lost a typed rule or written instruction", section.RuleDefinitions)
	}
	for index, rule := range file.Rules {
		if !reflect.DeepEqual(section.RuleDefinitions[index], map[string]any{"id": rule.ID, "description": rule.Description, "definition": rule}) {
			t.Fatal("typed rule details changed", section.RuleDefinitions[index])
		}
	}
	last := section.RuleDefinitions[len(file.Rules)]
	if !reflect.DeepEqual(last["definition"], file.Guidance[0]) || last["description"] != file.Guidance[0].Text {
		t.Fatal("written conditions, exceptions or related rules were lost", last)
	}
}

func TestSourceAuditGroupedInputsCanExceedOneAssessmentLimit(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	for index := range 2 {
		for field := range 25 {
			key := fmt.Sprintf("app-%d.input-%d", index, field)
			previous.SourceReview.Items[index].RequiredInputs = append(previous.SourceReview.Items[index].RequiredInputs, organizationConfigurationInput{Key: key, Label: key, Description: "Deployment-owned value"})
		}
	}
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	rows := organizationSelectionFindings(section)
	if len(rows) != 1 || len(rows[0]["required_inputs"].([]organizationConfigurationInput)) != 50 {
		t.Fatal("grouped inputs were limited as if they came from one assessment", rows)
	}
}

func TestSourceAuditSummarizesSharedRepairWithoutRepeatingRuleProse(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	for index := range previous.SourceReview.Items {
		item := &previous.SourceReview.Items[index]
		item.Gap = "The handler is missing attribute " + file.Rules[index].ID
		item.Fix = "Read the deployment setting for " + file.Rules[index].ID
	}
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	rows := organizationSelectionFindings(section)
	if len(rows) != 1 || rows[0]["title"] != "Missing attributes on HTTP entry spans" {
		t.Fatal(rows)
	}
	row := rows[0]
	for _, field := range []string{"gap", "required_fix", "product_outcome"} {
		text := row[field].(string)
		if strings.Contains(text, "The handler is missing attribute") || strings.Contains(text, "Read the deployment setting for") {
			t.Fatalf("%s concatenates individual rule prose: %s", field, text)
		}
	}
	for _, rule := range file.Rules {
		key := "company." + strings.ToLower(rule.ID)
		if strings.Count(row["gap"].(string), key) != 1 {
			t.Fatal("combined gap lost or repeated an attribute", row["gap"])
		}
	}
	if row["product_outcome"] == row["required_fix"] || !strings.Contains(row["acceptance_criteria"].([]string)[0], "9 audited routes") {
		t.Fatal("summary repeats implementation or loses repair scope", row)
	}
	constraints := row["constraints"].([]string)
	if len(constraints) != 5 || strings.Contains(strings.Join(constraints, " "), `"appliesTo"`) {
		t.Fatal("human guardrails contain serialized rule objects", constraints)
	}
	if len(section.Findings[0].Checks) != 45 || len(row["organization_rule_ids"].([]string)) != 5 {
		t.Fatal("readable summary changed executable obligations")
	}
}

func TestSourceAuditSummaryHandlesOtherSignalsAndValueConstraints(t *testing.T) {
	for _, kind := range []string{"span.required", "metric.required", "log.required", "resource.attributes"} {
		t.Run(kind, func(t *testing.T) {
			rule := organizationrules.Rule{ID: "R27", Description: "Apply the configured attribute value", Check: map[string]any{
				"type": kind, "name": "work.duration", "eventName": "work.failed", "select": map[string]any{"name": "work"},
				"attributes": map[string]any{"deployment.zone": map[string]any{"type": "string", "equals": "configured-zone"}},
			}}
			member := organizationFinding{AttributeGaps: []string{"deployment.zone"}, ID: "member", RuleID: rule.ID, Rule: rule, Target: organizationrules.Target{ID: "app"}, Location: organizationrules.GuidanceEvidence{Path: "telemetry.go", Line: 8}, Gap: "Incorrect configured value", Fix: "Use the deployment-owned value"}
			section := organizationAuditSection{Version: 2, Findings: []organizationFinding{{ID: "group", GroupID: "group", Status: "partial", Checks: []organizationFinding{member}}}}
			row := organizationSelectionFindings(section)[0]
			if strings.Contains(row["title"].(string), "Missing attributes") || !strings.Contains(row["gap"].(string), "deployment.zone") || !strings.Contains(row["constraints"].([]string)[0], rule.Description) {
				t.Fatal("value mismatch was relabeled as an absent attribute", row)
			}
		})
	}
}

func TestWrittenSourceFindingUsesTheActualGapAsItsTitle(t *testing.T) {
	member := organizationFinding{ID: "member", RuleID: "R8", Rule: organizationrules.Rule{ID: "R8", Description: "Use deployment configuration", Check: map[string]any{"type": "guidance"}}, Gap: "Deployment attributes use request values. Keep them deployment-owned.", Fix: "Read configured values"}
	section := organizationAuditSection{Version: 2, Findings: []organizationFinding{{ID: "group", GroupID: "group", Status: "missing", Checks: []organizationFinding{member}}}}
	row := organizationSelectionFindings(section)[0]
	if row["title"] != "Deployment attributes use request values" {
		t.Fatal(row)
	}
}

func TestSourceAuditMixedGroupKeepsSignalRequirementVisible(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	file.Rules = file.Rules[:2]
	delete(file.Rules[0].Check, "attributes")
	file.Rules[0].Description = "Emit an entry span"
	previous.SourceReview.Items = previous.SourceReview.Items[:2]
	previous.SourceReview.Items[0].Gap = "The HTTP entry span is missing"
	previous.SourceReview.Items[0].Fix = "Create the entry span in the shared handler"
	previous.SourceReview.Items[0].AttributeGaps = nil
	plan.Checks = plan.Checks[:18]
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	rows := organizationSelectionFindings(section)
	if len(rows) != 1 || len(section.Findings[0].Checks) != 18 {
		t.Fatalf("mixed obligations changed grouping: %v", rows)
	}
	if !strings.Contains(rows[0]["gap"].(string), "The HTTP entry span is missing") || !strings.Contains(rows[0]["required_fix"].(string), "Create the entry span") {
		t.Fatal("attribute summary hid the signal requirement", rows[0])
	}
}

func TestGroupedVerificationRetainsTypedFailureWhileGuidanceIsUnreviewed(t *testing.T) {
	bindings := organizationrules.Bindings{Code: "code", Rules: "rules"}
	plan := organizationrules.Verification{Bindings: bindings, AuditVersion: 2,
		Checks:   []organizationrules.RequiredCheck{{ID: "check", FindingID: "group", Attempts: []organizationrules.Attempt{{Status: "FAIL", Reason: "required attribute is absent", Bindings: bindings}}}},
		Guidance: []organizationrules.GuidanceAssessment{{ID: "R2", Status: "not_assessed"}},
	}
	plan.Finish(bindings)
	if plan.Status != "FAIL" || plan.ChecksStatus != "FAIL" || plan.GuidanceStatus != "not_assessed" {
		t.Fatal("fixture did not preserve separate outcomes", plan)
	}
	rows := organizationVerificationFindings(bindings, nil, plan)
	if len(rows) != 1 || string(rows[0]["verificationStatus"]) != `"FAIL"` || !strings.Contains(string(rows[0]["remainingGaps"]), "required attribute is absent") {
		t.Fatal("written review blocker hid a measured violation", rows)
	}
	plan.Checks[0].Attempts[0].Bindings.Code = "old-code"
	rows = organizationVerificationFindings(bindings, nil, plan)
	if string(rows[0]["verificationStatus"]) != `"BLOCKED"` || !strings.Contains(string(rows[0]["verificationReason"]), "earlier inputs") || string(rows[0]["remainingGaps"]) != "[]" {
		t.Fatal("stale evidence lost its own reason", rows)
	}
	plan.Checks[0].Attempts[0].Bindings = bindings
	plan.Finish(organizationrules.Bindings{Code: "changed", Rules: "rules"})
	rows = organizationVerificationFindings(bindings, nil, plan)
	if plan.ChecksReason == "" || string(rows[0]["verificationStatus"]) != `"BLOCKED"` || !strings.Contains(string(rows[0]["verificationReason"]), "inputs changed") {
		t.Fatal("final source change was hidden by the written review status", rows)
	}
}

func TestSourceAuditCoveredAndUnknownDoNotBecomeGaps(t *testing.T) {
	for _, status := range []string{"covered", "not_assessed"} {
		t.Run(status, func(t *testing.T) {
			project, f, plan, previous := sourceAuditFixture(t)
			for i := range previous.SourceReview.Items {
				previous.SourceReview.Items[i].Status = status
				previous.SourceReview.Items[i].AttributeGaps = nil
			}
			section, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
			if err != nil {
				t.Fatal(err)
			}
			if len(section.Findings) != 0 || len(organizationSelectionFindings(section)) != 0 || len(section.Coverage) != 45 {
				t.Fatal("missing runtime proof created an instrumentation gap")
			}
			for _, entry := range section.Coverage {
				if entry.Status != status {
					t.Fatal(entry)
				}
			}
		})
	}
}

func TestIncompleteSourceAuditGroupsKnownGapsAndKeepsEveryRuntimeCheckBlocked(t *testing.T) {
	project, file, original, previous := sourceAuditFixture(t)
	inventory := organizationrules.Inventory{Complete: false, CodeHash: original.Bindings.Code, Applications: []organizationrules.Target{{ID: "app", Service: "test-service", Code: []string{"http.go:2"}}}}
	seen := map[string]bool{}
	for _, check := range original.Checks {
		if !seen[check.Target.ID] {
			inventory.Routes = append(inventory.Routes, check.Target)
			seen[check.Target.ID] = true
		}
	}
	source := organizationrules.PlanSourceAudit(file, inventory, original.Bindings)
	section, err := compileOrganizationSourceAudit(project, file, source, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	if len(section.Findings) != 1 || !section.Findings[0].Selected || len(section.Findings[0].Checks) != 45 || len(section.Coverage) != 45 {
		t.Fatal("known gaps were hidden or split into endpoint findings", section)
	}
	for _, entry := range section.Coverage {
		if entry.Status != "missing" {
			t.Fatal("discovery state replaced a valid source assessment", entry)
		}
	}
	runtime := organizationrules.Plan(file, inventory, original.Bindings)
	bindOrganizationFindingGroups(&runtime, section)
	for _, check := range runtime.Checks {
		if check.Blocked == "" || check.FindingID != section.Findings[0].ID {
			t.Fatal("runtime check lost its blocker or source repair group", check)
		}
	}
	rows := organizationVerificationFindings(runtime.Bindings, nil, runtime)
	if len(rows) != 1 || string(rows[0]["verificationStatus"]) != `"BLOCKED"` {
		t.Fatal("known source gaps became a runtime pass", rows)
	}
}

func TestSourceAuditStaleAbsentInvalidAndConflictingAssessmentsRemainUnknown(t *testing.T) {
	for _, mutation := range []string{"absent", "code", "rules", "citation", "location", "duplicate", "generated-evidence", "unknown-status", "missing-fix", "skip-applicable-rule"} {
		t.Run(mutation, func(t *testing.T) {
			project, f, plan, previous := sourceAuditFixture(t)
			switch mutation {
			case "skip-applicable-rule":
				for i := range previous.SourceReview.Items {
					previous.SourceReview.Items[i].Status = "not_applicable"
				}
			case "absent":
				previous.SourceReview = nil
			case "code":
				previous.SourceReview.CodeHash = "old"
			case "rules":
				previous.SourceReview.RulesHash = "old"
			case "citation":
				for i := range previous.SourceReview.Items {
					previous.SourceReview.Items[i].Evidence[0].Quote = "not in source"
				}
			case "location":
				for i := range previous.SourceReview.Items {
					previous.SourceReview.Items[i].Location.Line = 1
				}
			case "duplicate":
				previous.SourceReview.Items = append(previous.SourceReview.Items, previous.SourceReview.Items...)
			case "generated-evidence":
				for i := range previous.SourceReview.Items {
					previous.SourceReview.Items[i].Evidence[0].Path = "./.observe/report.md"
				}
			case "unknown-status":
				for i := range previous.SourceReview.Items {
					previous.SourceReview.Items[i].Status = "verified"
				}
			case "missing-fix":
				for i := range previous.SourceReview.Items {
					previous.SourceReview.Items[i].Fix = ""
				}
			}
			section, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
			if err != nil {
				t.Fatal(err)
			}
			if len(section.Findings) != 0 {
				t.Fatal("invalid source review created a gap")
			}
			for _, entry := range section.Coverage {
				if entry.Status != "not_assessed" {
					t.Fatal(entry)
				}
			}
		})
	}
}

func TestSourceAuditGroupingIsDeterministicAndPreservesDeselection(t *testing.T) {
	project, f, plan, previous := sourceAuditFixture(t)
	first, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(organizationSelectionFindings(first))
	for n := 0; n < 20; n++ {
		items := previous.SourceReview.Items
		for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
			items[i], items[j] = items[j], items[i]
		}
		for i, j := 0, len(plan.Checks)-1; i < j; i, j = i+1, j-1 {
			plan.Checks[i], plan.Checks[j] = plan.Checks[j], plan.Checks[i]
		}
		next, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := json.Marshal(organizationSelectionFindings(next))
		if string(got) != string(want) {
			t.Fatal("input iteration changed groups, IDs or output order")
		}
	}
	for i := range first.Findings {
		first.Findings[i].Selected = false
	}
	next, err := compileOrganizationSourceAudit(project, f, plan, nil, first)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range next.Findings {
		if finding.Selected {
			t.Fatal("deselection was lost")
		}
	}
	if !reflect.DeepEqual(organizationSelectionFindings(first), organizationSelectionFindings(next)) {
		t.Fatal("selection changed the finding contract")
	}
}

func TestSourceAuditCannotReadOutsideTheApplication(t *testing.T) {
	project, f, plan, previous := sourceAuditFixture(t)
	outside := filepath.Join(t.TempDir(), "elsewhere.go")
	_ = os.WriteFile(outside, []byte("func serve() {}\n"), 0600)
	if err := os.Symlink(outside, filepath.Join(project, "outside.go")); err != nil {
		t.Fatal(err)
	}
	for i := range previous.SourceReview.Items {
		previous.SourceReview.Items[i].Evidence = []organizationrules.GuidanceEvidence{{Path: "outside.go", Line: 1, Quote: "func serve() {}"}}
		previous.SourceReview.Items[i].Location = organizationrules.GuidanceEvidence{Path: "outside.go", Line: 1}
	}
	section, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	if len(section.Findings) != 0 {
		t.Fatal("external evidence was accepted")
	}
}

func TestGroupedVerificationKeepsMissingProofSeparateFromViolations(t *testing.T) {
	project, f, plan, previous := sourceAuditFixture(t)
	section, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	bindOrganizationFindingGroups(&plan, section)
	read := func(rows []map[string]json.RawMessage, key string) string {
		t.Helper()
		if len(rows) != 1 {
			t.Fatalf("expected one repair group, got %d", len(rows))
		}
		var value string
		if err := json.Unmarshal(rows[0][key], &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	rows := organizationVerificationFindings(plan.Bindings, nil, plan)
	if read(rows, "verificationStatus") != "BLOCKED" || string(rows[0]["remainingGaps"]) != "[]" {
		t.Fatal("missing runtime proof was presented as a violation")
	}
	for i := range plan.Checks {
		plan.Checks[i].Attempts = []organizationrules.Attempt{{Status: "PASS", Reason: "observed", Bindings: plan.Bindings}}
	}
	rows = organizationVerificationFindings(plan.Bindings, nil, plan)
	if read(rows, "verificationStatus") != "PASS" {
		t.Fatal("complete proof did not pass")
	}
	plan.Checks[0].Attempts = nil
	if read(organizationVerificationFindings(plan.Bindings, nil, plan), "verificationStatus") != "BLOCKED" {
		t.Fatal("one unproven endpoint passed the group")
	}
	plan.Checks[0].Attempts = []organizationrules.Attempt{{Status: "FAIL", Reason: "required attribute is absent", Bindings: plan.Bindings}}
	if read(organizationVerificationFindings(plan.Bindings, nil, plan), "verificationStatus") != "FAIL" {
		t.Fatal("an actual violation was hidden")
	}
	plan.Checks[0].Attempts[0].Bindings.Code = "old-code"
	rows = organizationVerificationFindings(plan.Bindings, nil, plan)
	if read(rows, "verificationStatus") != "BLOCKED" || string(rows[0]["remainingGaps"]) != "[]" {
		t.Fatal("stale proof became a current violation or pass")
	}
}

func TestCoveredSourceChecksRemainVerificationDetailsWithoutNewFindings(t *testing.T) {
	project, f, plan, previous := sourceAuditFixture(t)
	for i := range previous.SourceReview.Items {
		previous.SourceReview.Items[i].Status = "covered"
		previous.SourceReview.Items[i].AttributeGaps = nil
	}
	section, err := compileOrganizationSourceAudit(project, f, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	bindOrganizationFindingGroups(&plan, section)
	if len(plan.Checks) != 45 || len(organizationVerificationFindings(plan.Bindings, nil, plan)) != 0 {
		t.Fatal("covered source checks became per-endpoint findings")
	}
}

func TestSourceAuditKeepsIndependentChangesSeparate(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	previous.SourceReview.Items[0].Location.Line = 1
	previous.SourceReview.Items[0].Evidence = []organizationrules.GuidanceEvidence{{Path: "http.go", Line: 1, Quote: "package main"}}
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	rows := organizationSelectionFindings(section)
	if len(rows) != 2 || len(section.Coverage) != 45 {
		t.Fatalf("independent repairs merged: %+v", rows)
	}
	sizes := []int{len(section.Findings[0].Checks), len(section.Findings[1].Checks)}
	if sizes[0]+sizes[1] != 45 || sizes[0] != 9 && sizes[1] != 9 {
		t.Fatal(sizes)
	}
}

func TestExplicitAttributeGapsKeepOtherRequirementsAndKnownAttributes(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	file.Rules = file.Rules[:1]
	file.Rules[0].Check["attributes"].(map[string]any)["already.present"] = map[string]any{"present": true}
	previous.SourceReview.Items = previous.SourceReview.Items[:1]
	plan.Checks = plan.Checks[:9]
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	row := organizationSelectionFindings(section)[0]
	if row["title"] != "Missing attributes on HTTP entry spans" || strings.Contains(row["gap"].(string), "already.present") {
		t.Fatal("summary invented an attribute gap", row)
	}
	expected := row["expected_telemetry"].([]map[string]any)[0]["attributes"].([]string)
	if len(expected) != 2 || len(section.Findings[0].Checks) != 9 || len(section.Findings[0].Checks[0].Rule.Check["attributes"].(map[string]any)) != 2 {
		t.Fatal("gap summary dropped complete rule requirements", row, section.Findings)
	}
}

func TestSourceAuditRejectsInvalidAttributeGaps(t *testing.T) {
	for _, mutation := range []string{"unknown", "duplicate", "covered", "not_applicable", "not_assessed"} {
		t.Run(mutation, func(t *testing.T) {
			project, file, plan, previous := sourceAuditFixture(t)
			switch mutation {
			case "unknown":
				previous.SourceReview.Items[0].AttributeGaps = []string{"not.a.rule.attribute"}
			case "duplicate":
				previous.SourceReview.Items[0].AttributeGaps = []string{"company.r1", "company.r1"}
			default:
				previous.SourceReview.Items[0].Status = mutation
			}
			section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range section.Coverage {
				if row.RuleID == "R1" && row.Status != "not_assessed" {
					t.Fatal("invalid attribute diagnosis was accepted", row)
				}
			}
		})
	}
}

func TestSourceCitationsRejectMetadataAliasesAndKeepApplicationLinks(t *testing.T) {
	for _, target := range []string{".observe", ".obstudio", ".git", "source"} {
		for _, directoryLink := range []bool{false, true} {
			t.Run(target+fmt.Sprint(directoryLink), func(t *testing.T) {
				project, file, plan, previous := sourceAuditFixture(t)
				if err := os.Mkdir(filepath.Join(project, target), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(project, target, "evidence.go"), []byte("func serve() {}\n"), 0600); err != nil {
					t.Fatal(err)
				}
				link, destination, citation := "alias.go", filepath.Join(target, "evidence.go"), "alias.go"
				if directoryLink {
					link, destination, citation = "alias", target, "alias/evidence.go"
				}
				if err := os.Symlink(destination, filepath.Join(project, link)); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				for i := range previous.SourceReview.Items {
					previous.SourceReview.Items[i].Evidence = []organizationrules.GuidanceEvidence{{Path: citation, Line: 1, Quote: "func serve() {}"}}
					previous.SourceReview.Items[i].Location = organizationrules.GuidanceEvidence{Path: citation, Line: 1}
				}
				for _, status := range []string{"missing", "covered"} {
					for i := range previous.SourceReview.Items {
						previous.SourceReview.Items[i].Status = status
						previous.SourceReview.Items[i].AttributeGaps = nil
					}
					section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
					if err != nil {
						t.Fatal(err)
					}
					want := "not_assessed"
					if target == "source" {
						want = status
					}
					for _, row := range section.Coverage {
						if row.Status != want {
							t.Fatal("citation classification differs from resolved source", status, row)
						}
					}
				}
			})
		}
	}
}

func TestSourceAuditNonAttributeGapPreservesAuthoredRepair(t *testing.T) {
	rule := organizationrules.Rule{ID: "R1", AppliesTo: "all_applications", Cases: []string{"success"}, Description: "Use milliseconds for the named metric and retain deployment identity", Check: map[string]any{"type": "metric.required", "name": "work.duration", "unit": "ms", "attributes": map[string]any{"deployment.zone": map[string]any{"present": true}}}}
	raw, err := json.Marshal(map[string]any{"apiVersion": organizationrules.CurrentAPIVersion, "scope": "organization", "rules": []organizationrules.Rule{rule}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := organizationrules.Validate(raw); err != nil {
		t.Fatal(err)
	}
	member := organizationFinding{ID: "check", RuleID: rule.ID, Rule: rule, Target: organizationrules.Target{ID: "app"}, Location: organizationrules.GuidanceEvidence{Path: "metrics.go", Line: 8}, Gap: "The work.duration metric uses seconds instead of milliseconds; deployment.zone is already present", Fix: "Change the work.duration unit to ms", Status: "partial"}
	section := organizationAuditSection{Version: 2, Findings: []organizationFinding{{ID: "group", GroupID: "group", Status: "partial", Checks: []organizationFinding{member}}}}
	row := organizationSelectionFindings(section)[0]
	if strings.Contains(row["gap"].(string), "attributes are missing") || !strings.Contains(row["required_fix"].(string), "unit") {
		t.Fatal("actual non-attribute repair was erased", row["gap"], row["required_fix"])
	}
}

func TestWrittenFindingUsesMonitoringImpactInsteadOfPolicyIntroduction(t *testing.T) {
	member := organizationFinding{ID: "check", RuleID: "R6", Rule: organizationrules.Rule{ID: "R6", Description: "This is a local test profile based on an example document", Check: map[string]any{"type": "guidance"}}, Gap: "Deployment attributes use request values", Fix: "Read deployment configuration", Impact: "Deployment values keep traces grouped consistently across requests."}
	section := organizationAuditSection{Version: 2, Findings: []organizationFinding{{ID: "group", GroupID: "group", Status: "missing", Checks: []organizationFinding{member}}}}
	row := organizationSelectionFindings(section)[0]
	if row["impact"] != member.Impact {
		t.Fatal("source monitoring benefit was lost", row)
	}
	section.Findings[0].Checks[0].Impact = ""
	row = organizationSelectionFindings(section)[0]
	if strings.Contains(row["impact"].(string), "local test profile") {
		t.Fatal("policy introduction became monitoring impact", row)
	}
}

func TestForbiddenAttributeRepairIsSelectableAndRetainsRequirements(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	file.Rules = file.Rules[:1]
	file.Rules[0].Check["attributes"].(map[string]any)["legacy.dimension"] = map[string]any{"absent": true}
	raw, err := json.Marshal(map[string]any{"apiVersion": organizationrules.CurrentAPIVersion, "scope": "organization", "rules": file.Rules})
	if err != nil {
		t.Fatal(err)
	}
	file, err = organizationrules.Validate(raw)
	if err != nil {
		t.Fatal(err)
	}
	plan.Checks = plan.Checks[:9]
	plan.Bindings.Rules = file.Hash
	for index := range plan.Checks {
		plan.Checks[index].Rule = file.Rules[0]
	}
	previous.RulesHash = file.Hash
	previous.SourceReview.RulesHash = file.Hash
	previous.SourceReview.Items = previous.SourceReview.Items[:1]
	item := &previous.SourceReview.Items[0]
	item.AttributeGaps = []string{"legacy.dimension"}
	item.Gap = "The shared spans still include the forbidden legacy.dimension attribute"
	item.Fix = "Remove legacy.dimension from the shared spans and retain company.r1"
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	rows := organizationSelectionFindings(section)
	if len(rows) != 1 || len(section.Findings) != 1 || !section.Findings[0].Selected || len(section.Findings[0].Checks) != 9 {
		t.Fatal("forbidden-attribute repair was not selectable", section)
	}
	row := rows[0]
	if row["instrument_mode"] != "default" || row["status"] != "proposed" || row["selection_blocked_reason"] != nil {
		t.Fatal("repair is blocked from selection", row)
	}
	if strings.Contains(row["title"].(string), "Missing attributes") || !strings.Contains(row["title"].(string), "Attribute checks are not satisfied") {
		t.Fatal("forbidden attribute was relabeled as missing", row)
	}
	if !strings.Contains(strings.Join(row["constraints"].([]string), " "), item.Fix) {
		t.Fatal("per-rule removal instruction was lost", row)
	}
	expected := row["expected_telemetry"].([]map[string]any)[0]["attributes"].([]string)
	if !reflect.DeepEqual(expected, []string{"company.r1"}) {
		t.Fatal("forbidden attribute was presented as emitted telemetry", row)
	}
	for _, member := range section.Findings[0].Checks {
		if !reflect.DeepEqual(member.Rule.Check, file.Rules[0].Check) || member.Fix != item.Fix {
			t.Fatal("nested rule or repair changed", member)
		}
	}
}

func TestSourceAuditCarriesRequiredConfigurationWithoutInventedValues(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	input := organizationConfigurationInput{Key: "api.application-id", Label: "Application identifier", Description: "Deployment-owned application identifier"}
	zone := organizationConfigurationInput{Key: "api.zone", Label: "Deployment zone", Description: "Deployment-owned zone"}
	previous.SourceReview.Items[0].RequiredInputs = []organizationConfigurationInput{zone, input}
	previous.SourceReview.Items[1].RequiredInputs = []organizationConfigurationInput{input}
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	rows := organizationSelectionFindings(section)
	if len(rows) != 1 || !reflect.DeepEqual(rows[0]["required_inputs"], []organizationConfigurationInput{input, zone}) {
		t.Fatal("grouping lost or duplicated a required configuration input", rows)
	}
	if !reflect.DeepEqual(section.Findings[0].RequiredInputs, []organizationConfigurationInput{input, zone}) {
		t.Fatal("persisted group lost or reordered required configuration inputs", section.Findings[0].RequiredInputs)
	}
	encoded, _ := json.Marshal(rows[0]["required_inputs"])
	if strings.Contains(string(encoded), `"value"`) {
		t.Fatal("audit supplied an invented configuration value")
	}
	previous.SourceReview.Items[1].RequiredInputs = []organizationConfigurationInput{{Key: input.Key, Label: "Different application", Description: input.Description}}
	conflict, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err == nil || !strings.Contains(err.Error(), input.Key) {
		t.Fatalf("expected the input key and both finding IDs in the conflict error, got %v", err)
	}
	reportedRules := map[string]bool{}
	for _, finding := range conflict.Findings {
		if strings.Contains(err.Error(), finding.ID) {
			reportedRules[finding.RuleID] = true
		}
	}
	if !reflect.DeepEqual(reportedRules, map[string]bool{"R1": true, "R2": true}) {
		t.Fatalf("expected the findings for R1 and R2 in the conflict error, got %v", err)
	}
}

func TestSourceAuditRejectsInvalidConfigurationInputs(t *testing.T) {
	project, _, _, previous := sourceAuditFixture(t)
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, key := range []string{"", "../outside", "key\nvalue", "1-key"} {
		item := previous.SourceReview.Items[0]
		item.RequiredInputs = []organizationConfigurationInput{{Key: key, Label: "Application identifier", Description: "Deployment value"}}
		if validateOrganizationSourceItem(root, item) {
			t.Fatal("accepted invalid configuration input", key)
		}
	}
}

func TestSourceAuditIgnoresUnmatchedInputDefinitions(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	input := organizationConfigurationInput{Key: "api.application-id", Label: "Application identifier", Description: "Deployment value"}
	previous.SourceReview.Items[0].RequiredInputs = []organizationConfigurationInput{input}
	unused := previous.SourceReview.Items[0]
	unused.RuleID = "REMOVED-RULE"
	unused.RequiredInputs = []organizationConfigurationInput{{Key: input.Key, Label: "Unrelated value", Description: input.Description}}
	previous.SourceReview.Items = append(previous.SourceReview.Items, unused)
	if _, err := compileOrganizationSourceAudit(project, file, plan, nil, previous); err != nil {
		t.Fatal("unmatched source assessment blocked active findings", err)
	}
	unused.RuleID = file.Rules[1].ID
	unused.Targets = []string{"removed-target"}
	previous.SourceReview.Items[len(previous.SourceReview.Items)-1] = unused
	if _, err := compileOrganizationSourceAudit(project, file, plan, nil, previous); err != nil {
		t.Fatal("unmatched target blocked active findings", err)
	}
	unused.Targets = previous.SourceReview.Items[1].Targets
	unused.Evidence = nil
	previous.SourceReview.Items[len(previous.SourceReview.Items)-1] = unused
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal("invalid assessment definitions blocked unrelated findings", err)
	}
	for _, c := range section.Coverage {
		if c.RuleID == unused.RuleID && c.Status != "not_assessed" {
			t.Fatal("overlapping assessment became accepted", c)
		}
	}
}

func TestSourceAuditConfigurationInputBounds(t *testing.T) {
	project, _, _, previous := sourceAuditFixture(t)
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	good := organizationConfigurationInput{Key: "api.application-id", Label: "Application identifier", Description: "Deployment value"}
	tests := map[string][]organizationConfigurationInput{
		"valid":               {good},
		"duplicate":           {good, good},
		"empty-label":         {{Key: good.Key, Label: "  ", Description: good.Description}},
		"empty-description":   {{Key: good.Key, Label: good.Label, Description: "  "}},
		"long-label":          {{Key: good.Key, Label: strings.Repeat("é", 101), Description: good.Description}},
		"long-description":    {{Key: good.Key, Label: good.Label, Description: strings.Repeat("x", 1001)}},
		"label-control":       {{Key: good.Key, Label: "Name\nNext", Description: good.Description}},
		"description-control": {{Key: good.Key, Label: good.Label, Description: "Value\tNext"}},
	}
	for i := 0; i < 31; i++ {
		tests["too-many"] = append(tests["too-many"], organizationConfigurationInput{Key: fmt.Sprintf("input-%d", i), Label: good.Label, Description: good.Description})
	}
	for name, inputs := range tests {
		t.Run(name, func(t *testing.T) {
			item := previous.SourceReview.Items[0]
			item.RequiredInputs = inputs
			if validateOrganizationSourceItem(root, item) != (name == "valid") {
				t.Fatalf("unexpected validation result for %s", name)
			}
		})
	}
}

func TestSourceAuditShowsOptionalRouteApplicability(t *testing.T) {
	project, file, _, _ := sourceAuditFixture(t)
	file.Rules = file.Rules[:1]
	file.Rules[0].RouteFilter = &organizationrules.RouteFilter{Include: []string{"/orders"}, WhenPresent: true}
	for _, complete := range []bool{true, false} {
		inventory := organizationrules.Inventory{CodeHash: "code", Complete: complete, Routes: []organizationrules.Target{}}
		bindings := organizationrules.Bindings{Rules: file.Hash, Code: inventory.CodeHash}
		plan := organizationrules.PlanSourceAudit(file, inventory, bindings)
		section, err := compileOrganizationSourceAudit(project, file, plan, nil, organizationAuditSection{})
		if err != nil {
			t.Fatal(err)
		}
		if len(section.Findings) != 0 || len(section.Coverage) != 1 {
			t.Fatalf("applicability must appear as coverage without a finding: %+v", section)
		}
		row := section.Coverage[0]
		if complete && (row.Status != "not_applicable" || row.Target.ID != "" || row.Case != "") ||
			!complete && (row.Status != "not_assessed" || !strings.Contains(row.Reason, "incomplete")) {
			t.Fatalf("complete=%t: unexpected coverage row %+v", complete, row)
		}
	}
}
