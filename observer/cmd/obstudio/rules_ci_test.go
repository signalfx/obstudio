package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestProtectedCIRejectsCandidatePolicyAndVerifierWeakening(t *testing.T) {
	candidate := ciCandidate(t)
	protected := t.TempDir()
	for _, name := range []string{"rules.yaml", "audit.json", "test-inputs.json", "configuration.json"} {
		if err := os.WriteFile(filepath.Join(protected, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	required := []string{"rules.yaml", "audit.json", "test-inputs.json", "configuration.json"}
	if err := validateCIPaths(candidate, protected, required); err != nil {
		t.Fatal(err)
	}
	if err := validateCIPaths(candidate, filepath.Join(candidate, ".obstudio"), required); err == nil {
		t.Fatal("candidate controls its required policy")
	}
	_ = os.Remove(filepath.Join(protected, "rules.yaml"))
	if err := validateCIPaths(candidate, protected, required); err == nil {
		t.Fatal("missing rules accepted")
	}
	outside := filepath.Join(t.TempDir(), "rules.yaml")
	_ = os.WriteFile(outside, []byte("{}"), 0600)
	_ = os.Symlink(outside, filepath.Join(protected, "rules.yaml"))
	if err := validateCIPaths(candidate, protected, required); err == nil {
		t.Fatal("rules symlink escaped protected root")
	}
	_ = os.Remove(filepath.Join(protected, "rules.yaml"))
	_ = os.WriteFile(filepath.Join(protected, "rules.yaml"), []byte("{}"), 0600)
	_, commit, err := organizationrules.CodeIdentity(context.Background(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, "--commit", commit, "--mode", "runtime"})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "container isolation") {
		t.Fatalf("weakened config accepted: %v", err)
	}
}

func TestCIRevisionFlagPreservesGitCommitValidation(t *testing.T) {
	candidate := ciCandidate(t)
	protected := t.TempDir()
	for _, name := range []string{"rules.yaml", "audit.json", "test-inputs.json"} {
		if err := os.WriteFile(filepath.Join(protected, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(protected, "configuration.json"), []byte(`{"isolation":"process"}`), 0600); err != nil {
		t.Fatal(err)
	}
	_, commit, err := organizationrules.CodeIdentity(context.Background(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--commit", "--revision"} {
		command := newRulesCICmd()
		command.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, flag, commit, "--mode", "runtime"})
		command.SetOut(&bytes.Buffer{})
		command.SetErr(&bytes.Buffer{})
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "container isolation") {
			t.Fatalf("%s did not reach the same protected execution checks: %v", flag, err)
		}
	}
	command := newRulesCICmd()
	command.SetArgs([]string{"--commit", commit, "--revision", commit})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "either") {
		t.Fatalf("ambiguous revision flags accepted: %v", err)
	}
}

type exportedCISource struct{ checked bool }

func (*exportedCISource) Revision(context.Context, string) (string, error) {
	return "change/4123", nil
}
func (*exportedCISource) Files(context.Context, string) ([]string, error) {
	return []string{"source.go"}, nil
}
func (*exportedCISource) ValidateRevision(revision string) error {
	if revision != "change/4123" {
		return errors.New("export revision mismatch")
	}
	return nil
}
func (s *exportedCISource) RequireClean(context.Context, string) error {
	s.checked = true
	return nil
}

func TestCIUsesTrustedSourceAdapterForOpaqueRevision(t *testing.T) {
	candidate, protected := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(candidate, "source.go"), []byte("package application\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rules.yaml", "audit.json", "test-inputs.json", "configuration.json"} {
		if err := os.WriteFile(filepath.Join(protected, name), []byte(`{"isolation":"process"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	adapter := &exportedCISource{}
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, "--revision", "change/4123", "--mode", "runtime"})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	err := command.ExecuteContext(organizationrules.WithSourceAdapter(context.Background(), adapter))
	if err == nil || !strings.Contains(err.Error(), "container isolation") || !adapter.checked {
		t.Fatalf("opaque revision did not use the configured source adapter: %v; clean check=%v", err, adapter.checked)
	}
}

func TestVerifierIgnoresForgedPassAndBlocksStaleAudit(t *testing.T) {
	project := ciCandidate(t)
	_ = os.Mkdir(filepath.Join(project, ".obstudio"), 0700)
	_ = os.Mkdir(filepath.Join(project, ".observe"), 0700)
	rules, err := os.ReadFile("../../internal/organizationrules/testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(project, organizationrules.ProjectPath), rules, 0600)
	code, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	inventory := organizationrules.Inventory{Complete: true, CodeHash: code, Applications: []organizationrules.Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}}, Routes: []organizationrules.Target{{ID: "route", Service: "orders", ServiceID: "app", Method: "GET", Route: "/orders", Code: []string{"main.go:2"}}}}
	audit, _ := json.Marshal(map[string]any{"inventory": inventory})
	_ = os.WriteFile(filepath.Join(project, ".observe/otel-audit.json"), audit, 0600)
	inputs := filepath.Join(t.TempDir(), "inputs.json")
	configuration := filepath.Join(t.TempDir(), "config.json")
	_ = os.WriteFile(inputs, []byte(`{"applications":{},"requests":[]}`), 0600)
	_ = os.WriteFile(configuration, []byte(`{"sampling":"always_on","timeoutSeconds":1,"isolation":"process"}`), 0600)
	output := filepath.Join(project, ".observe/otel-verify.json")
	_ = os.WriteFile(output, []byte(`{"organization_rules":{"status":"PASS","checks":[]},"user_notes":"preserve"}`), 0600)
	command := newRulesExecutionCommands()[0]
	command.SetArgs([]string{"--project", project, "--test-inputs", inputs, "--configuration", configuration})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil {
		t.Fatal("forged pass reused")
	}
	raw, _ := os.ReadFile(output)
	var report struct {
		Organization organizationrules.Verification `json:"organization_rules"`
		Notes        string                         `json:"user_notes"`
	}
	_ = json.Unmarshal(raw, &report)
	if report.Organization.Status != "BLOCKED" || len(report.Organization.Checks) != 4 || report.Notes != "preserve" {
		t.Fatalf("%s", raw)
	}
	for _, check := range report.Organization.Checks {
		if len(check.Attempts) != 1 || check.Attempts[0].Status != "BLOCKED" || !strings.Contains(check.Attempts[0].Reason, "inputs unavailable") {
			t.Fatalf("%+v", check)
		}
	}
	_ = os.WriteFile(filepath.Join(project, "main.go"), []byte("changed source"), 0600)
	command = newRulesExecutionCommands()[0]
	command.SetArgs([]string{"--project", project, "--test-inputs", inputs, "--configuration", configuration})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil {
		t.Fatal("stale audit passed")
	}
	raw, _ = os.ReadFile(output)
	if !bytes.Contains(raw, []byte("audit inventory describes different code")) {
		t.Fatalf("%s", raw)
	}
}

func TestOrganizationVerificationIgnoresUnrelatedStudioFindings(t *testing.T) {
	project := ciCandidate(t)
	for destination, source := range map[string]string{
		"main.go": "../../internal/organizationrules/testdata/rawapp/main.go",
		"go.mod":  "../../go.mod",
		"go.sum":  "../../go.sum",
	} {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(project, destination), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	code, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	policy := t.TempDir()
	inventory := organizationrules.Inventory{Complete: true, CodeHash: code,
		Applications: []organizationrules.Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}},
		Routes:       []organizationrules.Target{{ID: "route", Service: "orders", ServiceID: "app", Method: "GET", Route: "/orders", Code: []string{"main.go:1"}}},
	}
	audit := map[string]any{"inventory": inventory, "status": "FAIL", "findings": []any{
		map[string]any{"id": "STUDIO-DEFAULT-METRIC", "status": "FAIL", "gap": "Default metric requirement is unsatisfied"},
	}}
	inputs := organizationrules.TestInputs{Applications: map[string]organizationrules.ApplicationInput{
		"app": {GoPackage: ".", Env: map[string]string{"BROKEN": "metric"}, ShutdownPath: "/shutdown"},
	}}
	for _, target := range []string{"app", "route"} {
		inputs.Requests = append(inputs.Requests,
			organizationrules.RequestInput{Target: target, Case: "success", Method: "GET", Path: "/orders", ExpectedStatus: 200},
			organizationrules.RequestInput{Target: target, Case: "server_error", Method: "GET", Path: "/orders?error=1", ExpectedStatus: 500})
	}
	for name, value := range map[string]any{
		"audit.json": audit, "test-inputs.json": inputs,
		"configuration.json": organizationrules.RuntimeConfig{Isolation: "process", Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(policy, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	allRules, err := os.ReadFile("../../internal/organizationrules/testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	resourceOnly := strings.Split(string(allRules), "  - id: HTTP-SPAN")[0]
	for _, scenario := range []struct {
		name, rules, status string
		checks              int
	}{
		{"resource_only", resourceOnly, "PASS", 1},
		{"metric_required_by_organization", string(allRules), "FAIL", 4},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(policy, "rules.yaml"), []byte(scenario.rules), 0600); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(t.TempDir(), "otel-verify.json")
			command := newRulesExecutionCommands()[0]
			command.SetArgs([]string{"--project", project, "--rules", filepath.Join(policy, "rules.yaml"), "--audit", filepath.Join(policy, "audit.json"), "--test-inputs", filepath.Join(policy, "test-inputs.json"), "--configuration", filepath.Join(policy, "configuration.json"), "--output", output, "--instrumentation-output", filepath.Join(policy, "otel-instrumentation.json")})
			command.SetOut(&bytes.Buffer{})
			command.SetErr(&bytes.Buffer{})
			err := command.Execute()
			if (err == nil) != (scenario.status == "PASS") {
				t.Fatalf("unexpected command result: %v", err)
			}
			data, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Organization organizationrules.Verification `json:"organization_rules"`
			}
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if report.Organization.Status != scenario.status || len(report.Organization.Checks) != scenario.checks || bytes.Contains(data, []byte("STUDIO-DEFAULT-METRIC")) {
				t.Fatalf("organization scope changed: %s", data)
			}
		})
	}
}

func TestReportOnlyCIConfluenceDoesNotStartConversion(t *testing.T) {
	candidate := ciCandidate(t)
	protected := t.TempDir()
	_ = os.WriteFile(filepath.Join(protected, "configuration.json"), []byte(`{}`), 0600)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"123","title":"Rules","version":{"number":1},"body":{"storage":{"value":"<p>Require spans</p>"}}}`))
	}))
	defer server.Close()
	workspace := organizationrules.NewWorkspace(protected)
	if err := workspace.SetSource(organizationrules.SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	_, revision, err := organizationrules.CodeIdentity(context.Background(), candidate)
	if err != nil {
		t.Fatal(err)
	}
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, "--commit", revision, "--mode", "basic"})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err = command.Execute(); err == nil || !strings.Contains(err.Error(), "LLM is disabled") {
		t.Fatal("report-only CI failed to guard conversion", err)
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

func TestCIRetainsFinalInputFailureAfterAgentRestoresFile(t *testing.T) {
	project, protected := ciCandidate(t), t.TempDir()
	for destination, source := range map[string]string{"main.go": "../../internal/organizationrules/testdata/rawapp/main.go", "go.mod": "../../go.mod", "go.sum": "../../go.sum"} {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if destination == "main.go" {
			data = bytes.Replace(data, []byte("_ = server.Close()"), []byte("_ = os.Remove(os.Getenv(\"REMOVE_INPUTS\"))\n\t\t\t_ = server.Close()"), 1)
		}
		if err := os.WriteFile(filepath.Join(project, destination), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "runtime fixture"}} {
		command := exec.Command("git", args...)
		command.Dir = project
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatal(err, string(output))
		}
	}
	code, revision, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	inputPath := filepath.Join(protected, "test-inputs.json")
	inputs := organizationrules.TestInputs{Applications: map[string]organizationrules.ApplicationInput{"app": {GoPackage: ".", ShutdownPath: "/shutdown", Env: map[string]string{"REMOVE_INPUTS": inputPath}}}, Requests: []organizationrules.RequestInput{{Target: "app", Case: "success", Method: "GET", Path: "/orders", ExpectedStatus: 200}}}
	config := organizationrules.RuntimeConfig{Isolation: "process", Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}
	for name, value := range map[string]any{"test-inputs.json": inputs, "inputs-backup.json": inputs, "configuration.json": config} {
		data, _ := json.Marshal(value)
		if err := os.WriteFile(filepath.Join(protected, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	rules := "apiVersion: obstudio.rules/v1alpha5\nscope: organization\nrules:\n  - id: R1\n    description: Identify the application on traces\n    appliesTo: all_applications\n    cases: [success]\n    check:\n      type: resource.attributes\n      signals: [traces]\n      attributes:\n        service.name: {type: string, equals: orders}\n"
	if err := os.WriteFile(filepath.Join(protected, "rules.yaml"), []byte(rules), 0600); err != nil {
		t.Fatal(err)
	}
	audit, _ := json.Marshal(map[string]any{"inventory": organizationrules.Inventory{Complete: true, CodeHash: code, Applications: []organizationrules.Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}}}})
	t.Setenv("CI_TEST_AUDIT", string(audit))
	script := filepath.Join(t.TempDir(), "agent")
	body := "#!/bin/sh\nrequest=$(cat)\nreport=$(printf '%s' \"$request\" | jq -r .report)\naudit=$(printf '%s' \"$request\" | jq -r .audit)\nif [ \"$(printf '%s' \"$request\" | jq -r .skill)\" = otel-audit ]; then\n  printf '%s' \"$CI_TEST_AUDIT\" > \"$audit\"\nelse\n  inputs=$(printf '%s' \"$request\" | jq -r .testInputs)\n  cp \"$(dirname \"$inputs\")/inputs-backup.json\" \"$inputs\"\n  assessments=$(printf '%s' \"$request\" | jq -r .assessments)\n  printf '%s' '{\"reviews\":[{\"id\":\"R1\",\"status\":\"agent_reviewed\",\"reason\":\"Source inspected\",\"evidence\":[{\"path\":\"main.go\",\"line\":1,\"quote\":\"package main\"}]}]}' > \"$assessments\"\nfi\nprintf 'Current skill output' > \"$report\"\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	config.SkillCommand = []string{script}
	cmd := newRulesCICmd()
	cmd.SetContext(context.Background())
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	// Exercise report composition with an actual local verifier and a controlled
	// skill subprocess. Public required CI separately enforces container mode.
	if err := runRuntimeRulesCI(cmd, project, protected, revision, "agent", config); err == nil {
		t.Fatal("CI accepted a run whose final inputs disappeared")
	} else {
		t.Log("CI result:", err)
	}
	for _, name := range []string{"otel-verify.json", "otel-instrumentation.json"} {
		data, err := os.ReadFile(filepath.Join(protected, name))
		if err != nil {
			t.Fatal(err)
		}
		var document struct {
			Report organizationrules.Verification `json:"organization_rules"`
		}
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
		if document.Report.Status != "BLOCKED" || name == "otel-verify.json" && document.Report.ChecksStatus != "BLOCKED" {
			t.Fatal("saving CI results erased the native input failure", name, document.Report.Status, document.Report.ChecksStatus)
		}
		if !bytes.Contains(data, []byte("final verification inputs could not be read")) {
			t.Fatal("report lost the input failure reason", name)
		}
	}
}
