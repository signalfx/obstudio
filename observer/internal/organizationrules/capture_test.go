package organizationrules

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func TestRawCaptureRejectsNonfiniteNumbersWithoutLosingFiniteZero(t *testing.T) {
	for _, value := range []struct {
		name  string
		value float64
		valid bool
	}{{"NaN", math.NaN(), false}, {"positive-infinity", math.Inf(1), false}, {"negative-infinity", math.Inf(-1), false}, {"finite-zero", 0, true}} {
		for _, location := range []string{"gauge", "sum", "histogram-sum", "histogram-bounds", "resource", "nested-resource", "attributes", "nested-attributes", "log-body", "nested-log-body"} {
			t.Run(value.name+"/"+location, func(t *testing.T) {
				signal := "metrics"
				var body []byte
				var err error
				if location == "gauge" || location == "sum" || strings.HasPrefix(location, "histogram-") {
					data := pmetric.NewMetrics()
					resource := data.ResourceMetrics().AppendEmpty()
					resource.Resource().Attributes().PutStr("service.name", "orders")
					metric := resource.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
					metric.SetName("measurement")
					if strings.HasPrefix(location, "histogram-") {
						histogram := metric.SetEmptyHistogram()
						histogram.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
						point := histogram.DataPoints().AppendEmpty()
						point.SetStartTimestamp(100)
						point.SetTimestamp(201)
						point.SetCount(1)
						point.SetSum(value.value)
						point.BucketCounts().FromRaw([]uint64{1})
						if location == "histogram-bounds" {
							point.SetSum(0)
							point.ExplicitBounds().FromRaw([]float64{value.value})
							point.BucketCounts().FromRaw([]uint64{1, 0})
						}
					} else {
						points := metric.SetEmptyGauge().DataPoints()
						if location == "sum" {
							sum := metric.SetEmptySum()
							sum.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
							points = sum.DataPoints()
						}
						point := points.AppendEmpty()
						point.SetStartTimestamp(100)
						point.SetTimestamp(201)
						point.SetDoubleValue(value.value)
					}
					body, err = (&pmetric.ProtoMarshaler{}).MarshalMetrics(data)
				} else {
					signal = "logs"
					data := plog.NewLogs()
					resource := data.ResourceLogs().AppendEmpty()
					resource.Resource().Attributes().PutStr("service.name", "orders")
					record := resource.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
					record.SetTimestamp(201)
					container := record.Attributes()
					if strings.Contains(location, "resource") {
						container = resource.Resource().Attributes()
					}
					if location == "log-body" {
						record.Body().SetDouble(value.value)
					} else if location == "nested-log-body" {
						record.Body().SetEmptyMap().PutEmptySlice("values").AppendEmpty().SetEmptyMap().PutDouble("measurement", value.value)
					} else if strings.HasPrefix(location, "nested-") {
						container.PutEmptyMap("nested").PutEmptySlice("values").AppendEmpty().SetDouble(value.value)
					} else {
						container.PutDouble("measurement", value.value)
					}
					body, err = (&plog.ProtoMarshaler{}).MarshalLogs(data)
				}
				if err != nil {
					t.Fatal(err)
				}
				capture := roundtripCapture(t, signal, body)
				if _, err := json.Marshal(capture); err != nil {
					t.Fatal("receiver retained an unpersistable number", err)
				}
				wantRows, wantRejected, wantStatus := 0, uint64(1), "BLOCKED"
				if value.valid {
					wantRows, wantRejected, wantStatus = 1, 0, "PASS"
				}
				if len(capture.Observations) != wantRows || capture.Rejected != wantRejected {
					t.Fatal("nonfinite loss accounting or finite zero changed", capture)
				}
				check := RequiredCheck{Rule: Rule{Check: map[string]any{"type": "resource.attributes", "signals": []any{signal}, "attributes": map[string]any{"service.name": map[string]any{"present": true}}}}, Target: Target{Service: "orders"}}
				if status, reason := Evaluate(check, capture); status != wantStatus {
					t.Fatal("invalid capture became an observation result", status, reason)
				}
			})
		}
	}
}

