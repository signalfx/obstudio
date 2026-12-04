package organizationrules

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const sourceRulesA = "apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Never log Authorization values.\n"

func sourceGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull, "GIT_AUTHOR_NAME=Rules test", "GIT_AUTHOR_EMAIL=rules@localhost", "GIT_COMMITTER_NAME=Rules test", "GIT_COMMITTER_EMAIL=rules@localhost")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
func sourceRepo(t *testing.T) (string, SourceConfig) {
	t.Helper()
	repo := t.TempDir()
	sourceGit(t, repo, "init", "-q", "-b", "approved")
	if err := os.WriteFile(filepath.Join(repo, "rules.yaml"), []byte(sourceRulesA), 0600); err != nil {
		t.Fatal(err)
	}
	sourceGit(t, repo, "add", "rules.yaml")
	sourceGit(t, repo, "commit", "-qm", "Rules A")
	return repo, SourceConfig{Mode: "remote", Repository: repo, Branch: "approved", Path: "rules.yaml"}
}
func updateSourceRepo(t *testing.T, repo, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "rules.yaml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	sourceGit(t, repo, "add", "-A")
	sourceGit(t, repo, "commit", "-qm", "Update rules")
}
func TestRulesSourceLocalSnapshot(t *testing.T) {
	w := NewWorkspace(t.TempDir())
	if err := w.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
		t.Fatal(err)
	}
	first, err := w.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.Path == w.RootPath(ProjectPath) || first.RulesSource.Mode != "local" {
		t.Fatalf("expected isolated local snapshot: %+v", first)
	}
	next := strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie")
	_ = w.sourceWrite(ProjectPath, []byte(next))
	raw, _ := os.ReadFile(first.Path)
	if string(raw) != sourceRulesA {
		t.Fatal("local update altered in-flight run")
	}
	second, err := w.Resolve(context.Background())
	if err != nil || second.Hash == first.Hash {
		t.Fatalf("next local run did not load new rules: %v", err)
	}
	selected, err := w.SelectSource(context.Background(), SourceConfig{Mode: "local"}, "")
	if err != nil || selected.RulesSource == nil || selected.RulesSource.Mode != "local" || selected.RulesSource.Path != w.RootPath(ProjectPath) {
		t.Fatal("source selection lost local origin", selected.RulesSource, err)
	}
}
func TestRulesSourceRemoteSnapshotAndNextRun(t *testing.T) {
	repo, cfg := sourceRepo(t)
	w := NewWorkspace(t.TempDir())
	_ = w.sourceWrite(ProjectPath, []byte(sourceRulesA))
	if err := w.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	before, err := w.ReadStatus()
	if err != nil || before.Exists {
		t.Fatal("display read fetched remote", err)
	}
	first, err := w.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.RulesSource.RulesCommit != sourceGit(t, repo, "rev-parse", "HEAD") || first.RulesSource.Mode != "remote" {
		t.Fatal("missing remote provenance")
	}
	updateSourceRepo(t, repo, strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie"))
	raw, _ := os.ReadFile(first.Path)
	if string(raw) != sourceRulesA {
		t.Fatal("remote update changed active execution copy")
	}
	status, err := w.ReadStatus()
	if err != nil || status.Hash != first.Hash {
		t.Fatal("UI read fetched a newer version", err)
	}
	second, err := w.Resolve(context.Background())
	if err != nil || second.Hash == first.Hash || second.Path == first.Path {
		t.Fatalf("next run did not fetch new rules: %v", err)
	}
	local, _ := w.Read()
	if local.YAML != sourceRulesA {
		t.Fatal("remote mode overwrote local rules")
	}
	// Remove the remote after loading: consuming an existing execution copy still works.
	moved := repo + "-offline"
	if err = os.Rename(repo, moved); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(moved, repo)
	if raw, err = os.ReadFile(second.Path); err != nil || Digest(raw) != second.Hash {
		t.Fatal("run depended on remote after initial load")
	}
	if _, err = w.Resolve(context.Background()); err == nil {
		t.Fatal("unavailable remote silently reused cache")
	}
	if _, err = w.ReadStatus(); err != nil {
		t.Fatal("unavailable remote broke cached display", err)
	}
	if err = w.SetSource(SourceConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Resolve(context.Background()); err != nil {
		t.Fatal("failed remote prevented later local run", err)
	}
}
func TestRulesSourceInvalidRemotePreservesCache(t *testing.T) {
	repo, cfg := sourceRepo(t)
	w := NewWorkspace(t.TempDir())
	_ = w.SetSource(cfg)
	first, err := w.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	updateSourceRepo(t, repo, "rules: [broken\n")
	if _, err = w.Resolve(context.Background()); err == nil {
		t.Fatal("invalid remote passed")
	}
	cached, err := w.ReadStatus()
	if err != nil || cached.Hash != first.Hash || cached.SourceError == "" {
		t.Fatalf("last valid cache or error lost: %+v %v", cached, err)
	}
}
func TestRulesSourceSameContentAtNewCommit(t *testing.T) {
	repo, cfg := sourceRepo(t)
	w := NewWorkspace(t.TempDir())
	_ = w.SetSource(cfg)
	a, err := w.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(repo, "README"), []byte("Unrelated change"), 0600)
	sourceGit(t, repo, "add", "README")
	sourceGit(t, repo, "commit", "-qm", "Other file")
	b, err := w.Resolve(context.Background())
	if err != nil || a.Hash != b.Hash || a.RulesSource.RulesCommit == b.RulesSource.RulesCommit {
		t.Fatal("content validity and repository commit conflated", err)
	}
}
func TestRulesSourceConfigValidation(t *testing.T) {
	for _, cfg := range []SourceConfig{{Mode: "other"}, {Mode: "remote", Repository: "ext::run-command", Branch: "main", Path: "rules.yaml"}, {Mode: "remote", Repository: "https://user:secret@example.test/repo", Branch: "main", Path: "rules.yaml"}, {Mode: "remote", Repository: "https://example.test/repo?token=secret", Branch: "main", Path: "rules.yaml"}, {Mode: "remote", Repository: "https://example.test/repo", Branch: "main", Path: "../rules.yaml"}, {Mode: "local", Repository: "https://example.test/repo"}} {
		if err := NewWorkspace(t.TempDir()).SetSource(cfg); err == nil {
			t.Fatalf("invalid config accepted: %+v", cfg)
		}
	}
}
func TestRulesSourceMissingAndSymlink(t *testing.T) {
	repo, cfg := sourceRepo(t)
	w := NewWorkspace(t.TempDir())
	cfg.Path = "absent.yaml"
	_ = w.SetSource(cfg)
	if _, err := w.Resolve(context.Background()); err == nil {
		t.Fatal("missing file passed")
	}
	cfg.Path = "rules.yaml"
	cfg.Branch = "absent"
	_ = w.SetSource(cfg)
	if _, err := w.Resolve(context.Background()); err == nil {
		t.Fatal("missing branch passed")
	}
	cfg.Branch = "approved"
	_ = w.SetSource(cfg)
	_ = os.Remove(filepath.Join(repo, "rules.yaml"))
	if err := os.Symlink("README", filepath.Join(repo, "rules.yaml")); err != nil {
		t.Skip(err)
	}
	sourceGit(t, repo, "add", "-A")
	sourceGit(t, repo, "commit", "-qm", "Symlink")
	if _, err := w.Resolve(context.Background()); err == nil {
		t.Fatal("symlink passed")
	}
}

func TestRulesSourceStatusRetainsFailureForChangedBranch(t *testing.T) {
	_, cfg := sourceRepo(t)
	w := NewWorkspace(t.TempDir())
	_ = w.SetSource(cfg)
	if _, err := w.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg.Branch = "missing"
	_ = w.SetSource(cfg)
	if _, err := w.Resolve(context.Background()); err == nil {
		t.Fatal("missing branch passed")
	}
	status, err := w.ReadStatus()
	if err != nil || status.SourceError == "" || status.SourceConfig.Branch != "missing" || status.Exists {
		t.Fatalf("status lost failed branch or displayed another source: %+v %v", status, err)
	}
}
