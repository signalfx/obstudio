package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func newRulesCICmd() *cobra.Command {
	var candidate, protected, commit, mode, gate, runtimeEvidence string
	cmd := &cobra.Command{Use: "ci", SilenceUsage: true, Short: "Check an exact source revision against approved organization rules", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		previous := cmd.Context()
		ctx, stop := signal.NotifyContext(previous, os.Interrupt, syscall.SIGTERM)
		defer stop()
		cmd.SetContext(ctx)
		defer cmd.SetContext(previous)
		if cmd.Flags().Changed("commit") && cmd.Flags().Changed("revision") {
			return errors.New("provide either --revision or --commit")
		}
		if err := organizationrules.ValidateSourceRevision(cmd.Context(), commit); err != nil {
			return err
		}
		if protected == "" {
			return errors.New("--protected-root is required and must come from protected pipeline configuration")
		}
		if err := validateCIPaths(candidate, protected, []string{"configuration.json"}); err != nil {
			return err
		}
		_, actual, err := organizationrules.CodeIdentity(cmd.Context(), candidate)
		if err != nil {
			return err
		}
		if actual != commit {
			return errors.New("candidate revision differs from the requested revision")
		}
		if err := requireCleanRulesCandidate(cmd.Context(), candidate); err != nil {
			return err
		}
		var config organizationrules.RuntimeConfig
		if err := decodeRulesInput(filepath.Join(protected, "configuration.json"), &config); err != nil {
			return err
		}
		if gate == "" {
			gate = config.CIGate
		}
		if gate != "" && gate != "instrumentation" && gate != "runtime" {
			return errors.New("CI gate must be instrumentation or runtime")
		}
		if runtimeEvidence != "" && gate != "instrumentation" {
			return errors.New("--runtime-evidence requires the instrumentation CI gate")
		}
		if mode == "" {
			mode = config.CIMode
		}
		if mode == "" {
			mode = "auto"
		}
		if mode == "auto" {
			mode = "basic"
			if config.ReviewAgent != "" || len(config.ReviewCommand) > 0 || len(config.SkillCommand) > 0 {
				mode = "agent"
			}
		}
		if mode == "runtime" && (config.ReviewAgent != "" || len(config.ReviewCommand) > 0 || len(config.SkillCommand) > 0) {
			mode = "agent"
		}

		resolve := func() (ciSourceSnapshot, error) {
			sourceContext := cmd.Context()
			if mode != "agent" {
				sourceContext = organizationrules.WithoutDocumentConversion(sourceContext)
			}
			selected, err := resolveCIRules(sourceContext, protected)
			if err != nil {
				report := organizationrules.CIGateReport{Mode: mode, Status: "BLOCKED", Revision: commit, Issues: []organizationrules.CIIssue{{Code: "rules_unavailable", Message: err.Error()}}}
				if writeErr := organizationrules.WriteCIGateReport(filepath.Join(protected, "organization-rules-ci.json"), report); writeErr != nil {
					return selected, writeErr
				}
			}
			return selected, err
		}

		if gate == "instrumentation" {
			if mode != "agent" && mode != "basic" && mode != "runtime" {
				return errors.New("CI mode must be runtime, basic, agent, or auto")
			}
			selected, err := resolve()
			if err != nil {
				return err
			}
			cmd.SetContext(context.WithValue(cmd.Context(), ciSourceKey{}, selected))
			return runInstrumentationRulesCI(cmd, candidate, protected, commit, mode, runtimeEvidence, config)
		}
		if mode == "basic" {
			selected, err := resolve()
			if err != nil {
				return err
			}
			cmd.SetContext(context.WithValue(cmd.Context(), ciSourceKey{}, selected))
			return runEvidenceRulesCI(cmd, candidate, protected, commit)
		}
		switch mode {
		case "runtime", "basic", "agent", "auto":
		default:
			return errors.New("CI mode must be runtime, basic, agent, or auto")
		}
		required := []string{"test-inputs.json", "configuration.json"}
		if mode != "agent" {
			required = append(required, "audit.json")
		}
		if err := validateCIPaths(candidate, protected, required); err != nil {
			return err
		}
		if config.Isolation != "container" {
			return errors.New("required CI checks require container isolation; process mode is local development only")
		}
		if runtime.GOOS != "linux" {
			return errors.New("required CI checks need a Linux Docker runner")
		}
		selected, err := resolve()
		if err != nil {
			return err
		}
		cmd.SetContext(context.WithValue(cmd.Context(), ciSourceKey{}, selected))
		return runRuntimeRulesCI(cmd, candidate, protected, commit, mode, config)
	}}
	cmd.Long = "Check an exact source revision against approved organization rules. When basic mode uses a submitted report, it checks the report against current source and rules. This check relies on the submitted target inventory and written-rule assessments."
	cmd.Flags().StringVar(&candidate, "candidate", ".", "Read-only candidate checkout")
	cmd.Flags().StringVar(&protected, "protected-root", "", "Protected rules, audit, test inputs, configuration and output directory")
	cmd.Flags().StringVar(&commit, "commit", "", "Exact commit for the required check")
	cmd.Flags().StringVar(&commit, "revision", "", "Exact source revision (--commit remains supported)")
	cmd.Flags().StringVar(&mode, "mode", "", "basic validates submitted reports; agent invokes audit and verification skills; auto selects from reviewer configuration; runtime remains available")
	cmd.Flags().StringVar(&gate, "gate", "", "Choose instrumentation or runtime enforcement")
	cmd.Flags().StringVar(&runtimeEvidence, "runtime-evidence", "", "Downloaded CI runtime evidence file outside the candidate checkout")
	return cmd
}