func TestRawCaptureSnapshotDoesNotWaitForRequestBody(t *testing.T) {
	collector := NewRawCapture(Capture{})
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		collector.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/traces", reader))
	}()
	if _, err := writer.Write([]byte("{")); err != nil {
		t.Fatal(err)
	}
	snapshot := make(chan Capture, 1)
	go func() { snapshot <- collector.Snapshot(false) }()
	select {
	case result := <-snapshot:
		if result.Complete {
			t.Fatal("unfinished body produced complete evidence")
		}
	case <-time.After(time.Second):
		writer.Close()
		<-done
		t.Fatal("capture snapshot waits on an unfinished exporter request")
	}
	writer.Close()
	<-done
	if collector.Snapshot(false).Rejected != 1 {
		t.Fatal("partial body was not rejected")
	}
}

func TestRawCaptureRejectsNonfiniteHistogramMetadata(t *testing.T) {
	for _, kind := range []string{"histogram", "exponential_histogram"} {
		fields := []string{"min", "max"}
		if kind == "exponential_histogram" {
			fields = append(fields, "zeroThreshold")
		}
		for _, field := range fields {
			for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0} {
				t.Run(fmt.Sprintf("%s/%s/%v", kind, field, value), func(t *testing.T) {
					data := pmetric.NewMetrics()
					metric := data.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
					metric.SetName("duration")
					if kind == "histogram" {
						point := metric.SetEmptyHistogram().DataPoints().AppendEmpty()
						point.SetCount(1)
						point.SetSum(0)
						if field == "min" {
							point.SetMin(value)
						} else {
							point.SetMax(value)
						}
					} else {
						point := metric.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
						point.SetCount(1)
						point.SetSum(0)
						switch field {
						case "min":
							point.SetMin(value)
						case "max":
							point.SetMax(value)
						case "zeroThreshold":
							point.SetZeroThreshold(value)
						}
					}
					body, err := (&pmetric.ProtoMarshaler{}).MarshalMetrics(data)
					if err != nil {
						t.Fatal(err)
					}
					capture := roundtripCapture(t, "metrics", body)
					if value == 0 {
						if capture.Rejected != 0 || len(capture.Observations) != 1 || capture.Observations[0].Value.(map[string]any)[field] != float64(0) {
							t.Fatal("finite metadata was not retained", capture)
						}
					} else if capture.Rejected != 1 || len(capture.Observations) != 0 {
						t.Fatal("nonfinite metadata was accepted", capture)
					}
				})
			}
		}
	}
}

func TestRawCaptureBoundsBytesAcrossRequestsAndSeededRows(t *testing.T) {
	data := plog.NewLogs()
	resource := data.ResourceLogs().AppendEmpty()
	resource.Resource().Attributes().PutStr("service.name", "orders")
	resource.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr(strings.Repeat("x", 1<<20))
	body, err := (&plog.ProtoMarshaler{}).MarshalLogs(data)
	if err != nil {
		t.Fatal(err)
	}
	collector := NewRawCapture(Capture{Sampling: "always_on", Isolated: true})
	for i := 0; i < 20; i++ {
		request := httptest.NewRequest("POST", "/v1/logs", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/x-protobuf")
		response := httptest.NewRecorder()
		collector.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatal(response.Code)
		}
	}
	capture := collector.Snapshot(true)
	if len(capture.Observations) != 15 || capture.Dropped != 5 || collector.retainedBytes > maxCaptureBytes {
		t.Fatal("separate requests exceeded the capture budget", len(capture.Observations), capture.Dropped, collector.retainedBytes)
	}
	check := RequiredCheck{Rule: Rule{Check: map[string]any{"type": "resource.attributes", "signals": []any{"logs"}, "attributes": map[string]any{"service.name": map[string]any{"present": true}}}}, Target: Target{Service: "orders"}}
	if status, _ := Evaluate(check, capture); status != "BLOCKED" {
		t.Fatal("dropped telemetry was accepted as complete", status)
	}
	seeded := NewRawCapture(Capture{Observations: append(capture.Observations, capture.Observations...)})
	if len(seeded.Snapshot(false).Observations) != 15 || seeded.retainedBytes > maxCaptureBytes {
		t.Fatal("seeded data bypassed the byte budget")
	}
}

