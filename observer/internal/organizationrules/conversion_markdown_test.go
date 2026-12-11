package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestConversionCommonMarkPreservesHeadingsTablesAndExceptions(t *testing.T) {
	source := "Organization telemetry\n======================\n\nX\n-\n\nFor production applications:\n\nAttribute | Type | Signals\n--- | --- | ---\norganization.owner | string | traces\n\nHealth-only applications are exempt.\n"
	units := conversionUnits(source)
	if len(units) != 3 {
		t.Fatalf("lost block structure: %+v", units)
	}
	if units[0].Section != "Organization telemetry" || units[1].Section != "Organization telemetry / X" || units[2].Section != "Organization telemetry / X" {
		t.Fatal(units)
	}
	if !strings.Contains(units[2].Text, "For production applications:") || !strings.Contains(units[2].Text, "Attribute | Type | Signals") || !strings.Contains(units[2].Text, "Health-only applications are exempt.") {
		t.Fatal(units[2])
	}
	for _, unit := range units {
		if source[unit.Start:unit.End] != unit.Text {
			t.Fatal("source offsets changed", unit)
		}
	}
}

func TestConversionDoesNotTreatAReadableStaticBadgeAsMissingContent(t *testing.T) {
	for _, tc := range []struct {
		name, image string
		unreadable  int
	}{
		{"static label", "![Stable](https://img.shields.io/badge/-stable-lightgreen)", 0},
		{"static label without leading dash", "![Alpha](https://img.shields.io/badge/alpha-mediumpurple)", 0},
		{"static initials with expanded label", "![Release Candidate](https://img.shields.io/badge/-rc-mediumorchid)", 0},
		{"real diagram", "![Stable](https://policy.example.invalid/deploy.png)", 1},
		{"mismatched label", "![Stable](https://img.shields.io/badge/-development-blue)", 1},
		{"dynamic badge", "![Stable](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fexample.invalid)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "| Metric | Type | Unit | Stability |\n| --- | --- | --- | --- |\n| app.duration | Histogram | s | " + tc.image + " |"
			issues, err := documentContentIssues(SourceDocument{Format: "markdown", Content: source})
			if err != nil || len(issues) != tc.unreadable {
				t.Fatalf("readable-source issues=%+v, want %d unreadable, err=%v", issues, tc.unreadable, err)
			}
		})
	}
}

