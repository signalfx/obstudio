package organizationrules

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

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
