//go:build unix

package organizationrules

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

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
