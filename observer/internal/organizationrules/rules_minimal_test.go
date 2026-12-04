package organizationrules

import (
	"encoding/json"
	"strings"
	"testing"
)

func minimalRuleFile(t *testing.T, check map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"apiVersion": CurrentAPIVersion, "scope": "organization",
		"rules": []any{map[string]any{"id": "R1", "description": "Required organization telemetry", "appliesTo": "all_http_routes", "cases": []string{"success"}, "check": check}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestMinimalSignalRulesValidateAndVerify(t *testing.T) {
	for _, fields := range []map[string]any{
		{"type": "span.required", "select": map[string]any{"role": "entry"}},
		{"type": "metric.required", "name": "http.server.request.duration"},
		{"type": "log.required", "eventName": "request.failed"},
	} {
		t.Run(fields["type"].(string), func(t *testing.T) {
			file, err := Validate(minimalRuleFile(t, fields))
			if err != nil {
				t.Fatal(err)
			}
			_, inventory, bindings, capture := verificationFixture(t)
			plan := Plan(file, inventory, bindings)
			if len(plan.Checks) != 1 {
				t.Fatal(plan)
			}
			if status, reason := Evaluate(plan.Checks[0], capture); status != "PASS" {
				t.Fatal(status, reason)
			}
			capture.Observations = nil
			if status, reason := Evaluate(plan.Checks[0], capture); status != "FAIL" {
				t.Fatal(status, reason)
			}
			capture.Complete = false
			if status, reason := Evaluate(plan.Checks[0], capture); status != "BLOCKED" {
				t.Fatal(status, reason)
			}
			for _, version := range []string{"obstudio.rules/v1alpha3", "obstudio.rules/v1alpha4"} {
				if _, err := Validate([]byte(strings.Replace(string(minimalRuleFile(t, fields)), CurrentAPIVersion, version, 1))); err == nil {
					t.Fatal("earlier schema accepted shorter rule", version)
				}
			}
		})
	}
}

func TestMinimalRulesRejectIncompleteOrUnsupportedChecks(t *testing.T) {
	for _, fields := range []map[string]any{
		{"type": "metric.required"},
		{"type": "span.required"},
		{"type": "log.required"},
		{"type": "metric.required", "name": "duration", "query": "anything"},
		{"type": "detector.required", "name": "duration"},
		{"type": "metric.required", "name": "duration", "dataType": "gauge", "temporality": "delta"},
		{"type": "metric.required", "name": "duration", "dataType": "histogram", "monotonic": false},
		{"type": "metric.required", "name": "duration", "temporality": "cumulative"},
		{"type": "metric.required", "name": "duration", "monotonic": false},
		{"type": "metric.required", "name": "duration", "unit": nil},
		{"type": "span.required", "select": map[string]any{"role": "entry"}, "kind": nil},
		{"type": "log.required", "eventName": "failed", "severity": map[string]any{}},
		{"type": "log.required", "eventName": "failed", "severity": map[string]any{"min": 20, "max": 17}},
	} {
		if _, err := Validate(minimalRuleFile(t, fields)); err == nil {
			t.Fatal("unsupported or incomplete check accepted", fields)
		}
	}
}

func TestOptionalConstraintsAreCheckedWhenPresent(t *testing.T) {
	for _, test := range []struct {
		kind, key string
		value     any
		row       int
	}{
		{"span.required", "kind", "CLIENT", 0},
		{"metric.required", "dataType", "gauge", 1},
		{"metric.required", "unit", "ms", 1},
		{"metric.required", "unit", "", 1},
		{"metric.required", "temporality", "delta", 1},
		{"metric.required", "monotonic", false, 1},
		{"log.required", "severity", map[string]any{"min": 1, "max": 4}, 2},
	} {
		t.Run(test.kind+"/"+test.key, func(t *testing.T) {
			fields := map[string]any{"type": test.kind, test.key: test.value}
			switch test.kind {
			case "span.required":
				fields["select"] = map[string]any{"role": "entry"}
			case "metric.required":
				fields["name"] = "http.server.request.duration"
				if test.key == "temporality" {
					fields["dataType"] = "histogram"
				}
				if test.key == "monotonic" {
					fields["dataType"] = "sum"
				}
			case "log.required":
				fields["eventName"] = "request.failed"
			}
			file, err := Validate(minimalRuleFile(t, fields))
			if err != nil {
				t.Fatal(err)
			}
			_, inventory, bindings, capture := verificationFixture(t)
			check := Plan(file, inventory, bindings).Checks[0]
			if status, reason := Evaluate(check, capture); status != "FAIL" {
				t.Fatal("supplied constraint ignored", status, reason)
			}
			switch test.key {
			case "kind":
				capture.Observations[test.row].Kind = "CLIENT"
			case "dataType":
				capture.Observations[test.row].DataType = "gauge"
			case "unit":
				capture.Observations[test.row].Unit = test.value.(string)
			case "temporality":
				capture.Observations[test.row].Temporality = "delta"
			case "monotonic":
				capture.Observations[test.row].DataType = "sum"
				capture.Observations[test.row].Monotonic = false
			case "severity":
				capture.Observations[test.row].Severity = 1
			}
			if status, reason := Evaluate(check, capture); status != "PASS" {
				t.Fatal(status, reason)
			}
		})
	}
}

func TestEarlierRuleVersionsKeepExplicitConstraints(t *testing.T) {
	for _, version := range []string{"obstudio.rules/v1alpha2", "obstudio.rules/v1alpha3", "obstudio.rules/v1alpha4", CurrentAPIVersion} {
		raw := string(example(t))
		if version != "obstudio.rules/v1alpha2" {
			raw = strings.Replace(raw, "obstudio.rules/v1alpha2", version+"\nscope: organization", 1)
			raw = strings.ReplaceAll(raw, "target: service", "appliesTo: all_applications")
			raw = strings.ReplaceAll(raw, "target: http.route", "appliesTo: all_http_routes")
		}
		if _, err := Validate([]byte(raw)); err != nil {
			t.Fatal(version, err)
		}
	}
}
