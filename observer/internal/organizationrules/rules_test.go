package organizationrules

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func example(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/rules-v1alpha2.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func changed(t *testing.T, modify func(map[string]any, []any)) []byte {
	t.Helper()
	file, err := Validate(example(t))
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"apiVersion": file.APIVersion, "rules": file.Rules})
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	modify(value, value["rules"].([]any))
	data, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func check(rules []any, index int) map[string]any {
	return rules[index].(map[string]any)["check"].(map[string]any)
}

func TestValidateFourSignalCategories(t *testing.T) {
	data := example(t)
	file, err := Validate(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Rules) != 4 || file.Hash != Digest(data) {
		t.Fatalf("unexpected validated file: %#v", file)
	}
	for i, kind := range []string{"resource.attributes", "span.required", "metric.required", "log.required"} {
		if file.Rules[i].Check["type"] != kind {
			t.Fatalf("rule %d: %#v", i, file.Rules[i])
		}
	}
}

func TestPresenceMatchersValidateWithoutInventingTypes(t *testing.T) {
	for _, kind := range []string{"resource.attributes", "span.required", "metric.required", "log.required"} {
		t.Run(kind, func(t *testing.T) {
			check := map[string]any{"type": kind, "attributes": map[string]any{"organization.component": map[string]any{"present": true}}}
			scope := "all_http_routes"
			switch kind {
			case "resource.attributes":
				scope, check["signals"] = "all_applications", []string{"traces"}
			case "span.required":
				check["select"] = map[string]any{"role": "entry"}
			case "metric.required":
				check["name"] = "organization.operations"
			case "log.required":
				check["eventName"] = "operation.completed"
			}
			rule := map[string]any{"id": "R1", "description": "Require the component attribute", "appliesTo": scope, "cases": []string{"success"}, "check": check}
			document := map[string]any{"apiVersion": CurrentAPIVersion, "scope": "organization", "rules": []any{rule}}
			data, _ := json.Marshal(document)
			if _, err := Validate(data); err != nil {
				t.Fatal(err)
			}
			for _, invalid := range []map[string]any{{"present": false}, {"present": true, "type": "string"}, {"present": true, "absent": true}, {"present": true, "nonEmpty": true}} {
				check["attributes"] = map[string]any{"organization.component": invalid}
				data, _ := json.Marshal(document)
				if _, err := Validate(data); err == nil {
					t.Fatalf("accepted ambiguous matcher: %+v", invalid)
				}
			}
		})
	}
}

func TestPresenceMatchersPreserveConflictsAndLegacyValidation(t *testing.T) {
	for _, absent := range []bool{false, true} {
		data := changed(t, func(v map[string]any, rules []any) {
			v["apiVersion"], v["scope"] = CurrentAPIVersion, "organization"
			for _, raw := range rules {
				r := raw.(map[string]any)
				r["appliesTo"] = "all_http_routes"
				if r["check"].(map[string]any)["type"] == "resource.attributes" {
					r["appliesTo"] = "all_applications"
				}
				delete(r, "target")
			}
			copyBytes, _ := json.Marshal(rules[0])
			var other map[string]any
			_ = json.Unmarshal(copyBytes, &other)
			other["id"] = "PRESENCE"
			matcher := map[string]any{"present": true}
			if absent {
				matcher = map[string]any{"absent": true}
			}
			other["check"].(map[string]any)["attributes"] = map[string]any{"service.name": matcher}
			v["rules"] = append(rules, other)
		})
		_, err := Validate(data)
		if (err != nil) != absent {
			t.Fatalf("absent=%v: %v", absent, err)
		}
	}
	legacy := changed(t, func(_ map[string]any, rules []any) {
		check(rules, 0)["attributes"] = map[string]any{"service.name": map[string]any{"present": true}}
	})
	if _, err := Validate(legacy); err == nil {
		t.Fatal("presence-only syntax silently changed the legacy schema")
	}
}

