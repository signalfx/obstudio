package organizationrules

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLocalGoBuildUsesSourceInsteadOfPrebuiltCommand(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "go.mod"), []byte("module source-build-fixture\n\ngo 1.25.0\n"), 0600)
	source := filepath.Join(root, "main.go")
	_ = os.WriteFile(source, []byte("package main\nfunc main(){println(\"first\")}\n"), 0600)
	config := RuntimeConfig{TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}
	input := ApplicationInput{GoPackage: ".", Command: []string{"stale-prebuilt-executable"}}
	first, cleanup, err := prepareGoApplication(context.Background(), root, input, config)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if first.Command[0] == input.Command[0] || first.artifact == "" {
		t.Fatal("reused unbound prebuilt command")
	}
	_ = os.WriteFile(source, []byte("package main\nfunc main(){println(\"repaired source\")}\n"), 0600)
	second, cleanupSecond, err := prepareGoApplication(context.Background(), root, input, config)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanupSecond()
	if first.artifact == second.artifact {
		t.Fatal("source repair did not change the application artifact")
	}
	if _, _, err := prepareGoApplication(context.Background(), root, ApplicationInput{Command: first.Command}, config); err == nil || !strings.Contains(err.Error(), "prebuilt") {
		t.Fatal("accepted stale executable without source build inputs", err)
	}
	if _, _, err := prepareGoApplication(context.Background(), root, ApplicationInput{GoPackage: "../outside"}, config); err == nil {
		t.Fatal("built outside the audited application")
	}
}
