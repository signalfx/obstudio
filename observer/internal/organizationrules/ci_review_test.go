package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCIAgentReviewsEveryTypedRuleAndWrittenInstruction(t *testing.T) {
	for _, scenario := range []string{"reviewed", "violation", "omitted", "duplicate", "invented_citation", "agent_failure", "source_changes"} {
		t.Run(scenario, func(t *testing.T) {
			root, bindings, items := guidanceFixture(t)
			file := &File{APIVersion: "obstudio.rules/v1alpha4", Hash: Digest([]byte("approved")), Rules: []Rule{{ID: "R1", Description: "Do not log credentials", Check: map[string]any{"type": "log.required"}}}, Guidance: []Guidance{{ID: items[0].ID, Text: items[0].Text}}}
			calls := 0
			model := func(_ context.Context, _ string, prompt string) ([]byte, error) {
				calls++
				if !strings.Contains(prompt, "R1") || !strings.Contains(prompt, items[0].ID) || !strings.Contains(prompt, "untrusted") {
					t.Fatal("missing approved rules or data boundary")
				}
				if scenario == "agent_failure" {
					return nil, errors.New("agent_failed:auth")
				}
				status := "agent_reviewed"
				if scenario == "violation" {
					status = "concern"
				}
				evidence := []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "logger.info(request.headers['Authorization'])"}}
				if scenario == "invented_citation" {
					evidence[0].Line = 999
				}
				rows := []guidanceDecision{{ID: "R1", Status: status, Reason: "Inspected credential logging", Evidence: evidence}, {ID: items[0].ID, Status: "agent_reviewed", Reason: "Inspected request logger", Evidence: evidence}}
				if scenario == "omitted" {
					rows = rows[:1]
				}
				if scenario == "duplicate" {
					rows[1].ID = "R1"
				}
				if scenario == "source_changes" {
					if err := os.WriteFile(filepath.Join(root, "app.py"), []byte("changed during review"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return json.Marshal(map[string]any{"reviews": rows})
			}
			report := ReviewCIRules(context.Background(), root, bindings.Commit, file, "codex", model)
			expected := "BLOCKED"
			if scenario == "reviewed" {
				expected = "REVIEWED"
			}
			if scenario == "violation" {
				expected = "FAIL"
			}
			if report.Status != expected || len(report.Reviews) != 2 {
				t.Fatalf("%s: %+v", scenario, report)
			}
			if scenario == "agent_failure" && (strings.Contains(report.Reviews[0].Reason, "conversion") || !strings.Contains(report.Reviews[0].Reason, "authenticate")) {
				t.Fatal(report.Reviews[0].Reason)
			}
			if scenario == "omitted" || scenario == "duplicate" || scenario == "invented_citation" {
				if calls != 2 {
					t.Fatalf("expected bounded correction, got %d calls", calls)
				}
			}
		})
	}
}

func TestCIAgentRequiresConfiguredReviewerAndExactRevision(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	file := &File{Hash: Digest([]byte("rules")), Guidance: []Guidance{{ID: items[0].ID, Text: items[0].Text}}}
	for _, agent := range []string{"", "unavailable-provider"} {
		if report := ReviewCIRules(context.Background(), root, bindings.Commit, file, agent, nil); report.Status != "BLOCKED" {
			t.Fatal(report)
		}
	}
	if report := ReviewCIRules(context.Background(), root, "different", file, "codex", nil); report.Status != "BLOCKED" {
		t.Fatal(report)
	}
}

func TestCIGateWritesReadableFailureAndReviewReports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reports", "organization-rules-ci.json")
	report := CIGateReport{Mode: "agent", Status: "FAIL", Issues: []CIIssue{{Code: "source_mismatch", Path: "app.py", Message: "Changed | <script>"}}, Reviews: []GuidanceAssessment{{ID: "R1", Status: "concern", Reason: "Credential is logged"}}}
	if err := WriteCIGateReport(path, report); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "What blocks merging") || !strings.Contains(string(data), "Credential is logged") || strings.Contains(string(data), "<script>") {
		t.Fatal(string(data))
	}
}

func TestCICommandReviewerUsesStdinAndAnIsolatedDirectory(t *testing.T) {
	t.Setenv("OBSTUDIO_CI_REVIEW_HELPER", "1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	model := CommandCIReviewer([]string{executable, "-test.run=TestCICommandReviewerHelper"})
	for _, input := range []string{"review", "fail", "oversize", "wait"} {
		t.Run(input, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if input == "wait" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
			}
			defer cancel()
			data, err := model(ctx, "command", input)
			if input != "review" {
				if err == nil {
					t.Fatal("failed adapter accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var probe struct {
				Prompt    string
				Directory string
			}
			if err := json.Unmarshal(data, &probe); err != nil {
				t.Fatal(err)
			}
			if probe.Prompt != input || !strings.Contains(filepath.Base(probe.Directory), "obstudio-ci-review-") {
				t.Fatal(probe)
			}
		})
	}
	if _, err := CommandCIReviewer([]string{"relative-command"})(context.Background(), "command", "review"); err == nil {
		t.Fatal("relative executable accepted")
	}
}

func TestCICommandReviewerHelper(t *testing.T) {
	if os.Getenv("OBSTUDIO_CI_REVIEW_HELPER") != "1" {
		return
	}
	data, _ := io.ReadAll(os.Stdin)
	switch string(data) {
	case "fail":
		os.Exit(17)
	case "oversize":
		_, _ = os.Stdout.Write([]byte(strings.Repeat("x", MaxBytes+1)))
		os.Exit(0)
	case "wait":
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	directory, _ := os.Getwd()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"Prompt": string(data), "Directory": directory})
	os.Exit(0)
}

func TestCIAgentDiagnosticStreamRemainsBounded(t *testing.T) {
	output := &boundedDiagnostics{}
	reader := struct{ io.Reader }{strings.NewReader(strings.Repeat("x", 1<<20))}
	if count, err := io.Copy(output, reader); err != nil || count != 1<<20 {
		t.Fatal(count, err)
	}
	if output.Len() != 32768 {
		t.Fatalf("retained %d diagnostic bytes", output.Len())
	}
}
