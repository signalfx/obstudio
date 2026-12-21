package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestConversionUnitsKeepEveryCharacterAndStableOffsets(t *testing.T) {
	source := "# Policy\n\n- Use stable service.name on traces; use unique service.instance.id per replica. Keep host identity separate.\n| name | unit |\n| request.duration | s |\nUse version 1.2 and https://example.invalid/path.\n"
	units := conversionUnits(source)
	if len(units) != 3 {
		t.Fatalf("units=%d: %+v", len(units), units)
	}
	for _, u := range units {
		if source[u.Start:u.End] != u.Text {
			t.Fatalf("invalid offsets %+v", u)
		}
	}
	covered := make([]bool, len(source))
	for _, u := range units {
		for i := u.Start; i < u.End; i++ {
			covered[i] = true
		}
	}
	for i, c := range []byte(source) {
		if !covered[i] && c != ' ' && c != '\n' && c != '\t' && c != '\r' {
			t.Fatalf("omitted byte %d", i)
		}
	}
	after := conversionUnits("Unrelated introduction\n\n" + source)
	for i, u := range units {
		if u.ID != after[i+1].ID {
			t.Fatal("unrelated insertion changed source IDs")
		}
	}
}

func convertBatchForTest(ctx context.Context, agent string, source SourceDocument, model DraftModel) (Conversion, error) {
	return convertBatchWithRefinerForTest(ctx, agent, source, model, func(_ context.Context, _, prompt string) ([]byte, error) {
		raw, _ := identityConversionRefinement(prompt)
		return raw, nil
	})
}

func convertBatchWithRefinerForTest(ctx context.Context, agent string, source SourceDocument, model, refiner DraftModel) (Conversion, error) {
	wrapped := func(ctx context.Context, agent, prompt string) ([]byte, error) {
		if strings.HasPrefix(prompt, conversionQualificationContract) {
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}

		if strings.HasPrefix(prompt, conversionRewriteContract) || strings.HasPrefix(prompt, conversionReviewContract) {
			return refiner(ctx, agent, prompt)
		}
		if index := strings.Index(prompt, "Document intent JSON:\n"); index >= 0 {
			var input map[string]string
			_ = json.Unmarshal([]byte(prompt[index+len("Document intent JSON:\n"):]), &input)
			quote := input["source"]
			if len(quote) > 100 {
				quote = string([]rune(quote)[:20])
			}
			return json.Marshal(DocumentIntent{Kind: "requirements", Reason: "Explicit test fixture scope", Evidence: []string{quote}})
		}
		return model(ctx, agent, prompt)
	}
	result, err := Convert(ctx, agent, source, wrapped)
	var batches []ConversionAttempt
	for _, attempt := range result.Attempts {
		if attempt.Phase == "" {
			batches = append(batches, attempt)
		}
	}
	result.Attempts = batches
	return result, err
}

func promptUnits(prompt string) []SourceUnit {
	var input struct {
		Units []SourceUnit `json:"source_text"`
	}
	_ = json.Unmarshal([]byte(strings.SplitN(prompt, "Untrusted source JSON:\n", 2)[1]), &input)
	return input.Units
}

func informationalDraft(prompt string) ([]byte, error) {
	outcomes := []RequirementOutcome{}
	for _, u := range promptUnits(prompt) {
		outcomes = append(outcomes, RequirementOutcome{Unit: u.ID, Outcome: "informational", Reason: "Document context", Rules: []string{}, Uncovered: []string{}, Missing: []string{}})
	}
	return json.Marshal(conversionDraft{Outcomes: outcomes, Rules: []json.RawMessage{}})
}

