package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCIRuntimeAndAgentResultsAreCombined(t *testing.T) {
	for _, scenario := range []string{"runtime_only", "reviewed", "runtime_failure", "review_concern", "review_concern_runtime_blocked", "agent_unavailable", "missing_decision", "missing_capture", "wrong_code", "wrong_commit", "wrong_rules", "guidance_without_agent"} {
		t.Run(scenario, func(t *testing.T) {
			project, bindings, items := guidanceFixture(t)
			file := &File{APIVersion: "obstudio.rules/v1alpha4", Hash: bindings.Rules, Rules: []Rule{{ID: "R1", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes", "signals": []string{"traces"}, "attributes": map[string]any{"service.name": map[string]any{"type": "string", "nonEmpty": true}}}}}}
			if scenario != "runtime_only" {
				file.Guidance = []Guidance{{ID: items[0].ID, Text: items[0].Text}}
			}
			plan := Plan(file, Inventory{Complete: true, CodeHash: bindings.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"app.py:1"}}}}, bindings)
			plan.Checks[0].Attempts = []Attempt{{Status: "PASS", Bindings: bindings, Capture: &Capture{Complete: true, RequestStarted: 123}}}
			if scenario == "runtime_failure" {
				plan.Checks[0].Attempts[0].Status = "FAIL"
				plan.Checks[0].Attempts[0].Reason = "Required telemetry is missing"
			}
			if scenario == "missing_capture" || scenario == "review_concern_runtime_blocked" {
				plan.Checks[0].Attempts[0].Capture = nil
			}
			if scenario == "wrong_code" {
				plan.Bindings.Code = "outdated"
			}
			if scenario == "wrong_commit" {
				plan.Bindings.Commit = "old-revision"
			}
			if scenario == "wrong_rules" {
				plan.Bindings.Rules = "old-rules"
			}
			calls := 0
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				calls++
				if !strings.Contains(prompt, `"runtime_evidence"`) || (scenario != "missing_capture" && scenario != "review_concern_runtime_blocked" && !strings.Contains(prompt, `"requestStarted":123`)) {
					t.Fatal("review did not receive this run's runtime summary")
				}
				if scenario == "agent_unavailable" {
					return nil, errors.New("agent_failed:auth")
				}
				status := "agent_reviewed"
				if scenario == "review_concern" || scenario == "review_concern_runtime_blocked" {
					status = "concern"
				}
				rows := []guidanceDecision{{ID: "R1", Status: "agent_reviewed", Reason: "Source and supplied runtime check inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}}, {ID: items[0].ID, Status: status, Reason: "Logging path inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "logger.info(request.headers['Authorization'])"}}}}
				if scenario == "missing_decision" {
					rows = rows[:1]
				}
				return json.Marshal(map[string]any{"reviews": rows})
			}
			agent := "codex"
			if scenario == "runtime_only" || scenario == "guidance_without_agent" {
				agent = ""
			}
			report := CheckRuntimeCI(context.Background(), project, bindings.Commit, file, &plan, agent, model)
			expected := "BLOCKED"
			if scenario == "runtime_only" {
				expected = "PASS"
			}
			if scenario == "reviewed" {
				expected = "REVIEWED"
			}
			if scenario == "runtime_failure" || scenario == "review_concern" || scenario == "review_concern_runtime_blocked" {
				expected = "FAIL"
			}
			if report.Status != expected || report.Runtime == nil || len(report.Runtime.Checks) != 1 || report.Bindings == nil {
				t.Fatalf("%s: %+v", scenario, report)
			}
			if scenario == "review_concern_runtime_blocked" && report.Runtime.Status != "BLOCKED" {
				t.Fatal("review result replaced unfinished runtime evidence")
			}
			if scenario == "runtime_failure" && report.Runtime.Status != "FAIL" {
				t.Fatal("agent review replaced runtime failure")
			}
			if scenario == "review_concern" || scenario == "agent_unavailable" {
				if report.Runtime.Status != "PASS" {
					t.Fatal("runtime results lost after review")
				}
			}
			if strings.HasPrefix(scenario, "wrong_") && calls != 0 {
				t.Fatal("review ran on mismatched inputs")
			}
			if scenario == "runtime_only" && calls != 0 {
				t.Fatal("LLM called without a configured reviewer")
			}
			if scenario == "missing_decision" && calls != 2 {
				t.Fatal("correction was not bounded", calls)
			}
		})
	}
}

