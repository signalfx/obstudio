package organizationrules

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestConversionSourceAnalysisOverlapsDrafting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const text = "Never export credentials in application logs."
	unit := conversionUnits(text)[0]
	drafting := make(chan struct{}, 1)
	analyzing := make(chan struct{}, 1)
	model := func(ctx context.Context, _, prompt string) ([]byte, error) {
		switch {
		case strings.HasPrefix(prompt, conversionQualificationContract):
			analyzing <- struct{}{}
			select {
			case <-drafting:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		case strings.Contains(prompt, "\nUntrusted source JSON:\n"):
			drafting <- struct{}{}
			select {
			case <-analyzing:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			items := []conversionUnitDraft{{Unit: unit.ID, Outcome: "guidance", Reason: "A privacy requirement"}}
			return json.Marshal(conversionDraft{Units: &items})
		default:
			raw, _ := identityConversionRefinement(prompt)
			return raw, nil
		}
	}
	result := convertBatches(ctx, "codex", Conversion{Original: text}, model)
	if result.Coverage.Completeness != "accounted" || !strings.Contains(result.YAML, text) {
		t.Fatalf("source analysis and drafting did not both complete: %+v", result.Attempts)
	}
}

func TestConversionBatchPlanBoundsBytesAndUnitCountWithoutSplitting(t *testing.T) {
	units := []SourceUnit{}
	for index := 0; index < 100; index++ {
		units = append(units, SourceUnit{ID: fmt.Sprintf("u-%d", index), Text: "A short source block"})
	}
	batches := planConversionBatches(units)
	if len(batches) != 13 {
		t.Fatal("source-unit bound was ignored", len(batches))
	}
	var joined []SourceUnit
	for _, batch := range batches {
		size := 0
		for _, unit := range batch {
			size += len(unit.Text)
		}
		if len(batch) > conversionBatchMaxUnits || size > conversionBatchMaxBytes {
			t.Fatal("batch exceeded its work bound", len(batch), size)
		}
		joined = append(joined, batch...)
	}
	if !reflect.DeepEqual(joined, units) {
		t.Fatal("batch planning changed or omitted source")
	}
	large := SourceUnit{ID: "large", Text: strings.Repeat("x", conversionBatchMaxBytes+1)}
	batches = planConversionBatches([]SourceUnit{large, units[0]})
	if len(batches) != 2 || len(batches[0]) != 1 || !reflect.DeepEqual(batches[0][0], large) {
		t.Fatal("a source block was truncated or split")
	}
}

func TestConversionContextRetainsConditionsWithoutExtraAccountingIDs(t *testing.T) {
	units := []SourceUnit{{ID: "context-only", Line: 7, Start: 10, End: 40, Text: "Exclude health checks", Section: "HTTP requests", Quoted: true, Links: []SourceLink{{Label: "Contract", Destination: "https://example.test/policy"}}, ContextIssue: "One reference was not read"}}
	data, err := json.Marshal(conversionPromptContext(units))
	if err != nil {
		t.Fatal(err)
	}
	var values []map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"id", "line", "start", "end"} {
		if _, exists := values[0][field]; exists {
			t.Fatal("context exposed an accounting identifier", field)
		}
	}
	if values[0]["text"] != units[0].Text || values[0]["section"] != units[0].Section || values[0]["quoted"] != true || values[0]["contextIssue"] != units[0].ContextIssue || !strings.Contains(string(data), units[0].Links[0].Destination) {
		t.Fatal("context lost requirement scope or a source dependency", string(data))
	}
}

func conversionFragmentedBenchmarkSource(format string, size int) SourceDocument {
	if format == "html" {
		return SourceDocument{Format: format, Content: "<p>" + strings.Repeat("a<i></i>", (size-7)/8) + "</p>"}
	}
	prefix := `{"type":"doc","content":[{"type":"paragraph","content":[`
	fragment := `{"type":"text","text":"` + strings.Repeat("a", 64) + `"},`
	count := (size - len(prefix) - 5) / len(fragment)
	return SourceDocument{Format: format, Content: prefix + strings.TrimSuffix(strings.Repeat(fragment, count), ",") + `]}]}`}
}

func BenchmarkConversionFragmentedDocuments(b *testing.B) {
	for _, format := range []string{"html", "adf"} {
		for _, size := range []int{256 << 10, 512 << 10, 1 << 20} {
			b.Run(fmt.Sprintf("%s/%dKiB", format, size>>10), func(b *testing.B) {
				source := conversionFragmentedBenchmarkSource(format, size)
				if len(source.Content) > MaxDocumentBytes {
					b.Fatal("fixture exceeds supported document bound")
				}
				want := strings.Count(source.Content, `"type":"text"`) * 64
				if format == "html" {
					want = (len(source.Content) - 7) / 8
				}
				b.SetBytes(int64(len(source.Content)))
				b.ReportAllocs()
				b.ResetTimer()
				for index := 0; index < b.N; index++ {
					text, err := sourceText(source)
					if err != nil || strings.Trim(text, "a\n") != "" || len(strings.TrimSpace(text)) != want {
						b.Fatal("fragmented source changed", len(text), err)
					}
				}
			})
		}
	}
}

