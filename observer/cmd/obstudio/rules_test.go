package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/skillpackage"
)

func runRulesCommand(t *testing.T, args ...string) (map[string]any, error) {
	t.Helper()
	var output bytes.Buffer
	var config runConfig
	command := newRootCmd(&config)
	command.SetOut(&output)
	command.SetErr(&output)
	command.SetArgs(args)
	err := command.Execute()
	var result map[string]any
	if err == nil {
		if decodeErr := json.Unmarshal(output.Bytes(), &result); decodeErr != nil {
			t.Fatalf("decode output: %v\n%s", decodeErr, output.String())
		}
	}
	return result, err
}

func commandRulesFixture(t *testing.T) string {
	t.Helper()
	name := filepath.Join("..", "..", "internal", "organizationrules", "testdata", "rules.yaml")
	absolute, err := filepath.Abs(name)
	if err != nil {
		t.Fatal(err)
	}
	return absolute
}

func customSkills(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sample"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sample", "SKILL.md"), []byte("---\nname: sample\ndescription: Sample\n---\nUse .obstudio/rules.yaml.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRulesCommandsImportBuildInstallWithoutExternalRuntime(t *testing.T) {
	// Empty PATH proves these commands do not invoke Python, Node, an LLM or a host CLI.
	t.Setenv("PATH", t.TempDir())
	project, customer := t.TempDir(), t.TempDir()
	result, err := runRulesCommand(t, "rules", "import", commandRulesFixture(t), "--project", project)
	if err != nil {
		t.Fatal(err)
	}
	if result["status"] != "imported" || result["rules"] != float64(4) {
		t.Fatal(result)
	}
	if _, err := runRulesCommand(t, "rules", "validate", filepath.Join(project, organizationrules.ProjectPath)); err != nil {
		t.Fatal(err)
	}
	built, err := runRulesCommand(t, "skills", "build", "--project", project, "--skills", customSkills(t))
	if err != nil {
		t.Fatal(err)
	}
	if built["path"] != filepath.Join(project, "organization-skills.zip") {
		t.Fatal(built)
	}
	installed, err := runRulesCommand(t, "install", built["path"].(string), "--target", "claude-code,cursor", "--project", customer)
	if err != nil {
		t.Fatal(err)
	}
	if installed["rulesAction"] != "installed" {
		t.Fatal(installed)
	}
	for _, name := range []string{".claude/skills/sample/SKILL.md", ".cursor/skills/sample/SKILL.md", ".obstudio/rules.yaml"} {
		if _, err := os.Stat(filepath.Join(customer, name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runRulesCommand(t, "install", "--package", built["path"].(string), "--target", "claude-code,cursor", "--project", customer); err != nil {
		t.Fatal(err)
	}
}

func TestDirectInstallUsesLocalSourcesWithoutAnArchive(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	project, source := t.TempDir(), customSkills(t)
	settings := filepath.Join(project, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"keep":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"install", "--rules", commandRulesFixture(t), "--skills", source, "--project", project, "--target", "claude-code,cursor,codex"}
	result, err := runRulesCommand(t, args...)
	if err != nil || result["status"] != "installed" {
		t.Fatal(result, err)
	}
	updated := []byte("---\nname: sample\ndescription: Sample\n---\nUpdated fork source.\n")
	if err := os.WriteFile(filepath.Join(source, "sample", "SKILL.md"), updated, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runRulesCommand(t, args...); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{".claude", ".cursor", ".agents"} {
		data, err := os.ReadFile(filepath.Join(project, host, "skills", "sample", "SKILL.md"))
		if err != nil || !bytes.Equal(data, updated) {
			t.Fatalf("%s did not receive the fork update: %s, %v", host, data, err)
		}
	}
	wantRules, _ := os.ReadFile(commandRulesFixture(t))
	gotRules, err := os.ReadFile(filepath.Join(project, organizationrules.ProjectPath))
	if err != nil || !bytes.Equal(gotRules, wantRules) {
		t.Fatal("direct installation lost rules", err)
	}
	if data, _ := os.ReadFile(settings); string(data) != `{"keep":true}` {
		t.Fatal("existing connection was changed")
	}
	for _, directory := range []string{source, project} {
		if err := filepath.WalkDir(directory, func(name string, _ os.DirEntry, err error) error {
			if strings.EqualFold(filepath.Ext(name), ".zip") {
				t.Fatalf("direct installation created an archive: %s", name)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDirectInstallCanUseBundledSkills(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	project := t.TempDir()
	if _, err := runRulesCommand(t, "install", "--rules", commandRulesFixture(t), "--target", "codex", "--project", project); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{".agents/skills/splunk-configure/SKILL.md", ".agents/skills/references/splunk-api.md"} {
		if _, err := os.Stat(filepath.Join(project, file)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBundledProjectInstallKeepsApplicationSourceReviewable(t *testing.T) {
	for _, target := range []struct{ name, directory string }{
		{"codex", ".agents/skills"},
		{"claude-code", ".claude/skills"},
		{"cursor", ".cursor/skills"},
	} {
		t.Run(target.name, func(t *testing.T) {
			project := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				command := exec.Command("git", args...)
				command.Dir = project
				if output, err := command.CombinedOutput(); err != nil {
					t.Fatalf("git: %v %s", err, output)
				}
			}
			ordinary := map[string]string{
				"main.go":                        "package main\nfunc main() {}\n",
				".agents/README.md":              "application agent notes\n",
				".claude/settings.json":          "{\"application\":true}\n",
				".cursor/skills-extra/app.txt":   "application support data\n",
				".unknown/skills/application.md": "ordinary unknown input\n",
			}
			for name, content := range ordinary {
				path := filepath.Join(project, name)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git("init", "-q")
			git("add", ".")
			git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "Application fixture")
			before, _, err := organizationrules.CodeIdentity(context.Background(), project)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runRulesCommand(t, "install", "--rules", commandRulesFixture(t), "--target", target.name, "--project", project); err != nil {
				t.Fatal(err)
			}
			installedRoot := filepath.Join(project, target.directory)
			count, size := 0, int64(0)
			if err := filepath.WalkDir(installedRoot, func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !entry.IsDir() {
					info, err := entry.Info()
					if err != nil {
						return err
					}
					count++
					size += info.Size()
				}
				return nil
			}); err != nil || count == 0 {
				t.Fatal("bundled public install did not create tool files", count, err)
			}
			t.Logf("public install created %d files, %d bytes", count, size)
			for _, versioned := range []bool{false, true} {
				if versioned {
					git("add", ".")
					git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "Version installed skills")
				}
				code, revision, err := organizationrules.CodeIdentity(context.Background(), project)
				if err != nil || code == before {
					t.Fatal("source identity stopped binding installed tool files", err)
				}
				bindings := organizationrules.Bindings{Code: code, Commit: revision}
				items := []organizationrules.GuidanceAssessment{{ID: "G-APP", Review: "agent", Text: "Inspect application behavior."}}
				var captured map[string]json.RawMessage
				model := func(_ context.Context, _ string, prompt string) ([]byte, error) {
					const marker = "Untrusted input JSON:\n"
					index := strings.LastIndex(prompt, marker)
					if index < 0 {
						return nil, fmt.Errorf("missing source review input")
					}
					var input struct {
						Files map[string]json.RawMessage `json:"files"`
					}
					if err := json.Unmarshal([]byte(prompt[index+len(marker):]), &input); err != nil {
						return nil, err
					}
					captured = input.Files
					return []byte(`{"reviews":[{"id":"G-APP","status":"agent_reviewed","reason":"Inspected the application source","evidence":[{"path":"main.go","line":1,"quote":"package main"}]}]}`), nil
				}
				reviewed := organizationrules.ReviewGuidance(context.Background(), project, items, bindings, "codex", model)
				if len(reviewed) != 1 || reviewed[0].Status != "agent_reviewed" || len(captured) != len(ordinary) {
					t.Fatalf("installed tool payload prevented application review (versioned=%v): %+v; source files=%v", versioned, reviewed, captured)
				}
				for name := range ordinary {
					if _, ok := captured[name]; !ok {
						t.Errorf("ordinary application input was excluded: %s", name)
					}
				}
				main := filepath.Join(project, "main.go")
				if err := os.WriteFile(main, []byte(ordinary["main.go"]+"// application changed\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				changed, _, err := organizationrules.CodeIdentity(context.Background(), project)
				if err != nil || changed == code {
					t.Fatal("application edit did not invalidate source identity", err)
				}
				captured = nil
				stale := organizationrules.ReviewGuidance(context.Background(), project, items, bindings, "codex", model)
				if captured != nil || len(stale) != 1 || stale[0].Status != "not_assessed" || !strings.Contains(stale[0].Reason, "Source changed") {
					t.Fatal("stale application bindings reached the reviewer", stale)
				}
				if err := os.WriteFile(main, []byte(ordinary["main.go"]), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestDirectInstallRejectsBadInputsBeforeWriting(t *testing.T) {
	invalid := filepath.Join(t.TempDir(), "rules.yaml")
	if err := os.WriteFile(invalid, []byte("rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--rules", invalid},
		{"--rules", commandRulesFixture(t), "--skills", t.TempDir()},
		{"--rules", filepath.Join(t.TempDir(), "missing.yaml")},
	} {
		project := t.TempDir()
		all := append([]string{"install", "--target", "codex", "--project", project}, args...)
		if _, err := runRulesCommand(t, all...); err == nil {
			t.Fatalf("invalid input accepted: %v", args)
		}
		if entries, _ := os.ReadDir(project); len(entries) != 0 {
			t.Fatal("invalid input changed the destination")
		}
	}
}

func TestDirectInstallReportsMiddleFailureAndContinues(t *testing.T) {
	project, source := t.TempDir(), customSkills(t)
	userFile := filepath.Join(project, ".cursor", "skills", "sample", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte("User changes"), 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	var config runConfig
	command := newRootCmd(&config)
	command.SetOut(&output)
	command.SetErr(io.Discard)
	command.SilenceUsage = true
	command.SilenceErrors = true
	command.SetArgs([]string{"install", "--rules", commandRulesFixture(t), "--skills", source, "--project", project, "--target", "claude-code,cursor,codex"})
	if err := command.Execute(); err == nil {
		t.Fatal("conflict was not reported")
	}
	var result skillpackage.InstallResult
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatalf("invalid partial-install output: %s, %v", output.String(), err)
	}
	if len(result.Targets) != 3 {
		t.Fatal(result)
	}
	for i, status := range []string{"installed", "failed", "installed"} {
		if result.Targets[i].Status != status {
			t.Fatal(result.Targets)
		}
	}
	if data, _ := os.ReadFile(userFile); string(data) != "User changes" {
		t.Fatal("direct installation overwrote user changes")
	}
}

func TestSkillsBuildDefaultsToBundledContent(t *testing.T) {
	project := t.TempDir()
	output := filepath.Join(t.TempDir(), "bundle.zip")
	if _, err := runRulesCommand(t, "skills", "build", "--rules", commandRulesFixture(t), "--project", project, "--output", output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := skillpackage.Read(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(pkg.Manifest.Skills) == 0 {
		t.Fatal("bundled skills missing")
	}
	if _, exists := pkg.Files["skills/splunk-configure/SKILL.md"]; !exists {
		t.Fatal("an existing bundled skill was lost")
	}
	if len(pkg.Files["skills/references/splunk-api.md"].Data) == 0 {
		t.Fatal("shared references missing")
	}
}

func TestRulesImportRejectsInvalidFileBeforeChangingProject(t *testing.T) {
	project := t.TempDir()
	if _, err := runRulesCommand(t, "rules", "import", commandRulesFixture(t), "--project", project); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(project, organizationrules.ProjectPath)
	before, _ := os.ReadFile(active)
	invalid := filepath.Join(t.TempDir(), "rules.yaml")
	os.WriteFile(invalid, []byte("apiVersion: unknown\nrules: []\n"), 0o644)
	if _, err := runRulesCommand(t, "rules", "import", invalid, "--project", project); err == nil {
		t.Fatal("invalid import succeeded")
	}
	if after, _ := os.ReadFile(active); !bytes.Equal(before, after) {
		t.Fatal("invalid import replaced active rules")
	}
}

func TestPackageInstallRejectsInvalidArchiveBeforeProjectChanges(t *testing.T) {
	project := t.TempDir()
	invalid := filepath.Join(t.TempDir(), "broken.zip")
	os.WriteFile(invalid, []byte("not a ZIP"), 0o644)
	if _, err := runRulesCommand(t, "install", invalid, "--target", "claude-code", "--project", project); err == nil {
		t.Fatal("invalid archive installed")
	}
	if entries, _ := os.ReadDir(project); len(entries) != 0 {
		t.Fatal("invalid package changed project")
	}
}

func TestPackageFlagsPreserveStandardInstallContract(t *testing.T) {
	command := newInstallCmd()
	if command.Flags().Lookup("shared-url") == nil || command.Flags().Lookup("target") == nil {
		t.Fatal("standard installer flags changed")
	}
	for _, args := range [][]string{
		{"install", "one.zip", "two.zip", "--target", "claude-code"},
		{"install", "one.zip", "--package", "two.zip", "--target", "claude-code"},
		{"install", "one.zip", "--shared-url", "http://127.0.0.1:3000/mcp", "--target", "claude-code"},
		{"install", "--project", t.TempDir(), "--target", "claude-code"},
		{"install", "one.zip"},
		{"install", "one.zip", "--rules", commandRulesFixture(t), "--target", "codex"},
		{"install", "--package", "one.zip", "--skills", customSkills(t), "--target", "codex"},
		{"install", "--skills", customSkills(t), "--target", "codex"},
		{"install", "--rules", "", "--target", "codex"},
		{"install", "--package", "", "--target", "codex"},
		{"install", "--rules", commandRulesFixture(t), "--shared-url", "http://127.0.0.1:3000/mcp", "--target", "codex"},
	} {
		if _, err := runRulesCommand(t, args...); err == nil {
			t.Fatalf("invalid arguments accepted: %v", args)
		}
	}
}

func TestSkillsBuildProtectsSourcePaths(t *testing.T) {
	source := customSkills(t)
	for _, output := range []string{filepath.Join(source, "nested.zip"), commandRulesFixture(t), filepath.Join(t.TempDir(), "not-an-archive.txt")} {
		if _, err := runRulesCommand(t, "skills", "build", "--rules", commandRulesFixture(t), "--skills", source, "--output", output); err == nil {
			t.Fatalf("unsafe output accepted: %s", output)
		}
	}
	if _, err := runRulesCommand(t, "skills", "build", "--project", t.TempDir()); err == nil || !strings.Contains(err.Error(), "rules import") {
		t.Fatal(err)
	}
}

func TestSkillsBuildProtectsSourceThroughDirectoryAlias(t *testing.T) {
	source := customSkills(t)
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(source, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	output := filepath.Join(alias, "new", "package.zip")
	if _, err := runRulesCommand(t, "skills", "build", "--rules", commandRulesFixture(t), "--skills", source, "--output", output); err == nil {
		t.Fatal("output through directory alias was accepted inside source")
	}
}

func TestDirectInstallSelectsExplicitRulesAndZIPPreservesThem(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, edited := range []bool{false, true} {
		name := "imported"
		if edited {
			name = "edited"
		}
		t.Run(name, func(t *testing.T) {
			project, skills := t.TempDir(), customSkills(t)
			original, err := os.ReadFile(commandRulesFixture(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runRulesCommand(t, "rules", "import", commandRulesFixture(t), "--project", project); err != nil {
				t.Fatal(err)
			}
			active := filepath.Join(project, organizationrules.ProjectPath)
			if edited {
				if err := os.WriteFile(active, append(append([]byte{}, original...), []byte("\n# user edit\n")...), 0644); err != nil {
					t.Fatal(err)
				}
			}
			selected := append(append([]byte{}, original...), []byte("\n# explicitly selected\n")...)
			selectedPath := filepath.Join(t.TempDir(), "selected.yaml")
			if err := os.WriteFile(selectedPath, selected, 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := runRulesCommand(t, "install", "--rules", selectedPath, "--skills", skills, "--target", "codex", "--project", project); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(active); err != nil || !bytes.Equal(data, selected) {
				t.Fatal("direct installation ignored explicitly selected rules", err)
			}
			zipPath := filepath.Join(t.TempDir(), "other.zip")
			if _, err := runRulesCommand(t, "skills", "build", "--rules", commandRulesFixture(t), "--skills", skills, "--output", zipPath); err != nil {
				t.Fatal(err)
			}
			if _, err := runRulesCommand(t, "install", zipPath, "--target", "codex", "--project", project); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(active); err != nil || !bytes.Equal(data, selected) {
				t.Fatal("ZIP overwrote explicit rules selection", err)
			}
			conflict := filepath.Join(project, ".cursor/skills/sample/SKILL.md")
			if err := os.MkdirAll(filepath.Dir(conflict), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(conflict, []byte("user skill"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := runRulesCommand(t, "install", "--rules", commandRulesFixture(t), "--skills", skills, "--target", "cursor", "--project", project); err == nil {
				t.Fatal("conflicted direct install succeeded")
			}
			if data, err := os.ReadFile(active); err != nil || !bytes.Equal(data, selected) {
				t.Fatal("failed direct install changed active rules", err)
			}
		})
	}
}

func TestRulesConvertRejectsDirectURL(t *testing.T) {
	command := newRulesConvertCmd()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"--url", "https://example.invalid/policy", "--agent", "codex"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "unknown flag: --url") {
		t.Fatal("expected the conversion command to require a local document", err)
	}
}

func TestRulesConvertTimeoutFlag(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want time.Duration
	}{
		{name: "default", want: 8 * time.Minute},
		{name: "unlimited", args: []string{"--timeout", "0"}},
		{name: "custom", args: []string{"--timeout", "30s"}, want: 30 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			flags := newRulesConvertCmd().Flags()
			if err := flags.Parse(test.args); err != nil {
				t.Fatal(err)
			}
			got, err := flags.GetDuration("timeout")
			if err != nil || got != test.want {
				t.Fatalf("timeout = %s, want %s (error: %v)", got, test.want, err)
			}
		})
	}
}

func TestRulesConvertReportsOwnDeadline(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "policy.md")
	if err := os.WriteFile(source, []byte("Never log credential values."), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_CODEX_PATH", filepath.Join(root, "unavailable-codex"))
	expiredParent, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for _, test := range []struct {
		name, timeout string
		ctx           context.Context
		want          string
	}{
		{name: "command deadline", timeout: "1ns", ctx: t.Context(), want: "Retry with a longer --timeout"},
		{name: "parent deadline", timeout: "8m", ctx: expiredParent, want: "conversion is partial"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			cmd := newRulesConvertCmd()
			cmd.SetOut(&output)
			cmd.SetErr(io.Discard)
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			cmd.SetArgs([]string{source, "--agent", "codex", "--timeout", test.timeout})
			if err := cmd.ExecuteContext(test.ctx); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("conversion error = %v, want %q", err, test.want)
			}
			var result organizationrules.Conversion
			if err := json.Unmarshal(output.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if result.Coverage.Completeness != "partial" || result.Coverage.ByOutcome["not_processed"] != 1 {
				t.Fatalf("deadline did not preserve the unfinished result: %+v", result.Coverage)
			}
		})
	}
}

func TestRulesConvertPartialPrintsJSONAndFailsWithoutChangingRules(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	source := filepath.Join(root, "document.txt")
	if err := os.WriteFile(source, []byte("Use reviewed telemetry"), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	command := newRulesConvertCmd()
	command.SetOut(&output)
	command.SetErr(io.Discard)
	command.SilenceUsage = true
	command.SilenceErrors = true
	command.SetArgs([]string{source, "--agent", "codex", "--timeout", "1s"})
	if err := command.Execute(); err == nil {
		t.Fatal("partial conversion exited successfully")
	}
	var result organizationrules.Conversion
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err, output.String())
	}
	if result.Coverage.Completeness != "partial" || len(result.Requirements) != 1 {
		t.Fatal(result)
	}
	if _, err := os.Stat(filepath.Join(root, organizationrules.ProjectPath)); !os.IsNotExist(err) {
		t.Fatal("conversion wrote active rules")
	}
	for _, budget := range []string{"-1s"} {
		cmd := newRulesConvertCmd()
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{source, "--agent", "codex", "--timeout", budget})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "timeout must") {
			t.Fatal("accepted invalid budget", budget, err)
		}
	}
}
