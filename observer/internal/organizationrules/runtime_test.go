package organizationrules

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCodeIdentityTracksUncommittedChangesAndIgnoresReports(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	first, commit, err := CodeIdentity(context.Background(), root)
	if err != nil || commit == "" {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	second, _, err := CodeIdentity(context.Background(), root)
	if err != nil || first == second {
		t.Fatal("untracked source not bound", err)
	}
	if err := MergeSection(filepath.Join(root, ".observe/otel-verify.json"), "test", fmt.Sprint(time.Now())); err != nil {
		t.Fatal(err)
	}
	third, _, err := CodeIdentity(context.Background(), root)
	if err != nil || second != third {
		t.Fatal("report invalidated code identity", err)
	}
}

func TestCodeIdentityBindsSymlinkContentsAndRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "target.go"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.go", filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	first, _, err := CodeIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "target.go"), []byte("second"), 0600)
	second, _, err := CodeIdentity(context.Background(), root)
	if err != nil || first == second {
		t.Fatal("symlink target was not bound", err)
	}
	_ = os.Remove(filepath.Join(root, "linked.go"))
	outside := filepath.Join(t.TempDir(), "source.go")
	_ = os.WriteFile(outside, []byte("outside"), 0600)
	if err := os.Symlink(outside, filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CodeIdentity(context.Background(), root); err == nil {
		t.Fatal("unbound external source was accepted")
	}
}
