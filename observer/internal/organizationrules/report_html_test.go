package organizationrules

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	htmlPath := filepath.Join(root, "otel-verify.html")
	raw, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	before := strings.Replace(string(raw), "</body></html>", "</BoDy></HTML>", 1)
	if err := os.WriteFile(htmlPath, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	report := GuidanceReport{Bindings: bindings, Guidance: []GuidanceAssessment{{ID: "G-PRIVACY", Text: "<script>do not execute()</script>", Status: "agent_reviewed", Bindings: bindings, Reason: "Source was inspected", Evidence: []GuidanceEvidence{{Path: "app.py", Line: 2, Quote: "safe_event()"}}}, {ID: "G-OWNER", Review: "human", Status: "not_assessed", Text: "Owner approval", Reason: "Missing owner decision"}}}
	for i := 0; i < 2; i++ {
		if err := WriteGuidanceReportHTML(path, report); err != nil {
			t.Fatal(err)
		}
	}
	after, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(after)
	if strings.Count(text, "<h2>Written organization rules") != 1 || strings.Contains(text, "<script>") || !strings.Contains(text, "&lt;script&gt;") || !strings.Contains(text, "Owner review needed") || !strings.Contains(text, "Agent reviewed") {
		t.Fatal(text)
	}
	start := strings.Index(text, "<!-- obstudio-organization-guidance:start -->")
	end := strings.Index(text, "<!-- obstudio-organization-guidance:end -->") + len("<!-- obstudio-organization-guidance:end -->")
	if !strings.HasPrefix(text[end:], "</BoDy></HTML>") {
		t.Fatal("guidance was not inserted inside the report body")
	}
	if text[:start]+text[end:] != before {
		t.Fatal("guidance replaced machine-check report")
	}
	if err := WriteGuidanceReportHTMLAt(root, path, GuidanceReport{}, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	cleared, err := os.ReadFile(filepath.Join(root, "otel-verify.html"))
	if err != nil || string(cleared) != string(before) {
		t.Fatal("removing guidance changed the rest of the report", err)
	}
}

func TestGuidanceHTMLAndFinishUseCurrentEvidence(t *testing.T) {
	bindings := Bindings{Code: "current", Rules: "approved"}
	base := GuidanceAssessment{ID: "R1", Text: "Never log credentials", Review: "agent", Status: "agent_reviewed", Reason: "Only constant events are logged", Bindings: bindings, Evidence: []GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "safe_event()"}}}
	for _, test := range []struct {
		name, reportStatus, wantRow, wantHeadline, finish string
		change                                            func(*GuidanceAssessment)
	}{
		{"current", "agent_reviewed", "Agent reviewed", "Agent reviewed", "REVIEWED", nil},
		{"stale", "agent_reviewed", "Needs evidence (stale)", "Needs evidence", "BLOCKED", func(g *GuidanceAssessment) { g.Bindings.Code = "old" }},
		{"blocked-report", "BLOCKED", "Agent reviewed", "BLOCKED", "REVIEWED", nil},
		{"missing-citations", "agent_reviewed", "Needs evidence", "Needs evidence", "BLOCKED", func(g *GuidanceAssessment) { g.Evidence = nil }},
		{"invalid-line", "agent_reviewed", "Needs evidence", "Needs evidence", "BLOCKED", func(g *GuidanceAssessment) { g.Evidence = []GuidanceEvidence{{Path: "main.go", Quote: "safe_event()"}} }},
		{"punctuation", "agent_reviewed", "Needs evidence", "Needs evidence", "BLOCKED", func(g *GuidanceAssessment) { g.Evidence = []GuidanceEvidence{{Path: "main.go", Line: 1, Quote: "});"}} }},
		{"human", "agent_reviewed", "Owner review needed", "Needs evidence", "BLOCKED", func(g *GuidanceAssessment) { g.Review = "human" }},
		{"concern", "concern", "Concern", "Concern", "FAIL", func(g *GuidanceAssessment) { g.Status = "concern" }},
		{"stale-concern", "concern", "Needs evidence (stale)", "Needs evidence", "BLOCKED", func(g *GuidanceAssessment) { g.Status = "concern"; g.Bindings.Code = "old" }},
		{"not-applicable", "agent_reviewed", "Not applicable", "Agent reviewed", "REVIEWED", func(g *GuidanceAssessment) { g.Status = "not_applicable" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			g := base
			if test.change != nil {
				test.change(&g)
			}
			report := GuidanceReport{Status: test.reportStatus, Bindings: bindings, Guidance: []GuidanceAssessment{g}}
			before, _ := json.Marshal(report)
			path := filepath.Join(t.TempDir(), "otel-verify.json")
			if err := WriteGuidanceReportHTML(path, report); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "otel-verify.html"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "Review: "+test.wantRow+" —") {
				t.Errorf("HTML row did not show %q", test.wantRow)
			}
			if !strings.Contains(string(data), "Status: <strong>"+test.wantHeadline+"</strong>") {
				t.Errorf("HTML headline did not show %q", test.wantHeadline)
			}
			after, _ := json.Marshal(report)
			if string(before) != string(after) {
				t.Fatal("HTML projection rewrote the review record")
			}
			plan := Verification{Bindings: bindings, Guidance: report.Guidance}
			plan.Finish(bindings)
			if plan.Status != test.finish {
				t.Fatal("HTML and Finish disagree about current evidence", plan.Status, test.finish)
			}
		})
	}
}

