package organizationrules

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var conversionMethodClause = regexp.MustCompile(`^(?:(?i:only for|only on|for|on|only) )?([A-Z][A-Z0-9!#$%&'*+.^_|` + "`" + `~-]*(?:(?:, ?| and )[A-Z][A-Z0-9!#$%&'*+.^_|` + "`" + `~-]*)*)(?: (?i:HTTP))? (?i:methods?|requests?|routes?)$`)

var conversionWhenPresentClause = regexp.MustCompile(`(?i)^(?:if|when) (?:(?:the|these|those|matching) )?(?:routes?|endpoints?) (?:exists?|is present|are present)$`)
var conversionNegatedFilterContext = regexp.MustCompile(`(?i)(?:\b(?:except|excluding|not|never|unless|without|other\s+than|rather\s+than)\b.*|\bonly(?:\s+(?:for|on))?)\s*$`)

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
	if conversionWhenPresentClause.MatchString(quote) {
		filter.WhenPresent = true
		return true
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
				literal := strings.TrimSuffix(token, ",")
				value := strings.Trim(literal, "`'\"")
				if strings.ContainsRune(value, ',') && (literal == value || literal[0] != literal[len(literal)-1]) {
					return false
				}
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

// Optionality can weaken enforcement. Leave the rule as guidance when an
// explicit method, route, or exception remains outside its cited conditions.
var uncitedRouteQualifier = regexp.MustCompile(`(?i:\b(?:for|on|include|except(?: for)?|excluding) (?:routes?|endpoints?)\b|\b(?:except|excluding) [/'"]|\b(?:if|when) (?:(?:the|these|those|matching) )?(?:routes?|endpoints?)\b)|(?i:\b(?:for|on|only) )[A-Z][A-Z0-9_-]*\b`)

func optionalRouteScopeFullyCited(unit SourceUnit, conditions []conversionEvidence) bool {
	remaining := unit.Text
	for _, condition := range conditions {
		if condition.Unit == unit.ID && condition.Quote != "" {
			remaining = strings.Replace(remaining, condition.Quote, " ", 1)
		}
	}
	remaining = strings.Map(func(r rune) rune {
		if r == '`' || unicode.Is(unicode.Quotation_Mark, r) {
			return -1
		}
		return r
	}, remaining)
	remaining = strings.Join(strings.Fields(remaining), " ")
	return !uncitedRouteQualifier.MatchString(remaining)
}

var conversionRouteClauseEnd = regexp.MustCompile(`[.!?;](?:\s|$)|\n\n`)

// Route conditions must govern the same action. A second action in a paragraph
// cannot supply the first one's exclusion or optionality.
func routeFilterActionClause(source, action string) string {
	start := strings.Index(source, action)
	if action == "" || start < 0 {
		return ""
	}
	end := start + len(action)
	clauseStart := 0
	for _, boundary := range conversionRouteClauseEnd.FindAllStringIndex(source, -1) {
		switch {
		case boundary[1] <= start:
			clauseStart = boundary[1]
		case boundary[0] >= end-1:
			return source[clauseStart:boundary[1]]
		default:
			return ""
		}
	}
	return source[clauseStart:]
}

func completeRouteFilterClause(unit SourceUnit, quote string, conditions []conversionEvidence) bool {
	if quote == "" {
		return false
	}
	for before, after, found := strings.Cut(unit.Text, quote); found; before, after, found = strings.Cut(after, quote) {
		context := strings.TrimSpace(before)
		if previous, separated := strings.CutSuffix(context, ","); separated && slices.ContainsFunc(conditions, func(item conversionEvidence) bool {
			return item.Unit == unit.ID && item.Quote != "" && strings.HasSuffix(strings.TrimSpace(previous), item.Quote)
		}) {
			// The previous cited qualifier is checked against its own context.
			context = ""
		}
		if conversionNegatedFilterContext.MatchString(context) {
			continue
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
			// A comma can continue a list or introduce another qualifier.
			// Each independent qualifier must have its own source evidence.
			rest = strings.TrimPrefix(rest, "and ")
			if slices.ContainsFunc(conditions, func(next conversionEvidence) bool {
				return next.Unit == unit.ID && next.Quote != "" && strings.HasPrefix(rest, next.Quote)
			}) {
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
	return a.WhenPresent == b.WhenPresent && equalFilterValues(a.Methods, b.Methods) && equalFilterValues(a.Include, b.Include) && equalFilterValues(a.Exclude, b.Exclude)
}
