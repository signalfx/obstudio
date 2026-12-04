package organizationrules

import (
	"path/filepath"
	"strings"
)

func rulesChildEnvironment(configuration string, source []string) []string {
	environment := make([]string, 0, len(source))
	credentialNames := map[string]bool{"RULES_READ_TOKEN": true, "CI_JOB_TOKEN": true}
	policy := NewWorkspace(filepath.Dir(configuration))
	if store, err := policy.Connections(); err == nil {
		if connections, err := store.List(); err == nil {
			for _, connection := range connections {
				if connection.TokenEnv != "" {
					credentialNames[strings.ToUpper(connection.TokenEnv)] = true
				}
			}
		}
	}
	for _, entry := range source {
		name, _, _ := strings.Cut(entry, "=")
		if !rulesCredentialName(name) && !credentialNames[strings.ToUpper(name)] {
			environment = append(environment, entry)
		}
	}
	return environment
}

func rulesCredentialName(name string) bool {
	name = strings.ToUpper(name)
	return strings.HasPrefix(name, "OBSTUDIO_RULES_") || name == "RULES_READ_TOKEN" || name == "CI_JOB_TOKEN" || name == "OBSTUDIO_CONFLUENCE_TOKEN" || name == "ATLASSIAN_CLIENT_SECRET"
}