func TestOrganizationHTMLPreservesExistingModesAndInjectedLineBreaks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not supported on Windows")
	}
	for _, mode := range []os.FileMode{0600, 0640, 0644} {
		for jsonName, htmlName := range map[string]string{"otel-audit.json": "otel.html", "otel-instrumentation.json": "otel-instrumentation.html", "otel-verify.json": "otel-verify.html"} {
			for _, writer := range []string{"typed", "guidance", "atomic"} {
				t.Run(mode.String()+"/"+jsonName+"/"+writer, func(t *testing.T) {
					directory := t.TempDir()
					path := filepath.Join(directory, htmlName)
					before := `<html><body style="white-space:normal"><p>User-owned report and chart</p></body></html>`
					if err := os.WriteFile(path, []byte(before), mode); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(path, mode); err != nil {
						t.Fatal(err)
					}
					jsonPath := filepath.Join(directory, jsonName)
					for attempt := 0; attempt < 2; attempt++ {
						var err error
						if writer == "typed" {
							err = WriteReportHTML(jsonPath, map[string]any{"findings": []any{map[string]any{"id": "ORG-1", "ruleId": "R1", "gap": "First <unsafe>\nSecond line"}}})
						} else {
							err = WriteGuidanceReportHTML(jsonPath, GuidanceReport{Guidance: []GuidanceAssessment{{ID: "R1", Status: "not_assessed", Reason: "First <unsafe>\nSecond line"}}})
						}
						if err != nil {
							t.Fatal(err)
						}
						info, err := os.Stat(path)
						if err != nil || info.Mode().Perm() != mode {
							t.Fatal("report permissions changed", info, err)
						}
					}
					data, _ := os.ReadFile(path)
					if !strings.Contains(string(data), "First &lt;unsafe&gt;<br>Second line") || !strings.Contains(string(data), "User-owned report and chart") || strings.Contains(string(data), "<unsafe>") {
						t.Fatal("injected reason lost line breaks or escaping", string(data))
					}
				})
			}
		}
	}
}

