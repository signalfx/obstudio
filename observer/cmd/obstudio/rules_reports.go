package main

import (
	"encoding/json"
	"errors"
	"os"
	"sort"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func mergeGuidanceHistory(a, b []organizationrules.GuidanceAttempt) []organizationrules.GuidanceAttempt {
	result := []organizationrules.GuidanceAttempt{}
	seen := map[string]bool{}
	for _, row := range append(append([]organizationrules.GuidanceAttempt{}, a...), b...) {
		encoded, _ := json.Marshal(row)
		key := organizationrules.Digest(encoded)
		if !seen[key] {
			seen[key] = true
			result = append(result, row)
		}
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].At.Before(result[j].At) })
	return result
}

func writeOrganizationInstrumentation(path string, bindings organizationrules.Bindings, auditFindings []organizationFinding, report organizationrules.Verification, labels ...map[string]string) error {
	var existing struct {
		Organization map[string]json.RawMessage `json:"organization_rules"`
	}
	raw, err := organizationrules.ReadReport(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &existing); err != nil {
			return err
		}
	}
	section := existing.Organization
	if section == nil {
		section = map[string]json.RawMessage{}
	}
	if report.RulesSource != nil {
		section["rulesSource"], _ = json.Marshal(report.RulesSource)
	}
	var prior []map[string]json.RawMessage
	if data := section["findings"]; len(data) > 0 {
		if err := json.Unmarshal(data, &prior); err != nil {
			return err
		}
	}
	byID := map[string]map[string]json.RawMessage{}
	for _, finding := range prior {
		var id string
		_ = json.Unmarshal(finding["id"], &id)
		byID[id] = finding
	}
	findings := organizationVerificationFindings(bindings, byID, report)
	for key, value := range map[string]any{"title": "Organization-specific rules", "bindings": bindings, "status": report.Status, "findings": findings, "auditFindings": auditFindings, "checks": report.Checks} {
		section[key], _ = json.Marshal(value)
	}
	if err := organizationrules.MergeSection(path, "organization_rules", section); err != nil {
		return err
	}
	if err := writeOrganizationGuidance(path, report, labels...); err != nil {
		return err
	}
	return organizationrules.WriteReportHTML(path, section, labels...)
}

func writeOrganizationGuidance(path string, report organizationrules.Verification, labels ...map[string]string) error {
	guidance := organizationrules.GuidanceReport{Status: organizationrules.SummarizeGuidance(report.Guidance), Bindings: report.Bindings, Guidance: report.Guidance}
	if err := organizationrules.MergeSection(path, "organization_guidance", guidance); err != nil {
		return err
	}
	return organizationrules.WriteGuidanceReportHTML(path, guidance, labels...)
}