func TestValidateOrganizationWideRules(t *testing.T) {
	data, err := os.ReadFile("testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file, err := Validate(data)
	if err != nil {
		t.Fatal(err)
	}
	if file.Scope != "organization" || len(file.Rules) != 4 || file.APIVersion != "obstudio.rules/v1alpha3" {
		t.Fatalf("unexpected organization file: %#v", file)
	}
	for _, rule := range file.Rules {
		if rule.Target != "" || rule.AppliesTo != "all_applications" && rule.AppliesTo != "all_http_routes" {
			t.Fatalf("rule selects an individual target: %#v", rule)
		}
	}

	for name, mutate := range map[string]func(map[string]any, []any){
		"missing organization scope": func(v map[string]any, _ []any) { delete(v, "scope") },
		"service scope":              func(v map[string]any, _ []any) { v["scope"] = "service" },
		"application selector":       func(v map[string]any, _ []any) { v["application"] = "orders" },
		"named application":          func(_ map[string]any, r []any) { r[0].(map[string]any)["appliesTo"] = "orders" },
		"legacy target field":        func(_ map[string]any, r []any) { r[0].(map[string]any)["target"] = "service" },
		"resource route scope":       func(_ map[string]any, r []any) { r[0].(map[string]any)["appliesTo"] = "all_http_routes" },
		"missing appliesTo":          func(_ map[string]any, r []any) { delete(r[0].(map[string]any), "appliesTo") },
		"conflicting rules": func(v map[string]any, r []any) {
			otherBytes, _ := json.Marshal(r[0])
			var other map[string]any
			json.Unmarshal(otherBytes, &other)
			other["id"] = "CONFLICT"
			other["check"].(map[string]any)["attributes"].(map[string]any)["service.name"] = map[string]any{"absent": true}
			v["rules"] = append(r, other)
		},
	} {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.Marshal(map[string]any{"apiVersion": file.APIVersion, "scope": file.Scope, "rules": file.Rules})
			if err != nil {
				t.Fatal(err)
			}
			var value map[string]any
			if err := json.Unmarshal(encoded, &value); err != nil {
				t.Fatal(err)
			}
			mutate(value, value["rules"].([]any))
			encoded, err = json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Validate(encoded); err == nil {
				t.Fatal("invalid organization scope accepted")
			}
		})
	}
}

func TestLegacyRulesKeepOriginalShape(t *testing.T) {
	file, err := Validate(example(t))
	if err != nil {
		t.Fatal(err)
	}
	if file.APIVersion != "obstudio.rules/v1alpha2" || file.Scope != "" || file.Rules[0].Target != "service" || file.Rules[0].AppliesTo != "" {
		t.Fatalf("legacy rules changed meaning: %#v", file)
	}
}

