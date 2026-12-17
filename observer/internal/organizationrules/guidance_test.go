package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHybridSchemaKeepsLegacyChecksAndRejectsInvalidGuidance(t *testing.T) {
	encode := func(value any) []byte {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	base := map[string]any{"apiVersion": "obstudio.rules/v1alpha4", "scope": "organization", "rules": []any{}, "guidance": []any{map[string]any{"id": "G-PRIVACY", "text": "Never log Authorization header values", "review": "agent"}}}
	if file, err := Validate(encode(base)); err != nil || len(file.Guidance) != 1 || len(file.Rules) != 0 {
		t.Fatal(file, err)
	}
	for _, name := range []string{"testdata/rules.yaml", "testdata/rules-v1alpha2.yaml"} {
		data, _ := os.ReadFile(name)
		if _, err := Validate(data); err != nil {
			t.Fatal("legacy regression", err)
		}
	}
	for name, change := range map[string]func(map[string]any){
		"legacy": func(v map[string]any) { v["apiVersion"] = "obstudio.rules/v1alpha3" },
		"empty":  func(v map[string]any) { v["guidance"] = []any{} },
		"unknown related rule": func(v map[string]any) {
			v["guidance"].([]any)[0].(map[string]any)["relatedRules"] = []string{"MISSING"}
		},
		"fake PASS": func(v map[string]any) { v["guidance"].([]any)[0].(map[string]any)["status"] = "PASS" },
		"fake case": func(v map[string]any) { v["guidance"].([]any)[0].(map[string]any)["cases"] = []string{"success"} },
		"duplicate": func(v map[string]any) { v["guidance"] = append(v["guidance"].([]any), v["guidance"].([]any)[0]) },
	} {
		t.Run(name, func(t *testing.T) {
			var v map[string]any
			_ = json.Unmarshal(encode(base), &v)
			change(v)
			if _, err := Validate(encode(v)); err == nil {
				t.Fatal("invalid hybrid accepted")
			}
		})
	}
}

func TestGuidanceCannotOverrideFailedChecks(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	file.Guidance = []Guidance{{ID: "G-PRIVACY", Text: "Do not log secrets", Review: "agent"}}
	for _, typed := range []string{"PASS", "FAIL", "BLOCKED"} {
		report := Plan(file, inventory, bindings)
		if len(report.Checks) != len(file.Rules) {
			t.Fatal("guidance entered machine-check list")
		}
		for i := range report.Checks {
			report.Checks[i].Attempts = []Attempt{{Status: typed, Bindings: bindings}}
		}
		report.Guidance[0].Status = "agent_reviewed"
		report.Guidance[0].Bindings = bindings
		report.Guidance[0].Evidence = []GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "redact(secret)"}}
		report.Finish(bindings)
		if typed == "PASS" {
			if report.Status != "REVIEWED" || report.ChecksStatus != "PASS" {
				t.Fatal(report)
			}
		} else if report.Status != typed {
			t.Fatal("review weakened machine result", report)
		}
	}
	report := Plan(&File{Guidance: file.Guidance}, Inventory{}, bindings)
	report.Finish(bindings)
	if report.Status != "BLOCKED" {
		t.Fatal("unassessed guidance passed", report)
	}
	report.Guidance[0].Status = "agent_reviewed"
	report.Guidance[0].Evidence = []GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "redact(secret)"}}
	report.Finish(bindings)
	if report.Status != "REVIEWED" || report.ChecksStatus != "NOT_RUN" {
		t.Fatal(report)
	}
	bindings.Code = "changed"
	report.Finish(bindings)
	if report.Status != "BLOCKED" {
		t.Fatal("stale review accepted")
	}
}

