package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestCIInstrumentationGateIgnoresRuntimeOutcomeAndRejectsMissingSourceEvidence(t *testing.T) {
	for _, test := range []struct {
		name, sourceStatus, want, wantRuntime, mode                                     string
		unresolvedRoute, currentSource, stale, ignored, runtimeIncomplete, filtered     bool
		optional, noMatch, incomplete, oldTarget, staleRuntimeInputs, guidance, oldRule bool
		finalRuntimeStatus                                                              string
		guidanceOnly, priorComplete, agentFails                                         bool
	}{
		{name: "basic guidance only has no runtime checks", guidanceOnly: true, guidance: true, want: "PASS", wantRuntime: "NOT_RUN"},
		{name: "agent guidance only has no runtime checks", mode: "agent", guidanceOnly: true, guidance: true, want: "PASS", wantRuntime: "NOT_RUN"},
		{name: "earlier passing runtime result cannot fill incomplete discovery", sourceStatus: "covered", incomplete: true, priorComplete: true, want: "BLOCKED", wantRuntime: "BLOCKED", finalRuntimeStatus: "PASS"},
		{name: "known runtime failure stays visible with incomplete discovery", sourceStatus: "covered", incomplete: true, priorComplete: true, want: "BLOCKED", wantRuntime: "FAIL"},
		{name: "runtime blocker reason survives passing rows and source", sourceStatus: "covered", want: "PASS", wantRuntime: "BLOCKED", finalRuntimeStatus: "BLOCKED"},

		{name: "basic skips optional route after complete audit", filtered: true, optional: true, noMatch: true, want: "PASS", wantRuntime: "NOT_APPLICABLE"},
		{name: "agent skips optional route after complete audit", mode: "agent", filtered: true, optional: true, noMatch: true, want: "PASS", wantRuntime: "NOT_APPLICABLE"},
		{name: "agent with optional route and covered guidance needs no runtime", mode: "agent", filtered: true, optional: true, noMatch: true, guidance: true, want: "PASS", wantRuntime: "NOT_APPLICABLE"},
		{name: "basic blocks incomplete optional route audit", filtered: true, optional: true, incomplete: true, noMatch: true, want: "BLOCKED", wantRuntime: "BLOCKED"},
		{name: "agent blocks incomplete optional route audit", mode: "agent", filtered: true, optional: true, incomplete: true, noMatch: true, want: "BLOCKED", wantRuntime: "BLOCKED"},
		{name: "baseline keeps a known failure alongside unresolved scope", filtered: true, unresolvedRoute: true, sourceStatus: "missing", want: "FAIL", wantRuntime: "FAIL"},
		{name: "current source keeps a known failure alongside unresolved scope", filtered: true, unresolvedRoute: true, currentSource: true, sourceStatus: "missing", want: "FAIL", wantRuntime: "FAIL"},
		{name: "matching optional route still requires instrumentation", filtered: true, optional: true, sourceStatus: "missing", want: "FAIL", wantRuntime: "FAIL"},
		{name: "agent failure blocks despite a current passing submitted audit", sourceStatus: "covered", want: "BLOCKED", wantRuntime: "NOT_RUN", mode: "agent", agentFails: true},
		{name: "runtime report describes changed test inputs", sourceStatus: "covered", want: "PASS", wantRuntime: "BLOCKED", staleRuntimeInputs: true},
		{name: "runtime report has a different rule definition", sourceStatus: "covered", want: "PASS", wantRuntime: "BLOCKED", oldRule: true},
		{name: "runtime report target ID reused for another route", filtered: true, sourceStatus: "covered", want: "PASS", wantRuntime: "BLOCKED", oldTarget: true},
		{name: "filtered rule with matching instrumentation", sourceStatus: "covered", want: "PASS", wantRuntime: "PASS", filtered: true},
		{name: "filtered rule missing matching instrumentation", sourceStatus: "missing", want: "FAIL", wantRuntime: "FAIL", filtered: true},
		{name: "instrumented, runtime failed", sourceStatus: "covered", want: "PASS", wantRuntime: "FAIL"},
		{name: "instrumented, complete runtime", sourceStatus: "covered", want: "PASS", wantRuntime: "PASS"},
		{name: "incomplete runtime", sourceStatus: "covered", want: "PASS", wantRuntime: "BLOCKED", runtimeIncomplete: true},
		{name: "ignored citation", sourceStatus: "covered", want: "BLOCKED", wantRuntime: "FAIL", ignored: true},
		{name: "missing instrumentation", sourceStatus: "missing", want: "FAIL", wantRuntime: "FAIL"},
		{name: "unassessed instrumentation", sourceStatus: "not_assessed", want: "BLOCKED", wantRuntime: "FAIL"},
		{name: "stale review", sourceStatus: "covered", want: "BLOCKED", wantRuntime: "BLOCKED", stale: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate, protected, revision := basicCIFixture(t)
			ctx := context.Background()
			code, _, err := organizationrules.CodeIdentity(ctx, candidate)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(filepath.Join(protected, "rules.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			if test.filtered {
				raw = []byte(`apiVersion: obstudio.rules/v1alpha5
rules:
  - id: R1
    description: Record order duration on matching POST routes.
    appliesTo: all_http_routes
    cases: [conflict_response]
    routeFilter:
      methods: [POST]
      include: ["/orders/{id}", "/ready"]
      exclude: ["/ready"]
    check:
      type: metric.required
      name: http.server.request.duration
`)
				if test.optional {
					raw = bytes.Replace(raw, []byte("    routeFilter:\n"), []byte("    routeFilter:\n      whenPresent: true\n"), 1)
				}
				if test.guidance {
					raw = append(raw, []byte("guidance:\n  - id: G-DATA\n    text: Keep request data out of telemetry.\n")...)
				}
				if err := os.WriteFile(filepath.Join(protected, "rules.yaml"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if test.guidanceOnly {
				raw = []byte("apiVersion: obstudio.rules/v1alpha5\nrules: []\nguidance:\n  - id: G-DATA\n    text: Keep request data out of telemetry.\n")
				if err := os.WriteFile(filepath.Join(protected, "rules.yaml"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			file, err := organizationrules.Validate(raw)
			if err != nil {
				t.Fatal(err)
			}
			citation := organizationrules.GuidanceEvidence{Path: "app.go", Line: 1, Quote: "package main"}
			if test.ignored {
				citation.Path = "unbound.conf"
				for name, data := range map[string]string{".git/info/exclude": "unbound.conf\n", citation.Path: "package main\n"} {
					if err := os.WriteFile(filepath.Join(candidate, name), []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			bindings := organizationrules.Bindings{Code: code, Rules: file.Hash, Commit: revision}
			inventory := organizationrules.Inventory{Complete: true, CodeHash: code,
				Applications: []organizationrules.Target{{ID: "app", Service: "test", Code: []string{"app.go:1"}}},
				Routes:       []organizationrules.Target{{ID: "route", Service: "test", ServiceID: "app", Method: "GET", Route: "/", Code: []string{"app.go:1"}}},
			}
			if test.filtered {
				inventory.Routes = []organizationrules.Target{
					{ID: "get-order", Service: "test", ServiceID: "app", Method: "GET", Route: "/orders/{id}", Code: []string{"app.go:1"}},
					{ID: "post-order", Service: "test", ServiceID: "app", Method: "POST", Route: "/orders/{id}", Code: []string{"app.go:1"}},
					{ID: "post-report", Service: "test", ServiceID: "app", Method: "POST", Route: "/reports", Code: []string{"app.go:1"}},
					{ID: "post-ready", Service: "test", ServiceID: "app", Method: "POST", Route: "/ready", Code: []string{"app.go:1"}},
				}
			}
			if test.noMatch {
				inventory.Routes = slices.DeleteFunc(inventory.Routes, func(route organizationrules.Target) bool { return route.ID == "post-order" })
			}
			if test.unresolvedRoute {
				unresolved := inventory.Routes[1]
				unresolved.ID, unresolved.Method = "unknown-method", "*"
				inventory.Routes = append(inventory.Routes, unresolved)
			}
			inventory.Complete = !test.incomplete || test.priorComplete
			plan := organizationrules.PlanSourceAudit(file, inventory, bindings)
			if test.filtered && !test.noMatch && !test.unresolvedRoute && (len(plan.Checks) != 1 || plan.Checks[0].Target.ID != "post-order") {
				t.Fatalf("audit must assess only the included POST route: %+v", plan.Checks)
			}
			review := organizationSourceReview{CodeHash: code, RulesHash: file.Hash}
			for index, check := range plan.Checks {
				if check.Blocked != "" {
					continue
				}
				item := organizationSourceItem{RuleID: check.Rule.ID, Targets: []string{check.Target.ID}, Cases: []string{check.Case}, Status: "covered", Reason: "Identified instrumentation in source", Evidence: []organizationrules.GuidanceEvidence{citation}}
				if index == 0 {
					item.Status, item.Gap, item.Fix, item.Location = test.sourceStatus, "Instrumentation missing", "Wire the required telemetry", citation
				}
				review.Items = append(review.Items, item)
			}
			if test.guidance {
				review.Items = append(review.Items, organizationSourceItem{RuleID: "G-DATA", Status: "covered", Reason: "Reviewed the application", Evidence: []organizationrules.GuidanceEvidence{citation}})
			}
			if test.stale {
				review.RulesHash = "different rules"
			}
			write := func(name string, data any) {
				t.Helper()
				raw, err := json.Marshal(data)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			inventory.Complete = !test.incomplete
			section := organizationAuditSection{Version: 2, CodeHash: code, RulesHash: file.Hash, SourceReview: &review}
			if test.currentSource {
				section.CurrentSource = &organizationCurrentSource{Inventory: inventory, SourceReview: &review}
			}
			write(filepath.Join(candidate, ".observe", "otel-audit.json"), map[string]any{"inventory": inventory, "organization_rules": section})
			if err := os.WriteFile(filepath.Join(protected, "otel-verify.json"), []byte("malformed optional result"), 0600); err != nil {
				t.Fatal(err)
			}
			for index := range plan.Checks {
				plan.Checks[index].Attempts = []organizationrules.Attempt{{Bindings: bindings, Status: "PASS", Capture: &organizationrules.Capture{Complete: true, RequestStarted: 1}}}
			}
			if test.runtimeIncomplete {
				for index, check := range plan.Checks {
					if check.Case == "server_error" {
						plan.Checks = slices.Delete(plan.Checks, index, index+1)
						break
					}
				}
			} else if test.staleRuntimeInputs {
				changed := bindings
				changed.TestInputs = "new test inputs"
				plan.CurrentBindings = &changed
			} else if test.oldTarget {
				plan.Checks[0].Target.Route = "/earlier-order"
			} else if test.oldRule {
				plan.Checks[0].Rule.Description = "Earlier requirement"
			} else if len(plan.Checks) > 0 && test.wantRuntime != "PASS" && test.finalRuntimeStatus == "" {
				plan.Checks[0].Attempts = []organizationrules.Attempt{{Bindings: bindings, Status: test.wantRuntime, Reason: "Runtime did not prove emitted telemetry"}}
			}
			if test.finalRuntimeStatus == "BLOCKED" {
				plan.ChecksStatus, plan.ChecksReason = "BLOCKED", "Final verification inputs could not be read"
			}
			write(filepath.Join(candidate, organizationrules.InstrumentationPath), map[string]any{"organization_rules": plan})
			// A commit that adds only reports does not change the source identity.
			for _, args := range [][]string{{"add", "-f", organizationrules.InstrumentationPath, ".observe/otel-audit.json"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "reports"}} {
				git := exec.Command("git", args...)
				git.Dir = candidate
				if output, err := git.CombinedOutput(); err != nil {
					t.Fatal(err, string(output))
				}
			}
			newCode, currentRevision, err := organizationrules.CodeIdentity(ctx, candidate)
			if err != nil || newCode != code || currentRevision == revision {
				t.Fatalf("report commit: code=%q revision=%q error=%v", newCode, currentRevision, err)
			}
			revision = currentRevision
			config := organizationrules.RuntimeConfig{CIMode: test.mode, SkillCommand: []string{filepath.Join(protected, "must-not-run")}}
			if test.mode == "agent" {
				config.SkillCommand = ciAssessmentFixture(t, protected, inventory, review)
				if test.agentFails {
					config.SkillCommand[len(config.SkillCommand)-1] = filepath.Join(protected, "missing-assessment.json")
				}
			}
			write(filepath.Join(protected, "configuration.json"), config)
			command := newRulesCICmd()
			command.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, "--revision", revision, "--gate", "instrumentation"})
			command.SetOut(&bytes.Buffer{})
			command.SetErr(&bytes.Buffer{})
			runErr := command.Execute()
			data, err := os.ReadFile(filepath.Join(protected, "organization-rules-ci.json"))
			if err != nil {
				t.Fatal(runErr, err)
			}
			var result organizationrules.CIGateReport
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatal(err)
			}
			if test.finalRuntimeStatus == "BLOCKED" && result.Runtime.Reason != "Final verification inputs could not be read" {
				t.Fatalf("runtime report lost its reason: %+v", result.Runtime)
			}

			if result.Status != test.want || result.Instrumentation.Status != test.want || (runErr == nil) != (test.want == "PASS") {
				t.Fatalf("status=%s want=%s error=%v report=%s", result.Status, test.want, runErr, data)
			}
			if test.noMatch {
				want := "NOT_APPLICABLE"
				if test.incomplete {
					want = "BLOCKED"
				}
				checks := result.Instrumentation.Checks
				if !slices.ContainsFunc(checks, func(check organizationrules.CIInstrumentationCheck) bool {
					return check.RuleID == "R1" && check.Status == want
				}) {
					t.Fatalf("expected %s rule R1, got %+v", want, checks)
				}
			} else if test.unresolvedRoute {
				failed, blocked := false, false
				for _, check := range result.Instrumentation.Checks {
					failed = failed || check.Status == "FAIL"
					blocked = blocked || check.Status == "BLOCKED"
				}
				if !failed || !blocked {
					t.Fatalf("known failure and unresolved route must both be visible: %+v", result.Instrumentation.Checks)
				}
			} else if test.filtered {
				checks := result.Instrumentation.Checks
				if len(checks) != 1 || checks[0].Target.ID != "post-order" || checks[0].Case != "conflict_response" {
					t.Fatalf("CI did not preserve the planned route and case: %+v", checks)
				}
			}
			if test.mode == "agent" {
				want := "COMPLETE"
				if test.agentFails {
					want = "BLOCKED"
				}
				if result.SourceAssessment == nil || result.SourceAssessment.Status != want {
					t.Fatalf("Agent mode must report the outcome of its fresh assessment: %s", data)
				}
			} else if result.SourceAssessment != nil || len(result.Skills) != 0 {
				t.Fatalf("Basic mode must not run a source assessment: %s", data)
			}
			if !test.unresolvedRoute && result.Runtime.Status != test.wantRuntime {
				t.Fatalf("runtime=%s want=%s report=%s", result.Runtime.Status, test.wantRuntime, data)
			}
			if test.ignored && !strings.Contains(string(data), "Source citation is outside the files covered by codeHash") {
				t.Fatalf("ignored source citation was not reported: %s", data)
			}
			if test.runtimeIncomplete && !strings.Contains(result.Runtime.Reason, "does not match all required") {
				t.Fatalf("missing runtime coverage was not reported: %s", data)
			}
		})
	}
}

func TestCIAuditAgentCanPassInstrumentationWithoutTestInputs(t *testing.T) {
	for _, complete := range []bool{true, false} {
		t.Run(map[bool]string{true: "complete", false: "partial with known gap"}[complete], func(t *testing.T) {
			testCIAuditAgentInstrumentation(t, complete)
		})
	}
}

func testCIAuditAgentInstrumentation(t *testing.T, complete bool) {
	t.Helper()
	candidate, protected, revision := basicCIFixture(t)
	if complete {
		if err := os.Remove(filepath.Join(candidate, ".observe", "otel-audit.json")); err != nil {
			t.Fatal(err)
		}
	}
	code, _, err := organizationrules.CodeIdentity(context.Background(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(protected, "rules.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := organizationrules.Validate(raw)
	if err != nil {
		t.Fatal(err)
	}
	citation := organizationrules.GuidanceEvidence{Path: "app.go", Line: 1, Quote: "package main"}
	bindings := organizationrules.Bindings{Code: code, Rules: file.Hash, Commit: revision}
	inventory := organizationrules.Inventory{Complete: complete, CodeHash: code,
		Applications: []organizationrules.Target{{ID: "app", Service: "test", Code: []string{"app.go:1"}}},
		Routes:       []organizationrules.Target{{ID: "route", Service: "test", ServiceID: "app", Method: "GET", Route: "/", Code: []string{"app.go:1"}}},
	}
	review := organizationSourceReview{CodeHash: code, RulesHash: file.Hash}
	for index, check := range organizationrules.PlanSourceAudit(file, inventory, bindings).Checks {
		item := organizationSourceItem{RuleID: check.Rule.ID, Targets: []string{check.Target.ID}, Cases: []string{check.Case}, Status: "covered", Reason: "Instrumentation located in source", Evidence: []organizationrules.GuidanceEvidence{citation}}
		if !complete && index == 0 {
			item.Status, item.Gap, item.Fix, item.Location = "missing", "Instrumentation missing", "Wire the required telemetry", citation
		}
		review.Items = append(review.Items, item)
	}
	config := organizationrules.RuntimeConfig{CIMode: "agent", CIGate: "instrumentation", SkillCommand: ciAssessmentFixture(t, protected, inventory, review)}
	writeCIOrganizationJSON(t, filepath.Join(protected, "configuration.json"), config)
	// Keep the relative-path case portable when the checkout and temp directory
	// live on different Windows drives.
	t.Chdir(filepath.Dir(protected))
	relativePolicy := filepath.Base(protected)
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", candidate, "--protected-root", relativePolicy, "--revision", revision})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	runErr := command.Execute()
	if (runErr == nil) != complete {
		t.Fatalf("complete=%t error=%v", complete, runErr)
	}
	raw, err = os.ReadFile(filepath.Join(protected, "organization-rules-ci.json"))
	if err != nil {
		t.Fatal(err)
	}
	var result organizationrules.CIGateReport
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	want := "PASS"
	if !complete {
		want = "FAIL"
		checks := result.Instrumentation.Checks
		if !slices.ContainsFunc(checks, func(check organizationrules.CIInstrumentationCheck) bool { return check.Status == "FAIL" }) ||
			!slices.ContainsFunc(checks, func(check organizationrules.CIInstrumentationCheck) bool { return check.Status == "BLOCKED" }) {
			t.Fatalf("known failure and discovery blocker must both be visible: %s", raw)
		}
	}
	if result.SourceAssessment != nil && !filepath.IsAbs(result.SourceAssessment.Transcript) {
		t.Fatalf("the agent launches from the workspace and requires absolute paths: %s", raw)
	}
	if result.Status != want || result.Instrumentation.Status != want || result.Runtime.Status != "BLOCKED" || len(result.Skills) != 0 || result.SourceAssessment == nil || result.SourceAssessment.Status != "COMPLETE" || result.SourceAssessment.Name != "organization-source-assessment" {
		t.Fatal(string(raw))
	}
}

// Run the structured assessment adapter through the real child process path on all platforms.
func ciAssessmentFixture(t *testing.T, protected string, inventory organizationrules.Inventory, review organizationSourceReview) []string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	response := filepath.Join(protected, "assessment-fixture.json")
	writeCIOrganizationJSON(t, response, map[string]any{"report": "Source evidence for approved rules", "inventory": inventory, "sourceReview": review})
	return []string{executable, "-test.run=^TestCIAssessmentFixtureProcess$", "--", response}
}

func TestCIAssessmentFixtureProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" {
		return
	}
	var request organizationrules.CISkillRequest
	if err := json.NewDecoder(os.Stdin).Decode(&request); err != nil || request.SourceRulesHash == "" || request.CodeHash == "" || request.ReadToolsURL == "" {
		t.Fatalf("Expected current source and the read-only tools in the request: %+v (%v)", request, err)
	}
	if len(os.Args) == 5 && (request.RuntimeTargets == nil || !slices.ContainsFunc(request.RuntimeTargets.Routes, func(route organizationrules.CIRuntimeRouteHint) bool {
		return route.ID == os.Args[4]
	})) {
		t.Fatal("Expected the approved target ID in the fresh assessment request")
	}
	response, err := os.ReadFile(os.Args[3])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.Write(response); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

func TestCIRuntimeBudget(t *testing.T) {
	for _, test := range []struct {
		seconds int
		want    time.Duration
	}{
		{0, 2 * time.Minute},
		{1, time.Second},
		{360, 6 * time.Minute},
		{600, 10 * time.Minute},
		{-1, 0},
		{601, 0},
	} {
		got, err := ciRuntimeBudget(test.seconds)
		if got != test.want || (err != nil) != (test.want == 0) {
			t.Errorf("runtimeBudgetSeconds=%d: got %v (%v), want %v", test.seconds, got, err, test.want)
		}
	}
}

func TestCIRuntimeTargetHintsExposeIdentityOnly(t *testing.T) {
	protected := t.TempDir()
	inputs := organizationrules.TestInputs{
		Applications: map[string]organizationrules.ApplicationInput{
			"orders": {Service: "orders-service", Env: map[string]string{"PRIVATE_KEY": "env-value"}, Command: []string{"private-command"}},
		},
		Requests: []organizationrules.RequestInput{
			{Target: "orders-by-id", Method: "GET", Path: "/orders/42?filter=private-query", Headers: map[string]string{"Authorization": "private-header"}, Body: "private-body"},
			{Target: "orders-by-id", Method: "GET", Path: "/orders/42"},
		},
	}
	writeCIOrganizationJSON(t, filepath.Join(protected, "test-inputs.json"), inputs)
	raw, err := json.Marshal(ciRuntimeTargetHints(protected))
	const want = `{"applications":{"orders":"orders-service"},"routes":[{"id":"orders-by-id","method":"GET","path":"/orders/42"}]}`
	if err != nil || string(raw) != want {
		t.Fatalf("runtime target hints = %s (%v)", raw, err)
	}
}