func TestCIRuntimePreservesFinalInputBlocks(t *testing.T) {
	for _, consumer := range []string{"runtime", "skill"} {
		for _, written := range []bool{false, true} {
			t.Run(consumer+map[bool]string{false: "/typed_only", true: "/written"}[written], func(t *testing.T) {
				project, bindings, items := guidanceFixture(t)
				file := &File{APIVersion: "obstudio.rules/v1alpha5", Hash: bindings.Rules, Rules: []Rule{{ID: "R1", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes"}}}}
				if written {
					file.Guidance = []Guidance{{ID: items[0].ID, Text: items[0].Text}}
				}
				plan := Plan(file, Inventory{Complete: true, CodeHash: bindings.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"app.py:1"}}}}, bindings)
				plan.Checks[0].Attempts = []Attempt{{Status: "PASS", Bindings: bindings, Capture: &Capture{Complete: true, RequestStarted: 123}}}
				plan.Finish(bindings)
				// Native verification records this after final inputs become unreadable.
				reason := "final verification inputs could not be read: test inputs removed"
				plan.Status, plan.Reason = "BLOCKED", reason
				plan.ChecksStatus, plan.ChecksReason = "BLOCKED", reason
				var report CIGateReport
				if consumer == "runtime" {
					report = CheckRuntimeCI(context.Background(), project, bindings.Commit, file, &plan, "", nil)
				} else {
					rows := []guidanceDecision{{ID: "R1", Status: "agent_reviewed", Reason: "Source inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}}}
					if written {
						rows = append(rows, guidanceDecision{ID: items[0].ID, Status: "agent_reviewed", Reason: "Logging source inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "logger.info(request.headers['Authorization'])"}}})
					}
					output, _ := json.Marshal(map[string]any{"reviews": rows})
					report = CheckRuntimeCISkills(context.Background(), project, bindings.Commit, file, &plan, "codex", output)
				}
				if report.Status != "BLOCKED" || report.Runtime == nil || report.Runtime.Status != "BLOCKED" || plan.Status != "BLOCKED" || plan.ChecksReason != reason {
					t.Fatalf("final input failure was replaced: report=%+v verification=%+v", report, plan)
				}
				found := false
				for _, issue := range report.Issues {
					found = found || strings.Contains(issue.Message, reason)
				}
				if !found {
					t.Fatalf("missing final input failure: %+v", report.Issues)
				}
			})
		}
	}
}

func TestCIRuntimeWrittenRulesRequireCurrentEvidence(t *testing.T) {
	for _, scenario := range []string{"current", "stale_code", "stale_rules", "stale_inputs", "missing_evidence", "missing_rule", "owner_review"} {
		t.Run(scenario, func(t *testing.T) {
			root, bindings, items := guidanceFixture(t)
			file := &File{APIVersion: "obstudio.rules/v1alpha5", Hash: bindings.Rules, Rules: []Rule{{ID: "R1", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes"}}}, Guidance: []Guidance{{ID: items[0].ID, Text: items[0].Text}}}
			plan := Plan(file, Inventory{Complete: true, CodeHash: bindings.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"app.py:1"}}}}, bindings)
			plan.Checks[0].Attempts = []Attempt{{Status: "PASS", Bindings: bindings, Capture: &Capture{Complete: true, RequestStarted: 123}}}
			plan.Guidance[0].Status = "agent_reviewed"
			plan.Guidance[0].Bindings = bindings
			plan.Guidance[0].Evidence = []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}
			switch scenario {
			case "stale_code":
				plan.Guidance[0].Bindings.Code = "old"
			case "stale_rules":
				plan.Guidance[0].Bindings.Rules = "old"
			case "stale_inputs":
				plan.Guidance[0].Bindings.TestInputs = "old"
			case "missing_evidence":
				plan.Guidance[0].Evidence = nil
			case "missing_rule":
				plan.Guidance = nil
			case "owner_review":
				plan.Guidance[0].Review = "human"
			}
			report := CheckRuntimeCI(context.Background(), root, bindings.Commit, file, &plan, "", nil)
			want := "BLOCKED"
			if scenario == "current" {
				want = "PASS"
			}
			if report.Status != want {
				t.Fatalf("%s: %+v", scenario, report)
			}
		})
	}
}

func TestCIRuntimeFailureSurvivesOtherBlockedChecks(t *testing.T) {
	for _, failIndex := range []int{0, 1} {
		root, bindings, _ := guidanceFixture(t)
		file := &File{APIVersion: "obstudio.rules/v1alpha5", Hash: bindings.Rules, Rules: []Rule{{ID: "R1", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes"}}}}
		plan := Plan(file, Inventory{Complete: true, CodeHash: bindings.Code, Applications: []Target{{ID: "one", Service: "orders", Code: []string{"app.py:1"}}, {ID: "two", Service: "orders", Code: []string{"app.py:1"}}}}, bindings)
		for i := range plan.Checks {
			status := "BLOCKED"
			if i == failIndex {
				status = "FAIL"
			}
			plan.Checks[i].Attempts = []Attempt{{Status: status, Bindings: bindings, Capture: &Capture{Complete: true, RequestStarted: 123}}}
		}
		report := CheckRuntimeCI(context.Background(), root, bindings.Commit, file, &plan, "", nil)
		if report.Status != "FAIL" || report.Runtime == nil || report.Runtime.Status != "FAIL" {
			t.Fatalf("failure was hidden by blocked check: %+v", report)
		}
	}
}