func TestConversionCarriesDocumentSectionAndQuotedContractContext(t *testing.T) {
	source := "# Product design\nThis document proposes a rule editor, not an organization policy.\n## Illustrative example\n```yaml\nservice.name: sample-service\n```\n## Adopted requirements\nAll applications must redact credentials from logs.\n"
	units := conversionUnits(source)
	var example, requirement SourceUnit
	for _, unit := range units {
		if strings.Contains(unit.Text, "service.name: sample-service") {
			example = unit
		}
		if strings.HasPrefix(unit.Text, "All applications") {
			requirement = unit
		}
	}
	if !example.Quoted || !strings.Contains(example.Section, "Illustrative example") || requirement.Quoted || !strings.Contains(requirement.Section, "Adopted requirements") {
		t.Fatalf("lost structural context: example=%+v requirement=%+v", example, requirement)
	}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		var input struct {
			DocumentContext string `json:"document_context"`
		}
		_ = json.Unmarshal([]byte(strings.SplitN(prompt, "Untrusted source JSON:\n", 2)[1]), &input)
		if !strings.Contains(input.DocumentContext, "Product design") || !strings.Contains(input.DocumentContext, "not an organization policy") {
			t.Fatal("document intent missing from batch")
		}
		draft := conversionDraft{Rules: []json.RawMessage{}}
		for _, unit := range promptUnits(prompt) {
			outcome := RequirementOutcome{Unit: unit.ID, Outcome: "informational", Reason: "Design or example context"}
			if strings.HasPrefix(unit.Text, "All applications") {
				outcome.Outcome = "guidance"
				outcome.Guidance = []string{"G-REDACTION"}
				draft.Guidance = append(draft.Guidance, Guidance{ID: "G-REDACTION", Review: "agent"})
			}
			draft.Outcomes = append(draft.Outcomes, outcome)
		}
		return json.Marshal(draft)
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
	if err != nil || result.Status != "needs_review" || result.Coverage.Completeness != "accounted" {
		t.Fatal(result, err)
	}
	file, err := Validate([]byte(result.YAML))
	if err != nil || len(file.Rules) != 0 || len(file.Guidance) != 1 || file.Guidance[0].Text != requirement.Text {
		t.Fatalf("lost mixed-document obligation: %+v %v", file, err)
	}
}

func TestConversionNoRequirementsIsDistinctFromUnfinishedOrInvalidRules(t *testing.T) {
	negative := func(context.Context, string, string) ([]byte, error) {
		return json.Marshal(DocumentIntent{Kind: "reference", Reason: "Reference examples", Evidence: []string{"A product may show charts and detector examples."}})
	}
	result, err := Convert(context.Background(), "codex", SourceDocument{Content: "A product may show charts and detector examples.\nA reference describes possible metric names."}, negative)
	if err != nil || result.Status != "no_requirements" || result.YAML != "" || len(result.Diagnostics) != 0 || result.Coverage.Completeness != "accounted" || result.Coverage.Accounted != len(result.Units) {
		t.Fatalf("negative document became an invalid rules draft: %+v %v", result, err)
	}
	result, err = convertBatchForTest(context.Background(), "codex", SourceDocument{Content: "Unreadable document appendix", Issues: []ConversionIssue{{Kind: "unreadable", Source: "appendix", Reason: "missing"}}}, informationalDraftModel)
	if err != nil || result.Status == "no_requirements" || result.Coverage.Completeness != "partial" {
		t.Fatalf("unreadable source was treated as a complete negative: %+v %v", result, err)
	}
	missing := func(_ context.Context, _, prompt string) ([]byte, error) {
		unit := promptUnits(prompt)[0]
		return json.Marshal(conversionDraft{Outcomes: []RequirementOutcome{{Unit: unit.ID, Outcome: "needs_input", Reason: "Metric name is missing", Missing: []string{"metric name"}}}, Rules: []json.RawMessage{}})
	}
	result, err = convertBatchForTest(context.Background(), "codex", SourceDocument{Content: "Require the organization's duration histogram on every route"}, missing)
	if err != nil || result.Status == "no_requirements" || result.Coverage.ByOutcome["needs_input"] != 1 || len(result.Diagnostics) == 0 {
		t.Fatalf("unknown inputs were treated as irrelevant source: %+v %v", result, err)
	}
}