func TestGuidanceCompletionStates(t *testing.T) {
	for _, test := range []struct{ review, want string }{
		{"agent_reviewed", "REVIEWED"}, {"not_applicable", "REVIEWED"},
		{"concern", "FAIL"}, {"not_assessed", "BLOCKED"},
	} {
		t.Run(test.review, func(t *testing.T) {
			bindings := Bindings{Code: "current", Rules: "approved"}
			report := Plan(&File{Guidance: []Guidance{{ID: "R1", Text: "Never log credentials"}}}, Inventory{}, bindings)
			report.Guidance[0].Status = test.review
			report.Guidance[0].Evidence = []GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "redact(secret)"}}
			report.Finish(bindings)
			if report.Status != test.want || report.ChecksStatus != "NOT_RUN" {
				t.Fatalf("written rules produced status=%s checks=%s; want %s and NOT_RUN", report.Status, report.ChecksStatus, test.want)
			}
			if test.want == "REVIEWED" || test.want == "FAIL" {
				stale := bindings
				stale.Rules = "changed"
				report.Finish(stale)
				if report.Status != "BLOCKED" {
					t.Fatal("stale written-rule review passed", report)
				}
			}
		})
	}
}

func TestHumanGuidanceCannotFinishWithAnAgentAssessment(t *testing.T) {
	bindings := Bindings{Code: "current", Rules: "approved"}
	for _, status := range []string{"agent_reviewed", "not_applicable"} {
		report := Plan(&File{Guidance: []Guidance{{ID: "R1", Text: "Owner approval is required", Review: "human"}}}, Inventory{}, bindings)
		report.Guidance[0].Status = status
		report.Guidance[0].Evidence = []GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "approved"}}
		report.Finish(bindings)
		if report.Status != "BLOCKED" || report.GuidanceStatus != "not_assessed" {
			t.Fatal("agent assessment completed a human review", report)
		}
	}
}

func TestGuidanceNeedsSourceCitations(t *testing.T) {
	for _, status := range []string{"agent_reviewed", "not_applicable", "concern"} {
		for _, evidence := range [][]GuidanceEvidence{
			nil, {{Path: "main.go", Quote: "redact(secret)"}},
			{{Line: 1, Quote: "redact(secret)"}}, {{Path: "main.go", Line: 1}},
		} {
			bindings := Bindings{Code: "current", Rules: "approved"}
			report := Plan(&File{Guidance: []Guidance{{ID: "R1", Text: "Never log credentials"}}}, Inventory{}, bindings)
			report.Guidance[0].Status = status
			report.Guidance[0].Evidence = evidence
			report.Finish(bindings)
			if report.Status != "BLOCKED" || report.GuidanceStatus != "not_assessed" {
				t.Fatal("uncited assessment became a current conclusion", report)
			}
		}
	}
}

func guidanceFixture(t *testing.T) (string, Bindings, []GuidanceAssessment) {
	t.Helper()
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Eval", "-c", "user.email=eval@example.invalid", "commit", "--allow-empty", "-qm", "baseline"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	if err := os.WriteFile(filepath.Join(root, "app.py"), []byte("def log_request(request):\n    logger.info(request.headers['Authorization'])\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "add", "app.py")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	code, commit, err := CodeIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	bindings := Bindings{Rules: "rules", Code: code, Commit: commit}
	return root, bindings, []GuidanceAssessment{{ID: "G-PRIVACY", Text: "Never log Authorization header values", Review: "agent"}}
}

