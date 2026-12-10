package organizationrules

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"
)

func verificationFixture(t *testing.T) (*File, Inventory, Bindings, Capture) {
	t.Helper()
	data, err := os.ReadFile("testdata/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file, err := Validate(data)
	if err != nil {
		t.Fatal(err)
	}
	bindings := Bindings{Rules: file.Hash, Code: "code", Audit: "audit", TestInputs: "tests", Configuration: "configuration", Verifier: "verifier", Commit: "commit"}
	inventory := Inventory{Complete: true, CodeHash: "code", Applications: []Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}}, Routes: []Target{{ID: "get-orders", Service: "orders", ServiceID: "app", Method: "GET", Route: "/orders", Code: []string{"main.go:10"}}}}
	attrs := map[string]any{"http.request.method": "GET", "http.route": "/orders"}
	resource := map[string]any{"service.name": "orders", "deployment.environment.name": "test"}
	capture := Capture{Complete: true, Sampling: "always_on", Isolated: true, Started: 100, RequestStarted: 200, TraceID: strings.Repeat("a", 32), ParentID: strings.Repeat("b", 16), Observations: []Observation{
		{Signal: "traces", Resource: resource, Attributes: attrs, Name: "GET /orders", TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("c", 16), ParentID: strings.Repeat("b", 16), Kind: "SERVER", Status: "UNSET", Time: 201},
		{Signal: "metrics", Resource: resource, Attributes: attrs, Name: "http.server.request.duration", DataType: "histogram", Unit: "s", Temporality: "cumulative", Start: 101, Time: 202, Value: map[string]any{"count": uint64(1)}},
		{Signal: "logs", Resource: resource, Attributes: attrs, Name: "request.failed", TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("c", 16), Severity: 17, Body: "controlled error", Time: 203},
	}}
	return file, inventory, bindings, capture
}

func TestPlanEnumeratesBeforeTelemetryAndBlocksMissingInventory(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	inventory.Routes = append(inventory.Routes, Target{ID: "post-orders", Service: "orders", ServiceID: "app", Method: "POST", Route: "/orders", Code: []string{"main.go:20"}})
	file.Rules[1].Cases = []string{"success", "server_error"}
	plan := Plan(file, inventory, bindings)
	if len(plan.Checks) != 9 {
		t.Fatalf("expected 1 + 2*2 + 2 + 2 checks, got %d", len(plan.Checks))
	}
	for _, test := range []struct {
		name   string
		change func(*Inventory)
	}{
		{"incomplete", func(i *Inventory) { i.Complete = false }},
		{"stale", func(i *Inventory) { i.CodeHash = "old-code" }},
		{"missing", func(i *Inventory) { i.Routes = nil }},
		{"wrong owner", func(i *Inventory) { i.Routes[0].Service = "other" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, i, _, c := verificationFixture(t)
			test.change(&i)
			p := Plan(file, i, bindings)
			blocked := 0
			for _, check := range p.Checks {
				status, _ := Evaluate(check, c)
				if status == "BLOCKED" {
					blocked++
				}
			}
			if blocked == 0 {
				t.Fatal("invalid inventory produced no blocked checks")
			}
		})
	}
}

func TestSourceAuditPlanKeepsKnownTargetsWithoutCompletingRuntimeScope(t *testing.T) {
	file, inventory, bindings, capture := verificationFixture(t)
	inventory.Complete = false
	source := PlanSourceAudit(file, inventory, bindings)
	runtime := Plan(file, inventory, bindings)
	if inventory.Complete || len(source.Checks) != len(runtime.Checks) || len(source.Checks) == 0 {
		t.Fatal("source planning changed discovery state or dropped known targets")
	}
	for index, check := range source.Checks {
		if check.Blocked != "" || check.ID != runtime.Checks[index].ID {
			t.Fatal("known source target was blocked or changed identity", check)
		}
		status, reason := Evaluate(runtime.Checks[index], capture)
		if status != "BLOCKED" || !strings.Contains(reason, "inventory is incomplete") {
			t.Fatal("incomplete runtime scope accepted a capture", status, reason)
		}
		runtime.Checks[index].Attempts = []Attempt{{Status: status, Reason: reason, Bindings: bindings}}
	}
	runtime.Finish(bindings)
	if runtime.Status != "BLOCKED" {
		t.Fatal("incomplete discovery passed runtime verification")
	}
}