func TestRawCaptureStopsSerializingAfterByteCapacity(t *testing.T) {
	data := plog.NewLogs()
	resource := data.ResourceLogs().AppendEmpty()
	resource.Resource().Attributes().PutStr("large.shared.resource", strings.Repeat("x", 1<<20))
	rows := resource.ScopeLogs().AppendEmpty().LogRecords()
	for i := 0; i < 100; i++ {
		rows.AppendEmpty().Body().SetStr("request completed")
	}
	// The nonfinite tail would be rejected if capacity loss still traversed it.
	rows.At(rows.Len() - 1).Body().SetDouble(math.NaN())
	body, err := (&plog.ProtoMarshaler{}).MarshalLogs(data)
	if err != nil {
		t.Fatal(err)
	}
	collector := NewRawCapture(Capture{})
	for i := 0; i < 2; i++ {
		request := httptest.NewRequest(http.MethodPost, "/v1/logs", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/x-protobuf")
		response := httptest.NewRecorder()
		collector.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatal(response.Code)
		}
	}
	capture := collector.Snapshot(true)
	if len(capture.Observations) != 15 || capture.Dropped != 185 || capture.Rejected != 0 || !collector.exhausted {
		t.Fatal("capture continued serializing after capacity loss", len(capture.Observations), capture.Dropped, capture.Rejected)
	}
}

