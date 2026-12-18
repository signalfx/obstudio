package organizationrules

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesChildEnvironmentRemovesSelectedConnectionCredentials(t *testing.T) {
	project := t.TempDir()
	storeDir := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", storeDir)
	id := strings.Repeat("a", 32)
	metadata := Connection{ID: id, Name: "CI rules", Provider: "gitlab", ServerURL: "https://gitlab.example.test", CredentialType: "private-token", TokenEnv: "SELECTED_RULES_SECRET"}
	data, _ := json.Marshal(metadata)
	if err := os.WriteFile(filepath.Join(storeDir, id+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	policy := NewWorkspace(project)
	if err := policy.SetSource(SourceConfig{Mode: "remote", URL: "https://gitlab.example.test/org/policy/-/blob/main/rules.yaml", Connection: id}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SELECTED_RULES_SECRET", "selected_rules_secret", "OBSTUDIO_RULES_TOKEN", "CI_JOB_TOKEN", "RULES_READ_TOKEN", "OBSTUDIO_CONFLUENCE_TOKEN", "ATLASSIAN_CLIENT_SECRET"} {
		t.Setenv(name, "retrieval-only")
	}
	t.Setenv("UNRELATED_AGENT_SETTING", "preserved")
	filtered, err := rulesChildEnvironment("", os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	environment := strings.Join(filtered, "\n")
	for _, name := range []string{"SELECTED_RULES_SECRET=", "selected_rules_secret=", "OBSTUDIO_RULES_", "CI_JOB_TOKEN=", "RULES_READ_TOKEN=", "OBSTUDIO_CONFLUENCE_TOKEN=", "ATLASSIAN_CLIENT_SECRET="} {
		if strings.Contains(environment, name) {
			t.Fatalf("child environment contains %s", name)
		}
	}
	if !strings.Contains(environment, "UNRELATED_AGENT_SETTING=preserved") {
		t.Fatal("unrelated agent setting was removed")
	}
}

func TestRulesChildEnvironmentIsolatesOAuthFailuresAndBlocksUnreadableMetadata(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", root)
	id := strings.Repeat("b", 32)
	path := filepath.Join(root, id+".json")
	if err := os.WriteFile(path, []byte(`{"tokenEnv":"CUSTOM_POLICY_KEY"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "oauth"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret", "custom_policy_key=secret", "AGENT_AUTH=preserved"})
	if err != nil || strings.Join(env, "\n") != "AGENT_AUTH=preserved" {
		t.Fatal("OAuth directory failure prevented token isolation", env, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret"}); err == nil || env != nil {
		t.Fatal("uninspectable credentials reached a child", env, err)
	}
	if _, err := auditedGoEnvironment(context.Background(), filepath.Join(root, "must-not-run")); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatal("Go command was not stopped by credential discovery", err)
	}
}

func TestRulesChildEnvironmentRemovesOAuthEnvironmentCredentials(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", root)
	if err := os.Mkdir(filepath.Join(root, "oauth"), 0700); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("c", 32)
	if err := os.WriteFile(filepath.Join(root, "oauth", id+".json"), []byte(`{"credentialType":"oauth","tokenEnv":"POLICY_OAUTH_SECRET"}`), 0600); err != nil {
		t.Fatal(err)
	}
	env, err := rulesChildEnvironment("", []string{"POLICY_OAUTH_SECRET=secret", "policy_oauth_secret=secret", "AGENT_AUTH=preserved"})
	if err != nil || strings.Join(env, "\n") != "AGENT_AUTH=preserved" {
		t.Fatal("OAuth environment credential reached a child", env, err)
	}
}

func TestRulesChildEnvironmentRejectsNullConnectionMetadata(t *testing.T) {
	for _, directory := range []string{"", "oauth"} {
		t.Run(directory, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", root)
			metadataRoot := filepath.Join(root, directory)
			if err := os.MkdirAll(metadataRoot, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(metadataRoot, strings.Repeat("a", 32)+".json")
			for _, content := range []string{"null", "[]", `"metadata"`} {
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				if env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret"}); err == nil || env != nil {
					t.Fatalf("invalid metadata %s allowed a child environment: %v, %v", content, env, err)
				}
			}
			if err := os.WriteFile(path, []byte(`{"tokenEnv":"CUSTOM_POLICY_KEY"}`), 0600); err != nil {
				t.Fatal(err)
			}
			env, err := rulesChildEnvironment("", []string{"CUSTOM_POLICY_KEY=secret", "AGENT_AUTH=preserved"})
			if err != nil || strings.Join(env, "\n") != "AGENT_AUTH=preserved" {
				t.Fatal("valid metadata did not isolate credentials", env, err)
			}
		})
	}
}
