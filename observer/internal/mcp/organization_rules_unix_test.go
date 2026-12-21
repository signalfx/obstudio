//go:build !windows

package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/agenttest"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/store"
)

func TestOrganizationRulesMCPConversionForwardsModelAndEffort(t *testing.T) {
	const source = "The proposed editor must display YAML syntax."
	const intent = `{"kind":"design","reason":"This is an editor design requirement","evidence":["The proposed editor must display YAML syntax."]}`
	for _, agent := range []string{"codex", "claude-code"} {
		t.Run(agent, func(t *testing.T) {
			directory := t.TempDir()
			arguments := filepath.Join(directory, "arguments")
			t.Setenv("ARGUMENTS_PATH", arguments)
			t.Setenv("CODEX_HOME", t.TempDir())
			path := filepath.Join(directory, "agent")
			script := "#!/bin/sh\n"
			if agent == "codex" {
				script += agenttest.CodexPreflight
			}
			script += "printf '%s\\n' \"$@\" >\"$ARGUMENTS_PATH\"\noutput=\"\"\nwhile [ \"$#\" -gt 0 ]; do\n if [ \"$1\" = \"--output-last-message\" ]; then shift; output=\"$1\"; fi\n shift\ndone\n/bin/cat >/dev/null\n"
			if agent == "codex" {
				t.Setenv("OBSTUDIO_CODEX_PATH", path)
				script += "printf '%s' '" + intent + "' >\"$output\"\n"
			} else {
				t.Setenv("OBSTUDIO_CLAUDE_PATH", path)
				script += "printf '%s' '" + `{"type":"result","subtype":"success","structured_output":` + intent + "}'\n"
			}
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			workspace := organizationrules.NewWorkspace(t.TempDir())
			request, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "observer_organization_rules_convert", "arguments": map[string]any{"agent": agent, "model": "selected-model", "effort": "medium", "format": "text", "text": source}}})
			output := callRulesStdio(t, store.New(), workspace, string(request)+"\n")
			draft := workspace.Conversion()
			if draft == nil || draft.Status != "no_requirements" || draft.Original != source || draft.Intent.Kind != "design" {
				t.Fatal("conversion did not consume the controlled agent result", string(output))
			}
			data, err := os.ReadFile(arguments)
			if err != nil {
				t.Fatal(err)
			}
			args := "\n" + string(data)
			if !strings.Contains(args, "\n--model\nselected-model\n") {
				t.Fatal("selected model was not passed to the coding agent", args)
			}
			wantEffort := "\n--effort\nmedium\n"
			if agent == "codex" {
				wantEffort = "\n-c\nmodel_reasoning_effort=\"medium\"\n"
			}
			if !strings.Contains(args, wantEffort) {
				t.Fatal("selected effort was not passed to the coding agent", args)
			}
			if doc, err := workspace.Read(); err != nil || doc.Exists {
				t.Fatal("draft conversion changed active rules", err)
			}
		})
	}
}
