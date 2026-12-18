//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestRulesConvertInterruptHelper(t *testing.T) {
	if os.Getenv("OBSTUDIO_TEST_RULES_INTERRUPT") != "1" {
		return
	}
	os.Args = []string{"obstudio", "rules", "convert", os.Getenv("OBSTUDIO_TEST_RULES_DOCUMENT"), "--agent", "codex"}
	main()
	os.Exit(0)
}

func TestRulesConvertInterruptStopsAgent(t *testing.T) {
	dir := t.TempDir()
	document := filepath.Join(dir, "policy.md")
	marker := filepath.Join(dir, "agent-pid")
	if err := os.WriteFile(document, []byte("Never log credential values."), 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$1" = "app-server" ]; then
	read -r initialize
	printf '%s\n' '{"id":1,"result":{}}'
	read -r initialized
	read -r config
	printf '%s\n' '{"id":2,"result":{"config":{}}}'
	read -r requirements
	printf '%s\n' '{"id":3,"result":{"requirements":null}}'
	exit
fi
/bin/cat >/dev/null
echo $$ > "$CONVERSION_TEST_MARKER"
/bin/sleep 30 & wait
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "-test.run=^TestRulesConvertInterruptHelper$")
	cmd.Env = append(os.Environ(), "OBSTUDIO_TEST_RULES_INTERRUPT=1", "OBSTUDIO_TEST_RULES_DOCUMENT="+document, "CONVERSION_TEST_MARKER="+marker, "CODEX_HOME="+dir, "PATH="+dir)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = io.Discard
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
		if raw, err := os.ReadFile(marker); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("native conversion agent did not start")
	}
	if err = cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
		var result organizationrules.Conversion
		if json.Unmarshal(output.Bytes(), &result) != nil || result.Coverage.ByOutcome["not_processed"] != 1 {
			t.Fatal("interrupt lost the unfinished conversion result", err, output.String())
		}
		if err = syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Fatal("agent survived command interruption", err)
		}
		pid = 0
	case <-time.After(3 * time.Second):
		t.Fatal("Ctrl+C did not stop conversion")
	}
}