func TestOrganizationHTMLCheckResultsMatchFinish(t *testing.T) {
	current := Bindings{Rules: "rules", Code: "code", Audit: "audit", TestInputs: "inputs", Configuration: "config", Verifier: "verifier", Commit: "commit"}
	for _, state := range []string{"current", "blocked", "not-run", "stale-rules", "stale-code", "stale-audit", "stale-inputs", "stale-config", "stale-verifier", "stale-commit", "failed"} {
		t.Run(state, func(t *testing.T) {
			check := RequiredCheck{ID: "check", FindingID: "ORG-R1", Rule: Rule{ID: "R1"}, Attempts: []Attempt{{Bindings: current, Status: "PASS"}}}
			last := &check.Attempts[0]
			want := "BLOCKED"
			switch state {
			case "current":
				want = "PASS"
			case "blocked":
				check.Blocked = "Application inputs are missing"
			case "not-run":
				check.Attempts = nil
			case "stale-rules":
				last.Bindings.Rules = "old"
			case "stale-code":
				last.Bindings.Code = "old"
			case "stale-audit":
				last.Bindings.Audit = "old"
			case "stale-inputs":
				last.Bindings.TestInputs = "old"
			case "stale-config":
				last.Bindings.Configuration = "old"
			case "stale-verifier":
				last.Bindings.Verifier = "old"
			case "stale-commit":
				last.Bindings.Commit = "old"
			case "failed":
				last.Status, want = "FAIL", "FAIL"
			}
			report := Verification{Bindings: current, Checks: []RequiredCheck{check}}
			report.Finish(current)
			if report.Status != want {
				t.Fatal("unexpected verification result", report.Status)
			}
			before, _ := json.Marshal(report)
			path := filepath.Join(t.TempDir(), "otel-verify.json")
			if err := WriteReportHTML(path, report); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "otel-verify.html"))
			if err != nil || !strings.Contains(string(data), "<td><strong>"+want+"</strong>") {
				t.Fatal("HTML disagrees with verification", string(data), err)
			}
			after, _ := json.Marshal(report)
			if string(before) != string(after) {
				t.Fatal("rendering mutated verification")
			}
		})
	}
}

func TestOrganizationHTMLRejectsLinkedDirectoryWithSuppliedLabels(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for _, writer := range []string{"typed", "guidance"} {
			t.Run(fmt.Sprintf("%s/existing=%v", writer, existing), func(t *testing.T) {
				outside := t.TempDir()
				linked := filepath.Join(t.TempDir(), ".observe")
				if err := os.Symlink(outside, linked); err != nil {
					t.Skip("directory symlinks unavailable", err)
				}
				htmlPath := filepath.Join(outside, "otel-verify.html")
				const original = "<html><body>Preserve private data</body></html>"
				if existing {
					if err := os.WriteFile(htmlPath, []byte(original), 0600); err != nil {
						t.Fatal(err)
					}
				}
				jsonPath := filepath.Join(linked, "otel-verify.json")
				var err error
				switch writer {
				case "typed":
					err = WriteReportHTML(jsonPath, Verification{}, map[string]string{})
				case "guidance":
					err = WriteGuidanceReportHTML(jsonPath, GuidanceReport{Guidance: []GuidanceAssessment{{ID: "R1"}}}, map[string]string{})
				case "atomic":
					err = writeHTMLAtomically(filepath.Join(linked, "otel-verify.html"), "replacement")
				}
				if err == nil || !strings.Contains(err.Error(), "report directory") {
					t.Fatal("linked report directory was accepted", err)
				}
				data, readErr := os.ReadFile(htmlPath)
				if existing && (readErr != nil || string(data) != original) || !existing && !os.IsNotExist(readErr) {
					t.Fatal("outside report changed", string(data), readErr)
				}
			})
		}
	}
}

