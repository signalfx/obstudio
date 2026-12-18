package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

type interruptedVerificationSource struct {
	exportedCISource
	revisions int
	cancel    context.CancelFunc
}

func TestFinalVerificationReadFailurePreservesOnlyCurrentFailedResults(t *testing.T) {
	for _, tt := range []struct {
		name, status, want string
		err                error
	}{
		{"cancel after fail", "FAIL", "FAIL", context.Canceled},
		{"cancel after pass", "PASS", "BLOCKED", context.Canceled},
		{"changed input after fail", "FAIL", "BLOCKED", errors.New("audit inputs are stale")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			report := organizationrules.Verification{Status: tt.status, Checks: []organizationrules.RequiredCheck{{ID: "required"}}}
			recordFinalVerificationReadFailure(&report, organizationrules.Bindings{}, tt.err)
			if report.Status != tt.want || report.ChecksStatus != tt.want || report.ChecksReason == "" {
				t.Fatalf("summary = %q, checks = %q (%q), want %q", report.Status, report.ChecksStatus, report.ChecksReason, tt.want)
			}
		})
	}
	t.Run("unreadable audit records a known binding change", func(t *testing.T) {
		report := organizationrules.Verification{Status: "FAIL", Bindings: organizationrules.Bindings{Code: "old"}}
		current := organizationrules.Bindings{Code: "current"}
		recordFinalVerificationReadFailure(&report, current, errors.New("audit needs a refresh"))
		if report.CurrentBindings == nil || *report.CurrentBindings != current || report.Status != "BLOCKED" {
			t.Fatal("stale runtime evidence is still current", report)
		}
	})
	t.Run("canceled guidance only run leaves no runtime blocker", func(t *testing.T) {
		report := organizationrules.Verification{Status: "BLOCKED"}
		recordFinalVerificationReadFailure(&report, organizationrules.Bindings{}, context.Canceled)
		if report.ChecksStatus != "" {
			t.Fatal("guidance-only cancellation recorded runtime work", report.ChecksStatus)
		}
	})
}

func (s *interruptedVerificationSource) Revision(ctx context.Context, project string) (string, error) {
	s.revisions++
	if s.revisions == 2 {
		s.cancel()
	}
	return s.exportedCISource.Revision(ctx, project)
}

