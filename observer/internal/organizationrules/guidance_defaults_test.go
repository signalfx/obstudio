package organizationrules

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestDefaultAgentReviewKeepsRequiredOwnerApprovalUnfinished(t *testing.T) {
	root, bindings, _ := guidanceFixture(t)
	file := &File{Guidance: []Guidance{{ID: "R1", Text: "Never log Authorization values"}, {ID: "R2", Text: "The organization owner must approve deployment exceptions before rollout"}}}
	plan := Plan(file, Inventory{}, bindings)
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		if !strings.Contains(prompt, "A required person approval or consent cannot be granted") || !strings.Contains(prompt, "not independent proof that an owner approved") {
			t.Fatal("review lost its approval evidence boundary")
		}
		var input struct {
			Guidance []Guidance `json:"guidance"`
		}
		if err := json.Unmarshal([]byte(strings.SplitN(prompt, "Untrusted input JSON:\n", 2)[1]), &input); err != nil || len(input.Guidance) != 2 || input.Guidance[0].Review != "agent" || input.Guidance[1].Review != "agent" {
			t.Fatal(input, err)
		}
		return []byte(`{"reviews":[{"id":"R1","status":"concern","reason":"Authorization reaches a log call","evidence":[{"path":"app.py","line":2,"quote":"logger.info(request.headers['Authorization'])"}]},{"id":"R2","status":"not_assessed","reason":"No independent owner approval for this deployment exception was supplied","evidence":[]}]}`), nil
	}
	plan.Guidance = ReviewGuidance(context.Background(), root, plan.Guidance, bindings, "codex", model)
	plan.Finish(bindings)
	if plan.Status != "FAIL" || plan.Guidance[1].Status != "not_assessed" || plan.Guidance[1].Review != "agent" {
		t.Fatal(plan)
	}
	approvalOnly := Plan(&File{Guidance: []Guidance{file.Guidance[1]}}, Inventory{}, bindings)
	approvalOnly.Guidance = []GuidanceAssessment{plan.Guidance[1]}
	approvalOnly.Finish(bindings)
	if approvalOnly.Status != "BLOCKED" {
		t.Fatal("missing owner approval did not block", approvalOnly)
	}
}

func TestGuidanceWithoutReviewDefaultsToAgentAndKeepsLegacyHuman(t *testing.T) {
	for _, review := range []string{"", "agent", "human"} {
		item := Guidance{ID: "R1", Text: "Keep credentials out of logs", Review: review}
		data := []byte(mustJSON(map[string]any{"apiVersion": "obstudio.rules/v1alpha4", "scope": "organization", "rules": []any{}, "guidance": []Guidance{item}}))
		file, err := Validate(data)
		want := review
		if want == "" {
			want = "agent"
		}
		if err != nil || file.Guidance[0].Review != want || Inspect(data).YAML != string(data) {
			t.Fatal("review default changed an existing selection or file", file, err)
		}
		plan := Plan(file, Inventory{}, Bindings{})
		if plan.Guidance[0].Review != want {
			t.Fatal(plan.Guidance)
		}
	}
	root, bindings, items := guidanceFixture(t)
	items[0].Review = "human"
	model := func(context.Context, string, string) ([]byte, error) {
		t.Fatal("an existing human-only requirement was sent for agent approval")
		return nil, nil
	}
	result := ReviewGuidance(context.Background(), root, items, bindings, "codex", model)
	if result[0].Status != "not_assessed" || result[0].Review != "human" || !strings.Contains(result[0].Reason, "Owner review") {
		t.Fatal(result)
	}
}

func TestConversionOmitsModelReviewHintsFromNewDrafts(t *testing.T) {
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		unit := promptUnits(prompt)[0]
		return json.Marshal(conversionDraft{Rules: []json.RawMessage{}, Guidance: []Guidance{{ID: "G-PRIVACY", Review: "human"}}, Outcomes: []RequirementOutcome{{Unit: unit.ID, Outcome: "guidance", Guidance: []string{"G-PRIVACY"}, Reason: "Written requirement"}}})
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: "Redact credentials from logs before export"}, model)
	if err != nil || strings.Contains(result.YAML, "review:") || len(result.Diagnostics) != 0 {
		t.Fatal(result, err)
	}
	file, err := Validate([]byte(result.YAML))
	if err != nil || file.Guidance[0].Review != "agent" {
		t.Fatal(file, err)
	}
}
