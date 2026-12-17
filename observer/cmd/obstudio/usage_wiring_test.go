package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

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
