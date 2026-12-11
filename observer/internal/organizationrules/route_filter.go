package organizationrules

import "slices"

// RouteFilter matches exact method tokens and audited route templates.
// Exclusions take precedence. An omitted field matches any value.
type RouteFilter struct {
	Methods     []string `json:"methods,omitempty"`
	Include     []string `json:"include,omitempty"`
	Exclude     []string `json:"exclude,omitempty"`
	WhenPresent bool     `json:"whenPresent,omitempty"`
}

func (f *RouteFilter) matches(method, route string) bool {
	return f == nil || f.matchesMethod(method) && f.matchesTemplate(route)
}

func (f *RouteFilter) matchesMethod(method string) bool {
	return len(f.Methods) == 0 || slices.Contains(f.Methods, method)
}

func (f *RouteFilter) matchesTemplate(route string) bool {
	return (len(f.Include) == 0 || slices.Contains(f.Include, route)) && !slices.Contains(f.Exclude, route)
}

func (f *RouteFilter) overlaps(other *RouteFilter) bool {
	if f == nil {
		f = &RouteFilter{}
	}
	if other == nil {
		other = &RouteFilter{}
	}
	if len(f.Methods) != 0 && len(other.Methods) != 0 &&
		!slices.ContainsFunc(f.Methods, func(method string) bool { return slices.Contains(other.Methods, method) }) {
		return false
	}
	included := f.Include
	if len(included) == 0 {
		included = other.Include
	}
	return len(included) == 0 || slices.ContainsFunc(included, func(route string) bool {
		return (len(f.Include) == 0 || slices.Contains(f.Include, route)) &&
			(len(other.Include) == 0 || slices.Contains(other.Include, route)) &&
			!slices.Contains(f.Exclude, route) && !slices.Contains(other.Exclude, route)
	})
}

type routeAssertion struct {
	filter    *RouteFilter
	assertion map[string]any
}

func (a routeAssertion) conflictsWith(previous []routeAssertion) bool {
	var overlapping []routeAssertion
	assertions := []map[string]any{a.assertion}
	for _, prior := range previous {
		if !a.filter.overlaps(prior.filter) {
			continue
		}
		if conflict(prior.assertion, a.assertion) {
			return true
		}
		overlapping = append(overlapping, prior)
		assertions = append(assertions, prior.assertion)
	}
	// A shared value across all overlapping assertions proves every subset
	// compatible. Only an unresolved multi-rule choice needs exact grouping.
	if len(overlapping) < 2 || a.assertion["present"] == true || !conflictingChoices(assertions) {
		return false
	}
	// Exact template matching divides the possible targets into named
	// methods/routes and an "other" value for each. Check each combination
	// the new assertion can affect, including overlapping multi-rule choices.
	methods, routes := map[string]bool{"": true}, map[string]bool{"": true}
	for _, entry := range append(overlapping, a) {
		if entry.filter == nil {
			continue
		}
		for _, method := range entry.filter.Methods {
			methods[method] = true
		}
		for _, route := range entry.filter.Include {
			routes[route] = true
		}
		for _, route := range entry.filter.Exclude {
			routes[route] = true
		}
	}
	if a.filter != nil && len(a.filter.Methods) != 0 {
		methods = map[string]bool{}
		for _, method := range a.filter.Methods {
			methods[method] = true
		}
	}
	if a.filter != nil && len(a.filter.Include) != 0 {
		routes = map[string]bool{}
		for _, route := range a.filter.Include {
			routes[route] = true
		}
	}
	for method := range methods {
		for route := range routes {
			if !a.filter.matches(method, route) {
				continue
			}
			active := []map[string]any{a.assertion}
			for _, prior := range overlapping {
				if prior.filter.matches(method, route) {
					active = append(active, prior.assertion)
				}
			}
			if len(active) > 1 && conflictingChoices(active) {
				return true
			}
		}
	}
	return false
}
