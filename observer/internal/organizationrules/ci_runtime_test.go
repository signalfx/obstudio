package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCIRuntimeAndAgentResultsAreCombined(t *testing.T) {
	for _, scenario := range []string{"runtime_only", "reviewed", "runtime_failure", "review_concern", "agent_unavailable", "missing_decision", "missing_capture", "wrong_code", "wrong_commit", "wrong_rules", "guidance_without_agent"} {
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
			if scenario == "missing_capture" {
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
				if !strings.Contains(prompt, `"runtime_evidence"`) || (scenario != "missing_capture" && !strings.Contains(prompt, `"requestStarted":123`)) {
					t.Fatal("review did not receive this run's runtime summary")
				}
				if scenario == "agent_unavailable" {
					return nil, errors.New("agent_failed:auth")
				}
				status := "agent_reviewed"
				if scenario == "review_concern" {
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
			if scenario == "runtime_failure" || scenario == "review_concern" {
				expected = "FAIL"
			}
			if report.Status != expected || report.Runtime == nil || len(report.Runtime.Checks) != 1 || report.Bindings == nil {
				t.Fatalf("%s: %+v", scenario, report)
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
