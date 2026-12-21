package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestCurrentSourceCLILeavesApprovalAndGroupsStable(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python report helper is unavailable")
	}
	project := ciCandidate(t)
	sourcePath := filepath.Join(project, "http.go")
	if err := os.WriteFile(sourcePath, []byte("package main\nfunc serve() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, definition, originalPlan, originalSection := sourceAuditFixture(t)
	rawRules, err := json.Marshal(map[string]any{"apiVersion": organizationrules.CurrentAPIVersion, "scope": "organization", "rules": definition.Rules})
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(t.TempDir(), "rules.json")
	if err := os.WriteFile(policy, rawRules, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := organizationrules.Validate(rawRules)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	inventory := organizationrules.Inventory{Complete: true, CodeHash: code, Applications: []organizationrules.Target{{ID: "app", Service: "test-service", Code: []string{"http.go:2"}}}}
	seen := map[string]bool{}
	for _, check := range originalPlan.Checks {
		if !seen[check.Target.ID] {
			inventory.Routes = append(inventory.Routes, check.Target)
			seen[check.Target.ID] = true
		}
	}
	originalSection.SourceReview.CodeHash, originalSection.SourceReview.RulesHash = code, file.Hash
	fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "evals", "go", "chi-basic", "eval", "inputs", "organization-selection-fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var audit map[string]json.RawMessage
	if err := json.Unmarshal(fixture, &audit); err != nil {
		t.Fatal(err)
	}
	audit["inventory"], _ = json.Marshal(inventory)
	audit["organization_rules"], _ = json.Marshal(organizationAuditSection{SourceReview: originalSection.SourceReview})
	folder := filepath.Join(project, ".observe")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	auditPath := filepath.Join(folder, "otel-audit.json")
	write := func() {
		t.Helper()
		raw, _ := json.Marshal(audit)
		if err := os.WriteFile(auditPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() organizationAuditSection {
		t.Helper()
		raw, err := os.ReadFile(auditPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &audit); err != nil {
			t.Fatal(err)
		}
		var section organizationAuditSection
		if err := json.Unmarshal(audit["organization_rules"], &section); err != nil {
			t.Fatal(err)
		}
		return section
	}
	write()
	args := []string{"rules", "audit", "--project", project, "--rules", policy, "--audit", auditPath}
	if _, err := runRulesCommand(t, args...); err != nil {
		t.Fatal(err)
	}
	baseline := read()
	if len(baseline.Findings) != 1 || len(baseline.Findings[0].Checks) != 45 {
		t.Fatal("fixture lost grouped scope", baseline)
	}
	baselineInventory := append([]byte{}, audit["inventory"]...)
	baselineRaw, _ := json.Marshal(baseline)
	helper, err := filepath.Abs(filepath.Join("..", "..", "..", "skills", "references", "scripts", "observe_report.py"))
	if err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) []byte {
		t.Helper()
		output, err := exec.Command(python, append([]string{helper}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("helper %v: %v\n%s", args, err, output)
		}
		return output
	}
	selection := filepath.Join(folder, "otel-selection.json")
	command("select", auditPath, "--ids", baseline.Findings[0].ID, "--output", selection)
	selectedBefore, err := os.ReadFile(selection)
	if err != nil {
		t.Fatal(err)
	}
	labelsBefore := command("finding-labels", auditPath)
	input, config := filepath.Join(folder, "inputs.json"), filepath.Join(folder, "config.json")
	for _, path := range []string{input, config} {
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, _, _, beforeBindings, err := loadOrganizationInputs(context.Background(), project, policy, auditPath, input, config)
	if err != nil {
		t.Fatal(err)
	}
	// This is a structural source-review fixture, not emitted telemetry evidence.
	quote := `func serve() { _ = map[string]any{"company.r1":true,"company.r2":true,"company.r3":true,"company.r4":true,"company.r5":true} }`
	if err := os.WriteFile(sourcePath, []byte("package main\n\n"+quote+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	currentCode, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil || currentCode == code {
		t.Fatal("source edit did not change identity", err)
	}
	current := organizationCurrentSource{Inventory: inventory}
	encoded, _ := json.Marshal(baseline.SourceReview)
	if err := json.Unmarshal(encoded, &current.SourceReview); err != nil {
		t.Fatal(err)
	}
	current.Inventory.CodeHash = currentCode
	current.Inventory.Applications = append([]organizationrules.Target{}, inventory.Applications...)
	current.Inventory.Routes = append([]organizationrules.Target{}, inventory.Routes...)
	for i := range current.Inventory.Applications {
		current.Inventory.Applications[i].Code = []string{"http.go:3"}
	}
	for i := range current.Inventory.Routes {
		current.Inventory.Routes[i].Code = []string{"http.go:3"}
	}
	current.SourceReview.CodeHash = currentCode
	for i := range current.SourceReview.Items {
		item := &current.SourceReview.Items[i]
		item.Status = "covered"
		item.Reason = "Controlled fixture source assessment after edit"
		item.Gap = ""
		item.AttributeGaps = nil
		item.Fix = ""
		item.Location = organizationrules.GuidanceEvidence{}
		item.Evidence = []organizationrules.GuidanceEvidence{{Path: "http.go", Line: 3, Quote: quote}}
	}
	var sectionMap map[string]json.RawMessage
	if err := json.Unmarshal(audit["organization_rules"], &sectionMap); err != nil {
		t.Fatal(err)
	}
	sectionMap["currentSource"], _ = json.Marshal(current)
	audit["organization_rules"], _ = json.Marshal(sectionMap)
	write()
	if _, err := runRulesCommand(t, append(args, "--current-source")...); err != nil {
		t.Fatal(err)
	}
	refreshed := read()
	if refreshed.CurrentSource == nil || len(refreshed.CurrentSource.Coverage) != 45 {
		t.Fatal("current review was not compiled", refreshed.CurrentSource)
	}
	for _, row := range refreshed.CurrentSource.Coverage {
		if row.Status != "covered" {
			t.Fatal(row)
		}
	}
	currentSection := refreshed.CurrentSource
	refreshed.CurrentSource = nil
	actualBaseline, _ := json.Marshal(refreshed)
	if !bytes.Equal(actualBaseline, baselineRaw) {
		t.Fatal("refresh rewrote baseline definitions, source review or identity")
	}
	var actualInventory organizationrules.Inventory
	if err := json.Unmarshal(audit["inventory"], &actualInventory); err != nil {
		t.Fatal(err)
	}
	var expectedInventory organizationrules.Inventory
	if err := json.Unmarshal(baselineInventory, &expectedInventory); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actualInventory, expectedInventory) {
		t.Fatal("refresh rewrote root baseline inventory")
	}
	command("validate-flow", auditPath, "--selection-json", selection)
	selectedAfter, err := os.ReadFile(selection)
	if err != nil || !bytes.Equal(selectedBefore, selectedAfter) {
		t.Fatal("refresh changed approved selection", err)
	}
	if !bytes.Equal(labelsBefore, command("finding-labels", auditPath)) {
		t.Fatal("refresh changed stable finding labels")
	}
	_, runtimeInventory, loaded, afterBindings, err := loadOrganizationInputs(context.Background(), project, policy, auditPath, input, config)
	if err != nil {
		t.Fatal(err)
	}
	if runtimeInventory.CodeHash != currentCode || afterBindings.Code != currentCode || afterBindings.Audit == beforeBindings.Audit {
		t.Fatal("runtime used stale source/audit bindings", afterBindings)
	}
	plan := organizationrules.Plan(file, runtimeInventory, afterBindings)
	bindOrganizationFindingGroups(&plan, loaded)
	if len(plan.Checks) != 45 {
		t.Fatal("runtime scope changed", len(plan.Checks))
	}
	for i := range plan.Checks {
		if plan.Checks[i].FindingID != baseline.Findings[0].ID || plan.Checks[i].Blocked != "" {
			t.Fatal("current check lost baseline group", plan.Checks[i])
		}
		plan.Checks[i].Attempts = []organizationrules.Attempt{{Status: "PASS", Bindings: beforeBindings}}
	}
	plan.Finish(afterBindings)
	if plan.Status != "BLOCKED" {
		t.Fatal("current refresh rebound old proof", plan.Status)
	}
	t.Run("unassessed-preserves-known-evidence", func(t *testing.T) {
		encoded, _ := json.Marshal(currentSection)
		var partial organizationCurrentSource
		_ = json.Unmarshal(encoded, &partial)
		partial.SourceReview.Items[0].Status = "not_assessed"
		partial.SourceReview.Items[0].Reason = "The known source is inspected; external configuration remains uninspected"
		section := loaded
		section.CurrentSource = &partial
		compiled, err := compileOrganizationCurrentSource(project, file, inventory, section, afterBindings)
		if err != nil {
			t.Fatal(err)
		}
		unassessed := 0
		for _, row := range compiled.Coverage {
			if row.RuleID == partial.SourceReview.Items[0].RuleID {
				if row.Status != "not_assessed" || len(row.Evidence) != 1 || row.Evidence[0].Quote != quote {
					t.Fatal("partial inspection was promoted or lost known evidence", row)
				}
				unassessed++
			}
		}
		if unassessed != 9 || partial.SourceReview.Items[0].Status != "not_assessed" {
			t.Fatal("current review changed the unresolved rule", unassessed, partial.SourceReview.Items[0])
		}
	})
	for _, mutation := range []string{"stale-code", "stale-rules", "stale-inventory", "bad-citation", "unassessed-bad-citation", "changed-route"} {
		t.Run(mutation, func(t *testing.T) {
			encoded, _ := json.Marshal(currentSection)
			var invalid organizationCurrentSource
			_ = json.Unmarshal(encoded, &invalid)
			switch mutation {
			case "stale-code":
				invalid.SourceReview.CodeHash = code
			case "stale-rules":
				invalid.SourceReview.RulesHash = "other-rules"
			case "stale-inventory":
				invalid.Inventory.CodeHash = code
			case "bad-citation":
				invalid.SourceReview.Items[0].Evidence[0].Quote = "not the source"
			case "unassessed-bad-citation":
				invalid.SourceReview.Items[0].Status = "not_assessed"
				invalid.SourceReview.Items[0].Evidence[0].Quote = "not the source"
			case "changed-route":
				invalid.Inventory.Routes[0].Route = "/new-route"
			}
			loaded.CurrentSource = &invalid
			_, err := compileOrganizationCurrentSource(project, file, inventory, loaded, afterBindings)
			if err == nil {
				t.Fatal("invalid current source accepted")
			}
			sectionMap["currentSource"], _ = json.Marshal(invalid)
			audit["organization_rules"], _ = json.Marshal(sectionMap)
			write()
			beforeInvalid, err := os.ReadFile(auditPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runRulesCommand(t, append(args, "--current-source")...); err == nil {
				t.Fatal("CLI accepted invalid current source")
			}
			afterInvalid, err := os.ReadFile(auditPath)
			if err != nil || !bytes.Equal(beforeInvalid, afterInvalid) {
				t.Fatal("failed refresh rewrote source evidence", err)
			}
			if _, _, _, _, err := loadOrganizationInputs(context.Background(), project, policy, auditPath, input, config); err == nil {
				t.Fatal("runtime accepted invalid current source")
			}
		})
	}
	loaded.CurrentSource = nil
	runtimeInventory, err = organizationRuntimeInventory(project, file, inventory, loaded, afterBindings)
	if err != nil {
		t.Fatal(err)
	}
	stalePlan := organizationrules.Plan(file, runtimeInventory, afterBindings)
	for _, check := range stalePlan.Checks {
		if check.Blocked == "" {
			t.Fatal("absent refresh used stale inventory")
		}
	}
	invalidBaseline := inventory
	invalidBaseline.CodeHash = currentCode
	if _, err := organizationRuntimeInventory(project, file, invalidBaseline, loaded, afterBindings); err == nil {
		t.Fatal("mixed baseline inventory/sourceReview accepted")
	}
}
