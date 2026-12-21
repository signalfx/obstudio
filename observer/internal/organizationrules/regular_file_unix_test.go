//go:build unix

package organizationrules

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRulesSourceStateReadersDoNotWaitForFIFO(t *testing.T) {
	if directory := os.Getenv("OBSTUDIO_TEST_SOURCE_FIFO_DIRECTORY"); directory != "" {
		w := NewWorkspace(directory)
		if reader := os.Getenv("OBSTUDIO_TEST_SOURCE_FIFO_READER"); reader == "config" {
			if _, err := w.SourceConfig(); err == nil || !strings.Contains(err.Error(), "regular file") {
				t.Fatal("source config did not reject a FIFO", err)
			}
		} else if reader == "error" {
			if _, err := w.ReadStatus(); err != nil {
				t.Fatal("unreadable optional error state prevented status", err)
			}
			if err := w.SetSource(SourceConfig{Mode: "local"}); err != nil {
				t.Fatal("unreadable optional state prevented source repair", err)
			}
		} else if _, err := w.ReadStatus(); err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatal("cached source state did not reject a FIFO", err)
		}
		return
	}
	for _, reader := range []string{"config", "manifest", "error", "blob"} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			w := NewWorkspace(directory)
			cfg := SourceConfig{Mode: "remote", Provider: "url", URL: "https://example.invalid/rules.yaml"}
			if err := w.SetSource(cfg); err != nil {
				t.Fatal(err)
			}
			hash := Digest([]byte(sourceRulesA))
			name := map[string]string{"config": SourceConfigPath, "manifest": ".obstudio/rules-cache/active.json", "error": ".obstudio/rules-cache/error.json", "blob": ".obstudio/rules-cache/blobs/" + hash + ".yaml"}[reader]
			if reader == "blob" {
				data, err := json.Marshal(sourceManifest{Hash: hash, Config: cfg})
				if err != nil {
					t.Fatal(err)
				}
				if err := w.sourceWrite(".obstudio/rules-cache/active.json", data); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(directory, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRulesSourceStateReadersDoNotWaitForFIFO$")
			cmd.Env = append(os.Environ(), "OBSTUDIO_TEST_SOURCE_FIFO_DIRECTORY="+directory, "OBSTUDIO_TEST_SOURCE_FIFO_READER="+reader)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("source state reader did not complete: %v, %s", err, output)
			}
		})
	}
}

func TestWorkspaceAndReportReadsDoNotWaitForFIFO(t *testing.T) {
	if directory := os.Getenv("OBSTUDIO_TEST_FIFO_DIRECTORY"); directory != "" {
		if os.Getenv("OBSTUDIO_TEST_FIFO_READER") == "workspace" {
			_, err := NewWorkspace(directory).Read()
			if err == nil || !strings.Contains(err.Error(), "regular file") {
				t.Fatalf("FIFO accepted: %v", err)
			}
		} else if os.Getenv("OBSTUDIO_TEST_FIFO_READER") == "report" {
			if _, err := ReadReport(filepath.Join(directory, filepath.FromSlash(ProjectPath)), directory); err == nil || !strings.Contains(err.Error(), "regular file") {
				t.Fatal("report accepted a FIFO", err)
			}
		} else {
			root, err := os.OpenRoot(directory)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			// Also exercise an open after the caller's file-type check.
			file, err := openReadOnlyFile(root, filepath.FromSlash(ProjectPath))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			info, err := file.Stat()
			if err != nil || info.Mode().IsRegular() {
				t.Fatal("not a FIFO", err)
			}
		}
		return
	}
	for _, reader := range []string{"workspace", "report", "open"} {
		t.Run(reader, func(t *testing.T) {
			directory := t.TempDir()
			name := filepath.Join(directory, filepath.FromSlash(ProjectPath))
			if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(name, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkspaceAndReportReadsDoNotWaitForFIFO$")
			cmd.Env = append(os.Environ(), "OBSTUDIO_TEST_FIFO_DIRECTORY="+directory, "OBSTUDIO_TEST_FIFO_READER="+reader)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("reader did not complete: %v, %s", err, output)
			}
		})
	}
}

func TestConnectionMetadataReadersDoNotWaitForFIFO(t *testing.T) {
	const id = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if directory := os.Getenv("OBSTUDIO_TEST_METADATA_DIRECTORY"); directory != "" {
		reader := os.Getenv("OBSTUDIO_TEST_METADATA_READER")
		store := &ConnectionStore{Root: directory}
		documents := &DocumentConnectionStore{Root: directory}
		switch reader {
		case "environment":
			if _, err := rulesChildEnvironment("", []string{"APP_HINT=retained"}); err == nil {
				t.Fatal("credential scan accepted a FIFO")
			}
		case "repository", "oauth":
			if _, err := store.Get(id); err == nil {
				t.Fatal("repository metadata accepted a FIFO")
			}
		case "repository-list", "oauth-list":
			items, err := store.List()
			if err != nil || len(items) != 0 {
				t.Fatal("invalid metadata was not isolated", err)
			}
		case "document":
			if _, err := documents.Get(id); err == nil {
				t.Fatal("document metadata accepted a FIFO")
			}
		case "document-list":
			items, err := documents.List()
			if err != nil || len(items) != 0 {
				t.Fatal("invalid document metadata was not isolated", err)
			}
		}
		return
	}
	for _, reader := range []string{"environment", "repository", "repository-list", "oauth", "oauth-list", "document", "document-list"} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			parent := directory
			if strings.HasPrefix(reader, "oauth") {
				parent = filepath.Join(parent, "oauth")
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := unix.Mkfifo(filepath.Join(parent, id+".json"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestConnectionMetadataReadersDoNotWaitForFIFO$")
			cmd.Env = append(os.Environ(), "OBSTUDIO_TEST_METADATA_DIRECTORY="+directory, "OBSTUDIO_TEST_METADATA_READER="+reader, "OBSTUDIO_RULES_CONNECTIONS_DIR="+directory)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("metadata reader did not complete: %v, %s", err, output)
			}
		})
	}
}
