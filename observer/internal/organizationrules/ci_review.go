package organizationrules

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ReviewCIRules accounts for typed rules and written instructions alike. The
// result describes source review; telemetry proof remains a separate operation.
func ReviewCIRules(ctx context.Context, directory, revision string, file *File, agent string, model DraftModel) CIGateReport {
	return reviewCIRules(ctx, directory, revision, file, agent, model, nil, nil)
}

func reviewCIRules(ctx context.Context, directory, revision string, file *File, agent string, model DraftModel, runtimeEvidence *CIRuntimeSummary, runtimeBindings *Bindings) CIGateReport {
	report := CIGateReport{Mode: "agent", ReviewAgent: agent, Status: "REVIEWED", Revision: revision, RulesHash: file.Hash, RulesVersion: file.APIVersion, Issues: []CIIssue{}}
	code, commit, err := CodeIdentity(ctx, directory)
	if err != nil || commit != revision {
		report.Status = "BLOCKED"
		report.Issues = append(report.Issues, CIIssue{Code: "source_unavailable", Message: "Cannot bind review to the requested source revision"})
		return report
	}
	report.CodeHash = code
	bindings := Bindings{Code: code, Commit: revision, Rules: file.Hash, Configuration: Digest([]byte(agent))}
	if runtimeBindings != nil {
		bindings = *runtimeBindings
	}
	items := []GuidanceAssessment{}
	for _, rule := range file.Rules {
		definition, _ := json.Marshal(rule)
		items = append(items, GuidanceAssessment{ID: rule.ID, Text: "Review the implementation of this organization requirement. Report missing runtime evidence explicitly when source cannot establish it. Rule definition: " + string(definition), Review: "agent"})
	}
	for _, g := range file.Guidance {
		items = append(items, GuidanceAssessment{ID: g.ID, Text: g.Text, Review: guidanceReview(g.Review)})
	}
	report.Reviews = reviewGuidance(ctx, directory, items, bindings, agent, model, runtimeEvidence)
	if len(report.Reviews) == 0 {
		report.Status = "BLOCKED"
		report.Issues = append(report.Issues, CIIssue{Code: "review_empty", Message: "Approved rules contain no reviewable requirements"})
	}
	for _, review := range report.Reviews {
		if review.Status == "concern" {
			report.Status = "FAIL"
		}
		if review.Status != "agent_reviewed" && review.Status != "not_applicable" {
			if report.Status != "FAIL" {
				report.Status = "BLOCKED"
			}
			report.Issues = append(report.Issues, CIIssue{Code: "rule_" + review.Status, Message: review.ID + ": " + review.Reason})
		}
	}
	return report
}

type CIRuntimeCheck struct {
	ID              string `json:"id"`
	RuleID          string `json:"ruleId"`
	Target          Target `json:"target"`
	Case            string `json:"case"`
	Status          string `json:"status"`
	Reason          string `json:"reason,omitempty"`
	CaptureComplete bool   `json:"captureComplete"`
	RequestStarted  uint64 `json:"requestStarted,omitempty"`
}

type CIRuntimeSummary struct {
	Status string           `json:"status"`
	Checks []CIRuntimeCheck `json:"checks"`
}

