package organizationrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestConversionKeyedAccountingRejectsMissingUnknownAndDuplicateIDs(t *testing.T) {
	units := conversionUnits("Keep log privacy requirements.\n\nReference context.")
	valid := conversionDraft{ByUnit: map[string]conversionUnitDraft{
		units[0].ID: {Outcome: "guidance", Reason: "Preserve the requirement"},
		units[1].ID: {Outcome: "informational", Reason: "Reference context"},
	}}
	raw, _ := json.Marshal(valid)
	decoded, err := decodeConversionDraft(raw, units, nil)
	if err != nil || len(decoded.Outcomes) != 2 || len(decoded.Guidance) != 1 {
		t.Fatal(decoded, err)
	}
	for _, test := range []struct {
		name string
		raw  []byte
	}{
		{"missing", []byte(`{"byUnit":{}}`)},
		{"unknown", []byte(`{"byUnit":{"unknown":{"outcome":"informational","reason":"Context"}}}`)},
		{"duplicate", []byte(`{"byUnit":{"` + units[0].ID + `":{"outcome":"guidance","reason":"First"},"` + units[0].ID + `":{"outcome":"informational","reason":"Last"}}}`)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := decodeConversionDraft(test.raw, units, nil); err == nil || err.Error() != "incomplete_accounting" {
				t.Fatal("accepted invalid accounting", err)
			}
		})
	}
	items := []conversionUnitDraft{{Unit: units[0].ID, Outcome: "guidance", Reason: "First"}, {Unit: units[0].ID, Outcome: "guidance", Reason: "Duplicate"}}
	raw, _ = json.Marshal(conversionDraft{Units: &items})
	_, err = decodeConversionDraft(raw, units, nil)
	var detail *conversionValidationError
	if !errors.As(err, &detail) || detail.code != "incomplete_accounting" || !strings.Contains(detail.feedback, units[0].ID) {
		t.Fatal("duplicate legacy source got misleading feedback", err)
	}
}

