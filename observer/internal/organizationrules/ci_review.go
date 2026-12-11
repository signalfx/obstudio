package organizationrules

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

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
	Reason string           `json:"reason,omitempty"`
	Status string           `json:"status"`
	Checks []CIRuntimeCheck `json:"checks"`
}

type CIInstrumentationCheck struct {
	RuleID   string             `json:"ruleId"`
	Target   Target             `json:"target"`
	Case     string             `json:"case,omitempty"`
	Status   string             `json:"status"`
	Reason   string             `json:"reason"`
	Evidence []GuidanceEvidence `json:"evidence,omitempty"`
}

type CIInstrumentationSummary struct {
	Status string                   `json:"status"`
	Checks []CIInstrumentationCheck `json:"checks"`
}

func CheckRuntimeCI(ctx context.Context, directory, revision string, file *File, verification *Verification) CIGateReport {
	bindings := verification.Bindings
	current := bindings
	if verification.CurrentBindings != nil {
		current = *verification.CurrentBindings
	}
	report := CIGateReport{Mode: "runtime", Revision: revision, RulesHash: file.Hash, RulesVersion: file.APIVersion, CodeHash: bindings.Code, Bindings: &bindings, Status: "BLOCKED", Issues: []CIIssue{}}
	inputsBlocked := verification.ChecksStatus == "BLOCKED" && verification.ChecksReason != ""
	machine := *verification
	machine.Guidance = nil
	machine.Finish(current)
	summary := &CIRuntimeSummary{Status: machine.Status, Checks: []CIRuntimeCheck{}}
	if len(file.Rules) == 0 && len(machine.Checks) == 0 {
		summary.Status = "NOT_RUN"
	}
	if inputsBlocked {
		if summary.Status != "FAIL" {
			summary.Status = "BLOCKED"
		}
		report.Issues = append(report.Issues, CIIssue{Code: "runtime_inputs_unavailable", Message: verification.ChecksReason})
	}
	seen := map[string]bool{}
	for _, check := range machine.Checks {
		status, reason := check.result(current)
		row := CIRuntimeCheck{ID: check.ID, RuleID: check.Rule.ID, Target: check.Target, Case: check.Case, Status: status, Reason: reason}
		if check.Blocked == "" && len(check.Attempts) > 0 {
			last := check.Attempts[len(check.Attempts)-1]
			if last.Bindings == bindings && last.Capture != nil {
				row.CaptureComplete, row.RequestStarted = last.Capture.Complete, last.Capture.RequestStarted
			}
		}
		if row.Status == "PASS" && (!row.CaptureComplete || row.RequestStarted == 0) {
			row.Status, row.Reason = "BLOCKED", "Runtime check has no completed capture from this run"
		}
		if row.Status == "FAIL" {
			summary.Status = "FAIL"
		} else if row.Status == "BLOCKED" && summary.Status != "FAIL" {
			summary.Status = "BLOCKED"
		}
		if row.Status != "PASS" {
			report.Issues = append(report.Issues, CIIssue{Code: "runtime_" + strings.ToLower(row.Status), Message: row.RuleID + " " + row.Target.ID + " " + row.Case + ": " + row.Reason})
		}
		seen[check.Rule.ID] = true
		summary.Checks = append(summary.Checks, row)
	}
	skipped := make(map[string]bool, len(machine.NotApplicableRules))
	if current == bindings {
		for _, id := range machine.NotApplicableRules {
			skipped[id] = true
		}
	}
	for _, rule := range file.Rules {
		if !seen[rule.ID] && rule.RouteFilter != nil && rule.RouteFilter.WhenPresent && skipped[rule.ID] {
			summary.Checks = append(summary.Checks, CIRuntimeCheck{
				RuleID: rule.ID, Status: "NOT_APPLICABLE", Reason: NoMatchingRouteReason,
			})
		} else if !seen[rule.ID] {
			if summary.Status != "FAIL" {
				summary.Status = "BLOCKED"
			}
			report.Issues = append(report.Issues, CIIssue{Code: "runtime_rule_missing", Message: "Runtime results are missing rule " + rule.ID})
		}
	}
	report.Runtime = summary
	code, commit, err := CodeIdentity(ctx, directory)
	if err != nil || code != bindings.Code || commit != revision || bindings.Commit != revision || bindings.Rules != file.Hash {
		report.Issues = append(report.Issues, CIIssue{Code: "runtime_inputs_mismatch", Message: "Runtime results do not match the current source revision and approved rules"})
		return report
	}
	report.Status = "PASS"
	reviewed := map[string]bool{}
	for _, instruction := range verification.Guidance {
		reviewed[instruction.ID] = true
		report.Reviews = append(report.Reviews, instruction)
		if !guidanceHasCurrentEvidence(instruction, bindings) || instruction.Status != "agent_reviewed" && instruction.Status != "not_applicable" {
			report.Status = "BLOCKED"
			report.Issues = append(report.Issues, CIIssue{Code: "rule_not_assessed", Message: instruction.ID + ": required written instruction needs a current review with source evidence"})
		}
	}
	for _, instruction := range file.Guidance {
		if !reviewed[instruction.ID] {
			report.Status = "BLOCKED"
			report.Issues = append(report.Issues, CIIssue{Code: "rule_not_assessed", Message: instruction.ID + ": required written instruction is missing from the report"})
		}
	}

	if !inputsBlocked {
		verification.Finish(current)
	}
	if summary.Status == "FAIL" {
		report.Status = "FAIL"
	} else if summary.Status != "PASS" && !(summary.Status == "NOT_RUN" && len(file.Rules) == 0) {
		if report.Status != "FAIL" {
			report.Status = "BLOCKED"
		}
		if len(summary.Checks) == 0 {
			report.Issues = append(report.Issues, CIIssue{Code: "runtime_empty", Message: "CI requires at least one completed runtime check"})
		}
	}
	if report.Status == "PASS" && len(file.Rules) == 0 {
		report.Status = "REVIEWED"
	}
	return report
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
	literal := strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]", "*", "\\*", "_", "\\_", "~", "\\~", "@", "@\u200b")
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
	if report.SourceAssessment != nil {
		fmt.Fprintf(&text, "\nSource assessment using read and search tools: %s\n", escape(report.SourceAssessment.Status))
	}
	if len(report.Skills) > 0 {
		fmt.Fprintln(&text, "\n## Skills executed\n\n| Skill | Execution | Report |\n|---|---|---|")
		for _, skill := range report.Skills {
			fmt.Fprintf(&text, "| %s | %s | %s |\n", escape(skill.Name), escape(skill.Status), escape(filepath.Base(skill.Report)))
		}
	}
	if report.Instrumentation != nil {
		fmt.Fprintf(&text, "\n## Instrumentation checks\n\nGate: %s\n\n| Rule | Target | Case | Result | Reason |\n|---|---|---|---|---|\n", escape(report.Instrumentation.Status))
		for _, check := range report.Instrumentation.Checks {
			fmt.Fprintf(&text, "| %s | %s | %s | %s | %s |\n", escape(check.RuleID), escape(literal.Replace(check.Target.ID)), escape(check.Case), escape(check.Status), escape(literal.Replace(check.Reason)))
		}
	}
	if report.Runtime != nil {
		if report.Instrumentation != nil {
			fmt.Fprintln(&text, "\n## Runtime verification\n\nRuntime results are informational for this gate.")
		}
		fmt.Fprintf(&text, "\nRuntime checks: %s\n", escape(report.Runtime.Status))
		if report.Runtime.Reason != "" {
			fmt.Fprintf(&text, "\n%s\n", escape(report.Runtime.Reason))
		}
		if len(report.Runtime.Checks) > 0 {
			fmt.Fprintln(&text, "\n| Rule | Target | Case | Result | Reason |\n|---|---|---|---|---|")
		}
		for _, check := range report.Runtime.Checks {
			fmt.Fprintf(&text, "| %s | %s | %s | %s | %s |\n", escape(literal.Replace(check.RuleID)), escape(literal.Replace(check.Target.ID)), escape(literal.Replace(check.Case)), escape(literal.Replace(check.Status)), escape(literal.Replace(check.Reason)))
		}
	}
	if len(report.Submitted) > 0 {
		fmt.Fprintln(&text, "\n## Submitted checks\n\n| Rule | Target | Case | Result | Reason |\n|---|---|---|---|---|")
		for _, check := range report.Submitted {
			fmt.Fprintf(&text, "| %s | %s | %s | %s | %s |\n", escape(check.RuleID), escape(literal.Replace(check.Target.ID)), escape(check.Case), escape(check.Status), escape(literal.Replace(check.Reason)))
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
	if report.Mode == "basic" && report.Instrumentation == nil {
		text.WriteString("\nReport validation checks the submitted results, codeHash, rulesHash, and rules format version for the tested commit.\n")
	}
	if report.Mode == "agent" && report.Instrumentation == nil {
		text.WriteString("\nAgent review adds source decisions to the runtime checks from this CI run.\n")
	}
	return writeHTMLAtomically(strings.TrimSuffix(path, filepath.Ext(path))+".md", text.String())
}
