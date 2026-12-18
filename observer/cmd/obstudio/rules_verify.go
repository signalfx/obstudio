package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

type organizationAuditSection struct {
	RuleDefinitions []map[string]any                       `json:"ruleDefinitions,omitempty"`
	CurrentSource   *organizationCurrentSource             `json:"currentSource,omitempty"`
	Version         int                                    `json:"version,omitempty"`
	Discovery       *organizationSourceDiscovery           `json:"discovery,omitempty"`
	SourceReview    *organizationSourceReview              `json:"sourceReview,omitempty"`
	Coverage        []organizationSourceResult             `json:"coverage,omitempty"`
	RulesSource     *organizationrules.RulesSource         `json:"rulesSource,omitempty"`
	Title           string                                 `json:"title"`
	RulesHash       string                                 `json:"rulesHash"`
	CodeHash        string                                 `json:"codeHash"`
	Findings        []organizationFinding                  `json:"findings"`
	Guidance        []organizationrules.GuidanceAssessment `json:"guidance,omitempty"`
	AuditFindings   []map[string]any                       `json:"auditFindings"`
}

type organizationFinding struct {
	RequiredInputs []organizationConfigurationInput     `json:"requiredInputs,omitempty"`
	Impact         string                               `json:"impact,omitempty"`
	AttributeGaps  []string                             `json:"attributeGaps,omitempty"`
	Checks         []organizationFinding                `json:"checks,omitempty"`
	ID             string                               `json:"id"`
	RuleID         string                               `json:"ruleId"`
	Rule           organizationrules.Rule               `json:"rule"`
	Target         organizationrules.Target             `json:"target"`
	Case           string                               `json:"case"`
	Existing       json.RawMessage                      `json:"existingInstrumentation"`
	Gap            string                               `json:"gap"`
	Selected       bool                                 `json:"selected"`
	Status         string                               `json:"status"`
	GroupID        string                               `json:"groupId,omitempty"`
	Fix            string                               `json:"requiredFix,omitempty"`
	Evidence       []organizationrules.GuidanceEvidence `json:"evidence,omitempty"`
	Location       organizationrules.GuidanceEvidence   `json:"changeLocation,omitempty"`
}

func newRulesExecutionCommands() []*cobra.Command {
	return newRulesExecutionCommandsWithOptions(false)
}

