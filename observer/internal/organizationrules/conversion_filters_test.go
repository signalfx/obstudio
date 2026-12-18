package organizationrules

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConversionKeepsConfirmedRouteFilters(t *testing.T) {
	const source = "Record request.duration for POST requests, for routes `/orders/{id}` and `/ready`, except `/ready`."
	unit := conversionUnits(source)[0]
	conditions := []conversionEvidence{
		{Unit: unit.ID, Quote: "for POST requests"},
		{Unit: unit.ID, Quote: "for routes `/orders/{id}` and `/ready`"},
		{Unit: unit.ID, Quote: "except `/ready`"},
	}
	for _, example := range []struct {
		name             string
		include, exclude []string
		wantCheck        bool
	}{
		{"retains selected methods and exclusions", []string{"/orders/{id}", "/ready"}, []string{"/ready"}, true},
		{"rejects a reversed exclusion", []string{"/ready"}, []string{"/orders/{id}"}, false},
		{"rejects an omitted exclusion", []string{"/orders/{id}", "/ready"}, nil, false},
	} {
		t.Run(example.name, func(t *testing.T) {
			items := []conversionUnitDraft{{Unit: unit.ID, Outcome: "mapped", Reason: "Organization rule",
				Checks: []conversionCheckDraft{{AppliesTo: "all_http_routes", Cases: []string{"success"},
					RouteFilter: &RouteFilter{Methods: []string{"POST"}, Include: example.include, Exclude: example.exclude},
					Check:       map[string]any{"type": "metric.required", "name": "request.duration"},
				}},
			}}
			raw, err := json.Marshal(conversionDraft{Units: &items})
			if err != nil {
				t.Fatal(err)
			}
			draft, err := decodeConversionDraft(raw, []SourceUnit{unit}, nil)
			if err != nil {
				t.Fatal(err)
			}
			result := Conversion{Units: []SourceUnit{unit}, Requirements: draft.Outcomes}
			qualifications := conversionQualifications{unit.ID: {{ID: "G-ROUTES", Quote: source, Conditions: conditions}}}
			rules, guidance, _ := prepareConversionActions(&result, draft.Rules, draft.Guidance, qualifications)
			if example.wantCheck {
				if len(rules) != 1 || len(guidance) != 0 || !strings.Contains(string(rules[0]), "matching the rule filter") {
					t.Fatalf("lost a confirmed filter: %s %+v", rules, guidance)
				}
			} else if len(rules) != 0 || len(guidance) != 1 || guidance[0].Text != source {
				t.Fatalf("an unconfirmed filter must stay as guidance: %s %+v", rules, guidance)
			}
		})
	}
}

