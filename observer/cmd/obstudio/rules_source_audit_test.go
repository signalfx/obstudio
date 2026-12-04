package main

import (
	"encoding/json"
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
		previous.SourceReview.Items = append(previous.SourceReview.Items, organizationSourceItem{RuleID: rule.ID, Targets: targets, Cases: []string{"success"}, Status: "missing", Reason: "The shared entry handler has no deployment-attribute wiring", Gap: "HTTP entry spans do not receive deployment attributes", Fix: "Read the configured deployment attributes in the shared entry handler", Location: organizationrules.GuidanceEvidence{Path: "http.go", Line: 2}, Evidence: []organizationrules.GuidanceEvidence{{Path: "http.go", Line: 2, Quote: "func serve() {}"}}})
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
			member := organizationFinding{ID: "member", RuleID: rule.ID, Rule: rule, Target: organizationrules.Target{ID: "app"}, Location: organizationrules.GuidanceEvidence{Path: "telemetry.go", Line: 8}, Gap: "Incorrect configured value", Fix: "Use the deployment-owned value"}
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
	if plan.Status != "BLOCKED" || plan.ChecksStatus != "FAIL" {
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