// CheckRuntimeCI adds optional source review to freshly collected CI results.
func CheckRuntimeCI(ctx context.Context, directory, revision string, file *File, verification *Verification, agent string, model DraftModel) CIGateReport {
	bindings := verification.Bindings
	report := CIGateReport{Mode: "runtime", ReviewAgent: agent, Revision: revision, RulesHash: file.Hash, RulesVersion: file.APIVersion, CodeHash: bindings.Code, Bindings: &bindings, Status: "BLOCKED", Issues: []CIIssue{}}
	machine := *verification
	machine.Guidance = nil
	machine.Finish(bindings)
	summary := &CIRuntimeSummary{Status: machine.Status, Checks: []CIRuntimeCheck{}}
	seen := map[string]bool{}
	for _, check := range machine.Checks {
		row := CIRuntimeCheck{ID: check.ID, RuleID: check.Rule.ID, Target: check.Target, Case: check.Case, Status: "BLOCKED", Reason: "Runtime check did not finish"}
		if len(check.Attempts) > 0 {
			last := check.Attempts[len(check.Attempts)-1]
			row.Status, row.Reason = last.Status, last.Reason
			if last.Capture != nil {
				row.CaptureComplete, row.RequestStarted = last.Capture.Complete, last.Capture.RequestStarted
			}
			if last.Bindings != bindings {
				row.Status, row.Reason = "BLOCKED", "Runtime check describes different inputs"
			} else if row.Status == "PASS" && (!row.CaptureComplete || row.RequestStarted == 0) {
				row.Status, row.Reason = "BLOCKED", "Runtime check has no completed capture from this run"
			}
		}
		if row.Status == "BLOCKED" {
			summary.Status = "BLOCKED"
		}
		if row.Status != "PASS" {
			report.Issues = append(report.Issues, CIIssue{Code: "runtime_" + strings.ToLower(row.Status), Message: row.RuleID + " " + row.Target.ID + " " + row.Case + ": " + row.Reason})
		}
		seen[check.Rule.ID] = true
		summary.Checks = append(summary.Checks, row)
	}
	for _, rule := range file.Rules {
		if !seen[rule.ID] {
			summary.Status = "BLOCKED"
			report.Issues = append(report.Issues, CIIssue{Code: "runtime_rule_missing", Message: "Runtime results are missing rule " + rule.ID})
		}
	}
	report.Runtime = summary
	code, commit, err := CodeIdentity(ctx, directory)
	if err != nil || code != bindings.Code || commit != revision || bindings.Commit != revision || bindings.Rules != file.Hash {
		report.Issues = append(report.Issues, CIIssue{Code: "runtime_inputs_mismatch", Message: "Runtime results do not match the current source revision and approved rules"})
		return report
	}
	if agent != "" {
		review := reviewCIRules(ctx, directory, revision, file, agent, model, summary, &bindings)
		report.Reviews, report.Issues = review.Reviews, append(report.Issues, review.Issues...)
		report.Status = review.Status
		for i := range verification.Guidance {
			for _, decision := range review.Reviews {
				if verification.Guidance[i].ID == decision.ID {
					verification.Guidance[i] = decision
				}
			}
		}
	} else {
		report.Status = "PASS"
		for _, instruction := range verification.Guidance {
			report.Reviews = append(report.Reviews, instruction)
			if instruction.Status != "agent_reviewed" && instruction.Status != "not_applicable" {
				report.Status = "BLOCKED"
				report.Issues = append(report.Issues, CIIssue{Code: "rule_not_assessed", Message: instruction.ID + ": required written instruction needs review"})
			}
		}
	}
	verification.Finish(bindings)
	if summary.Status == "FAIL" {
		report.Status = "FAIL"
	} else if summary.Status != "PASS" {
		report.Status = "BLOCKED"
		if len(summary.Checks) == 0 {
			report.Issues = append(report.Issues, CIIssue{Code: "runtime_empty", Message: "CI requires at least one completed runtime check"})
		}
	}
	return report
}

// CommandCIReviewer is an adapter for an organization-installed agent. The
// protected command reads a prompt on stdin and returns the review JSON on stdout.
// Candidate paths never become command arguments or a working directory.
func CommandCIReviewer(command []string) DraftModel {
	args := append([]string(nil), command...)
	return func(ctx context.Context, _, prompt string) ([]byte, error) {
		if len(args) == 0 || !filepath.IsAbs(args[0]) {
			return nil, fmt.Errorf("agent command must name an absolute installed executable")
		}
		directory, err := os.MkdirTemp("", "obstudio-ci-review-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(directory)
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Dir = directory
		cmd.Env = rulesChildEnvironment("")
		cmd.Stdin = strings.NewReader(prompt)
		output := &boundedOutput{limit: MaxBytes}
		cmd.Stdout = output
		cmd.Stderr = &boundedDiagnostics{}
		boundConversionProcess(cmd)
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("agent_failed:process_error")
		}
		return output.Bytes(), nil
	}
}