func TestSourceAuditPlanRetainsFreshnessAndTargetValidation(t *testing.T) {
	for _, mutation := range []string{"missing-hash", "stale", "duplicate-route", "wrong-owner", "missing-code", "missing-target"} {
		t.Run(mutation, func(t *testing.T) {
			file, inventory, bindings, _ := verificationFixture(t)
			inventory.Complete = false
			switch mutation {
			case "missing-hash":
				inventory.CodeHash = ""
			case "stale":
				inventory.CodeHash = "old-code"
			case "duplicate-route":
				inventory.Routes = append(inventory.Routes, inventory.Routes[0])
			case "wrong-owner":
				inventory.Routes[0].ServiceID = "unknown"
			case "missing-code":
				inventory.Routes[0].Code = nil
			case "missing-target":
				inventory.Applications, inventory.Routes = nil, nil
			}
			for _, check := range PlanSourceAudit(file, inventory, bindings).Checks {
				if check.Blocked == "" {
					t.Fatal("invalid source target became eligible", check)
				}
			}
		})
	}
}

func TestEvaluateFourSignalsAndFailureBoundaries(t *testing.T) {
	file, inventory, bindings, capture := verificationFixture(t)
	plan := Plan(file, inventory, bindings)
	for _, check := range plan.Checks {
		if status, reason := Evaluate(check, capture); status != "PASS" {
			t.Fatalf("%s: %s %s", check.Rule.ID, status, reason)
		}
	}
	for _, test := range []struct {
		name, rule, want string
		mutate           func(*Capture)
	}{
		{"resource wrong signal location", "RESOURCE-IDENTITY", "FAIL", func(c *Capture) {
			for i := range c.Observations {
				c.Observations[i].Resource = map[string]any{"service.name": "orders"}
				c.Observations[i].Attributes["deployment.environment.name"] = "test"
			}
		}},
		{"wrong service", "HTTP-SPAN", "FAIL", func(c *Capture) {
			for i := range c.Observations {
				c.Observations[i].Resource = map[string]any{"service.name": "other"}
			}
		}},
		{"wrong trace", "HTTP-SPAN", "FAIL", func(c *Capture) { c.Observations[0].TraceID = strings.Repeat("d", 32) }},
		{"wrong parent", "HTTP-SPAN", "FAIL", func(c *Capture) { c.Observations[0].ParentID = strings.Repeat("d", 16) }},
		{"wrong kind", "HTTP-SPAN", "FAIL", func(c *Capture) { c.Observations[0].Kind = "CLIENT" }},
		{"wrong method", "HTTP-DURATION", "FAIL", func(c *Capture) {
			c.Observations[1].Attributes = map[string]any{"http.request.method": "POST", "http.route": "/orders"}
		}},
		{"wrong route", "HTTP-DURATION", "FAIL", func(c *Capture) {
			c.Observations[1].Attributes = map[string]any{"http.request.method": "GET", "http.route": "/elsewhere"}
		}},
		{"wrong metric unit", "HTTP-DURATION", "FAIL", func(c *Capture) { c.Observations[1].Unit = "ms" }},
		{"wrong metric type", "HTTP-DURATION", "FAIL", func(c *Capture) { c.Observations[1].DataType = "gauge" }},
		{"wrong temporality", "HTTP-DURATION", "FAIL", func(c *Capture) { c.Observations[1].Temporality = "delta" }},
		{"stale metric", "HTTP-DURATION", "FAIL", func(c *Capture) { c.Observations[1].Start = 50 }},
		{"pre-request metric", "HTTP-DURATION", "FAIL", func(c *Capture) { c.Observations[1].Time = 199 }},
		{"missing log", "HTTP-ERROR-LOG", "FAIL", func(c *Capture) { c.Observations = c.Observations[:2] }},
		{"wrong log event", "HTTP-ERROR-LOG", "FAIL", func(c *Capture) { c.Observations[2].Name = "another.event" }},
		{"wrong log span", "HTTP-ERROR-LOG", "FAIL", func(c *Capture) { c.Observations[2].SpanID = strings.Repeat("d", 16) }},
		{"wrong log severity", "HTTP-ERROR-LOG", "FAIL", func(c *Capture) { c.Observations[2].Severity = 9 }},
		{"incomplete capture", "HTTP-SPAN", "BLOCKED", func(c *Capture) { c.Complete = false }},
		{"sampling", "HTTP-SPAN", "BLOCKED", func(c *Capture) { c.Sampling = "unknown" }},
		{"dropped data", "HTTP-SPAN", "BLOCKED", func(c *Capture) { c.Dropped = 1 }},
		{"rejected data", "HTTP-SPAN", "BLOCKED", func(c *Capture) { c.Rejected = 1 }},
		{"shared traffic", "HTTP-SPAN", "BLOCKED", func(c *Capture) { c.Isolated = false }},
		{"ambiguous entry", "HTTP-SPAN", "BLOCKED", func(c *Capture) { c.Observations = append(c.Observations, c.Observations[0]) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, i, b, c := verificationFixture(t)
			test.mutate(&c)
			for _, check := range Plan(f, i, b).Checks {
				if check.Rule.ID == test.rule {
					if status, reason := Evaluate(check, c); status != test.want {
						t.Fatalf("%s: %s %s", test.rule, status, reason)
					}
				}
			}
		})
	}
}