func TestOrganizationVerificationCancellationUpdatesInstrumentation(t *testing.T) {
	project, inputs := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "source.go"), []byte("package application\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	adapter := &interruptedVerificationSource{cancel: cancel}
	ctx = organizationrules.WithSourceAdapter(ctx, adapter)
	code, _, err := organizationrules.CodeIdentity(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	adapter.revisions = 0
	rules, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	inventory := organizationrules.Inventory{Complete: true, CodeHash: code, Applications: []organizationrules.Target{{ID: "app", Service: "orders", Code: []string{"source.go:1"}}}, Routes: []organizationrules.Target{{ID: "route", ServiceID: "app", Service: "orders", Method: "GET", Route: "/orders", Code: []string{"source.go:1"}}}}
	audit, _ := json.Marshal(map[string]any{"inventory": inventory})
	for name, data := range map[string][]byte{"rules.yaml": rules, "audit.json": audit, "inputs.json": []byte(`{"applications":{},"requests":[]}`), "configuration.json": []byte(`{"sampling":"always_on","timeoutSeconds":1,"isolation":"process"}`)} {
		if err := os.WriteFile(filepath.Join(inputs, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	instrumentation := filepath.Join(inputs, "otel-instrumentation.json")
	if err := os.WriteFile(instrumentation, []byte(`{"implementation_notes":"Preserve existing changes"}`), 0600); err != nil {
		t.Fatal(err)
	}
	htmlPath := filepath.Join(inputs, "otel-instrumentation.html")
	if err := os.WriteFile(htmlPath, []byte(`<html><body><h2 id="instrumentation-status-heading">Instrumentation and verification complete</h2><p>Existing application report</p></body></html>`), 0600); err != nil {
		t.Fatal(err)
	}
	command := newRulesExecutionCommands()[0]
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"--project", project, "--rules", filepath.Join(inputs, "rules.yaml"), "--audit", filepath.Join(inputs, "audit.json"), "--test-inputs", filepath.Join(inputs, "inputs.json"), "--configuration", filepath.Join(inputs, "configuration.json"), "--output", filepath.Join(inputs, "otel-verify.json"), "--instrumentation-output", instrumentation})
	if err := command.ExecuteContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("command did not reach verification cancellation", err)
	}
	raw, err := os.ReadFile(instrumentation)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Notes        string                         `json:"implementation_notes"`
		Organization organizationrules.Verification `json:"organization_rules"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.Notes != "Preserve existing changes" || result.Organization.Status != "BLOCKED" {
		t.Fatal("cancellation did not update the report without losing application content", string(raw), err)
	}
	html, err := os.ReadFile(htmlPath)
	if err != nil || bytes.Contains(html, []byte(">Instrumentation and verification complete</h2>")) || !bytes.Contains(html, []byte("Existing application report")) {
		t.Fatal("cancellation left a complete heading or lost application content", string(html), err)
	}
}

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

func TestOrganizationAuditUsesItsConfiguredProjectForReportAccess(t *testing.T) {
	for _, location := range []string{"project", "custom", "project-alias", "linked", "linked-project-alias"} {
		t.Run(location, func(t *testing.T) {
			project := ciCandidate(t)
			if err := os.WriteFile(filepath.Join(project, "app.go"), []byte("package main\n"), 0600); err != nil {
				t.Fatal(err)
			}
			code, _, err := organizationrules.CodeIdentity(context.Background(), project)
			if err != nil {
				t.Fatal(err)
			}
			folder := filepath.Join(project, ".observe")
			if location != "project" && location != "project-alias" {
				folder = t.TempDir()
			} else if err := os.Mkdir(folder, 0700); err != nil {
				t.Fatal(err)
			}
			original, err := json.Marshal(map[string]any{
				"keep": "unchanged", "inventory": organizationrules.Inventory{
					Complete: true, CodeHash: code,
					Applications: []organizationrules.Target{{ID: "app", Service: "example", Code: []string{"app.go:1"}}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			audit := filepath.Join(folder, "otel-audit.json")
			if err := os.WriteFile(audit, original, 0600); err != nil {
				t.Fatal(err)
			}
			selectedProject := project
			if strings.HasSuffix(location, "project-alias") {
				selectedProject = filepath.Join(t.TempDir(), "project")
				if err := os.Symlink(project, selectedProject); err != nil {
					t.Skipf("directory symlinks unavailable: %v", err)
				}
			}
			args := []string{"rules", "audit", "--project", selectedProject, "--rules", commandRulesFixture(t)}
			if location == "custom" {
				args = append(args, "--audit", audit)
			} else if location == "project-alias" {
				args = append(args, "--audit", filepath.Join(project, ".observe", "otel-audit.json"))
			} else if strings.HasPrefix(location, "linked") {
				if err := os.Symlink(folder, filepath.Join(project, ".observe")); err != nil {
					t.Skipf("directory symlinks unavailable: %v", err)
				}
				if location == "linked-project-alias" {
					args = append(args, "--audit", filepath.Join(project, ".observe", "otel-audit.json"))
				}
			}
			_, runErr := runRulesCommand(t, args...)
			saved, readErr := os.ReadFile(audit)
			if strings.HasPrefix(location, "linked") {
				if runErr == nil || readErr != nil || !bytes.Equal(saved, original) {
					t.Fatalf("audit followed a project-owned report link: error=%v, read=%v, changed=%v", runErr, readErr, !bytes.Equal(saved, original))
				}
				if _, err := os.Stat(filepath.Join(folder, "otel-audit.html")); !os.IsNotExist(err) {
					t.Fatal("audit published outside the configured project", err)
				}
			} else if runErr != nil || readErr != nil || !bytes.Contains(saved, []byte(`"organization_rules"`)) {
				t.Fatalf("supported report location failed: %v, %v", runErr, readErr)
			}
		})
	}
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

func TestOrganizationInstrumentationRemovesEarlierWrittenRequirements(t *testing.T) {
	project := ciCandidate(t)
	raw, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	file, err := organizationrules.Validate(raw)
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, organizationrules.InstrumentationPath)
	old := organizationrules.GuidanceReport{Status: "concern", Bindings: organizationrules.Bindings{Rules: "earlier-rules"}, Guidance: []organizationrules.GuidanceAssessment{{ID: "REMOVED", Text: "Earlier written requirement", Status: "concern"}}}
	if err := organizationrules.MergeSection(path, "organization_guidance", old); err != nil {
		t.Fatal(err)
	}
	if err := organizationrules.MergeSection(path, "user_notes", "keep"); err != nil {
		t.Fatal(err)
	}
	if err := organizationrules.WriteGuidanceReportHTML(path, old); err != nil {
		t.Fatal(err)
	}
	bindings := organizationrules.Bindings{Code: code, Rules: file.Hash}
	report := organizationrules.Verification{Status: "PASS", Bindings: bindings}
	for _, rule := range file.Rules {
		for _, testCase := range rule.Cases {
			report.Checks = append(report.Checks, organizationrules.RequiredCheck{ID: rule.ID, Rule: rule, Case: testCase, Attempts: []organizationrules.Attempt{{Status: "PASS", Bindings: bindings}}})
		}
	}
	if err := writeOrganizationInstrumentation(path, bindings, nil, report); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{path, strings.TrimSuffix(path, ".json") + ".html"} {
		data, err := os.ReadFile(name)
		if err != nil || bytes.Contains(data, []byte("REMOVED")) || bytes.Contains(data, []byte("Earlier written requirement")) {
			t.Fatal("report retained a removed requirement", name, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte(`"user_notes": "keep"`)) {
		t.Fatal("unrelated notes changed", err)
	}
}

func TestOrganizationInstrumentationKeepsTypedGroupStatusSeparateFromGuidance(t *testing.T) {
	for _, test := range []struct {
		name         string
		prepare      func(*organizationrules.Verification, *organizationrules.Bindings)
		reportStatus string
		checksStatus string
		groupStatus  string
		groupReason  string
	}{
		{"reviewed", func(*organizationrules.Verification, *organizationrules.Bindings) {}, "REVIEWED", "PASS", "PASS", "observed"},
		{"guidance_concern", func(r *organizationrules.Verification, _ *organizationrules.Bindings) {
			r.Guidance[0].Status = "concern"
		}, "FAIL", "PASS", "PASS", "observed"},
		{"typed_failure_and_guidance_concern", func(r *organizationrules.Verification, _ *organizationrules.Bindings) {
			r.Guidance[0].Status = "concern"
			r.Checks[0].Attempts[0].Status = "FAIL"
			r.Checks[0].Attempts[0].Reason = "required attribute is absent"
		}, "FAIL", "FAIL", "FAIL", "required attribute is absent"},
		{"missing_review", func(r *organizationrules.Verification, _ *organizationrules.Bindings) {
			r.Guidance[0].Status = "not_assessed"
		}, "BLOCKED", "PASS", "PASS", "observed"},
		{"stale_report", func(_ *organizationrules.Verification, current *organizationrules.Bindings) {
			current.Code = "changed"
		}, "BLOCKED", "BLOCKED", "BLOCKED", "verification inputs changed"},
		{"stale_report_and_guidance_concern", func(r *organizationrules.Verification, current *organizationrules.Bindings) {
			current.Code = "changed"
			r.Guidance[0].Status = "concern"
		}, "BLOCKED", "BLOCKED", "BLOCKED", "verification inputs changed"},
		{"stale_member", func(r *organizationrules.Verification, _ *organizationrules.Bindings) {
			r.Checks[0].Attempts[0].Bindings.Code = "earlier"
		}, "BLOCKED", "BLOCKED", "BLOCKED", "verification applies to earlier inputs"},
		{"blocked_member", func(r *organizationrules.Verification, _ *organizationrules.Bindings) {
			r.Checks[0].Blocked = "required route is unresolved"
		}, "BLOCKED", "BLOCKED", "BLOCKED", "required route is unresolved"},
		{"missing_attempt", func(r *organizationrules.Verification, _ *organizationrules.Bindings) {
			r.Checks[0].Attempts = nil
		}, "BLOCKED", "BLOCKED", "BLOCKED", "required check has no completed attempt"},
	} {
		t.Run(test.name, func(t *testing.T) {
			bindings := organizationrules.Bindings{Code: "code", Rules: "rules"}
			report := organizationrules.Verification{Bindings: bindings, Guidance: []organizationrules.GuidanceAssessment{{ID: "G-PRIVACY", Status: "agent_reviewed", Evidence: []organizationrules.GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "redact request credentials"}}, Bindings: bindings}}}
			for _, id := range []string{"one", "two"} {
				report.Checks = append(report.Checks, organizationrules.RequiredCheck{ID: id, FindingID: "ORG-shared", Rule: organizationrules.Rule{ID: "R1"}, Target: organizationrules.Target{ID: id}, Attempts: []organizationrules.Attempt{{Status: "PASS", Reason: "observed", Bindings: bindings}}})
			}
			current := bindings
			test.prepare(&report, &current)
			report.Finish(current)
			if report.Status != test.reportStatus || report.ChecksStatus != test.checksStatus {
				t.Fatalf("unexpected final report: %+v", report)
			}
			path := filepath.Join(t.TempDir(), "otel-instrumentation.json")
			if err := writeOrganizationInstrumentation(path, bindings, nil, report); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var actual struct {
				Organization struct {
					Findings []struct {
						Status string                            `json:"verificationStatus"`
						Reason string                            `json:"verificationReason"`
						Gaps   []string                          `json:"remainingGaps"`
						Checks []organizationrules.RequiredCheck `json:"checks"`
					} `json:"findings"`
				} `json:"organization_rules"`
			}
			if err := json.Unmarshal(raw, &actual); err != nil {
				t.Fatal(err)
			}
			if len(actual.Organization.Findings) != 1 {
				t.Fatalf("lost repair group: %s", raw)
			}
			finding := actual.Organization.Findings[0]
			if finding.Status != test.groupStatus || !strings.Contains(finding.Reason, test.groupReason) || len(finding.Checks) != 2 {
				t.Fatalf("typed group status=%s reason=%q checks=%d; want status=%s reason containing %q and 2 checks", finding.Status, finding.Reason, len(finding.Checks), test.groupStatus, test.groupReason)
			}
			wantGaps := 0
			if test.groupStatus == "FAIL" {
				wantGaps = 1
			}
			if len(finding.Gaps) != wantGaps {
				t.Fatalf("remaining gaps=%v; want %d observed failures", finding.Gaps, wantGaps)
			}
			wantChecks, _ := json.Marshal(report.Checks)
			gotChecks, _ := json.Marshal(finding.Checks)
			if !bytes.Equal(gotChecks, wantChecks) {
				t.Fatal("reporting changed member evidence or bindings")
			}
		})
	}
}

func TestOrganizationInstrumentationBlocksUnreadableFinalInputs(t *testing.T) {
	bindings := organizationrules.Bindings{Code: "code", Rules: "rules"}
	report := organizationrules.Verification{Status: "BLOCKED", Reason: "final verification inputs could not be read", Bindings: bindings, Checks: []organizationrules.RequiredCheck{{ID: "check", FindingID: "ORG-shared", Attempts: []organizationrules.Attempt{{Status: "PASS", Bindings: bindings}}}}}
	findings := organizationVerificationFindings(bindings, nil, report)
	if len(findings) != 1 {
		t.Fatal("lost repair group", findings)
	}
	var status, reason string
	if err := json.Unmarshal(findings[0]["verificationStatus"], &status); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(findings[0]["verificationReason"], &reason); err != nil {
		t.Fatal(err)
	}
	if status != "BLOCKED" || reason != report.Reason {
		t.Fatal("unreadable final inputs accepted prior passing evidence", status, reason)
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
	for _, changed := range []string{"", "code", "rules", "commit", "verifier", "final_inputs_blocked"} {
		t.Run(changed, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "otel-verify.json")
			b := organizationrules.Bindings{Code: "code", Rules: "rules", Commit: "commit", Verifier: "verifier", Configuration: "runtime-config"}
			v := organizationrules.Verification{Bindings: b, Checks: []organizationrules.RequiredCheck{{ID: "check", Attempts: []organizationrules.Attempt{{Status: "PASS", Bindings: b}}}}, Guidance: []organizationrules.GuidanceAssessment{{ID: "R1", Text: "Redact credentials", Status: "not_assessed", Bindings: b}}}
			v.Finish(b)
			if changed == "final_inputs_blocked" {
				v.Status, v.ChecksStatus = "BLOCKED", "BLOCKED"
				v.Reason, v.ChecksReason = "Final verification inputs were unreadable", "Final verification inputs were unreadable"
			}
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
			review := organizationrules.GuidanceReport{Bindings: r, Status: "agent_reviewed", Guidance: []organizationrules.GuidanceAssessment{{ID: "R1", Text: "Redact credentials", Status: "agent_reviewed", Evidence: []organizationrules.GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "redact request credentials"}}, Bindings: r}}}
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
			if changed == "final_inputs_blocked" && (actual.V.ChecksStatus != "BLOCKED" || actual.V.ChecksReason != v.ChecksReason) {
				t.Fatalf("source-only review cleared a runtime input block: %s", data)
			}
		})
	}
}

func TestReviewPreservesInstrumentationDetailsAndRuntimeBlockers(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprint(blocked), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "otel-instrumentation.json")
			b := organizationrules.Bindings{Code: "code", Rules: "rules", Commit: "commit", Verifier: "verifier"}
			v := organizationrules.Verification{Bindings: b, Checks: []organizationrules.RequiredCheck{{ID: "check", FindingID: "ORG-shared", Rule: organizationrules.Rule{ID: "R1"}, Attempts: []organizationrules.Attempt{{Status: "PASS", Bindings: b}}}}, Guidance: []organizationrules.GuidanceAssessment{{ID: "R2", Text: "Redact credentials", Status: "not_assessed", Bindings: b}}}
			v.Finish(b)
			if blocked {
				v.Status, v.ChecksStatus = "BLOCKED", "BLOCKED"
				v.Reason, v.ChecksReason = "Final inputs were unreadable", "Final inputs were unreadable"
			}
			if err := organizationrules.MergeSection(path, "organization_rules", map[string]any{"user_notes": "Keep this note", "findings": []any{map[string]any{"id": "ORG-shared", "codeChanges": []string{"Added deployment attributes"}}}}); err != nil {
				t.Fatal(err)
			}
			if err := writeOrganizationInstrumentation(path, b, nil, v); err != nil {
				t.Fatal(err)
			}
			read := func() map[string]any {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var saved map[string]map[string]any
				if err := json.Unmarshal(data, &saved); err != nil {
					t.Fatal(err)
				}
				return saved["organization_rules"]
			}
			before := read()
			if before["checksStatus"] != v.ChecksStatus || before["checksReason"] != v.ChecksReason || len(before["guidance"].([]any)) != 1 {
				t.Fatal("instrumentation dropped verification metadata", before)
			}
			review := organizationrules.GuidanceReport{Bindings: b, Status: "agent_reviewed", Guidance: []organizationrules.GuidanceAssessment{{ID: "R2", Text: "Redact credentials", Status: "agent_reviewed", Bindings: b, Evidence: []organizationrules.GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "redact request credentials"}}}}}
			if err := updateOrganizationReviewSummary(path, review); err != nil {
				t.Fatal(err)
			}
			after := read()
			for _, key := range []string{"user_notes", "findings", "auditFindings", "checks", "bindings"} {
				if !reflect.DeepEqual(before[key], after[key]) {
					t.Fatal("source review changed runtime details", key, before[key], after[key])
				}
			}
			want := "REVIEWED"
			if blocked {
				want = "BLOCKED"
			}
			if after["status"] != want || after["guidanceStatus"] != "agent_reviewed" || blocked && after["checksReason"] != v.ChecksReason {
				t.Fatal("review cleared unfinished verification", after)
			}
			if blocked {
				review.Guidance[0].Status = "concern"
				if err := updateOrganizationReviewSummary(path, review); err != nil {
					t.Fatal(err)
				}
				after = read()
				if after["status"] != "FAIL" || after["checksStatus"] != "BLOCKED" || after["checksReason"] != v.ChecksReason {
					t.Fatal("written concern hid the runtime blocker or was lost", after)
				}
				review.Guidance[0].Status = "agent_reviewed"
				if err := updateOrganizationReviewSummary(path, review); err != nil {
					t.Fatal(err)
				}
				if after = read(); after["status"] != "BLOCKED" || after["checksReason"] != v.ChecksReason {
					t.Fatal("resolved written concern cleared the runtime blocker", after)
				}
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

func ciCandidate(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "candidate"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, output)
		}
	}
	return root
}

func TestOrganizationAuditRenderKeepsOnlyCurrentSelection(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python is unavailable")
	}
	fixture, err := os.ReadFile(filepath.Join("..", "..", "..", "evals", "go", "chi-basic", "eval", "inputs", "organization-selection-fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	audit := filepath.Join(project, "otel-audit.json")
	selection := filepath.Join(project, "otel-selection.json")
	if err := os.WriteFile(audit, fixture, 0600); err != nil {
		t.Fatal(err)
	}
	helper, err := filepath.Abs("../../../skills/references/scripts/observe_report.py")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(python, "-I", helper, "select", audit, "--ids", "OTEL-001", "--output", selection)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	original, err := os.ReadFile(selection)
	if err != nil {
		t.Fatal(err)
	}
	for _, stale := range []bool{false, true} {
		if stale {
			var document map[string]any
			if err := json.Unmarshal(fixture, &document); err != nil {
				t.Fatal(err)
			}
			document["meta"].(map[string]any)["date"] = "2026-12-05"
			updated, _ := json.Marshal(document)
			if err := os.WriteFile(audit, updated, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if handled, err := renderOrganizationAudit(context.Background(), project, audit); !handled || err != nil {
			t.Fatal("audit could not refresh", stale, handled, err)
		}
		html, err := os.ReadFile(filepath.Join(project, "otel.html"))
		if err != nil {
			t.Fatal(err)
		}
		start := strings.Index(string(html), "const DATA = ")
		if start < 0 {
			t.Fatal("report data is missing")
		}
		var data struct {
			Selection struct {
				ApprovedIDs []string `json:"approved_ids"`
			} `json:"selection"`
		}
		decoder := json.NewDecoder(strings.NewReader(string(html)[start+len("const DATA = "):]))
		if err := decoder.Decode(&data); err != nil {
			t.Fatal(err)
		}
		if (!stale && len(data.Selection.ApprovedIDs) != 1) || (stale && len(data.Selection.ApprovedIDs) != 0) {
			t.Fatal("report applied the wrong selection", stale, data.Selection)
		}
	}
	if after, err := os.ReadFile(selection); err != nil || !bytes.Equal(after, original) {
		t.Fatal("rendering changed the saved selection", err)
	}
}

func TestStudioOptionalRouteReportsPreserveDiscoveryOutcome(t *testing.T) {
	for _, complete := range []bool{true, false} {
		t.Run(fmt.Sprintf("complete=%t", complete), func(t *testing.T) {
			project, inputs := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(project, "source.go"), []byte("package application\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx := organizationrules.WithSourceAdapter(context.Background(), &exportedCISource{})
			code, _, err := organizationrules.CodeIdentity(ctx, project)
			if err != nil {
				t.Fatal(err)
			}
			rules := []byte(`apiVersion: obstudio.rules/v1alpha5
rules:
  - id: R1
    description: Record order duration on POST routes.
    appliesTo: all_http_routes
    cases: [success]
    routeFilter:
      methods: [POST]
      include: ["/orders"]
      whenPresent: true
    check: {type: metric.required, name: order.duration}
`)
			inventory := organizationrules.Inventory{Complete: complete, CodeHash: code, Routes: []organizationrules.Target{}}
			audit, _ := json.Marshal(map[string]any{"inventory": inventory})
			for name, data := range map[string][]byte{
				"rules.yaml": rules, "audit.json": audit,
				"inputs.json":        []byte(`{"applications":{},"requests":[]}`),
				"configuration.json": []byte(`{"sampling":"always_on","timeoutSeconds":1,"isolation":"process"}`),
			} {
				if err := os.WriteFile(filepath.Join(inputs, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			// Seed a prior report for an application that previously had the route.
			// A complete current audit can show absence without reusing that check.
			prior := organizationrules.Verification{Checks: []organizationrules.RequiredCheck{{
				ID: "prior", Rule: organizationrules.Rule{ID: "R1"}, Case: "success",
				Target: organizationrules.Target{ID: "old-order", Method: "POST", Route: "/orders"},
			}}}
			verification := filepath.Join(inputs, "otel-verify.json")
			if err := organizationrules.MergeSection(verification, "organization_rules", prior, inputs); err != nil {
				t.Fatal(err)
			}
			command := newRulesExecutionCommands()[0]
			command.SetOut(io.Discard)
			command.SetErr(io.Discard)
			command.SetArgs([]string{
				"--project", project, "--rules", filepath.Join(inputs, "rules.yaml"),
				"--audit", filepath.Join(inputs, "audit.json"), "--test-inputs", filepath.Join(inputs, "inputs.json"),
				"--configuration", filepath.Join(inputs, "configuration.json"), "--output", verification,
				"--instrumentation-output", filepath.Join(inputs, "otel-instrumentation.json"),
			})
			if err := command.ExecuteContext(ctx); (err == nil) != complete {
				t.Fatalf("unexpected verifier exit: %v", err)
			}
			for _, name := range []string{"otel-verify.html", "otel-instrumentation.html"} {
				report, err := os.ReadFile(filepath.Join(inputs, name))
				if err != nil {
					t.Fatal(err)
				}
				if complete && !bytes.Contains(report, []byte(">Not applicable</strong>")) ||
					!complete && (!bytes.Contains(report, []byte(">BLOCKED</strong>")) || bytes.Contains(report, []byte(">Not applicable</strong>"))) {
					t.Fatalf("wrong applicability status in %s: %s", name, report)
				}
			}
		})
	}
}