func TestConversionRejectsIncompleteOrOverlappingRouteClauses(t *testing.T) {
	for _, example := range []struct {
		name, source string
		quotes       []string
		filter       RouteFilter
		accepted     bool
	}{
		{"optional route with exclusion", "Record duration for routes /orders and /ready, except /ready, if those routes exist.", []string{"for routes /orders and /ready", "except /ready", "if those routes exist"}, RouteFilter{Include: []string{"/orders", "/ready"}, Exclude: []string{"/ready"}, WhenPresent: true}, true},
		{"optional route", "Record duration for routes `/orders`, if those routes exist.", []string{"for routes `/orders`", "if those routes exist"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, true},
		{"optional without quoted method evidence", "Record duration for \"POST\" requests, for routes /orders, if the route exists.", []string{"for routes /orders", "if the route exists"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, false},
		{"optional without smart-quoted method evidence", "Record duration for “POST” requests, for routes /orders, if the route exists.", []string{"for routes /orders", "if the route exists"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, false},
		{"optional without inline-code method evidence", "Record duration for `POST` requests, for routes /orders, if the route exists.", []string{"for routes /orders", "if the route exists"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, false},
		{"optional with inline-code method evidence", "Record duration for `POST` requests, for routes /orders, if the route exists.", []string{"for `POST` requests", "for routes /orders", "if the route exists"}, RouteFilter{Methods: []string{"POST"}, Include: []string{"/orders"}, WhenPresent: true}, true},
		{"optional without method evidence", "Record duration for POST requests, for routes /orders, if the route exists.", []string{"for routes /orders", "if the route exists"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, false},
		{"optional with method evidence", "Record duration for POST requests, for routes /orders, if the route exists.", []string{"for POST requests", "for routes /orders", "if the route exists"}, RouteFilter{Methods: []string{"POST"}, Include: []string{"/orders"}, WhenPresent: true}, true},
		{"optional without named route evidence", "Record duration for routes /orders, if the route exists.", []string{"if the route exists"}, RouteFilter{WhenPresent: true}, false},
		{"invented optional route", "Record duration for routes `/orders`.", []string{"for routes `/orders`"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, false},
		{"discarded optional route", "Record duration for routes `/orders`, if those routes exist.", []string{"for routes `/orders`", "if those routes exist"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"exact template with comma", "Record duration for routes `/reports/a,/b`.", []string{"for routes `/reports/a,/b`"}, RouteFilter{Include: []string{"/reports/a,/b"}}, true},
		{"part of a template", "Record duration for routes /orders/current.", []string{"for routes /orders"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"part of a list", "Record duration for routes `/orders` and `/ready`.", []string{"for routes `/orders`"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"part of a comma-separated list", "Record duration for routes `/orders`, `/ready`.", []string{"for routes `/orders`"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"split comma inside a template", "Record duration for routes `/reports/a,/b`.", []string{"for routes `/reports/a,/b`"}, RouteFilter{Include: []string{"/reports/a", "/b"}}, false},
		{"paired scopes", "Record duration for GET requests, for routes `/orders`; for POST requests, for routes `/payments`.", []string{"for GET requests", "for routes `/orders`", "for POST requests", "for routes `/payments`"}, RouteFilter{Methods: []string{"GET", "POST"}, Include: []string{"/orders", "/payments"}}, false},
		{"later restriction", "Record duration for GET and POST requests, only for POST requests.", []string{"for GET and POST requests", "only for POST requests"}, RouteFilter{Methods: []string{"GET", "POST"}}, false},
		{"missing adjacent exclusion", "Record duration for routes `/orders` and `/ready`, except `/ready`.", []string{"for routes `/orders` and `/ready`"}, RouteFilter{Include: []string{"/orders", "/ready"}}, false},
		{"comma before another route", "Record duration for routes /orders, or /ready.", []string{"for routes /orders"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"additional route after comma", "Record duration for routes `/orders/{id}`, and also `/ready`.", []string{"for routes `/orders/{id}`"}, RouteFilter{Include: []string{"/orders/{id}"}}, false},
		{"unquoted comma inside a template", "Record duration for routes /ready,/orders.", []string{"for routes /ready,/orders"}, RouteFilter{Include: []string{"/ready,/orders"}}, false},
		{"method exclusion clipped to inclusion", "Record duration, never for HEAD requests.", []string{"for HEAD requests"}, RouteFilter{Methods: []string{"HEAD"}}, false},
		{"method exception clipped to inclusion", "Record duration for requests other than GET requests.", []string{"GET requests"}, RouteFilter{Methods: []string{"GET"}}, false},
		{"negative requirement clipped to inclusion", "This rule does not apply for GET requests.", []string{"for GET requests"}, RouteFilter{Methods: []string{"GET"}}, false},
		{"exclusion reinterpreted as inclusion", "Record duration except for routes `/orders`.", []string{"for routes `/orders`"}, RouteFilter{Include: []string{"/orders"}}, false},
	} {
		t.Run(example.name, func(t *testing.T) {
			unit := SourceUnit{ID: "U", Text: example.source}
			action := conversionAction{Quote: example.source}
			for _, quote := range example.quotes {
				action.Conditions = append(action.Conditions, conversionEvidence{Unit: unit.ID, Quote: quote})
			}
			rule := Rule{AppliesTo: "all_http_routes", RouteFilter: &example.filter}
			if actual := conversionConditionsCoveredByRule(rule, action, unit); actual != example.accepted {
				t.Fatalf("filter proof = %v, want %v", actual, example.accepted)
			}
		})
	}
}

func TestConversionRouteConditionsBelongToTheirAction(t *testing.T) {
	for _, test := range []struct {
		source, action string
		conditions     []string
		filter         RouteFilter
		want           bool
	}{
		{"Do not emit http.server.request.duration for GET requests.", "Do not emit http.server.request.duration", []string{"for GET requests"}, RouteFilter{Methods: []string{"GET"}}, false},
		{"Emit http.server.request.duration for GET requests.", "Emit http.server.request.duration", []string{"for GET requests"}, RouteFilter{Methods: []string{"GET"}}, true},
		{"Record request.duration for routes /orders. Emit health.duration for routes /health, if the route exists.", "Record request.duration", []string{"for routes /orders", "if the route exists"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, false},
		{"Record request.duration for routes /orders, if the route exists. Emit health.duration.", "Record request.duration", []string{"for routes /orders", "if the route exists"}, RouteFilter{Include: []string{"/orders"}, WhenPresent: true}, true},
	} {
		t.Run(test.source, func(t *testing.T) {
			unit := SourceUnit{ID: "U", Text: test.source}
			action := conversionAction{Quote: test.action}
			for _, condition := range test.conditions {
				action.Conditions = append(action.Conditions, conversionEvidence{Unit: unit.ID, Quote: condition})
			}
			rule := Rule{AppliesTo: "all_http_routes", RouteFilter: &test.filter}
			if got := conversionConditionsCoveredByRule(rule, action, unit); got != test.want {
				t.Fatalf("condition proof=%t want %t", got, test.want)
			}
		})
	}
}

func TestConversionDoesNotBorrowOptionalScopeAcrossActionsInOneSentence(t *testing.T) {
	unit := SourceUnit{ID: "U", Text: "Record request.duration for routes /orders and emit health.duration for routes /health, if the route exists."}
	order := conversionAction{Quote: "Record request.duration", Conditions: []conversionEvidence{
		{Unit: "U", Quote: "for routes /health"},
		{Unit: "U", Quote: "if the route exists"},
	}}
	health := conversionAction{Quote: "emit health.duration"}
	rule := Rule{AppliesTo: "all_http_routes", RouteFilter: &RouteFilter{Include: []string{"/health"}, WhenPresent: true}}
	if conversionConditionsCoveredByRule(rule, order, unit, order, health) {
		t.Fatal("the first obligation borrowed the second obligation's optional route")
	}
}
