package organizationrules

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func rulesChildEnvironment(configuration string, source []string) ([]string, error) {
	environment := make([]string, 0, len(source))
	credentialNames := map[string]bool{"RULES_READ_TOKEN": true, "CI_JOB_TOKEN": true}
	policy := NewWorkspace(filepath.Dir(configuration))
	store, err := policy.Connections()
	if err != nil {
		return nil, err
	}
	// Inspect token names without relying on OAuth registration or token refresh.
	for _, root := range []string{store.Root, filepath.Join(store.Root, "oauth")} {
		if info, err := os.Stat(root); err == nil && !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil && !os.IsNotExist(err) {
			return nil, errors.New("cannot inspect rules credentials before starting a child process")
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || !connectionIDPattern.MatchString(strings.TrimSuffix(entry.Name(), ".json")) {
				continue
			}
			var metadata *struct{ TokenEnv string }
			raw, err := readConnectionMetadata(root, entry.Name())
			if err != nil || json.Unmarshal(raw, &metadata) != nil || metadata == nil {
				return nil, errors.New("cannot inspect rules credentials before starting a child process")
			}
			if metadata.TokenEnv != "" {
				credentialNames[strings.ToUpper(metadata.TokenEnv)] = true
			}
		}
	}
	for _, entry := range source {
		name, _, _ := strings.Cut(entry, "=")
		if !rulesCredentialName(name) && !credentialNames[strings.ToUpper(name)] {
			environment = append(environment, entry)
		}
	}
	return environment, nil
}

func rulesCredentialName(name string) bool {
	name = strings.ToUpper(name)
	return strings.HasPrefix(name, "OBSTUDIO_RULES_") || name == "RULES_READ_TOKEN" || name == "CI_JOB_TOKEN" || name == "OBSTUDIO_CONFLUENCE_TOKEN" || name == "ATLASSIAN_CLIENT_SECRET"
}