func TestInvalidDefinitions(t *testing.T) {
	cases := map[string]func(map[string]any, []any){
		"unknown format":           func(v map[string]any, _ []any) { v["apiVersion"] = "future" },
		"unknown root field":       func(v map[string]any, _ []any) { v["imports"] = []any{"https://example.invalid"} },
		"empty rules":              func(v map[string]any, _ []any) { v["rules"] = []any{} },
		"duplicate ID":             func(_ map[string]any, r []any) { r[1].(map[string]any)["id"] = r[0].(map[string]any)["id"] },
		"unknown check":            func(_ map[string]any, r []any) { check(r, 0)["type"] = "arbitrary.code" },
		"unknown assertion":        func(_ map[string]any, r []any) { check(r, 1)["prompt"] = "run a shell command" },
		"unknown target":           func(_ map[string]any, r []any) { r[0].(map[string]any)["target"] = "everything" },
		"resource target":          func(_ map[string]any, r []any) { r[0].(map[string]any)["target"] = "http.route" },
		"empty cases":              func(_ map[string]any, r []any) { r[0].(map[string]any)["cases"] = []any{} },
		"wrong span selection":     func(_ map[string]any, r []any) { check(r, 1)["select"] = map[string]any{"role": "any"} },
		"counter is not data type": func(_ map[string]any, r []any) { check(r, 2)["dataType"] = "counter" },
		"sum without monotonic":    func(_ map[string]any, r []any) { check(r, 2)["dataType"] = "sum" },
		"histogram with monotonic": func(_ map[string]any, r []any) { check(r, 2)["monotonic"] = true },
		"gauge temporality":        func(_ map[string]any, r []any) { check(r, 2)["dataType"] = "gauge" },
		"missing temporality":      func(_ map[string]any, r []any) { delete(check(r, 2), "temporality") },
		"reversed severity":        func(_ map[string]any, r []any) { check(r, 3)["severity"] = map[string]any{"min": 20, "max": 17} },
		"unbounded log context":    func(_ map[string]any, r []any) { check(r, 3)["traceContext"] = "anything" },
		"wrong scalar type":        func(_ map[string]any, r []any) { check(r, 3)["body"] = map[string]any{"type": "string", "equals": 1} },
		"nonEmpty on number": func(_ map[string]any, r []any) {
			check(r, 3)["body"] = map[string]any{"type": "number", "nonEmpty": true}
		},
		"prefix on number": func(_ map[string]any, r []any) {
			check(r, 3)["body"] = map[string]any{"type": "number", "notPrefix": "x"}
		},
		"two value operators": func(_ map[string]any, r []any) {
			check(r, 3)["body"] = map[string]any{"type": "string", "equals": "x", "in": []any{"x"}}
		},
		"empty value": func(_ map[string]any, r []any) {
			check(r, 3)["body"] = map[string]any{"type": "string", "nonEmpty": true, "equals": "\u200b"}
		},
		"unsafe integer": func(_ map[string]any, r []any) {
			check(r, 3)["body"] = map[string]any{"type": "integer", "equals": 1e20}
		},
		"fractional integer": func(_ map[string]any, r []any) {
			check(r, 3)["body"] = map[string]any{"type": "integer", "equals": 1.2}
		},
		"wrong allowed type": func(_ map[string]any, r []any) {
			check(r, 3)["body"] = map[string]any{"type": "boolean", "in": []any{true, "true"}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Validate(changed(t, mutate)); err == nil {
				t.Fatal("invalid rules accepted")
			}
		})
	}
}

func TestConflictingAssertions(t *testing.T) {
	for _, assertion := range []map[string]any{
		{"absent": true}, {"type": "boolean"}, {"type": "string", "equals": "unknown_service:go"},
		{"type": "string", "nonEmpty": true, "in": []any{"unknown_service:go"}},
	} {
		data := changed(t, func(v map[string]any, rules []any) {
			copyBytes, _ := json.Marshal(rules[0])
			var other map[string]any
			json.Unmarshal(copyBytes, &other)
			other["id"] = "CONFLICT"
			other["check"].(map[string]any)["attributes"].(map[string]any)["service.name"] = assertion
			v["rules"] = append(rules, other)
		})
		if _, err := Validate(data); err == nil {
			t.Fatalf("conflict accepted: %#v", assertion)
		}
	}
}

func TestCombinedAssertionDomainsRequireOneSharedValue(t *testing.T) {
	for _, order := range [][]int{{0, 1, 2}, {2, 0, 1}, {1, 2, 0}} {
		for _, shared := range []bool{false, true} {
			domains := [][]string{{"prod", "staging"}, {"staging", "dev"}, {"prod", "dev"}}
			if shared {
				domains[2] = append(domains[2], "staging")
			}
			var rules []any
			for i, domain := range order {
				rules = append(rules, map[string]any{
					"id": fmt.Sprintf("R%d", i+1), "description": "Constrain deployment environment", "appliesTo": "all_http_routes", "cases": []string{"success"},
					"check": map[string]any{"type": "span.required", "select": map[string]any{"role": "entry"}, "attributes": map[string]any{"deployment.environment.name": map[string]any{"type": "string", "in": domains[domain]}}},
				})
			}
			data, _ := json.Marshal(map[string]any{"apiVersion": CurrentAPIVersion, "scope": "organization", "rules": rules})
			_, err := Validate(data)
			if (err == nil) != shared {
				t.Fatalf("combined domains: order=%v shared=%v: %v", order, shared, err)
			}
		}
	}
}