func TestConversionBareFieldListsKeepScopeAndFollowingQualifier(t *testing.T) {
	for name, source := range map[string]SourceDocument{
		"markdown": {Format: "md", Content: "Only the browser application must include the following RUM fields. Other applications are exempt.\n\n- crm.account\n- crm.region\n\nThese fields must also be available in its RUM MetricSet.\n"},
		"html":     {Format: "html", Content: "<p>Only the browser application must include the following RUM fields. Other applications are exempt.</p><ul><li>crm.account</li><li>crm.region</li></ul><p>These fields must also be available in its RUM MetricSet.</p>"},
		"adf":      {Format: "adf", Content: `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Only the browser application must include the following RUM fields. Other applications are exempt."}]},{"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"crm.account"}]}]},{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"crm.region"}]}]}]},{"type":"paragraph","content":[{"type":"text","text":"These fields must also be available in its RUM MetricSet."}]}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			text, err := sourceText(source)
			if err != nil {
				t.Fatal(err)
			}
			units := conversionUnits(text)
			if len(units) != 1 {
				t.Fatalf("field names were detached from their scope: %d units", len(units))
			}
			for _, required := range []string{"Only the browser", "Other applications are exempt", "crm.account", "crm.region", "its RUM MetricSet"} {
				if !strings.Contains(units[0].Text, required) {
					t.Fatalf("lost %q", required)
				}
			}
			if text[units[0].Start:units[0].End] != units[0].Text {
				t.Fatal("source offsets no longer address the complete clause")
			}
		})
	}
	if units := conversionUnits("- Record the metric.\n- Redact credentials.\n"); len(units) != 2 {
		t.Fatal("independent policy bullets were merged")
	}
}

func TestConversionBareFirstBulletKeepsIndependentInstructionsSeparate(t *testing.T) {
	source := "- Tracing\n- All applications must propagate trace context.\n- Logs must not include credentials."
	units := conversionUnits(source)
	if len(units) != 3 {
		t.Fatalf("a short first bullet absorbed independent requirements: %+v", units)
	}
	for index, text := range strings.Split(source, "\n") {
		if units[index].Text != text || source[units[index].Start:units[index].End] != text {
			t.Fatalf("instruction or source offsets changed: %+v", units[index])
		}
	}
}

func TestConversionMarkdownResolvesDistantReferenceLinksWithoutFetching(t *testing.T) {
	source := "# Policy\n\nAll applications must follow [Privacy Standard][privacy].\n\n" + strings.Repeat("Background context.\n\n", 40) + "[privacy]: https://example.invalid/security/privacy \"Privacy requirements\"\n"
	units := conversionUnits(source)
	var found bool
	for _, unit := range units {
		if strings.Contains(unit.Text, "must follow") {
			found = true
			if len(unit.Links) != 1 || unit.Links[0].Destination != "https://example.invalid/security/privacy" || unit.Links[0].Label != "Privacy Standard" || unit.Links[0].Line != 3 {
				t.Fatalf("reference context missing: %+v", unit)
			}
			if strings.Contains(unit.Text, "https://") || source[unit.Start:unit.End] != unit.Text {
				t.Fatal("rewrote original source")
			}
		}
	}
	if !found {
		t.Fatal("lost requirement")
	}
}

func TestConversionMarkdownDoesNotResolveLinksOrHeadingsInsideExamples(t *testing.T) {
	source := "# Organization policy\n\n```md\n# Example only\nFollow [Example](https://example.invalid/inside-code).\n```\n\n> ## Quoted heading\n> Reference content.\n\n    # Indented example\n    Follow [Example](https://example.invalid/inside-code).\n\nNever export credentials.\n"
	units := conversionUnits(source)
	for _, unit := range units {
		if unit.Section != "Organization policy" {
			t.Fatal("example heading changed policy context", unit)
		}
		if strings.Contains(unit.Text, "inside-code") && len(unit.Links) != 0 {
			t.Fatal("code example became a live reference", unit)
		}
	}
}

func TestConversionResolvedReferenceIsValidatedAgainstItsSourceUnit(t *testing.T) {
	units := conversionUnits("Application logs must follow [privacy][p].\n\n[p]: https://example.invalid/privacy\n")
	item := conversionUnitDraft{Unit: units[0].ID, Outcome: "needs_input", Reason: "Required policy was not supplied", Missing: []string{"privacy policy"}, Unreadable: []string{"https://example.invalid/privacy"}}
	items := []conversionUnitDraft{item}
	if _, err := decodeConversionDraft([]byte(mustJSON(conversionDraft{Units: &items})), units[:1], nil); err != nil {
		t.Fatal("rejected actual resolved reference", err)
	}
	items[0].Unreadable = []string{"https://example.invalid/invented"}
	if _, err := decodeConversionDraft([]byte(mustJSON(conversionDraft{Units: &items})), units[:1], nil); err == nil {
		t.Fatal("accepted invented reference")
	}
}

func TestConversionReferenceContextIsBoundedAndGapsStayPartial(t *testing.T) {
	source := strings.Repeat("Logs must follow [privacy][p].\n\n", 20) + "[p]: https://example.invalid/" + strings.Repeat("a", 5000) + "\n"
	units := conversionUnits(source)
	metadataBytes, gaps := 0, 0
	for _, unit := range units {
		metadataBytes += conversionUnitBytes(unit) - len(unit.Text) - len(unit.ContextIssue)
		if unit.ContextIssue != "" {
			gaps++
		}
	}
	if metadataBytes > 64*1024 || gaps == 0 {
		t.Fatalf("unbounded context or silent truncation: bytes=%d gaps=%d", metadataBytes, gaps)
	}
	if batches := planConversionBatches(units); len(batches[0]) != 1 {
		t.Fatal("reference metadata ignored by batch budget", len(batches[0]))
	}
	result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, informationalDraftModel)
	if err != nil || result.Coverage.Completeness != "partial" || result.Coverage.Unreadable == 0 {
		t.Fatalf("reference gap became complete: %+v %v", result.Coverage, err)
	}
}

func TestMetricTableRetainsAdoptionAndRowEvidence(t *testing.T) {
	source := "# Telemetry standard\n\nEvery HTTP route must emit the metrics in the table below.\n\n" +
		"Name | Instrument Type | Unit (UCUM)\n--- | --- | ---\n" +
		"`http.server.request.duration` | Histogram | `s`\n" +
		"`http.server.request.body.size` | Histogram | `By`\n\n" +
		"## Examples\n\nOptional names are examples only.\n"
	units := conversionUnits(source)
	if len(units) != 4 || !strings.Contains(units[1].Text, "Every HTTP route") ||
		!strings.Contains(units[1].Text, "http.server.request.duration") ||
		!strings.Contains(units[1].Text, "http.server.request.body.size") {
		t.Fatalf("the adopted table was detached from its lead-in: %+v", units)
	}
	unit := units[1]
	if source[unit.Start:unit.End] != unit.Text {
		t.Fatalf("combined unit lost the original range: %+v", unit)
	}
}

func TestConversionRejectsMetricFieldsFromOtherRows(t *testing.T) {
	source := "All HTTP routes must emit both metrics for the success test case:\n\n" +
		"| Name | Data type | Unit (UCUM) |\n| --- | --- | --- |\n" +
		"| `http.server.request.duration` | Histogram | `s` |\n" +
		"| `http.server.active_requests` | Gauge | `{request}` |\n"
	for _, test := range []struct {
		name, kind, unit, want string
		blank                  string
	}{
		{"right row", "histogram", "s", "", ""},
		{"other unit", "histogram", "{request}", "check.unit", ""},
		{"other type", "gauge", "s", "check.dataType", ""},
		{"blank unit", "histogram", "{request}", "check.unit", "unit"},
		{"blank type", "gauge", "s", "check.dataType", "type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := source
			switch test.blank {
			case "unit":
				input = strings.Replace(input, "Histogram | `s`", "Histogram |", 1)
			case "type":
				input = strings.Replace(input, "Histogram | `s`", " | `s`", 1)
			}
			units := conversionUnits(input)
			items := []conversionUnitDraft{{Unit: units[0].ID, Outcome: "mapped", Reason: "Metric table", Checks: []conversionCheckDraft{
				{AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{
					"type": "metric.required", "name": "http.server.request.duration", "dataType": test.kind, "unit": test.unit,
				}},
			}}}
			raw, err := json.Marshal(conversionDraft{Units: &items})
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeConversionDraft(raw, units, nil)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var rejected *conversionValidationError
			if !errors.As(err, &rejected) || !strings.Contains(rejected.feedback, test.want) {
				t.Fatalf("result = %v, want rejection for %s", err, test.want)
			}
		})
	}
}

