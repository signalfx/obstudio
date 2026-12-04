package organizationrules

import (
	"os"
	"strings"
)

func rulesChildEnvironment(configuration string) []string {
	environment := make([]string, 0, len(os.Environ()))
	credentialNames := map[string]bool{"RULES_READ_TOKEN": true, "CI_JOB_TOKEN": true}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(name, "OBSTUDIO_RULES_") && !credentialNames[name] {
			environment = append(environment, entry)
		}
	}
	return environment
}