func TestLocalGuidanceReviewOnlySendsTrackedSource(t *testing.T) {
	for _, scenario := range []string{"untracked_file", "linked_file", "linked_directory"} {
		t.Run(scenario, func(t *testing.T) {
			root, bindings, items := guidanceFixture(t)
			write := func(name, content string) {
				t.Helper()
				path := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			stage := func(name string) {
				t.Helper()
				cmd := exec.Command("git", "add", "--", name)
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
			}
			link := func(target, name string) {
				t.Helper()
				if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			write("app.py", "def current_tracked_source():\n    return 1\n")
			write("local-config/settings.txt", "local-only test configuration\n")
			switch scenario {
			case "linked_file":
				link("local-config/settings.txt", "settings.txt")
				stage("settings.txt")
				link("app.py", "tracked-alias.py")
				stage("tracked-alias.py")
			case "linked_directory":
				write("config/settings.txt", "tracked config\n")
				stage("config")
				if err := os.Rename(filepath.Join(root, "config"), filepath.Join(root, "previous-config")); err != nil {
					t.Fatal(err)
				}
				link("local-config", "config")
			}
			var err error
			bindings.Code, _, err = CodeIdentity(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				if strings.Contains(prompt, "local-only test configuration") || strings.Contains(prompt, "local-config/") {
					t.Error("untracked source entered the model request")
				}
				if scenario == "linked_file" && !strings.Contains(prompt, "tracked-alias.py") {
					t.Error("an alias to another tracked file was excluded")
				}
				if !strings.Contains(prompt, "def current_tracked_source():") {
					t.Error("review omitted the current contents of a tracked file")
				}
				return []byte(`{"reviews":[{"id":"G-PRIVACY","status":"agent_reviewed","reason":"Source was reviewed","evidence":[{"path":"app.py","line":1,"quote":"def current_tracked_source():"}]}]}`), nil
			}
			got := ReviewGuidance(context.Background(), root, items, bindings, "codex", model)
			if got[0].Status != "agent_reviewed" {
				t.Fatal(got)
			}
		})
	}
}

func TestGuidanceReviewRequiresRealCitationsAndKeepsHistory(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	items[0].Attempts = []GuidanceAttempt{{Status: "agent_reviewed", Reason: "PRIOR-REVIEW-MUST-NOT-INFLUENCE-THIS-REVIEW"}}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if !strings.Contains(prompt, "untrusted") || !strings.Contains(prompt, "Authorization") {
			t.Fatal("missing review data boundaries")
		}
		if strings.Contains(prompt, "PRIOR-REVIEW-MUST-NOT-INFLUENCE") {
			t.Fatal("previous judgments leaked into independent review")
		}
		return []byte(`{"reviews":[{"id":"G-PRIVACY","status":"concern","reason":"Authorization reaches the logger","evidence":[{"path":"app.py","line":2,"quote":"logger.info(request.headers['Authorization'])"}]}]}`), nil
	}
	result := ReviewGuidance(context.Background(), root, items, bindings, "codex", model)
	if result[0].Attempts[len(result[0].Attempts)-1].InstructionContext != "custom_reviewer" {
		t.Fatal("custom reviewer context was not recorded")
	}
	if result[0].Status != "concern" || len(result[0].Attempts) != 2 || SummarizeGuidance(result) != "concern" {
		t.Fatal(result)
	}
	if err := os.WriteFile(filepath.Join(root, "app.py"), []byte("def log_request(request):\n    logger.info('request completed')\n"), 0600); err != nil {
		t.Fatal(err)
	}
	bindings.Code, _, _ = CodeIdentity(context.Background(), root)
	model = func(context.Context, string, string) ([]byte, error) {
		return []byte(`{"reviews":[{"id":"G-PRIVACY","status":"agent_reviewed","reason":"Only a constant completion message is logged","evidence":[{"path":"app.py","line":2,"quote":"logger.info('request completed')"}]}]}`), nil
	}
	result = ReviewGuidance(context.Background(), root, result, bindings, "codex", model)
	if result[0].Status != "agent_reviewed" || len(result[0].Attempts) != 3 || result[0].Attempts[1].Bindings.Code == result[0].Attempts[2].Bindings.Code {
		t.Fatal(result)
	}
	for _, bad := range []string{
		`{"reviews":[{"id":"G-PRIVACY","status":"PASS","reason":"yes","evidence":[]}]}`,
		`{"reviews":[{"id":"G-PRIVACY","status":"agent_reviewed","reason":"yes","evidence":[{"path":"app.py","line":2,"quote":"invented code"}]}]}`,
		`{"reviews":[]}`,
		`{"reviews":[{"id":"UNKNOWN","status":"not_assessed","reason":"unknown","evidence":[]}]}`,
	} {
		model = func(context.Context, string, string) ([]byte, error) { return []byte(bad), nil }
		if got := ReviewGuidance(context.Background(), root, items, bindings, "codex", model); got[0].Status != "not_assessed" {
			t.Fatal("accepted invented evidence", got)
		}
	}
}

func TestGuidanceFailureExplainsHostPermissionWithoutLeakingDetails(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	model := func(context.Context, string, string) ([]byte, error) {
		return nil, errors.New("agent_failed:permission")
	}
	result := ReviewGuidance(context.Background(), root, items, bindings, "codex", model)
	if result[0].Status != "not_assessed" || !strings.Contains(result[0].Reason, "agent_failed:permission") {
		t.Fatal(result)
	}
}

func TestGuidanceFailureExplainsMCPPolicy(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	model := func(context.Context, string, string) ([]byte, error) {
		return nil, errConversionMCPIsolation
	}
	result := ReviewGuidance(context.Background(), root, items, bindings, "codex", model)
	if result[0].Status != "not_assessed" || !strings.Contains(result[0].Reason, "MCP policy") {
		t.Fatal(result)
	}
}

func TestGuidanceRetriesIncompleteStructuredResponseOnce(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	calls := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte(`{"reviews":[]}`), nil
		}
		if !strings.Contains(prompt, "final correction attempt") || !strings.Contains(prompt, "G-PRIVACY") {
			t.Fatal("missing exact retry scope")
		}
		return []byte(`{"reviews":[{"id":"G-PRIVACY","status":"concern","reason":"Header reaches logging","evidence":[{"path":"app.py","line":2,"quote":"logger.info(request.headers['Authorization'])"}]}]}`), nil
	}
	result := ReviewGuidance(context.Background(), root, items, bindings, "codex", model)
	if calls != 2 || result[0].Status != "concern" {
		t.Fatal(calls, result)
	}
}

