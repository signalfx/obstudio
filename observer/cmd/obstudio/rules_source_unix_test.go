//go:build !windows

package main

import (
	"crypto/x509"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/agenttest"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func TestRulesResolveInterruptHelper(t *testing.T) {
	if os.Getenv("OBSTUDIO_TEST_RESOLVE_INTERRUPT") != "1" {
		return
	}
	der, err := base64.StdEncoding.DecodeString(os.Getenv("OBSTUDIO_TEST_RESOLVE_CERT"))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	ruletest.InstallTransport(t, os.Getenv("OBSTUDIO_TEST_RESOLVE_LISTENER"), cert)
	os.Args = []string{"obstudio", "rules", "resolve", "--project", os.Getenv("OBSTUDIO_TEST_RESOLVE_PROJECT"), "--required"}
	main()
	os.Exit(0)
}

func TestRulesResolveInterruptStopsRemoteDocumentAgent(t *testing.T) {
	dir := t.TempDir()
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = io.WriteString(w, "Never log credential values.")
	}))
	defer server.Close()
	workspace := organizationrules.NewWorkspace(dir)
	if err := workspace.SetSource(organizationrules.SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/policy.md", Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "agent-pid")
	agent := filepath.Join(dir, "codex")
	if err := os.WriteFile(agent, []byte(agenttest.BlockingCodex), 0700); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestRulesResolveInterruptHelper$")
	cmd.Env = append(os.Environ(), "OBSTUDIO_TEST_RESOLVE_INTERRUPT=1", "OBSTUDIO_TEST_RESOLVE_PROJECT="+dir, "OBSTUDIO_TEST_RESOLVE_LISTENER="+server.Listener.Addr().String(), "OBSTUDIO_TEST_RESOLVE_CERT="+base64.StdEncoding.EncodeToString(server.Certificate().Raw), "CONVERSION_TEST_MARKER="+marker, "OBSTUDIO_CODEX_PATH="+agent, "CODEX_HOME="+dir, "PATH="+dir)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := 0
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		if raw, readErr := os.ReadFile(marker); readErr == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("remote document conversion agent did not start")
	}
	if err = cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		if err = syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Fatal("remote document agent survived command interruption", err)
		}
		pid = 0
		if doc, readErr := workspace.Read(); readErr != nil || doc.Exists {
			t.Fatal("interrupted conversion changed active rules", readErr, doc)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Ctrl+C did not stop remote rules resolution")
	}
}
