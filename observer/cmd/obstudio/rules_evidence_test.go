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
	bindings := organizationrules.Bindings{Code: code, Rules: file.Hash}
	report := organizationrules.Verification{Status: "PASS", Bindings: bindings}
	for _, rule := range file.Rules {
		report.Checks = append(report.Checks, organizationrules.RequiredCheck{Rule: rule, Attempts: []organizationrules.Attempt{{Bindings: bindings, Status: "PASS"}}})
	}
	data, _ := json.Marshal(map[string]any{"organization_rules": report})
	if err := os.Mkdir(filepath.Join(project, ".observe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, organizationrules.InstrumentationPath), data, 0600); err != nil {
		t.Fatal(err)
	}
	command := newRulesEvidenceCmd()
	command.SetArgs([]string{"create", "--project", project, "--rules", filepath.Join(protected, "rules.yaml")})
	command.SetOut(&bytes.Buffer{})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	return project, protected, revision
}

func TestCIBasicCommandNeedsNoAgentAuditAdapterOrApplicationRuntime(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	for _, mode := range []string{"basic", "auto"} {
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
	if err := os.Remove(filepath.Join(project, organizationrules.EvidencePath)); err != nil {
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
	if !bytes.Contains(raw, []byte(`"code": "evidence_missing"`)) {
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

func TestCIAutoConfiguredAgentDoesNotFallBackToBasic(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	if err := os.WriteFile(filepath.Join(protected, "configuration.json"), []byte(`{"ciMode":"auto","reviewAgent":"unavailable-agent"}`), 0600); err != nil {
		t.Fatal(err)
	}
	command := newRulesCICmd()
	command.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil {
		t.Fatal("unavailable configured reviewer accepted")
	}
	// A configured reviewer selects runtime CI. Missing runtime inputs must
	// block before submitted evidence can be accepted as a substitute.
	command = newRulesCICmd()
	command.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision})
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "test-inputs.json") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(protected, "organization-rules-ci.json")); !os.IsNotExist(err) {
		t.Fatal("submitted evidence bypassed runtime requirements", err)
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
	if !bytes.Contains(report, []byte("rules_mismatch")) {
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
