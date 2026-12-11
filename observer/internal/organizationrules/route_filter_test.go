package organizationrules

import (
	"slices"
	"strings"
	"testing"
)

const filteredRule = `apiVersion: obstudio.rules/v1alpha5
rules:
  - id: R1
    description: Record POST duration on order routes.
    appliesTo: all_http_routes
    cases: [conflict_response]
    routeFilter:
      methods: [POST]
      include: ["/orders/{id}", "/ready"]
      exclude: ["/ready"]
    check:
      type: metric.required
      name: http.server.request.duration
`

func TestRouteFilterRulesDecodeWithAndWithoutLegacyScope(t *testing.T) {
	for _, source := range []string{filteredRule, "scope: organization\n" + filteredRule} {
		if _, err := Validate([]byte(source)); err != nil {
			t.Fatal(err)
		}
	}
	for _, replacement := range [][2]string{
		{"all_http_routes", "all_applications"},
		{"[POST]", "[post]"},
		{"[POST]", "[]"},
		{"/orders/{id}", "orders/{id}"},
		{"exclude:", "unknown:"},
		{"v1alpha5", "v1alpha4"},
	} {
		if _, err := Validate([]byte(strings.Replace(filteredRule, replacement[0], replacement[1], 1))); err == nil {
			t.Fatalf("invalid route filter accepted after replacing %q", replacement[0])
		}
	}
	if _, err := Validate([]byte("scope: project\n" + filteredRule)); err == nil {
		t.Fatal("accepted a different legacy scope")
	}
}

func TestFilteredRulePlansOnlyMatchingAuditRoutes(t *testing.T) {
	file, err := Validate([]byte(filteredRule))
	if err != nil {
		t.Fatal(err)
	}
	_, inventory, bindings, _ := verificationFixture(t)
	inventory.Routes = nil
	for _, sample := range []struct{ id, method, template string }{
		{"get", "GET", "/orders/{id}"},
		{"post", "POST", "/orders/{id}"},
		{"unlisted", "POST", "/orders/42"},
		{"excluded", "POST", "/ready"},
	} {
		inventory.Routes = append(inventory.Routes, Target{ID: sample.id, Service: "orders", ServiceID: "app",
			Method: sample.method, Route: sample.template, Code: []string{"main.go:10"}})
	}
	for _, plan := range []Verification{PlanSourceAudit(file, inventory, bindings), Plan(file, inventory, bindings)} {
		if len(plan.Checks) != 1 || plan.Checks[0].Target.ID != "post" || plan.Checks[0].Case != "conflict_response" || plan.Checks[0].Blocked != "" {
			t.Fatalf("expected one POST check: %+v", plan.Checks)
		}
	}
	inventory.Routes = inventory.Routes[:1]
	plan := Plan(file, inventory, bindings)
	if len(plan.Checks) != 1 || !strings.Contains(plan.Checks[0].Blocked, "route filter matches no") {
		t.Fatalf("unmatched rule must not disappear from the report: %+v", plan.Checks)
	}
}

