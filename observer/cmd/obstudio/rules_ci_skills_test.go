//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func TestCIAuditSkillCreatesFreshInventoryAndRejectsGaps(t *testing.T) {
	for _, scenario := range []string{"complete", "stale", "incomplete", "failed", "modified_source", "missing_report"} {
		t.Run(scenario, func(t *testing.T) {
			project, protected, revision := basicCIFixture(t)
			for _, name := range []string{"test-inputs.json"} {
				if err := os.WriteFile(filepath.Join(protected, name), []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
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
			body := "#!/bin/sh\nrequest=$(cat)\nprintf '%s' \"$CI_TEST_AUDIT\" | jq -c '{report:\"Source inspected\",inventory:.inventory}'\n"
			if scenario == "failed" {
				body = "#!/bin/sh\nexit 1\n"
			}
			if scenario == "missing_report" {
				body = strings.Replace(body, "report:\"Source inspected\"", "report:\"\"", 1)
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
			workspace, runs, err := runAuditCISkill(cmd, project, protected, revision, organizationrules.RuntimeConfig{ReviewAgent: "command", SkillCommand: []string{script}}, "")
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
	_, _, err := runAuditCISkill(cmd, t.TempDir(), t.TempDir(), "revision", organizationrules.RuntimeConfig{ReviewAgent: "command", ReviewCommand: []string{"/old/reviewer"}}, "")
	if err == nil || !strings.Contains(err.Error(), "skillCommand") {
		t.Fatal(err)
	}
}

func TestCIVerifySkillCannotReuseEarlierAssessments(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	for _, name := range []string{"test-inputs.json", "audit.json", "otel-verify.json"} {
		if err := os.WriteFile(filepath.Join(protected, name), []byte(`{}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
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
	body := "#!/bin/sh\ncat > /dev/null\nprintf '%s' '{\"report\":\"Current report\"}'\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	_, assessments, err := runVerifyCISkill(context.Background(), workspace, project, protected, revision, organizationrules.RuntimeConfig{ReviewAgent: "command", SkillCommand: []string{script}})
	if err == nil || !strings.Contains(err.Error(), "must return rule assessments") || len(assessments) != 0 {
		t.Fatal("verification reused an earlier assessment", string(assessments), err)
	}
	if _, err := os.Stat(filepath.Join(protected, "otel-verify.md")); !os.IsNotExist(err) {
		t.Fatal("invalid response published a report", err)
	}
}

func TestCISkillsCanRetryWithExistingOutputs(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	for _, name := range []string{"test-inputs.json"} {
		if err := os.WriteFile(filepath.Join(protected, name), []byte(`{}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(protected, "test-inputs.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	code, _, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	content, _ := json.Marshal(map[string]any{"inventory": organizationrules.Inventory{Complete: true, CodeHash: code}})
	t.Setenv("CI_TEST_AUDIT", string(content))
	script := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nrequest=$(cat)\nprintf '%s' \"$CI_TEST_AUDIT\" | jq -c '{report:\"Current audit\",inventory:.inventory}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	first := ""
	for attempt := 0; attempt < 2; attempt++ {
		workspace, _, err := runAuditCISkill(cmd, project, protected, revision, organizationrules.RuntimeConfig{SkillCommand: []string{script}}, "")
		if err != nil {
			t.Fatal("a later invocation could not start", attempt, err)
		}
		if attempt == 0 {
			first = workspace
		} else if workspace == first {
			t.Fatal("retry reused the earlier transcript workspace")
		}
		if _, err := os.Stat(filepath.Join(first, "otel-audit-agent.jsonl")); err != nil {
			t.Fatal("retry lost the earlier transcript", err)
		}
	}
}

func TestCISkillManifestPathsSurviveWorkingDirectoryChange(t *testing.T) {
	root := t.TempDir()
	project, protected := filepath.Join(root, "candidate"), filepath.Join(root, "control")
	for _, path := range []string{project, protected} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	for _, name := range []string{"rules.yaml", "audit.json", "test-inputs.json", "configuration.json"} {
		if err := os.WriteFile(filepath.Join(protected, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sourceCommandGit(t, project, "init", "-q")
	sourceCommandGit(t, project, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "fixture")
	workspace, err := prepareCISkills("control")
	if err != nil {
		t.Fatal(err)
	}
	request, err := ciSkillRequest(workspace, "candidate", "control", "revision", "otel-audit")
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"skill": request.SkillPath, "project": request.Project, "rules": request.Rules, "audit": request.Audit, "inputs": request.TestInputs, "configuration": request.Configuration, "report": request.Report} {
		if !filepath.IsAbs(path) {
			t.Errorf("%s path changes meaning inside the skill process: %s", name, path)
		}
	}
	script := filepath.Join(root, "agent")
	body := "#!/bin/sh\nrequest=$(cat)\nfor field in skillPath project rules testInputs configuration; do\n  path=$(printf '%s' \"$request\" | jq -r .$field)\n  test -e \"$path\" || exit 91\ndone\nprintf '%s' \"$request\" | jq -c '{report:\"Read inputs from the skill directory\",inventory:{complete:false,codeHash:.codeHash,applications:[],routes:[]}}'\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(request.Audit); err != nil {
		t.Fatal(err)
	}
	if result, err := organizationrules.RunCISkill(context.Background(), workspace, "command", []string{script}, request); err != nil || result.Status != "COMPLETE" {
		t.Fatal("skill subprocess could not use the manifest from its own directory", result, err)
	}
}

func TestCISkillsBundleDefinesTheRequestAndAssessmentContract(t *testing.T) {
	workspace, err := prepareCISkills(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, skill := range []string{"otel-audit", "otel-verify"} {
		raw, err := os.ReadFile(filepath.Join(workspace, "skills", skill, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		for _, required := range []string{"obstudio.ci-skill/v2", "../references/organization-rules-ci.md"} {
			if !strings.Contains(string(raw), required) {
				t.Fatalf("bundled %s omits CI contract %s", skill, required)
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "skills", "references", "organization-rules-ci.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{"request.audit", "request.runtime", "request.assessments", "codeHash", "agent_reviewed|concern|not_assessed|not_applicable", "instead of requiring\na local instrumentation selection"} {
		if !strings.Contains(string(raw), required) {
			t.Fatalf("bundled CI workflow omits %s", required)
		}
	}
}

func TestCIAuditSkillRejectsCandidateExecutableThroughCheckoutAlias(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(project, alias); err != nil {
		t.Skip("directory symlinks unavailable", err)
	}
	script := filepath.Join(project, "agent")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 90\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	_, _, err := runAuditCISkill(cmd, alias, protected, revision, organizationrules.RuntimeConfig{SkillCommand: []string{script}}, "")
	if err == nil || !strings.Contains(err.Error(), "outside the candidate") {
		t.Fatal("candidate command escaped through an alias", err)
	}
}

// Opt-in interoperability proof uses the installed CLI and its existing login.
// The deterministic launch/gateway tests run without model-provider access.
func TestLiveCIAuditSkillThroughRestrictedTools(t *testing.T) {
	agent := os.Getenv("OBSTUDIO_LIVE_CI_AGENT")
	if agent != "codex" && agent != "claude-code" {
		t.Skip("set OBSTUDIO_LIVE_CI_AGENT to test an authenticated native agent")
	}
	project := ciCandidate(t)
	app := `package main
import (
 "net/http"
 "github.com/go-chi/chi/v5"
)
func main() {
 router := chi.NewRouter()
 router.Get("/health", health)
 http.ListenAndServe(":8080", router)
}
func health(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }
`
	if err := os.WriteFile(filepath.Join(project, "app.go"), []byte(app), 0600); err != nil {
		t.Fatal(err)
	}
	sourceCommandGit(t, project, "add", "app.go")
	sourceCommandGit(t, project, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "audit source")
	_, revision, err := organizationrules.CodeIdentity(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	protected := t.TempDir()
	files := map[string]string{
		"rules.yaml":         "apiVersion: obstudio.rules/v1alpha5\nscope: organization\nrules:\n  - id: R1\n    description: Require an HTTP server entry span\n    appliesTo: all_http_routes\n    cases: [success]\n    check:\n      type: span.required\n      select: {role: entry}\n      kind: SERVER\n",
		"test-inputs.json":   `{"applications":{"app":{"directory":".","service":"restricted-ci","goPackage":"."}},"requests":[{"id":"health","application":"app","target":"health","case":"success","method":"GET","path":"/health","status":200}]}`,
		"configuration.json": `{"isolation":"process","reviewAgent":"` + agent + `"}`,
	}
	for name, value := range files {
		if err := os.WriteFile(filepath.Join(protected, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	workspace, runs, err := runAuditCISkill(cmd, project, protected, revision, organizationrules.RuntimeConfig{ReviewAgent: agent}, "")
	if err != nil {
		if len(runs) > 0 {
			raw, _ := os.ReadFile(runs[0].Transcript)
			t.Log(string(raw))
		}
		t.Fatal("installed native agent did not finish the read-only CI handoff", err)
	}
	raw, err := os.ReadFile(filepath.Join(protected, "audit.json"))
	if err != nil {
		t.Fatal(err)
	}
	var audit struct {
		Inventory organizationrules.Inventory `json:"inventory"`
	}
	if err := json.Unmarshal(raw, &audit); err != nil {
		t.Fatal(err)
	}
	if !audit.Inventory.Complete || len(audit.Inventory.Routes) != 1 || audit.Inventory.Routes[0].Route != "/health" {
		t.Fatal("wrong route inventory", string(raw))
	}
	transcript, err := os.ReadFile(runs[0].Transcript)
	if err != nil {
		t.Fatal(err)
	}
	if evidence := os.Getenv("OBSTUDIO_LIVE_CI_EVIDENCE"); evidence != "" {
		if err := os.WriteFile(evidence, transcript, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Contains(transcript, []byte("obstudio_ci")) || !bytes.Contains(transcript, []byte("mcp_tool_call")) {
		t.Log(string(transcript))
		t.Fatal("real agent tool use was not observed")
	}
	t.Log("real native CLI completed read/search and host-saved outputs", agent, "workspace", workspace)
}