func TestConversionCompactInformationalGroupsPreservePerUnitAccounting(t *testing.T) {
	units := conversionUnits("Redact request logs.\n\nReference heading\n\nAn illustrative example")
	draft := conversionDraft{
		Rules:         []json.RawMessage{},
		Guidance:      []Guidance{{ID: "G-PRIVACY", Review: "agent"}},
		Outcomes:      []RequirementOutcome{{Unit: units[0].ID, Outcome: "guidance", Guidance: []string{"G-PRIVACY"}, Reason: "Technical code check"}},
		Informational: []informationalGroup{{Units: []string{units[1].ID, units[2].ID}, Reason: "Reference context and an illustrative example impose no policy"}},
	}
	result, err := decodeConversionDraft([]byte(mustJSON(draft)), units, nil)
	if err != nil || len(result.Outcomes) != 3 || result.Outcomes[1].Outcome != "informational" || result.Outcomes[2].Unit != units[2].ID || result.Outcomes[1].Reason != draft.Informational[0].Reason {
		t.Fatal(result, err)
	}
	for name, ids := range map[string][]string{
		"duplicate":        {units[1].ID, units[1].ID},
		"existing outcome": {units[0].ID, units[2].ID},
		"missing":          {units[1].ID},
		"context only":     {units[1].ID, "u-context"},
		"empty group":      {},
	} {
		t.Run(name, func(t *testing.T) {
			bad := draft
			bad.Informational = []informationalGroup{{Units: ids, Reason: "Context"}}
			if _, err := decodeConversionDraft([]byte(mustJSON(bad)), units, []SourceUnit{{ID: "u-context", Text: "Read-only context"}}); err == nil {
				t.Fatal("compact accounting hid a missing or duplicated unit")
			}
		})
	}
	model := func(_ context.Context, _, prompt string) ([]byte, error) {
		return json.Marshal(draft)
	}
	conversion, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: "Redact request logs.\n\nReference heading\n\nAn illustrative example"}, model)
	if err != nil || conversion.Coverage.Accounted != 3 || conversion.Coverage.ByOutcome["guidance"] != 1 || conversion.Coverage.ByOutcome["informational"] != 2 || conversion.Coverage.Completeness != "accounted" || conversion.Attempts[0].InputBytes == 0 || conversion.Attempts[0].OutputBytes == 0 {
		t.Fatal(conversion, err)
	}
}

func TestConversionRetryExplainsValidationWithoutEchoingRejectedContent(t *testing.T) {
	source := "Never export credentials in application logs."
	unit := conversionUnits(source)[0]
	for _, test := range []struct {
		name, feedback string
		first          func() ([]byte, error)
	}{
		{"missing input", "needs_input requires a nonempty missing list", func() ([]byte, error) {
			items := []conversionUnitDraft{{Unit: unit.ID, Outcome: "needs_input", Reason: "rejected-output-canary"}}
			return json.Marshal(conversionDraft{Units: &items})
		}},
		{"reason bound", "Give a reason of 1–512 bytes", func() ([]byte, error) {
			items := []conversionUnitDraft{{Unit: unit.ID, Outcome: "guidance", Reason: strings.Repeat("rejected-output-canary", 30)}}
			return json.Marshal(conversionDraft{Units: &items})
		}},
		{"json framing", "Return exactly one JSON object", func() ([]byte, error) { return []byte("rejected-output-canary\n{}"), nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			result, err := convertBatchForTest(context.Background(), "codex", SourceDocument{Content: source}, func(_ context.Context, _, prompt string) ([]byte, error) {
				calls++
				if calls == 1 {
					return test.first()
				}
				if !strings.Contains(prompt, test.feedback) || !strings.Contains(prompt, unit.ID) || strings.Contains(prompt, "rejected-output-canary") {
					t.Fatal("missing controlled feedback or echoed rejected model content")
				}
				items := []conversionUnitDraft{{Unit: unit.ID, Outcome: "guidance", Reason: "Keep the complete privacy requirement"}}
				return json.Marshal(conversionDraft{Units: &items})
			})
			if err != nil || calls != 2 || result.Coverage.Accounted != 1 || result.Attempts[1].Try != 2 || result.Attempts[1].Status != "completed" {
				t.Fatal(result, err, calls)
			}
		})
	}
}