func TestTypedAssertionsStatusBodyAndMonotonic(t *testing.T) {
	for _, test := range []struct {
		assertion map[string]any
		value     any
		want      bool
	}{
		{map[string]any{"type": "integer"}, int64(2), true},
		{map[string]any{"type": "integer"}, 2.5, false},
		{map[string]any{"type": "number"}, "2", false},
		{map[string]any{"type": "boolean"}, "true", false},
		{map[string]any{"type": "string", "nonEmpty": true}, "\u200b", false},
		{map[string]any{"type": "string", "in": []any{"allowed"}}, "other", false},
		{map[string]any{"type": "string"}, map[string]any{"nested": true}, false},
	} {
		if got := matchesTyped(test.assertion, test.value); got != test.want {
			t.Fatalf("%+v %v: %v", test.assertion, test.value, got)
		}
	}
	file, i, b, c := verificationFixture(t)
	file.Rules[1].Check["status"] = "ERROR"
	if status, _ := Evaluate(Plan(file, i, b).Checks[1], c); status != "FAIL" {
		t.Fatal("ignored span status")
	}
	file.Rules[2].Check["dataType"] = "sum"
	file.Rules[2].Check["monotonic"] = true
	c.Observations[1].DataType = "sum"
	if status, _ := Evaluate(Plan(file, i, b).Checks[2], c); status != "FAIL" {
		t.Fatal("ignored monotonic flag")
	}
	file.Rules[3].Check["body"] = map[string]any{"type": "integer"}
	if status, _ := Evaluate(Plan(file, i, b).Checks[3], c); status != "FAIL" {
		t.Fatal("ignored body type")
	}
}

func TestPresenceMatchersCheckEverySignalWithoutCoercion(t *testing.T) {
	for name, value := range map[string]any{"string": "component", "empty": "", "false": false, "zero": 0, "array": []any{"a"}, "map": map[string]any{"a": 1}, "null": nil} {
		t.Run(name, func(t *testing.T) {
			file, inventory, bindings, capture := verificationFixture(t)
			file.APIVersion = CurrentAPIVersion
			for i := range file.Rules {
				file.Rules[i].Check["attributes"] = map[string]any{"organization.component": map[string]any{"present": true}}
			}
			for index := range capture.Observations {
				observation := &capture.Observations[index]
				observation.Resource = maps.Clone(observation.Resource)
				observation.Attributes = maps.Clone(observation.Attributes)
				observation.Resource["organization.component"] = value
				observation.Attributes["organization.component"] = value
			}
			checks := Plan(file, inventory, bindings).Checks
			for _, check := range checks {
				if status, reason := Evaluate(check, capture); status != "PASS" {
					t.Fatalf("%s: %s %s", check.Rule.ID, status, reason)
				}
			}
			for index, observation := range capture.Observations {
				for _, location := range []string{"resource", "attributes"} {
					attributes := observation.Attributes
					if location == "resource" {
						attributes = observation.Resource
					}
					delete(attributes, "organization.component")
					for _, check := range checks {
						kind := check.Rule.Check["type"].(string)
						signal := map[string]string{"span.required": "traces", "metric.required": "metrics", "log.required": "logs"}[kind]
						want := "PASS"
						if (location == "resource" && kind == "resource.attributes") || (location == "attributes" && signal == observation.Signal) {
							want = "FAIL"
						}
						if status, reason := Evaluate(check, capture); status != want {
							t.Fatalf("observation %d %s, %s: got %s (%s), want %s", index, location, check.Rule.ID, status, reason, want)
						}
					}
					attributes["organization.component"] = value
				}
			}
		})
	}
}

