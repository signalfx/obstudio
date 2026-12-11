package organizationrules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

type conversionBatchOutputKey struct{}

type conversionRuleLanguage struct {
	Scopes, CheckTypes []string
	RouteFilter        json.RawMessage
}

var conversionLanguage = sync.OnceValue(func() conversionRuleLanguage {
	type checkVariant struct {
		Properties struct {
			Type struct{ Const string }
		}
	}
	type ruleProperties struct {
		AppliesTo   struct{ Enum []string }
		Check       struct{ OneOf []checkVariant }
		RouteFilter json.RawMessage
	}
	var document struct {
		Properties struct {
			Rules struct {
				Items struct{ Properties ruleProperties }
			}
		}
	}
	if err := json.Unmarshal(schemaBytes, &document); err != nil {
		panic(fmt.Errorf("read embedded rules schema: %w", err))
	}
	fields := document.Properties.Rules.Items.Properties
	schema := conversionRuleLanguage{Scopes: fields.AppliesTo.Enum, RouteFilter: fields.RouteFilter}
	for _, shape := range fields.Check.OneOf {
		schema.CheckTypes = append(schema.CheckTypes, shape.Properties.Type.Const)
	}
	return schema
})

func conversionBatchOutputSchema(units []SourceUnit) string {
	var legacy map[string]any
	_ = json.Unmarshal([]byte(claudeDraftOutputSchema), &legacy)
	item := legacy["properties"].(map[string]any)["units"].(map[string]any)["items"].(map[string]any)
	delete(item["properties"].(map[string]any), "unit")
	item["required"] = []string{"outcome", "reason"}
	language := conversionLanguage()
	item["properties"].(map[string]any)["checks"] = map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
		"appliesTo":   map[string]any{"type": "string", "enum": language.Scopes},
		"routeFilter": language.RouteFilter,
		"cases":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"check":       map[string]any{"type": "object", "properties": map[string]any{"type": map[string]any{"type": "string", "enum": language.CheckTypes}}, "required": []string{"type"}, "additionalProperties": true},
	}, "required": []string{"appliesTo", "cases", "check"}, "additionalProperties": false}}
	properties := map[string]any{}
	var required []string
	for _, unit := range units {
		properties[unit.ID] = item
		required = append(required, unit.ID)
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{"byUnit": map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}}, "required": []string{"byUnit"}, "additionalProperties": false}
	data, _ := json.Marshal(schema)
	return string(data)
}

func expandConversionKeyedUnits(draft *conversionDraft, units []SourceUnit) error {
	if draft.ByUnit == nil {
		return nil
	}
	if draft.Units != nil || len(draft.Outcomes) > 0 || len(draft.Rules) > 0 || len(draft.Guidance) > 0 || len(draft.Informational) > 0 {
		return errors.New("inconsistent_outcome")
	}
	if len(draft.ByUnit) != len(units) {
		return errors.New("incomplete_accounting")
	}
	items := make([]conversionUnitDraft, 0, len(units))
	for _, source := range units {
		item, found := draft.ByUnit[source.ID]
		if !found {
			return errors.New("incomplete_accounting")
		}
		if item.Unit != "" {
			return errors.New("inconsistent_outcome")
		}
		item.Unit = source.ID
		items = append(items, item)
	}
	draft.ByUnit = nil
	draft.Units = &items
	return nil
}

func conversionUniqueJSONKeys(output []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(output))
	var value func(int) error
	value = func(depth int) error {
		if depth > maxDocumentDepth {
			return errors.New("invalid_json")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, container := token.(json.Delim)
		if !container {
			return nil
		}
		switch delimiter {
		case '{':
			seen := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return errors.New("invalid_json")
				}
				if seen[name] {
					return &conversionValidationError{code: "incomplete_accounting", feedback: "Do not repeat JSON object keys. Return each assigned source ID exactly once in byUnit."}
				}
				seen[name] = true
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for decoder.More() {
				if err := value(depth + 1); err != nil {
					return err
				}
			}
		default:
			return errors.New("invalid_json")
		}
		_, err = decoder.Token()
		return err
	}
	return value(0)
}