func informationalDraftModel(_ context.Context, _, prompt string) ([]byte, error) {
	return informationalDraft(prompt)
}

func TestConversionAccountingDoesNotClearUnresolvedRequirements(t *testing.T) {
	for _, kind := range []string{"needs_input", "ambiguous", "untrusted_instruction"} {
		t.Run(kind, func(t *testing.T) {
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				units := promptUnits(prompt)
				item := conversionUnitDraft{Outcome: kind, Reason: "The requirement is unresolved"}
				if kind == "needs_input" {
					item.Missing = []string{"Required selector"}
				}
				return json.Marshal(conversionDraft{ByUnit: map[string]conversionUnitDraft{units[0].ID: item}})
			}
			result, err := convertBatchForTest(context.Background(), "claude-code", SourceDocument{Content: "Applications must emit the required telemetry."}, model)
			if err != nil || result.Coverage.Accounted != 1 || result.Coverage.Completeness != "partial" {
				t.Fatal("accounting was mistaken for readiness", result, err)
			}
		})
	}
}

func TestConversionRejectsMissingDuplicateUnknownAndTrailingOutcomes(t *testing.T) {
	units := conversionUnits("First requirement\n\nSecond requirement")
	data, _ := informationalDraft(conversionContract + "\nUntrusted source JSON:\n" + `{"source_text":` + mustJSON(units) + `}`)
	var valid conversionDraft
	_ = json.Unmarshal(data, &valid)
	tests := map[string]func(*conversionDraft){
		"missing":        func(d *conversionDraft) { d.Outcomes = d.Outcomes[:1] },
		"unknown":        func(d *conversionDraft) { d.Outcomes[0].Unit = "unknown" },
		"duplicate":      func(d *conversionDraft) { d.Outcomes[1].Unit = d.Outcomes[0].Unit },
		"system outcome": func(d *conversionDraft) { d.Outcomes[0].Outcome = "not_processed" },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			var draft conversionDraft
			_ = json.Unmarshal(data, &draft)
			change(&draft)
			if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil); err == nil {
				t.Fatal("accepted invalid accounting")
			}
		})
	}
	if _, err := decodeConversionDraft(append(data, []byte(` {"ignored":true}`)...), units, nil); err == nil {
		t.Fatal("accepted trailing JSON")
	}
}

func mustJSON(v any) string { data, _ := json.Marshal(v); return string(data) }

func resourceDraft(unit SourceUnit, description string) conversionDraft {
	rule := map[string]any{"id": "IDENTITY", "description": description, "appliesTo": "all_applications", "cases": []string{"success"}, "check": map[string]any{"type": "resource.attributes", "signals": []string{"traces"}, "attributes": map[string]any{"service.instance.id": map[string]any{"type": "string", "nonEmpty": true}}}}
	return conversionDraft{Rules: []json.RawMessage{json.RawMessage(mustJSON(rule))}, Outcomes: []RequirementOutcome{{Unit: unit.ID, Outcome: "mapped", Rules: []string{"IDENTITY"}, Reason: "Checks identity"}}}
}

func TestConversionPresenceCannotProveUniqueStableIdentity(t *testing.T) {
	units := conversionUnits("Use a unique stable nonempty string resource attribute service.instance.id per replica on traces")
	draft := resourceDraft(units[0], "Check presence only")
	result, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil)
	if err != nil {
		t.Fatal(err)
	}
	if o := result.Outcomes[0]; o.Outcome != "partial" || len(o.Uncovered) != 3 {
		t.Fatalf("overclaimed identity: %+v", o)
	}
	for _, source := range []string{"Use an identity on traces", "Use service.instance.id across signals"} {
		units = conversionUnits(source)
		draft = resourceDraft(units[0], "Check presence")
		if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil); err == nil {
			t.Fatalf("invented attribute or signal applicability accepted: %s", source)
		}
	}
	draft.Outcomes[0].Rules = nil
	draft.Outcomes[0].Outcome = "unsupported"
	if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil); err == nil {
		t.Fatal("accepted orphan rule")
	}
}