func TestResourceChecksDoNotRequireRequestTraceCorrelation(t *testing.T) {
	file, inventory, bindings, capture := verificationFixture(t)
	capture.Observations[2].TraceID = ""
	capture.Observations[2].SpanID = ""
	for _, check := range Plan(file, inventory, bindings).Checks {
		if check.Rule.ID == "RESOURCE-IDENTITY" {
			if status, reason := Evaluate(check, capture); status != "PASS" {
				t.Fatalf("valid resource attributes on an uncorrelated log: %s %s", status, reason)
			}
		}
		if check.Rule.ID == "HTTP-ERROR-LOG" {
			if status, reason := Evaluate(check, capture); status != "FAIL" {
				t.Fatalf("required log correlation was relaxed: %s %s", status, reason)
			}
		}
	}
}

func TestResourceChecksInspectEveryFreshResourceInIsolatedCapture(t *testing.T) {
	for _, scenario := range []struct {
		name, service, status string
		time                  uint64
	}{
		{"valid helper", "orders-helper", "PASS", 204},
		{"unconfigured helper", "unknown_service:helper", "FAIL", 204},
		{"stale helper outside request window", "unknown_service:helper", "PASS", 199},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			file, inventory, bindings, capture := verificationFixture(t)
			helper := capture.Observations[0]
			helper.Resource = map[string]any{"service.name": scenario.service, "deployment.environment.name": "test"}
			helper.TraceID = strings.Repeat("e", 32)
			helper.Time = scenario.time
			capture.Observations = append(capture.Observations, helper)
			check := Plan(file, inventory, bindings).Checks[0]
			if status, reason := Evaluate(check, capture); status != scenario.status {
				t.Fatalf("helper resource: %s %s", status, reason)
			}
		})
	}
}

func TestEntrySpanAmbiguityOnlyBlocksChecksThatNeedEntryCorrelation(t *testing.T) {
	file, inventory, bindings, capture := verificationFixture(t)
	sibling := capture.Observations[0]
	sibling.Name = "parallel.internal"
	sibling.Kind = "INTERNAL"
	sibling.SpanID = strings.Repeat("d", 16)
	capture.Observations = append(capture.Observations, sibling)
	for _, check := range Plan(file, inventory, bindings).Checks {
		want := "PASS"
		if check.Rule.ID == "HTTP-SPAN" || check.Rule.ID == "HTTP-ERROR-LOG" {
			want = "BLOCKED"
		}
		if status, reason := Evaluate(check, capture); status != want {
			t.Fatalf("%s: %s %s", check.Rule.ID, status, reason)
		}
	}
}

func TestLogCorrelationIsRequiredOnlyWhenDeclared(t *testing.T) {
	file, inventory, bindings, capture := verificationFixture(t)
	delete(file.Rules[3].Check, "traceContext")
	capture.Observations[2].TraceID = ""
	capture.Observations[2].SpanID = ""
	capture.Observations = capture.Observations[1:]
	check := Plan(file, inventory, bindings).Checks[3]
	if status, reason := Evaluate(check, capture); status != "PASS" {
		t.Fatalf("uncorrelated log with no correlation requirement: %s %s", status, reason)
	}
	file.Rules[3].Check["traceContext"] = "entry_span"
	check = Plan(file, inventory, bindings).Checks[3]
	if status, reason := Evaluate(check, capture); status != "FAIL" {
		t.Fatalf("missing required entry correlation passed: %s %s", status, reason)
	}
}

func TestNamedSpanDoesNotRequireAnAdditionalEntrySpan(t *testing.T) {
	file, inventory, bindings, capture := verificationFixture(t)
	file.Rules[1].Check["select"] = map[string]any{"name": "custom.operation"}
	file.Rules[1].Check["kind"] = "INTERNAL"
	capture.Observations[0].Name = "custom.operation"
	capture.Observations[0].Kind = "INTERNAL"
	capture.Observations[0].Attributes = nil
	check := Plan(file, inventory, bindings).Checks[1]
	if status, reason := Evaluate(check, capture); status != "PASS" {
		t.Fatalf("named span with the injected trace: %s %s", status, reason)
	}
	capture.Observations[0].TraceID = strings.Repeat("d", 32)
	if status, reason := Evaluate(check, capture); status != "FAIL" {
		t.Fatalf("span in another trace passed: %s %s", status, reason)
	}
}

