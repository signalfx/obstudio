package organizationrules

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// RawCapture is a bounded, run-owned OTLP receiver. It never reads the
// explorer's retained history, which may contain other traffic or lost types.
type RawCapture struct {
	mu            sync.Mutex
	data          Capture
	retainedBytes int
	exhausted     bool
}

const maxCaptureBytes = 16 << 20

func NewRawCapture(data Capture) *RawCapture {
	rows := data.Observations
	data.Observations = nil
	capture := &RawCapture{data: data}
	for _, row := range rows {
		capture.add(row)
	}
	return capture
}

func (c *RawCapture) Snapshot(complete bool) Capture {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := c.data
	result.Complete = complete
	result.Observations = append([]Observation(nil), c.data.Observations...)
	return result
}

func (c *RawCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	fail := func(message string) {
		c.mu.Lock()
		c.data.Rejected++
		c.mu.Unlock()
		http.Error(w, message, http.StatusBadRequest)
	}
	if r.Method != "POST" {
		fail("use POST")
		return
	}
	var reader io.Reader = r.Body
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
	case "gzip":
		decoded, err := gzip.NewReader(r.Body)
		if err != nil {
			fail("malformed compressed OTLP body")
			return
		}
		defer decoded.Close()
		reader = decoded
	default:
		fail("unsupported OTLP content encoding")
		return
	}
	body, err := io.ReadAll(io.LimitReader(reader, (16<<20)+1))
	if err != nil || len(body) > 16<<20 {
		fail("OTLP body exceeds limit or is unreadable")
		return
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err := c.ingest(r.URL.Path, mediaType == "application/x-protobuf", body); err != nil {
		fail(err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("{}"))
}

func (c *RawCapture) ingest(path string, proto bool, body []byte) error {
	var err error
	var ingest func()
	switch path {
	case "/v1/traces":
		var data ptrace.Traces
		if proto {
			data, err = (&ptrace.ProtoUnmarshaler{}).UnmarshalTraces(body)
		} else {
			data, err = (&ptrace.JSONUnmarshaler{}).UnmarshalTraces(body)
		}
		if err == nil {
			ingest = func() { c.traces(data) }
		}
	case "/v1/metrics":
		var data pmetric.Metrics
		if proto {
			data, err = (&pmetric.ProtoUnmarshaler{}).UnmarshalMetrics(body)
		} else {
			data, err = (&pmetric.JSONUnmarshaler{}).UnmarshalMetrics(body)
		}
		if err == nil {
			ingest = func() { c.metrics(data) }
		}
	case "/v1/logs":
		var data plog.Logs
		if proto {
			data, err = (&plog.ProtoUnmarshaler{}).UnmarshalLogs(body)
		} else {
			data, err = (&plog.JSONUnmarshaler{}).UnmarshalLogs(body)
		}
		if err == nil {
			ingest = func() { c.logs(data) }
		}
	default:
		return errors.New("unknown signal path")
	}
	if err != nil {
		return errors.New("malformed OTLP payload")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ingest()
	return nil
}

func (c *RawCapture) add(row Observation) {
	if c.dropIfFull(1) {
		return
	}
	// Charge each retained row, including repeated resource/type metadata, so
	// many individually valid requests cannot grow a run's capture indefinitely.
	// JSON encoding also rejects nonfinite numbers before retaining the row.
	encoded, err := json.Marshal(row)
	if err != nil {
		c.data.Rejected++
		return
	}
	if len(encoded) > maxCaptureBytes-c.retainedBytes {
		c.exhausted = true
		c.data.Dropped++
		return
	}
	c.retainedBytes += len(encoded)
	c.data.Observations = append(c.data.Observations, row)
}

func (c *RawCapture) dropIfFull(count int) bool {
	if !c.exhausted && len(c.data.Observations) < 100000 {
		return false
	}
	c.exhausted = true
	c.data.Dropped += uint64(count)
	return true
}

func (c *RawCapture) traces(data ptrace.Traces) {
	remaining := data.SpanCount()
	if c.dropIfFull(remaining) {
		return
	}
	for i := 0; i < data.ResourceSpans().Len(); i++ {
		if c.dropIfFull(remaining) {
			return
		}
		rs := data.ResourceSpans().At(i)
		resource := rs.Resource().Attributes().AsRaw()
		resourceTypes := mapValueTypes(rs.Resource().Attributes())
		c.data.Dropped += uint64(rs.Resource().DroppedAttributesCount())
		for j := 0; j < rs.ScopeSpans().Len(); j++ {
			ss := rs.ScopeSpans().At(j)
			c.data.Dropped += uint64(ss.Scope().DroppedAttributesCount())
			for k := 0; k < ss.Spans().Len(); k++ {
				if c.dropIfFull(remaining) {
					return
				}
				remaining--
				span := ss.Spans().At(k)
				if span.TraceID().IsEmpty() || span.SpanID().IsEmpty() {
					c.data.Rejected++
					continue
				}
				c.data.Dropped += uint64(span.DroppedAttributesCount()) + uint64(span.DroppedEventsCount()) + uint64(span.DroppedLinksCount())
				if span.Flags()&1 == 0 {
					c.data.Sampling = "sampled_or_unknown"
				}
				c.add(Observation{Signal: "traces", Resource: resource, ResourceTypes: resourceTypes, Attributes: span.Attributes().AsRaw(), AttributeTypes: mapValueTypes(span.Attributes()), Name: span.Name(), TraceID: span.TraceID().String(), SpanID: span.SpanID().String(), ParentID: span.ParentSpanID().String(), Kind: strings.ToUpper(span.Kind().String()), Status: strings.ToUpper(span.Status().Code().String()), Start: uint64(span.StartTimestamp()), Time: uint64(span.StartTimestamp())})
			}
		}
	}
}

func (c *RawCapture) logs(data plog.Logs) {
	remaining := data.LogRecordCount()
	if c.dropIfFull(remaining) {
		return
	}
	for i := 0; i < data.ResourceLogs().Len(); i++ {
		if c.dropIfFull(remaining) {
			return
		}
		rl := data.ResourceLogs().At(i)
		resource := rl.Resource().Attributes().AsRaw()
		resourceTypes := mapValueTypes(rl.Resource().Attributes())
		c.data.Dropped += uint64(rl.Resource().DroppedAttributesCount())
		for j := 0; j < rl.ScopeLogs().Len(); j++ {
			sl := rl.ScopeLogs().At(j)
			c.data.Dropped += uint64(sl.Scope().DroppedAttributesCount())
			for k := 0; k < sl.LogRecords().Len(); k++ {
				if c.dropIfFull(remaining) {
					return
				}
				remaining--
				row := sl.LogRecords().At(k)
				c.data.Dropped += uint64(row.DroppedAttributesCount())
				c.add(Observation{Signal: "logs", Resource: resource, ResourceTypes: resourceTypes, Attributes: row.Attributes().AsRaw(), AttributeTypes: mapValueTypes(row.Attributes()), Name: row.EventName(), TraceID: row.TraceID().String(), SpanID: row.SpanID().String(), Severity: int(row.SeverityNumber()), Body: row.Body().AsRaw(), BodyType: valueType(row.Body()), Time: uint64(row.Timestamp()), ObservedTime: uint64(row.ObservedTimestamp())})
			}
		}
	}
}

func (c *RawCapture) metrics(data pmetric.Metrics) {
	remaining := data.DataPointCount()
	if c.dropIfFull(remaining) {
		return
	}
	for i := 0; i < data.ResourceMetrics().Len(); i++ {
		if c.dropIfFull(remaining) {
			return
		}
		rm := data.ResourceMetrics().At(i)
		resource := rm.Resource().Attributes().AsRaw()
		resourceTypes := mapValueTypes(rm.Resource().Attributes())
		c.data.Dropped += uint64(rm.Resource().DroppedAttributesCount())
		for j := 0; j < rm.ScopeMetrics().Len(); j++ {
			sm := rm.ScopeMetrics().At(j)
			c.data.Dropped += uint64(sm.Scope().DroppedAttributesCount())
			for k := 0; k < sm.Metrics().Len(); k++ {
				if c.dropIfFull(remaining) {
					return
				}
				metric := sm.Metrics().At(k)
				base := Observation{Signal: "metrics", Resource: resource, ResourceTypes: resourceTypes, Name: metric.Name(), Unit: metric.Unit()}
				switch metric.Type() {
				case pmetric.MetricTypeGauge, pmetric.MetricTypeSum:
					var points pmetric.NumberDataPointSlice
					if metric.Type() == pmetric.MetricTypeSum {
						sum := metric.Sum()
						points = sum.DataPoints()
						base.DataType = "sum"
						base.Monotonic = sum.IsMonotonic()
						base.Temporality = strings.ToLower(sum.AggregationTemporality().String())
					} else {
						points = metric.Gauge().DataPoints()
						base.DataType = "gauge"
					}
					for n := 0; n < points.Len(); n++ {
						if c.dropIfFull(remaining) {
							return
						}
						remaining--
						p := points.At(n)
						row := base
						row.Attributes = p.Attributes().AsRaw()
						row.AttributeTypes = mapValueTypes(p.Attributes())
						row.Start = uint64(p.StartTimestamp())
						row.Time = uint64(p.Timestamp())
						if p.Flags().NoRecordedValue() {
							continue
						}
						switch p.ValueType() {
						case pmetric.NumberDataPointValueTypeInt:
							row.Value = p.IntValue()
							row.ValueType = "Int"
						case pmetric.NumberDataPointValueTypeDouble:
							row.Value = p.DoubleValue()
							row.ValueType = "Double"
						default:
							c.data.Rejected++
							continue
						}
						c.add(row)
					}
				case pmetric.MetricTypeHistogram:
					h := metric.Histogram()
					base.DataType = "histogram"
					base.ValueType = "Histogram"
					base.Temporality = strings.ToLower(h.AggregationTemporality().String())
					for n := 0; n < h.DataPoints().Len(); n++ {
						if c.dropIfFull(remaining) {
							return
						}
						remaining--
						p := h.DataPoints().At(n)
						row := base
						row.Attributes = p.Attributes().AsRaw()
						row.AttributeTypes = mapValueTypes(p.Attributes())
						row.Start = uint64(p.StartTimestamp())
						row.Time = uint64(p.Timestamp())
						row.Value = map[string]any{"count": p.Count(), "sum": p.Sum(), "bounds": p.ExplicitBounds().AsRaw(), "buckets": p.BucketCounts().AsRaw()}
						if p.HasMin() {
							row.Value.(map[string]any)["min"] = p.Min()
						}
						if p.HasMax() {
							row.Value.(map[string]any)["max"] = p.Max()
						}
						if p.Flags().NoRecordedValue() || p.Count() == 0 {
							continue
						}
						c.add(row)
					}
				case pmetric.MetricTypeExponentialHistogram:
					h := metric.ExponentialHistogram()
					base.DataType = "exponential_histogram"
					base.ValueType = "ExponentialHistogram"
					base.Temporality = strings.ToLower(h.AggregationTemporality().String())
					for n := 0; n < h.DataPoints().Len(); n++ {
						if c.dropIfFull(remaining) {
							return
						}
						remaining--
						p := h.DataPoints().At(n)
						row := base
						row.Attributes = p.Attributes().AsRaw()
						row.AttributeTypes = mapValueTypes(p.Attributes())
						row.Start = uint64(p.StartTimestamp())
						row.Time = uint64(p.Timestamp())
						row.Value = map[string]any{"count": p.Count(), "sum": p.Sum(), "scale": p.Scale(), "zeroThreshold": p.ZeroThreshold(), "positive": p.Positive().BucketCounts().AsRaw(), "negative": p.Negative().BucketCounts().AsRaw()}
						if p.HasMin() {
							row.Value.(map[string]any)["min"] = p.Min()
						}
						if p.HasMax() {
							row.Value.(map[string]any)["max"] = p.Max()
						}
						if p.Flags().NoRecordedValue() || p.Count() == 0 {
							continue
						}
						c.add(row)
					}
				default:
					if metric.Type() == pmetric.MetricTypeSummary {
						remaining -= metric.Summary().DataPoints().Len()
					}
					c.data.Rejected++
				}
			}
		}
	}
}

func mapValueTypes(values pcommon.Map) map[string]any {
	result := map[string]any{}
	values.Range(func(key string, value pcommon.Value) bool { result[key] = valueType(value); return true })
	return result
}

func valueType(value pcommon.Value) any {
	switch value.Type() {
	case pcommon.ValueTypeMap:
		return map[string]any{"Map": mapValueTypes(value.Map())}
	case pcommon.ValueTypeSlice:
		values := value.Slice()
		items := make([]any, 0, values.Len())
		for i := 0; i < values.Len(); i++ {
			items = append(items, valueType(values.At(i)))
		}
		return map[string]any{"Slice": items}
	default:
		return value.Type().String()
	}
}
