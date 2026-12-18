package organizationrules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCIGateWritesReadableFailureAndReviewReports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reports", "organization-rules-ci.json")
	report := CIGateReport{Mode: "agent", Status: "FAIL", Issues: []CIIssue{{Code: "source_mismatch", Path: "app.py", Message: "Changed | <script>"}}, Reviews: []GuidanceAssessment{{ID: "R1", Status: "concern", Reason: "Credential is logged"}}}
	report.Submitted = []CIRuntimeCheck{{RuleID: "R2", Status: "FAIL", Reason: "![submitted evidence](https://example.invalid/image)"}}
	report.Runtime = &CIRuntimeSummary{Status: "BLOCKED", Checks: []CIRuntimeCheck{{RuleID: "R2", Status: "BLOCKED", Reason: "![runtime evidence](https://example.invalid/image)"}}}
	if err := WriteCIGateReport(path, report); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(strings.TrimSuffix(path, ".json") + ".md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "What blocks merging") || !strings.Contains(string(data), "Credential is logged") || strings.Contains(string(data), "<script>") {
		t.Fatal(string(data))
	}
	if !strings.Contains(string(data), "Submitted checks") ||
		!strings.Contains(string(data), `!\[submitted evidence\](https://example.invalid/image)`) ||
		!strings.Contains(string(data), `!\[runtime evidence\](https://example.invalid/image)`) {
		t.Fatal(string(data))
	}
}
