package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/skillpackage"
	"github.com/spf13/cobra"
)

func newRulesSourceCmd() *cobra.Command {
	var project, mode, remoteURL, repository, branch, path, localFile, connection, provider, agent, model, effort string
	cmd := &cobra.Command{Use: "source", Short: "Show or save local or remote rules source settings", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		w := organizationrules.NewWorkspace(project)
		if mode == "" {
			cfg, err := w.SourceConfig()
			if err != nil {
				return err
			}
			return printJSON(cmd.OutOrStdout(), cfg)
		}
		cfg := organizationrules.SourceConfig{Mode: mode, URL: remoteURL, Provider: provider, Agent: agent, Model: model, Effort: effort, Connection: connection, Repository: repository, Branch: branch, Path: path}
		if err := organizationrules.ValidateSourceConfig(cfg); err != nil {
			return err
		}
		if localFile != "" {
			if mode != "local" {
				return errors.New("--file is available in local mode; remote mode uses --url")
			}
			raw, err := readCommandFile(localFile, organizationrules.MaxBytes)
			if err != nil {
				return err
			}
			if _, _, err = skillpackage.ImportLocal(project, raw); err != nil {
				return err
			}
		} else if err := w.SetSource(cfg); err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), cfg)
	}}
	cmd.Flags().StringVar(&project, "project", ".", "Studio rules workspace")
	cmd.Flags().StringVar(&mode, "mode", "", "local or remote (omit to show current settings)")
	cmd.Flags().StringVar(&localFile, "file", "", "Import a local rules file when selecting local mode")
	cmd.Flags().StringVar(&remoteURL, "url", "", "Link to a rules file or document")
	cmd.Flags().StringVar(&provider, "provider", "", "Remote provider: github, gitlab, confluence, or url")
	cmd.Flags().StringVar(&agent, "agent", "", "Document conversion agent: codex or claude-code")
	cmd.Flags().StringVar(&model, "model", "", "Document conversion model; omit to use the coding agent's default")
	cmd.Flags().StringVar(&effort, "effort", "", "Document conversion effort; omit to use the coding agent setting")
	cmd.Flags().StringVar(&connection, "connection", "", "Saved repository or Confluence connection ID")
	cmd.Flags().StringVar(&repository, "repository", "", "Credential-free Git repository URL")
	cmd.Flags().StringVar(&branch, "branch", "", "Approved remote branch")
	cmd.Flags().StringVar(&path, "path", "", "Rules file path within the repository")
	_ = cmd.Flags().MarkHidden("repository")
	_ = cmd.Flags().MarkHidden("branch")
	_ = cmd.Flags().MarkHidden("path")
	return cmd
}

func newRulesResolveCmd() *cobra.Command {
	var project, studioURL string
	var setup, noBrowser bool
	var setupTimeout time.Duration
	var input organizationrules.LoadRequest
	cmd := &cobra.Command{Use: "resolve", Short: "Load rules once and return a fixed execution copy for this run", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if noBrowser && !setup {
			return errors.New("--no-browser requires --setup")
		}
		if setup && (rulesSetupInCI() || setupTimeout <= 0) {
			return errors.New("--setup needs an interactive run and a positive --setup-timeout; configure CI rules before running checks")
		}
		var doc organizationrules.Document
		var err error
		if studioURL != "" {
			if cmd.Flags().Changed("project") {
				return errors.New("choose --studio-url or --project, so setup and execution use one Studio")
			}
			err = requestRulesStudio(ctx, studioURL, "resolve", input, &doc)
		} else {
			doc, err = organizationrules.NewWorkspace(project).Load(ctx, input, "")
		}
		if setup && err != nil && doc.Setup != nil && doc.Setup.Status != "studio_mismatch" {
			doc, err = resolveRulesWithSetup(ctx, project, studioURL, input, doc, rulesSetupOptions{
				timeout: setupTimeout, noBrowser: noBrowser, output: cmd.ErrOrStderr(),
			}, defaultRulesSetupServices())
		}
		if err != nil {
			if doc.Setup != nil {
				doc.SourceError = err.Error()
				if outputErr := printJSON(cmd.OutOrStdout(), doc); outputErr != nil {
					return outputErr
				}
			}
			return err
		}
		return printJSON(cmd.OutOrStdout(), doc)
	}}
	cmd.Flags().StringVar(&project, "project", ".", "Studio rules workspace")
	cmd.Flags().StringVar(&studioURL, "studio-url", "", "Use the running Studio's settings instead of a local folder")
	cmd.Flags().BoolVar(&input.Required, "required", false, "Require organization rules before continuing")
	cmd.Flags().StringVar(&input.ExpectedStudioID, "expected-studio", "", "Studio ID returned before setup; reject a different Studio")
	cmd.Flags().BoolVar(&setup, "setup", false, "Start or reuse Studio for missing rules setup, then resume after configuration")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "With --setup, print the setup link instead of opening a browser")
	cmd.Flags().DurationVar(&setupTimeout, "setup-timeout", 15*time.Minute, "Maximum time to wait for rules setup")
	return cmd
}

