package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func newRulesConvertCmd() *cobra.Command {
	var agent, model, effort, link, format string
	var timeout time.Duration
	cmd := &cobra.Command{Use: "convert [DOCUMENT]", Short: "Use a coding agent to draft rules from a document for review", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if (link == "") == (len(args) == 0) {
			return errors.New("provide a document file or --url")
		}
		if timeout < 0 {
			return errors.New("timeout must be zero or greater")
		}
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		ctx, err := organizationrules.WithConversionModel(ctx, model)
		if err != nil {
			return err
		}
		ctx, err = organizationrules.WithConversionEffort(ctx, effort)
		if err != nil {
			return err
		}
		var source organizationrules.SourceDocument
		if link != "" {
			var err error
			source, err = organizationrules.CommandDocumentReader(os.Getenv("OBSTUDIO_DOCUMENT_READER"))(ctx, link)
			if err != nil {
				return err
			}
		} else {
			data, err := readCommandFile(args[0], organizationrules.MaxDocumentBytes)
			if err != nil {
				return err
			}
			if format == "" {
				format = strings.TrimPrefix(filepath.Ext(args[0]), ".")
			}
			source = organizationrules.SourceDocument{Name: filepath.Base(args[0]), Format: format}
			switch strings.ToLower(format) {
			case "pdf", "docx":
				source.Data = data
			default:
				source.Content = string(data)
			}
		}
		result, err := organizationrules.Convert(ctx, agent, source, nil)
		if err != nil {
			return err
		}
		if err := printJSON(cmd.OutOrStdout(), result); err != nil {
			return err
		}
		if result.Coverage.Completeness == "partial" {
			return errors.New("conversion is partial; review returned requirements and retry unfinished batches")
		}
		return nil
	}}
	cmd.Flags().StringVar(&agent, "agent", "", "Selected signed-in coding agent: codex or claude-code")
	cmd.Flags().StringVar(&model, "model", "", "Model for this conversion; omit to use the coding agent's default")
	cmd.Flags().StringVar(&effort, "effort", "", "Effort for this conversion; omit to use the coding agent setting")
	cmd.Flags().StringVar(&link, "url", "", "Document link read through the configured document reader")
	cmd.Flags().StringVar(&format, "format", "", "text, md, html, adf, pdf or docx (default: file extension)")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "Optional total conversion limit; 0 waits until conversion finishes or is canceled")
	return cmd
}

func newRulesModelsCmd() *cobra.Command {
	var agent string
	cmd := &cobra.Command{Use: "models", Short: "List the selected coding agent's model choices", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		catalog, err := organizationrules.ListConversionModels(ctx, agent)
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), catalog)
	}}
	cmd.Flags().StringVar(&agent, "agent", "", "codex or claude-code")
	return cmd
}