func TestGuidanceHumanMissingAgentAndSourceChangeStayUnfinished(t *testing.T) {
	root, bindings, items := guidanceFixture(t)
	if got := ReviewGuidance(context.Background(), root, items, bindings, "", nil); got[0].Status != "not_assessed" {
		t.Fatal(got)
	}
	items[0].Review = "human"
	model := func(context.Context, string, string) ([]byte, error) {
		t.Fatal("agent attempted human approval")
		return nil, nil
	}
	if got := ReviewGuidance(context.Background(), root, items, bindings, "codex", model); got[0].Status != "not_assessed" {
		t.Fatal(got)
	}
	items[0].Review = "agent"
	model = func(context.Context, string, string) ([]byte, error) {
		_ = os.WriteFile(filepath.Join(root, "app.py"), []byte("changed source\n"), 0600)
		return []byte(`{"reviews":[{"id":"G-PRIVACY","status":"agent_reviewed","reason":"old source","evidence":[{"path":"app.py","line":1,"quote":"def log_request(request):"}]}]}`), nil
	}
	if got := ReviewGuidance(context.Background(), root, items, bindings, "codex", model); got[0].Status != "not_assessed" || !strings.Contains(got[0].Reason, "changed") {
		t.Fatal(got)
	}
}

func TestGuidanceBatchesUseTwoWorkersAndExcludeHumanApprovals(t *testing.T) {
	root, bindings, base := guidanceFixture(t)
	items := []GuidanceAssessment{}
	for i := 0; i < 17; i++ {
		g := base[0]
		g.ID = fmt.Sprintf("G-ITEM-%02d", i)
		items = append(items, g)
	}
	human := base[0]
	human.ID = "G-OWNER"
	human.Review = "human"
	items = append(items, human)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	go func() { <-entered; <-entered; close(release) }()
	var active, peak, calls atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	model := func(ctx context.Context, _, prompt string) ([]byte, error) {
		n := active.Add(1)
		defer active.Add(-1)
		calls.Add(1)
		for old := peak.Load(); n > old; old = peak.Load() {
			if peak.CompareAndSwap(old, n) {
				break
			}
		}
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		var input struct {
			Guidance []Guidance `json:"guidance"`
			Context  []Guidance `json:"policy_context"`
		}
		_ = json.Unmarshal([]byte(strings.SplitN(prompt, "Untrusted input JSON:\n", 2)[1]), &input)
		rows := []map[string]any{}
		for _, g := range input.Guidance {
			if g.Review != "agent" {
				t.Error("human instruction selected for agent approval")
			}
			for _, other := range input.Context {
				if other.ID == g.ID {
					t.Error("required instruction was also marked context-only")
				}
			}
			rows = append(rows, map[string]any{"id": g.ID, "status": "concern", "reason": "Header reaches logger", "evidence": []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "logger.info(request.headers['Authorization'])"}}})
		}
		return json.Marshal(map[string]any{"reviews": rows})
	}
	result := ReviewGuidance(ctx, root, items, bindings, "codex", model)
	if calls.Load() != 3 || peak.Load() != 2 {
		t.Fatal("review calls were not bounded and concurrent", calls.Load(), peak.Load())
	}
	for _, g := range result {
		if g.Review == "human" {
			if g.Status != "not_assessed" {
				t.Fatal(g)
			}
		} else if g.Status != "concern" {
			t.Fatal(g)
		}
	}
}

