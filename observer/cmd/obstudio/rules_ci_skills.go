package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func runAuditCISkill(cmd *cobra.Command, candidate, protected, revision string, config organizationrules.RuntimeConfig, sourceRulesHash string) (string, []organizationrules.CISkillExecution, error) {
	if len(config.ReviewCommand) > 0 {
		return "", nil, errors.New("Agent CI assesses source. Configure a structured-result skillCommand, Codex, or Claude Code.")
	}
	if len(config.SkillCommand) > 0 {
		resolved, err := filepath.EvalSymlinks(config.SkillCommand[0])
		if err != nil {
			return "", nil, err
		}
		project, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return "", nil, err
		}
		if rel, err := filepath.Rel(project, resolved); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", nil, errors.New("skillCommand must be installed outside the candidate")
		}
	}
	workspace, err := filepath.Abs(protected)
	if err == nil {
		workspace, err = os.MkdirTemp(workspace, "skill-workspace-*")
	}
	if err != nil {
		return "", nil, err
	}
	request, err := ciSkillRequest(candidate, protected, revision)
	if err != nil {
		return workspace, nil, err
	}
	request.Rules = ciRulesPath(cmd.Context(), protected)
	request.SourceRulesHash = sourceRulesHash
	// Each assessment writes private artifacts under its own workspace.
	request.Audit = filepath.Join(workspace, "audit.json")
	request.Report = filepath.Join(workspace, "otel-audit.md")
	request.RuntimeTargets = ciRuntimeTargetHints(protected)
	ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Minute)
	defer cancel()
	result, err := organizationrules.RunCISkill(ctx, workspace, config.ReviewAgent, config.SkillCommand, request)
	if err != nil {
		return workspace, []organizationrules.CISkillExecution{result}, err
	}
	if err := requireCleanRulesCandidate(cmd.Context(), candidate); err != nil {
		return workspace, []organizationrules.CISkillExecution{result}, err
	}
	var audit struct {
		Inventory organizationrules.Inventory `json:"inventory"`
	}
	raw, err := organizationrules.ReadReport(request.Audit, workspace)
	if err != nil {
		return workspace, []organizationrules.CISkillExecution{result}, err
	}
	if err = json.Unmarshal(raw, &audit); err != nil {
		return workspace, []organizationrules.CISkillExecution{result}, err
	}
	code, _, err := organizationrules.CodeIdentity(cmd.Context(), candidate)
	if err != nil || audit.Inventory.CodeHash != code {
		return workspace, []organizationrules.CISkillExecution{result}, errors.New("audit inventory is incomplete or describes different code")
	}
	return workspace, []organizationrules.CISkillExecution{result}, nil
}

func ciSkillRequest(candidate, protected, revision string) (organizationrules.CISkillRequest, error) {
	binary, err := os.Executable()
	if err != nil {
		return organizationrules.CISkillRequest{}, err
	}
	request := organizationrules.CISkillRequest{
		Binary: binary, APIVersion: "obstudio.ci-skill/v2", Skill: "otel-audit",
		Project: candidate, Revision: revision, Rules: filepath.Join(protected, "rules.yaml"),
		Audit: filepath.Join(protected, "audit.json"), Configuration: filepath.Join(protected, "configuration.json"),
		Report: filepath.Join(protected, "otel-audit.md"),
	}
	for _, path := range []*string{&request.Project, &request.Rules, &request.Audit, &request.Configuration, &request.Report} {
		*path, err = filepath.Abs(*path)
		if err != nil {
			return organizationrules.CISkillRequest{}, err
		}
	}
	return request, nil
}

// Include only the identity fields needed to reuse existing runtime targets.
// Discovery and instrumentation evidence still come from the fresh source audit.
func ciRuntimeTargetHints(protected string) *organizationrules.CIRuntimeTargetHints {
	data, err := organizationrules.ReadReportBounded(filepath.Join(protected, "test-inputs.json"), protected, 8<<20)
	var inputs organizationrules.TestInputs
	if err != nil || organizationrules.DecodeRuntimeEvidence(data, &inputs) != nil {
		return nil
	}
	hints := organizationrules.CIRuntimeTargetHints{Applications: map[string]string{}}
	for id, app := range inputs.Applications {
		if id != "" && len(id) <= 150 && len(app.Service) <= 150 {
			hints.Applications[id] = app.Service
		}
	}
	seen := map[organizationrules.CIRuntimeRouteHint]bool{}
	for _, request := range inputs.Requests {
		uri, err := url.ParseRequestURI(request.Path)
		if err != nil || !strings.HasPrefix(uri.Path, "/") || request.Target == "" || len(request.Target) > 150 || request.Method == "" || len(request.Method) > 16 {
			continue
		}
		routePath := uri.EscapedPath()
		if len(routePath) > 250 {
			continue
		}
		hint := organizationrules.CIRuntimeRouteHint{ID: request.Target, Method: request.Method, Path: routePath}
		if !seen[hint] {
			seen[hint] = true
			hints.Routes = append(hints.Routes, hint)
		}
	}
	if len(hints.Applications)+len(hints.Routes) == 0 {
		return nil
	}
	encoded, err := json.Marshal(hints)
	if err != nil || len(encoded) > 32<<10 {
		return nil
	}
	return &hints
}
