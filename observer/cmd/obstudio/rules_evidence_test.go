package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func basicCIFixture(t *testing.T) (string, string, string) {
	t.Helper()
	project := ciCandidate(t)
	protected := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "app.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "app.go"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "source"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = project
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	raw, err := os.ReadFile("../../internal/organizationrules/testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file, err := organizationrules.Validate(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protected, "rules.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protected, "configuration.json"), []byte(`{"ciMode":"basic"}`), 0600); err != nil {
		t.Fatal(err)
	}
	code, revision, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	bindings := organizationrules.Bindings{Code: code, Rules: file.Hash, Commit: revision}
	report := organizationrules.Verification{Status: "PASS", Bindings: bindings}
	for _, rule := range file.Rules {
		for _, testCase := range rule.Cases {
			report.Checks = append(report.Checks, organizationrules.RequiredCheck{Rule: rule, Case: testCase, Attempts: []organizationrules.Attempt{{Bindings: bindings, Status: "PASS"}}})
		}
	}
	data, _ := json.Marshal(map[string]any{"organization_rules": report})
	if err := os.Mkdir(filepath.Join(project, ".observe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, organizationrules.InstrumentationPath), data, 0600); err != nil {
		t.Fatal(err)
	}
	app := organizationrules.Target{ID: "app", Service: "orders", Code: []string{"app.go:1"}}
	route := organizationrules.Target{ID: "orders-get", ServiceID: app.ID, Service: app.Service, Method: "GET", Route: "/orders", Code: app.Code}
	inventory := organizationrules.Inventory{Complete: true, CodeHash: code, Applications: []organizationrules.Target{app}, Routes: []organizationrules.Target{route}}
	source := organizationSourceReview{CodeHash: code, RulesHash: file.Hash}
	for _, check := range organizationrules.PlanSourceAudit(file, inventory, bindings).Checks {
		source.Items = append(source.Items, organizationSourceItem{
			RuleID: check.Rule.ID, Cases: []string{check.Case}, Targets: []string{check.Target.ID},
			Status: "covered", Reason: "Fixture instrumentation",
			Evidence: []organizationrules.GuidanceEvidence{{Path: "app.go", Line: 1, Quote: "package main"}},
		})
	}
	writeCIOrganizationJSON(t, filepath.Join(project, ".observe", "otel-audit.json"), map[string]any{
		"inventory": inventory, "organization_rules": organizationAuditSection{SourceReview: &source},
	})
	return project, protected, revision
}

func TestCIBasicCommandNeedsNoAgentAuditAdapterOrApplicationRuntime(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	for _, mode := range []string{"basic", ""} {
		data, _ := json.Marshal(map[string]string{"ciMode": mode})
		if err := os.WriteFile(filepath.Join(protected, "configuration.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		command := newRulesCICmd()
		command.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision})
		command.SetOut(&bytes.Buffer{})
		if err := command.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(project, ".observe", "otel-audit.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".observe", "organization-rules-evidence.json"), []byte(`{"apiVersion":"obstudio.evidence/v1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil {
		t.Fatal("missing results passed")
	}
	raw, err := os.ReadFile(filepath.Join(protected, "organization-rules-ci.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"code": "instrumentation_evidence_invalid"`)) {
		t.Fatal(string(raw))
	}
	if _, err := os.Stat(filepath.Join(protected, "organization-rules-ci.md")); err != nil {
		t.Fatal(err)
	}
}

func TestCIBasicRejectsWrongRequestedCommitWithMatchingReports(t *testing.T) {
	project, protected, _ := basicCIFixture(t)
	for _, flag := range []string{"--commit", "--revision"} {
		command := newRulesCICmd()
		command.SetArgs([]string{"--candidate", project, "--protected-root", protected, flag, strings.Repeat("a", 40)})
		command.SetOut(&bytes.Buffer{})
		command.SetErr(&bytes.Buffer{})
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "candidate revision differs") {
			t.Fatalf("%s accepted matching reports for the wrong requested commit: %v", flag, err)
		}
	}
}

func TestCIRejectsRetiredModesAndRuntimeGate(t *testing.T) {
	for _, scenario := range []struct {
		name, config, want string
		args               []string
	}{
		{"configured runtime with reviewer", `{"ciMode":"runtime","reviewAgent":"codex"}`, "CI mode must be basic or agent", nil},
		{"runtime flag", `{"ciMode":"agent"}`, "CI mode must be basic or agent", []string{"--mode", "runtime"}},
		{"auto flag", `{"ciMode":"basic"}`, "CI mode must be basic or agent", []string{"--mode", "auto"}},
		{"configured runtime gate", `{"ciMode":"basic","ciGate":"runtime"}`, "CI gates on instrumentation", nil},
		{"runtime gate flag", `{"ciMode":"basic"}`, "CI gates on instrumentation", []string{"--gate", "runtime"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			project, protected, revision := basicCIFixture(t)
			if err := os.WriteFile(filepath.Join(protected, "configuration.json"), []byte(scenario.config), 0600); err != nil {
				t.Fatal(err)
			}
			command := newRulesCICmd()
			command.SetArgs(append([]string{"--candidate", project, "--protected-root", protected, "--revision", revision}, scenario.args...))
			command.SetOut(&bytes.Buffer{})
			command.SetErr(&bytes.Buffer{})
			if err := command.Execute(); err == nil || !strings.Contains(err.Error(), scenario.want) {
				t.Fatal(err)
			}
		})
	}
}

func TestCIBasicRejectsCandidateRulesAndUnknownMode(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	if err := os.MkdirAll(filepath.Join(project, ".obstudio"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ".obstudio/rules.yaml"), []byte("rules: []"), 0600); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(protected, "rules.yaml"))
	raw = append(raw, []byte("\n# Updated approved version\n")...)
	if err := os.WriteFile(filepath.Join(protected, "rules.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil {
		t.Fatal("candidate policy overrode changed approved rules")
	}
	report, _ := os.ReadFile(filepath.Join(protected, "organization-rules-ci.json"))
	if !bytes.Contains(report, []byte("instrumentation_evidence_invalid")) || !bytes.Contains(report, []byte("approved rules")) {
		t.Fatal(string(report))
	}
	command = newRulesCICmd()
	command.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision, "--mode", "skip"})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "CI mode") {
		t.Fatal(err)
	}
}

func TestCIBasicAcceptsCommittedPermissionChangeWithCurrentReports(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix executable permissions")
	}
	project, protected, previousRevision := basicCIFixture(t)
	if err := os.Chmod(filepath.Join(project, "app.go"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"update-index", "--chmod=+x", "app.go"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "permissions only"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = project
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	_, revision, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil || revision == previousRevision {
		t.Fatal("permission change did not create a new revision", err)
	}
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err != nil {
		t.Fatalf("unchanged contents invalidated submitted reports: %v", err)
	}
}
