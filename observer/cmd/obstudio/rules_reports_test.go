package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestOrganizationAuditCompilesSelectableRuleAndGuidanceFindings(t *testing.T) {
	rule := organizationrules.Rule{ID: "R1", Description: "Record organization elapsed time in milliseconds", AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{"type": "metric.required", "name": "organization.elapsed", "unit": "ms"}}
	section := organizationAuditSection{Findings: []organizationFinding{{ID: "ORG-route", RuleID: rule.ID, Rule: rule, Target: organizationrules.Target{ID: "route", Method: "GET", Route: "/orders", Code: []string{"main.go:20"}}, Gap: "Not verified", Status: "proposed", Selected: true}}, Guidance: []organizationrules.GuidanceAssessment{{ID: "R2", Text: "Never log request credentials", Review: "agent"}, {ID: "R3", Text: "Obtain owner approval", Review: "human"}}}
	rows := organizationSelectionFindings(section)
	if len(rows) != 3 || rows[0]["id"] != "ORG-route" || rows[1]["id"] != "ORG-G-R2" || rows[2]["selection_blocked_reason"] == nil {
		t.Fatalf("%+v", rows)
	}
	raw, _ := json.Marshal(rows[0])
	if !strings.Contains(string(raw), "organization.elapsed") || !strings.Contains(string(raw), "ms") || rows[0]["finding_group"] != "organization-rules" {
		t.Fatalf("lost the actual rule: %s", raw)
	}
	section.Findings[0].Status, section.Findings[0].Gap = "blocked", "Unknown route"
	if organizationSelectionFindings(section)[0]["selection_blocked_reason"] != "Unknown route" {
		t.Fatal("blocked check became executable")
	}
}

func TestOrganizationAuditPreservesExistingDeselectionForUnchangedRules(t *testing.T) {
	testOrganizationAuditPreservesDeselection(t, true)
}

func TestOrganizationAuditPreservesExistingDeselectionWithIncompleteInventory(t *testing.T) {
	testOrganizationAuditPreservesDeselection(t, false)
}

func testOrganizationAuditPreservesDeselection(t *testing.T, complete bool) {
	t.Helper()
	project := ciCandidate(t)
	if err := os.WriteFile(filepath.Join(project, "main.go"), []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, "rules.yaml")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	code, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Join(project, ".observe"), 0700); err != nil {
		t.Fatal(err)
	}
	audit := filepath.Join(project, ".observe", "otel-audit.json")
	base := map[string]any{"keep": "unchanged", "inventory": organizationrules.Inventory{Complete: complete, CodeHash: code, Applications: []organizationrules.Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}}, Routes: []organizationrules.Target{{ID: "route", ServiceID: "app", Service: "orders", Method: "GET", Route: "/orders", Code: []string{"main.go:1"}}}, Limitations: []string{"Generated routes remain unresolved"}}}
	file, err := organizationrules.Validate(data)
	if err != nil {
		t.Fatal(err)
	}
	plan := organizationrules.Plan(file, base["inventory"].(organizationrules.Inventory), organizationrules.Bindings{Code: code, Rules: file.Hash})
	source, err := os.ReadFile(filepath.Join(project, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	review := &organizationSourceReview{RulesHash: file.Hash, CodeHash: code}
	for _, check := range plan.Checks {
		review.Items = append(review.Items, organizationSourceItem{RuleID: check.Rule.ID, Targets: []string{check.Target.ID}, Cases: []string{check.Case}, Status: "missing", Reason: "The fixture source has no implementation of this requirement", Gap: "Required telemetry is absent from the fixture", Fix: "Add the required telemetry to the fixture entrypoint", Location: organizationrules.GuidanceEvidence{Path: "main.go", Line: 1}, Evidence: []organizationrules.GuidanceEvidence{{Path: "main.go", Line: 1, Quote: strings.Split(string(source), "\n")[0]}}})
	}
	base["organization_rules"] = organizationAuditSection{SourceReview: review}
	raw, _ := json.Marshal(base)
	if err = os.WriteFile(audit, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = runRulesCommand(t, "rules", "audit", "--project", project, "--rules", path, "--audit", audit); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(audit)
	var saved map[string]json.RawMessage
	_ = json.Unmarshal(raw, &saved)
	var section organizationAuditSection
	_ = json.Unmarshal(saved["organization_rules"], &section)
	if len(section.Findings) == 0 || !section.Findings[0].Selected {
		t.Fatal("initial required check was not selected")
	}
	if section.Discovery == nil || section.Discovery.Complete != complete || len(section.Discovery.Limitations) != 1 {
		t.Fatal("discovery limitation was lost", section.Discovery)
	}
	section.Findings[0].Selected = false
	saved["organization_rules"], _ = json.Marshal(section)
	raw, _ = json.Marshal(saved)
	_ = os.WriteFile(audit, raw, 0600)
	if _, err = runRulesCommand(t, "rules", "audit", "--project", project, "--rules", path, "--audit", audit); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(audit)
	_ = json.Unmarshal(raw, &saved)
	_ = json.Unmarshal(saved["organization_rules"], &section)
	if section.Findings[0].Selected || len(section.AuditFindings) == 0 || string(saved["keep"]) != `"unchanged"` {
		t.Fatalf("lost user scope or unrelated data: %s", raw)
	}
}

func TestOrganizationInstrumentationPreservesChangesAndClosesGaps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "otel-instrumentation.json")
	_ = os.WriteFile(path, []byte(`{"user_field":"keep","organization_rules":{"notes":"keep notes","findings":[{"id":"ORG-1","codeChanges":["main.go:35: set metric unit to seconds"]}]}}`), 0600)
	check := organizationrules.RequiredCheck{ID: "check", FindingID: "ORG-1", Rule: organizationrules.Rule{ID: "DURATION"}, Target: organizationrules.Target{ID: "route"}, Case: "success", Attempts: []organizationrules.Attempt{{Status: "PASS", Reason: "observed"}}}
	if err := writeOrganizationInstrumentation(path, organizationrules.Bindings{}, nil, organizationrules.Verification{Status: "PASS", Checks: []organizationrules.RequiredCheck{check}}); err != nil {
		t.Fatal(err)
	}
	var actual struct {
		User         string `json:"user_field"`
		Organization struct {
			Notes    string `json:"notes"`
			Findings []struct {
				Changes []string `json:"codeChanges"`
				Status  string   `json:"verificationStatus"`
				Gaps    []string `json:"remainingGaps"`
			} `json:"findings"`
		} `json:"organization_rules"`
	}
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &actual); err != nil {
		t.Fatal(err)
	}
	if actual.User != "keep" || actual.Organization.Notes != "keep notes" || len(actual.Organization.Findings) != 1 {
		t.Fatalf("%s", raw)
	}
	finding := actual.Organization.Findings[0]
	if len(finding.Changes) != 1 || len(finding.Gaps) != 0 || finding.Status != "PASS" {
		t.Fatalf("%s", raw)
	}
}

