package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/store"
)

func TestRulesConversionJobsHoldActivityUntilWorkerEnds(t *testing.T) {
	for _, action := range []string{"convert", "source"} {
		for _, outcome := range []string{"complete", "cancel", "abandon", "panic"} {
			t.Run(action+"/"+outcome, func(t *testing.T) {
				mux := http.NewServeMux()
				var active, starts atomic.Int32
				ended, started, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
				releaseWorker := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseWorker)
				activity := RulesActivity(func() func() {
					active.Add(1)
					starts.Add(1)
					return func() { active.Add(-1); close(ended) }
				})
				lease := time.Minute
				if outcome == "abandon" {
					lease = 100 * time.Millisecond
				}
				registerRulesConversionJobsWithLease(mux, lease, activity)
				mux.HandleFunc("POST /api/organization/rules/"+action, func(w http.ResponseWriter, r *http.Request) {
					close(started)
					select {
					case <-r.Context().Done():
						return
					case <-release:
					}
					if outcome == "panic" {
						panic("worker failed")
					}
					writeSameOriginJSON(w, map[string]bool{"ok": true})
				})
				call := func(method, path, body string) rulesConversionJob {
					t.Helper()
					r := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules/"+path, strings.NewReader(body))
					r.RemoteAddr = "127.0.0.1:1234"
					w := httptest.NewRecorder()
					mux.ServeHTTP(w, r)
					var job rulesConversionJob
					if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || w.Code >= 400 {
						t.Fatal(w.Code, w.Body.String(), err)
					}
					return job
				}
				job := call("POST", "jobs", `{"action":"`+action+`","input":{}}`)
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("job did not start")
				}
				call("GET", "jobs?id="+job.ID, "")
				if active.Load() != 1 || starts.Load() != 1 {
					t.Fatal("polling changed the active job lifetime", active.Load(), starts.Load())
				}
				if outcome == "cancel" {
					call("POST", "jobs/cancel?id="+job.ID, `{}`)
				} else if outcome != "abandon" {
					releaseWorker()
				}
				select {
				case <-ended:
				case <-time.After(time.Second):
					t.Fatal("job did not release runtime activity")
				}
				call("GET", "jobs?id="+job.ID, "")
				if active.Load() != 0 || starts.Load() != 1 {
					t.Fatal("completed jobs or passive polls kept the runtime active")
				}
			})
		}
	}
}

func TestRegisterPassesRulesActivityToBackgroundJobs(t *testing.T) {
	mux := http.NewServeMux()
	ended := make(chan struct{})
	var starts atomic.Int32
	Register(mux, store.New(), organizationrules.NewWorkspace(t.TempDir()), RulesActivity(func() func() {
		starts.Add(1)
		return func() { close(ended) }
	}))
	r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/jobs", strings.NewReader(`{"action":"source","input":{}}`))
	r.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body.String())
	}
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Fatal("registered job did not finish")
	}
	if starts.Load() != 1 {
		t.Fatal("Register lost the rules activity callback")
	}
}

func TestRulesConversionJobsProgressCancellationAndRetry(t *testing.T) {
	mux := http.NewServeMux()
	registerRulesConversionJobs(mux)
	started := make(chan context.Context, 2)
	finish := make(chan struct{})
	mux.HandleFunc("POST /api/organization/rules/convert", func(w http.ResponseWriter, r *http.Request) {
		started <- r.Context()
		select {
		case <-r.Context().Done():
			return
		case <-finish:
		}
		writeSameOriginJSON(w, map[string]string{"yaml": "draft"})
	})
	call := func(method, action, body string) (int, rulesConversionJob) {
		t.Helper()
		r := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules/"+action, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var job rulesConversionJob
		_ = json.Unmarshal(w.Body.Bytes(), &job)
		return w.Code, job
	}
	code, job := call("POST", "jobs", `{"action":"convert","input":{"agent":"codex"}}`)
	if code != 202 || job.ID == "" || job.State != "running" {
		t.Fatal(code, job)
	}
	ctx := <-started
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		t.Fatal("job inherited a fixed conversion deadline")
	}
	if code, _ := call("POST", "jobs", `{"action":"convert","input":{}}`); code != 409 {
		t.Fatal(code)
	}
	if code, _ := call("POST", "jobs/cancel?id="+job.ID, `{}`); code != 200 {
		t.Fatal(code)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("cancel did not reach worker")
	}
	wait := func(id, state string) rulesConversionJob {
		t.Helper()
		until := time.Now().Add(time.Second)
		for time.Now().Before(until) {
			_, next := call("GET", "jobs?id="+id, "")
			if next.State == state {
				return next
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("job did not reach", state)
		return rulesConversionJob{}
	}
	wait(job.ID, "canceled")
	code, retry := call("POST", "jobs", `{"action":"convert","input":{}}`)
	if code != 202 || retry.ID == job.ID {
		t.Fatal(code, retry)
	}
	<-started
	close(finish)
	result := wait(retry.ID, "completed")
	if result.Status != 200 || !strings.Contains(string(result.Result), "draft") {
		t.Fatal(result)
	}
	if code, _ := call("POST", "jobs", `{"action":"save","input":{}}`); code != 400 {
		t.Fatal("accepted unsupported action", code)
	}
	if code, _ := call("GET", "jobs?id=unknown", ""); code != 404 {
		t.Fatal(code)
	}
}

func TestRulesConversionJobsRejectCrossOriginStartAndCancel(t *testing.T) {
	mux := http.NewServeMux()
	registerRulesConversionJobs(mux)
	for _, path := range []string{"jobs", "jobs/cancel?id=unknown"} {
		r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/"+path, strings.NewReader(`{"action":"convert","input":{}}`))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Origin", "https://external.test")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal(path, w.Code)
		}
	}
}