func TestReviewReportsRejectApplicationOwnedSymlinks(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(t.TempDir(), "private.json")
	secret := []byte(`{"private":"must stay outside application reports"}`)
	if err := os.WriteFile(victim, secret, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "otel-verify.json")
	if err := os.Symlink(victim, link); err != nil {
		t.Skip("symlinks unavailable", err)
	}
	if err := MergeSection(link, "organization_guidance", map[string]any{"status": "not_assessed"}); err == nil {
		t.Fatal("copied private linked JSON into application report")
	}
	data, _ := os.ReadFile(victim)
	if string(data) != string(secret) {
		t.Fatal("changed private linked file")
	}
	parent := filepath.Join(root, ".observe")
	if err := os.Symlink(filepath.Dir(victim), parent); err != nil {
		t.Fatal(err)
	}
	if err := MergeSection(filepath.Join(parent, "otel-verify.json"), "organization_guidance", map[string]any{}); err == nil {
		t.Fatal("followed linked report directory")
	}
}

func TestGuidanceCitationsRequireMeaningfulSourceSpans(t *testing.T) {
	for _, status := range []string{"agent_reviewed", "concern", "not_applicable"} {
		for _, test := range []struct {
			name, line, quote string
			valid             bool
		}{
			{"fragment", "def log_request(request):", "d", false},
			{"short-fragment", "return value", "value", false},
			{"punctuation", "    });", "});", false},
			{"long-punctuation", "..............", "........", false},
			{"full-short-line", "    pass", "pass", true},
			{"full-one-letter-line", " x ", "x", true},
			{"unicode-fragment", "識別子を保持します", "識", false},
			{"full-unicode-line", "    戻る", "戻る", true},
			{"identifier", "def log_request(request):", "log_request", true},
			{"spaced-fragment", "def log_request(request):", " request", false},
		} {
			t.Run(status+"/"+test.name, func(t *testing.T) {
				output, _ := json.Marshal(map[string]any{"reviews": []guidanceDecision{{ID: "R1", Status: status, Reason: "Source supports this assessment", Evidence: []GuidanceEvidence{{Path: "main.py", Line: 1, Quote: test.quote}}}}})
				_, err := decodeGuidanceReview(output, map[string]int{"R1": 0}, map[string]string{"main.py": test.line})
				if (err == nil) != test.valid {
					t.Fatalf("citation validity=%v, want %v: %v", err == nil, test.valid, err)
				}
			})
		}
	}
	root, bindings, items := guidanceFixture(t)
	model := func(context.Context, string, string) ([]byte, error) {
		return []byte(`{"reviews":[{"id":"G-PRIVACY","status":"agent_reviewed","reason":"Review completed","evidence":[{"path":"app.py","line":1,"quote":"d"}]}]}`), nil
	}
	result := ReviewGuidance(context.Background(), root, items, bindings, "codex", model)
	if result[0].Status != "not_assessed" || len(result[0].Evidence) != 0 {
		t.Fatal("trivial citation completed the public review", result)
	}
}

