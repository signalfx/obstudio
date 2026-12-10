package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestCIInstrumentationGateIgnoresRuntimeOutcomeAndRejectsMissingSourceEvidence(t *testing.T) {
	for _, test := range []struct {
		name, sourceStatus, want, wantRuntime, mode string
		stale, ignored, runtimeIncomplete           bool
	}{
		{name: "agent mode uses submitted audit without an agent", sourceStatus: "covered", want: "PASS", wantRuntime: "BLOCKED", mode: "agent"},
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
			plan := organizationrules.PlanSourceAudit(file, inventory, bindings)
			review := organizationSourceReview{CodeHash: code, RulesHash: file.Hash}
			for index, check := range plan.Checks {
				item := organizationSourceItem{RuleID: check.Rule.ID, Targets: []string{check.Target.ID}, Cases: []string{check.Case}, Status: "covered", Reason: "Identified instrumentation in source", Evidence: []organizationrules.GuidanceEvidence{citation}}
				if index == 0 {
					item.Status, item.Gap, item.Fix, item.Location = test.sourceStatus, "Instrumentation missing", "Wire the required telemetry", citation
				}
				review.Items = append(review.Items, item)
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
			write(filepath.Join(candidate, ".observe", "otel-audit.json"), map[string]any{"inventory": inventory, "organization_rules": map[string]any{"sourceReview": review}})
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
			} else if test.wantRuntime != "PASS" {
				plan.Checks[0].Attempts = []organizationrules.Attempt{{Bindings: bindings, Status: "FAIL", Reason: "Observed telemetry was missing"}}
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
			if test.mode == "agent" {
				write(filepath.Join(protected, "configuration.json"), organizationrules.RuntimeConfig{
					CIMode: "agent", SkillCommand: []string{filepath.Join(protected, "must-not-run")},
				})
			}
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
			if result.Status != test.want || result.Instrumentation.Status != test.want || (runErr == nil) != (test.want == "PASS") {
				t.Fatalf("status=%s want=%s error=%v report=%s", result.Status, test.want, runErr, data)
			}
			if result.SourceAssessment != nil || len(result.Skills) != 0 {
				t.Fatalf("submitted evidence should not need an agent or skill: %s", data)
			}
			if result.Runtime.Status != test.wantRuntime {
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
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses the shell transport")
	}
	for _, complete := range []bool{true, false} {
		t.Run(map[bool]string{true: "complete", false: "partial with known gap"}[complete], func(t *testing.T) {
			testCIAuditAgentInstrumentation(t, complete)
		})
	}
}

func testCIAuditAgentInstrumentation(t *testing.T, complete bool) {
	t.Helper()
	candidate, protected, revision := basicCIFixture(t)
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
	reply, err := json.Marshal(map[string]any{"report": "Source evidence for approved rules", "inventory": inventory, "sourceReview": review})
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(protected, "audit-agent")
	if err := os.WriteFile(script, append(append([]byte("#!/bin/sh\ncat >/dev/null\ncat <<'REPORT'\n"), reply...), []byte("\nREPORT\n")...), 0700); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal(organizationrules.RuntimeConfig{CIMode: "agent", CIGate: "instrumentation", SkillCommand: []string{script}})
	if err := os.WriteFile(filepath.Join(protected, "configuration.json"), config, 0600); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativePolicy, err := filepath.Rel(cwd, protected)
	if err != nil {
		t.Fatal(err)
	}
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
