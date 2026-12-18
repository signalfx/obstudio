package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/spf13/cobra"
)

func prepareCISkills(protected string) (string, error) {
	protected, err := filepath.Abs(protected)
	if err != nil {
		return "", err
	}
	workspace, err := os.MkdirTemp(protected, "skill-workspace-*")
	if err != nil {
		return "", err
	}
	source, err := fs.Sub(embeddedSkills, "_skills")
	if err != nil {
		return "", err
	}
	for _, name := range []string{"otel-audit", "otel-verify", "references"} {
		selected, err := fs.Sub(source, name)
		if err != nil {
			return "", err
		}
		if err = extractFS(selected, filepath.Join(workspace, "skills", name)); err != nil {
			return "", err
		}
	}
	return workspace, nil
}

func runAuditCISkill(cmd *cobra.Command, candidate, protected, revision string, config organizationrules.RuntimeConfig, sourceRulesHash string) (string, []organizationrules.CISkillExecution, error) {
	if len(config.ReviewCommand) > 0 {
		return "", nil, errors.New("agent CI now invokes Studio skills; replace prompt-only reviewCommand with a structured-result skillCommand, or select codex or claude-code")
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
	var workspace string
	var err error
	if sourceRulesHash == "" {
		workspace, err = prepareCISkills(protected)
	} else {
		workspace, err = filepath.Abs(protected)
		if err == nil {
			workspace, err = os.MkdirTemp(workspace, "skill-workspace-*")
		}
	}
	if err != nil {
		return "", nil, err
	}
	request, err := ciSkillRequest(workspace, candidate, protected, revision, "otel-audit")
	if err != nil {
		return workspace, nil, err
	}
	request.Rules = ciRulesPath(cmd.Context(), protected)
	request.SourceRulesHash = sourceRulesHash
	if sourceRulesHash != "" {
		request.SkillPath = ""
		request.TestInputs = ""
	}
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
	if err != nil || (!audit.Inventory.Complete && sourceRulesHash == "") || audit.Inventory.CodeHash != code {
		return workspace, []organizationrules.CISkillExecution{result}, errors.New("audit inventory is incomplete or describes different code")
	}
	return workspace, []organizationrules.CISkillExecution{result}, nil
}

func ciSkillRequest(workspace, candidate, protected, revision, name string) (organizationrules.CISkillRequest, error) {
	binary, err := os.Executable()
	if err != nil {
		return organizationrules.CISkillRequest{}, err
	}
	r := organizationrules.CISkillRequest{Binary: binary, APIVersion: "obstudio.ci-skill/v2", Skill: name, SkillPath: filepath.Join(workspace, "skills", name, "SKILL.md"), Project: candidate, Revision: revision, Rules: filepath.Join(protected, "rules.yaml"), Audit: filepath.Join(protected, "audit.json"), TestInputs: filepath.Join(protected, "test-inputs.json"), Configuration: filepath.Join(protected, "configuration.json"), Report: filepath.Join(protected, name+".md")}
	if name == "otel-verify" {
		r.Runtime = filepath.Join(protected, "otel-verify.json")
		r.Assessments = filepath.Join(protected, "skill-assessments.json")
	}
	for _, path := range []*string{&r.SkillPath, &r.Project, &r.Rules, &r.Audit, &r.TestInputs, &r.Configuration, &r.Runtime, &r.Assessments, &r.Report} {
		if *path != "" {
			*path, err = filepath.Abs(*path)
			if err != nil {
				return organizationrules.CISkillRequest{}, err
			}
		}
	}
	return r, nil
}

func runVerifyCISkill(ctx context.Context, workspace, candidate, protected, revision string, config organizationrules.RuntimeConfig) (organizationrules.CISkillExecution, []byte, error) {
	request, err := ciSkillRequest(workspace, candidate, protected, revision, "otel-verify")
	if err != nil {
		return organizationrules.CISkillExecution{Name: "otel-verify", Status: "BLOCKED"}, nil, err
	}
	request.Rules = ciRulesPath(ctx, protected)
	for _, path := range []string{request.Report, request.Assessments} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return organizationrules.CISkillExecution{Name: request.Skill, Status: "BLOCKED"}, nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	result, err := organizationrules.RunCISkill(ctx, workspace, config.ReviewAgent, config.SkillCommand, request)
	if err != nil {
		return result, nil, err
	}
	raw, err := organizationrules.ReadReport(request.Assessments, protected)
	if err != nil {
		return result, nil, fmt.Errorf("verification skill did not write rule assessments: %w", err)
	}
	return result, raw, nil
}
