package organizationrules

import (
	"regexp"
	"slices"
	"strings"
)

var conversionMethodClause = regexp.MustCompile(`^(?:(?i:only for|only on|for|on|only) )?([A-Z][A-Z0-9!#$%&'*+.^_|` + "`" + `~-]*(?:(?:, ?| and )[A-Z][A-Z0-9!#$%&'*+.^_|` + "`" + `~-]*)*)(?: (?i:HTTP))? (?i:methods?|requests?|routes?)$`)

func routeFilterLiteralsPresent(filter *RouteFilter, source string) bool {
	for _, values := range [][]string{filter.Methods, filter.Include, filter.Exclude} {
		for _, value := range values {
			if !conversionLiteralPresent(source, value) {
				return false
			}
		}
	}
	return true
}

// Only independent, complete route clauses establish a typed filter. More
// complex conditions stay in the original written requirement.
func readRouteFilterCondition(filter *RouteFilter, quote string) bool {
	quote = strings.TrimSuffix(strings.TrimSuffix(strings.Join(strings.Fields(quote), " "), "."), ":")
	methodQuote := strings.ReplaceAll(quote, "`", "")
	if method := conversionMethodClause.FindStringSubmatch(methodQuote); len(method) > 0 {
		values := strings.Fields(strings.NewReplacer(",", " ", " and ", " ").Replace(method[1]))
		return recordFilterValues(&filter.Methods, values)
	}
	lower := strings.ToLower(quote)
	for _, group := range []struct {
		prefixes []string
		values   *[]string
	}{
		{[]string{"except for routes ", "except routes ", "excluding routes ", "except for ", "excluding ", "except "}, &filter.Exclude},
		{[]string{"only for routes ", "only on routes ", "for routes ", "on routes ", "include routes "}, &filter.Include},
	} {
		for _, prefix := range group.prefixes {
			if !strings.HasPrefix(lower, prefix) {
				continue
			}
			var values []string
			for _, token := range strings.Fields(quote[len(prefix):]) {
				if token == "and" {
					continue
				}
				// A comma within an exact template is part of that template.
				value := strings.Trim(strings.TrimSuffix(token, ","), "`'\"")
				if !strings.HasPrefix(value, "/") && value != "*" {
					return false
				}
				values = append(values, value)
			}
			return len(values) != 0 && recordFilterValues(group.values, values)
		}
	}
	return false
}

func recordFilterValues(target *[]string, values []string) bool {
	// Separate scoped clauses can be paired or further restrict earlier clauses.
	// Only a single independently stated list per field can establish a filter.
	if len(*target) != 0 {
		return equalFilterValues(*target, values)
	}
	*target = values
	return true
}

func completeRouteFilterClause(source, quote string) bool {
	if quote == "" {
		return false
	}
	for before, after, found := strings.Cut(source, quote); found; before, after, found = strings.Cut(after, quote) {
		if words := strings.Fields(before); len(words) != 0 {
			switch strings.ToLower(words[len(words)-1]) {
			case "except", "excluding", "only", "not":
				continue
			case "for", "on":
				if len(words) > 1 {
					switch strings.ToLower(words[len(words)-2]) {
					case "except", "only", "not":
						continue
					}
				}
			}
		}
		if after == "" || strings.HasPrefix(after, "\n\n") {
			return true
		}
		if after[0] == '.' || after[0] == ':' || after[0] == ';' {
			if len(after) == 1 || strings.ContainsRune(" \t\r\n", rune(after[1])) {
				return true
			}
		}
		if after[0] == ',' && (len(after) == 1 || strings.ContainsRune(" \t\r\n", rune(after[1]))) {
			rest := strings.TrimSpace(after[1:])
			if rest == "" {
				return true
			}
			// Scope must cite all list members, and not stop before a
			// continuation of the same route or method list.
			rest = strings.TrimPrefix(rest, "and ")
			if rest != "" && strings.ContainsRune("abcdefghijklmnopqrstuvwxyz", rune(rest[0])) {
				return true
			}
		}
	}
	return false
}

func equalFilterValues(left, right []string) bool {
	return len(left) == len(right) && !slices.ContainsFunc(left, func(value string) bool {
		return !slices.Contains(right, value)
	})
}

func equalRouteFilters(a, b *RouteFilter) bool {
	if a == nil || b == nil {
		return a == b
	}
	return equalFilterValues(a.Methods, b.Methods) && equalFilterValues(a.Include, b.Include) && equalFilterValues(a.Exclude, b.Exclude)
}