func TestOrganizationHTMLPreservesUnicodeBeforeBodyEnd(t *testing.T) {
	for _, closing := range []string{"</body>", "</BoDy>"} {
		t.Run(closing, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "otel-audit.json")
			htmlPath := filepath.Join(root, "otel.html")
			before := "<html><body><p>Latency in K, İstanbul, and Ω</p>" + closing + "</html>"
			if err := os.WriteFile(htmlPath, []byte(before), 0600); err != nil {
				t.Fatal(err)
			}
			for n := 0; n < 2; n++ {
				if err := WriteReportHTML(path, map[string]any{}); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(htmlPath)
				if err != nil {
					t.Fatal(err)
				}
				text := string(raw)
				start := strings.Index(text, "<!-- obstudio-organization-rules:start -->")
				end := strings.Index(text, "<!-- obstudio-organization-rules:end -->") + len("<!-- obstudio-organization-rules:end -->")
				if start < 0 || end < start || text[:start]+text[end:] != before || !strings.HasPrefix(text[end:], closing) {
					t.Fatalf("existing report was corrupted: %s", text)
				}
			}
		})
	}
}

func TestOrganizationHTMLUsesTheInputsCheckedByFinish(t *testing.T) {
	old := Bindings{Rules: "rules", Code: "old-code"}
	report := Verification{Bindings: old, Checks: []RequiredCheck{{ID: "check", Rule: Rule{ID: "R1"}, Attempts: []Attempt{{Bindings: old, Status: "PASS"}}}}}
	current := old
	current.Code = "new-code"
	report.Finish(current)
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var restored Verification
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Status != "BLOCKED" || restored.CurrentBindings == nil || *restored.CurrentBindings != current || restored.Bindings != old {
		t.Fatal("verification lost expected or checked inputs", restored)
	}
	path := filepath.Join(t.TempDir(), "otel-verify.json")
	if err := WriteReportHTML(path, restored); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(path), "otel-verify.html"))
	if err != nil || strings.Contains(string(data), "<td><strong>PASS</strong>") || !strings.Contains(string(data), "Verification inputs changed") {
		t.Fatal("stale plan was shown as current", string(data), err)
	}
}

