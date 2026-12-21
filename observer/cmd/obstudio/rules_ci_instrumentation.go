package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func runInstrumentationRulesCI(cmd *cobra.Command, candidate, protected, revision, mode, runtimeEvidence string, config organizationrules.RuntimeConfig) error {
	ctx := cmd.Context()
	rules := ciRulesPath(ctx, protected)
	raw, err := readCommandFile(rules, organizationrules.MaxBytes)
	if err != nil {
		return err
	}
	file, err := organizationrules.Validate(raw)
	if err != nil {
		return fmt.Errorf("approved rules are invalid: %w", err)
	}
	report := organizationrules.CIGateReport{
		Mode: mode, Revision: revision, Status: "BLOCKED", RulesHash: file.Hash, RulesVersion: file.APIVersion,
		Issues: []organizationrules.CIIssue{}, Instrumentation: &organizationrules.CIInstrumentationSummary{Status: "BLOCKED"},
		Runtime: &organizationrules.CIRuntimeSummary{Status: "NOT_RUN"},
	}
	block := func(code, message string) {
		report.Status, report.Instrumentation.Status = "BLOCKED", "BLOCKED"
		report.Issues = append(report.Issues, organizationrules.CIIssue{Code: code, Message: message})
	}
	audit := filepath.Join(candidate, ".observe", "otel-audit.json")
	if mode == "agent" {
		report.ReviewAgent = config.ReviewAgent
		workspace, executions, assessmentErr := runAuditCISkill(cmd, candidate, protected, revision, config, file.Hash)
		err = assessmentErr
		if len(executions) > 0 {
			report.SourceAssessment = &executions[0]
		}
		audit = filepath.Join(workspace, "audit.json")
	}
	if err != nil {
		block("source_assessment_incomplete", err.Error())
		report.Runtime.Reason = "Runtime verification could not start without a completed audit"
		if runtimeEvidence != "" {
			report.Runtime.Status = "BLOCKED"
		}
	} else {
		report.CodeHash, report.Instrumentation, err = assessCIInstrumentation(ctx, candidate, audit, revision, file)
		if err != nil {
			block("instrumentation_evidence_invalid", err.Error())
		} else {
			report.Status = report.Instrumentation.Status
		}
		checks := report.Instrumentation.Checks
		hasSkippedRules := slices.ContainsFunc(checks, func(check organizationrules.CIInstrumentationCheck) bool {
			return check.Status == "NOT_APPLICABLE"
		})
		hasRuntimeChecks := slices.ContainsFunc(checks, func(check organizationrules.CIInstrumentationCheck) bool {
			return check.Case != ""
		})
		if err != nil && runtimeEvidence != "" {
			report.Runtime = &organizationrules.CIRuntimeSummary{Status: "BLOCKED", Reason: "Runtime evidence needs a current source audit"}
		} else if len(file.Rules) == 0 {
			report.Runtime.Reason = "The approved rules have no runtime checks"
		} else if err == nil && hasSkippedRules && !hasRuntimeChecks {
			report.Runtime = &organizationrules.CIRuntimeSummary{Status: "NOT_APPLICABLE", Reason: organizationrules.NoMatchingRouteReason}
		} else if runtimeEvidence != "" {
			report.Runtime = externalCIRuntime(candidate, protected, runtimeEvidence, file, revision, report.CodeHash, checks)
		} else if mode == "basic" {
			report.Runtime = submittedCIRuntime(candidate, file, report.CodeHash, report.Instrumentation.Checks)
		} else {
			report.Runtime = optionalCIRuntime(ctx, candidate, protected, revision, audit, rules, file, config)
		}
	}
	after, err := readCommandFile(rules, organizationrules.MaxBytes)
	if err != nil || organizationrules.Digest(after) != file.Hash {
		block("rules_changed", "Approved rules changed while CI was running; rerun with the current rules")
	}
	if err := requireCleanRulesCandidate(ctx, candidate); err != nil {
		block("source_changed", err.Error())
	}
	code, actual, err := organizationrules.CodeIdentity(ctx, candidate)
	if err != nil || actual != revision || report.CodeHash != "" && code != report.CodeHash {
		block("source_changed", "Candidate source changed while CI was running; rerun for the current revision")
	}
	path := filepath.Join(protected, "organization-rules-ci.json")
	if err := organizationrules.WriteCIGateReport(path, ciReportSource(ctx, report)); err != nil {
		return err
	}
	if err := printJSON(cmd.OutOrStdout(), ciReportSource(ctx, report)); err != nil {
		return err
	}
	if report.Status != "PASS" {
		return fmt.Errorf("organization instrumentation %s; see %s", report.Status, path)
	}
	return nil
}

