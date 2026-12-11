package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

type organizationCurrentSource struct {
	Inventory    organizationrules.Inventory `json:"inventory"`
	SourceReview *organizationSourceReview   `json:"sourceReview"`
	Coverage     []organizationSourceResult  `json:"coverage"`
}

func sameOrganizationTargets(a, b organizationrules.Inventory) bool {
	identities := func(targets []organizationrules.Target) []string {
		result := make([]string, 0, len(targets))
		for _, target := range targets {
			target.Code = nil
			data, _ := json.Marshal(target)
			result = append(result, string(data))
		}
		sort.Strings(result)
		return result
	}
	return slices.Equal(identities(a.Applications), identities(b.Applications)) && slices.Equal(identities(a.Routes), identities(b.Routes))
}

func compileOrganizationCurrentSource(project string, file *organizationrules.File, baseline organizationrules.Inventory, section organizationAuditSection, bindings organizationrules.Bindings) (*organizationCurrentSource, error) {
	if section.Version < 2 || section.SourceReview == nil || section.CodeHash != baseline.CodeHash || section.SourceReview.CodeHash != baseline.CodeHash || section.RulesHash != file.Hash || section.SourceReview.RulesHash != file.Hash {
		return nil, errors.New("audit baseline code or rules identities disagree; create a fresh audit and selection")
	}
	current := section.CurrentSource
	if current == nil || current.SourceReview == nil {
		return nil, errors.New("currentSource needs a current inventory and sourceReview")
	}
	if current.Inventory.CodeHash != bindings.Code || current.SourceReview.CodeHash != bindings.Code || current.SourceReview.RulesHash != file.Hash {
		return nil, errors.New("currentSource describes different code or rules; refresh current source review")
	}
	if !sameOrganizationTargets(baseline, current.Inventory) {
		return nil, errors.New("application or route identities changed; create a fresh audit and selection")
	}
	plan := organizationrules.PlanSourceAudit(file, current.Inventory, bindings)
	for _, check := range plan.Checks {
		if check.Blocked != "" {
			return nil, fmt.Errorf("currentSource inventory: %s", check.Blocked)
		}
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, item := range current.SourceReview.Items {
		// Unassessed clauses may lack citations; supplied citations must be current.
		if item.Status == "not_assessed" && len(item.Evidence) != 0 {
			item.Status = "covered"
		}
		if !validateOrganizationSourceItem(root, item) {
			return nil, fmt.Errorf("currentSource rule %s has invalid source evidence", item.RuleID)
		}
	}
	compiled, err := compileOrganizationSourceAudit(project, file, plan, nil, organizationAuditSection{SourceReview: current.SourceReview})
	if err != nil {
		return nil, err
	}
	return &organizationCurrentSource{Inventory: current.Inventory, SourceReview: current.SourceReview, Coverage: compiled.Coverage}, nil
}

func organizationRuntimeInventory(project string, file *organizationrules.File, baseline organizationrules.Inventory, section organizationAuditSection, bindings organizationrules.Bindings) (organizationrules.Inventory, error) {
	if section.CurrentSource != nil {
		current, err := compileOrganizationCurrentSource(project, file, baseline, section, bindings)
		if err != nil {
			return baseline, err
		}
		return current.Inventory, nil
	}
	if section.Version >= 2 && section.SourceReview != nil && (section.CodeHash != baseline.CodeHash || section.SourceReview.CodeHash != baseline.CodeHash) {
		return baseline, errors.New("audit baseline code identities disagree; create a fresh audit and selection")
	}
	return baseline, nil
}
