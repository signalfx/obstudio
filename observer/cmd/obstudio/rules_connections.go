package main

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func newRulesConnectionsCmd() *cobra.Command {
	var project string
	root := &cobra.Command{Use: "connections", Short: "Manage private rules connections"}
	root.PersistentFlags().StringVar(&project, "project", ".", "Studio rules workspace")
	store := func() (*organizationrules.ConnectionStore, error) {
		return organizationrules.NewWorkspace(project).Connections()
	}
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, Short: "List connections without credentials", RunE: func(cmd *cobra.Command, _ []string) error {
		s, err := store()
		if err != nil {
			return err
		}
		connections, err := s.List()
		if err != nil {
			return err
		}
		documents, err := organizationrules.NewWorkspace(project).Documents()
		if err != nil {
			return err
		}
		pages, err := documents.List()
		if err != nil {
			return printJSON(cmd.OutOrStdout(), map[string]any{"connections": connections, "documentConnections": []organizationrules.DocumentConnection{}, "documentConnectionsError": err.Error()})
		}
		return printJSON(cmd.OutOrStdout(), map[string]any{"connections": connections, "documentConnections": pages})
	}}
	var input organizationrules.ConnectionInput
	var rulesURL string
	var tokenStdin bool
	add := &cobra.Command{Use: "add", Args: cobra.NoArgs, Short: "Test a rules file and save its PAT connection", RunE: func(cmd *cobra.Command, _ []string) error {
		s, err := store()
		if err != nil {
			return err
		}
		if tokenStdin {
			raw, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 8193))
			if err != nil {
				return errors.New("cannot read token from standard input")
			}
			if len(raw) > 8192 {
				return errors.New("repository token exceeds the size limit")
			}
			input.Token = string(raw)
		}
		connection, err := s.Save(cmd.Context(), input, rulesURL)
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), connection)
	}}
	add.Flags().StringVar(&input.ID, "id", "", "Existing connection ID when replacing its token")
	add.Flags().StringVar(&input.Name, "name", "", "Connection name")
	add.Flags().StringVar(&input.Provider, "provider", "", "github or gitlab")
	add.Flags().StringVar(&input.ServerURL, "server-url", "", "Provider server URL, including an enterprise path prefix if used")
	add.Flags().StringVar(&input.CredentialType, "credential-type", "", "Existing connection's credential header")
	_ = add.Flags().MarkHidden("credential-type")
	add.Flags().StringVar(&input.TokenEnv, "token-env", "", "Read the personal access token from this environment variable")
	add.Flags().BoolVar(&tokenStdin, "token-stdin", false, "Read a personal access token from stdin and save it in the system credential store")
	add.Flags().StringVar(&rulesURL, "url", "", "Rules file URL used to verify repository access")
	var testURL string
	test := &cobra.Command{Use: "test ID", Args: cobra.ExactArgs(1), Short: "Read the configured file using a saved connection", RunE: func(cmd *cobra.Command, args []string) error {
		if testURL == "" {
			if cfg, err := organizationrules.NewWorkspace(project).SourceConfig(); err == nil {
				testURL = cfg.URL
			}
		}
		result, err := organizationrules.NewWorkspace(project).TestStoredConnection(cmd.Context(), args[0], testURL)
		if err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), result)
	}}
	test.Flags().StringVar(&testURL, "url", "", "Rules file URL")
	remove := &cobra.Command{Use: "remove ID", Args: cobra.ExactArgs(1), Short: "Remove a connection and its stored token", RunE: func(cmd *cobra.Command, args []string) error {
		workspace := organizationrules.NewWorkspace(project)
		cfg, err := workspace.SourceConfig()
		if err != nil {
			return err
		}
		if cfg.Connection == args[0] {
			return errors.New("select another rules connection before removing this one")
		}
		if err := workspace.RemoveStoredConnection(args[0]); err != nil {
			return err
		}
		return printJSON(cmd.OutOrStdout(), map[string]string{"status": "removed"})
	}}
	root.AddCommand(list, add, test, remove, newRulesOAuthLoginCmd(&project, &organizationrules.RulesOAuthSignIns{}, openRulesSetupURL))
	return root
}

func newRulesOAuthLoginCmd(project *string, sessions *organizationrules.RulesOAuthSignIns, open func(string) error) *cobra.Command {
	var input organizationrules.RulesOAuthInput
	var noBrowser bool
	cmd := &cobra.Command{Use: "login", Args: cobra.NoArgs, Short: "Sign in using CIMD or dynamic client registration", RunE: func(cmd *cobra.Command, _ []string) error {
		workspace := organizationrules.NewWorkspace(*project)
		status, err := sessions.Start(cmd.Context(), input, workspace)
		if err != nil {
			return err
		}
		defer sessions.Cancel(status.ID)
		fmt.Fprintln(cmd.ErrOrStderr(), "Complete sign-in in your browser:", status.AuthorizationURL)
		if !noBrowser {
			if err := open(status.AuthorizationURL); err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), "Open the link above to continue sign-in.")
			}
		}
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-cmd.Context().Done():
				return cmd.Context().Err()
			case <-ticker.C:
				result, err := sessions.Poll(cmd.Context(), status.ID, workspace)
				if err != nil {
					return err
				}
				if result.Status == "complete" {
					return printJSON(cmd.OutOrStdout(), result.Connection)
				}
			}
		}
	}}
	cmd.Flags().StringVar(&input.Provider, "provider", "", "github, gitlab, or confluence")
	cmd.Flags().StringVar(&input.URL, "url", "", "Rules file or Confluence page URL used to verify access")
	cmd.Flags().StringVar(&input.Connection, "connection", "", "Existing OAuth connection ID to reconnect")
	cmd.Flags().StringVar(&input.ServerURL, "server-url", "", "Repository server URL when it uses a path prefix")
	cmd.Flags().StringVar(&input.ClientMetadataURL, "client-metadata-url", "", "Public HTTPS client metadata URL for CIMD; also accepts OBSTUDIO_OAUTH_CLIENT_METADATA_URL")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Print the sign-in link without opening a browser")
	_ = cmd.MarkFlagRequired("provider")
	_ = cmd.MarkFlagRequired("url")
	return cmd
}