func TestCheckSemanticsUseDeclaredFieldsAcrossApplications(t *testing.T) {
	for index, method := range []string{"POST", "PATCH", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			file, inventory, bindings, capture := verificationFixture(t)
			service := fmt.Sprintf("application-%d", index)
			path := fmt.Sprintf("/v%d/widgets/{key}", index+1)
			for i := range file.Rules {
				file.Rules[i].ID = fmt.Sprintf("CUSTOM-%d-%d", index, i)
			}
			file.Rules[0].Check["attributes"] = map[string]any{"organization.owner": map[string]any{"type": "string", "nonEmpty": true}}
			file.Rules[2].Check["name"] = fmt.Sprintf("organization.%d.latency", index)
			file.Rules[3].Check["eventName"] = fmt.Sprintf("organization.%d.failure", index)
			inventory.Applications[0].Service = service
			inventory.Routes[0].Service = service
			inventory.Routes[0].Method = method
			inventory.Routes[0].Route = path
			for i := range capture.Observations {
				row := &capture.Observations[i]
				row.Resource = map[string]any{"service.name": service, "organization.owner": "platform"}
				row.Attributes = map[string]any{"http.request.method": method, "http.route": path}
				if row.Signal == "metrics" {
					row.Name = file.Rules[2].Check["name"].(string)
				}
				if row.Signal == "logs" {
					row.Name = file.Rules[3].Check["eventName"].(string)
				}
			}
			for _, check := range Plan(file, inventory, bindings).Checks {
				if status, reason := Evaluate(check, capture); status != "PASS" {
					t.Fatalf("renamed check %s: %s %s", check.Rule.ID, status, reason)
				}
			}
			helper := capture.Observations[0]
			helper.Resource = map[string]any{"service.name": service + "-helper", "organization.owner": ""}
			helper.TraceID = strings.Repeat("f", 32)
			capture.Observations = append(capture.Observations, helper)
			if status, reason := Evaluate(Plan(file, inventory, bindings).Checks[0], capture); status != "FAIL" || !strings.Contains(reason, "organization.owner") {
				t.Fatalf("custom attribute on helper resource: %s %s", status, reason)
			}
		})
	}
}

func TestVerificationKeepsCurrentFailuresVisibleAlongsideBlockers(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	for _, failureFirst := range []bool{true, false} {
		report := Plan(file, inventory, bindings)
		failed, blocked := &report.Checks[0], &report.Checks[1]
		if !failureFirst {
			failed, blocked = blocked, failed
		}
		failed.Attempts = []Attempt{{Status: "FAIL", Bindings: bindings, Reason: "Required telemetry was missing"}}
		blocked.Blocked = "Test inputs are missing"
		blocked.Attempts = []Attempt{{Status: "FAIL", Bindings: bindings, Reason: "Prior result for a removed target"}}
		report.Guidance = []GuidanceAssessment{{ID: "R1", Status: "not_assessed"}}
		report.Finish(bindings)
		if report.Status != "FAIL" || report.ChecksStatus != "FAIL" || report.GuidanceStatus != "not_assessed" {
			t.Fatalf("known failure was obscured: %+v", report)
		}
		summary := CheckRuntimeCI(context.Background(), t.TempDir(), bindings.Commit, file, &report).Runtime
		if summary.Status != "FAIL" {
			t.Fatalf("CI lost the confirmed failure: %+v", summary)
		}
		found := map[string]bool{}
		for _, row := range summary.Checks {
			found[row.Status+":"+row.Reason] = true
		}
		if !found["FAIL:Required telemetry was missing"] || !found["BLOCKED:Test inputs are missing"] || found["FAIL:Prior result for a removed target"] {
			t.Fatalf("missing blocker or incorrect history: %+v", summary.Checks)
		}
		report.Finish(Bindings{})
		if report.Status != "BLOCKED" {
			t.Fatalf("stale failure became current: %s", report.Status)
		}
		for _, saved := range []string{"", "UNKNOWN"} {
			failed.Attempts[0].Status = saved
			report.Finish(bindings)
			summary := CheckRuntimeCI(context.Background(), t.TempDir(), bindings.Commit, file, &report).Runtime
			if report.Status != "BLOCKED" || summary.Status != "BLOCKED" {
				t.Fatalf("unrecognized attempt status %q counted as a known failure", saved)
			}
		}
	}
}

