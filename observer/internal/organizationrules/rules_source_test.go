package organizationrules

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

const sourceRulesA = "apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Never log Authorization values.\n"

func TestRulesRunAndCacheStayWithinWorkspace(t *testing.T) {
	for _, child := range []string{"rules-runs", "rules-cache"} {
		t.Run(child, func(t *testing.T) {
			w := NewWorkspace(t.TempDir())
			if err := w.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			if err := os.Symlink(outside, w.RootPath(".obstudio/"+child)); err != nil {
				t.Skip("directory symlinks unavailable:", err)
			}
			if child == "rules-cache" {
				server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(sourceRulesA)) }))
				defer server.Close()
				if err := w.SetSource(SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/rules.yaml"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := w.Resolve(context.Background()); err == nil {
				t.Error("execution used metadata outside the workspace")
			}
			entries, err := os.ReadDir(outside)
			if err != nil || len(entries) != 0 {
				t.Fatal("source resolution wrote outside the workspace", entries, err)
			}
		})
	}
}

func TestRulesSnapshotSupportsSelectedWorkspaceAlias(t *testing.T) {
	directory := t.TempDir()
	alias := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(directory, alias); err != nil {
		t.Skip("directory symlinks unavailable:", err)
	}
	w := NewWorkspace(alias)
	if err := w.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
		t.Fatal(err)
	}
	doc, err := w.Resolve(context.Background())
	if err != nil || !doc.Exists {
		t.Fatal("selected workspace alias failed", err)
	}
	data, err := os.ReadFile(doc.Path)
	if err != nil || string(data) != sourceRulesA {
		t.Fatal("execution snapshot differs from saved rules", err)
	}
}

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
func TestRulesSnapshotConcurrentReuse(t *testing.T) {
	w := NewWorkspace(t.TempDir())
	raw := []byte(sourceRulesA)
	const count = 8
	type result struct {
		doc Document
		err error
	}
	results := make(chan result, count)
	for range count {
		go func() {
			doc, err := w.Snapshot(raw, &RulesSource{Mode: "local", Path: ProjectPath, FetchedAt: time.Now().UTC()})
			results <- result{doc, err}
		}()
	}
	first := <-results
	if first.err != nil {
		t.Fatal(first.err)
	}
	for range count - 1 {
		next := <-results
		if next.err != nil || next.doc.Path != first.doc.Path || next.doc.RulesSource.FetchedAt != first.doc.RulesSource.FetchedAt {
			t.Errorf("expected one complete shared snapshot: %v", next.err)
		}
	}
	entries, err := os.ReadDir(w.RootPath(".obstudio/rules-runs"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("snapshot count is %d: %v", len(entries), err)
	}
	if err := os.WriteFile(first.doc.Path, []byte("corrupt snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Snapshot(raw, first.doc.RulesSource); err == nil {
		t.Fatal("an altered snapshot was reused")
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
	unchanged, err := w.Resolve(context.Background())
	if err != nil || unchanged.Path != first.Path || unchanged.RulesSource.FetchedAt != first.RulesSource.FetchedAt {
		t.Fatal("the same verified remote revision did not reuse its saved execution copy", err)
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

func TestSelectRemoteSourceRefreshesStatusWithReusedSnapshot(t *testing.T) {
	_, cfg := sourceRepo(t)
	w := NewWorkspace(t.TempDir())
	ctx := context.Background()
	first, err := w.SelectSource(ctx, cfg, "")
	if err != nil || first.SourceError != "" || first.RulesSource == nil {
		t.Fatalf("select remote source: %v, %s", err, first.SourceError)
	}
	second, err := w.SelectSource(ctx, cfg, "")
	if err != nil || second.SourceError != "" || second.RulesSource == nil {
		t.Fatalf("reload remote source: %v, %s", err, second.SourceError)
	}
	if second.Path != first.Path {
		t.Fatal("the unchanged source did not reuse its snapshot")
	}
	status, err := w.ReadStatus()
	if err != nil || status.RulesSource == nil {
		t.Fatalf("read active rules: %v", err)
	}
	if !second.RulesSource.FetchedAt.After(first.RulesSource.FetchedAt) || !status.RulesSource.FetchedAt.Equal(second.RulesSource.FetchedAt) {
		t.Fatalf("old fetch time after reload: first %v, second %v, status %v", first.RulesSource.FetchedAt, second.RulesSource.FetchedAt, status.RulesSource.FetchedAt)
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
	if err != nil || a.Hash != b.Hash || a.Path == b.Path || a.RulesSource.RulesCommit == b.RulesSource.RulesCommit {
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

func TestSourceSelectionCommitWaitsForOtherWriters(t *testing.T) {
	w := NewWorkspace(t.TempDir())
	if err := w.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
		t.Fatal(err)
	}
	if err := w.SetSource(SourceConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(w.RootPath(".obstudio/rules-source.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := sourceLock(lock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := NewWorkspace(w.Root).SelectSource(ctx, SourceConfig{Mode: "local"}, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("selection ignored another writer: %v", err)
	}
	cfg := SourceConfig{Mode: "remote", URL: "https://standards.example/rules.yaml"}
	if err := w.sourceWrite(SourceConfigPath, []byte(`{"mode":"remote","url":"https://standards.example/rules.yaml"}`)); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel2()
	if _, err := NewWorkspace(w.Root).activateSource(ctx2, cfg, []byte(sourceRulesA), RulesSource{Mode: "remote", Path: cfg.URL}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("activation ignored another writer: %v", err)
	}
	if _, err := os.Stat(w.RootPath(".obstudio/rules-cache/active.json")); !os.IsNotExist(err) {
		t.Fatalf("uncommitted activation wrote the cache: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := NewWorkspace(w.Root).SetSource(SourceConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	selected, err := w.ReadStatus()
	if err != nil || !selected.Exists || selected.SourceConfig.Mode != "local" {
		t.Fatalf("later writer did not recover: %+v %v", selected, err)
	}
}

func TestRulesSourceGitRejectsOversizedOutputBeforeParsing(t *testing.T) {
	repo, cfg := sourceRepo(t)
	w := NewWorkspace(t.TempDir())
	if err := w.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	original, err := w.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	updateSourceRepo(t, repo, sourceRulesA+"#"+strings.Repeat("x", MaxBytes))
	if _, err := w.Resolve(context.Background()); err == nil || !strings.Contains(err.Error(), "Git rules retrieval failed") {
		t.Fatalf("oversized Git output reached rules parsing: %v", err)
	}
	cached, err := w.ReadStatus()
	if err != nil || !cached.Exists || cached.Hash != original.Hash {
		t.Fatalf("oversized output replaced valid rules: %+v %v", cached, err)
	}
	updateSourceRepo(t, repo, strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie"))
	next, err := w.Resolve(context.Background())
	if err != nil || next.Hash == original.Hash {
		t.Fatalf("oversized output prevented recovery: %+v %v", next, err)
	}
}
