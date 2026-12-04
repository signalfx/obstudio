package main

import (
	"fmt"
	"path/filepath"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func newRulesEvidenceCmd() *cobra.Command {
	root := &cobra.Command{Use: "evidence", Short: "Record instrumentation results for basic CI checks"}
	var project, rules string
	create := &cobra.Command{Use: "create", Short: "Record codeHash and rulesHash for completed instrumentation results", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		var sourceErr error
		rules, sourceErr = resolveCommandRules(cmd.Context(), project, rules)
		if sourceErr != nil {
			return sourceErr
		}
		raw, err := readCommandFile(rules, organizationrules.MaxBytes)
		if err != nil {
			return err
		}
		file, err := organizationrules.Validate(raw)
		if err != nil {
			return err
		}
		evidence, err := organizationrules.CreateEvidence(cmd.Context(), project, file)
		if err != nil {
			return err
		}
		after, err := readCommandFile(rules, organizationrules.MaxBytes)
		if err != nil || organizationrules.Digest(after) != file.Hash {
			return fmt.Errorf("rules changed while recording evidence; rerun with current rules")
		}
		if err := organizationrules.WriteEvidence(project, evidence); err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), map[string]any{"status": "recorded", "path": filepath.Join(project, organizationrules.EvidencePath), "codeHash": evidence.CodeHash, "rulesHash": evidence.RulesHash})
	}}
	create.Flags().StringVar(&project, "project", ".", "Application checkout containing .observe results")
	create.Flags().StringVar(&rules, "rules", "", "Approved organization rules file")
	root.AddCommand(create)
	return root
}