func TestEveryBindingInvalidatesFinalPass(t *testing.T) {
	file, i, b, _ := verificationFixture(t)
	plan := Plan(file, i, b)
	for n := range plan.Checks {
		plan.Checks[n].Attempts = []Attempt{{Status: "PASS", Bindings: b, At: time.Now()}}
	}
	plan.Finish(b)
	if plan.Status != "PASS" {
		t.Fatal(plan.Status)
	}
	for _, mutate := range []func(*Bindings){func(b *Bindings) { b.Rules = "other" }, func(b *Bindings) { b.Code = "other" }, func(b *Bindings) { b.Audit = "other" }, func(b *Bindings) { b.TestInputs = "other" }, func(b *Bindings) { b.Configuration = "other" }, func(b *Bindings) { b.Verifier = "other" }, func(b *Bindings) { b.Commit = "other" }} {
		current := b
		mutate(&current)
		plan.Finish(current)
		if plan.Status != "BLOCKED" {
			t.Fatalf("stale pass accepted: %+v", current)
		}
	}
	plan.Checks[0].Attempts = nil
	plan.Finish(b)
	if plan.Status != "BLOCKED" {
		t.Fatal("missing check passed")
	}
}

func TestCapturedScalarTypesAreUsedForEveryAssertionLocation(t *testing.T) {
	for _, location := range []string{"resource", "attribute", "body"} {
		for _, test := range []struct {
			name, rawType, want string
			value               any
		}{
			{"integer", "Int", "PASS", int64(200)},
			{"integral double", "Double", "FAIL", float64(200)},
			{"large integer", "Int", "PASS", int64(9007199254740993)},
		} {
			t.Run(location+"/"+test.name, func(t *testing.T) {
				file, inventory, bindings, capture := verificationFixture(t)
				check := Plan(file, inventory, bindings).Checks[0]
				assertion := map[string]any{"type": "integer"}
				row := &capture.Observations[0]
				switch location {
				case "resource":
					check.Rule.Check = map[string]any{"type": "resource.attributes", "signals": []any{"traces"}, "attributes": map[string]any{"organization.value": assertion}}
					row.Resource["organization.value"] = test.value
					row.ResourceTypes = map[string]any{"organization.value": test.rawType}
				case "attribute":
					check.Rule.Check = map[string]any{"type": "span.required", "select": map[string]any{"role": "entry"}, "attributes": map[string]any{"organization.value": assertion}}
					row.Attributes["organization.value"] = test.value
					row.AttributeTypes = map[string]any{"organization.value": test.rawType}
				case "body":
					check.Rule.Check = map[string]any{"type": "log.required", "eventName": "request.failed", "body": assertion}
					capture.Observations[2].Body = test.value
					capture.Observations[2].BodyType = test.rawType
				}
				if status, reason := Evaluate(check, capture); status != test.want {
					t.Fatalf("%s: %s; want %s", status, reason, test.want)
				}
			})
		}
	}
}

func TestIntegerAssertionsPreserveValuePrecision(t *testing.T) {
	for _, assertion := range []map[string]any{
		{"type": "integer", "equals": float64(9007199254740992)},
		{"type": "number", "in": []any{float64(9007199254740992)}},
	} {
		if matchesTyped(assertion, int64(9007199254740993), "Int") {
			t.Fatal("rounding made different integer values equal")
		}
		if !matchesTyped(assertion, int64(9007199254740992), "Int") {
			t.Fatal("matching integer was rejected")
		}
	}
}

func TestFinishKeepsBlockedPlanUnfinished(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	inventory.Complete = false
	report := Plan(file, inventory, bindings)
	for i := range report.Checks {
		report.Checks[i].Attempts = []Attempt{{Status: "PASS", Bindings: bindings}}
	}
	report.Finish(bindings)
	if report.Status != "BLOCKED" {
		t.Fatal("a prior attempt overrode a blocked current plan", report)
	}
}