func newRulesExecutionCommandsWithOptions(runtimeOnly bool) []*cobra.Command {
	var project, rulesPath, auditPath, inputPath, configPath, output, instrumentationOutput string
	var codeOnly bool
	root := &cobra.Command{Use: "verify", SilenceUsage: true, Short: "Check organization rules against telemetry from a dedicated verification run", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if codeOnly {
				hash, commit, err := organizationrules.CodeIdentity(ctx, project)
				if err != nil {
					return err
				}
				return printJSON(cmd.OutOrStdout(), map[string]string{"codeHash": hash, "commit": commit})
			}
			if inputPath == "" || configPath == "" {
				return errors.New("--test-inputs and --configuration are required; missing inputs cannot pass")
			}
			var sourceErr error
			rulesPath, sourceErr = resolveCommandRules(ctx, project, rulesPath)
			if sourceErr != nil {
				return sourceErr
			}
			if auditPath == "" {
				auditPath = filepath.Join(project, ".observe/otel-audit.json")
			}
			if output == "" {
				output = filepath.Join(project, ".observe/otel-verify.json")
			}
			if instrumentationOutput == "" {
				instrumentationOutput = filepath.Join(project, ".observe/otel-instrumentation.json")
			}
			if sameCommandPath(output, instrumentationOutput) {
				return errors.New("report outputs must differ from each other")
			}
			inputPaths := []string{rulesPath, auditPath, inputPath, configPath}
			if source := readRulesSource(rulesPath); source != nil && source.Mode == "local" && source.Path != "" {
				inputPaths = append(inputPaths, source.Path)
			}
			for _, input := range inputPaths {
				if sameCommandPath(input, output) || sameCommandPath(input, instrumentationOutput) {
					return errors.New("report outputs must differ from every input")
				}
			}
			file, inventory, existing, bindings, err := loadOrganizationInputs(ctx, project, rulesPath, auditPath, inputPath, configPath)
			if err != nil {
				return err
			}
			labels, err := organizationrules.FindingLabels(auditPath, organizationrules.ReportRoot(project, auditPath))
			if err != nil {
				return err
			}
			var inputs organizationrules.TestInputs
			var config organizationrules.RuntimeConfig
			if err := decodeRulesInput(inputPath, &inputs); err != nil {
				return err
			}
			if err := decodeRulesInput(configPath, &config); err != nil {
				return err
			}
			report := organizationrules.Plan(file, inventory, bindings)
			bindOrganizationFindingGroups(&report, existing)
			var previous struct {
				Organization organizationrules.Verification   `json:"organization_rules"`
				Guidance     organizationrules.GuidanceReport `json:"organization_guidance"`
			}
			if data, readErr := organizationrules.ReadReport(output, organizationrules.ReportRoot(project, output)); readErr == nil {
				if err := json.Unmarshal(data, &previous); err != nil {
					return fmt.Errorf("read resume report: %w", err)
				}
			} else if !errors.Is(readErr, os.ErrNotExist) {
				return readErr
			}
			prior := map[string]organizationrules.RequiredCheck{}
			for _, check := range previous.Organization.Checks {
				prior[check.ID] = check
			}
			for i := range report.Checks {
				if old, ok := prior[report.Checks[i].ID]; ok {
					report.Checks[i].Attempts = old.Attempts
				}
			}
			for i := range report.Guidance {
				for _, old := range previous.Organization.Guidance {
					if old.ID == report.Guidance[i].ID {
						report.Guidance[i].Attempts = old.Attempts
					}
				}
				for _, old := range previous.Guidance.Guidance {
					if old.ID == report.Guidance[i].ID {
						report.Guidance[i].Attempts = mergeGuidanceHistory(report.Guidance[i].Attempts, old.Attempts)
					}
				}
			}
			// An inventory that silently loses a previously required route cannot
			// make the old obligation disappear. Keep it visible for fresh audit
			// and code review rather than accepting fewer passing checks.
			targetKey := func(t organizationrules.Target) string {
				encoded, _ := json.Marshal([]string{t.ID, t.ServiceID, t.Service, t.Method, t.Route})
				return string(encoded)
			}
			currentTargets := map[string]bool{}
			for _, route := range inventory.Routes {
				currentTargets[targetKey(route)] = true
			}
			currentRules := map[string]organizationrules.Rule{}
			for _, rule := range file.Rules {
				currentRules[rule.ID] = rule
			}
			reviewed := map[string]bool{}
			for _, id := range config.ReviewedRemovedRoutes {
				reviewed[id] = true
			}
			for _, old := range previous.Organization.Checks {
				if slices.Contains(report.NotApplicableRules, old.Rule.ID) {
					continue
				}
				rule, currentRule := currentRules[old.Rule.ID]
				requiredCase := false
				for _, testCase := range rule.Cases {
					if testCase == old.Case {
						requiredCase = true
					}
				}
				if currentRule && requiredCase && old.Target.Route != "" && !currentTargets[targetKey(old.Target)] && !reviewed[old.Target.ID] {
					old.Blocked = "previously required route disappeared; refresh audit and confirm intended removal through code review"
					old.Attempts = nil
					report.Checks = append(report.Checks, old)
				}
			}
			persist := func(value organizationrules.Verification) error {
				if err := organizationrules.MergeSection(output, "organization_rules", value, organizationrules.ReportRoot(project, output)); err != nil {
					return err
				}
				if err := organizationrules.WriteReportHTMLAt(organizationrules.ReportRoot(project, output), output, value, labels); err != nil {
					return err
				}
				if err := writeOrganizationGuidanceAt(organizationrules.ReportRoot(project, output), output, value, labels); err != nil {
					return err
				}
				return writeOrganizationInstrumentationAt(organizationrules.ReportRoot(project, instrumentationOutput), instrumentationOutput, bindings, existing.Findings, value, labels)
			}
			if err := persist(report); err != nil {
				return err
			}
			run := organizationrules.Run
			if runtimeOnly {
				run = organizationrules.RunChecks
			}
			if err := run(ctx, project, &report, inputs, config, persist); err != nil {
				return err
			}
			_, _, _, current, err := loadOrganizationInputs(ctx, project, rulesPath, auditPath, inputPath, configPath)
			if err != nil {
				recordFinalVerificationReadFailure(&report, current, err)
			} else {
				report.Finish(current)
			}
			if err := persist(report); err != nil {
				return err
			}
			if err := printJSON(cmd.OutOrStdout(), report); err != nil {
				return err
			}
			if report.Status != "PASS" && report.Status != "REVIEWED" {
				return fmt.Errorf("organization checks %s; see %s", report.Status, output)
			}
			return nil
		}}
	root.Flags().StringVar(&project, "project", ".", "Application checkout")
	root.Flags().StringVar(&rulesPath, "rules", "", "Rules file (default: Studio .obstudio/rules.yaml)")
	root.Flags().StringVar(&auditPath, "audit", "", "Existing audit report with complete inventory")
	root.Flags().StringVar(&inputPath, "test-inputs", "", "Reviewed application and request inputs JSON")
	root.Flags().StringVar(&configPath, "configuration", "", "Reviewed verifier configuration JSON")
	root.Flags().StringVar(&output, "output", "", "Existing verification report to extend/resume")
	root.Flags().StringVar(&instrumentationOutput, "instrumentation-output", "", "Instrumentation report to extend")
	root.Flags().BoolVar(&codeOnly, "code-identity", false, "Print the code identity for audit before verification")
	var auditProject, auditRules, auditReport string
	var currentSourceOnly bool
	auditCmd := &cobra.Command{Use: "audit", Short: "Append organization-specific findings to the current audit inventory", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var sourceErr error
		auditRules, sourceErr = resolveCommandRules(ctx, auditProject, auditRules)
		if sourceErr != nil {
			return sourceErr
		}
		if auditReport == "" {
			auditReport = filepath.Join(auditProject, ".observe/otel-audit.json")
		}
		reportRoot := organizationrules.ReportRoot(auditProject, auditReport)
		data, err := readCommandFile(auditRules, organizationrules.MaxBytes)
		if err != nil {
			return err
		}
		file, err := organizationrules.Validate(data)
		if err != nil {
			return err
		}
		raw, err := organizationrules.ReadReportBounded(auditReport, reportRoot, 8<<20)
		if err != nil {
			return err
		}
		var report struct {
			Inventory    organizationrules.Inventory `json:"inventory"`
			Current      json.RawMessage             `json:"current_instrumentation"`
			Organization organizationAuditSection    `json:"organization_rules"`
			Verification json.RawMessage             `json:"verification"`
			Findings     []struct {
				Scenarios []string `json:"verification_scenarios"`
			} `json:"findings"`
		}
		if err := json.Unmarshal(raw, &report); err != nil {
			return err
		}
		code, commit, err := organizationrules.CodeIdentity(ctx, auditProject)
		if err != nil {
			return err
		}
		bindings := organizationrules.Bindings{Rules: file.Hash, Code: code, Commit: commit}
		section := report.Organization
		if currentSourceOnly {
			section.CurrentSource, err = compileOrganizationCurrentSource(auditProject, file, report.Inventory, report.Organization, bindings)
		} else {
			plan := organizationrules.PlanSourceAudit(file, report.Inventory, bindings)
			section, err = compileOrganizationSourceAudit(auditProject, file, plan, report.Current, report.Organization)
		}
		if err != nil {
			return err
		}
		finalCode, _, err := organizationrules.CodeIdentity(ctx, auditProject)
		if err != nil {
			return err
		}
		if finalCode != code {
			return errors.New("application changed during the source audit; rerun the audit")
		}
		sections := map[string]any{}
		if !currentSourceOnly {
			section.RulesSource = readRulesSource(auditRules)
			section.Discovery = &organizationSourceDiscovery{Complete: report.Inventory.Complete, Limitations: report.Inventory.Limitations}
			section.AuditFindings = organizationSelectionFindings(section)
			var retainedScenarios []string
			for _, finding := range report.Findings {
				retainedScenarios = append(retainedScenarios, finding.Scenarios...)
			}
			verification, err := linkOrganizationVerification(section, report.Verification, retainedScenarios...)
			if err != nil {
				return err
			}
			sections["verification"] = verification
		}
		sections["organization_rules"] = section
		if err := organizationrules.MergeSections(auditReport, sections, reportRoot); err != nil {
			return err
		}
		if currentSourceOnly {
			return printJSON(cmd.OutOrStdout(), section.CurrentSource)
		}
		interactive, err := renderOrganizationAudit(ctx, auditProject, auditReport)
		if err != nil {
			return err
		}
		if !interactive {
			if err := organizationrules.WriteReportHTMLAt(reportRoot, auditReport, section); err != nil {
				return err
			}
			if len(section.Guidance) > 0 {
				if err := organizationrules.WriteGuidanceReportHTMLAt(reportRoot, auditReport, organizationrules.GuidanceReport{Status: "not_assessed", Bindings: bindings, Guidance: section.Guidance}); err != nil {
					return err
				}
			}
		}
		return printJSON(cmd.OutOrStdout(), section)
	}}
	auditCmd.Flags().StringVar(&auditProject, "project", ".", "Application checkout")
	auditCmd.Flags().StringVar(&auditRules, "rules", "", "Organization rules file")
	auditCmd.Flags().StringVar(&auditReport, "audit", "", "Existing audit report")
	auditCmd.Flags().BoolVar(&currentSourceOnly, "current-source", false, "Refresh current source evidence while preserving the approved audit baseline")
	return []*cobra.Command{root, auditCmd}
}

