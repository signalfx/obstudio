package organizationrules

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesChildEnvironmentRemovesSelectedConnectionCredentials(t *testing.T) {
	project := t.TempDir()
	storeDir := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", storeDir)
	id := strings.Repeat("a", 32)
	metadata := Connection{ID: id, Name: "CI rules", Provider: "gitlab", ServerURL: "https://gitlab.example.test", CredentialType: "private-token", TokenEnv: "SELECTED_RULES_SECRET"}
	data, _ := json.Marshal(metadata)
	if err := os.WriteFile(filepath.Join(storeDir, id+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	policy := NewWorkspace(project)
	if err := policy.SetSource(SourceConfig{Mode: "remote", URL: "https://gitlab.example.test/org/policy/-/blob/main/rules.yaml", Connection: id}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SELECTED_RULES_SECRET", "selected_rules_secret", "OBSTUDIO_RULES_TOKEN", "CI_JOB_TOKEN", "RULES_READ_TOKEN", "OBSTUDIO_CONFLUENCE_TOKEN", "ATLASSIAN_CLIENT_SECRET"} {
		t.Setenv(name, "retrieval-only")
	}
	t.Setenv("UNRELATED_AGENT_SETTING", "preserved")
	environment := strings.Join(rulesChildEnvironment("", os.Environ()), "\n")
	for _, name := range []string{"SELECTED_RULES_SECRET=", "selected_rules_secret=", "OBSTUDIO_RULES_", "CI_JOB_TOKEN=", "RULES_READ_TOKEN=", "OBSTUDIO_CONFLUENCE_TOKEN=", "ATLASSIAN_CLIENT_SECRET="} {
		if strings.Contains(environment, name) {
			t.Fatalf("child environment contains %s", name)
		}
	}
	if !strings.Contains(environment, "UNRELATED_AGENT_SETTING=preserved") {
		t.Fatal("unrelated agent setting was removed")
	}
}

func TestCISkillAssessmentsPreserveRuntimeAndValidateSource(t *testing.T) {
	for _, name := range []string{"pass", "runtime_failure", "concern", "concern_runtime_blocked", "missing_rule", "invalid_citation", "human_approval"} {
		t.Run(name, func(t *testing.T) {
			project, b, items := guidanceFixture(t)
			file := &File{APIVersion: "obstudio.rules/v1alpha4", Hash: b.Rules, Rules: []Rule{{ID: "R1", Description: "Required resources", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes"}}}, Guidance: []Guidance{{ID: items[0].ID, Text: items[0].Text}}}
			if name == "human_approval" {
				file.Guidance[0].Review = "human"
			}
			plan := Plan(file, Inventory{Complete: true, CodeHash: b.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"app.py:1"}}}}, b)
			status := "PASS"
			if name == "runtime_failure" {
				status = "FAIL"
			}
			if name == "concern_runtime_blocked" {
				status = "BLOCKED"
			}
			plan.Checks[0].Attempts = []Attempt{{Status: status, Bindings: b, Capture: &Capture{Complete: true, RequestStarted: 123}}}
			reviews := []guidanceDecision{{ID: "R1", Status: "agent_reviewed", Reason: "Native capture and source checked", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}}, {ID: items[0].ID, Status: "agent_reviewed", Reason: "Logging source inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "logger.info(request.headers['Authorization'])"}}}}
			if name == "concern" || name == "concern_runtime_blocked" {
				reviews[1].Status = "concern"
			}
			if name == "missing_rule" {
				reviews = reviews[:1]
			}
			if name == "invalid_citation" {
				reviews[1].Evidence[0].Line = 999
			}
			data, _ := json.Marshal(map[string]any{"reviews": reviews})
			result := CheckRuntimeCISkills(context.Background(), project, b.Commit, file, &plan, "codex", data)
			expected := "REVIEWED"
			if name == "runtime_failure" || name == "concern" || name == "concern_runtime_blocked" {
				expected = "FAIL"
			}
			if name == "missing_rule" || name == "invalid_citation" || name == "human_approval" {
				expected = "BLOCKED"
			}
			if result.Status != expected || result.Runtime == nil {
				t.Fatalf("%s: %+v", name, result)
			}
			if name == "concern_runtime_blocked" && result.Runtime.Status != "BLOCKED" {
				t.Fatal("review result replaced unfinished runtime evidence")
			}
			if name == "concern" && result.Runtime.Status != "PASS" {
				t.Fatal("skill concern replaced runtime evidence")
			}
		})
	}
}

func TestCISkillCommandReceivesManifestAndRequiresArtifacts(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_TOKEN", "retrieval-only-test-token")
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "missing_report"}[fail], func(t *testing.T) {
			workspace := t.TempDir()
			report := filepath.Join(workspace, "otel-audit.md")
			script := filepath.Join(workspace, "agent")
			body := "#!/bin/sh\n[ -z \"${OBSTUDIO_RULES_TOKEN:-}\" ] || exit 90\ncat > \"$PWD/received.json\"\n"
			if !fail {
				body += "printf 'Audited source' > \"$PWD/otel-audit.md\"\n"
			}
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			r := CISkillRequest{APIVersion: "obstudio.ci-skill/v1", Skill: "otel-audit", SkillPath: "/installed/otel-audit/SKILL.md", Project: "/candidate", Report: report}
			result, err := RunCISkill(context.Background(), workspace, "command", []string{script}, r)
			if (err != nil) != fail {
				t.Fatal(result, err)
			}
			data, err := os.ReadFile(filepath.Join(workspace, "received.json"))
			if err != nil || !strings.Contains(string(data), "skillPath") {
				t.Fatal(string(data), err)
			}
			if _, err := os.Stat(result.Transcript); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCISkillRefusesExistingReport(t *testing.T) {
	workspace := t.TempDir()
	report := filepath.Join(workspace, "otel-audit.md")
	old := []byte("Report from an earlier run")
	if err := os.WriteFile(report, old, 0600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(workspace, "agent")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	request := CISkillRequest{Skill: "otel-audit", Project: "/candidate", Report: report}
	result, err := RunCISkill(context.Background(), workspace, "command", []string{script}, request)
	if err == nil || result.Status != "BLOCKED" {
		t.Fatal("an earlier report completed a new skill run", result, err)
	}
	data, err := os.ReadFile(report)
	if err != nil || string(data) != string(old) {
		t.Fatal("an earlier report was changed", err)
	}
}