func TestRulesConversionJobsStopAbandonedWorker(t *testing.T) {
	mux := http.NewServeMux()
	registerRulesConversionJobsWithLease(mux, 30*time.Millisecond)
	stopped := make(chan struct{})
	mux.HandleFunc("POST /api/organization/rules/convert", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		close(stopped)
	})
	r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/jobs", strings.NewReader(`{"action":"convert","input":{}}`))
	r.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 202 {
		t.Fatal(w.Code)
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("abandoned job kept running")
	}
}

func TestRulesConversionWorkerFailureIsIsolated(t *testing.T) {
	request := httptest.NewRequest("POST", "/api/organization/rules/convert", nil)
	failed := executeRulesJob(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial private result"))
		panic("private diagnostic")
	}), request)
	if failed.status != 500 || !json.Valid(failed.body.Bytes()) || strings.Contains(failed.body.String(), "private") {
		t.Fatal(failed.status, failed.body.String())
	}
	next := executeRulesJob(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeSameOriginJSON(w, map[string]bool{"ok": true})
	}), request)
	if next.status != 200 || !strings.Contains(next.body.String(), `"ok":true`) {
		t.Fatal("later request failed", next.status)
	}
}

func TestConversionCommitWinsCancellationBeforeResponse(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			mux := http.NewServeMux()
			workspace := organizationrules.NewWorkspace(t.TempDir())
			registerRulesConversionJobs(mux)
			committed, release := make(chan struct{}), make(chan struct{})
			mux.HandleFunc("POST /api/organization/rules/convert", func(w http.ResponseWriter, r *http.Request) {
				workspace.SetConversionContext(r.Context(), organizationrules.Conversion{YAML: "new draft"})
				close(committed)
				<-release
				w.WriteHeader(status)
				writeSameOriginJSON(w, map[string]any{"original": "policy", "yaml": "new draft", "status": "needs_review", "diagnostics": []any{}, "issues": []any{}})
			})
			call := func(method, path, body string) rulesConversionJob {
				t.Helper()
				r := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules/"+path, strings.NewReader(body))
				r.RemoteAddr = "127.0.0.1:1234"
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, r)
				var job rulesConversionJob
				if err := json.Unmarshal(response.Body.Bytes(), &job); err != nil {
					t.Fatal(err, response.Body.String())
				}
				return job
			}
			job := call("POST", "jobs", `{"action":"convert","input":{}}`)
			select {
			case <-committed:
			case <-time.After(time.Second):
				t.Fatal("conversion did not commit")
			}
			call("POST", "jobs/cancel?id="+job.ID, `{}`)
			close(release)
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				result := call("GET", "jobs?id="+job.ID, "")
				if result.State == "completed" {
					if result.Status != status || !strings.Contains(string(result.Result), "new draft") {
						t.Fatal(result)
					}
					return
				}
				if result.State == "canceled" {
					t.Fatal("committed draft was hidden", result)
				}
				time.Sleep(time.Millisecond)
			}
			t.Fatal("conversion did not finish")
		})
	}
}
