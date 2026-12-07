package otlp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc/stats"
)

func TestConnTrackerTouchIsSafeWithoutACallback(t *testing.T) {
	var nilTracker *ConnTracker
	nilTracker.touch()
	(&ConnTracker{}).touch()
}

func TestGRPCRPCEventsReportActivity(t *testing.T) {
	calls := 0
	handler := &grpcConnHandler{ct: &ConnTracker{activity: func() { calls++ }}}

	handler.HandleRPC(nil, &stats.Begin{})
	handler.HandleRPC(nil, &stats.InPayload{})

	if calls != 2 {
		t.Fatalf("want activity for each RPC event, got %d calls", calls)
	}
}

func TestHTTPIngestReportsActivityOnlyForPosts(t *testing.T) {
	calls := 0
	handler := &otlpHTTPHandler{ct: &ConnTracker{activity: func() { calls++ }}}

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/traces", nil))
	if calls != 0 {
		t.Fatalf("a rejected GET must not count as activity, got %d", calls)
	}

	// A lone projectid header is rejected before any store access, which keeps
	// this test independent of the ingest pipeline.
	request := httptest.NewRequest(http.MethodPost, "/v1/traces", nil)
	request.Header.Set("projectid", "project")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if calls != 1 {
		t.Fatalf("an OTLP POST must count as activity, got %d", calls)
	}
}
