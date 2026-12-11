package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	if _, err := organizationrules.ReadReport(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeOrganizationInstrumentationAt(filepath.Dir(path), path, bindings, auditFindings, report, labels...)
}

func writeOrganizationInstrumentationAt(root, path string, bindings organizationrules.Bindings, auditFindings []organizationFinding, report organizationrules.Verification, labels ...map[string]string) error {
	var existing struct {
		Organization map[string]json.RawMessage `json:"organization_rules"`
	}
	raw, err := organizationrules.ReadReport(path, root)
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
	for key, value := range map[string]any{
		"title": "Organization-specific rules", "bindings": bindings, "currentBindings": report.CurrentBindings,
		"status": report.Status, "reason": report.Reason,
		"guidance": report.Guidance, "checksStatus": report.ChecksStatus,
		"checksReason": report.ChecksReason, "guidanceStatus": report.GuidanceStatus,
		"findings": findings, "auditFindings": auditFindings, "checks": report.Checks,
		"notApplicableRules": report.NotApplicableRules,
	} {
		section[key], _ = json.Marshal(value)
	}
	if err := organizationrules.MergeSection(path, "organization_rules", section, root); err != nil {
		return err
	}
	if err := writeOrganizationGuidanceAt(root, path, report, labels...); err != nil {
		return err
	}
	return organizationrules.WriteReportHTMLAt(root, path, section, labels...)
}

func writeOrganizationGuidance(path string, report organizationrules.Verification, labels ...map[string]string) error {
	if _, err := organizationrules.ReadReport(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeOrganizationGuidanceAt(filepath.Dir(path), path, report, labels...)
}

func writeOrganizationGuidanceAt(root, path string, report organizationrules.Verification, labels ...map[string]string) error {
	bindings := report.Bindings
	if report.CurrentBindings != nil {
		bindings = *report.CurrentBindings
	}
	guidance := organizationrules.GuidanceReport{Status: organizationrules.SummarizeGuidance(report.Guidance), Bindings: bindings, Guidance: report.Guidance}
	if err := organizationrules.MergeSection(path, "organization_guidance", guidance, root); err != nil {
		return err
	}
	return organizationrules.WriteGuidanceReportHTMLAt(root, path, guidance, labels...)
}
