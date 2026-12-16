package organizationrules

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ciEvidenceFixture(t *testing.T) (string, *File, string) {
	t.Helper()
	root, _, _ := guidanceFixture(t)
	raw, err := os.ReadFile("testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file, err := Validate(raw)
	if err != nil {
		t.Fatal(err)
	}
	code, revision, err := CodeIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	bindings := Bindings{Code: code, Rules: file.Hash}
	report := Verification{Status: "PASS", Bindings: bindings}
	for _, rule := range file.Rules {
		for _, testCase := range rule.Cases {
			report.Checks = append(report.Checks, RequiredCheck{Rule: rule, Target: Target{ID: "target"}, Case: testCase, Attempts: []Attempt{{Status: "PASS", Bindings: bindings}}})
		}
	}
	if err := os.Mkdir(filepath.Join(root, ".observe"), 0755); err != nil {
		t.Fatal(err)
	}
	writeCIJSON(t, filepath.Join(root, InstrumentationPath), map[string]any{"organization_rules": report})
	evidence, err := CreateEvidence(context.Background(), root, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteEvidence(root, evidence); err != nil {
		t.Fatal(err)
	}
	return root, file, revision
}

func TestBasicEvidenceRequiresEveryDeclaredCaseForEachReportedTarget(t *testing.T) {
	root, _, revision := ciEvidenceFixture(t)
	file, err := Validate([]byte(`apiVersion: obstudio.rules/v1alpha3
scope: organization
rules:
  - id: APP
    description: Every application identifies its telemetry.
    appliesTo: all_applications
    cases: [success]
    check: {type: resource.attributes, signals: [traces], attributes: {service.name: {type: string, nonEmpty: true}}}
  - id: HTTP-SPAN
    description: Every route emits an entry span on success and failure.
    appliesTo: all_http_routes
    cases: [success, server_error]
    check: {type: span.required, select: {role: entry}, kind: SERVER}
  - id: HTTP-DURATION
    description: Every route records request duration.
    appliesTo: all_http_routes
    cases: [success]
    check: {type: metric.required, name: http.server.request.duration, dataType: histogram, unit: s, temporality: cumulative}
`))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	code, _, err := CodeIdentity(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	bindings := Bindings{Code: code, Rules: file.Hash}
	inventory := Inventory{
		Complete: true, CodeHash: code,
		Applications: []Target{{ID: "app", Service: "app", Code: []string{"app.py:1"}}},
		Routes: []Target{
			{ID: "first", ServiceID: "app", Service: "app", Method: "GET", Route: "/first", Code: []string{"app.py:1"}},
			{ID: "second", ServiceID: "app", Service: "app", Method: "GET", Route: "/second", Code: []string{"app.py:1"}},
		},
	}
	complete := Plan(file, inventory, bindings)
	for i := range complete.Checks {
		complete.Checks[i].Attempts = []Attempt{{Bindings: bindings, Status: "PASS"}}
	}
	complete.Finish(bindings)
	path := filepath.Join(root, InstrumentationPath)
	writeCIJSON(t, path, map[string]any{"organization_rules": complete})
	evidence, err := CreateEvidence(ctx, root, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteEvidence(root, evidence); err != nil {
		t.Fatal(err)
	}
	if got := CheckEvidence(ctx, root, revision, file); got.Status != "PASS" {
		t.Fatal(got)
	}
	for _, scenario := range []string{"omitted", "unnamed", "other_case", "all_cases_for_one_rule"} {
		t.Run(scenario, func(t *testing.T) {
			incomplete := complete
			incomplete.Checks = nil
			for _, check := range complete.Checks {
				if check.Rule.ID == "HTTP-SPAN" && check.Target.ID == "second" && scenario == "all_cases_for_one_rule" {
					continue
				}
				if check.Rule.ID == "HTTP-SPAN" && check.Target.ID == "second" && check.Case == "server_error" {
					switch scenario {
					case "omitted":
						continue
					case "unnamed":
						check.Case = ""
					case "other_case":
						check.Case = "success"
					}
				}
				incomplete.Checks = append(incomplete.Checks, check)
			}
			writeCIJSON(t, path, map[string]any{"organization_rules": incomplete})
			want := "missing required test case server_error for rule HTTP-SPAN on target second"
			if scenario == "all_cases_for_one_rule" {
				want = "missing required test case success for rule HTTP-SPAN on target second"
			}
			if _, err := CreateEvidence(ctx, root, file); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("evidence creation accepted incomplete cases: %v", err)
			}
			got := CheckEvidence(ctx, root, revision, file)
			if got.Status != "BLOCKED" || len(got.Issues) != 1 || got.Issues[0].Code != "report_invalid" || !strings.Contains(got.Issues[0].Message, want) {
				t.Fatalf("unexpected CI result: %+v", got)
			}
		})
	}
}

func writeCIJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBasicEvidenceReportsFailedAndBlockedSubmittedChecksOnlyForCurrentInputs(t *testing.T) {
	root, file, revision := ciEvidenceFixture(t)
	path := filepath.Join(root, InstrumentationPath)
	var document struct {
		Rules Verification `json:"organization_rules"`
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	document.Rules.Status = "BLOCKED"
	document.Rules.Checks[0].Attempts[0].Status = "FAIL"
	document.Rules.Checks[0].Attempts[0].Reason = "Required identity is missing"
	document.Rules.Checks[1].Attempts = nil
	writeCIJSON(t, path, document)
	report := CheckEvidence(context.Background(), root, revision, file)
	if report.Status != "BLOCKED" || len(report.Submitted) != 2 ||
		report.Submitted[0].Status != "FAIL" || report.Submitted[1].Status != "BLOCKED" {
		t.Fatalf("expected both issues in the submitted report: %+v", report)
	}
	current := document.Rules.Bindings
	current.TestInputs = "changed during verification"
	document.Rules.CurrentBindings = &current
	writeCIJSON(t, path, document)
	if report := CheckEvidence(context.Background(), root, revision, file); report.Status != "BLOCKED" || len(report.Submitted) != 0 {
		t.Fatalf("previous failures do not prove the current test inputs: %+v", report)
	}
	document.Rules.CurrentBindings = nil
	document.Rules.Bindings.Code = "old code"
	writeCIJSON(t, path, document)
	report = CheckEvidence(context.Background(), root, revision, file)
	if report.Status != "BLOCKED" || len(report.Submitted) != 0 {
		t.Fatalf("unexpected stale submitted results: %+v", report)
	}
}

func TestCIBasicEvidenceDetectsMissingStaleAndChangedInputs(t *testing.T) {
	for _, scenario := range []struct {
		name, code string
		change     func(*testing.T, string, *File)
	}{
		{"current", "", func(*testing.T, string, *File) {}},
		{"missing_folder", "evidence_missing", func(t *testing.T, r string, _ *File) {
			if err := os.RemoveAll(filepath.Join(r, ".observe")); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing_evidence", "evidence_missing", func(t *testing.T, r string, _ *File) {
			if err := os.Remove(filepath.Join(r, EvidencePath)); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing_report", "report_missing", func(t *testing.T, r string, _ *File) {
			if err := os.Remove(filepath.Join(r, InstrumentationPath)); err != nil {
				t.Fatal(err)
			}
		}},
		{"changed_source", "source_file_changed", func(t *testing.T, r string, _ *File) {
			if err := os.WriteFile(filepath.Join(r, "app.py"), []byte("changed\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"added_source", "source_file_changed", func(t *testing.T, r string, _ *File) {
			if err := os.WriteFile(filepath.Join(r, "another.py"), []byte("added\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"deleted_source", "source_file_deleted", func(t *testing.T, r string, _ *File) {
			if err := os.Remove(filepath.Join(r, "app.py")); err != nil {
				t.Fatal(err)
			}
		}},
		{"renamed_source", "source_file_deleted", func(t *testing.T, r string, _ *File) {
			if err := os.Rename(filepath.Join(r, "app.py"), filepath.Join(r, "renamed.py")); err != nil {
				t.Fatal(err)
			}
		}},
		{"report_formatting", "", func(t *testing.T, r string, _ *File) {
			p := filepath.Join(r, InstrumentationPath)
			data, _ := os.ReadFile(p)
			if err := os.WriteFile(p, append(data, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"failed_report", "report_invalid", func(t *testing.T, r string, _ *File) {
			p := filepath.Join(r, InstrumentationPath)
			data, _ := os.ReadFile(p)
			data = []byte(strings.Replace(string(data), `"status":"PASS"`, `"status":"FAIL"`, 1))
			if err := os.WriteFile(p, data, 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"invalid_report", "report_invalid", func(t *testing.T, r string, _ *File) {
			if err := os.WriteFile(filepath.Join(r, InstrumentationPath), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"invalid_evidence", "evidence_invalid", func(t *testing.T, r string, _ *File) {
			if err := os.WriteFile(filepath.Join(r, EvidencePath), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"changed_approved_rules", "rules_mismatch", func(_ *testing.T, _ string, f *File) { f.Hash = Digest([]byte("new policy")) }},
		{"changed_rules_version", "rules_version_mismatch", func(_ *testing.T, _ string, f *File) { f.APIVersion = "obstudio.rules/v1alpha4" }},
		{"checkout_umask", "", func(t *testing.T, r string, _ *File) {
			if err := os.Chmod(filepath.Join(r, "app.py"), 0644); err != nil {
				t.Fatal(err)
			}
		}},
		{"executable_flag", "", func(t *testing.T, r string, _ *File) {
			if err := os.Chmod(filepath.Join(r, "app.py"), 0755); err != nil {
				t.Fatal(err)
			}
		}},
		{"generated_other_report", "", func(t *testing.T, r string, _ *File) {
			writeCIJSON(t, filepath.Join(r, ".observe/other.json"), map[string]string{"status": "other"})
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root, file, revision := ciEvidenceFixture(t)
			scenario.change(t, root, file)
			report := CheckEvidence(context.Background(), root, revision, file)
			if scenario.code == "" {
				if report.Status != "PASS" || len(report.Issues) != 0 {
					t.Fatalf("%+v", report)
				}
				return
			}
			if report.Status != "BLOCKED" {
				t.Fatalf("%+v", report)
			}
			for _, issue := range report.Issues {
				if issue.Code == scenario.code {
					return
				}
			}
			t.Fatalf("missing %s: %+v", scenario.code, report)
		})
	}
}

func TestCIEvidenceReadsLegacyModesWithoutBindingPermissions(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "permissions_only", true: "source_changed"}[changed], func(t *testing.T) {
			root, file, revision := ciEvidenceFixture(t)
			raw, err := os.ReadFile(filepath.Join(root, EvidencePath))
			if err != nil {
				t.Fatal(err)
			}
			var evidence SubmittedEvidence
			if err := json.Unmarshal(raw, &evidence); err != nil {
				t.Fatal(err)
			}
			for i := range evidence.Files {
				evidence.Files[i].Mode = "100644"
			}
			evidence.APIVersion = "obstudio.evidence/v1"
			encoded, _ := json.Marshal(evidence.Files)
			evidence.CodeHash = Digest(encoded)
			writeCIJSON(t, filepath.Join(root, EvidencePath), evidence)
			raw, err = os.ReadFile(filepath.Join(root, InstrumentationPath))
			if err != nil {
				t.Fatal(err)
			}
			var document struct {
				Rules Verification `json:"organization_rules"`
			}
			if err := json.Unmarshal(raw, &document); err != nil {
				t.Fatal(err)
			}
			document.Rules.Bindings.Code = evidence.CodeHash
			for i := range document.Rules.Checks {
				for j := range document.Rules.Checks[i].Attempts {
					document.Rules.Checks[i].Attempts[j].Bindings.Code = evidence.CodeHash
				}
			}
			writeCIJSON(t, filepath.Join(root, InstrumentationPath), document)
			if err := os.Chmod(filepath.Join(root, "app.py"), 0755); err != nil {
				t.Fatal(err)
			}
			if changed {
				if err := os.WriteFile(filepath.Join(root, "app.py"), []byte("changed source\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			report := CheckEvidence(context.Background(), root, revision, file)
			if !changed && report.Status != "PASS" || changed && report.Status != "BLOCKED" {
				t.Fatal(report)
			}
		})
	}
}

func TestCIBasicCannotStampOldOrUnfinishedInstrumentation(t *testing.T) {
	for _, scenario := range []string{"stale", "failed", "empty_checks", "bad_json"} {
		t.Run(scenario, func(t *testing.T) {
			root, file, _ := ciEvidenceFixture(t)
			path := filepath.Join(root, InstrumentationPath)
			data, _ := os.ReadFile(path)
			switch scenario {
			case "stale":
				if err := os.WriteFile(filepath.Join(root, "app.py"), []byte("new source"), 0600); err != nil {
					t.Fatal(err)
				}
			case "failed":
				data = []byte(strings.Replace(string(data), `"status":"PASS"`, `"status":"FAIL"`, 1))
			case "empty_checks":
				var doc map[string]map[string]any
				_ = json.Unmarshal(data, &doc)
				doc["organization_rules"]["checks"] = []any{}
				data, _ = json.Marshal(doc)
			case "bad_json":
				data = []byte("[]")
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := CreateEvidence(context.Background(), root, file); err == nil {
				t.Fatal("stamped invalid results")
			}
		})
	}
}

func TestCIEvidenceRejectsReportAndDirectoryLinks(t *testing.T) {
	for _, name := range []string{EvidencePath, InstrumentationPath, ".observe"} {
		t.Run(name, func(t *testing.T) {
			root, file, revision := ciEvidenceFixture(t)
			path := filepath.Join(root, name)
			moved := filepath.Join(t.TempDir(), "original")
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, path); err != nil {
				t.Skip(err)
			}
			if report := CheckEvidence(context.Background(), root, revision, file); report.Status != "BLOCKED" {
				t.Fatal(report)
			}
			if name != EvidencePath {
				if _, err := CreateEvidence(context.Background(), root, file); err == nil {
					t.Fatal("accepted linked report")
				}
			}
		})
	}
}

func TestCIEvidenceRejectsMalformedHashesAndManifestChanges(t *testing.T) {
	for _, field := range []string{"codeHash", "rulesHash"} {
		t.Run(field, func(t *testing.T) {
			root, file, revision := ciEvidenceFixture(t)
			path := filepath.Join(root, EvidencePath)
			raw, _ := os.ReadFile(path)
			var doc map[string]any
			_ = json.Unmarshal(raw, &doc)
			doc[field] = ""
			writeCIJSON(t, path, doc)
			if report := CheckEvidence(context.Background(), root, revision, file); report.Status != "BLOCKED" || report.Issues[0].Code != "evidence_invalid" {
				t.Fatal(report)
			}
		})
	}
}

func TestCIEvidenceUsesCodeHashAndRulesHashWithoutReportHash(t *testing.T) {
	root, file, revision := ciEvidenceFixture(t)
	raw, err := os.ReadFile(filepath.Join(root, EvidencePath))
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if _, ok := document["reportHash"]; ok {
		t.Fatal("new evidence still contains reportHash")
	}
	if _, ok := document["reportCodeHash"]; ok {
		t.Fatal("new evidence contains a second code hash")
	}
	if document["apiVersion"] != EvidenceVersion {
		t.Fatal("new evidence uses an earlier format")
	}
	for _, file := range document["files"].([]any) {
		if _, ok := file.(map[string]any)["mode"]; ok {
			t.Fatal("new evidence includes file permissions")
		}
	}
	code, _, err := CodeIdentity(context.Background(), root)
	if err != nil || document["codeHash"] != code || document["rulesHash"] != file.Hash {
		t.Fatal(document, code, err)
	}
	// Older evidence remains readable; its removed reportHash is ignored.
	document["apiVersion"] = "obstudio.evidence/v1"
	document["reportHash"] = "legacy-unused-value"
	legacyCode := Digest([]byte("legacy runtime source identity"))
	document["reportCodeHash"] = legacyCode
	var legacy struct {
		Rules Verification `json:"organization_rules"`
	}
	raw, err = os.ReadFile(filepath.Join(root, InstrumentationPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.Rules.Bindings.Code = legacyCode
	for i := range legacy.Rules.Checks {
		for j := range legacy.Rules.Checks[i].Attempts {
			legacy.Rules.Checks[i].Attempts[j].Bindings.Code = legacyCode
		}
	}
	writeCIJSON(t, filepath.Join(root, InstrumentationPath), legacy)
	writeCIJSON(t, filepath.Join(root, EvidencePath), document)
	if report := CheckEvidence(context.Background(), root, revision, file); report.Status != "PASS" {
		t.Fatal(report)
	}
}

func TestCIEvidenceV2RejectsAlternateReportCodeHash(t *testing.T) {
	root, file, revision := ciEvidenceFixture(t)
	raw, err := os.ReadFile(filepath.Join(root, EvidencePath))
	if err != nil {
		t.Fatal(err)
	}
	var evidence map[string]any
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	evidence["reportCodeHash"] = Digest([]byte("another source tree"))
	writeCIJSON(t, filepath.Join(root, EvidencePath), evidence)
	report := CheckEvidence(context.Background(), root, revision, file)
	if report.Status == "PASS" {
		t.Fatal("v2 evidence accepted an alternate report code hash")
	}
	found := false
	for _, issue := range report.Issues {
		found = found || issue.Code == "evidence_invalid"
	}
	if !found {
		t.Fatalf("missing invalid-format diagnostic: %+v", report)
	}
}

func TestCIBasicEvidenceBindsRequestedRevision(t *testing.T) {
	root, file, commit := ciEvidenceFixture(t)
	for _, revision := range []string{commit, "", strings.Repeat("0", 40)} {
		report := CheckEvidence(context.Background(), root, revision, file)
		if revision == commit {
			if report.Status != "PASS" {
				t.Fatal(report)
			}
			continue
		}
		if report.Status != "BLOCKED" || len(report.Issues) != 1 || report.Issues[0].Code != "revision_mismatch" || report.Issues[0].Expected != revision || report.Issues[0].Actual != commit {
			t.Fatalf("report validation accepted an unchecked revision: %+v", report)
		}
	}
}

func TestBasicEvidenceRequiresApprovedReviewModeAndRealCitations(t *testing.T) {
	for _, scenario := range []string{"current", "human", "missing_citation", "invalid_citation"} {
		t.Run(scenario, func(t *testing.T) {
			root, file, revision := ciEvidenceFixture(t)
			file.Guidance = []Guidance{{ID: "G1", Text: "Do not log credentials"}}
			if scenario == "human" {
				file.Guidance[0].Review = "human"
			}
			data, err := os.ReadFile(filepath.Join(root, InstrumentationPath))
			if err != nil {
				t.Fatal(err)
			}
			var report map[string]json.RawMessage
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			code, _, err := CodeIdentity(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			evidence := []GuidanceEvidence{{Path: "app.py", Line: 1, Quote: "def log_request(request):"}}
			if scenario == "missing_citation" {
				evidence = nil
			}
			if scenario == "invalid_citation" {
				evidence[0].Quote = "invented source"
			}
			guidance := GuidanceReport{Guidance: []GuidanceAssessment{{ID: "G1", Status: "agent_reviewed", Review: "agent", Reason: "Source inspected", Evidence: evidence, Bindings: Bindings{Code: code, Rules: file.Hash}}}}
			report["organization_guidance"], _ = json.Marshal(guidance)
			writeCIJSON(t, filepath.Join(root, InstrumentationPath), report)
			_, createErr := CreateEvidence(context.Background(), root, file)
			gate := CheckEvidence(context.Background(), root, revision, file)
			if scenario == "current" {
				if createErr != nil || gate.Status != "PASS" {
					t.Fatal(createErr, gate)
				}
			} else if createErr == nil || gate.Status == "PASS" {
				t.Fatal("unsupported review passed", createErr, gate)
			}
		})
	}
}

func TestSubmittedOptionalRouteUsesAuditToProveAbsence(t *testing.T) {
	root, _, _ := ciEvidenceFixture(t)
	raw := strings.Replace(filteredRule, "    routeFilter:\n", "    routeFilter:\n      whenPresent: true\n", 1)
	file, err := Validate([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	code, revision, err := CodeIdentity(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	bindings := Bindings{Code: code, Rules: file.Hash}
	inventory := Inventory{CodeHash: code, Complete: true, Routes: []Target{}}
	report := Verification{Status: "PASS", Bindings: bindings, NotApplicableRules: []string{"R1"}}
	writeCIJSON(t, filepath.Join(root, InstrumentationPath), map[string]any{"organization_rules": report})
	audit := filepath.Join(root, ".observe", "otel-audit.json")
	writeCIJSON(t, audit, map[string]any{"inventory": inventory})
	evidence, err := CreateEvidence(ctx, root, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteEvidence(root, evidence); err != nil {
		t.Fatal(err)
	}
	if gate := CheckEvidence(ctx, root, revision, file); gate.Status != "PASS" || len(gate.Submitted) != 1 || gate.Submitted[0].Status != "NOT_APPLICABLE" {
		t.Fatalf("complete audit should prove absence: %+v", gate)
	}
	inventory.Complete = false
	writeCIJSON(t, audit, map[string]any{"inventory": inventory})
	if gate := CheckEvidence(ctx, root, revision, file); gate.Status != "BLOCKED" {
		t.Fatalf("incomplete audit proved absence: %+v", gate)
	}
	inventory.Complete = true
	inventory.Applications = []Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}}
	inventory.Routes = []Target{{ID: "post-order", Service: "orders", ServiceID: "app", Method: "POST", Route: "/orders/{id}", Code: []string{"main.go:2"}}}
	writeCIJSON(t, audit, map[string]any{"inventory": inventory})
	if gate := CheckEvidence(ctx, root, revision, file); gate.Status != "BLOCKED" {
		t.Fatalf("submitted skip replaced a matching route check: %+v", gate)
	}
	absent := Inventory{CodeHash: code, Complete: true, Applications: inventory.Applications, Routes: []Target{}}
	writeCIJSON(t, audit, map[string]any{
		"inventory": inventory,
		"organization_rules": map[string]any{
			"version": 2, "codeHash": code, "rulesHash": file.Hash,
			"sourceReview": map[string]any{"codeHash": code, "rulesHash": file.Hash},
			"currentSource": map[string]any{
				"inventory": absent, "sourceReview": map[string]any{"codeHash": code, "rulesHash": file.Hash},
			},
		},
	})
	if gate := CheckEvidence(ctx, root, revision, file); gate.Status != "BLOCKED" {
		t.Fatalf("currentSource cannot drop a route from its baseline: %+v", gate)
	}
	planned := Plan(file, inventory, bindings)
	if len(planned.Checks) != 1 {
		t.Fatalf("expected the current route to be assessed: %+v", planned)
	}
	earlier := planned.Checks[0]
	earlier.Target.Route = "/earlier/{id}"
	earlier.Attempts = []Attempt{{Status: "PASS", Bindings: bindings, Target: earlier.Target}}
	report.NotApplicableRules = nil
	report.Checks = []RequiredCheck{earlier}
	writeCIJSON(t, audit, map[string]any{"inventory": inventory})
	writeCIJSON(t, filepath.Join(root, InstrumentationPath), map[string]any{"organization_rules": report})
	if gate := CheckEvidence(ctx, root, revision, file); gate.Status != "BLOCKED" {
		t.Fatalf("reused route ID accepted as the current method and template: %+v", gate)
	}
}

func TestBasicEvidenceRequiresApprovedRuleDefinitions(t *testing.T) {
	for _, stage := range []string{"check", "latest attempt"} {
		t.Run(stage, func(t *testing.T) {
			root, file, revision := ciEvidenceFixture(t)
			path := filepath.Join(root, InstrumentationPath)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Rules Verification `json:"organization_rules"`
			}
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			check := &report.Rules.Checks[0]
			last := &check.Attempts[len(check.Attempts)-1]
			last.Rule = check.Rule
			writeCIJSON(t, path, report)
			if result := CheckEvidence(context.Background(), root, revision, file); result.Status != "PASS" {
				t.Fatal("matching rule definitions were rejected", result)
			}
			stale := check.Rule
			stale.Check = maps.Clone(stale.Check)
			stale.Check["type"] = "log.required"
			if stage == "check" {
				check.Rule = stale
			} else {
				last.Rule = stale
			}
			writeCIJSON(t, path, report)
			if result := CheckEvidence(context.Background(), root, revision, file); result.Status != "BLOCKED" ||
				len(result.Issues) != 1 || !strings.Contains(result.Issues[0].Message, "different definition for rule "+stale.ID) {
				t.Fatal("report from a different rule definition was accepted", result)
			}
		})
	}
}
