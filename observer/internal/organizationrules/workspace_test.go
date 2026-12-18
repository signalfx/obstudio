package organizationrules

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceKeepsAnAbsoluteDirectoryAfterWorkingDirectoryChanges(t *testing.T) {
	for _, selected := range []string{"", "studio"} {
		t.Run("root="+selected, func(t *testing.T) {
			t.Chdir(t.TempDir())
			base, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(base, selected)
			if err := os.MkdirAll(filepath.Join(directory, ".obstudio"), 0700); err != nil {
				t.Fatal(err)
			}
			data := []byte("apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: G-PRIVACY\n    text: Never log credentials\n    review: agent\n")
			path := filepath.Join(directory, filepath.FromSlash(ProjectPath))
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			workspace := NewWorkspace(selected)
			t.Chdir(t.TempDir())
			doc, err := workspace.Read()
			if err != nil || !doc.Exists || doc.Path != path || doc.YAML != string(data) || len(doc.Diagnostics) != 0 {
				t.Fatalf("rules directory changed: %+v, %v", doc, err)
			}
		})
	}
}

func TestWorkspaceReportsAnUnresolvableDirectory(t *testing.T) {
	workspace := &Workspace{Root: t.TempDir(), rootErr: os.ErrNotExist}
	if _, err := workspace.Directory(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lost the startup directory error")
	}
	if _, err := workspace.Read(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read rules relative to a later working directory")
	}
}

func TestWorkspaceReloadsAndContainsRules(t *testing.T) {
	root := t.TempDir()
	w := NewWorkspace(root)
	if doc, err := w.Read(); err != nil || doc.Exists {
		t.Fatalf("missing: %+v %v", doc, err)
	}
	data, _ := os.ReadFile("testdata/rules.yaml")
	if err := os.Mkdir(filepath.Join(root, ".obstudio"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, filepath.FromSlash(ProjectPath))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if doc, err := w.Read(); err != nil || doc.File == nil || doc.Hash != Digest(data) {
		t.Fatalf("loaded: %+v %v", doc, err)
	}
	if err := os.WriteFile(path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if doc, err := w.Read(); err != nil || len(doc.Diagnostics) == 0 {
		t.Fatalf("invalid: %+v %v", doc, err)
	}
	_ = os.Remove(path)
	outside := filepath.Join(t.TempDir(), "rules.yaml")
	_ = os.WriteFile(outside, data, 0600)
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Read(); err == nil {
		t.Fatal("followed rules outside Studio workspace")
	}
}

func TestRuleFieldDiagnostics(t *testing.T) {
	data, _ := os.ReadFile("testdata/rules.yaml")
	invalid := []byte(strings.Replace(string(data), "unit: s", "unit: 10", 1))
	d := Inspect(invalid)
	found := false
	for _, diagnostic := range d.Diagnostics {
		if diagnostic.Rule == "HTTP-DURATION" && diagnostic.Field == "check.unit" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing useful field diagnostic: %+v", d.Diagnostics)
	}
}
