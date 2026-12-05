package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func rulesChildEnvironment(configuration string, source []string) []string {
	environment := make([]string, 0, len(source))
	credentialNames := map[string]bool{"RULES_READ_TOKEN": true, "CI_JOB_TOKEN": true}
	policy := NewWorkspace(filepath.Dir(configuration))
	if store, err := policy.Connections(); err == nil {
		if connections, err := store.List(); err == nil {
			for _, connection := range connections {
				if connection.TokenEnv != "" {
					credentialNames[strings.ToUpper(connection.TokenEnv)] = true
				}
			}
		}
	}
	for _, entry := range source {
		name, _, _ := strings.Cut(entry, "=")
		if !rulesCredentialName(name) && !credentialNames[strings.ToUpper(name)] {
			environment = append(environment, entry)
		}
	}
	return environment
}

func rulesCredentialName(name string) bool {
	name = strings.ToUpper(name)
	return strings.HasPrefix(name, "OBSTUDIO_RULES_") || name == "RULES_READ_TOKEN" || name == "CI_JOB_TOKEN" || name == "OBSTUDIO_CONFLUENCE_TOKEN" || name == "ATLASSIAN_CLIENT_SECRET"
}

type CISkillRequest struct {
	APIVersion    string `json:"apiVersion"`
	Skill         string `json:"skill"`
	SkillPath     string `json:"skillPath"`
	Binary        string `json:"binary,omitempty"`
	Project       string `json:"project"`
	Revision      string `json:"revision"`
	Rules         string `json:"rules"`
	Audit         string `json:"audit"`
	TestInputs    string `json:"testInputs"`
	Configuration string `json:"configuration"`
	Runtime       string `json:"runtime,omitempty"`
	Assessments   string `json:"assessments,omitempty"`
	Report        string `json:"report"`
}

type CISkillExecution struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Report     string `json:"report,omitempty"`
	Transcript string `json:"transcript,omitempty"`
}