func TestRawCaptureMetricCapacityCountsWholeRemainder(t *testing.T) {
	data := pmetric.NewMetrics()
	for resourceIndex := 0; resourceIndex < 2; resourceIndex++ {
		resource := data.ResourceMetrics().AppendEmpty()
		resource.Resource().Attributes().PutStr("large.shared.resource", strings.Repeat("x", 1<<20))
		metrics := resource.ScopeMetrics().AppendEmpty().Metrics()
		for i := 0; i < 50; i++ {
			metric := metrics.AppendEmpty()
			switch i % 3 {
			case 0:
				metric.SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(0)
			case 1:
				point := metric.SetEmptyHistogram().DataPoints().AppendEmpty()
				point.SetCount(1)
				point.SetSum(1)
			case 2:
				point := metric.SetEmptyExponentialHistogram().DataPoints().AppendEmpty()
				point.SetCount(1)
				point.SetSum(1)
			}
		}
	}
	body, err := (&pmetric.ProtoMarshaler{}).MarshalMetrics(data)
	if err != nil {
		t.Fatal(err)
	}
	collector := NewRawCapture(Capture{})
	request := httptest.NewRequest(http.MethodPost, "/v1/metrics", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/x-protobuf")
	response := httptest.NewRecorder()
	collector.ServeHTTP(response, request)
	capture := collector.Snapshot(true)
	if response.Code != http.StatusOK || len(capture.Observations) != 15 || capture.Dropped != 85 || capture.Rejected != 0 {
		t.Fatal("metric capacity lost or double-counted the remaining data points", response.Code, len(capture.Observations), capture.Dropped, capture.Rejected)
	}
}

func TestRawCaptureTransportAndLossAccounting(t *testing.T) {
	for _, mode := range []string{"valid", "gzip", "bad-gzip", "oversized-gzip", "method", "path", "malformed", "encoding", "summary", "dropped", "unsampled", "capacity"} {
		t.Run(mode, func(t *testing.T) {
			data := ptrace.NewTraces()
			resource := data.ResourceSpans().AppendEmpty()
			scope := resource.ScopeSpans().AppendEmpty()
			span := scope.Spans().AppendEmpty()
			span.SetTraceID(pcommon.TraceID{1})
			span.SetSpanID(pcommon.SpanID{2})
			span.SetFlags(1)
			if mode == "dropped" {
				resource.Resource().SetDroppedAttributesCount(1)
				scope.Scope().SetDroppedAttributesCount(2)
				span.SetDroppedAttributesCount(3)
				span.SetDroppedEventsCount(4)
				span.SetDroppedLinksCount(5)
			}
			if mode == "unsampled" {
				span.SetFlags(0)
			}
			body, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(data)
			if err != nil {
				t.Fatal(err)
			}
			method, path := "POST", "/v1/traces"
			if mode == "method" {
				method = "GET"
			}
			if mode == "path" {
				path = "/unknown"
			}
			if mode == "malformed" {
				body = []byte{255}
			}
			if mode == "summary" {
				metrics := pmetric.NewMetrics()
				metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptySummary().DataPoints().AppendEmpty()
				body, err = (&pmetric.ProtoMarshaler{}).MarshalMetrics(metrics)
				if err != nil {
					t.Fatal(err)
				}
				path = "/v1/metrics"
			}
			if mode == "oversized-gzip" {
				body = bytes.Repeat([]byte(" "), (16<<20)+1)
			}
			if mode == "gzip" || mode == "oversized-gzip" {
				var buffer bytes.Buffer
				compressed := gzip.NewWriter(&buffer)
				if _, err := compressed.Write(body); err != nil {
					t.Fatal(err)
				}
				if err := compressed.Close(); err != nil {
					t.Fatal(err)
				}
				body = buffer.Bytes()
			}
			initial := Capture{Sampling: "always_on"}
			if mode == "capacity" {
				initial.Observations = make([]Observation, 100000)
			}
			collector := NewRawCapture(initial)
			request := httptest.NewRequest(method, path, bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/x-protobuf; charset=utf-8")
			if mode == "gzip" || mode == "bad-gzip" || mode == "oversized-gzip" {
				request.Header.Set("Content-Encoding", "gzip")
			}
			if mode == "encoding" {
				request.Header.Set("Content-Encoding", "unknown")
			}
			response := httptest.NewRecorder()
			collector.ServeHTTP(response, request)
			result := collector.Snapshot(false)
			wantRejected, wantDropped, wantRows, wantStatus := uint64(0), uint64(0), 1, http.StatusOK
			switch mode {
			case "method", "path", "malformed", "encoding", "bad-gzip", "oversized-gzip":
				wantRejected, wantRows, wantStatus = 1, 0, http.StatusBadRequest
			case "summary":
				wantRejected, wantRows = 1, 0
			case "dropped":
				wantDropped = 15
			case "capacity":
				wantRows, wantDropped = 100000, 1
			}
			if response.Code != wantStatus || result.Rejected != wantRejected || result.Dropped != wantDropped || len(result.Observations) != wantRows {
				t.Fatalf("transport/accounting mismatch: HTTP %d, rejected %d, dropped %d, rows %d", response.Code, result.Rejected, result.Dropped, len(result.Observations))
			}
			if mode == "unsampled" && result.Sampling == "always_on" {
				t.Fatal("lost sampling gap")
			}
		})
	}
}

func roundtripCapture(t *testing.T, signal string, body []byte) Capture {
	t.Helper()
	collector := NewRawCapture(Capture{Sampling: "always_on", Isolated: true, Started: 100, RequestStarted: 200, TraceID: (pcommon.TraceID{1}).String(), ParentID: (pcommon.SpanID{3}).String()})
	request := httptest.NewRequest("POST", "/v1/"+signal, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/x-protobuf")
	response := httptest.NewRecorder()
	collector.ServeHTTP(response, request)
	if response.Code != 200 {
		t.Fatal("valid protobuf transport was rejected", response.Code, response.Body.String())
	}
	return collector.Snapshot(true)
}

func TestRawCaptureNumberValuesAndNoRecordedValue(t *testing.T) {
	for _, test := range []struct {
		name, kind, wantStatus, wantType string
		nrv                              bool
	}{
		{"integer-zero", "int", "PASS", "Int", false},
		{"double-zero", "double", "PASS", "Double", false},
		{"missing-number", "empty", "BLOCKED", "", false},
		{"empty-gap-marker", "empty", "FAIL", "", true},
		{"integer-gap-marker", "int", "FAIL", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := pmetric.NewMetrics()
			resource := data.ResourceMetrics().AppendEmpty()
			resource.Resource().Attributes().PutStr("service.name", "orders")
			scope := resource.ScopeMetrics().AppendEmpty()
			metric := scope.Metrics().AppendEmpty()
			metric.SetName("queue.depth")
			metric.SetUnit("1")
			point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
			point.SetTimestamp(201)
			if test.kind == "int" {
				point.SetIntValue(0)
			}
			if test.kind == "double" {
				point.SetDoubleValue(0)
			}
			if test.nrv {
				point.SetFlags(pmetric.DataPointFlags(1))
			}
			healthy := scope.Metrics().AppendEmpty()
			healthy.SetName("healthy.gauge")
			healthy.SetUnit("1")
			healthyPoint := healthy.SetEmptyGauge().DataPoints().AppendEmpty()
			healthyPoint.SetTimestamp(201)
			healthyPoint.SetIntValue(7)
			body, err := (&pmetric.ProtoMarshaler{}).MarshalMetrics(data)
			if err != nil {
				t.Fatal(err)
			}
			capture := roundtripCapture(t, "metrics", body)
			check := RequiredCheck{Rule: Rule{Check: map[string]any{"type": "metric.required", "name": "queue.depth", "dataType": "gauge", "unit": "1"}}, Target: Target{ID: "app", Service: "orders"}}
			if status, reason := Evaluate(check, capture); status != test.wantStatus {
				t.Fatal("incorrect numeric evidence result", status, reason, capture)
			}
			if test.wantType != "" {
				if len(capture.Observations) != 2 || capture.Observations[0].ValueType != test.wantType {
					t.Fatal("zero measurement lost its scalar type", capture)
				}
			} else if len(capture.Observations) != 1 {
				t.Fatal("absent measurement became an observation", capture)
			}
			check.Rule.Check["name"] = "healthy.gauge"
			wantHealthy := "PASS"
			if test.name == "missing-number" {
				wantHealthy = "BLOCKED"
			}
			if status, reason := Evaluate(check, capture); status != wantHealthy {
				t.Fatal("gap marker changed unrelated healthy evidence", status, reason, capture)
			}
		})
	}
}

func TestRawCapturePreservesBothLogTimesAndFallsBackOnlyWhenEventTimeIsAbsent(t *testing.T) {
	for _, test := range []struct {
		name            string
		event, observed uint64
		want            string
	}{
		{"event-and-observed", 201, 202, "PASS"},
		{"observed-only", 0, 201, "PASS"},
		{"old-event-with-fresh-observation", 199, 201, "FAIL"},
		{"old-observation", 0, 199, "FAIL"},
		{"unknown-times", 0, 0, "FAIL"},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := plog.NewLogs()
			resource := data.ResourceLogs().AppendEmpty()
			resource.Resource().Attributes().PutStr("service.name", "orders")
			record := resource.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
			record.SetEventName("request.completed")
			record.SetTimestamp(pcommon.Timestamp(test.event))
			record.SetObservedTimestamp(pcommon.Timestamp(test.observed))
			body, err := (&plog.ProtoMarshaler{}).MarshalLogs(data)
			if err != nil {
				t.Fatal(err)
			}
			capture := roundtripCapture(t, "logs", body)
			encoded, err := json.Marshal(capture)
			if err != nil {
				t.Fatal(err)
			}
			var saved Capture
			if err := json.Unmarshal(encoded, &saved); err != nil {
				t.Fatal(err)
			}
			if len(saved.Observations) != 1 || saved.Observations[0].Time != test.event || saved.Observations[0].ObservedTime != test.observed {
				t.Fatal("raw log times did not survive persistence", saved)
			}
			check := RequiredCheck{Rule: Rule{Check: map[string]any{"type": "log.required", "eventName": "request.completed"}}, Target: Target{ID: "app", Service: "orders"}}
			if status, reason := Evaluate(check, saved); status != test.want {
				t.Fatal("incorrect log freshness result", status, reason, saved)
			}
		})
	}
}