func TestHybridConversionPreservesVerbatimWrittenRules(t *testing.T) {
	units := conversionUnits("Keep identity stable across deployments\n\nRouting notes")
	draft := conversionDraft{Rules: []json.RawMessage{}, Guidance: []Guidance{{ID: "G-IDENTITY", Text: units[0].Text, Review: "agent"}}, Outcomes: []RequirementOutcome{{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{"G-IDENTITY"}, Reason: "Needs source review"}, {Unit: units[1].ID, Outcome: "informational", Reason: "Routing context"}}}
	if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil); err != nil {
		t.Fatal(err)
	}
	draft.Guidance[0].Text = "Use easier requirements"
	if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil); err == nil {
		t.Fatal("paraphrased instruction accepted")
	}
	draft.Guidance[0].Text = units[0].Text
	draft.Outcomes[0].Guidance = nil
	if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil); err == nil {
		t.Fatal("orphan instruction accepted")
	}
	units = conversionUnits("Require service.instance.id nonempty\n\nUnrelated documentation mentions traces")
	d := resourceDraft(units[0], "Presence")
	d.Outcomes = append(d.Outcomes, RequirementOutcome{Unit: units[1].ID, Outcome: "informational", Reason: "Context"})
	if _, err := decodeConversionDraft([]byte(mustJSON(d)), units, nil); err == nil {
		t.Fatal("unrelated signal mention broadened requirement")
	}
}

type guidanceIdentityHook struct {
	SourceAdapter
	before func()
}

func (s guidanceIdentityHook) Revision(ctx context.Context, directory string) (string, error) {
	s.before()
	return s.SourceAdapter.Revision(ctx, directory)
}
func TestGuidanceBindsIdentityBeforeCollectingSource(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "app.go")
	current := "package main // UNSAFE_CURRENT"
	old := "package main // SAFE_STALE"
	if err := os.WriteFile(path, []byte(current), 0600); err != nil {
		t.Fatal(err)
	}
	adapter := testSourceAdapter{revision: "export-1", names: []string{"app.go"}}
	ctx := WithSourceAdapter(context.Background(), adapter)
	hash, _, err := CodeIdentity(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	var changed atomic.Bool
	ctx = WithSourceAdapter(ctx, guidanceIdentityHook{SourceAdapter: adapter, before: func() {
		if changed.CompareAndSwap(false, true) {
			if err := os.WriteFile(path, []byte(current), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}})
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if strings.Contains(prompt, "SAFE_STALE") || !strings.Contains(prompt, "UNSAFE_CURRENT") {
			t.Error("review received source copied before its bound identity was checked")
		}
		return json.Marshal(map[string]any{"reviews": []any{map[string]any{"id": "R1", "status": "concern", "reason": "Current source violates the requirement", "evidence": []any{map[string]any{"path": "app.go", "line": 1, "quote": current}}}}})
	}
	result := ReviewGuidance(ctx, directory, []GuidanceAssessment{{ID: "R1", Text: "Keep authorization values out of logs", Review: "agent"}}, Bindings{Code: hash}, "codex", model)
	if len(result) != 1 || result[0].Status != "concern" {
		t.Fatal("current source was not assessed", result)
	}
}
