package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func TestCIAuditSkillCreatesFreshInventoryAndRejectsGaps(t *testing.T) {
	for _, scenario := range []string{"complete", "stale", "incomplete", "failed", "modified_source", "missing_report"} {
		t.Run(scenario, func(t *testing.T) {
			project, protected, revision := basicCIFixture(t)
			code, _, err := organizationrules.CodeIdentity(context.Background(), project)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "stale" {
				code = "outdated"
			}
			inventory := map[string]any{"inventory": map[string]any{"complete": scenario != "incomplete", "codeHash": code, "applications": []any{map[string]any{"id": "app", "service": "orders", "code": []string{"app.go:1"}}}}}
			raw, _ := json.Marshal(inventory)
			t.Setenv("CI_TEST_AUDIT", string(raw))
			script := filepath.Join(t.TempDir(), "agent")
			body := "#!/bin/sh\nrequest=$(cat)\naudit=$(printf '%s' \"$request\" | jq -r .audit)\nreport=$(printf '%s' \"$request\" | jq -r .report)\nprintf '%s' \"$CI_TEST_AUDIT\" > \"$audit\"\nprintf 'Source inspected' > \"$report\"\n"
			if scenario == "failed" {
				body = "#!/bin/sh\nexit 1\n"
			}
			if scenario == "missing_report" {
				body = strings.Replace(body, "printf 'Source inspected' > \"$report\"\n", "", 1)
			}
			if scenario == "modified_source" {
				body += "project=$(printf '%s' \"$request\" | jq -r .project)\nprintf 'package changed\\n' > \"$project/app.go\"\n"
			}
			if err = os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			// Earlier outputs must not stand in for this invocation's artifacts.
			if err = os.WriteFile(filepath.Join(protected, "otel-audit.md"), []byte("Old report"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(protected, "audit.json"), []byte(`{"inventory":{"complete":true,"codeHash":"old"}}`), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			cmd.SetOut(&bytes.Buffer{})
			workspace, runs, err := runAuditCISkill(cmd, project, protected, revision, organizationrules.RuntimeConfig{ReviewAgent: "command", SkillCommand: []string{script}})
			if (err == nil) != (scenario == "complete") {
				t.Fatal(scenario, err)
			}
			if scenario == "modified_source" && !strings.Contains(err.Error(), "working tree differs") {
				t.Fatal("candidate edits did not fail the clean-source check", err)
			}
			if len(runs) != 1 {
				t.Fatal(runs)
			}
			if _, readErr := os.Stat(filepath.Join(workspace, "skills", "otel-audit", "SKILL.md")); readErr != nil {
				t.Fatal(readErr)
			}
		})
	}
}

func TestCIRuntimeWithAgentRequiresSkillInputsInsteadOfPreparedAudit(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	if err := os.WriteFile(filepath.Join(protected, "configuration.json"), []byte(`{"ciMode":"runtime","reviewAgent":"codex","isolation":"process"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protected, "test-inputs.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := newRulesCICmd()
	cmd.SetArgs([]string{"--candidate", project, "--protected-root", protected, "--revision", revision})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "container isolation") {
		t.Fatalf("configured agent did not select skill execution: %v", err)
	}
}

func TestCISkillsRejectOldPromptOnlyCommand(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, _, err := runAuditCISkill(cmd, t.TempDir(), t.TempDir(), "revision", organizationrules.RuntimeConfig{ReviewAgent: "command", ReviewCommand: []string{"/old/reviewer"}})
	if err == nil || !strings.Contains(err.Error(), "skillCommand") {
		t.Fatal(err)
	}
}

func TestCIVerifySkillCannotReuseEarlierAssessments(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	workspace, err := prepareCISkills(protected)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"otel-verify.md", "skill-assessments.json"} {
		if err := os.WriteFile(filepath.Join(protected, name), []byte("Earlier output"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(t.TempDir(), "agent")
	body := "#!/bin/sh\nreport=$(cat | jq -r .report)\nprintf 'Current report' > \"$report\"\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	_, assessments, err := runVerifyCISkill(context.Background(), workspace, project, protected, revision, organizationrules.RuntimeConfig{ReviewAgent: "command", SkillCommand: []string{script}})
	if err == nil || !strings.Contains(err.Error(), "did not write rule assessments") || len(assessments) != 0 {
		t.Fatal("verification reused an earlier assessment", string(assessments), err)
	}
	data, err := os.ReadFile(filepath.Join(protected, "otel-verify.md"))
	if err != nil || string(data) != "Current report" {
		t.Fatal("the current skill report was not written", err)
	}
}
