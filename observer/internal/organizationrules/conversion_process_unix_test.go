//go:build !windows

package organizationrules

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const codexPreflightFixture = `if [ "$1" = "app-server" ]; then
  read -r initialize
  printf '%s\n' '{"id":1,"result":{}}'
  read -r initialized
  read -r config
  printf '%s\n' '{"id":2,"result":{"config":{}}}'
  read -r requirements
  printf '%s\n' '{"id":3,"result":{"requirements":null}}'
  exit
fi
`

func TestGuidanceAttemptsRecordConfiguredAndSafeModeContexts(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	directory := t.TempDir()
	const decision = `{"reviews":[{"id":"G-PRIVACY","status":"concern","reason":"Request headers reach the logger","evidence":[{"path":"app.py","line":2,"quote":"logger.info(request.headers['Authorization'])"}]}]}`
	codex := directory + "/codex"
	script := "#!/bin/sh\n" + codexPreflightFixture + "output=\"\"\nwhile [ \"$#\" -gt 0 ]; do\n if [ \"$1\" = \"--output-last-message\" ]; then shift; output=\"$1\"; fi\n shift\ndone\n/bin/cat >/dev/null\n/bin/cat >\"$output\" <<'REVIEW_JSON'\n" + decision + "\nREVIEW_JSON\n"
	if err := os.WriteFile(codex, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	claude := directory + "/claude"
	script = "#!/bin/sh\ncase \" $* \" in *\" --safe-mode \"*) ;; *) exit 9;; esac\n/bin/cat >/dev/null\n/bin/cat <<'REVIEW_JSON'\n" + `{"type":"result","subtype":"success","structured_output":` + decision + "}\nREVIEW_JSON\n"
	if err := os.WriteFile(claude, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_CODEX_PATH", codex)
	t.Setenv("OBSTUDIO_CLAUDE_PATH", claude)
	t.Setenv("CODEX_HOME", t.TempDir())
	for agent, want := range map[string]string{"codex": "configured_codex", "claude-code": "claude_safe_mode"} {
		result := ReviewGuidance(context.Background(), root, items, bindings, agent, nil)
		if result[0].Status != "concern" || len(result[0].Attempts) != 1 {
			t.Fatal("review did not consume the launcher response", result)
		}
		attempt := result[0].Attempts[0]
		if attempt.Agent != agent || attempt.InstructionContext != want {
			t.Fatal("review lost its actual invocation context", attempt)
		}
	}
}

func TestClaudeSafeModeUnsupportedDoesNotFallBack(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	path := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\nprintf \"error: unknown option '--safe-mode' PRIVATE-DIAGNOSTIC\\n\" >&2\nexit 1\n"
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_CLAUDE_PATH", path)
	result := ReviewGuidance(context.Background(), root, items, bindings, "claude-code", nil)
	if result[0].Status != "not_assessed" || !strings.Contains(result[0].Reason, "supports --safe-mode") || strings.Contains(result[0].Reason, "PRIVATE-DIAGNOSTIC") {
		t.Fatal("unsupported isolation must remain unfinished with actionable feedback", result)
	}
	if code := safeConversionFailure(errors.New("agent_failed:isolation_unsupported")); code != "agent_failed:isolation_unsupported" {
		t.Fatal(code)
	}
}

func TestClaudeConversionReportsUnsupportedEffort(t *testing.T) {
	agent := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
case " $* " in *" --effort medium "*) ;; *) exit 9 ;; esac
printf '%s\n' "error: unknown option '--effort' PRIVATE-DIAGNOSTIC" >&2
exit 1
`
	if err := os.WriteFile(agent, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_CLAUDE_PATH", agent)
	ctx, err := WithConversionEffort(context.Background(), "medium")
	if err != nil {
		t.Fatal(err)
	}
	const clause = "Each HTTP route must record checkout.request.duration.\n\n"
	for _, paragraphs := range []int{1, conversionWholeIntentLimit/len(clause) + 2} {
		result, err := Convert(ctx, "claude-code", SourceDocument{Content: strings.Repeat(clause, paragraphs)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.YAML != "" || result.Coverage.Completeness != "partial" ||
			len(result.Issues) != 1 || !strings.Contains(result.Issues[0].Reason, "--effort") ||
			!strings.Contains(result.Issues[0].Reason, "Update Claude Code") {
			t.Fatalf("expected one actionable option error: %+v", result.Issues[:min(3, len(result.Issues))])
		}
		if len(result.Attempts) == 0 {
			t.Fatal("conversion never tried to start Claude Code")
		}
		for _, attempt := range result.Attempts {
			if attempt.Phase != "document_intent" || strings.Contains(attempt.Status, "PRIVATE-DIAGNOSTIC") {
				t.Fatal("startup rejection entered drafting or exposed diagnostics", attempt)
			}
		}
		for _, issue := range result.Issues {
			if strings.Contains(issue.Reason, "PRIVATE-DIAGNOSTIC") {
				t.Fatal("exposed process diagnostics", issue)
			}
		}
	}
}

func TestClaudeModelDiscoveryReportsUnsupportedOption(t *testing.T) {
	agent := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
case " $* " in *" --output-format stream-json "*) ;; *) exit 9 ;; esac
exec 0<&-
/bin/sleep 0.05
printf '%s\n' "error: unknown option '--no-chrome' PRIVATE-DIAGNOSTIC" >&2
exit 1
`
	if err := os.WriteFile(agent, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_CLAUDE_PATH", agent)
	catalog, err := ListConversionModels(context.Background(), "claude-code")
	if len(catalog.Models) != 0 || err == nil || !strings.Contains(err.Error(), "--no-chrome") ||
		!strings.Contains(err.Error(), "Update Claude Code") || strings.Contains(err.Error(), "PRIVATE-DIAGNOSTIC") {
		t.Fatalf("expected an actionable discovery error, got %v", err)
	}
}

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

func TestCodexConversionProbePreservesAuthErrorWhenInputCloses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex")
	script := `#!/bin/sh
read -r initialize
exec 0<&-
printf '%s\n' '{"id":1,"result":{}}'
printf '%s\n' 'authentication failed: PRIVATE-SECRET' >&2
exit 1
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_CODEX_PATH", path)
	_, err := AgentDraftModel(context.Background(), "codex", "synthetic document")
	if err == nil || err.Error() != "agent_failed:auth" {
		t.Fatalf("wanted a sanitized authentication error, got %v", err)
	}
}

func TestAgentDraftModelReadsBothAgentFormatsAndSanitizesFailures(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("PATH", directory)
	t.Setenv("CODEX_HOME", t.TempDir())
	script := "#!/bin/sh\n" + codexPreflightFixture + `output=""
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