func TestRouteFiltersLimitAssertionConflictsToOverlappingRoutes(t *testing.T) {
	rule := func(id, candidate string, f *RouteFilter) Rule {
		return Rule{ID: id, AppliesTo: "all_http_routes", Cases: []string{"success"}, RouteFilter: f,
			Check: map[string]any{"type": "metric.required", "name": "duration", "attributes": map[string]any{
				"deployment.region": map[string]any{"type": "string", "equals": candidate},
			}}}
	}
	first := rule("R1", "east", &RouteFilter{Methods: []string{"GET"}, Include: []string{"/orders"}})
	for _, test := range []struct {
		name      string
		filter    *RouteFilter
		conflicts bool
	}{
		{"same route", &RouteFilter{Methods: []string{"GET"}, Include: []string{"/orders"}}, true},
		{"different method", &RouteFilter{Methods: []string{"POST"}, Include: []string{"/orders"}}, false},
		{"different template", &RouteFilter{Include: []string{"/health"}}, false},
		{"excluded template", &RouteFilter{Exclude: []string{"/orders"}}, false},
		{"whole inventory", nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateSemantics(&File{APIVersion: CurrentAPIVersion, Rules: []Rule{first, rule("R2", "west", test.filter)}})
			if (err != nil) != test.conflicts {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}

func TestWhenPresentRequiresCompleteCurrentRouteInventory(t *testing.T) {
	_, inventory, bindings, _ := verificationFixture(t)
	match := Target{ID: "post-order", Service: inventory.Applications[0].Service, ServiceID: inventory.Applications[0].ID,
		Method: "POST", Route: "/orders/{id}", Code: []string{"main.go:10"}}
	nonmatch := match
	nonmatch.ID, nonmatch.Method = "get-order", "GET"
	source := strings.Replace(filteredRule, "    routeFilter:\n", "    routeFilter:\n      whenPresent: true\n", 1)
	wildcard := match
	wildcard.ID, wildcard.Method = "wildcard", "*"
	unrelatedWildcard := wildcard
	unrelatedWildcard.Route = "/unrelated"
	invalidTemplate := match
	invalidTemplate.Route = "orders/{id}"
	regexpTemplate := match
	regexpTemplate.Route = "/people/{name:[A-Za-z ]+}"
	for _, test := range []struct {
		name, codeHash string
		routes         []Target
		complete       bool
		rules          string
		checks         int
		skip, blocked  bool
	}{
		{name: "matching route", routes: []Target{nonmatch, match}, complete: true, rules: source, checks: 1},
		{name: "another method only", routes: []Target{nonmatch}, complete: true, rules: source, skip: true},
		{name: "no HTTP routes", routes: []Target{}, complete: true, rules: source, skip: true},
		{name: "unrelated framework regex with space", routes: []Target{regexpTemplate}, complete: true, rules: source, skip: true},
		{name: "invalid route template", routes: []Target{invalidTemplate}, complete: true, rules: source, checks: 1, blocked: true},
		{name: "unresolved scope alongside a known match", routes: []Target{match, wildcard}, complete: true, rules: source, checks: 2, blocked: true},
		{name: "ambiguous method outside the selected template", routes: []Target{match, unrelatedWildcard}, complete: true, rules: source, checks: 1},
		{name: "ambiguous method", routes: []Target{wildcard}, complete: true, rules: source, checks: 1, blocked: true},
		{name: "missing route list", complete: true, rules: source, checks: 1, blocked: true},
		{name: "incomplete scan", routes: []Target{nonmatch}, rules: source, checks: 1, blocked: true},
		{name: "stale audit", codeHash: "earlier code", routes: []Target{}, complete: true, rules: source, checks: 1, blocked: true},
		{name: "required match by default", routes: []Target{nonmatch}, complete: true, rules: filteredRule, checks: 1, blocked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			file, err := Validate([]byte(test.rules))
			if err != nil {
				t.Fatal(err)
			}
			audited := inventory
			audited.Routes, audited.Complete = test.routes, test.complete
			if test.codeHash != "" {
				audited.CodeHash = test.codeHash
			}
			for _, plan := range []Verification{PlanSourceAudit(file, audited, bindings), Plan(file, audited, bindings)} {
				if len(plan.Checks) != test.checks || (len(plan.NotApplicableRules) == 1) != test.skip {
					t.Fatalf("checks=%+v not applicable=%v", plan.Checks, plan.NotApplicableRules)
				}
				if slices.ContainsFunc(plan.Checks, func(check RequiredCheck) bool { return check.Blocked != "" }) != test.blocked {
					t.Fatalf("unexpected check results: %+v", plan.Checks)
				}
				if test.checks == 2 {
					if plan.Checks[0].Target.ID != match.ID || plan.Checks[0].Blocked != "" || plan.Checks[1].Blocked == "" {
						t.Fatalf("unresolved target hid the known match: %+v", plan.Checks)
					}
					plan.Checks[0].Attempts = []Attempt{{Bindings: bindings, Status: "FAIL"}}
					plan.Finish(bindings)
					if plan.Status != "FAIL" {
						t.Fatalf("unresolved target hid the known failure: %+v", plan)
					}
				}
				if test.skip {
					plan.Finish(bindings)
					if plan.Status != "PASS" || plan.NotApplicableRules[0] != "R1" {
						t.Fatalf("no applicable rule should leave no pending checks: %+v", plan)
					}
					changed := bindings
					changed.Code = "changed"
					plan.Finish(changed)
					if plan.Status != "BLOCKED" {
						t.Fatalf("stale inventory must not prove absence: %+v", plan)
					}
				}
			}
		})
	}
}