func TestValidScalarAndMetricVariants(t *testing.T) {
	for _, kind := range []string{"sum", "gauge", "exponential_histogram"} {
		t.Run(kind, func(t *testing.T) {
			data := changed(t, func(_ map[string]any, rules []any) {
				metric := check(rules, 2)
				metric["dataType"] = kind
				metric["unit"] = ""
				if kind == "gauge" {
					delete(metric, "temporality")
				}
				if kind == "sum" {
					metric["monotonic"] = false
				}
				check(rules, 3)["body"] = map[string]any{"type": "integer", "in": []any{0, 3}}
				check(rules, 1)["attributes"] = map[string]any{"enabled": map[string]any{"type": "boolean", "equals": false}, "ratio": map[string]any{"type": "number", "equals": 0.5}}
			})
			if _, err := Validate(data); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRestrictedYAML(t *testing.T) {
	valid := string(example(t))
	for name, input := range map[string][]byte{
		"duplicate key":       []byte(strings.Replace(valid, "kind: SERVER", "kind: SERVER\n      kind: CLIENT", 1)),
		"anchor":              []byte(strings.Replace(valid, "cases: [success]", "cases: &cases [success]", 1)),
		"tag":                 []byte(strings.Replace(valid, "unit: s", "unit: !!str s", 1)),
		"YAML 1.1":            []byte("%YAML 1.1\n---\n" + valid),
		"duplicate directive": []byte("%YAML 1.2\n%YAML 1.2\n---\n" + valid),
		"late directive":      []byte(valid + "\n%YAML 1.2\n"),
		"two documents":       []byte(valid + "\n---\na: b\n"),
		"nondecimal number":   []byte(strings.Replace(valid, "min: 17", "min: 021", 1)),
		"nonfinite":           []byte(strings.Replace(valid, "min: 17", "min: .inf", 1)),
		"unsafe scalar":       []byte(strings.Replace(valid, "min: 17", "min: 9007199254740992", 1)),
		"deep input":          []byte(strings.Repeat("[", 66) + "0" + strings.Repeat("]", 66)),
		"empty input":         nil,
		"null input":          []byte("null"),
		"nonstring key":       []byte("1: x"),
		"invalid utf8":        {0xff},
		"too large":           bytesOf(' ', MaxBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Validate(input); err == nil {
				t.Fatal("invalid YAML accepted")
			}
		})
	}
	if _, err := Validate([]byte("%YAML 1.2\n---\n" + valid)); err != nil {
		t.Fatal(err)
	}
}

func TestStringConstraintsWithExactValues(t *testing.T) {
	for _, text := range []string{"hello", "", " \t", "\u200b", "\ufe0f", "\u0001", "\u034f", "\u115f", "\U000e0000"} {
		data := changed(t, func(_ map[string]any, rules []any) {
			check(rules, 3)["body"] = map[string]any{"type": "string", "nonEmpty": true, "equals": text}
		})
		_, err := Validate(data)
		if (err == nil) != (text == "hello") {
			t.Fatalf("value %q: %v", text, err)
		}
	}
}

func bytesOf(value byte, count int) []byte {
	out := make([]byte, count)
	for i := range out {
		out[i] = value
	}
	return out
}

func FuzzValidate(f *testing.F) {
	f.Add([]byte("null"))
	f.Add([]byte("a: &a [*a]"))
	f.Add([]byte("rules: []"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) <= MaxBytes {
			Validate(data)
		}
	})
}
