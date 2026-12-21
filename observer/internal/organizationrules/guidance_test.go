package organizationrules

import (
	"encoding/json"
	"os"
	"testing"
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