type conversionUnitDraft struct {
	Unit           string                 `json:"unit,omitempty"`
	Outcome        string                 `json:"outcome"`
	Checks         []conversionCheckDraft `json:"checks,omitempty"`
	Excerpt        string                 `json:"excerpt,omitempty"`
	Uncovered      []string               `json:"uncovered,omitempty"`
	Missing        []string               `json:"missing,omitempty"`
	Unreadable     []string               `json:"unreadable,omitempty"`
	MissingSources []string               `json:"missingSources,omitempty"`
	Reason         string                 `json:"reason"`
}

type conversionCheckDraft struct {
	Description string         `json:"description,omitempty"`
	AppliesTo   string         `json:"appliesTo"`
	Cases       []string       `json:"cases"`
	Check       map[string]any `json:"check"`
	RouteFilter *RouteFilter   `json:"routeFilter,omitempty"`
}

func expandConversionUnits(draft *conversionDraft, units []SourceUnit) error {
	if draft.Units == nil {
		return nil
	}
	if len(draft.Outcomes) > 0 || len(draft.Rules) > 0 || len(draft.Guidance) > 0 {
		return errors.New("inconsistent_outcome")
	}
	draft.Rules = []json.RawMessage{}
	byID := map[string]SourceUnit{}
	for _, unit := range units {
		byID[unit.ID] = unit
	}
	seen := map[string]bool{}
	for _, item := range *draft.Units {
		u, ok := byID[item.Unit]
		if !ok {
			return errors.New("incomplete_accounting")
		}
		if seen[item.Unit] {
			return &conversionValidationError{code: "incomplete_accounting", feedback: "Source unit " + item.Unit + " appeared more than once. Return each assigned source ID exactly once."}
		}
		seen[item.Unit] = true
		if item.Excerpt != "" && item.Outcome != "untrusted_instruction" {
			return errors.New("inconsistent_outcome")
		}
		o := RequirementOutcome{Unit: item.Unit, Outcome: item.Outcome, Reason: item.Reason, Rules: []string{}, Uncovered: append([]string{}, item.Uncovered...), Missing: append([]string{}, item.Missing...), Unreadable: item.Unreadable, MissingSources: item.MissingSources}
		prefix := strings.ToUpper(Digest([]byte(u.ID))[:16])
		for index, check := range item.Checks {
			if proposed, ok := check.Check["unit"].(string); ok && len(u.MetricRows) == 0 {
				if word, unit := conversionMetricProseUnit(check.Check, u.Text); word != "" && strings.EqualFold(word, proposed) {
					check.Check["unit"] = unit
				}
			}
			id := fmt.Sprintf("U-%s-C%d", prefix, index+1)
			description := conversionRuleDescription(check.AppliesTo, check.Check, check.RouteFilter != nil)
			raw, err := json.Marshal(Rule{ID: id, Description: description, AppliesTo: check.AppliesTo,
				Cases: check.Cases, Check: check.Check, RouteFilter: check.RouteFilter})
			if err != nil {
				return errors.New("invalid_rules")
			}
			draft.Rules = append(draft.Rules, raw)
			o.Rules = append(o.Rules, id)
		}
		if item.Outcome == "guidance" || item.Outcome == "partial" || item.Outcome == "needs_input" || item.Excerpt != "" {
			id := "G-" + prefix
			draft.Guidance = append(draft.Guidance, Guidance{ID: id, Text: item.Excerpt, RelatedRules: append([]string{}, o.Rules...)})
			o.Guidance = []string{id}
		}
		draft.Outcomes = append(draft.Outcomes, o)
	}
	draft.Units = nil
	return nil
}

