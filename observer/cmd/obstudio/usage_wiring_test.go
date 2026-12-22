package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"

	"github.com/signalfx/obstudio/observer/internal/mcp"
	"github.com/signalfx/obstudio/observer/internal/usage"
	"github.com/signalfx/obstudio/observer/internal/userconfig"
)

func TestUsageGateWithoutAManagerIsOff(t *testing.T) {
	if usageGate(nil)() {
		t.Fatal("usage data must stay off when the setting cannot be read")
	}
}

func TestUsageGateFollowsTheLiveSetting(t *testing.T) {
	m, err := userconfig.NewManager(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	gate := usageGate(m)

	if err := userconfig.Set(m, userconfig.TelemetryEnabled, true); err != nil {
		t.Fatal(err)
	}
	if !gate() {
		t.Error("gate is off after telemetry.enabled was set to true")
	}
	if err := userconfig.Set(m, userconfig.TelemetryEnabled, false); err != nil {
		t.Fatal(err)
	}
	if gate() {
		t.Error("gate is still on after telemetry.enabled was set to false")
	}
}

func TestUsageIntervalOverride(t *testing.T) {
	for in, want := range map[string]string{
		"":     usage.DefaultInterval.String(),
		"15s":  "15s",
		" 2m ": "2m0s",
		"0":    usage.DefaultInterval.String(),
		"-5s":  usage.DefaultInterval.String(),
		"fast": usage.DefaultInterval.String(),
		"60":   usage.DefaultInterval.String(), // no unit: ParseDuration rejects it
	} {
		if got := usageInterval(in).String(); got != want {
			t.Errorf("usageInterval(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestNewUsageReporterIsNilWithoutAnEndpoint(t *testing.T) {
	t.Setenv(usage.EndpointEnv, "")
	if r := newUsageReporter(nil, "cli"); r != nil {
		t.Fatal("expected no Reporter when no endpoint is set")
	}
}

func TestUsageBannerStatus(t *testing.T) {
	if got := usageBannerStatus(nil, nil); !strings.HasPrefix(got, "off") {
		t.Errorf("no reporter: %q, want it to say off", got)
	}

	m, err := userconfig.NewManager(filepath.Join(t.TempDir(), "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	r, err := usage.New(usage.Config{Endpoint: "https://ingest.example.com", Version: "0.1.0", Enabled: usageGate(m)})
	if err != nil || r == nil {
		t.Fatalf("New: %v, %v", r, err)
	}
	t.Cleanup(func() { _ = r.Shutdown(context.Background()) })

	if err := userconfig.Set(m, userconfig.TelemetryEnabled, true); err != nil {
		t.Fatal(err)
	}
	if got := usageBannerStatus(r, m); got != "https://ingest.example.com" {
		t.Errorf("enabled: %q, want the bare URL", got)
	}
	if err := userconfig.Set(m, userconfig.TelemetryEnabled, false); err != nil {
		t.Fatal(err)
	}
	got := usageBannerStatus(r, m)
	if !strings.HasPrefix(got, "https://ingest.example.com") || !strings.Contains(got, "paused") {
		t.Errorf("disabled: %q, want the URL and a note that it is paused", got)
	}
}

func TestInstallUsageOpensNothingWithoutAnEndpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(usage.EndpointEnv, "")
	r, flush := installUsage()
	flush()
	if r != nil {
		t.Fatal("expected no Reporter when no endpoint is set")
	}
	if _, err := os.Stat(filepath.Join(home, sharedObserverStateDirName)); !os.IsNotExist(err) {
		t.Errorf("install created state under the home directory (stat err = %v)", err)
	}
}

func TestInstallCountsEachTargetAndFlushesBeforeReturning(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	oldVersion := version
	version = "0.1.0"
	t.Cleanup(func() { version = oldVersion })

	var mu sync.Mutex
	got := map[string]int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		er := pmetricotlp.NewExportRequest()
		if err := er.UnmarshalProto(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rms := er.Metrics().ResourceMetrics()
		mu.Lock()
		defer mu.Unlock()
		for i := 0; i < rms.Len(); i++ {
			sms := rms.At(i).ScopeMetrics()
			for j := 0; j < sms.Len(); j++ {
				ms := sms.At(j).Metrics()
				for k := 0; k < ms.Len(); k++ {
					if ms.At(k).Name() != "obstudio.install.count" {
						continue
					}
					dps := ms.At(k).Sum().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						tv, _ := dps.At(d).Attributes().Get("target")
						sv, _ := dps.At(d).Attributes().Get("status")
						got[tv.AsString()+"/"+sv.AsString()] += dps.At(d).IntValue()
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	t.Setenv(usage.EndpointEnv, srv.URL)
	t.Setenv(usage.IntervalEnv, "1h") // only the flush can send

	r, flush := installUsage()
	if r == nil {
		t.Fatal("expected a Reporter")
	}
	err := runInstallTargetsWith([]string{"codex", "cursor", "claude-code"}, "", recordInstalls(r, func(target, _ string) error {
		if target == "cursor" {
			return errors.New("boom")
		}
		return nil
	}))
	if err == nil || !strings.Contains(err.Error(), "cursor") {
		t.Fatalf("err = %v, want the cursor failure to be returned unchanged", err)
	}
	flush()

	mu.Lock()
	defer mu.Unlock()
	want := map[string]int64{"codex/success": 1, "cursor/failure": 1, "claude-code/success": 1}
	if len(got) != len(want) {
		t.Fatalf("counts = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
}

func TestRecordInstallsOnANilReporterPassesTheResultThrough(t *testing.T) {
	want := errors.New("boom")
	if err := recordInstalls(nil, func(string, string) error { return want })("cursor", ""); err != want {
		t.Errorf("err = %v, want %v", err, want)
	}
}

func TestReportStartFailureSendsBeforeReturning(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	oldVersion := version
	version = "0.1.0"
	t.Cleanup(func() { version = oldVersion })

	var mu sync.Mutex
	got := map[string]int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		er := pmetricotlp.NewExportRequest()
		if err := er.UnmarshalProto(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rms := er.Metrics().ResourceMetrics()
		mu.Lock()
		defer mu.Unlock()
		for i := 0; i < rms.Len(); i++ {
			sms := rms.At(i).ScopeMetrics()
			for j := 0; j < sms.Len(); j++ {
				ms := sms.At(j).Metrics()
				for k := 0; k < ms.Len(); k++ {
					if ms.At(k).Name() != "obstudio.observer.start.count" {
						continue
					}
					dps := ms.At(k).Sum().DataPoints()
					for d := 0; d < dps.Len(); d++ {
						sv, _ := dps.At(d).Attributes().Get("status")
						ev, _ := dps.At(d).Attributes().Get("error.type")
						got[sv.AsString()+"/"+ev.AsString()] += dps.At(d).IntValue()
					}
				}
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	t.Setenv(usage.EndpointEnv, srv.URL)
	t.Setenv(usage.IntervalEnv, "1h") // only the flush can send

	reportStartFailure(usage.ErrPortInUse)

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got["failure/port_in_use"] != 1 {
		t.Fatalf("counts = %v, want one failure/port_in_use", got)
	}
}

func TestReportStartFailureDoesNothingWithoutAnEndpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(usage.EndpointEnv, "")
	reportStartFailure(usage.ErrPortInUse)
	if _, err := os.Stat(filepath.Join(home, sharedObserverStateDirName)); !os.IsNotExist(err) {
		t.Errorf("a failed start created state under the home directory (stat err = %v)", err)
	}
}

// mcp finds the Reporter through a type switch on []any, so a changed method
// signature would silently stop tool calls from being counted. This fails to
// compile instead.
var _ mcp.ToolUsage = (*usage.Reporter)(nil)
