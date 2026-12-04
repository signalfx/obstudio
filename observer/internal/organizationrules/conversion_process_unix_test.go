//go:build !windows

package organizationrules

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConversionCancellationKillsDescendantsAndBoundsWait(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "orphan-wrote")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", `(sleep 1; echo orphan > "$1") & wait`, "test", marker)
	cmd.Stdout = &boundedOutput{limit: 1024}
	cmd.Stderr = &boundedDiagnostics{}
	boundConversionProcess(cmd)
	start := time.Now()
	if err := cmd.Run(); err == nil {
		t.Fatal("expected cancellation")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("cancellation waited for child pipe holders")
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("descendant survived cancellation")
	}
}

func TestAgentDraftModelReadsBothAgentFormatsAndSanitizesFailures(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("PATH", directory)
	t.Setenv("CODEX_HOME", t.TempDir())
	script := `#!/bin/sh
output=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--output-last-message" ]; then shift; output="$1"; fi
  shift
done
/bin/cat >/dev/null
if [ -n "$output" ]; then
  printf '{"units":[],"informational":[]}' > "$output"
else
  printf '{"type":"result","subtype":"success","structured_output":{"units":[],"informational":[]}}'
fi
`
	for _, name := range []string{"codex", "claude"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, agent := range []string{"codex", "claude-code"} {
		data, err := AgentDraftModel(context.Background(), agent, "untrusted source")
		if err != nil || string(data) != `{"units":[],"informational":[]}` {
			t.Fatal(agent, string(data), err)
		}
	}
	if err := os.WriteFile(filepath.Join(directory, "codex"), []byte("#!/bin/sh\nprintf 'authentication failed: PRIVATE-SECRET' >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := AgentDraftModel(context.Background(), "codex", "untrusted source")
	if err == nil || err.Error() != "agent_failed:auth" || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("leaked diagnostics or lost auth classification", err)
	}
	if err := os.WriteFile(filepath.Join(directory, "codex"), []byte("#!/bin/sh\n/bin/sleep 5 & wait\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = AgentDraftModel(ctx, "codex", "untrusted source")
	if err == nil || err.Error() != "agent_deadline" {
		t.Fatal("deadline was not distinguished", err)
	}
}
