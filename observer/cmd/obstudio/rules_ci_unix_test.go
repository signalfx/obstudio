//go:build !windows

package main

import (
	"bytes"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func TestRulesCIInterruptHelper(t *testing.T) {
	if os.Getenv("OBSTUDIO_TEST_CI_INTERRUPT") != "1" {
		return
	}
	ruletest.InstallFromEnvironment(t)
	os.Args = []string{"obstudio", "rules", "ci", "--candidate", os.Getenv("CI_TEST_CANDIDATE"), "--protected-root", os.Getenv("CI_TEST_PROTECTED"), "--revision", os.Getenv("CI_TEST_REVISION")}
	main()
	os.Exit(0)
}

func TestRulesCIInterruptCancelsRemoteFetch(t *testing.T) {
	project, protected, revision := basicCIFixture(t)
	started := make(chan struct{}, 1)
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	if err := organizationrules.NewWorkspace(protected).SetSource(organizationrules.SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/standards.yaml"}); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestRulesCIInterruptHelper$")
	command.Env = append(os.Environ(), "OBSTUDIO_TEST_CI_INTERRUPT=1", "CI_TEST_CANDIDATE="+project, "CI_TEST_PROTECTED="+protected, "CI_TEST_REVISION="+revision)
	command.Env = append(command.Env, ruletest.ServerEnv(server)...)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill() })
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		_ = command.Process.Kill()
		_ = command.Wait()
		t.Fatal("CI did not fetch the remote rules", output.String())
	}
	if err := command.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		if err == nil || strings.Contains(output.String(), `"status": "PASS"`) {
			t.Fatal("interrupted CI accepted the reports", err, output.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("CI did not cancel the remote fetch")
	}
}