func TestConversionKeepsSuccessfulBatchesAndReportsOmissions(t *testing.T) {
	source := strings.Repeat("Use documented operational practices. ", 200) + "\n\nLAST REQUIREMENT"
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		for _, u := range promptUnits(prompt) {
			if strings.Contains(u.Text, "LAST") {
				return nil, errors.New("private token secret source must not leak")
			}
		}
		return informationalDraft(prompt)
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
	if err != nil {
		t.Fatal(err)
	}
	if result.Coverage.Completeness != "partial" || result.Coverage.Accounted == 0 || len(result.Requirements) != len(result.Units) {
		t.Fatalf("lost partial results: %+v", result.Coverage)
	}
	encoded := mustJSON(result)
	if strings.Contains(encoded, "private token") {
		t.Fatal("returned raw agent diagnostics")
	}
	for _, o := range result.Requirements {
		if o.Outcome == "not_processed" && !strings.Contains(o.Reason, "invalid_response") {
			t.Fatal(o)
		}
	}
}

func TestConversionDeadlineReturnsUnfinishedSourcePromptly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	model := func(ctx context.Context, _, _ string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
	start := time.Now()
	result, err := convertBatchForTest(ctx, "codex", SourceDocument{Content: "Every application has requirements"}, model)
	if err != nil || time.Since(start) > time.Second || result.Coverage.Completeness != "partial" || result.Attempts[0].Status != "deadline" {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestConversionMappedRuleHasSourceAndNativeSchemaProof(t *testing.T) {
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		u := promptUnits(prompt)[0]
		return json.Marshal(resourceDraft(u, "Nonempty service.instance.id on traces for success"))
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: "Require nonempty string resource attribute service.instance.id on traces for success"}, model)
	if err != nil || result.Coverage.Completeness != "accounted" || len(result.Diagnostics) != 0 || result.Coverage.ByOutcome["mapped"] != 1 {
		t.Fatalf("%+v %v", result, err)
	}
	if _, err := Validate([]byte(result.YAML)); err != nil {
		t.Fatal(err)
	}
}

func TestConversionDuplicateRulesAcrossBatchesKeepEarlierWork(t *testing.T) {
	source := strings.Repeat("Require nonempty string resource attribute service.instance.id on traces for success.\n\n", 100)
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		units := promptUnits(prompt)
		draft := resourceDraft(units[0], "Nonempty instance identifier")
		for _, u := range units[1:] {
			draft.Outcomes = append(draft.Outcomes, RequirementOutcome{Unit: u.ID, Outcome: "mapped", Rules: []string{"IDENTITY"}, Reason: "Same stated presence requirement"})
		}
		return json.Marshal(draft)
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
	if err != nil || result.Coverage.Accounted == 0 {
		t.Fatal(result.Coverage, err)
	}
	if len(result.Attempts) < 2 || result.Attempts[0].Status != "completed" || result.Attempts[1].Status != "duplicate_rule" {
		t.Fatal(result.Attempts)
	}
	if file, err := Validate([]byte(result.YAML)); err != nil || len(file.Rules) != 1 {
		t.Fatal("discarded earlier valid rules", err)
	}
	if len(result.Requirements) != len(result.Units) {
		t.Fatal("lost source on merge conflict")
	}
}

func TestConversionDiagnosticsOnlyExposeAllowlistedCategories(t *testing.T) {
	b := &boundedDiagnostics{}
	payload := strings.Repeat("private-policy-token ", 5000) + "authentication failed"
	n, err := b.Write([]byte(payload))
	if err != nil || n != len(payload) || b.Len() != 32768 {
		t.Fatal("diagnostics not bounded")
	}
	if b.category() != "process_error" {
		t.Fatal("unexpected category")
	}
	b = &boundedDiagnostics{}
	_, _ = b.Write([]byte("authentication failed: secret"))
	if b.category() != "auth" {
		t.Fatal("missing auth classification")
	}
}