func TestConversionBatchSchemaRequiresEveryAssignedIDAndTypedChecks(t *testing.T) {
	units := conversionUnits("Emit required telemetry.")
	compiler := jsonschema.NewCompiler()
	document, err := jsonschema.UnmarshalJSON(bytes.NewBufferString(conversionBatchOutputSchema(units)))
	if err != nil {
		t.Fatal(err)
	}
	if err = compiler.AddResource("https://example.test/batch.json", document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("https://example.test/batch.json")
	if err != nil {
		t.Fatal(err)
	}
	good := `{"byUnit":{"` + units[0].ID + `":{"outcome":"mapped","reason":"Explicit source requirement","checks":[{"appliesTo":"all_applications","cases":["success"],"check":{"type":"resource.attributes","signals":["traces"],"attributes":{"organization.owner":{"present":true}}}}]}}}`
	for _, tt := range []struct {
		name, raw string
		valid     bool
	}{
		{"typed", good, true},
		{"missing_id", `{"byUnit":{}}`, false},
		{"unknown_id", strings.ReplaceAll(good, units[0].ID, "unassigned"), false},
		{"string_cases", strings.ReplaceAll(good, `["success"]`, `"success"`), false},
		{"unsupported_check", strings.ReplaceAll(good, "resource.attributes", "anything.run"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			value, err := jsonschema.UnmarshalJSON(bytes.NewBufferString(tt.raw))
			if err != nil {
				t.Fatal(err)
			}
			err = schema.Validate(value)
			if (err == nil) != tt.valid {
				t.Fatal(err)
			}
		})
	}
}

func TestConversionInlineChecksCreateSourceReferences(t *testing.T) {
	source := "# Adopted telemetry policy\n\nRedact credentials from application logs.\n\nEvery HTTP route must record fleet.http.duration as a histogram, with unit s and cumulative temporality, during the success test case."
	units := conversionUnits(source)
	items := []conversionUnitDraft{
		{Unit: units[1].ID, Outcome: "guidance", Reason: "Required privacy constraint"},
		{Unit: units[2].ID, Outcome: "mapped", Reason: "Explicit metric contract", Checks: []conversionCheckDraft{{AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{"type": "metric.required", "name": "fleet.http.duration", "dataType": "histogram", "unit": "s", "temporality": "cumulative"}}}},
	}
	draft := conversionDraft{Units: &items, Informational: []informationalGroup{{Units: []string{units[0].ID}, Reason: "Policy title"}}}
	model := func(context.Context, string, string) ([]byte, error) { return json.Marshal(draft) }
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
	if err != nil || result.Coverage.Accounted != len(units) || result.Coverage.ByOutcome["mapped"] != 1 || len(result.Attempts) != 1 || result.Attempts[0].Try != 1 {
		t.Fatal(result, err)
	}
	file, err := Validate([]byte(result.YAML))
	if err != nil || len(file.Rules) != 1 || len(file.Guidance) != 1 || file.Guidance[0].Text != units[1].Text || file.Rules[0].ID != "R2" {
		t.Fatal(file, err)
	}
	if description := file.Rules[0].Description; !strings.Contains(description, "fleet.http.duration") || !strings.Contains(description, "cumulative histogram") || !strings.Contains(description, "every HTTP route") || strings.Contains(description, "document line") {
		t.Fatal("description does not explain the metric requirement", description)
	}
	for _, o := range result.Requirements {
		if o.Rules == nil || o.Uncovered == nil || o.Missing == nil {
			t.Fatal("public result arrays became null", o)
		}
		if o.Unit == units[2].ID && (len(o.Rules) != 1 || o.Rules[0] != "R2") {
			t.Fatal("native source ownership was lost", o)
		}
	}
}

func TestConversionDescriptionsExplainChecksAndIgnoreModelPlaceholders(t *testing.T) {
	for _, scenario := range []struct {
		source string
		check  map[string]any
		scope  string
		want   []string
	}{
		{"All applications must include nonempty string resource attribute service.name on traces and metrics.", map[string]any{"type": "resource.attributes", "signals": []any{"traces", "metrics"}, "attributes": map[string]any{"service.name": map[string]any{"type": "string", "nonEmpty": true}}}, "all_applications", []string{"resource attributes", "service.name", "traces", "metrics"}},
		{"Every HTTP route requires an entry SERVER span.", map[string]any{"type": "span.required", "select": map[string]any{"role": "entry"}, "kind": "SERVER"}, "all_http_routes", []string{"SERVER entry span", "every HTTP route"}},
		{"Every HTTP route must record request.duration histogram unit s cumulative.", map[string]any{"type": "metric.required", "name": "request.duration", "dataType": "histogram", "unit": "s", "temporality": "cumulative"}, "all_http_routes", []string{"request.duration", "cumulative histogram", `unit "s"`}},
		{"Every application requires request.failed logs with severity 17 through 20.", map[string]any{"type": "log.required", "eventName": "request.failed", "severity": map[string]any{"min": 17, "max": 20}}, "all_applications", []string{"request.failed", "severity from 17 to 20", "every application"}},
	} {
		for _, supplied := range []string{"", "Organization requirement from document line 34", "Unrelated invented policy"} {
			units := conversionUnits(scenario.source)
			items := []conversionUnitDraft{{Unit: units[0].ID, Outcome: "mapped", Reason: "Explicit requirement", Checks: []conversionCheckDraft{{Description: supplied, AppliesTo: scenario.scope, Cases: []string{"success"}, Check: scenario.check}}}}
			draft, err := decodeConversionDraft([]byte(mustJSON(conversionDraft{Units: &items})), units, nil)
			if err != nil {
				t.Fatal(scenario.source, err)
			}
			var rule Rule
			if err := json.Unmarshal(draft.Rules[0], &rule); err != nil {
				t.Fatal(err)
			}
			for _, want := range scenario.want {
				if !strings.Contains(rule.Description, want) {
					t.Fatalf("description omits %s: %s", want, rule.Description)
				}
			}
			if strings.Contains(rule.Description, "document line") || strings.Contains(rule.Description, "invented") {
				t.Fatal("model description replaced actual requirement", rule.Description)
			}
		}
	}
}

func TestConversionKeepsPresenceRequirementsWithoutInventedAttributeTypes(t *testing.T) {
	units := conversionUnits("For every application during success, require metric organization.operations as a sum with cumulative temporality. Every datapoint must include organization.component and operation.result; their data types and values are unspecified.")
	attrs := map[string]any{"organization.component": map[string]any{"present": true}, "operation.result": map[string]any{"present": true}}
	check := map[string]any{"type": "metric.required", "name": "organization.operations", "dataType": "sum", "temporality": "cumulative", "attributes": attrs}
	items := []conversionUnitDraft{{Unit: units[0].ID, Outcome: "mapped", Reason: "The named cumulative sum and attribute presence are explicit", Checks: []conversionCheckDraft{{AppliesTo: "all_applications", Cases: []string{"success"}, Check: check}}}}
	data := func() []byte { return []byte(mustJSON(conversionDraft{Units: &items})) }
	draft, err := decodeConversionDraft(data(), units, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rule Rule
	if err := json.Unmarshal(draft.Rules[0], &rule); err != nil {
		t.Fatal(err)
	}
	for key := range attrs {
		if !strings.Contains(rule.Description, key) {
			t.Fatalf("description omits the attribute requirement: %s", rule.Description)
		}
	}
	attrs["organization.component"] = map[string]any{"type": "string"}
	if _, err := decodeConversionDraft(data(), units, nil); err == nil {
		t.Fatal("invented string type accepted")
	}
}

func TestConversionRequiresSourceBackedResourcePlacement(t *testing.T) {
	check := map[string]any{"type": "resource.attributes", "signals": []any{"traces"}, "attributes": map[string]any{"component.language": map[string]any{"present": true}}}
	if conversionLiteralsPresent(check, "component.language must be available in traces and its Cloud MetricSet") {
		t.Fatal("trace visibility was treated as proof of resource placement")
	}
	units := conversionUnits("# Required resource attributes\n\nFor every application success case, traces must include component.language.\n")
	items := []conversionUnitDraft{{Unit: units[1].ID, Outcome: "mapped", Reason: "The heading supplies resource placement", Checks: []conversionCheckDraft{{AppliesTo: "all_applications", Cases: []string{"success"}, Check: check}}}}
	draft := conversionDraft{Units: &items, Informational: []informationalGroup{{Units: []string{units[0].ID}, Reason: "Governing heading"}}}
	if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil); err != nil {
		t.Fatalf("governing resource heading was ignored: %v", err)
	}
}

func TestConversionResourcePlacementUsesNearestHeadingAndAttributeContext(t *testing.T) {
	check := map[string]any{"type": "resource.attributes", "signals": []any{"traces"}, "attributes": map[string]any{"organization.zone": map[string]any{"present": true}}}
	for _, test := range []struct {
		name, source string
		accepted     bool
	}{
		{"resource heading", "# Resource attributes\n\nEvery application during success must include organization.zone on traces.", true},
		{"nearer span heading", "# Resource attributes\n\n## Span attributes\n\nEvery application during success must include organization.zone on traces.", false},
		{"unrelated resources", "Kubernetes resources are managed centrally. Every application during success must include organization.zone on traces.", false},
		{"resource limits", "# Resource limits\n\nEvery application during success must include organization.zone on traces.", false},
		{"hyphenated placement", "Every application during success must include organization.zone as a resource-level attribute on traces.", true},
		{"platform scope", "On every platform, every application during success must include the resource attribute organization.zone on traces.", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			units := conversionUnits(test.source)
			last := units[len(units)-1]
			items := []conversionUnitDraft{{Unit: last.ID, Outcome: "mapped", Reason: "Attribute requirement", Checks: []conversionCheckDraft{{AppliesTo: "all_applications", Cases: []string{"success"}, Check: check}}}}
			draft := conversionDraft{Units: &items}
			for _, unit := range units[:len(units)-1] {
				draft.Informational = append(draft.Informational, informationalGroup{Units: []string{unit.ID}, Reason: "Heading"})
			}
			result, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil)
			if (err == nil) != test.accepted {
				t.Fatalf("accepted=%v, want %v: %v", err == nil, test.accepted, err)
			}
			if err == nil && result.Outcomes[0].Outcome != "mapped" {
				t.Fatalf("clear attribute requirement was downgraded: %+v", result.Outcomes)
			}
		})
	}
}

