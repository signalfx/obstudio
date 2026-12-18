package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSkillsUpgradeRetiresManagedDiscoveryWithoutRemovingUserWork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink tests require elevated privileges on Windows")
	}
	for _, target := range []string{"codex", "claude-code"} {
		t.Run(target, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			bundle := targets[target].skillsDir(home)
			root := filepath.Dir(bundle)
			retired := []string{"splunk-sync", "splunk-dashboard-sync"}
			for _, name := range append(retired, "unlinked-custom") {
				if err := os.MkdirAll(filepath.Join(bundle, name), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(bundle, name, "SKILL.md"), []byte("preserve "+name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range retired {
				if err := os.Symlink(filepath.Join("obstudio", name), filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			userSkill := t.TempDir()
			if err := os.WriteFile(filepath.Join(userSkill, "SKILL.md"), []byte("user skill"), 0600); err != nil {
				t.Fatal(err)
			}
			links := map[string]string{"user-skill": userSkill, "user-alias": filepath.Join("obstudio", "splunk-sync")}
			for name, destination := range links {
				if err := os.Symlink(destination, filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "user-notes"), []byte("keep notes"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := runInstallBundle(target, "", true); err != nil {
				t.Fatal(err)
			}
			for _, name := range append(retired, "unlinked-custom") {
				if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("non-bundled skill has active managed discovery", name, err)
				}
				if data, err := os.ReadFile(filepath.Join(bundle, name, "SKILL.md")); err != nil || string(data) != "preserve "+name {
					t.Fatal("upgrade removed or changed preserved skill", name, err)
				}
			}
			for name, destination := range links {
				if actual, err := os.Readlink(filepath.Join(root, name)); err != nil || actual != destination {
					t.Fatal("upgrade changed user link", name, actual, err)
				}
			}
			if data, _ := os.ReadFile(filepath.Join(root, "user-notes")); string(data) != "keep notes" {
				t.Fatal("upgrade changed user file")
			}
			if _, err := os.Stat(filepath.Join(root, "otel-audit", "SKILL.md")); err != nil {
				t.Fatal("current bundled skill is not discoverable", err)
			}
		})
	}
}

func TestSkillsOnlyInstallPreservesSettingsAndContinuesAfterUnsupportedTarget(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	paths := []string{filepath.Join(home, ".codex", "config.toml"), filepath.Join(home, ".claude.json")}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("user-owned settings, deliberately not parseable"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{"codex", "claude-code"} {
		dest := targets[target].skillsDir(home)
		if err := os.MkdirAll(dest, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dest, "custom-notes.txt"), []byte("keep my notes"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	err := runInstallTargetsWith([]string{"codex", "copilot", "claude-code"}, "", func(target, _ string) error {
		return runInstallBundle(target, "", true)
	})
	if err == nil || !strings.Contains(err.Error(), "copilot does not support bundled skills") {
		t.Fatal("unsupported target must fail clearly", err)
	}
	want, err := fs.ReadFile(embeddedSkills, "_skills/references/scripts/observe_report.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"codex", "claude-code"} {
		dest := targets[target].skillsDir(home)
		got, err := os.ReadFile(filepath.Join(dest, "references", "scripts", "observe_report.py"))
		if err != nil || string(got) != string(want) {
			t.Fatal("target did not receive current shared helper", target, err)
		}
		if data, _ := os.ReadFile(filepath.Join(dest, "custom-notes.txt")); string(data) != "keep my notes" {
			t.Fatal("user-owned bundle file was lost", target)
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(dest), "otel-audit", "SKILL.md")); err != nil {
			t.Fatal("skill discovery link is unusable", target, err)
		}
	}
	for _, path := range paths {
		if data, _ := os.ReadFile(path); string(data) != "user-owned settings, deliberately not parseable" {
			t.Fatal("skills-only install changed agent settings", path)
		}
	}
}

func TestSkillsOnlyInstallRejectsOtherInstallationModes(t *testing.T) {
	for _, flags := range [][]string{{"--rules", "rules.yaml"}, {"--skills", "skills"}, {"--package", "kit.zip"}, {"--project", "."}, {"--shared-url", "http://127.0.0.1:3000/mcp"}, {"kit.zip"}} {
		cmd := newInstallCmd()
		cmd.SetArgs(append([]string{"--target", "codex", "--skills-only"}, flags...))
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--skills-only updates") {
			t.Fatal("incompatible installation options were accepted", flags, err)
		}
	}
}

func TestSkillsUpgradePreservesUserFilesAndPriorBundle(t *testing.T) {
	root := t.TempDir()
	destination := filepath.Join(root, "skills", "obstudio")
	if err := os.MkdirAll(filepath.Join(destination, "otel-audit"), 0755); err != nil {
		t.Fatal(err)
	}
	prior := filepath.Join(destination, "otel-audit", "SKILL.md")
	if err := os.WriteFile(prior, []byte("previous customized skill"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "notes.txt"), []byte("user notes"), 0600); err != nil {
		t.Fatal(err)
	}
	update, err := stageSkillsInstall(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer update.close()
	bundle := fstest.MapFS{"otel-audit/SKILL.md": {Data: []byte("new rule-aware skill")}, "organization-rules/SKILL.md": {Data: []byte("shared workflow")}}
	if err := extractFS(bundle, update.path); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(prior); string(data) != "previous customized skill" {
		t.Fatal("staging changed the active bundle")
	}
	backup, err := update.commit()
	if err != nil || backup == "" {
		t.Fatal(backup, err)
	}
	for path, expected := range map[string]string{prior: "new rule-aware skill", filepath.Join(destination, "notes.txt"): "user notes", filepath.Join(backup, "otel-audit", "SKILL.md"): "previous customized skill"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != expected {
			t.Fatal(path, string(data), err)
		}
	}
	info, _ := os.Stat(filepath.Dir(backup))
	if (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) || strings.HasPrefix(backup, filepath.Join(root, "skills")+string(os.PathSeparator)) {
		t.Fatal("backup must be private and outside skill discovery", backup)
	}
}

func TestSkillsUpgradeRejectsConcurrentEditsAndPreservesActiveBundle(t *testing.T) {
	destination := filepath.Join(t.TempDir(), "skills", "obstudio")
	if err := os.MkdirAll(destination, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(destination, "custom.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	update, err := stageSkillsInstall(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer update.close()
	if err := os.WriteFile(path, []byte("edited during install"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := update.commit(); err == nil || !strings.Contains(err.Error(), "changed during update") {
		t.Fatal("concurrent changes were not protected", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "edited during install" {
		t.Fatal("active user edits changed")
	}
}

func TestSkillsUpgradeActivationFailureRestoresOriginal(t *testing.T) {
	destination := filepath.Join(t.TempDir(), "skills", "obstudio")
	if err := os.MkdirAll(destination, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destination, "original"), []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	update, err := stageSkillsInstall(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer update.close()
	activationErr := errors.New("activation rename failed")
	backedUp, restored := false, false
	rename := func(from, to string) error {
		if from == update.path {
			if !backedUp {
				t.Fatal("activation ran before the original bundle was backed up")
			}
			return activationErr
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
		if from == destination {
			backedUp = true
		} else if to == destination {
			restored = true
		}
		return nil
	}
	if _, err := update.commitWithRename(rename); !errors.Is(err, activationErr) {
		t.Fatal("expected activation failure")
	}
	if !backedUp || !restored {
		t.Fatal("the activation failure did not exercise backup and restoration")
	}
	if data, _ := os.ReadFile(filepath.Join(destination, "original")); string(data) != "kept" {
		t.Fatal("failed activation lost the original bundle")
	}
}

func TestSkillsUpgradeDoesNotFollowExistingFileSymlink(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside.txt")
	if err := os.WriteFile(outside, []byte("outside remains unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "skills", "obstudio")
	if err := os.MkdirAll(filepath.Join(destination, "otel-audit"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(destination, "otel-audit", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	update, err := stageSkillsInstall(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer update.close()
	if err := extractFS(fstest.MapFS{"otel-audit/SKILL.md": {Data: []byte("bundled")}}, update.path); err != nil {
		t.Fatal(err)
	}
	if _, err := update.commit(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(outside); string(data) != "outside remains unchanged" {
		t.Fatal("upgrade wrote through an existing symlink")
	}
}

func TestInstallTargetsContinueAfterMiddleFailure(t *testing.T) {
	var attempted []string
	err := runInstallTargetsWith([]string{"codex", "claude-code", "cursor"}, "http://127.0.0.1:3000/mcp", func(target, _ string) error {
		attempted = append(attempted, target)
		if target == "claude-code" {
			return errors.New("test integration unavailable")
		}
		return nil
	})
	if !reflect.DeepEqual(attempted, []string{"codex", "claude-code", "cursor"}) || err == nil || !strings.Contains(err.Error(), "claude-code") {
		t.Fatal(attempted, err)
	}
}

func TestCodexUpgradePreservesForeignTablesInsideManagedMarkers(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.toml")
	literal := "instructions = '''\n# BEGIN OBSTUDIO MCP CONFIG\n[mcp_servers.obstudio]\nurl = \"literal, not a server\"\n# END OBSTUDIO MCP CONFIG\n'''\n"
	foreign := "[mcp_servers.unrelated]\ncommand = \"other-agent\"\n\n[mcp_servers.unrelated.env]\nSETTING = \"keep\"\n"
	initial := literal + codexManagedBlockStart + "\n[mcp_servers.obstudio]\nurl = \"http://127.0.0.1:17900/mcp\"\n\n" + foreign + codexManagedBlockEnd + "\n"
	if err := os.WriteFile(config, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{"http://127.0.0.1:3000/mcp", "http://127.0.0.1:3001/mcp"} {
		if err := upsertCodexMCPServer(config, codexMCPServer{URL: endpoint}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, literal) || !strings.Contains(text, foreign) || strings.Contains(text, ":17900") {
			t.Fatal("upgrade changed unrelated configuration or retained the old endpoint")
		}
		code, err := codexTOMLCodeLines(strings.Split(text, "\n"))
		if err != nil || strings.Count(strings.Join(code, "\n"), "[mcp_servers.obstudio]") != 1 || !strings.Contains(text, "url = \""+endpoint+"\"") {
			t.Fatal("managed server was not updated exactly once", err)
		}
	}
}

func TestCodexUpgradeRejectsUnterminatedConfigWithoutWriting(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.toml")
	initial := "instructions = '''\nunfinished"
	if err := os.WriteFile(config, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	if err := upsertCodexMCPServer(config, codexMCPServer{Command: "obstudio"}); err == nil {
		t.Fatal("expected invalid configuration to remain unchanged")
	}
	data, err := os.ReadFile(config)
	if err != nil || string(data) != initial {
		t.Fatal("invalid configuration was changed", err)
	}
}