func conversionRuleDescription(appliesTo string, check map[string]any, filtered bool) string {
	scope := "for every application"
	if appliesTo == "all_http_routes" {
		scope = "for every HTTP route"
		if filtered {
			scope = "for HTTP routes matching the rule filter"
		}
	}
	var description string
	switch check["type"] {
	case "metric.required":
		dataType, _ := check["dataType"].(string)
		kind := strings.ReplaceAll(dataType, "_", " ")
		if kind == "" {
			kind = "metric"
		}
		if temporality, ok := check["temporality"].(string); ok {
			kind = temporality + " " + kind
		}
		if monotonic, ok := check["monotonic"].(bool); ok {
			if monotonic {
				kind = "monotonic " + kind
			} else {
				kind = "non-monotonic " + kind
			}
		}
		article := "a"
		if len(kind) > 0 && strings.ContainsRune("aeiou", rune(kind[0])) {
			article = "an"
		}
		unit := ""
		if value, ok := check["unit"]; ok {
			unit = fmt.Sprintf(" with unit %q", value)
		}
		description = fmt.Sprintf("Record %v as %s %s%s %s.", check["name"], article, kind, unit, scope)
	case "resource.attributes":
		attributes, _ := check["attributes"].(map[string]any)
		keys := make([]string, 0, len(attributes))
		for key := range attributes {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		var signals []string
		if values, ok := check["signals"].([]any); ok {
			for _, value := range values {
				signals = append(signals, fmt.Sprint(value))
			}
		}
		description = fmt.Sprintf("Apply the required resource attributes (%s) to %s %s.", strings.Join(keys, ", "), strings.Join(signals, ", "), scope)
	case "span.required":
		selector, _ := check["select"].(map[string]any)
		span := "entry span"
		if name, ok := selector["name"]; ok {
			span = fmt.Sprintf("span named %v", name)
		}
		if kind, ok := check["kind"]; ok {
			span = fmt.Sprintf("%v %s", kind, span)
		}
		article := "a"
		if strings.HasPrefix(span, "entry") {
			article = "an"
		}
		description = fmt.Sprintf("Create %s %s %s.", article, span, scope)
	case "log.required":
		severity := ""
		if value, ok := check["severity"].(map[string]any); ok {
			severity = fmt.Sprintf(" with severity from %v to %v", value["min"], value["max"])
		}
		description = fmt.Sprintf("Emit log event %v%s %s.", check["eventName"], severity, scope)
	}
	if check["type"] != "resource.attributes" {
		if attributes, ok := check["attributes"].(map[string]any); ok && len(attributes) > 0 {
			keys := make([]string, 0, len(attributes))
			for key := range attributes {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			description += " Apply the attribute checks for " + strings.Join(keys, ", ") + "."
		}
	}
	runes := []rune(strings.Join(strings.Fields(description), " "))
	if len(runes) > 512 {
		return string(runes[:511]) + "…"
	}
	return string(runes)
}

func formatConversionGuidance(result *Conversion, guidance []Guidance) {
	byID := map[string]int{}
	for index, item := range guidance {
		byID[item.ID] = index
	}
	units := map[string]SourceUnit{}
	for _, unit := range result.Units {
		units[unit.ID] = unit
	}
	for index := range result.Requirements {
		outcome := &result.Requirements[index]
		unit, ok := units[outcome.Unit]
		if !ok || unit.Quoted {
			continue
		}
		for id, source := range outcome.GuidanceSources {
			itemIndex, ok := byID[id]
			if !ok || source.Start != unit.Start || source.Start < 0 || source.End > len(result.Original) || source.End < source.Start {
				continue
			}
			item := &guidance[itemIndex]
			if result.Original[source.Start:source.End] != item.Text {
				continue
			}
			prefix := conversionListPrefix(item.Text)
			if prefix == 0 {
				continue
			}
			item.Text = item.Text[prefix:]
			source.Start += prefix
			outcome.GuidanceSources[id] = source
		}
	}
}

func conversionListPrefix(text string) int {
	for _, line := range strings.Split(text, "\n")[1:] {
		if line == strings.TrimLeft(line, " \t") && conversionListPrefix(line) > 0 {
			return 0
		}
	}
	marker := 0
	for _, bullet := range []string{"-", "*", "+", "•"} {
		if strings.HasPrefix(text, bullet) {
			marker = len(bullet)
			break
		}
	}
	if marker == 0 {
		for marker < len(text) && marker < 9 && text[marker] >= '0' && text[marker] <= '9' {
			marker++
		}
		if marker == 0 || marker >= len(text) || (text[marker] != '.' && text[marker] != ')') {
			return 0
		}
		marker++
	}
	if marker >= len(text) || (text[marker] != ' ' && text[marker] != '\t') {
		return 0
	}
	end := marker + len(text[marker:]) - len(strings.TrimLeft(text[marker:], " \t"))
	if end == len(text) || text[end] == '\n' || text[end] == '\r' {
		return 0
	}
	return end
}