func TestConversionUnspecifiedTemporalityIsOmittedAfterFeedback(t *testing.T) {
	source := "Every HTTP route must record request.duration as a histogram with unit s during the success test case."
	calls := 0
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		calls++
		unit := promptUnits(prompt)[0]
		item := conversionUnitDraft{Unit: unit.ID, Outcome: "mapped", Reason: "Metric requirement", Checks: []conversionCheckDraft{{AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{"type": "metric.required", "name": "request.duration", "unit": "s", "dataType": "histogram", "temporality": "cumulative"}}}}
		if calls > 1 {
			if !strings.Contains(prompt, "check.temporality lacks explicit source support") {
				t.Fatal("retry omitted the missing field", prompt)
			}
			delete(item.Checks[0].Check, "temporality")
		}
		items := []conversionUnitDraft{item}
		return json.Marshal(conversionDraft{Units: &items})
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
	file, validationErr := Validate([]byte(result.YAML))
	if err != nil || validationErr != nil || calls != 2 || len(file.Rules) != 1 || len(file.Guidance) != 0 || result.Requirements[0].Outcome != "mapped" {
		t.Fatal(result, file, calls, err, validationErr)
	}
	if _, supplied := file.Rules[0].Check["temporality"]; supplied || strings.Contains(file.Rules[0].Description, "cumulative") {
		t.Fatal("unspecified temporality became a constraint", file.Rules[0])
	}
}

