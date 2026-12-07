package organizationrules

import (
	"context"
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