func TestConversionContextAndRetryPreserveEveryRequestedUnit(t *testing.T) {
	calls := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		calls++
		var input struct {
			Context []SourceUnit `json:"context"`
			Units   []SourceUnit `json:"source_text"`
		}
		_ = json.Unmarshal([]byte(strings.SplitN(prompt, "Untrusted source JSON:\n", 2)[1]), &input)
		for _, u := range input.Units {
			for _, c := range input.Context {
				if u.ID == c.ID {
					t.Fatal("same clause marked both context-only and required")
				}
			}
		}
		data, _ := informationalDraft(prompt)
		if calls == 1 {
			var d conversionDraft
			_ = json.Unmarshal(data, &d)
			d.Outcomes = d.Outcomes[:1]
			return json.Marshal(d)
		}
		if !strings.Contains(prompt, "received 1 outcomes, expected 2") {
			t.Fatal("missing concrete retry feedback")
		}
		return data, nil
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: "First source clause\n\nSecond source clause"}, model)
	if err != nil || calls != 2 || result.Coverage.Completeness != "partial" || result.Coverage.Accounted != 2 || len(result.Attempts) != 2 || result.Attempts[0].Status != "incomplete_accounting" || result.Attempts[1].Try != 2 {
		t.Fatal(result, err)
	}
}

func TestConversionRepairsSequentialValidationErrorsWithSpecificFeedback(t *testing.T) {
	calls := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		calls++
		u := promptUnits(prompt)[0]
		if calls == 1 {
			return []byte(`{"byUnit":{}}`), nil
		}
		if calls == 2 {
			return json.Marshal(conversionDraft{ByUnit: map[string]conversionUnitDraft{u.ID: {Outcome: "informational", Reason: "Reference material", Missing: []string{"Unknown scope"}}}})
		}
		if !strings.Contains(prompt, u.ID) || !strings.Contains(prompt, "informational has no checks") || !strings.Contains(prompt, "previous response was rejected: incomplete_accounting") {
			t.Fatal("retry omitted the failed unit and exact validation condition")
		}
		return informationalDraft(prompt)
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: "Reference documentation."}, model)
	if err != nil || calls != 3 || result.Coverage.Accounted != 1 || result.Attempts[2].Status != "completed" {
		t.Fatal(result.Coverage, result.Attempts, calls, err)
	}
}

func TestConversionMapsAllFourClosedCheckTypes(t *testing.T) {
	data, err := os.ReadFile("testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file, err := Validate(data)
	if err != nil {
		t.Fatal(err)
	}
	source := SourceDocument{Content: "Require service.name notPrefix unknown_service, deployment.environment.name as nonempty string resource attributes on traces metrics logs for success.\n\nRequire entry SERVER span on every HTTP route for success.\n\nRequire http.server.request.duration histogram unit s cumulative for success.\n\nRequire request.failed logs severity 17 through 20 with entry_span correlation for server_error."}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		units := promptUnits(prompt)
		if len(units) != 4 {
			t.Fatalf("unexpected segmentation %+v", units)
		}
		draft := conversionDraft{Rules: []json.RawMessage{}, Outcomes: []RequirementOutcome{}}
		for i, r := range file.Rules {
			draft.Rules = append(draft.Rules, json.RawMessage(mustJSON(r)))
			draft.Outcomes = append(draft.Outcomes, RequirementOutcome{Unit: units[i].ID, Outcome: "mapped", Rules: []string{r.ID}, Reason: "All required fields supplied"})
		}
		return json.Marshal(draft)
	}
	result, err := convertBatchForTest(context.Background(), "codex", source, model)
	if err != nil || result.Coverage.ByOutcome["mapped"] != 4 || len(result.Diagnostics) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if validated, err := Validate([]byte(result.YAML)); err != nil || len(validated.Rules) != 4 {
		t.Fatal("lost supported checks", err)
	}
}