func TestConversionInlineChecksRetainStrictValidation(t *testing.T) {
	units := conversionUnits("All applications must emit traces with a nonempty string service.name.\n\nAll applications must redact credentials from logs.")
	valid := conversionUnitDraft{Unit: units[0].ID, Outcome: "mapped", Reason: "Explicit resource requirement", Checks: []conversionCheckDraft{{AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes", "signals": []any{"traces"}, "attributes": map[string]any{"service.name": map[string]any{"type": "string", "nonEmpty": true}}}}}}
	for name, mutate := range map[string]func(*conversionDraft){
		"omitted source":      func(d *conversionDraft) { *d.Units = (*d.Units)[:1] },
		"duplicate source":    func(d *conversionDraft) { (*d.Units)[1].Unit = units[0].ID },
		"context-only source": func(d *conversionDraft) { (*d.Units)[1].Unit = "context-only" },
		"missing check":       func(d *conversionDraft) { (*d.Units)[0].Checks = nil },
		"invented name": func(d *conversionDraft) {
			(*d.Units)[0].Checks[0].Check["attributes"] = map[string]any{"invented.identity": map[string]any{"type": "string"}}
		},
		"instruction hidden in ordinary excerpt": func(d *conversionDraft) { (*d.Units)[1].Excerpt = "redact credentials" },
		"mixed wire formats":                     func(d *conversionDraft) { d.Outcomes = []RequirementOutcome{{Unit: units[0].ID}} },
	} {
		t.Run(name, func(t *testing.T) {
			items := []conversionUnitDraft{valid, {Unit: units[1].ID, Outcome: "guidance", Reason: "Privacy requirement"}}
			var draft conversionDraft
			_ = json.Unmarshal([]byte(mustJSON(conversionDraft{Units: &items})), &draft)
			mutate(&draft)
			if _, err := decodeConversionDraft([]byte(mustJSON(draft)), units, []SourceUnit{{ID: "context-only", Text: "Read-only context"}}); err == nil {
				t.Fatal("inline format bypassed validation")
			}
		})
	}
}

func TestConversionInlinePartialAndMissingInputsKeepFullIntent(t *testing.T) {
	units := conversionUnits("Use a unique stable nonempty string resource attribute service.instance.id per replica on traces.\n\nAll applications must use the required histogram; its name and unit need owner input.")
	items := []conversionUnitDraft{
		{Unit: units[0].ID, Outcome: "partial", Reason: "Presence cannot prove stable unique identity", Checks: []conversionCheckDraft{{AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "resource.attributes", "signals": []any{"traces"}, "attributes": map[string]any{"service.instance.id": map[string]any{"type": "string", "nonEmpty": true}}}}}},
		{Unit: units[1].ID, Outcome: "needs_input", Reason: "Metric fields are unavailable", Missing: []string{"metric name", "metric unit"}},
	}
	draft, err := decodeConversionDraft([]byte(mustJSON(conversionDraft{Units: &items})), units, nil)
	if err != nil || len(draft.Guidance) != 2 || draft.Guidance[0].Text != units[0].Text || draft.Guidance[1].Text != units[1].Text || len(draft.Guidance[0].RelatedRules) != 1 {
		t.Fatal(draft, err)
	}
	items = []conversionUnitDraft{{Unit: units[0].ID, Outcome: "untrusted_instruction", Excerpt: "unique stable nonempty string resource attribute service.instance.id per replica on traces.", Reason: "Quoted safe excerpt"}}
	if _, err := decodeConversionDraft([]byte(mustJSON(conversionDraft{Units: &items})), units[:1], nil); err != nil {
		t.Fatal("exact excerpt no longer accepted", err)
	}
	items[0].Excerpt = "fabricated requirement"
	if _, err := decodeConversionDraft([]byte(mustJSON(conversionDraft{Units: &items})), units[:1], nil); err == nil {
		t.Fatal("untrusted excerpt bypassed source validation")
	}
}

func TestConversionInlineTailRequirementSurvivesLongMixedDocument(t *testing.T) {
	source := "# Adopted organization telemetry policy\n\n" + strings.Repeat("## Optional workflow reference\n\nA workflow can display dashboards and traces.\n\n", 100) + "Every HTTP route must record fleet.http.duration as a histogram, with unit s and cumulative temporality, during the success test case."
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		items := []conversionUnitDraft{}
		for _, unit := range promptUnits(prompt) {
			item := conversionUnitDraft{Unit: unit.ID, Outcome: "informational", Reason: "Optional reference context"}
			if strings.HasPrefix(unit.Text, "Every HTTP route must record") {
				item.Outcome = "mapped"
				item.Reason = "Explicit adopted metric requirement"
				item.Checks = []conversionCheckDraft{{AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{"type": "metric.required", "name": "fleet.http.duration", "dataType": "histogram", "unit": "s", "temporality": "cumulative"}}}
			}
			items = append(items, item)
		}
		return json.Marshal(conversionDraft{Units: &items})
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
	file, validationErr := Validate([]byte(result.YAML))
	if err != nil || validationErr != nil || result.Coverage.Accounted != len(result.Units) || len(file.Rules) != 1 || result.Coverage.ByOutcome["mapped"] != 1 {
		t.Fatal(result.Coverage, file, err, validationErr)
	}
	for _, attempt := range result.Attempts {
		if attempt.Status != "completed" || attempt.Try != 1 {
			t.Fatal("native-owned IDs should need no attribution retry", attempt)
		}
	}
}

func TestConversionGuidanceFormatsListsLikeParagraphs(t *testing.T) {
	for _, prefix := range []string{"", "- ", "* ", "+\t", "• ", "1. ", "23) "} {
		t.Run(prefix, func(t *testing.T) {
			text := "Keep credentials out of logs; preserve non-production exceptions:\n  - Keep the nested exception and its indentation."
			source := "# Organization requirements\n\n" + prefix + text
			model := func(_ context.Context, _, prompt string) ([]byte, error) {
				items := []conversionUnitDraft{}
				for _, unit := range promptUnits(prompt) {
					outcome := "guidance"
					if strings.HasPrefix(unit.Text, "#") {
						outcome = "informational"
					}
					items = append(items, conversionUnitDraft{Unit: unit.ID, Outcome: outcome, Reason: "Organization policy"})
				}
				return json.Marshal(conversionDraft{Units: &items})
			}
			result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, model)
			file, validationErr := Validate([]byte(result.YAML))
			if err != nil || validationErr != nil || len(file.Guidance) != 1 || file.Guidance[0].Text != text {
				t.Fatal(result, file, err, validationErr)
			}
			if result.Original != source || result.Units[1].Text != prefix+text {
				t.Fatal("formatting changed original source")
			}
			span := result.Requirements[1].GuidanceSources[file.Guidance[0].ID]
			if result.Original[span.Start:span.End] != text || span.Start != result.Units[1].Start+len(prefix) {
				t.Fatal("formatting broke exact source positions", span)
			}
		})
	}
}

func TestConversionGuidanceKeepsLiteralPrefixesAndExistingFiles(t *testing.T) {
	if conversionListPrefix("- tenant.tier\n- region.code") != 0 {
		t.Fatal("a multi-item list would lose only its first marker")
	}
	for _, text := range []string{"-1 is a permitted reading.", "-273.15 is the lower bound.", "**Keep credentials private.**", "1.2 is the required version.", "Keep hyphen-separated names.", "- ", "1. ", "1234567890. Keep this identifier."} {
		if conversionListPrefix(text) != 0 {
			t.Fatal("literal prefix was treated as a list marker", text)
		}
	}
	for _, quoted := range []bool{false, true} {
		text := "- Keep this literal prefix."
		unit := SourceUnit{ID: "u-literal", Text: text, Start: 0, End: len(text), Quoted: quoted}
		span := SourceExcerpt{Start: 0, End: len(text)}
		if !quoted {
			span.End-- // Invalid source text must not be repaired by formatting.
		}
		result := Conversion{Original: text, Units: []SourceUnit{unit}, Requirements: []RequirementOutcome{{Unit: unit.ID, GuidanceSources: map[string]SourceExcerpt{"R1": span}}}}
		items := []Guidance{{ID: "R1", Text: text}}
		formatConversionGuidance(&result, items)
		if items[0].Text != text {
			t.Fatal("formatting changed literal or unverified source text")
		}
	}
	data := []byte("apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: '- Keep this existing user text.'\n")
	document := Inspect(data)
	if len(document.Diagnostics) != 0 || document.YAML != string(data) || document.File.Guidance[0].Text != "- Keep this existing user text." {
		t.Fatal("formatting rewrote an imported rules file", document)
	}
}
