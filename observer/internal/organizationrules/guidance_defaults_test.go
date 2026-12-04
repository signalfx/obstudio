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