func WriteEvidence(directory string, evidence SubmittedEvidence) error {
	if _, err := readEvidenceFile(directory, InstrumentationPath); err != nil {
		return err
	}
	path := filepath.Join(directory, filepath.FromSlash(EvidencePath))
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("evidence output must be a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	data, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > maxEvidenceBytes {
		return fmt.Errorf("evidence file exceeds 8 MiB")
	}
	return writeHTMLAtomically(path, string(data)+"\n")
}

func WriteCIGateReport(path string, report CIGateReport) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := writeHTMLAtomically(path, string(data)+"\n"); err != nil {
		return err
	}
	escape := func(value string) string {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "\\|", "\n", " ", "\r", " ", "`", "'").Replace(value)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "# Organization rules CI\n\nMode: %s\n\nResult: %s\n\nSource revision: `%s`\n\nRules: `%s` (%s)\n", escape(report.Mode), escape(report.Status), escape(report.Revision), escape(report.RulesHash), escape(report.RulesVersion))
	if report.RulesSource != nil {
		fmt.Fprintf(&text, "\nRules source: %s\n", escape(report.RulesSource.Mode))
		if report.RulesSource.RulesCommit != "" {
			fmt.Fprintf(&text, "\nRules commit: `%s`\n", escape(report.RulesSource.RulesCommit))
		}
	}
	if report.ReviewAgent != "" {
		fmt.Fprintf(&text, "\nReview agent: %s\n", escape(report.ReviewAgent))
	}
	if len(report.Skills) > 0 {
		fmt.Fprintln(&text, "\n## Skills executed\n\n| Skill | Execution | Report |\n|---|---|---|")
		for _, skill := range report.Skills {
			fmt.Fprintf(&text, "| %s | %s | %s |\n", escape(skill.Name), escape(skill.Status), escape(filepath.Base(skill.Report)))
		}
	}
	if report.Runtime != nil {
		fmt.Fprintf(&text, "\nRuntime checks: %s\n\n| Rule | Target | Case | Result | Reason |\n|---|---|---|---|---|\n", escape(report.Runtime.Status))
		for _, check := range report.Runtime.Checks {
			fmt.Fprintf(&text, "| %s | %s | %s | %s | %s |\n", escape(check.RuleID), escape(check.Target.ID), escape(check.Case), escape(check.Status), escape(check.Reason))
		}
	}
	if report.Bindings != nil {
		fmt.Fprintf(&text, "\nInput hashes\n\n- Code: `%s`\n- Audit: `%s`\n- Test inputs: `%s`\n- Configuration: `%s`\n- Verifier: `%s`\n", escape(report.Bindings.Code), escape(report.Bindings.Audit), escape(report.Bindings.TestInputs), escape(report.Bindings.Configuration), escape(report.Bindings.Verifier))
	}
	if len(report.Issues) > 0 {
		text.WriteString("\n## What blocks merging\n\n| Check | File | Reason |\n|---|---|---|\n")
		for _, issue := range report.Issues {
			fmt.Fprintf(&text, "| %s | %s | %s |\n", escape(issue.Code), escape(issue.Path), escape(issue.Message))
		}
	}
	if len(report.Reviews) > 0 {
		text.WriteString("\n## Rule review\n\n| Rule | Result | Reason |\n|---|---|---|\n")
		for _, review := range report.Reviews {
			fmt.Fprintf(&text, "| %s | %s | %s |\n", escape(review.ID), escape(review.Status), escape(review.Reason))
		}
	}
	if report.Mode == "basic" {
		text.WriteString("\nReport validation checks the submitted results, codeHash, rulesHash, and rules format version for the tested commit.\n")
	}
	if report.Mode == "agent" {
		text.WriteString("\nAgent review adds source decisions to the runtime checks from this CI run.\n")
	}
	return writeHTMLAtomically(strings.TrimSuffix(path, filepath.Ext(path))+".md", text.String())
}
