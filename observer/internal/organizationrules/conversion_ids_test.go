package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestConversionIDsFollowSourceOrderAndRewriteStructuredReferences(t *testing.T) {
	text := "OLD-RESOURCE is quoted policy text.\n\nLater policy.\n\nUnfinished policy."
	units := conversionUnits(text)
	result := Conversion{Original: text, Units: units, Requirements: []RequirementOutcome{
		{Unit: units[2].ID, Outcome: "not_processed", Uncovered: []string{units[2].Text}},
		{Unit: units[1].ID, Outcome: "partial", Rules: []string{"OLD-RESOURCE", "R1"}, Guidance: []string{"G-RELATED"}, Reason: "OLD-RESOURCE and R1 require G-RELATED; OLD-RESOURCE-EXTRA stays literal", GuidanceSources: map[string]SourceExcerpt{"G-RELATED": {Start: units[1].Start, End: units[1].End}}},
		{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{"G-EARLY"}, GuidanceSources: map[string]SourceExcerpt{"G-EARLY": {Start: units[0].Start, End: units[0].End}}},
	}}
	rules := []json.RawMessage{
		json.RawMessage(`{"id":"R1","description":"Related to OLD-RESOURCE","appliesTo":"all_http_routes","cases":["success"],"check":{"type":"metric.required","name":"OLD-RESOURCE","dataType":"histogram","unit":"s","temporality":"cumulative"}}`),
		resourceDraft(units[1], "Identity").Rules[0],
	}
	var resource map[string]any
	_ = json.Unmarshal(rules[1], &resource)
	resource["id"] = "OLD-RESOURCE"
	rules[1], _ = json.Marshal(resource)
	guidance := []Guidance{
		{ID: "G-RELATED", Text: units[1].Text, Review: "agent", RelatedRules: []string{"R1", "OLD-RESOURCE"}},
		{ID: "G-EARLY", Text: units[0].Text, Review: "human"},
	}
	renameConversionIDs(&result, rules, guidance)
	var metric Rule
	_ = json.Unmarshal(rules[0], &metric)
	if metric.ID != "R3" || metric.Description != conversionRuleDescription(metric.AppliesTo, metric.Check, metric.RouteFilter != nil) || metric.Check["name"] != "OLD-RESOURCE" || guidance[0].ID != "R4" || guidance[1].ID != "R1" || !reflect.DeepEqual(guidance[0].RelatedRules, []string{"R3", "R2"}) {
		t.Fatal(metric, guidance)
	}
	if !reflect.DeepEqual(result.Requirements[1].Rules, []string{"R2", "R3"}) || !reflect.DeepEqual(result.Requirements[1].Guidance, []string{"R4"}) || result.Requirements[1].Reason != "OLD-RESOURCE and R1 require G-RELATED; OLD-RESOURCE-EXTRA stays literal" {
		t.Fatal(result.Requirements)
	}
	if source, ok := result.Requirements[1].GuidanceSources["R4"]; !ok || source.Start != units[1].Start || source.End != units[1].End {
		t.Fatal("excerpt reference was not renamed", result.Requirements)
	}
	if result.Original != text || !reflect.DeepEqual(result.Units, units) || guidance[1].Text != units[0].Text || result.Requirements[0].Uncovered[0] != units[2].Text {
		t.Fatal("renaming changed source evidence")
	}
	file, err := Validate([]byte(mustJSON(map[string]any{"apiVersion": "obstudio.rules/v1alpha4", "scope": "organization", "rules": rules, "guidance": guidance})))
	if err != nil || len(file.Rules) != 2 || len(file.Guidance) != 2 {
		t.Fatal(file, err)
	}
	before := mustJSON([]any{result, rules, guidance})
	renameConversionIDs(&result, rules, guidance)
	if after := mustJSON([]any{result, rules, guidance}); after != before {
		t.Fatal("repeated normalization changed IDs")
	}
}

