package main

import (
	"log"
	"os"
	"strings"
	"time"

	"github.com/signalfx/obstudio/observer/internal/usage"
	"github.com/signalfx/obstudio/observer/internal/userconfig"
)

// usageGate reports whether the user allows usage data. It reads the live
// setting, so a change in ~/.obstudio/config.yaml takes effect without a
// restart. Without a Manager the setting cannot be read, so the answer is the
// fail-safe one: no.
func usageGate(m *userconfig.Manager) func() bool {
	return func() bool {
		if m == nil {
			return false
		}
		return m.Get().Telemetry.Enabled
	}
}

// usageInterval reads the export interval override. An unset or invalid value
// gives the contract's default.
func usageInterval(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return usage.DefaultInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		log.Printf("[usage] ignoring %s=%q (want a positive duration such as 30s); using %s", usage.IntervalEnv, raw, usage.DefaultInterval)
		return usage.DefaultInterval
	}
	return d
}

// usageBannerStatus is the text of the startup banner's A&U telemetry line: the
// proxy URL when reporting is on, a note when the user's setting pauses it, and
// "off" when nothing is configured.
func usageBannerStatus(r *usage.Reporter, m *userconfig.Manager) string {
	if r == nil {
		return "off (no endpoint set, or the build cannot report)"
	}
	if !usageGate(m)() {
		return r.Endpoint() + " (paused: telemetry.enabled is false)"
	}
	return r.Endpoint()
}

// newUsageReporter builds the Reporter for this process. It returns nil, which
// is safe to use, when no endpoint is configured or the build cannot be
// reported (see usage.New).
func newUsageReporter(m *userconfig.Manager, launcher string) *usage.Reporter {
	r, err := usage.New(usage.Config{
		Endpoint: os.Getenv(usage.EndpointEnv),
		Version:  version,
		Launcher: launcher,
		Enabled:  usageGate(m),
		Interval: usageInterval(os.Getenv(usage.IntervalEnv)),
		Logf:     log.Printf,
	})
	if err != nil {
		log.Printf("[usage] telemetry is off: %v", err)
		return nil
	}
	return r
}
