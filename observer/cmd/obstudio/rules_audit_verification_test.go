package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestOrganizationVerificationLinksEveryGroupedTarget(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	section.AuditFindings = organizationSelectionFindings(section)
	original := json.RawMessage(`{"notes":"keep me","environments":[{"id":"existing.env","runner":"existing test"}],"scenarios":[{"id":"existing.scenario","expected_signals":"existing metric"}]}`)
	result, err := linkOrganizationVerification(section, original)
	if err != nil {
		t.Fatal(err)
	}
	if result["notes"] != "keep me" {
		t.Fatal("lost unrelated verification fields")
	}
	scenarios := result["scenarios"].([]map[string]any)
	if len(scenarios) != 10 || scenarios[0]["id"] != "existing.scenario" {
		t.Fatal("lost existing scenario or target", scenarios)
	}
	refs := section.AuditFindings[0]["verification_scenarios"].([]string)
	if len(refs) != 9 {
		t.Fatal("route checks were collapsed", refs)
	}
	seen := map[string]bool{}
	for _, scenario := range scenarios[1:] {
		id := scenario["id"].(string)
		seen[id] = true
		if scenario["proof_level"] != "full runtime" {
			t.Fatal(scenario)
		}
		expected := scenario["expected_signals"].(string)
		for _, rule := range file.Rules {
			if !strings.Contains(expected, `"id":"`+rule.ID+`"`) || !strings.Contains(expected, "company."+strings.ToLower(rule.ID)) {
				t.Fatal("lost typed rule", scenario)
			}
		}
		if strings.Contains(expected, "http.route") {
			t.Fatal("unselected default-skill requirement added", scenario)
		}
	}
	for _, id := range refs {
		if !seen[id] {
			t.Fatal("undefined verification reference", id)
		}
	}
	encoded, _ := json.Marshal(result)
	again, err := linkOrganizationVerification(section, encoded)
	if err != nil {
		t.Fatal(err)
	}
	repeated, _ := json.Marshal(again)
	if string(encoded) != string(repeated) {
		t.Fatal("rerun changed stable plans")
	}
	env := result["environments"].([]map[string]any)[1]
	env["runner"] = "mvn -B test"
	delete(env, "origin")
	encoded, _ = json.Marshal(result)
	again, err = linkOrganizationVerification(section, encoded)
	if err != nil || again["environments"].([]map[string]any)[1]["runner"] != "mvn -B test" {
		t.Fatal("lost authored environment", err)
	}
	for i := range section.Findings[0].Checks {
		if section.Findings[0].Checks[i].RuleID == "R1" {
			section.Findings[0].Checks[i].Rule.Check = map[string]any{"type": "span.required", "attributes": map[string]any{"deployment.other": map[string]any{"present": true}}}
		}
	}
	again, err = linkOrganizationVerification(section, encoded)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range again["scenarios"].([]map[string]any)[1:] {
		if seen[scenario["id"].(string)] {
			t.Fatal("changed contract reused proof identity")
		}
	}
}

func TestOrganizationVerificationPreservesAuthoredIDsWithSimilarPrefixes(t *testing.T) {
	original := json.RawMessage(`{"environments":[{"id":"org.environment.custom","runner":"keep"}],"scenarios":[{"id":"org.check.custom","environments":["org.environment.custom"]}]}`)
	result, err := linkOrganizationVerification(organizationAuditSection{}, original)
	if err != nil || len(result["scenarios"].([]map[string]any)) != 1 || len(result["environments"].([]map[string]any)) != 1 {
		t.Fatal("removed authored verification plans", result, err)
	}
}

