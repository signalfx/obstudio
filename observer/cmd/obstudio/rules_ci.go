package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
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
		actual, err := organizationrules.CurrentSourceRevision(cmd.Context(), candidate)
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
		if gate != "" && gate != "instrumentation" || config.CIGate != "" && config.CIGate != "instrumentation" {
			return errors.New("CI gates on instrumentation; remove the runtime gate setting and report runtime evidence separately")
		}
		selectedMode := mode
		if selectedMode == "" {
			selectedMode = config.CIMode
		}
		if selectedMode == "" {
			selectedMode = "basic"
		}
		if selectedMode != "basic" && selectedMode != "agent" {
			return errors.New("CI mode must be basic or agent; configure runtime verification separately")
		}

		sourceContext := cmd.Context()
		if selectedMode == "basic" {
			sourceContext = organizationrules.WithoutDocumentConversion(sourceContext)
		}
		selected, err := resolveCIRules(sourceContext, protected)
		if err != nil {
			report := organizationrules.CIGateReport{Mode: selectedMode, Status: "BLOCKED", Revision: commit,
				Instrumentation: &organizationrules.CIInstrumentationSummary{Status: "BLOCKED"},
				Issues:          []organizationrules.CIIssue{{Code: "rules_unavailable", Message: err.Error()}},
			}
			if writeErr := organizationrules.WriteCIGateReport(filepath.Join(protected, "organization-rules-ci.json"), report); writeErr != nil {
				return writeErr
			}
			return err
		}
		cmd.SetContext(context.WithValue(cmd.Context(), ciSourceKey{}, selected))
		return runInstrumentationRulesCI(cmd, candidate, protected, commit, selectedMode, runtimeEvidence, config)
	}}
	cmd.Long = "Validate a submitted source audit in basic mode or assess source when the audit is missing in agent mode. Instrumentation determines the merge result. Runtime verification is reported separately."
	cmd.Flags().StringVar(&candidate, "candidate", ".", "Read-only candidate checkout")
	cmd.Flags().StringVar(&protected, "protected-root", "", "Protected rules, audit, test inputs, configuration and output directory")
	cmd.Flags().StringVar(&commit, "commit", "", "Exact commit for the required check")
	cmd.Flags().StringVar(&commit, "revision", "", "Exact source revision (--commit remains supported)")
	cmd.Flags().StringVar(&mode, "mode", "", "basic validates a submitted source audit; agent can assess source when the audit is missing (default basic)")
	cmd.Flags().StringVar(&gate, "gate", "", "Select the instrumentation merge gate")
	cmd.Flags().StringVar(&runtimeEvidence, "runtime-evidence", "", "Downloaded CI runtime evidence file outside the candidate checkout")
	return cmd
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
