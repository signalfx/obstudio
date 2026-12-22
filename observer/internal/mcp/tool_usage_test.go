package mcp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/store"
)

type toolCall struct {
	tool, transport string
	failed          bool
	took            time.Duration
}

type recordingToolUsage struct {
	mu    sync.Mutex
	calls []toolCall
}

func (r *recordingToolUsage) MCPToolCalled(tool, transport string, failed bool, took time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, toolCall{tool, transport, failed, took})
}

func (r *recordingToolUsage) got() []toolCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]toolCall(nil), r.calls...)
}

func toolCallRequest(id int, name string, args string) jsonRPCRequest {
	return jsonRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  "tools/call",
		Params:  map[string]any{"name": name, "arguments": mustMap(args)},
	}
}

func mustMap(s string) map[string]any {
	m := map[string]any{}
	if s == "" {
		return m
	}
	for _, kv := range strings.Split(s, ",") {
		parts := strings.SplitN(kv, "=", 2)
		m[parts[0]] = parts[1]
	}
	return m
}

func TestToolCallsAreRecordedWithOutcomeAndSkipUnknownTools(t *testing.T) {
	rec := &recordingToolUsage{}
	d := NewDispatcher(store.New(), rec)
	d.transport = transportStdio

	d.Dispatch(toolCallRequest(1, "observer_status", ""))                  // runs and succeeds
	d.Dispatch(toolCallRequest(2, "observer_metric_detail", ""))           // runs, returns an error result (metricName required)
	d.Dispatch(toolCallRequest(3, "not_a_tool", ""))                       // rejected before it runs
	d.Dispatch(toolCallRequest(4, "observer_splunk_connection_realm", "")) // not advertised without a controller
	d.Dispatch(jsonRPCRequest{JSONRPC: "2.0", ID: 5, Method: "tools/list"})

	got := rec.got()
	if len(got) != 2 {
		t.Fatalf("recorded %d calls (%+v), want 2", len(got), got)
	}
	if got[0].tool != "observer_status" || got[0].failed || got[0].transport != "stdio" {
		t.Errorf("first call = %+v, want a successful stdio observer_status", got[0])
	}
	if got[1].tool != "observer_metric_detail" || !got[1].failed {
		t.Errorf("second call = %+v, want a failed observer_metric_detail", got[1])
	}
	for _, c := range got {
		if c.took < 0 {
			t.Errorf("negative duration in %+v", c)
		}
	}
}

func TestDispatcherWithoutAToolUsageStillWorks(t *testing.T) {
	d := NewDispatcher(store.New())
	if resp, _ := d.Dispatch(toolCallRequest(1, "observer_status", "")); resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}
}

func TestStdioRecordsTheStdioTransport(t *testing.T) {
	rec := &recordingToolUsage{}
	in := io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_status","arguments":{}}}` + "\n"))
	RunStdio(store.New(), in, io.Discard, rec)

	got := rec.got()
	if len(got) != 1 || got[0].transport != "stdio" || got[0].tool != "observer_status" {
		t.Fatalf("recorded %+v, want one stdio observer_status", got)
	}
}

func TestHTTPRecordsTheHTTPTransport(t *testing.T) {
	rec := &recordingToolUsage{}
	mux := http.NewServeMux()
	Register(mux, store.New(), rec)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observer_status","arguments":{}}}`
	resp, err := http.Post(srv.URL+"/mcp", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	got := rec.got()
	if len(got) != 1 || got[0].transport != "http" || got[0].tool != "observer_status" {
		t.Fatalf("recorded %+v, want one http observer_status", got)
	}
}
