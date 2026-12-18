package organizationrules

import (
	"context"
	"sync"
	"testing"
)

func TestConversionProgressReportsOnlyAcceptedSections(t *testing.T) {
	var mu sync.Mutex
	var progress []ConversionProgress
	ctx := WithConversionProgress(context.Background(), func(p ConversionProgress) { mu.Lock(); defer mu.Unlock(); progress = append(progress, p) })
	result, err := convertBatchForTest(ctx, "codex", SourceDocument{Content: "First requirement\n\nSecond requirement"}, func(_ context.Context, _, prompt string) ([]byte, error) { return informationalDraft(prompt) })
	if err != nil {
		t.Fatal(err)
	}
	if len(progress) < 3 {
		t.Fatal(progress)
	}
	last := progress[len(progress)-1]
	if last.Phase != "validating" || last.Completed != result.Coverage.Accounted || last.Total != len(result.Units) {
		t.Fatal(last, result.Coverage)
	}
}