func TestRequiredCICandidateMustBeClean(t *testing.T) {
	root := ciCandidate(t)
	if err := requireCleanRulesCandidate(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "untracked.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := requireCleanRulesCandidate(context.Background(), root); err == nil {
		t.Fatal("a check for an exact commit accepted untracked source")
	}
}

func TestGuidanceHistoryCombinesStandaloneAndVerifierAttempts(t *testing.T) {
	a := organizationrules.GuidanceAttempt{Status: "concern", Bindings: organizationrules.Bindings{Code: "before"}, At: time.Unix(1, 0)}
	b := organizationrules.GuidanceAttempt{Status: "agent_reviewed", Bindings: organizationrules.Bindings{Code: "after"}, At: time.Unix(2, 0)}
	actual := mergeGuidanceHistory([]organizationrules.GuidanceAttempt{b}, []organizationrules.GuidanceAttempt{a, b})
	if len(actual) != 2 || actual[0].Status != "concern" || actual[1].Bindings.Code != "after" {
		t.Fatal(actual)
	}
}

func TestWrittenReviewCannotFinishAfterRulesChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.yaml")
	before := []byte("approved rules")
	_ = os.WriteFile(path, before, 0600)
	bindings := organizationrules.Bindings{Rules: organizationrules.Digest(before), Code: "code"}
	report := organizationrules.GuidanceReport{Status: "agent_reviewed", Bindings: bindings, Guidance: []organizationrules.GuidanceAssessment{{ID: "G-LOGS", Status: "agent_reviewed", Bindings: bindings, Evidence: []organizationrules.GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "safe"}}}}}
	invalidateChangedReviewRules(path, bindings.Rules, &report)
	if report.Status != "agent_reviewed" {
		t.Fatal("unchanged policy invalidated")
	}
	_ = os.WriteFile(path, []byte("changed rules"), 0600)
	invalidateChangedReviewRules(path, bindings.Rules, &report)
	if report.Status != "not_assessed" || report.Guidance[0].Status != "not_assessed" || len(report.Guidance[0].Evidence) != 0 || len(report.Guidance[0].Attempts) != 1 {
		t.Fatal("stale policy review accepted", report)
	}
}

