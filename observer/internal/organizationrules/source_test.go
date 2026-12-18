package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type testSourceAdapter struct {
	revision string
	names    []string
	failure  error
}

func (s testSourceAdapter) Revision(context.Context, string) (string, error) {
	return s.revision, s.failure
}
func (s testSourceAdapter) Files(context.Context, string) ([]string, error) {
	return s.names, s.failure
}
func (s testSourceAdapter) ValidateRevision(revision string) error {
	if revision != s.revision {
		return errors.New("revision differs from source export")
	}
	return s.failure
}
func (s testSourceAdapter) RequireClean(context.Context, string) error { return s.failure }

func TestSourceAdapterSupportsExportedSourceWithoutGit(t *testing.T) {
	root := t.TempDir()
	data := []byte("package application\n")
	if err := os.WriteFile(filepath.Join(root, "source.go"), data, 0600); err != nil {
		t.Fatal(err)
	}
	adapter := testSourceAdapter{revision: "change/4123", names: []string{"source.go"}}
	ctx := WithSourceAdapter(context.Background(), adapter)
	identity, revision, err := CodeIdentity(ctx, root)
	if err != nil || revision != adapter.revision {
		t.Fatalf("export identity: %s %s %v", identity, revision, err)
	}
	encoded, _ := json.Marshal([]EvidenceFile{{Path: "source.go", SHA256: Digest(data)}})
	if identity != Digest(encoded) {
		t.Fatal("source export and submitted evidence use different codeHash values")
	}
	files, err := guidanceSource(ctx, root)
	if err != nil || files["source.go"] != string(data) {
		t.Fatalf("review used a different source inventory: %v %v", files, err)
	}
	if err := ValidateSourceRevision(ctx, adapter.revision); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSourceRevision(ctx, "another-change"); err == nil {
		t.Fatal("mismatched source revision accepted")
	}
	if err := os.WriteFile(filepath.Join(root, "source.go"), []byte("package changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, _, err := CodeIdentity(ctx, root)
	if err != nil || changed == identity {
		t.Fatalf("source content change was not bound: %v", err)
	}
}

func TestSourceAdapterFailureDoesNotAffectDefaultGit(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "baseline"}} {
		command := exec.Command("git", args...)
		command.Dir = root
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", output, err)
		}
	}
	ctx := context.Background()
	before, revision, err := CodeIdentity(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	failed := WithSourceAdapter(ctx, testSourceAdapter{failure: errors.New("source integration unavailable")})
	if _, _, err := CodeIdentity(failed, root); err == nil || !strings.Contains(err.Error(), "source integration unavailable") {
		t.Fatalf("failed adapter silently fell back: %v", err)
	}
	if err := RequireCleanSource(failed, root); err == nil {
		t.Fatal("failed source validation accepted")
	}
	missing := WithSourceAdapter(ctx, nil)
	if _, _, err := CodeIdentity(missing, root); !errors.Is(err, errSourceAdapterUnavailable) {
		t.Fatalf("missing selected adapter fell back to Git: %v", err)
	}
	if err := ValidateSourceRevision(missing, revision); !errors.Is(err, errSourceAdapterUnavailable) {
		t.Fatalf("missing selected adapter accepted revision: %v", err)
	}
	var absent *testSourceAdapter
	if _, _, err := CodeIdentity(WithSourceAdapter(ctx, absent), root); !errors.Is(err, errSourceAdapterUnavailable) {
		t.Fatalf("typed-nil source adapter was not isolated: %v", err)
	}
	after, current, err := CodeIdentity(ctx, root)
	if err != nil || before != after || revision != current {
		t.Fatalf("failed adapter affected default Git: %v", err)
	}
	if err := RequireCleanSource(ctx, root); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSourceRevision(ctx, revision); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSourceRevision(ctx, "change/4123"); err == nil {
		t.Fatal("Git accepted a non-Git revision")
	}
	if err := os.WriteFile(filepath.Join(root, "unexpected.go"), []byte("package application\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RequireCleanSource(ctx, root); err == nil {
		t.Fatal("Git accepted untracked application source")
	}
	currentHash, _, err := CodeIdentity(ctx, root)
	encoded, _ := json.Marshal([]EvidenceFile{{Path: "unexpected.go", SHA256: Digest([]byte("package application\n"))}})
	if err != nil || currentHash != Digest(encoded) {
		t.Fatalf("default Git and source export use different codeHash values: %v", err)
	}

}

func TestSourceAdapterRejectsEmptyRevisionAndUnsafeFiles(t *testing.T) {
	root := t.TempDir()
	for _, adapter := range []testSourceAdapter{
		{},
		{revision: "export-1", names: []string{"../outside.go"}},
	} {
		if _, _, err := CodeIdentity(WithSourceAdapter(context.Background(), adapter), root); err == nil {
			t.Fatalf("invalid source adapter accepted: %+v", adapter)
		}
	}
}

func TestSourceLinksExcludeReportAndPolicyContents(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{".observe", ".obstudio", ".git"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "data"), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("package app\n"), 0600); err != nil {
		t.Fatal(err)
	}
	names := []string{"app.go"}
	for index, target := range []string{".observe", ".obstudio/data", ".git/data"} {
		name := fmt.Sprintf("alias-%d", index)
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		names = append(names, name)
	}
	for index, metadata := range []string{".observe", ".obstudio", ".git"} {
		name := fmt.Sprintf("directory-alias-%d", index)
		if err := os.Symlink(metadata, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		names = append(names, name+"/data")
	}
	if err := os.Mkdir(filepath.Join(root, "source"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "source", "main.go"), []byte("package application\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("source", filepath.Join(root, "source-alias")); err != nil {
		t.Fatal(err)
	}
	names = append(names, "source-alias/main.go")
	ctx := WithSourceAdapter(context.Background(), testSourceAdapter{revision: "export-1", names: names})
	before, _, err := CodeIdentity(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".observe", ".obstudio", ".git"} {
		if err := os.WriteFile(filepath.Join(root, name, "data"), []byte("after"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	after, _, err := CodeIdentity(ctx, root)
	if err != nil || before != after {
		t.Fatalf("report or policy alias changed codeHash: %v", err)
	}
	files, err := guidanceSource(ctx, root)
	if err != nil || len(files) != 2 || files["app.go"] == "" || files["source-alias/main.go"] == "" {
		t.Fatalf("review included metadata aliases or rejected valid source: %v %v", files, err)
	}
	if err := os.WriteFile(filepath.Join(root, "source", "main.go"), []byte("package changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	changed, _, err := CodeIdentity(ctx, root)
	if err != nil || changed == after {
		t.Fatal("valid source directory alias was excluded from codeHash", changed, err)
	}
}

func TestSourceMetadataAliasesFollowFilesystemIdentity(t *testing.T) {
	root := t.TempDir()
	opened, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	for _, metadata := range []string{".git", ".observe", ".obstudio"} {
		t.Run(metadata, func(t *testing.T) {
			if err := os.Mkdir(filepath.Join(root, metadata), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, metadata, "data"), []byte("metadata fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			alias := strings.ToUpper(metadata)
			original, err := os.Stat(filepath.Join(root, metadata))
			if err != nil {
				t.Fatal(err)
			}
			aliasInfo, err := os.Stat(filepath.Join(root, alias))
			excluded := err == nil && os.SameFile(original, aliasInfo)
			if os.IsNotExist(err) {
				if err := os.Mkdir(filepath.Join(root, alias), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, alias, "data"), []byte("distinct application source"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			_, got, err := SourceFileInfo(opened, filepath.Join(alias, "data"))
			if err != nil || got != excluded {
				t.Fatalf("metadata identity mismatch for %s: excluded=%v, want %v; %v", alias, got, excluded, err)
			}
		})
	}
}

func TestDirectorySourceLinksDoNotWalkTheTreeAgain(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("package app\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", ".observe"} {
		if err := os.Symlink(".", filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	_, excluded, err := SourceFileInfo(opened, ".")
	opened.Close()
	if err != nil || excluded {
		t.Fatal("metadata link excluded the application directory", excluded, err)
	}
	ctx := WithSourceAdapter(context.Background(), testSourceAdapter{revision: "export-1", names: []string{"a", "b", "app.go"}})
	before, _, err := CodeIdentity(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := guidanceSource(ctx, root)
	if err != nil || len(files) != 1 || files["app.go"] == "" {
		t.Fatalf("directory alias prevented source review: %v %v", files, err)
	}
	if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("package changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after, _, err := CodeIdentity(ctx, root)
	if err != nil || before == after {
		t.Fatalf("real source changes were lost: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("app.go", filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	retargeted, _, err := CodeIdentity(ctx, root)
	if err != nil || retargeted == after {
		t.Fatalf("link target change was lost: %v", err)
	}
}

func TestCodeHashUsesSortedPathsAndContentsForThousandFiles(t *testing.T) {
	root := t.TempDir()
	names := make([]string, 1000)
	expected := make([]EvidenceFile, len(names))
	for i := range names {
		name := fmt.Sprintf("source-%04d.go", i)
		data := []byte(fmt.Sprintf("package app\n// file %d\n", i))
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		names[len(names)-1-i] = name
		expected[i] = EvidenceFile{Path: name, SHA256: Digest(data)}
	}
	ctx := WithSourceAdapter(context.Background(), testSourceAdapter{revision: "export-1", names: names})
	before, _, err := CodeIdentity(ctx, root)
	encoded, _ := json.Marshal(expected)
	if err != nil || before != Digest(encoded) {
		t.Fatalf("source identity differs from sorted path and content hashes: %v", err)
	}
	if err := os.Chmod(filepath.Join(root, "source-0000.go"), 0755); err != nil {
		t.Fatal(err)
	}
	after, _, err := CodeIdentity(ctx, root)
	if err != nil || before != after {
		t.Fatalf("executable flag changed source identity: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "source-0999.go"), []byte("package changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	after, _, err = CodeIdentity(ctx, root)
	if err != nil || before == after {
		t.Fatalf("content change retained source identity: %v", err)
	}
}

func TestDanglingSourceLinksBindTextAndLaterContent(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.go"), []byte("package app\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "web"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"linked.go": "pending.go", "web/static": "../dist"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	ctx := WithSourceAdapter(context.Background(), testSourceAdapter{revision: "export-1", names: []string{"app.go", "linked.go", "web/static"}})
	before, _, err := CodeIdentity(ctx, root)
	if err != nil {
		t.Fatal("dangling in-root link prevented identity", err)
	}
	files, err := guidanceSource(ctx, root)
	if err != nil || len(files) != 1 || files["app.go"] == "" {
		t.Fatal("dangling content prevented available source review", files, err)
	}
	if err := os.Remove(filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("later.go", filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	retargeted, _, err := CodeIdentity(ctx, root)
	if err != nil || retargeted == before {
		t.Fatal("dangling link text was not bound", err)
	}
	if err := os.WriteFile(filepath.Join(root, "later.go"), []byte("package later\n"), 0600); err != nil {
		t.Fatal(err)
	}
	available, _, err := CodeIdentity(ctx, root)
	if err != nil || available == retargeted {
		t.Fatal("newly available target content was not bound", err)
	}
	files, err = guidanceSource(ctx, root)
	if err != nil || files["linked.go"] != "package later\n" {
		t.Fatal("newly available source was not reviewed", files, err)
	}
	if err := os.Remove(filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../missing-outside.go", filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CodeIdentity(ctx, root); err == nil {
		t.Fatal("dangling external escape was accepted")
	}
}

func TestRuntimeSourceDigestReusesUnchangedFiles(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "source.go")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	adapter := &testSourceAdapter{revision: "revision", names: []string{"source.go"}}
	ctx := WithSourceAdapter(context.Background(), adapter)
	digests := make(sourceDigests)
	_, first, _, err := sourceIdentity(ctx, directory, digests)
	if err != nil {
		t.Fatal(err)
	}
	cached, cacheAvailable := digests["source.go"]
	_, repeated, _, err := sourceIdentity(ctx, directory, digests)
	if err != nil || repeated != first {
		t.Fatalf("unchanged source identity = %q, want %q (%v)", repeated, first, err)
	}
	if cacheAvailable && digests["source.go"].info != cached.info {
		t.Fatal("unchanged file was hashed again")
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	// A same-size edit that restores mtime still changes the file's status
	// timestamp. The runtime must produce the same identity as a fresh hash.
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	_, changed, _, err := sourceIdentity(ctx, directory, digests)
	fresh, _, freshErr := CodeIdentity(ctx, directory)
	if err != nil || freshErr != nil || changed == first || changed != fresh {
		t.Fatalf("cached identity failed to observe edit: cached=%q fresh=%q before=%q errors=%v, %v", changed, fresh, first, err, freshErr)
	}

	if err := os.WriteFile(filepath.Join(directory, "new.go"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	adapter.names = append(adapter.names, "new.go")
	_, added, _, err := sourceIdentity(ctx, directory, digests)
	if err != nil || added == changed {
		t.Fatalf("new file did not invalidate identity: %v", err)
	}
}
