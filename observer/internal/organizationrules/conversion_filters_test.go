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
		{"exact template with comma", "Record duration for routes `/reports/a,/b`.", []string{"for routes `/reports/a,/b`"}, RouteFilter{Include: []string{"/reports/a,/b"}}, true},
		{"part of a template", "Record duration for routes /orders/current.", []string{"for routes /orders"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"part of a list", "Record duration for routes `/orders` and `/ready`.", []string{"for routes `/orders`"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"part of a comma-separated list", "Record duration for routes `/orders`, `/ready`.", []string{"for routes `/orders`"}, RouteFilter{Include: []string{"/orders"}}, false},
		{"split comma inside a template", "Record duration for routes `/reports/a,/b`.", []string{"for routes `/reports/a,/b`"}, RouteFilter{Include: []string{"/reports/a", "/b"}}, false},
		{"paired scopes", "Record duration for GET requests, for routes `/orders`; for POST requests, for routes `/payments`.", []string{"for GET requests", "for routes `/orders`", "for POST requests", "for routes `/payments`"}, RouteFilter{Methods: []string{"GET", "POST"}, Include: []string{"/orders", "/payments"}}, false},
		{"later restriction", "Record duration for GET and POST requests, only for POST requests.", []string{"for GET and POST requests", "only for POST requests"}, RouteFilter{Methods: []string{"GET", "POST"}}, false},
		{"exclusion reinterpreted as inclusion", "Record duration except for routes `/orders`.", []string{"for routes `/orders`"}, RouteFilter{Include: []string{"/orders"}}, false},
	} {
		t.Run(example.name, func(t *testing.T) {
			unit := SourceUnit{ID: "U", Text: example.source}
			action := conversionAction{}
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