func TestStandaloneReviewUpdatesOnlyMatchingRuntimeSummary(t *testing.T) {
	for _, changed := range []string{"", "code", "rules", "commit", "verifier"} {
		t.Run(changed, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "otel-verify.json")
			b := organizationrules.Bindings{Code: "code", Rules: "rules", Commit: "commit", Verifier: "verifier", Configuration: "runtime-config"}
			v := organizationrules.Verification{Bindings: b, Checks: []organizationrules.RequiredCheck{{ID: "check", Attempts: []organizationrules.Attempt{{Status: "PASS", Bindings: b}}}}, Guidance: []organizationrules.GuidanceAssessment{{ID: "R1", Text: "Redact credentials", Status: "not_assessed", Bindings: b}}}
			v.Finish(b)
			if err := organizationrules.MergeSection(path, "organization_rules", v); err != nil {
				t.Fatal(err)
			}
			r := b
			r.Configuration = "source-review-agent"
			switch changed {
			case "code":
				r.Code = "other"
			case "rules":
				r.Rules = "other"
			case "commit":
				r.Commit = "other"
			case "verifier":
				r.Verifier = "other"
			}
			review := organizationrules.GuidanceReport{Bindings: r, Status: "agent_reviewed", Guidance: []organizationrules.GuidanceAssessment{{ID: "R1", Text: "Redact credentials", Status: "agent_reviewed", Bindings: r}}}
			if err := updateOrganizationReviewSummary(path, review); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			var actual struct {
				V organizationrules.Verification `json:"organization_rules"`
			}
			_ = json.Unmarshal(data, &actual)
			if changed == "" {
				if actual.V.Status != "REVIEWED" || actual.V.ChecksStatus != "PASS" {
					t.Fatalf("%s", data)
				}
			} else if actual.V.Status != "BLOCKED" {
				t.Fatalf("stale source review updated runtime: %s", data)
			}
		})
	}
}

func TestOrganizationAuditRenderFailureKeepsSavedJSONAndLegacyPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "otel-audit.json")
	raw := []byte(`{"kind":"otel-audit","organization_rules":{"rulesHash":"rules","findings":[]},"unrelated":"keep"}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	handled, err := renderOrganizationAudit(context.Background(), filepath.Dir(path), path)
	if !handled || err == nil || !strings.Contains(err.Error(), "findings were saved; Python is needed") {
		t.Fatal(handled, err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(raw) {
		t.Fatal("render failure changed saved JSON")
	}
	if err := os.WriteFile(path, []byte(`{"inventory":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	handled, err = renderOrganizationAudit(context.Background(), filepath.Dir(path), path)
	if handled || err != nil {
		t.Fatal("legacy noncanonical inventory path depends on Python", handled, err)
	}
}

func TestOrganizationAuditRendersEmbeddedHelperOutsideCheckout(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		if _, fallback := exec.LookPath("python"); fallback != nil {
			t.Skip("Python is unavailable")
		}
	}
	fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "evals", "go", "chi-basic", "eval", "inputs", "organization-selection-fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	path := filepath.Join(project, "otel-audit.json")
	if err := os.WriteFile(path, fixture, 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	handled, err := renderOrganizationAudit(context.Background(), project, path)
	if !handled || err != nil {
		t.Fatalf("render embedded report helper outside checkout: handled=%v, error=%v", handled, err)
	}
	html, err := os.ReadFile(filepath.Join(project, "otel.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), "OTEL-001") {
		t.Fatal("rendered audit lost its executable finding")
	}
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != string(fixture) {
		t.Fatal("rendering changed the source audit", err)
	}
}

func TestOrganizationVerificationRejectsOutputInputCollisions(t *testing.T) {
	for _, outputFlag := range []string{"--output", "--instrumentation-output"} {
		for _, destination := range []string{"rules.yaml", "audit.json", "inputs.json", "configuration.json", "other-output"} {
			t.Run(outputFlag+"/"+destination, func(t *testing.T) {
				project := ciCandidate(t)
				directory := t.TempDir()
				rules, err := os.ReadFile(commandRulesFixture(t))
				if err != nil {
					t.Fatal(err)
				}
				code, _, err := organizationrules.CodeIdentity(context.Background(), project)
				if err != nil {
					t.Fatal(err)
				}
				audit, _ := json.Marshal(map[string]any{"inventory": organizationrules.Inventory{Complete: false, CodeHash: code}})
				inputs := map[string][]byte{"rules.yaml": rules, "audit.json": audit, "inputs.json": []byte(`{"applications":{},"requests":[]}`), "configuration.json": []byte(`{"sampling":"always_on","timeoutSeconds":1,"isolation":"process"}`)}
				for name, data := range inputs {
					if err := os.WriteFile(filepath.Join(directory, name), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				verification := filepath.Join(directory, "verify.json")
				instrumentation := filepath.Join(directory, "instrumentation.json")
				target := filepath.Join(directory, destination)
				if destination == "other-output" {
					if outputFlag == "--output" {
						target = instrumentation
					} else {
						target = verification
					}
				}
				if outputFlag == "--output" {
					verification = target
				} else {
					instrumentation = target
				}
				cmd := newRulesExecutionCommands()[0]
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				cmd.SetArgs([]string{"--project", project, "--rules", filepath.Join(directory, "rules.yaml"), "--audit", filepath.Join(directory, "audit.json"), "--test-inputs", filepath.Join(directory, "inputs.json"), "--configuration", filepath.Join(directory, "configuration.json"), "--output", verification, "--instrumentation-output", instrumentation})
				if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "outputs must differ") {
					t.Fatalf("did not reject colliding report path: %v", err)
				}
				for name, expected := range inputs {
					actual, err := os.ReadFile(filepath.Join(directory, name))
					if err != nil || !bytes.Equal(actual, expected) {
						t.Fatalf("input %s was changed: %v", name, err)
					}
				}
			})
		}
	}
}