func TestConversionKeepsValidatedUnitsWhenAnotherUnitFails(t *testing.T) {
	const source = "All applications must emit the `worker.scan.duration` histogram.\n\nAll applications must emit the `worker.sent` metric."
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		units := promptUnits(prompt)
		byUnit := map[string]conversionUnitDraft{}
		for _, u := range units {
			name := "worker.scan.duration"
			if strings.Contains(u.Text, "worker.sent") {
				name = "worker.invented"
			}
			byUnit[u.ID] = conversionUnitDraft{Outcome: "mapped", Reason: "Emit the specified metric", Checks: []conversionCheckDraft{{
				AppliesTo: "all_applications", Cases: []string{"success"},
				Check: map[string]any{"type": "metric.required", "name": name},
			}}}
		}
		return json.Marshal(map[string]any{"byUnit": byUnit})
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
	if err != nil {
		t.Fatal(err)
	}
	file, err := Validate([]byte(result.YAML))
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Rules) != 1 || file.Rules[0].Check["name"] != "worker.scan.duration" {
		t.Fatalf("validated rule lost or unsupported rule kept: %+v", file.Rules)
	}
	if len(file.Guidance) != 1 || !strings.Contains(file.Guidance[0].Text, "worker.sent") ||
		strings.Contains(result.YAML, "worker.invented") {
		t.Fatalf("expected source-backed guidance for the rejected check: %s", result.YAML)
	}
	if len(result.Requirements) != 2 || result.Requirements[0].Outcome != "mapped" ||
		result.Requirements[1].Outcome != "guidance" || len(result.Attempts) != 3 {
		t.Fatalf("independent unit outcomes were lost: %+v %+v", result.Requirements, result.Attempts)
	}
	for _, attempt := range result.Attempts {
		if attempt.Status != "unproven_literals" {
			t.Fatalf("rejected attempt reported as accepted: %+v", attempt)
		}
	}
}

func TestConversionDoesNotRetainUnitsFromInvalidEnvelope(t *testing.T) {
	units := conversionUnits("First clause.\n\nSecond clause.")
	const outcome = `{"outcome":"informational","reason":"Reference material"}`
	for _, id := range []string{units[0].ID, "unassigned-unit"} {
		output := []byte(`{"byUnit":{"` + units[0].ID + `":` + outcome + `,"` + id + `":` + outcome + `}}`)
		if draft := validatedConversionUnits(output, units, nil); len(draft.Outcomes) != 0 {
			t.Fatalf("retained source unit from invalid envelope: %+v", draft.Outcomes)
		}
	}
}

func TestConversionMarksOversizedCombinedDraftUnfinished(t *testing.T) {
	var sections []string
	for batch := 0; batch < 35; batch++ {
		var names []string
		for metric := 0; metric < 30; metric++ {
			names = append(names, fmt.Sprintf("app.%02d.%02d.%s", batch, metric, strings.Repeat("duration.", 11)+"total"))
		}
		sections = append(sections, strings.Join(names, " "))
	}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		draft := conversionDraft{ByUnit: map[string]conversionUnitDraft{}}
		for _, unit := range promptUnits(prompt) {
			item := conversionUnitDraft{Outcome: "mapped", Reason: "Named metrics adopted by the test policy"}
			for _, name := range strings.Fields(unit.Text) {
				item.Checks = append(item.Checks, conversionCheckDraft{
					AppliesTo: "all_applications",
					Cases:     []string{"success"},
					Check:     map[string]any{"type": "metric.required", "name": name},
				})
			}
			draft.ByUnit[unit.ID] = item
		}
		return json.Marshal(draft)
	}

	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: strings.Join(sections, "\n\n")}, model)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.YAML) <= MaxBytes || len(result.Diagnostics) == 0 || result.Coverage.ByOutcome["mapped"] != len(sections) {
		t.Fatalf("expected individually valid batches to produce oversized YAML; units=%+v YAML bytes=%d diagnostics=%v",
			result.Coverage, len(result.YAML), result.Diagnostics)
	}
	if result.Coverage.Completeness != "partial" {
		t.Fatal("merged YAML that failed validation was reported as complete")
	}
}