func runEvidenceRulesCI(cmd *cobra.Command, candidate, protected, revision string) error {
	raw, err := readCommandFile(ciRulesPath(cmd.Context(), protected), organizationrules.MaxBytes)
	if err != nil {
		return err
	}
	file, err := organizationrules.Validate(raw)
	if err != nil {
		return fmt.Errorf("approved rules are invalid: %w", err)
	}
	report := organizationrules.CheckEvidence(cmd.Context(), candidate, revision, file)

	after, err := readCommandFile(ciRulesPath(cmd.Context(), protected), organizationrules.MaxBytes)
	if err != nil || organizationrules.Digest(after) != file.Hash {
		report.Status = "BLOCKED"
		report.Issues = append(report.Issues, organizationrules.CIIssue{Code: "rules_changed", Message: "Approved rules changed while CI was running; rerun with the current rules"})
	}
	if err := requireCleanRulesCandidate(cmd.Context(), candidate); err != nil {
		report.Status = "BLOCKED"
		report.Issues = append(report.Issues, organizationrules.CIIssue{Code: "source_changed", Message: err.Error()})
	}
	path := filepath.Join(protected, "organization-rules-ci.json")
	if err := writeCISourceReport(cmd.Context(), path, report); err != nil {
		return err
	}
	if err := printJSON(cmd.OutOrStdout(), ciReportSource(cmd.Context(), report)); err != nil {
		return err
	}
	if report.Status != "PASS" && report.Status != "REVIEWED" {
		return fmt.Errorf("organization rules %s; see %s", report.Status, path)
	}
	return nil
}

