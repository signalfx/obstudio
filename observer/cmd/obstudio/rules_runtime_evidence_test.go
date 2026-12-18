package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func TestCIExternalRuntimeEvidence(t *testing.T) {
	for _, mode := range []string{"basic", "agent"} {
		t.Run(mode, func(t *testing.T) {
			started := time.Date(2026, 12, 1, 12, 1, 0, 0, time.UTC)
			for _, test := range []struct {
				name, sourceStatus, gate, runtime       string
				edit                                    func(*organizationrules.RuntimeEvidence)
				legacyGate, incompleteInventory         bool
				requestPath                             string
				staleAudit, namedSpan, invalidInventory bool
				observedRoute                           string
			}{
				{name: "worker captures emitted telemetry", sourceStatus: "covered", gate: "PASS", runtime: "PASS"},
				{name: "expected span is absent", sourceStatus: "covered", gate: "PASS", runtime: "FAIL", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases[0].Traces = nil
				}},
				{name: "missing capture leaves other known failure visible", sourceStatus: "covered", gate: "PASS", runtime: "FAIL", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases[0].Traces = nil
					e.Cases = e.Cases[:1]
				}},
				{name: "missing required capture", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases = e.Cases[:1]
				}},
				{name: "duplicate capture", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases = append(e.Cases, e.Cases[0])
				}},
				{name: "reused request trace context", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases[1].TraceID, e.Cases[1].ParentID = e.Cases[0].TraceID, e.Cases[0].ParentID
				}},
				{name: "stale source audit prevents evaluation", sourceStatus: "covered", gate: "BLOCKED", runtime: "BLOCKED", staleAudit: true},
				{name: "invalid source route ownership", sourceStatus: "covered", gate: "BLOCKED", runtime: "BLOCKED", invalidInventory: true},
				{name: "incomplete source discovery", sourceStatus: "covered", gate: "BLOCKED", runtime: "BLOCKED", incompleteInventory: true},
				{name: "unknown capture sampling", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases[0].Sampling = "private raw capture metadata"
				}},
				{name: "approved request exercises a different route", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", requestPath: "/health"},
				{name: "named span on a confirmed route template", sourceStatus: "covered", gate: "PASS", runtime: "PASS", namedSpan: true, requestPath: "/orders/42", observedRoute: "/orders/{id}"},
				{name: "same named span on another route", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", namedSpan: true, requestPath: "/orders/42", observedRoute: "/other/{id}"},
				{name: "unflushed exporter", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases[0].Complete = false
				}},
				{name: "wrong HTTP status for the approved test", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases[0].ResponseStatus = 500
				}},
				{name: "malformed telemetry is blocked", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Cases[0].Traces[0] = json.RawMessage(`{"resourceSpans":"unreadable"}`)
				}},
				{name: "stale commit", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.Commit = "earlier commit"
				}},
				{name: "stale code", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.CodeHash = "earlier code"
				}},
				{name: "stale rules", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.RulesHash = "earlier rules"
				}},
				{name: "stale test inputs", sourceStatus: "covered", gate: "PASS", runtime: "BLOCKED", edit: func(e *organizationrules.RuntimeEvidence) {
					e.TestInputs = "earlier inputs"
				}},
				{name: "valid runtime cannot pass a failed instrumentation gate", sourceStatus: "missing", gate: "FAIL", runtime: "PASS"},
				{name: "existing runtime gate cannot take external evidence", sourceStatus: "covered", legacyGate: true},
			} {
				t.Run(test.name, func(t *testing.T) {
					candidate, protected, revision := basicCIFixture(t)
					rules := filepath.Join(protected, "rules.yaml")
					raw := []byte(`apiVersion: obstudio.rules/v1alpha5
rules:
  - id: R1
    description: Require an HTTP entry span.
    appliesTo: all_http_routes
    cases: [success, server_error]
    check:
      type: span.required
      select: {role: entry}
`)
					route, emittedRoute := "/orders", "/orders"
					if test.namedSpan {
						raw = []byte(strings.Replace(string(raw), "role: entry", `name: "GET /orders"`, 1))
						route, emittedRoute = "/orders/{id}", test.observedRoute
					}
					if err := os.WriteFile(rules, raw, 0600); err != nil {
						t.Fatal(err)
					}
					file, err := organizationrules.Validate(raw)
					if err != nil {
						t.Fatal(err)
					}
					code, _, err := organizationrules.CodeIdentity(context.Background(), candidate)
					if err != nil {
						t.Fatal(err)
					}
					citation := organizationrules.GuidanceEvidence{Path: "app.go", Line: 1, Quote: "package main"}
					target := organizationrules.Target{ID: "route", Service: "orders", ServiceID: "app", Method: "GET", Route: route, Code: []string{"app.go:1"}}
					if test.invalidInventory {
						target.ServiceID = "missing application"
					}
					inventory := organizationrules.Inventory{Complete: !test.incompleteInventory, CodeHash: code,
						Applications: []organizationrules.Target{{ID: "app", Service: "orders", Code: []string{"app.go:1"}}},
						Routes:       []organizationrules.Target{target},
					}
					review := organizationSourceReview{CodeHash: code, RulesHash: file.Hash, Items: []organizationSourceItem{{
						RuleID: "R1", Targets: []string{"route"}, Cases: []string{"success", "server_error"},
						Status: test.sourceStatus, Reason: "Reviewed middleware", Evidence: []organizationrules.GuidanceEvidence{citation},
						Gap: "Instrumentation missing", Fix: "Wire an entry span", Location: citation,
					}}}
					if test.staleAudit {
						review.RulesHash = "earlier rules"
					}
					writeCIOrganizationJSON(t, filepath.Join(candidate, ".observe", "otel-audit.json"),
						map[string]any{"inventory": inventory, "organization_rules": organizationAuditSection{Version: 2, RulesHash: file.Hash, CodeHash: code, SourceReview: &review}})
					inputPath := filepath.Join(protected, "test-inputs.json")
					requestPath := test.requestPath
					if requestPath == "" {
						requestPath = "/orders"
					}
					inputs := organizationrules.TestInputs{Requests: []organizationrules.RequestInput{
						{Target: "route", Case: "success", Method: http.MethodGet, Path: requestPath, ExpectedStatus: 200},
						{Target: "route", Case: "server_error", Method: http.MethodGet, Path: requestPath, ExpectedStatus: 500},
					}}
					writeCIOrganizationJSON(t, inputPath, inputs)
					// Controlled OTLP producer for this CI boundary test. The portable
					// test itself runs on Windows and macOS as well as Linux.
					traces := ptrace.NewTraces()
					resource := traces.ResourceSpans().AppendEmpty()
					resource.Resource().Attributes().PutStr("service.name", "orders")
					span := resource.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
					span.SetName("GET /orders")
					span.SetStartTimestamp(pcommon.NewTimestampFromTime(started.Add(2 * time.Second)))
					span.SetKind(ptrace.SpanKindServer)
					span.SetFlags(1)
					span.SetParentSpanID(pcommon.SpanID{1, 2, 3, 4})
					span.SetSpanID(pcommon.SpanID{2, 3})
					span.Attributes().PutStr("http.route", emittedRoute)
					span.Attributes().PutStr("http.request.method", "GET")
					captures := []organizationrules.RuntimeEvidenceCase{}
					for index, request := range inputs.Requests {
						span.SetTraceID(pcommon.TraceID{byte(index + 1)})
						wire, err := (&ptrace.JSONMarshaler{}).MarshalTraces(traces)
						if err != nil {
							t.Fatal(err)
						}
						captures = append(captures, organizationrules.RuntimeEvidenceCase{
							Target: request.Target, Case: request.Case, Method: request.Method, Path: request.Path,
							ResponseStatus: request.ExpectedStatus, Started: started, RequestStarted: started.Add(time.Second),
							Finished: started.Add(3 * time.Second), TraceID: span.TraceID().String(), ParentID: span.ParentSpanID().String(),
							Sampling: "always_on", Isolated: true, Complete: true, Traces: []json.RawMessage{wire},
						})
					}
					artifacts := t.TempDir()
					casesPath, evidencePath := filepath.Join(artifacts, "cases.json"), filepath.Join(artifacts, "runtime-evidence.json")
					writeCIOrganizationJSON(t, casesPath, captures)
					produce := newRulesRuntimeEvidenceCmd()
					produce.SetArgs([]string{"--project", candidate, "--rules", rules, "--test-inputs", inputPath, "--cases", casesPath, "--output", evidencePath})
					if err := produce.Execute(); err != nil {
						t.Fatal(err)
					}
					if test.edit != nil {
						var artifact organizationrules.RuntimeEvidence
						data, err := os.ReadFile(evidencePath)
						if err != nil || json.Unmarshal(data, &artifact) != nil {
							t.Fatal("read produced artifact", err)
						}
						test.edit(&artifact)
						writeCIOrganizationJSON(t, evidencePath, artifact)
					}
					config := organizationrules.RuntimeConfig{CIMode: mode, SkillCommand: []string{filepath.Join(protected, "must-not-run")}}
					if mode == "agent" {
						config.SkillCommand = append(ciAssessmentFixture(t, protected, inventory, review), target.ID)
					}
					writeCIOrganizationJSON(t, filepath.Join(protected, "configuration.json"), config)
					gate := "instrumentation"
					if test.legacyGate {
						gate = "runtime"
					}
					ci := newRulesCICmd()
					ci.SetOut(new(bytes.Buffer))
					ci.SetErr(new(bytes.Buffer))
					ci.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, "--revision", revision, "--gate", gate, "--runtime-evidence", evidencePath})
					checkErr := ci.Execute()
					if test.legacyGate {
						if checkErr == nil {
							t.Fatal("external evidence unexpectedly changed the explicit runtime gate")
						}
						return
					}
					data, err := os.ReadFile(filepath.Join(protected, "organization-rules-ci.json"))
					var result organizationrules.CIGateReport
					if err != nil || json.Unmarshal(data, &result) != nil ||
						result.Status != test.gate || result.Instrumentation == nil || result.Instrumentation.Status != test.gate ||
						result.Runtime == nil || result.Runtime.Status != test.runtime || (checkErr == nil) != (test.gate == "PASS") {
						t.Fatalf("expected gate=%s and runtime=%s, read=%v run=%v report=%s", test.gate, test.runtime, err, checkErr, data)
					}
					if mode == "agent" && result.SourceAssessment == nil || mode == "basic" && result.SourceAssessment != nil {
						t.Fatalf("wrong source assessment for %s: %s", mode, data)
					}
					if bytes.Contains(data, []byte(`"traceId"`)) || bytes.Contains(data, []byte("private raw capture metadata")) {
						t.Fatal("CI summary published raw telemetry")
					}
				})
			}
		})
	}
}

func writeCIOrganizationJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