func RunCISkill(ctx context.Context, workspace, agent string, command []string, request CISkillRequest) (CISkillExecution, error) {
	result := CISkillExecution{Name: request.Skill, Status: "BLOCKED", Report: request.Report, Transcript: filepath.Join(workspace, request.Skill+"-agent.jsonl")}
	if request.Skill != "otel-audit" && request.Skill != "otel-verify" {
		return result, errors.New("unsupported CI skill")
	}
	if _, err := os.Lstat(request.Report); err == nil {
		return result, errors.New("CI skill report already exists; choose a fresh output path")
	} else if !os.IsNotExist(err) {
		return result, err
	}
	data, err := json.MarshalIndent(request, "", "  ")
	if err != nil {
		return result, err
	}
	requestPath := filepath.Join(workspace, request.Skill+"-request.json")
	if err = os.WriteFile(requestPath, append(data, '\n'), 0600); err != nil {
		return result, err
	}
	var cmd *exec.Cmd
	if len(command) > 0 {
		if !filepath.IsAbs(command[0]) {
			return result, errors.New("skillCommand requires an absolute installed executable")
		}
		cmd = exec.CommandContext(ctx, command[0], command[1:]...)
		cmd.Stdin = strings.NewReader(string(data))
	} else {
		prompt := "Invoke the existing Studio skill at " + request.SkillPath + ". Read SKILL.md and follow its organization-only CI workflow using the request manifest at " + requestPath + ". Use tools to inspect the real source and evidence. Write the skill's requested artifacts. Application code stays read-only."
		switch agent {
		case "codex":
			home := os.Getenv("CODEX_HOME")
			if home == "" {
				userHome, _ := os.UserHomeDir()
				home = filepath.Join(userHome, ".codex")
			}
			args, argsErr := codexConversionArgs(home, workspace)
			if argsErr != nil {
				return result, argsErr
			}
			for i, value := range args {
				if value == "features.shell_tool=false" {
					args[i] = "features.shell_tool=true"
				}
				if value == "read-only" {
					args[i] = "workspace-write"
				}
				if value == filepath.Join(workspace, "draft.json") {
					args[i] = filepath.Join(workspace, request.Skill+"-agent.txt")
				}
			}
			args = append(args, "--add-dir", filepath.Dir(request.Report), "--json", "-c", `approval_policy="never"`, "-")
			cmd = exec.CommandContext(ctx, codingAgentExecutable("codex"), args...)
		case "claude-code":
			cmd = exec.CommandContext(ctx, codingAgentExecutable("claude"), "--print", "--tools", "Read,Grep,Glob,Bash,Write", "--allowedTools", "Read,Grep,Glob,Bash,Write", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--disable-slash-commands", "--settings", `{"disableAllHooks":true}`, "--no-chrome", "--no-session-persistence", "--verbose", "--output-format", "stream-json")
		default:
			return result, errors.New("CI skills require codex, claude-code, or skillCommand")
		}
		cmd.Stdin = strings.NewReader(prompt)
	}
	cmd.Dir = workspace
	cmd.Env = rulesChildEnvironment(request.Configuration, os.Environ())
	if executable, err := os.Executable(); err == nil {
		cmd.Env = append(cmd.Env, "PATH="+filepath.Dir(executable)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	output := &boundedOutput{limit: 16 << 20}
	transcript, err := os.OpenFile(result.Transcript, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return result, err
	}
	defer transcript.Close()
	cmd.Stdout = io.MultiWriter(output, transcript)
	cmd.Stderr = &boundedDiagnostics{}
	boundConversionProcess(cmd)
	runErr := cmd.Run()
	if err = transcript.Sync(); err != nil {
		return result, err
	}
	if runErr != nil {
		return result, errors.New("CI skill process failed or was interrupted")
	}
	if _, err = ReadReport(request.Report); err != nil {
		return result, fmt.Errorf("%s did not write its report: %w", request.Skill, err)
	}
	result.Status = "COMPLETE"
	return result, nil
}

func CheckRuntimeCISkills(ctx context.Context, directory, revision string, file *File, verification *Verification, agent string, output []byte) CIGateReport {
	report := CheckRuntimeCI(ctx, directory, revision, file, verification, "", nil)
	report.ReviewAgent = agent
	for _, issue := range report.Issues {
		if issue.Code == "runtime_inputs_mismatch" {
			return report
		}
	}
	issues := []CIIssue{}
	for _, issue := range report.Issues {
		if issue.Code != "rule_not_assessed" {
			issues = append(issues, issue)
		}
	}
	report.Issues = issues
	files, err := guidanceSource(ctx, directory)
	indices := map[string]int{}
	items := []GuidanceAssessment{}
	for _, r := range file.Rules {
		indices[r.ID] = len(items)
		items = append(items, GuidanceAssessment{ID: r.ID, Text: r.Description, Review: "agent", Bindings: verification.Bindings})
	}
	for _, g := range file.Guidance {
		indices[g.ID] = len(items)
		items = append(items, GuidanceAssessment{ID: g.ID, Text: g.Text, Review: guidanceReview(g.Review), Bindings: verification.Bindings})
	}
	if err == nil {
		var decisions []guidanceDecision
		decisions, err = decodeGuidanceReview(output, indices, files)
		if err == nil {
			report.Status = "REVIEWED"
			for _, d := range decisions {
				item := &items[indices[d.ID]]
				item.Status = d.Status
				item.Reason = d.Reason
				item.Evidence = d.Evidence
				if item.Review == "human" {
					item.Status = "not_assessed"
					item.Reason = "Required owner approval remains unfinished"
				}
				item.Attempts = []GuidanceAttempt{{Status: item.Status, Reason: item.Reason, Evidence: item.Evidence, Bindings: item.Bindings, At: time.Now().UTC()}}
				if item.Status == "concern" {
					report.Status = "FAIL"
				}
				if item.Status != "agent_reviewed" && item.Status != "not_applicable" {
					if report.Status != "FAIL" {
						report.Status = "BLOCKED"
					}
					report.Issues = append(report.Issues, CIIssue{Code: "rule_" + item.Status, Message: item.ID + ": " + item.Reason})
				}
			}
			report.Reviews = items
			for i := range verification.Guidance {
				if n, ok := indices[verification.Guidance[i].ID]; ok {
					verification.Guidance[i] = items[n]
				}
			}
		}
	}
	if err != nil {
		report.Status = "BLOCKED"
		report.Issues = append(report.Issues, CIIssue{Code: "skill_results_invalid", Message: "Verification skill results are incomplete or invalid: " + err.Error()})
	}
	if report.Runtime != nil && report.Runtime.Status == "FAIL" {
		report.Status = "FAIL"
	} else if (report.Runtime == nil || report.Runtime.Status != "PASS") && report.Status != "FAIL" {
		report.Status = "BLOCKED"
	}
	if verification.ChecksStatus != "BLOCKED" || verification.ChecksReason == "" {
		verification.Finish(verification.Bindings)
	}
	return report
}