func TestConversionRenumbersMergedPartialBatches(t *testing.T) {
	first := "Require nonempty string resource attribute service.instance.id on traces for success. " + strings.Repeat("Identity context. ", 190)
	second := "Redact credentials before exporting logs. " + strings.Repeat("Privacy context. ", 200)
	source := SourceDocument{Content: first + "\n\n" + second + "\n\nUnavailable final clause " + strings.Repeat("Missing context. ", 200)}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		unit := promptUnits(prompt)[0]
		if strings.Contains(unit.Text, "Unavailable final clause") {
			return nil, errors.New("agent_unavailable")
		}
		if strings.HasPrefix(unit.Text, "Require") {
			draft := resourceDraft(unit, "Identity")
			draft.Guidance = []Guidance{{ID: "G-FIRST", Review: "agent", RelatedRules: []string{"IDENTITY"}}}
			draft.Outcomes[0].Outcome = "partial"
			draft.Outcomes[0].Guidance = []string{"G-FIRST"}
			return json.Marshal(draft)
		}
		return json.Marshal(conversionDraft{Rules: []json.RawMessage{}, Guidance: []Guidance{{ID: "G-SECOND", Review: "human"}}, Outcomes: []RequirementOutcome{{Unit: unit.ID, Outcome: "guidance", Guidance: []string{"G-SECOND"}, Reason: "Written requirement"}}})
	}
	result, err := convertBatchForTest(context.Background(), "codex", source, model)
	if err != nil || result.Coverage.Completeness != "partial" || result.Coverage.Accounted != 2 || result.Coverage.ByOutcome["not_processed"] != 1 || len(result.Diagnostics) != 0 {
		t.Fatal(result, err)
	}
	file, err := Validate([]byte(result.YAML))
	if err != nil || len(file.Rules) != 1 || file.Rules[0].ID != "R1" || len(file.Guidance) != 2 || file.Guidance[0].ID != "R2" || file.Guidance[1].ID != "R3" || !reflect.DeepEqual(file.Guidance[0].RelatedRules, []string{"R1"}) {
		t.Fatal(file, err)
	}
	for _, outcome := range result.Requirements {
		for _, id := range outcome.Guidance {
			if _, ok := outcome.GuidanceSources[id]; !ok {
				t.Fatal("source offsets lost their guidance reference", outcome)
			}
		}
	}
}

func TestConversionShortIDsKeepExistingFileIDsCompatible(t *testing.T) {
	for _, id := range []string{"G-PRIVACY", "G-EXISTING-RULE", "R1", "R42"} {
		data := []byte(mustJSON(map[string]any{"apiVersion": "obstudio.rules/v1alpha4", "scope": "organization", "rules": []any{}, "guidance": []Guidance{{ID: id, Text: "Keep credentials out of logs", Review: "agent"}}}))
		document := Inspect(data)
		if len(document.Diagnostics) != 0 || document.File == nil || document.File.Guidance[0].ID != id || document.YAML != string(data) {
			t.Fatal("existing or manually supplied ID changed", id, document)
		}
	}
	for _, id := range []string{"R0", "R01", "R-1", "r1", "R" + strings.Repeat("1", 64)} {
		data := []byte(mustJSON(map[string]any{"apiVersion": "obstudio.rules/v1alpha4", "scope": "organization", "rules": []any{}, "guidance": []Guidance{{ID: id, Text: "Keep credentials out of logs", Review: "agent"}}}))
		if _, err := Validate(data); err == nil {
			t.Fatal("invalid new guidance ID accepted", id)
		}
	}
}

func TestConversionBoundaryConversionMetricLiteralMatchesDraftID(t *testing.T) {
	for _, draftID := range []string{"REQUESTS", "DRAFT"} {
		t.Run(draftID, func(t *testing.T) {
			check := map[string]any{"type": "metric.required", "name": "REQUESTS"}
			description := conversionRuleDescription("all_applications", check, false)
			raw, _ := json.Marshal(Rule{ID: draftID, Description: description, AppliesTo: "all_applications", Cases: []string{"success"}, Check: check})
			rules := []json.RawMessage{raw}
			reason := "The required REQUESTS metric is defined in the document."
			result := Conversion{Units: []SourceUnit{{ID: "u"}}, Requirements: []RequirementOutcome{{Unit: "u", Outcome: "mapped", Rules: []string{draftID}, Reason: reason}}}
			renameConversionIDs(&result, rules, nil)
			var got Rule
			if err := json.Unmarshal(rules[0], &got); err != nil {
				t.Fatal(err)
			}
			if got.ID != "R1" || got.Check["name"] != "REQUESTS" || got.Description != description {
				t.Fatalf("identity reassignment changed telemetry meaning: %+v; want description %q", got, description)
			}
			if result.Requirements[0].Reason != reason {
				t.Fatalf("identity reassignment changed the requirement explanation: %q", result.Requirements[0].Reason)
			}
		})
	}
}
