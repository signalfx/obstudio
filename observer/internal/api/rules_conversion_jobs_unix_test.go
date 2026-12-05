//go:build !windows

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestRulesConversionJobCancelStopsNativeAgent(t *testing.T) {
	root := t.TempDir()
	w := organizationrules.NewWorkspace(root)
	w.SetConversion(organizationrules.Conversion{Original: "Previous document", YAML: "previous draft"})
	agents := t.TempDir()
	marker := filepath.Join(agents, "started")
	t.Setenv("PATH", agents)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CONVERSION_TEST_MARKER", marker)
	script := "#!/bin/sh\n/bin/cat >/dev/null\necho $$ > \"$CONVERSION_TEST_MARKER\"\n/bin/sleep 30 & wait\n"
	if err := os.WriteFile(filepath.Join(agents, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, w)
	call := func(method, path, body string) rulesConversionJob {
		t.Helper()
		r := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules/"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		rw := httptest.NewRecorder()
		mux.ServeHTTP(rw, r)
		if rw.Code >= 400 {
			t.Fatal(rw.Code, rw.Body.String())
		}
		var job rulesConversionJob
		if err := json.Unmarshal(rw.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
		return job
	}
	job := call("POST", "jobs", `{"action":"convert","input":{"agent":"codex","source":{"name":"Policy","format":"text","content":"Never log credentials"}}}`)
	t.Cleanup(func() { call("POST", "jobs/cancel?id="+job.ID, `{}`) })
	deadline := time.Now().Add(3 * time.Second)
	var pid int
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(marker); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("native agent did not start")
	}
	call("POST", "jobs/cancel?id="+job.ID, `{}`)
	for time.Now().Before(deadline) {
		if next := call("GET", "jobs?id="+job.ID, ""); next.State == "canceled" {
			if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
				t.Fatal("native agent survived cancellation", err)
			}
			if prior := w.Conversion(); prior == nil || prior.YAML != "previous draft" {
				t.Fatal("canceled conversion replaced previous draft", prior)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not confirm native agent shutdown")
}