func newRulesStatusCmd() *cobra.Command {
	var project, studioURL string
	cmd := &cobra.Command{Use: "status", Short: "Show rules setup and Studio identity without downloading rules", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		var status organizationrules.Setup
		if studioURL == "" {
			status = organizationrules.NewWorkspace(project).SetupStatus("")
		} else {
			if cmd.Flags().Changed("project") {
				return errors.New("choose --studio-url or --project, so setup and execution use one Studio")
			}
			if err := requestRulesStudio(cmd.Context(), studioURL, "status", nil, &status); err != nil {
				return err
			}
		}
		return printJSON(cmd.OutOrStdout(), status)
	}}
	cmd.Flags().StringVar(&project, "project", ".", "Studio rules workspace, which may differ from the application folder")
	cmd.Flags().StringVar(&studioURL, "studio-url", "", "Use the running Studio's settings instead of a local folder")
	return cmd
}

func requestRulesStudio(ctx context.Context, base, action string, input, result any) error {
	normalized, err := normalizeSharedURL(base, "Studio URL")
	if err != nil {
		return err
	}
	u, _ := url.Parse(normalized)
	u.Path, u.RawPath, u.RawQuery = "/api/organization/rules/"+action, "", ""
	var body io.Reader
	method := http.MethodGet
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body, method = bytes.NewReader(raw), http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Obstudio-Browser-Request", "1")
	timeout := 60 * time.Second
	if action == "resolve" {
		timeout = 0
	}
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("Studio redirected; check the selected Studio URL")
	}}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("cannot reach the selected Studio; keep its URL and retry when it is available")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8*organizationrules.MaxBytes+1))
	if err != nil || len(raw) > 8*organizationrules.MaxBytes {
		return errors.New("Studio returned an incomplete response")
	}
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &failure) == nil && failure.Error != "" {
			return errors.New(failure.Error)
		}
		if resp.StatusCode != http.StatusUnprocessableEntity {
			return fmt.Errorf("Studio rules request failed (HTTP %d)", resp.StatusCode)
		}
	}
	if err := json.Unmarshal(raw, result); err != nil {
		return errors.New("Studio returned an invalid response; update Studio and retry")
	}
	if doc, ok := result.(*organizationrules.Document); ok {
		if doc.Setup == nil {
			return errors.New("Studio needs an update to support rules setup and retry")
		}
		if doc.SourceError != "" {
			return errors.New(doc.SourceError)
		}
	} else if status, ok := result.(*organizationrules.Setup); ok && (status.StudioID == "" || status.StudioFolder == "") {
		return errors.New("Studio needs an update to support rules setup and retry")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Studio rules request failed (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// An explicit --rules is already a selected execution input. Only a standalone
// command without that input resolves the workspace's configured source.
func resolveCommandRules(ctx context.Context, project, explicit string) (string, error) {
	if explicit != "" {
		if readRulesSource(explicit) != nil {
			return explicit, nil
		}
		raw, err := readCommandFile(explicit, organizationrules.MaxBytes)
		if err != nil {
			return "", err
		}
		source := &organizationrules.RulesSource{Mode: "local", Path: explicit, FetchedAt: time.Now().UTC()}
		doc, err := organizationrules.NewWorkspace(project).Snapshot(raw, source)
		return doc.Path, err
	}
	doc, err := organizationrules.NewWorkspace(project).Resolve(ctx)
	if err != nil {
		return "", err
	}
	if !doc.Exists {
		return "", errors.New("no organization rules saved; import a file or configure a remote source")
	}
	return doc.Path, nil
}

func readRulesSource(path string) *organizationrules.RulesSource {
	var source organizationrules.RulesSource
	if decodeRulesInput(path+".source.json", &source) != nil {
		return nil
	}
	return &source
}
