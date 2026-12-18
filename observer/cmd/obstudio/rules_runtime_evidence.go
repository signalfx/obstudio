package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func newRulesRuntimeEvidenceCmd() *cobra.Command {
	var project, rules, cases, inputs, output string
	cmd := &cobra.Command{Use: "runtime-evidence", SilenceUsage: true, Args: cobra.NoArgs,
		Short: "Bind external OTLP captures to the checked-out code, approved rules and test inputs",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			if err := organizationrules.RequireCleanSource(ctx, project); err != nil {
				return err
			}
			code, revision, err := organizationrules.CodeIdentity(ctx, project)
			if err != nil {
				return err
			}
			rulesData, err := readCommandFile(rules, organizationrules.MaxBytes)
			if err != nil {
				return err
			}
			file, err := organizationrules.Validate(rulesData)
			if err != nil {
				return err
			}
			inputData, err := readCommandFile(inputs, 8<<20)
			if err != nil {
				return err
			}
			var requests organizationrules.TestInputs
			if err := organizationrules.DecodeRuntimeEvidence(inputData, &requests); err != nil {
				return fmt.Errorf("read test inputs: %w", err)
			}
			if len(requests.Requests) == 0 {
				return errors.New("test inputs must include approved requests")
			}
			raw, err := readCommandFile(cases, organizationrules.MaxRuntimeEvidenceBytes)
			if err != nil {
				return err
			}
			evidence := organizationrules.RuntimeEvidence{
				APIVersion: organizationrules.RuntimeEvidenceVersion, Platform: runtime.GOOS, Commit: revision,
				CodeHash: code, RulesHash: file.Hash, TestInputs: organizationrules.Digest(inputData),
			}
			if err := organizationrules.DecodeRuntimeEvidence(raw, &evidence.Cases); err != nil {
				return err
			}
			if len(evidence.Cases) == 0 {
				return errors.New("runtime evidence needs at least one captured test case")
			}
			currentCode, currentRevision, err := organizationrules.CodeIdentity(ctx, project)
			if err != nil || currentCode != code || currentRevision != revision {
				return errors.New("source changed while packaging runtime evidence")
			}
			encoded, err := json.Marshal(evidence)
			if err != nil {
				return err
			}
			encoded = append(encoded, '\n')
			if len(encoded) > organizationrules.MaxRuntimeEvidenceBytes {
				return errors.New("runtime evidence exceeds 16 MiB")
			}
			if output == "" {
				_, err := cmd.OutOrStdout().Write(encoded)
				return err
			}
			target, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return err
			}
			_, writeErr := target.Write(encoded)
			if err := errors.Join(writeErr, target.Close()); err != nil {
				_ = os.Remove(output)
				return err
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&project, "project", ".", "Exact application checkout used by the existing CI job")
	cmd.Flags().StringVar(&rules, "rules", "", "Approved rules YAML file")
	cmd.Flags().StringVar(&cases, "cases", "", "JSON array of captured test cases and their OTLP JSON export requests")
	cmd.Flags().StringVar(&inputs, "test-inputs", "", "Approved test-inputs.json used by the source check")
	cmd.Flags().StringVar(&output, "output", "", "New evidence file (default: JSON on stdout)")
	for _, flag := range []string{"rules", "cases", "test-inputs"} {
		_ = cmd.MarkFlagRequired(flag)
	}
	return cmd
}

func externalCIRuntime(candidate, protected, path string, file *organizationrules.File, revision, code string, expected []organizationrules.CIInstrumentationCheck) *organizationrules.CIRuntimeSummary {
	blocked := &organizationrules.CIRuntimeSummary{Status: "BLOCKED"}
	if err := validateCIPaths(candidate, filepath.Dir(path), []string{filepath.Base(path)}); err != nil {
		blocked.Reason = "Runtime evidence must be a downloaded file in a separate CI artifact directory"
		return blocked
	}
	raw, err := organizationrules.ReadReportBounded(path, filepath.Dir(path), organizationrules.MaxRuntimeEvidenceBytes)
	var evidence organizationrules.RuntimeEvidence
	if err != nil || organizationrules.DecodeRuntimeEvidence(raw, &evidence) != nil {
		blocked.Reason = "Runtime evidence is missing, invalid, or exceeds 16 MiB"
		return blocked
	}
	inputData, err := organizationrules.ReadReportBounded(filepath.Join(protected, "test-inputs.json"), protected, 8<<20)
	var inputs organizationrules.TestInputs
	if err != nil || organizationrules.DecodeRuntimeEvidence(inputData, &inputs) != nil {
		blocked.Reason = "External runtime verification needs the approved test-inputs.json"
		return blocked
	}
	bindings := organizationrules.Bindings{
		Commit: revision, Code: code, Rules: file.Hash, TestInputs: organizationrules.Digest(inputData),
	}
	return organizationrules.CheckExternalRuntime(evidence, inputs, bindings, file, expected)
}
