package main

import (
	"bytes"
	"encoding/hex"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	started := pcommon.NewTimestampFromTime(time.Now())
	done := make(chan struct{})
	mux := http.NewServeMux()
	server := &http.Server{Addr: "127.0.0.1:" + os.Getenv("PORT"), Handler: mux}
	var trace ptrace.Traces
	var metrics pmetric.Metrics
	var logs plog.Logs
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/orders", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(r.Header.Get("traceparent"), "-")
		if len(parts) != 4 {
			panic("missing injected context")
		}
		traceBytes, _ := hex.DecodeString(parts[1])
		parentBytes, _ := hex.DecodeString(parts[2])
		traceID := pcommon.TraceID([16]byte(traceBytes))
		parentID := pcommon.SpanID([8]byte(parentBytes))
		spanID := pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
		resource := func(attrs pcommon.Map) {
			attrs.PutStr("service.name", "orders")
			if os.Getenv("BROKEN") != "resource" {
				attrs.PutStr("deployment.environment.name", "test")
			}
		}
		attrs := func(a pcommon.Map) {
			a.PutStr("http.route", "/orders")
			a.PutStr("http.request.method", r.Method)
			a.PutInt("http.response.status_code", 200)
		}
		trace = ptrace.NewTraces()
		rs := trace.ResourceSpans().AppendEmpty()
		resource(rs.Resource().Attributes())
		span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.SetName("GET /orders")
		span.SetKind(ptrace.SpanKindServer)
		if os.Getenv("BROKEN") == "span" {
			span.SetKind(ptrace.SpanKindClient)
		}
		span.SetTraceID(traceID)
		span.SetSpanID(spanID)
		span.SetParentSpanID(parentID)
		span.SetFlags(1)
		span.SetStartTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		span.SetEndTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		attrs(span.Attributes())
		metrics = pmetric.NewMetrics()
		rm := metrics.ResourceMetrics().AppendEmpty()
		resource(rm.Resource().Attributes())
		metric := rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
		metric.SetName("http.server.request.duration")
		metric.SetUnit("s")
		if os.Getenv("BROKEN") == "metric" {
			metric.SetUnit("ms")
		}
		h := metric.SetEmptyHistogram()
		h.SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)
		p := h.DataPoints().AppendEmpty()
		p.SetStartTimestamp(started)
		p.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		p.SetCount(1)
		p.SetSum(.01)
		if os.Getenv("BROKEN") == "nonfinite" {
			p.SetSum(math.NaN())
		}
		p.BucketCounts().FromRaw([]uint64{1})
		attrs(p.Attributes())
		logs = plog.NewLogs()
		rl := logs.ResourceLogs().AppendEmpty()
		resource(rl.Resource().Attributes())
		log := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		log.SetEventName("request.failed")
		log.SetSeverityNumber(plog.SeverityNumberError)
		log.SetTraceID(traceID)
		log.SetSpanID(spanID)
		if os.Getenv("BROKEN") == "log" {
			log.SetSpanID(pcommon.SpanID{9})
		}
		log.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		log.Body().SetStr("controlled failure")
		attrs(log.Attributes())
		if r.URL.Query().Get("error") == "1" {
			w.WriteHeader(500)
		} else {
			w.WriteHeader(200)
		}
	})
	mux.HandleFunc("/shutdown", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		go func() {
			time.Sleep(10 * time.Millisecond)
			defer close(done)
			if trace.SpanCount() > 0 {
				data, _ := (&ptrace.ProtoMarshaler{}).MarshalTraces(trace)
				postFixture("traces", data)
			}
			if metrics.DataPointCount() > 0 {
				data, _ := (&pmetric.ProtoMarshaler{}).MarshalMetrics(metrics)
				postFixture("metrics", data)
			}
			if logs.LogRecordCount() > 0 {
				data, _ := (&plog.ProtoMarshaler{}).MarshalLogs(logs)
				postFixture("logs", data)
			}
			_ = server.Close()
		}()
	})
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		panic(err)
	}
	<-done
}
func postFixture(signal string, data []byte) {
	response, err := http.Post(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")+"/v1/"+signal, "application/x-protobuf", bytes.NewReader(data))
	if err != nil {
		panic(err)
		return
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 {
		panic(response.Status)
	}
}