func TestConversionUsesTheNamedAttributeRowValueType(t *testing.T) {
	const source = "Every HTTP route must emit a server entry span for the success test case with the attributes in this table:\n\n" +
		"| Key | Value Type | Requirement Level |\n| --- | --- | --- |\n" +
		"| server.port | int | Required |\n| server.address | string | Required |\n| demo.labels | string[] | Required |"
	units := conversionUnits(source)
	for _, tc := range []struct {
		name, key, kind string
		wantError       bool
	}{
		{"integer alias", "server.port", "integer", false},
		{"neighbor's type", "server.port", "string", true},
		{"stated string", "server.address", "string", false},
		{"array is not scalar", "demo.labels", "string", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := []conversionUnitDraft{{Unit: units[0].ID, Outcome: "mapped", Reason: "Required typed attribute", Checks: []conversionCheckDraft{{
				AppliesTo: "all_http_routes", Cases: []string{"success"},
				Check: map[string]any{
					"type": "span.required", "select": map[string]any{"role": "entry"}, "kind": "SERVER",
					"attributes": map[string]any{tc.key: map[string]any{"type": tc.kind}},
				},
			}}}}
			raw, err := json.Marshal(conversionDraft{Units: &items})
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeConversionDraft(raw, units, nil)
			if (err != nil) != tc.wantError {
				t.Fatalf("wrong source validation result: %v", err)
			}
		})
	}
}