func TestOrganizationAuditCommandSavesDefinedVerificationLinks(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	sourceCommandGit(t, project, "init", "-q")
	sourceCommandGit(t, project, "add", "http.go")
	sourceCommandGit(t, project, "commit", "-qm", "source fixture")
	for _, rule := range file.Rules {
		rule.Check["kind"] = "SERVER"
		rule.Check["attributes"] = map[string]any{"company." + strings.ToLower(rule.ID): map[string]any{"type": "string"}}
	}
	rules, err := json.Marshal(map[string]any{"apiVersion": "obstudio.rules/v1alpha4", "scope": "organization", "rules": file.Rules})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := organizationrules.Validate(rules); err != nil {
		t.Fatal("invalid command fixture", err, string(rules))
	}
	rulesPath := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(rulesPath, rules, 0600); err != nil {
		t.Fatal(err)
	}
	code, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	previous.CodeHash, previous.RulesHash = code, organizationrules.Digest(rules)
	previous.SourceReview.CodeHash, previous.SourceReview.RulesHash = code, previous.RulesHash
	inventory := organizationrules.Inventory{Complete: true, CodeHash: code, Applications: []organizationrules.Target{{ID: "app", Service: "test-service", Code: []string{"http.go:2"}}}}
	for _, check := range plan.Checks {
		if check.Rule.ID == "R1" {
			inventory.Routes = append(inventory.Routes, check.Target)
		}
	}
	auditPath := filepath.Join(project, ".observe", "otel-audit.json")
	if err := os.MkdirAll(filepath.Dir(auditPath), 0700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"inventory": inventory, "organization_rules": previous, "verification": map[string]any{"notes": "preserve existing proof requirements"}})
	if err := os.WriteFile(auditPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	command := newRulesCmd()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&output)
	command.SetArgs([]string{"audit", "--project", project, "--rules", rulesPath, "--audit", auditPath})
	if err := command.Execute(); err != nil {
		t.Fatal(err, output.String())
	}
	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Organization organizationAuditSection `json:"organization_rules"`
		Verification struct {
			Notes     string           `json:"notes"`
			Scenarios []map[string]any `json:"scenarios"`
		} `json:"verification"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Organization.AuditFindings) != 1 || len(result.Verification.Scenarios) != 9 || result.Verification.Notes != "preserve existing proof requirements" {
		t.Fatal("command did not persist grouped findings and individual verification plans", string(data))
	}
	refs := result.Organization.AuditFindings[0]["verification_scenarios"].([]any)
	for _, ref := range refs {
		found := false
		for _, scenario := range result.Verification.Scenarios {
			if scenario["id"] == ref {
				found = true
			}
		}
		if !found {
			t.Fatal("command published an undefined verification link", ref)
		}
	}
	if len(refs) != 9 || strings.Contains(string(data), `"status": "PASS"`) {
		t.Fatal("verification plans were collapsed or treated as passing evidence")
	}
	var before map[string]json.RawMessage
	if err := json.Unmarshal(data, &before); err != nil {
		t.Fatal(err)
	}
	result.Organization.CurrentSource = &organizationCurrentSource{Inventory: inventory, SourceReview: result.Organization.SourceReview}
	before["organization_rules"], err = json.Marshal(result.Organization)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := json.MarshalIndent(before, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(auditPath, prepared, 0600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	refresh := newRulesCmd()
	refresh.SetOut(&output)
	refresh.SetErr(&output)
	refresh.SetArgs([]string{"audit", "--current-source", "--project", project, "--rules", rulesPath, "--audit", auditPath})
	if err := refresh.Execute(); err != nil {
		t.Fatal(err, output.String())
	}
	after, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	var updated map[string]json.RawMessage
	if err := json.Unmarshal(after, &updated); err != nil || !bytes.Equal(before["verification"], updated["verification"]) {
		t.Fatal("current-source refresh changed the verification plan", err)
	}
}

func TestOrganizationVerificationRejectsBrokenPlans(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	section.AuditFindings = organizationSelectionFindings(section)
	for _, raw := range []string{`[]`, `{"scenarios":"invalid"}`, `{"environments":[{"id":"same"},{"id":"same"}]}`} {
		if _, err := linkOrganizationVerification(section, json.RawMessage(raw)); err == nil {
			t.Fatal("accepted malformed plan", raw)
		}
	}
	result, err := linkOrganizationVerification(section, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"trigger", "expected_signals", "proof_level", "acceptance_criteria"} {
		t.Run(field, func(t *testing.T) {
			scenario := result["scenarios"].([]map[string]any)[0]
			original := scenario[field]
			scenario[field] = map[string]any{"changed": "contract"}
			encoded, _ := json.Marshal(result)
			_, err := linkOrganizationVerification(section, encoded)
			if err == nil || !strings.Contains(err.Error(), scenario["id"].(string)) ||
				!strings.Contains(err.Error(), "generated field "+field) ||
				!strings.Contains(err.Error(), "remove this scenario from verification.scenarios and rerun rules audit") {
				t.Fatal("modified contract lacks actionable recovery", err)
			}
			var repaired map[string]any
			if err := json.Unmarshal(encoded, &repaired); err != nil {
				t.Fatal(err)
			}
			repaired["scenarios"] = repaired["scenarios"].([]any)[1:]
			recovery, _ := json.Marshal(repaired)
			regenerated, err := linkOrganizationVerification(section, recovery)
			if err != nil || len(regenerated["scenarios"].([]map[string]any)) != len(result["scenarios"].([]map[string]any)) {
				t.Fatal("documented recovery could not regenerate the plan", err)
			}
			scenario[field] = original
		})
	}
	section.AuditFindings[0]["id"] = "missing-group"
	if _, err := linkOrganizationVerification(section, nil); err == nil {
		t.Fatal("published a finding without checks")
	}
}

func TestOrganizationVerificationRenamedRouteCreatesNewPlan(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	section.AuditFindings = organizationSelectionFindings(section)
	initial, err := linkOrganizationVerification(section, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(initial)
	target := section.Findings[0].Checks[0].Target.ID
	for index := range section.Findings[0].Checks {
		check := &section.Findings[0].Checks[index]
		if check.Target.ID == target {
			check.Target.Route = "/v2/renamed"
		}
	}
	updated, err := linkOrganizationVerification(section, encoded)
	if err != nil {
		t.Fatal("renamed route with a stable target ID could not be audited", err)
	}
	old := map[string]bool{}
	for _, scenario := range initial["scenarios"].([]map[string]any) {
		old[scenario["id"].(string)] = true
	}
	changed := 0
	for _, scenario := range updated["scenarios"].([]map[string]any) {
		if !old[scenario["id"].(string)] {
			changed++
		}
	}
	if changed != 1 {
		t.Fatal("route rename reused old proof or changed unrelated plans", changed)
	}
}

func TestOrganizationVerificationGuidanceAndEmptyAudit(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	section.Findings[0].Checks = section.Findings[0].Checks[:1]
	check := &section.Findings[0].Checks[0]
	check.Rule.Check = map[string]any{"type": "guidance"}
	section.AuditFindings = organizationSelectionFindings(section)
	result, err := linkOrganizationVerification(section, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result["scenarios"].([]map[string]any)[0]["proof_level"] != "focused call-site" {
		t.Fatal("written review became runtime proof", result)
	}
	section.Findings, section.AuditFindings = nil, nil
	environment := result["environments"].([]map[string]any)[0]
	shared, _ := json.Marshal(map[string]any{"environments": []any{environment}, "scenarios": []any{map[string]any{"id": "existing"}}})
	result, err = linkOrganizationVerification(section, shared)
	if err != nil || !reflect.DeepEqual(result["scenarios"], []map[string]any{{"id": "existing"}}) {
		t.Fatal(result, err)
	}
	if len(result["environments"].([]map[string]any)) != 1 {
		t.Fatal("retired organization repair removed shared environment setup")
	}
}

func TestOrganizationVerificationKeepsCasesAndSourceFallbacks(t *testing.T) {
	project, file, plan, previous := sourceAuditFixture(t)
	section, err := compileOrganizationSourceAudit(project, file, plan, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	first := section.Findings[0].Checks[0]
	first.Target.Code = nil
	first.Evidence = nil
	first.Rule.Cases = []string{"success", "error"}
	second := first
	second.Case = "error"
	section.Findings[0].Checks = []organizationFinding{first, second}
	section.AuditFindings = organizationSelectionFindings(section)
	result, err := linkOrganizationVerification(section, nil)
	if err != nil {
		t.Fatal(err)
	}
	scenarios := result["scenarios"].([]map[string]any)
	if len(scenarios) != 2 || scenarios[0]["id"] == scenarios[1]["id"] || scenarios[0]["entrypoint"] != "http.go:2" {
		t.Fatal("case or source location lost", scenarios)
	}
	section.Findings[0].Checks[0].Location.Path = ""
	if _, err := linkOrganizationVerification(section, nil); err == nil {
		t.Fatal("accepted a plan without a source entrypoint")
	}
}

func TestRetiredScenarioKeepsOrdinaryReferences(t *testing.T) {
	id := "org.check." + strings.Repeat("a", 24)
	env := "org.environment." + strings.Repeat("b", 16)
	for _, shared := range []bool{false, true} {
		t.Run(fmt.Sprint(shared), func(t *testing.T) {
			verification := map[string]any{"environments": []any{map[string]any{"id": env, "origin": organizationPlanOrigin, "runner": "keep fixture launcher"}}, "scenarios": []any{map[string]any{"id": id, "origin": organizationPlanOrigin, "environments": []string{env}, "expected_signals": "existing source-backed contract"}}}
			ordinary := []map[string]any{}
			if shared {
				ordinary = append(ordinary, map[string]any{"id": "ordinary.span", "verification_scenarios": []string{id}})
			}
			document := map[string]any{"findings": ordinary, "verification": verification}
			raw, _ := json.Marshal(verification)
			// Organization repair resolved: no newly generated organization scenarios.
			var references []string
			for _, finding := range ordinary {
				references = append(references, finding["verification_scenarios"].([]string)...)
			}
			updated, err := linkOrganizationVerification(organizationAuditSection{}, raw, references...)
			if err != nil {
				t.Fatal(err)
			}
			// Mirrors the actual caller's section-only merge; ordinary findings remain untouched.
			document["verification"] = updated
			rows := updated["scenarios"].([]map[string]any)
			want := 0
			if shared {
				want = 1
			}
			if len(rows) != want {
				t.Fatalf("shared=%v: retained scenarios=%+v ordinary=%+v", shared, rows, document["findings"])
			}
			retained := map[string]bool{}
			for _, row := range rows {
				retained[row["id"].(string)] = true
			}
			for _, finding := range ordinary {
				for _, ref := range finding["verification_scenarios"].([]string) {
					if !retained[ref] {
						t.Fatalf("ordinary finding now references undefined scenario %s", ref)
					}
				}
			}
			if shared && len(updated["environments"].([]map[string]any)) != 1 {
				t.Fatal("lost shared scenario environment")
			}
		})
	}
}