func decodeRulesInput(path string, out any) error {
	data, err := readCommandFile(path, 8<<20)
	if err != nil {
		return err
	}
	// Reject misspelled settings rather than falling back to permissive defaults.
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

func loadOrganizationInputs(ctx context.Context, project, rulesPath, auditPath, inputPath, configPath string) (*organizationrules.File, organizationrules.Inventory, organizationAuditSection, organizationrules.Bindings, error) {
	var inventory organizationrules.Inventory
	var bindings organizationrules.Bindings
	rules, err := readCommandFile(rulesPath, organizationrules.MaxBytes)
	if err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	file, err := organizationrules.Validate(rules)
	if err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	file.RulesSource = readRulesSource(rulesPath)
	audit, err := organizationrules.ReadReportBounded(auditPath, organizationrules.ReportRoot(project, auditPath), 8<<20)
	if err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	var report struct {
		Inventory    organizationrules.Inventory `json:"inventory"`
		Organization organizationAuditSection    `json:"organization_rules"`
	}
	if err := json.Unmarshal(audit, &report); err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	var header map[string]json.RawMessage
	_ = json.Unmarshal(audit, &header)
	if len(header["inventory"]) == 0 || string(header["inventory"]) == "null" {
		return nil, inventory, organizationAuditSection{}, bindings, errors.New("audit report needs an inventory object containing applications, routes, complete, and codeHash; a bare inventory must be wrapped as {\"inventory\": {...}}")
	}
	inputs, err := readCommandFile(inputPath, 8<<20)
	if err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	config, err := readCommandFile(configPath, 8<<20)
	if err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	verifier, err := os.ReadFile(executable)
	if err != nil {
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	bindings = organizationrules.Bindings{Rules: file.Hash, Audit: organizationrules.Digest(audit), TestInputs: organizationrules.Digest(inputs), Configuration: organizationrules.Digest(config), Verifier: organizationrules.Digest(verifier)}
	code, commit, err := organizationrules.CodeIdentity(ctx, project)
	bindings.Code, bindings.Commit = code, commit
	if err != nil {
		if interrupted := ctx.Err(); interrupted != nil {
			return nil, inventory, organizationAuditSection{}, bindings, interrupted
		}
		return nil, inventory, organizationAuditSection{}, bindings, err
	}
	inventory, err = organizationRuntimeInventory(project, file, report.Inventory, report.Organization, bindings)
	if err != nil {
		return nil, inventory, report.Organization, bindings, err
	}
	return file, inventory, report.Organization, bindings, nil
}

func recordFinalVerificationReadFailure(report *organizationrules.Verification, current organizationrules.Bindings, err error) {
	interrupted := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	// Identity may stop after the other inputs have already been hashed.
	if current.Rules != "" && current.Code == "" {
		current.Code = report.Bindings.Code
		if current.Commit == "" {
			current.Commit = report.Bindings.Commit
		}
	}
	changed := current != (organizationrules.Bindings{}) && current != report.Bindings
	if changed {
		report.CurrentBindings = &current
	}
	if report.Status != "FAIL" || !interrupted || changed {
		report.Status = "BLOCKED"
	}
	report.Reason = "final verification inputs could not be read: " + err.Error()
	report.NotApplicableRules = nil
	if interrupted && !changed && len(report.Checks) == 0 {
		return
	}
	report.ChecksStatus, report.ChecksReason = report.Status, report.Reason
}
