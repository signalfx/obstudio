package organizationrules

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrganizationLabelsKeepFullAuditOrderAcrossReportSubsets(t *testing.T) {
	root := t.TempDir()
	audit := map[string]any{"kind": "otel-audit", "organization_rules": map[string]any{"auditFindings": []any{
		map[string]any{"id": "ORG-later", "priority": "deferred"},
		map[string]any{"id": "ORG-first", "priority": "required"},
		map[string]any{"id": "ORG-second", "priority": "required"},
		map[string]any{"id": "ORG-G-R3", "priority": "required"},
	}}}
	data, _ := json.Marshal(audit)
	auditPath := filepath.Join(root, "otel-audit.json")
	if err := os.WriteFile(auditPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	labels, err := FindingLabels(auditPath)
	if err != nil || labels["ORG-first"] != "org-1" || labels["ORG-second"] != "org-2" || labels["ORG-G-R3"] != "org-3" || labels["ORG-later"] != "org-4" {
		t.Fatal(labels, err)
	}
	for _, name := range []string{"otel-audit.json", "otel-instrumentation.json", "otel-verify.json"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, name)
			value := map[string]any{"findings": []any{map[string]any{"id": "ORG-second", "ruleId": "R2"}}}
			if err := WriteReportHTML(path, value); err != nil {
				t.Fatal(err)
			}
			if err := WriteGuidanceReportHTML(path, GuidanceReport{Guidance: []GuidanceAssessment{{ID: "R3", Status: "agent_reviewed"}}}); err != nil {
				t.Fatal(err)
			}
			htmlName := map[string]string{"otel-audit.json": "otel.html", "otel-instrumentation.json": "otel-instrumentation.html", "otel-verify.json": "otel-verify.html"}[name]
			raw, _ := os.ReadFile(filepath.Join(root, htmlName))
			text := string(raw)
			if !strings.Contains(text, `<code>org-2</code>`) || strings.Contains(text, `<code>org-1</code>`) || !strings.Contains(text, `data-finding-id="ORG-second"`) || !strings.Contains(text, `org-3 · R3`) {
				t.Fatal(text)
			}
		})
	}
	// Custom output directories use the map resolved from the actual --audit input.
	custom := filepath.Join(t.TempDir(), "otel-verify.json")
	if err := WriteReportHTML(custom, map[string]any{"findings": []any{map[string]any{"id": "ORG-second", "ruleId": "R2"}}}, labels); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(filepath.Dir(custom), "otel-verify.html"))
	if !strings.Contains(string(raw), `<code>org-2</code>`) {
		t.Fatal(string(raw))
	}
	after, _ := os.ReadFile(auditPath)
	if string(after) != string(data) {
		t.Fatal("rendering changed canonical audit identities")
	}
}

func TestOrganizationLabelsRejectAmbiguousAuditAndPreserveLegacyInventory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "otel-audit.json")
	for _, source := range []string{
		`{"kind":"otel-audit","organization_rules":{"auditFindings":[{"id":"A","priority":"required"},{"id":"A","priority":"required"}]}}`,
		`{"kind":"otel-audit","organization_rules":{"auditFindings":[{"id":"A","priority":"unknown"}]}}`,
		`{`,
	} {
		_ = os.WriteFile(path, []byte(source), 0600)
		if _, err := FindingLabels(path); err == nil {
			t.Fatal("ambiguous audit accepted", source)
		}
	}
	_ = os.WriteFile(path, []byte(`{"inventory":{}}`), 0600)
	labels, err := FindingLabels(path)
	if err != nil || len(labels) != 0 {
		t.Fatal(labels, err)
	}
}

func TestOrganizationHTMLRetainsReportAndEscapesSource(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "otel-audit.json")
	htmlPath := filepath.Join(root, "otel.html")
	before := `<!doctype html><html><body><h1>Existing audit</h1><img src="architecture.svg"><p>Keep this</p></body></html>`
	_ = os.WriteFile(htmlPath, []byte(before), 0600)
	report := map[string]any{"findings": []any{map[string]any{"id": "ORG-1", "ruleId": "HTTP-SPAN", "target": Target{Service: "orders", Method: "GET", Route: "/orders", Code: []string{"main.go:20"}}, "case": "success", "gap": "<script>untrusted()</script>", "selected": true}}}
	for n := 0; n < 2; n++ {
		if err := WriteReportHTML(path, report); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(htmlPath)
	text := string(raw)
	if strings.Count(text, "<h2 ") != 1 || !strings.Contains(text, `<img src="architecture.svg">`) || !strings.Contains(text, "&lt;script&gt;") || strings.Contains(text, "<script>") {
		t.Fatal(text)
	}
	a := strings.Index(text, "<!-- obstudio-organization-rules:start -->")
	b := strings.Index(text, "<!-- obstudio-organization-rules:end -->") + len("<!-- obstudio-organization-rules:end -->")
	if text[:a]+text[b:] != before {
		t.Fatal("rewrote unrelated report content")
	}
}

func TestGuidanceHTMLKeepsMachineResultsSeparateAndEscapesInstructions(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "otel-verify.json")
	file, inventory, bindings, _ := verificationFixture(t)
	machine := Plan(file, inventory, bindings)
	if err := WriteReportHTML(path, machine); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(root, "otel-verify.html"))
	report := GuidanceReport{Bindings: bindings, Guidance: []GuidanceAssessment{{ID: "G-PRIVACY", Text: "<script>do not execute()</script>", Status: "agent_reviewed", Reason: "Source was inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "safe_event()"}}}, {ID: "G-OWNER", Review: "human", Status: "not_assessed", Text: "Owner approval", Reason: "Missing owner decision"}}}
	for i := 0; i < 2; i++ {
		if err := WriteGuidanceReportHTML(path, report); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := os.ReadFile(filepath.Join(root, "otel-verify.html"))
	text := string(after)
	if strings.Count(text, "<h2>Written organization rules") != 1 || strings.Contains(text, "<script>") || !strings.Contains(text, "&lt;script&gt;") || !strings.Contains(text, "Owner review needed") || !strings.Contains(text, "Agent reviewed") {
		t.Fatal(text)
	}
	start := strings.Index(text, "<!-- obstudio-organization-guidance:start -->")
	end := strings.Index(text, "<!-- obstudio-organization-guidance:end -->") + len("<!-- obstudio-organization-guidance:end -->")
	if text[:start]+text[end:] != string(before) {
		t.Fatal("guidance replaced machine-check report")
	}
}
