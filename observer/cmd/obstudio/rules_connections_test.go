package main

import (
	"bytes"
	"encoding/json"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesConnectionCommands(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	t.Setenv("RULES_CLI_TOKEN", "test-credential")
	raw, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