func TestConversionMetricDurationUsesSourceUnit(t *testing.T) {
	for _, test := range []struct {
		name, source, proposed, want string
	}{
		{"canonical from prose", "Every route must record request.duration as a histogram in seconds.", "s", "s"},
		{"metric type used as a noun", "Every route must record the `request.duration` histogram in seconds.", "s", "s"},
		{"normalize prose spelling", "Every route must record request.duration as a histogram in milliseconds.", "milliseconds", "ms"},
		{"normalize case in prose", "Every route must record request.duration as a histogram in Milliseconds.", "milliseconds", "ms"},
		{"preserve an exact unit label", "All applications must emit request.duration with the literal unit `seconds`.", "seconds", "seconds"},
		{"keep a threshold separate", "All applications must emit request.duration. Report requests slower than 500 milliseconds.", "ms", ""},
		{"reject other metric units", "All applications must record request.duration in seconds and other.duration in milliseconds.", "ms", ""},
		{"reject another literal unit in the same paragraph", "All applications must record request.duration in seconds and use unit `ms` for other.duration.", "ms", ""},
		{"do not resolve alternatives", "All applications must record request.duration in seconds or milliseconds.", "s", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			units := conversionUnits(test.source)
			items := []conversionUnitDraft{{Unit: units[0].ID, Outcome: "mapped", Reason: "Named metric with time unit", Checks: []conversionCheckDraft{
				{AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{
					"type": "metric.required", "name": "request.duration", "unit": test.proposed,
				}},
			}}}
			output, err := json.Marshal(conversionDraft{Units: &items})
			if err != nil {
				t.Fatal(err)
			}
			draft, err := decodeConversionDraft(output, units, nil)
			if test.want == "" {
				if err == nil {
					t.Fatal("accepted a unit from outside this metric's definition")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var rule Rule
			if err := json.Unmarshal(draft.Rules[0], &rule); err != nil {
				t.Fatal(err)
			}
			if got := rule.Check["unit"]; got != test.want {
				t.Errorf("unit = %q, want %q", got, test.want)
			}
		})
	}
}

func TestConversionDoesNotInferDataTypeFromSDKInstrument(t *testing.T) {
	source := "Every application must emit both metrics during the success test case:\n\n" +
		"| Metric | Instrument Type | Unit |\n| --- | --- | --- |\n" +
		"| request.duration | Histogram | s |\n| queue.depth | Gauge | {item} |"
	unit := conversionUnits(source)[0]
	for _, tt := range []struct {
		name, shape, export string
		want                string
	}{
		{"request.duration", "histogram", "", "check.dataType"},
		{"queue.depth", "gauge", "", "check.dataType"},
		{"request.duration", "exponential_histogram", "request.duration must be exported as an exponential_histogram.", ""},
		{"request.duration", "histogram", "queue.depth must be exported as a histogram.", "check.dataType"},
	} {
		check := map[string]any{"type": "metric.required", "name": tt.name, "dataType": tt.shape}
		if got := conversionMetricRowConflict(check, unit.MetricRows, source+"\n"+tt.export); got != tt.want {
			t.Errorf("metric %s shape %s: got %q, want %q", tt.name, tt.shape, got, tt.want)
		}
	}
}

func TestConversionChecksTemporalityAndMonotonicityAgainstTheNamedMetricRow(t *testing.T) {
	source := "| Metric | Data Type | Unit | Temporality | Monotonic |\n| --- | --- | --- | --- | --- |\n" +
		"| work.items | sum | {item} | cumulative | true |\n| work.bytes | sum | By | delta | false |"
	unit := conversionUnits(source)[0]
	for _, tc := range []struct {
		label, name, temporality string
		monotonic                bool
		want                     string
	}{
		{"first row", "work.items", "cumulative", true, ""},
		{"temporality from neighbor", "work.items", "delta", true, "check.temporality"},
		{"monotonicity from neighbor", "work.items", "cumulative", false, "check.monotonic"},
		{"second row", "work.bytes", "delta", false, ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			check := map[string]any{"type": "metric.required", "name": tc.name, "dataType": "sum", "temporality": tc.temporality, "monotonic": tc.monotonic}
			items := []conversionUnitDraft{{Unit: unit.ID, Outcome: "mapped", Reason: "Adopted metric row", Checks: []conversionCheckDraft{{
				AppliesTo: "all_applications", Cases: []string{"success"}, Check: check,
			}}}}
			raw, err := json.Marshal(conversionDraft{Units: &items})
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeConversionDraft(raw, []SourceUnit{unit}, nil)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var rejected *conversionValidationError
			if !errors.As(err, &rejected) || !strings.Contains(rejected.feedback, tc.want) {
				t.Fatalf("expected rejection for %s, got %v", tc.want, err)
			}
		})
	}
}
