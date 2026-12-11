package organizationrules

import (
	"encoding/json"
	"fmt"
)

// Conversion assigns public IDs only after batches have been merged. Imported
// files and runtime rule identities do not pass through this function.
func renameConversionIDs(result *Conversion, rules []json.RawMessage, guidance []Guidance) {
	known := map[string]bool{}
	for _, raw := range rules {
		var rule Rule
		_ = json.Unmarshal(raw, &rule)
		known[rule.ID] = true
	}
	for _, item := range guidance {
		known[item.ID] = true
	}
	ids := map[string]string{}
	assign := func(id string) {
		if known[id] && ids[id] == "" {
			ids[id] = fmt.Sprintf("R%d", len(ids)+1)
		}
	}
	byUnit := map[string][]int{}
	for index, outcome := range result.Requirements {
		byUnit[outcome.Unit] = append(byUnit[outcome.Unit], index)
	}
	for _, unit := range result.Units {
		for _, index := range byUnit[unit.ID] {
			outcome := result.Requirements[index]
			for _, id := range outcome.Rules {
				assign(id)
			}
			for _, id := range outcome.Guidance {
				assign(id)
			}
		}
	}
	// Valid drafts reference every item. Keep fallback order deterministic if
	// a later caller supplies an item without a source outcome.
	for _, raw := range rules {
		var rule Rule
		_ = json.Unmarshal(raw, &rule)
		assign(rule.ID)
	}
	for _, item := range guidance {
		assign(item.ID)
	}
	rename := func(id string) string {
		if replacement := ids[id]; replacement != "" {
			return replacement
		}
		return id
	}
	renameList := func(values []string) {
		for index, id := range values {
			values[index] = rename(id)
		}
	}
	for index, raw := range rules {
		var value map[string]any
		_ = json.Unmarshal(raw, &value)
		id, _ := value["id"].(string)
		value["id"] = rename(id)
		if description, ok := value["description"].(string); ok {
			appliesTo, _ := value["appliesTo"].(string)
			check, _ := value["check"].(map[string]any)
			if check != nil {
				value["description"] = conversionRuleDescription(appliesTo, check, value["routeFilter"] != nil)
			} else {
				value["description"] = description
			}
		}
		rules[index], _ = json.Marshal(value)
	}
	for index := range guidance {
		item := &guidance[index]
		item.ID = rename(item.ID)
		item.Review = ""
		renameList(item.RelatedRules)
	}
	for index := range result.Requirements {
		outcome := &result.Requirements[index]
		renameList(outcome.Rules)
		renameList(outcome.Guidance)
		if outcome.GuidanceSources != nil {
			sources := map[string]SourceExcerpt{}
			for id, source := range outcome.GuidanceSources {
				sources[rename(id)] = source
			}
			outcome.GuidanceSources = sources
		}
	}
}