func runRuntimeRulesCI(cmd *cobra.Command, candidate, protected, revision, mode string, config organizationrules.RuntimeConfig) error {
	raw, err := readCommandFile(ciRulesPath(cmd.Context(), protected), organizationrules.MaxBytes)
	if err != nil {
		return err
	}
	file, err := organizationrules.Validate(raw)
	if err != nil {
		return fmt.Errorf("approved rules are invalid: %w", err)
	}
	var skillWorkspace string
	var skillRuns []organizationrules.CISkillExecution
	if mode == "agent" {
		skillWorkspace, skillRuns, err = runAuditCISkill(cmd, candidate, protected, revision, config, "")
		if err != nil {
			report := organizationrules.CIGateReport{Mode: "agent", ReviewAgent: config.ReviewAgent, Revision: revision, RulesHash: file.Hash, RulesVersion: file.APIVersion, Status: "BLOCKED", Skills: skillRuns, Issues: []organizationrules.CIIssue{{Code: "audit_skill_incomplete", Message: err.Error()}}}
			path := filepath.Join(protected, "organization-rules-ci.json")
			if writeErr := writeCISourceReport(cmd.Context(), path, report); writeErr != nil {
				return writeErr
			}
			_ = printJSON(cmd.OutOrStdout(), ciReportSource(cmd.Context(), report))
			return fmt.Errorf("organization audit skill unfinished; see %s", path)
		}
	}
	for _, name := range []string{"otel-verify.json", "otel-verify.html", "otel-instrumentation.json", "otel-instrumentation.html", "organization-rules-ci.json", "organization-rules-ci.md"} {
		if err := os.Remove(filepath.Join(protected, name)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	verificationPath := filepath.Join(protected, "otel-verify.json")
	instrumentationPath := filepath.Join(protected, "otel-instrumentation.json")
	verify := newRulesExecutionCommandsWithOptions(true)[0]
	verify.SilenceErrors = true
	verify.SetOut(io.Discard)
	verify.SetErr(cmd.ErrOrStderr())
	verify.SetArgs([]string{"--project", candidate, "--rules", ciRulesPath(cmd.Context(), protected), "--audit", filepath.Join(protected, "audit.json"), "--test-inputs", filepath.Join(protected, "test-inputs.json"), "--configuration", filepath.Join(protected, "configuration.json"), "--output", verificationPath, "--instrumentation-output", instrumentationPath})
	runtimeErr := verify.ExecuteContext(cmd.Context())
	report := organizationrules.CIGateReport{Mode: mode, Skills: skillRuns, Revision: revision, RulesHash: file.Hash, RulesVersion: file.APIVersion, Status: "BLOCKED", Issues: []organizationrules.CIIssue{}}
	var document struct {
		Runtime organizationrules.Verification `json:"organization_rules"`
	}
	data, readErr := organizationrules.ReadReport(verificationPath, protected)
	if readErr != nil || json.Unmarshal(data, &document) != nil || document.Runtime.Bindings.Code == "" {
		report.Issues = append(report.Issues, organizationrules.CIIssue{Code: "runtime_unavailable", Message: "Fresh runtime verification did not produce a complete report"})
	} else {
		if mode == "agent" {
			result, assessments, skillErr := runVerifyCISkill(cmd.Context(), skillWorkspace, candidate, protected, revision, config)
			skillRuns = append(skillRuns, result)
			report = organizationrules.CheckRuntimeCISkills(cmd.Context(), candidate, revision, file, &document.Runtime, config.ReviewAgent, assessments)
			report.Mode = "agent"
			report.Skills = skillRuns
			if skillErr != nil {
				if report.Status != "FAIL" {
					report.Status = "BLOCKED"
				}
				report.Issues = append(report.Issues, organizationrules.CIIssue{Code: "verification_skill_incomplete", Message: skillErr.Error()})
			}
		} else {
			report = organizationrules.CheckRuntimeCI(cmd.Context(), candidate, revision, file, &document.Runtime)
		}

		_, _, existing, current, inputErr := loadOrganizationInputs(cmd.Context(), candidate, ciRulesPath(cmd.Context(), protected), filepath.Join(protected, "audit.json"), filepath.Join(protected, "test-inputs.json"), filepath.Join(protected, "configuration.json"))
		if inputErr != nil || current != document.Runtime.Bindings {
			report.Status = "BLOCKED"
			report.Issues = append(report.Issues, organizationrules.CIIssue{Code: "inputs_changed", Message: "Code, rules, audit, test inputs, configuration, or verifier changed during CI; rerun with current inputs"})
		} else {
			if document.Runtime.ChecksStatus != "BLOCKED" || document.Runtime.ChecksReason == "" {
				document.Runtime.Finish(current)
			}
			if err := organizationrules.MergeSection(verificationPath, "organization_rules", document.Runtime, protected); err != nil {
				return err
			}
			if err := organizationrules.WriteReportHTMLAt(protected, verificationPath, document.Runtime); err != nil {
				return err
			}
			if err := writeOrganizationGuidanceAt(protected, verificationPath, document.Runtime); err != nil {
				return err
			}
			if err := writeOrganizationInstrumentationAt(protected, instrumentationPath, current, existing.Findings, document.Runtime); err != nil {
				return err
			}
		}
		if runtimeErr != nil && (report.Runtime == nil || report.Runtime.Status != "PASS") && report.Status != "FAIL" {
			report.Status = "BLOCKED"
		}
	}
	if err := requireCleanRulesCandidate(cmd.Context(), candidate); err != nil {
		report.Status = "BLOCKED"
		report.Issues = append(report.Issues, organizationrules.CIIssue{Code: "source_changed", Message: err.Error()})
	}
	path := filepath.Join(protected, "organization-rules-ci.json")
	if err := writeCISourceReport(cmd.Context(), path, report); err != nil {
		return err
	}
	if err := printJSON(cmd.OutOrStdout(), ciReportSource(cmd.Context(), report)); err != nil {
		return err
	}
	if report.Status != "PASS" && report.Status != "REVIEWED" {
		return fmt.Errorf("organization rules %s; see %s", report.Status, path)
	}
	return nil
}

func requireCleanRulesCandidate(ctx context.Context, candidate string) error {
	return organizationrules.RequireCleanSource(ctx, candidate)
}

func validateCIPaths(candidate, protected string, required []string) error {
	project, err := filepath.Abs(candidate)
	if err != nil {
		return err
	}
	project, err = filepath.EvalSymlinks(project)
	if err != nil {
		return err
	}
	control, err := filepath.Abs(protected)
	if err != nil {
		return err
	}
	control, err = filepath.EvalSymlinks(control)
	if err != nil {
		return err
	}
	contained := func(parent, child string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if contained(project, control) || contained(control, project) {
		return errors.New("protected configuration and candidate must be separate directories")
	}
	for _, name := range required {
		path := filepath.Join(control, name)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("protected %s is missing: %w", name, err)
		}
		if !contained(control, resolved) {
			return fmt.Errorf("protected %s escapes protected configuration", name)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	if contained(project, executable) {
		return errors.New("verifier must be installed outside the candidate checkout from protected configuration")
	}
	return nil
}