func assessCIInstrumentation(ctx context.Context, candidate, audit, revision string, file *organizationrules.File) (string, *organizationrules.CIInstrumentationSummary, error) {
	result := &organizationrules.CIInstrumentationSummary{Status: "BLOCKED"}
	files, code, err := organizationrules.EvidenceSource(ctx, candidate)
	if err != nil {
		return code, result, fmt.Errorf("cannot read the source bound to the instrumentation report: %w", err)
	}
	bound := make(map[string]bool, len(files))
	for _, source := range files {
		bound[source.Path] = true
	}
	raw, err := organizationrules.ReadReportBounded(audit, organizationrules.ReportRoot(candidate, audit), 8<<20)
	if os.IsNotExist(err) {
		return code, result, errors.New("Submit .observe/otel-audit.json for the current code and approved rules")
	}
	if err != nil {
		return code, result, fmt.Errorf("read current source audit: %w", err)
	}
	var document struct {
		Inventory    organizationrules.Inventory `json:"inventory"`
		Organization organizationAuditSection    `json:"organization_rules"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return code, result, errors.New("source audit is invalid JSON")
	}
	bindings := organizationrules.Bindings{Code: code, Rules: file.Hash, Commit: revision}
	inventory := document.Inventory
	section := document.Organization
	var coverage []organizationSourceResult
	if section.CurrentSource != nil {
		current, err := compileOrganizationCurrentSource(candidate, file, inventory, section, bindings)
		if err != nil {
			return code, result, err
		}
		inventory, coverage = current.Inventory, current.Coverage
	} else {
		if inventory.CodeHash != code || section.SourceReview == nil || section.SourceReview.CodeHash != code || section.SourceReview.RulesHash != file.Hash {
			return code, result, errors.New("source audit must cover the current code and approved rules; refresh the audit or instrumentation source report")
		}
		plan := organizationrules.PlanSourceAudit(file, inventory, bindings)
		compiled, err := compileOrganizationSourceAudit(candidate, file, plan, nil, section)
		if err != nil {
			return code, result, err
		}
		coverage = compiled.Coverage
	}
	optional := make(map[string]bool)
	for _, rule := range file.Rules {
		optional[rule.ID] = rule.RouteFilter != nil && rule.RouteFilter.WhenPresent
	}
	human := make(map[string]bool)
	for _, guidance := range file.Guidance {
		human[guidance.ID] = guidance.Review == "human"
	}
	result.Status = "PASS"
	for _, row := range coverage {
		check := organizationrules.CIInstrumentationCheck{RuleID: row.RuleID, Target: row.Target, Case: row.Case, Reason: row.Reason, Evidence: row.Evidence}
		switch {
		case !ciSourceCitationsBound(check.Evidence, bound):
			check.Status, check.Reason = "BLOCKED", "Source citation is outside the files covered by codeHash"
		case human[row.RuleID]:
			check.Status, check.Reason = "BLOCKED", "Written rule requires owner approval"
		case row.Status == "not_applicable" && optional[row.RuleID]:
			check.Status = "NOT_APPLICABLE"
		case row.Status == "covered" || row.Status == "not_applicable":
			check.Status = "PASS"
		case row.Status == "missing" || row.Status == "partial":
			check.Status = "FAIL"
		default:
			check.Status = "BLOCKED"
		}
		result.Checks = append(result.Checks, check)
		if check.Status == "FAIL" || check.Status == "BLOCKED" && result.Status != "FAIL" {
			result.Status = check.Status
		}
	}
	if !inventory.Complete || inventory.Validate(code) != nil || len(result.Checks) == 0 {
		result.Checks = append(result.Checks, organizationrules.CIInstrumentationCheck{
			Status: "BLOCKED", Reason: "Source audit did not establish complete organization rule coverage",
		})
		if result.Status != "FAIL" {
			result.Status = "BLOCKED"
		}
	}
	return code, result, nil
}

func ciSourceCitationsBound(evidence []organizationrules.GuidanceEvidence, bound map[string]bool) bool {
	for _, citation := range evidence {
		if !bound[citation.Path] {
			return false
		}
	}
	return true
}

func submittedCIRuntime(candidate string, file *organizationrules.File, code string, expected []organizationrules.CIInstrumentationCheck) *organizationrules.CIRuntimeSummary {
	path := filepath.Join(candidate, organizationrules.InstrumentationPath)
	result := &organizationrules.CIRuntimeSummary{Status: "NOT_RUN", Reason: "This job does not start the application"}
	raw, err := organizationrules.ReadReportBounded(path, candidate, 8<<20)
	if os.IsNotExist(err) {
		return result
	}
	var document struct {
		Runtime organizationrules.Verification `json:"organization_rules"`
	}
	if err != nil || json.Unmarshal(raw, &document) != nil || code == "" || document.Runtime.Bindings.Code != code || document.Runtime.Bindings.Rules != file.Hash || len(document.Runtime.Checks) == 0 {
		result.Status, result.Reason = "BLOCKED", "Submitted runtime results are unavailable or describe other inputs"
		return result
	}
	pending := make(map[string]organizationrules.Target)
	incompleteAudit := false
	// The current source audit proves absence. Submitted runtime results
	// cannot skip a route that the approved rule applies to.
	document.Runtime.NotApplicableRules = nil
	for _, check := range expected {
		if check.RuleID == "" && check.Status == "BLOCKED" {
			incompleteAudit = true
		} else if check.Status == "NOT_APPLICABLE" {
			document.Runtime.NotApplicableRules = append(document.Runtime.NotApplicableRules, check.RuleID)
		} else if check.Case != "" {
			pending[sourceAssessmentKey(check.RuleID, check.Target.ID, check.Case)] = check.Target
		}
	}
	approved := make(map[string]organizationrules.Rule, len(file.Rules))
	for _, rule := range file.Rules {
		approved[rule.ID] = rule
	}
	checks := document.Runtime.Checks
	document.Runtime.Checks = nil
	incomplete := len(pending) == 0
	for _, check := range checks {
		key := sourceAssessmentKey(check.Rule.ID, check.Target.ID, check.Case)
		if target, ok := pending[key]; !ok || !check.MatchesAuditedTarget(target) || !check.MatchesApprovedRule(approved[check.Rule.ID]) {
			incomplete = true
			continue
		}
		delete(pending, key)
		document.Runtime.Checks = append(document.Runtime.Checks, check)
	}
	result = organizationrules.SummarizeSubmittedRuntime(file, &document.Runtime)
	switch {
	case incompleteAudit:
		result.Reason = "The source audit could not establish complete runtime coverage"
	case incomplete || len(pending) > 0:
		result.Reason = "Submitted runtime evidence does not match all required rule, target, and case combinations"
	default:
		if result.Reason == "" {
			result.Reason = "Submitted runtime results match current source and rules"
		}
		return result
	}
	if result.Status != "FAIL" {
		result.Status = "BLOCKED"
	}
	return result
}

func optionalCIRuntime(ctx context.Context, candidate, protected, revision, audit, rules string, file *organizationrules.File, config organizationrules.RuntimeConfig) *organizationrules.CIRuntimeSummary {
	result := &organizationrules.CIRuntimeSummary{Status: "BLOCKED"}
	inputs := filepath.Join(protected, "test-inputs.json")
	if config.Isolation != "container" || runtime.GOOS != "linux" {
		result.Reason = "Runtime verification requires a configured Linux container runner"
		return result
	}
	if err := validateCIPaths(candidate, protected, []string{"test-inputs.json", "configuration.json"}); err != nil {
		result.Reason = "Runtime verification needs approved test inputs and audit inventory"
		return result
	}
	budget, err := ciRuntimeBudget(config.RuntimeBudgetSeconds)
	if err != nil {
		result.Reason = err.Error()
		return result
	}
	runContext, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	path := filepath.Join(protected, "otel-verify.json")
	instrumentationPath := filepath.Join(protected, "otel-instrumentation.json")
	for _, name := range []string{path, instrumentationPath} {
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			result.Reason = "Runtime verification could not prepare a fresh output"
			return result
		}
	}
	configPath := filepath.Join(protected, "configuration.json")
	verify := newRulesExecutionCommandsWithOptions(true)[0]
	verify.SilenceErrors = true
	verify.SetOut(io.Discard)
	verify.SetErr(io.Discard)
	verify.SetArgs([]string{"--project", candidate, "--rules", rules, "--audit", audit, "--test-inputs", inputs, "--configuration", configPath, "--output", path, "--instrumentation-output", instrumentationPath})
	runErr := verify.ExecuteContext(runContext)
	var document struct {
		Runtime organizationrules.Verification `json:"organization_rules"`
	}
	raw, err := organizationrules.ReadReport(path, protected)
	if err != nil || json.Unmarshal(raw, &document) != nil || document.Runtime.Bindings.Code == "" {
		result.Reason = "Runtime verification did not produce a report"
		if errors.Is(runContext.Err(), context.DeadlineExceeded) {
			result.Reason = "Runtime verification exceeded its CI time budget"
		}
		return result
	}
	_, _, _, current, err := loadOrganizationInputs(ctx, candidate, rules, audit, inputs, configPath)
	if err != nil || current != document.Runtime.Bindings {
		result.Reason = "Runtime verification was interrupted or no longer matches its inputs"
		return result
	}
	runtimeReport := organizationrules.CheckRuntimeCI(ctx, candidate, revision, file, &document.Runtime)
	result = runtimeReport.Runtime
	if runErr != nil && result.Status == "PASS" {
		result.Status, result.Reason = "BLOCKED", "Runtime verification did not finish"
	}
	if result.Reason == "" && result.Status == "BLOCKED" {
		result.Reason = document.Runtime.ChecksReason
	}
	return result
}

func ciRuntimeBudget(seconds int) (time.Duration, error) {
	if seconds == 0 {
		return 2 * time.Minute, nil
	}
	if seconds < 0 || seconds > 600 {
		return 0, errors.New("runtimeBudgetSeconds must be between 1 and 600, or 0 to use the default")
	}
	return time.Duration(seconds) * time.Second, nil
}
