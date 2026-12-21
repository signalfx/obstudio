package main

import (
	"context"
	"encoding/json"
	"errors"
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
	// Discovery always comes from this skill run, never a submitted audit.
	for _, path := range []string{request.Audit, request.Report} {
		if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
			return workspace, nil, err
		}
	}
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
	raw, err := organizationrules.ReadReport(request.Audit, protected)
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
