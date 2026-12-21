package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

// Short polling requests work through both editor bridges and the local web UI.
// The lease stops an abandoned job after its UI disappears.
type rulesConversionJob struct {
	ID       string                               `json:"id"`
	State    string                               `json:"state"`
	Progress organizationrules.ConversionProgress `json:"progress"`
	Result   json.RawMessage                      `json:"result,omitempty"`
	Status   int                                  `json:"status,omitempty"`
	cancel   context.CancelFunc
	seen     time.Time
	timer    *time.Timer
}

// RulesActivity keeps a managed runtime active until a background rules job ends.
type RulesActivity func() func()

func registerRulesConversionJobs(mux *http.ServeMux, activity ...RulesActivity) {
	registerRulesConversionJobsWithLease(mux, 2*time.Minute, activity...)
}

func registerRulesConversionJobsWithLease(mux *http.ServeMux, lease time.Duration, activity ...RulesActivity) {
	var mu sync.Mutex
	jobs := map[string]*rulesConversionJob{}
	mux.HandleFunc("POST /api/organization/rules/jobs", localMutation(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Action string          `json:"action"`
			Input  json.RawMessage `json:"input"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, organizationrules.MaxDocumentBytes*2)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil || (input.Action != "convert" && input.Action != "source") || len(input.Input) == 0 {
			rulesAPIError(w, 400, errors.New("provide a document conversion or rules source request"))
			return
		}
		mu.Lock()
		for id, job := range jobs {
			if job.State == "running" || job.State == "stopping" {
				mu.Unlock()
				rulesAPIError(w, 409, errors.New("a conversion is already running; cancel it before starting another"))
				return
			}
			if time.Since(job.seen) > 10*time.Minute || len(jobs) >= 4 {
				delete(jobs, id)
			}
		}
		ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
		committed := false
		ctx = organizationrules.WithConversionCommit(ctx, func() { committed = true })
		job := &rulesConversionJob{ID: rand.Text(), State: "running", Progress: organizationrules.ConversionProgress{Phase: "reading"}, cancel: cancel, seen: time.Now()}
		jobs[job.ID] = job
		var expire func()
		expire = func() {
			mu.Lock()
			defer mu.Unlock()
			if job.State != "running" && job.State != "stopping" {
				return
			}
			if remaining := lease - time.Since(job.seen); remaining > 0 {
				job.timer.Reset(remaining)
			} else {
				job.State = "stopping"
				cancel()
			}
		}
		job.timer = time.AfterFunc(lease, expire)
		snapshot := *job
		mu.Unlock()
		ctx = organizationrules.WithConversionProgress(ctx, func(progress organizationrules.ConversionProgress) {
			mu.Lock()
			defer mu.Unlock()
			// Parallel workers may report completed batches out of order.
			if progress.Phase != job.Progress.Phase || progress.Completed >= job.Progress.Completed {
				job.Progress = progress
			}
		})
		request := r.Clone(ctx)
		request.URL.Path = "/api/organization/rules/" + input.Action
		request.URL.RawQuery = ""
		request.Body = io.NopCloser(bytes.NewReader(input.Input))
		request.ContentLength = int64(len(input.Input))
		var finishActivity func()
		if len(activity) > 0 && activity[0] != nil {
			finishActivity = activity[0]()
		}
		go func() {
			defer cancel()
			if finishActivity != nil {
				defer finishActivity()
			}
			response := executeRulesJob(mux, request)
			mu.Lock()
			defer mu.Unlock()
			job.timer.Stop()
			job.State = "completed"
			var sourceResult struct {
				Exists      bool   `json:"exists"`
				SourceError string `json:"sourceError"`
			}
			_ = json.Unmarshal(response.body.Bytes(), &sourceResult)
			applied := input.Action == "source" && response.status < 400 && sourceResult.Exists && sourceResult.SourceError == ""
			if ctx.Err() != nil && !committed && !applied {
				job.State = "canceled"
			} else {
				job.Status = response.status
				if json.Valid(response.body.Bytes()) {
					job.Result = append(json.RawMessage{}, response.body.Bytes()...)
				} else {
					job.Status = http.StatusInternalServerError
					job.Result = json.RawMessage(`{"error":"Studio could not read the conversion result. Try again."}`)
				}
			}
		}()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusAccepted)
		writeSameOriginJSON(w, snapshot)
	}))
	read := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		job := jobs[r.URL.Query().Get("id")]
		if job == nil {
			rulesAPIError(w, http.StatusNotFound, errors.New("conversion is no longer available; try again"))
			return
		}
		job.seen = time.Now()
		if r.Method == http.MethodPost && job.State == "running" {
			job.State = "stopping"
			job.cancel()
		}
		writeSameOriginJSON(w, job)
	}
	mux.HandleFunc("GET /api/organization/rules/jobs", read)
	mux.HandleFunc("POST /api/organization/rules/jobs/cancel", localMutation(read))
}

type rulesJobResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func executeRulesJob(handler http.Handler, request *http.Request) (response *rulesJobResponse) {
	response = &rulesJobResponse{header: make(http.Header), status: http.StatusOK}
	defer func() {
		if recover() != nil {
			response.status = http.StatusInternalServerError
			response.body.Reset()
			_, _ = response.body.WriteString(`{"error":"Conversion could not finish. Reload Studio to check its result."}`)
		}
	}()
	handler.ServeHTTP(response, request)
	return response
}

func (w *rulesJobResponse) Header() http.Header    { return w.header }
func (w *rulesJobResponse) WriteHeader(status int) { w.status = status }
func (w *rulesJobResponse) Write(data []byte) (int, error) {
	if w.body.Len()+len(data) > 8*organizationrules.MaxDocumentBytes {
		return 0, errors.New("conversion response exceeds limit")
	}
	return w.body.Write(data)
}
