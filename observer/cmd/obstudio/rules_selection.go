package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func organizationSelectionFindings(section organizationAuditSection) []map[string]any {
	if section.Version >= 2 {
		return groupedOrganizationSelectionFindings(section)
	}
	rows := []map[string]any{}
	makeRow := func(id, ruleID, title, gap string, code []string, signal, name, required string) map[string]any {
		if len(code) == 0 {
			code = []string{"Organization rules " + ruleID}
		}
		return map[string]any{
			"id": id, "title": title, "finding_group": "organization-rules", "organization_rule_id": ruleID,
			"priority": "required", "severity": "high", "effort": "small", "status": "proposed", "area": "Organization rule " + id,
			"gap": gap, "impact": "The organization's telemetry requirement has not been verified for this target.",
			"product_outcome": required, "required_fix": required, "instrument_mode": "default",
			"verification_scenarios": []string{}, "dependencies": []string{}, "evidence": code,
			"acceptance_criteria": []string{required}, "constraints": []string{"Use the saved organization rules before Studio defaults. Preserve application behavior and existing safe telemetry contracts."},
			"expected_telemetry": []map[string]any{{"type": signal, "name": name, "attributes": []string{}, "product_view": required}},
			"follow_up_actions":  []string{"Select this finding and run $otel-instrument; it runs verification after implementation."},
		}
	}
	for _, finding := range section.Findings {
		rule := finding.Rule
		definition, _ := json.Marshal(rule)
		signal := map[string]string{"metric.required": "metric", "span.required": "span", "log.required": "log", "resource.attributes": "resource"}[fmt.Sprint(rule.Check["type"])]
		if signal == "" {
			signal = "configuration"
		}
		name := fmt.Sprint(rule.Check["name"])
		if event, ok := rule.Check["eventName"].(string); ok {
			name = event
		}
		if name == "<nil>" || name == "" {
			name = finding.RuleID
		}
		target := strings.TrimSpace(finding.Target.Method + " " + finding.Target.Route)
		if target == "" {
			target = finding.Target.Service
		}
		instruction := rule.Description
		if instruction == "" {
			instruction = "Apply organization rule " + finding.RuleID
		}
		row := makeRow(finding.ID, finding.RuleID, finding.RuleID+" · "+target, finding.Gap, finding.Target.Code, signal, name, instruction)
		row["constraints"] = []string{"Apply this exact rule definition: " + string(definition), "Use the saved organization rules before Studio defaults. Preserve application behavior and existing safe telemetry contracts."}
		if finding.Status == "blocked" {
			row["selection_blocked_reason"] = finding.Gap
		}
		rows = append(rows, row)
	}
	for _, guidance := range section.Guidance {
		row := makeRow("ORG-G-"+guidance.ID, guidance.ID, guidance.ID+" · Written organization rule", "This written requirement needs source review and any required repair.", nil, "configuration", guidance.ID, guidance.Text)
		row["acceptance_criteria"] = []string{"Review this instruction against final source with citations; resolve concerns without claiming machine proof of written intent."}
		if guidance.Review == "human" {
			row["selection_blocked_reason"] = "This instruction requires owner review; an agent cannot supply it."
		}
		rows = append(rows, row)
	}
	return rows
}

func renderOrganizationAudit(ctx context.Context, project, path string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var header struct {
		Kind string `json:"kind"`
	}
	if err = json.Unmarshal(data, &header); err != nil {
		return false, err
	}
	if header.Kind != "otel-audit" {
		return false, nil
	}
	scripts, err := fs.Sub(embeddedSkills, "_skills/references/scripts")
	if err != nil {
		return true, err
	}
	directory, err := os.MkdirTemp("", "obstudio-audit-render-*")
	if err != nil {
		return true, err
	}
	defer os.RemoveAll(directory)
	if err = extractFS(scripts, directory); err != nil {
		return true, err
	}
	name := filepath.Join(directory, "observe_report.py")
	python, err := exec.LookPath("python3")
	if err != nil {
		python, err = exec.LookPath("python")
	}
	if err != nil {
		return true, fmt.Errorf("organization findings were saved; Python is needed to update the interactive audit report: %w", err)
	}
	audit, err := filepath.Abs(path)
	if err != nil {
		return true, err
	}
	root, err := filepath.Abs(project)
	if err != nil {
		return true, err
	}
	args := []string{"-I", name, "render-html", audit, "--output", filepath.Join(filepath.Dir(audit), "otel.html"), "--repo-root", root}
	selection := filepath.Join(filepath.Dir(audit), "otel-selection.json")
	if _, err := os.Stat(selection); err == nil {
		validation := exec.CommandContext(ctx, python, "-I", name, "validate-flow", audit, "--selection-json", selection)
		if err := validation.Run(); err == nil {
			args = append(args, "--selection-json", selection)
		}
	}
	command := exec.CommandContext(ctx, python, args...)
	output, err := command.CombinedOutput()
	if err != nil {
		return true, fmt.Errorf("organization findings were saved; interactive audit update failed: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return true, nil
}