func TestRawCaptureRejectsEmptyMandatoryTraceIdentifiers(t *testing.T) {
	for _, test := range []string{"valid", "empty-span", "empty-trace", "root-parent"} {
		t.Run(test, func(t *testing.T) {
			data := ptrace.NewTraces()
			resource := data.ResourceSpans().AppendEmpty()
			resource.Resource().Attributes().PutStr("service.name", "orders")
			span := resource.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
			span.SetName("GET /orders")
			span.SetTraceID(pcommon.TraceID{1})
			span.SetSpanID(pcommon.SpanID{2})
			span.SetParentSpanID(pcommon.SpanID{3})
			span.SetFlags(1)
			span.SetKind(ptrace.SpanKindServer)
			span.SetStartTimestamp(201)
			span.SetEndTimestamp(202)
			span.Attributes().PutStr("http.route", "/orders")
			span.Attributes().PutStr("http.request.method", "GET")
			check := RequiredCheck{Rule: Rule{Check: map[string]any{"type": "span.required", "select": map[string]any{"role": "entry"}, "kind": "SERVER"}}, Target: Target{ID: "route", Service: "orders", Method: "GET", Route: "/orders"}}
			if test == "empty-span" {
				span.SetSpanID(pcommon.SpanID{})
			}
			if test == "empty-trace" {
				span.SetTraceID(pcommon.TraceID{})
				check.Rule.Check = map[string]any{"type": "resource.attributes", "signals": []any{"traces"}, "attributes": map[string]any{"service.name": map[string]any{"present": true}}}
			}
			if test == "root-parent" {
				span.SetParentSpanID(pcommon.SpanID{})
				check.Rule.Check["select"] = map[string]any{"name": "GET /orders"}
			}
			body, err := (&ptrace.ProtoMarshaler{}).MarshalTraces(data)
			if err != nil {
				t.Fatal(err)
			}
			capture := roundtripCapture(t, "traces", body)
			want := "PASS"
			if test == "empty-span" || test == "empty-trace" {
				want = "BLOCKED"
			}
			if status, reason := Evaluate(check, capture); status != want {
				t.Fatal("incorrect trace identity result", status, reason, capture)
			}
		})
	}
}
