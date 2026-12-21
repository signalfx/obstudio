package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx := context.Background()
	broken := os.Getenv("BROKEN")
	attributes := []attribute.KeyValue{}
	identityMode := os.Getenv("SOURCE_RESOURCE_MODE")
	if identityMode != "default_service" && identityMode != "declared_resource" {
		attributes = append(attributes, attribute.String("service.name", "orders"))
	}
	if broken != "resource" && identityMode != "declared_resource" {
		attributes = append(attributes, attribute.String("deployment.environment.name", "test"))
	}
	res := resource.NewWithAttributes("", attributes...)
	if identityMode == "default_service" || identityMode == "declared_resource" {
		combined, err := resource.Merge(resource.Default(), res)
		if err != nil {
			return err
		}
		res = combined
	}
	te, err := otlptracehttp.New(ctx)
	if err != nil {
		return err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithSyncer(te), sdktrace.WithSampler(sdktrace.AlwaysSample()))
	me, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return err
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me, sdkmetric.WithInterval(time.Hour))))
	le, err := otlploghttp.New(ctx)
	if err != nil {
		return err
	}
	lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(le)))
	unit := "s"
	if broken == "metric" {
		unit = "ms"
	}
	duration, err := mp.Meter("organization-rules-fixture").Float64Histogram("http.server.request.duration", metric.WithUnit(unit))
	if err != nil {
		return err
	}
	logger := lp.Logger("organization-rules-fixture")
	done := make(chan struct{})
	router := chi.NewRouter()
	server := &http.Server{Addr: "127.0.0.1:" + os.Getenv("PORT"), Handler: router}
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if scanner.Text() == "obstudio:flush-and-stop" {
				shutdown, stop := context.WithTimeout(ctx, 5*time.Second)
				_ = server.Shutdown(shutdown)
				stop()
				close(done)
				return
			}
		}
	}()
	router.Get("/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		if broken == "slow_request" {
			time.Sleep(1200 * time.Millisecond)
		}
		incoming := propagation.TraceContext{}.Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		kind := trace.SpanKindServer
		if broken == "span" {
			kind = trace.SpanKindClient
		}
		requestCtx, span := tp.Tracer("organization-rules-fixture").Start(incoming, "GET /orders/{id}", trace.WithSpanKind(kind))
		defer span.End()
		attrs := []attribute.KeyValue{attribute.String("http.request.method", r.Method), attribute.String("http.route", chi.RouteContext(r.Context()).RoutePattern())}
		span.SetAttributes(attrs...)
		record := log.Record{}
		if broken != "observed_timestamp_only" {
			record.SetTimestamp(time.Now())
		}
		record.SetBody(log.StringValue("request completed"))
		record.SetEventName("request.completed")
		record.SetSeverity(log.SeverityInfo)
		status := 200
		if r.URL.Query().Get("error") == "1" {
			status = 500
			record.SetEventName("request.failed")
			record.SetSeverity(log.SeverityError)
			record.SetBody(log.StringValue("controlled failure"))
		}
		if broken == "log" {
			logger.Emit(ctx, record)
		} else {
			logger.Emit(requestCtx, record)
		}
		duration.Record(requestCtx, .01, metric.WithAttributes(attrs...))
		w.WriteHeader(status)
	})
	err = server.ListenAndServe()
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	shutdown, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	return errors.Join(tp.Shutdown(shutdown), mp.Shutdown(shutdown), lp.Shutdown(shutdown))
}
