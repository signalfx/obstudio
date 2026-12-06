package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func newRulesReviewCmd() *cobra.Command {
	var project, rules, agent string
	cmd := &cobra.Command{Use: "review", Short: "Review written organization rules against current source with evidence", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if agent != "codex" && agent != "claude-code" {
			return errors.New("select --agent codex or claude-code")
		}
		var sourceErr error
		rules, sourceErr = resolveCommandRules(ctx, project, rules)
		if sourceErr != nil {
			return sourceErr
		}
		data, err := readCommandFile(rules, organizationrules.MaxBytes)
		if err != nil {
			return err
		}
		file, err := organizationrules.Validate(data)
		if err != nil {
			return err
		}
		if len(file.Guidance) == 0 {
			return errors.New("rules file contains no written guidance")
		}
		code, commit, err := organizationrules.CodeIdentity(ctx, project)
		if err != nil {
			return err
		}
		bindings := organizationrules.Bindings{Rules: file.Hash, Code: code, Commit: commit, Configuration: organizationrules.Digest([]byte(agent))}
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		verifier, err := os.ReadFile(executable)
		if err != nil {
			return err
		}
		bindings.Verifier = organizationrules.Digest(verifier)
		var items []organizationrules.GuidanceAssessment
		var previous struct {
			Guidance organizationrules.GuidanceReport `json:"organization_guidance"`
		}
		if data, err := organizationrules.ReadReport(filepath.Join(project, ".observe", "otel-instrumentation.json")); err == nil {
			if err := json.Unmarshal(data, &previous); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		prior := map[string][]organizationrules.GuidanceAttempt{}
		for _, g := range previous.Guidance.Guidance {
			prior[g.ID] = g.Attempts
		}
		for _, g := range file.Guidance {
			items = append(items, organizationrules.GuidanceAssessment{ID: g.ID, Text: g.Text, Review: g.Review, Attempts: prior[g.ID]})
		}
		items = organizationrules.ReviewGuidance(ctx, project, items, bindings, agent, nil)
		report := organizationrules.GuidanceReport{Status: organizationrules.SummarizeGuidance(items), Bindings: bindings, Guidance: items}
		invalidateChangedReviewRules(rules, file.Hash, &report)
		for _, name := range []string{"otel-instrumentation.json", "otel-verify.json"} {
			path := filepath.Join(project, ".observe", name)
			if err := organizationrules.MergeSection(path, "organization_guidance", report); err != nil {
				return err
			}
			if err := organizationrules.WriteGuidanceReportHTML(path, report); err != nil {
				return err
			}
			if err := updateOrganizationReviewSummary(path, report); err != nil {
				return err
			}
		}
		if err := printJSON(cmd.OutOrStdout(), report); err != nil {
			return err
		}
		if report.Status != "agent_reviewed" {
			return errors.New("written rules have unresolved concerns or missing evidence; see review report")
		}
		return nil
	}}
	cmd.Flags().StringVar(&project, "project", ".", "Application checkout")
	cmd.Flags().StringVar(&rules, "rules", "", "Organization rules file")
	cmd.Flags().StringVar(&agent, "agent", "", "Independent read-only coding agent: codex or claude-code")
	return cmd
}

func updateOrganizationReviewSummary(path string, review organizationrules.GuidanceReport) error {
	data, err := organizationrules.ReadReport(path)
	if err != nil {
		return err
	}
	var saved struct {
		Verification organizationrules.Verification `json:"organization_rules"`
	}
	if err = json.Unmarshal(data, &saved); err != nil {
		return err
	}
	v := &saved.Verification
	b, r := v.Bindings, review.Bindings
	if b.Code == "" || b.Code != r.Code || b.Rules != r.Rules || b.Commit != r.Commit || b.Verifier != r.Verifier {
		return nil
	}
	for i, old := range v.Guidance {
		for _, current := range review.Guidance {
			if current.ID != old.ID || current.Text != old.Text {
				continue
			}
			// Source review does not depend on runtime configuration. Bind its
			// result to this existing run without changing any runtime attempt.
			current.Bindings = b
			v.Guidance[i] = current
		}
	}
	if v.ChecksStatus != "BLOCKED" || v.ChecksReason == "" {
		v.Finish(b)
	}
	if err = organizationrules.MergeSection(path, "organization_rules", v); err != nil {
		return err
	}
	return organizationrules.WriteReportHTML(path, v)
}

func invalidateChangedReviewRules(path, expected string, report *organizationrules.GuidanceReport) {
	data, err := readCommandFile(path, organizationrules.MaxBytes)
	if err == nil && organizationrules.Digest(data) == expected {
		return
	}
	report.Status = "not_assessed"
	for i := range report.Guidance {
		g := &report.Guidance[i]
		g.Status = "not_assessed"
		g.Reason = "Rules changed during review; rerun with the current rules file"
		g.Evidence = []organizationrules.GuidanceEvidence{}
		g.Attempts = append(g.Attempts, organizationrules.GuidanceAttempt{Status: g.Status, Reason: g.Reason, Bindings: g.Bindings, Evidence: g.Evidence, At: time.Now().UTC()})
	}
}
