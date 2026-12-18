package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func TestRulesConnectionCommands(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	t.Setenv("RULES_CLI_TOKEN", "test-credential")
	raw, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "test-credential" {
			w.WriteHeader(401)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/user") {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write(raw)
	}))
	defer server.Close()
	project := t.TempDir()
	link := server.URL + "/org/policy/-/blob/main/rules.yaml"
	connected, err := runRulesCommand(t, "rules", "connections", "add", "--project", project, "--provider", "gitlab", "--server-url", server.URL, "--name", "Private rules", "--token-env", "RULES_CLI_TOKEN", "--url", link)
	if err != nil {
		t.Fatal(err)
	}
	id := connected["id"].(string)
	if _, found := connected["token"]; found {
		t.Fatal("token in command response")
	}
	listed, err := runRulesCommand(t, "rules", "connections", "list", "--project", project)
	if err != nil || len(listed["connections"].([]any)) != 1 {
		t.Fatal(listed, err)
	}
	if _, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "remote", "--url", link, "--connection", id); err != nil {
		t.Fatal(err)
	}
	doc, err := runRulesCommand(t, "rules", "resolve", "--project", project)
	if err != nil || doc["yaml"] != string(raw) {
		t.Fatal(doc, err)
	}
	if _, err := runRulesCommand(t, "rules", "connections", "test", id, "--url", link); err != nil {
		t.Fatal(err)
	}
	if _, err := runRulesCommand(t, "rules", "connections", "remove", id, "--project", project); err == nil {
		t.Fatal("removed selected connection")
	}
	t.Setenv("RULES_CLI_TOKEN", "expired")
	if _, err := runRulesCommand(t, "rules", "resolve", "--project", project); err == nil || strings.Contains(err.Error(), "expired") {
		t.Fatal("expired token accepted or exposed", err)
	}
	if _, err := runRulesCommand(t, "rules", "source", "--mode", "local", "--project", project); err != nil {
		t.Fatal(err)
	}
	if _, err := runRulesCommand(t, "rules", "connections", "remove", id, "--project", project); err != nil {
		t.Fatal(err)
	}
}

func TestRulesConnectionListKeepsRepositoriesWhenDocumentsFail(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", root)
	c := organizationrules.Connection{ID: strings.Repeat("a", 32), Name: "Repository", Provider: "gitlab", ServerURL: "https://gitlab.example.test", CredentialType: "private-token", TokenEnv: "RULES_CLI_TOKEN"}
	data, _ := json.Marshal(c)
	if err := os.WriteFile(filepath.Join(root, c.ID+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "documents"), []byte("unavailable"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := runRulesCommand(t, "rules", "connections", "list", "--project", t.TempDir())
	if err != nil || len(result["connections"].([]any)) != 1 || result["documentConnectionsError"] == nil {
		t.Fatal("Confluence failure hid repository connections", result, err)
	}
}

func TestRulesConnectionHelpOffersPATSetup(t *testing.T) {
	cmd := newRulesConnectionsCmd()
	output := &bytes.Buffer{}
	cmd.SetOut(output)
	cmd.SetArgs([]string{"add", "--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	help := output.String()
	if !strings.Contains(help, "personal access token") || !strings.Contains(help, "--token-env") || !strings.Contains(help, "--token-stdin") || strings.Contains(help, "--credential-type") {
		t.Fatal(help)
	}
}

func TestRulesOAuthLoginCancellationCleansUpPendingCallback(t *testing.T) {
	var provider *httptest.Server
	provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": provider.URL, "authorization_endpoint": provider.URL + "/authorize", "token_endpoint": provider.URL + "/token", "registration_endpoint": provider.URL + "/register", "code_challenge_methods_supported": []string{"S256"}})
		case "/.well-known/oauth-protected-resource/api/v4/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": provider.URL + "/api/v4/mcp", "authorization_servers": []string{provider.URL}})
		case "/register":
			fmt.Fprint(w, `{"client_id":"studio-test","token_endpoint_auth_method":"none"}`)
		default:
			t.Error("unexpected OAuth request", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	project := t.TempDir()
	sessions := &organizationrules.RulesOAuthSignIns{Listen: func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var callback string
	cmd := newRulesOAuthLoginCmd(&project, sessions, func(target string) error {
		authorize, _ := url.Parse(target)
		callback = authorize.Query().Get("redirect_uri")
		cancel()
		return nil
	})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	output, messages := &bytes.Buffer{}, &bytes.Buffer{}
	cmd.SetOut(output)
	cmd.SetErr(messages)
	cmd.SetArgs([]string{"--provider", "gitlab", "--url", provider.URL + "/org/rules/-/blob/main/rules.yaml"})
	if err := cmd.ExecuteContext(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	if callback == "" || !strings.Contains(messages.String(), "Complete sign-in") || output.Len() != 0 {
		t.Fatal("missing sign-in link or unexpected credentials", messages, output)
	}
	client := &http.Client{Timeout: time.Second}
	if response, err := client.Get(callback); err == nil {
		response.Body.Close()
		t.Fatal("canceled login left callback running")
	}
}

func TestCIPrivateRulesConnection(t *testing.T) {
	candidate, protected, revision := basicCIFixture(t)
	raw, err := os.ReadFile(filepath.Join(protected, "rules.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "gitlab")
	t.Setenv("OBSTUDIO_RULES_TOKEN_TYPE", "job-token")
	t.Setenv("OBSTUDIO_RULES_TOKEN", "job-credential")
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("JOB-TOKEN") != "job-credential" {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write(raw)
	}))
	defer server.Close()
	t.Setenv("OBSTUDIO_RULES_SERVER_URL", server.URL)
	if _, err := runRulesCommand(t, "rules", "source", "--project", protected, "--mode", "remote", "--url", server.URL+"/api/v4/projects/21/repository/files/rules.yaml/raw?ref=main"); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		cmd := newRulesCICmd()
		cmd.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, "--revision", revision})
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		return cmd.ExecuteContext(context.Background())
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_RULES_TOKEN", "denied")
	if err := run(); err == nil {
		t.Fatal("CI accepted inaccessible private rules")
	}
}