func TestConfiguredReportRootRejectsLinkedAncestors(t *testing.T) {
	project, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	jsonOutside := filepath.Join(outside, "reports", "otel-verify.json")
	htmlOutside := filepath.Join(outside, "reports", "otel-verify.html")
	if err := os.WriteFile(jsonOutside, []byte(`{"private":"outside"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(htmlOutside, []byte("outside-owned HTML"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(project, ".observe")); err != nil {
		t.Skip("directory symlinks unavailable", err)
	}
	path := filepath.Join(project, ".observe", "reports", "otel-verify.json")
	if _, err := ReadReport(path, project); err == nil {
		t.Fatal("read followed an application-controlled ancestor link")
	}
	if err := MergeSection(path, "organization_rules", Verification{}, project); err == nil {
		t.Fatal("JSON write followed an ancestor link")
	}
	if err := WriteReportHTMLAt(project, path, Verification{}, map[string]string{}); err == nil {
		t.Fatal("HTML write followed an ancestor link")
	}
	if err := WriteGuidanceReportHTMLAt(project, path, GuidanceReport{}, map[string]string{}); err == nil {
		t.Fatal("guidance write followed an ancestor link")
	}
	if data, _ := os.ReadFile(jsonOutside); string(data) != `{"private":"outside"}` {
		t.Fatal("outside JSON changed")
	}
	if data, _ := os.ReadFile(htmlOutside); string(data) != "outside-owned HTML" {
		t.Fatal("outside HTML changed")
	}
}

func TestReportWriteRejectsAReplacedPinnedDirectory(t *testing.T) {
	project := t.TempDir()
	directory := filepath.Join(project, ".observe", "reports")
	path := filepath.Join(directory, "otel-verify.json")
	if err := MergeSection(path, "original", true, project); err != nil {
		t.Fatal(err)
	}
	pinned, err := openReportPath(path, false, project)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.directory.Close()
	original := directory + "-original"
	if err := os.Rename(directory, original); err != nil {
		t.Skip("open directories cannot be renamed", err)
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement-owned bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := pinned.write([]byte("changed"), false); err == nil {
		t.Fatal("write accepted a replaced report directory")
	}
	if data, _ := os.ReadFile(path); string(data) != "replacement-owned bytes" {
		t.Fatal("replacement directory changed")
	}
	if data, _ := os.ReadFile(filepath.Join(original, "otel-verify.json")); !strings.Contains(string(data), `"original": true`) {
		t.Fatal("original report changed", string(data))
	}
}

func TestConfiguredReportRootSupportsLinkedWorkspaceAndCustomOutput(t *testing.T) {
	actual, parent := t.TempDir(), t.TempDir()
	linked := filepath.Join(parent, "workspace")
	if err := os.Symlink(actual, linked); err != nil {
		t.Skip("directory symlinks unavailable", err)
	}
	path := filepath.Join(linked, ".observe", "nested", "otel-verify.json")
	if err := MergeSection(path, "saved", true, ReportRoot(linked, path)); err != nil {
		t.Fatal(err)
	}
	if data, err := ReadReport(path, ReportRoot(linked, path)); err != nil || !strings.Contains(string(data), `"saved": true`) {
		t.Fatal(string(data), err)
	}
	custom := filepath.Join(t.TempDir(), "new-reports", "otel-verify.json")
	if err := MergeSection(custom, "saved", true, ReportRoot(linked, custom)); err != nil {
		t.Fatal("custom report location was rejected", err)
	}
	if _, err := ReadReport(custom, linked); err == nil {
		t.Fatal("explicit project boundary accepted an outside path")
	}
}

func TestHTMLWritersRejectOversizedInputWithoutReplacingIt(t *testing.T) {
	for name, write := range map[string]func(string, string) error{
		"verification": func(root, path string) error {
			return WriteReportHTMLAt(root, path, Verification{}, map[string]string{})
		},
		"guidance": func(root, path string) error {
			return WriteGuidanceReportHTMLAt(root, path, GuidanceReport{}, map[string]string{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			htmlPath := filepath.Join(root, "otel-verify.html")
			data := strings.Repeat("x", (8<<20)+1)
			if err := os.WriteFile(htmlPath, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if err := write(root, filepath.Join(root, "otel-verify.json")); err == nil || !strings.Contains(err.Error(), "exceeds") {
				t.Fatalf("oversized input: %v", err)
			}
			got, err := os.ReadFile(htmlPath)
			if err != nil || string(got) != data {
				t.Fatal("oversized report was changed", err)
			}
		})
	}
}

func TestNativeOrganizationResultsUpdateOverallInstrumentationHeading(t *testing.T) {
	for _, ordinary := range []string{"Instrumentation and verification complete", "Verification incomplete — no observed failures"} {
		t.Run(ordinary, func(t *testing.T) {
			root := t.TempDir()
			name := filepath.Join(root, "otel-instrumentation.html")
			original := `<html><body><h2 id="instrumentation-status-heading" class="status-heading">` + ordinary + `</h2><script>const literal = "Instrumentation and verification complete";</script><p>Preserve evidence</p></body></html>`
			if err := os.WriteFile(name, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			for _, status := range []string{"PASS", "BLOCKED", "FAIL", "REVIEWED"} {
				if err := WriteReportHTMLAt(root, filepath.Join(root, "otel-instrumentation.json"), map[string]any{"status": status}, map[string]string{}); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				text := string(raw)
				want := ordinary
				if status == "BLOCKED" {
					want = "Instrumentation and verification incomplete — organization checks unfinished"
				}
				if status == "FAIL" {
					want = "Instrumentation and verification incomplete — organization checks failed"
				}
				if !strings.Contains(text, `class="status-heading"`) || !strings.Contains(text, ">"+want+"</h2>") || !strings.Contains(text, `<script>const literal = "Instrumentation and verification complete";</script>`) || !strings.Contains(text, "Preserve evidence") {
					t.Fatalf("native %s disagrees with the visible summary or altered evidence: %s", status, text)
				}
			}
		})
	}
}
