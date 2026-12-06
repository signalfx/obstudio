package organizationrules

import (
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
	environment := strings.Join(rulesChildEnvironment("", os.Environ()), "\n")
	for _, name := range []string{"SELECTED_RULES_SECRET=", "selected_rules_secret=", "OBSTUDIO_RULES_", "CI_JOB_TOKEN=", "RULES_READ_TOKEN=", "OBSTUDIO_CONFLUENCE_TOKEN=", "ATLASSIAN_CLIENT_SECRET="} {
		if strings.Contains(environment, name) {
			t.Fatalf("child environment contains %s", name)
		}
	}
	if !strings.Contains(environment, "UNRELATED_AGENT_SETTING=preserved") {
		t.Fatal("unrelated agent setting was removed")
	}
}
