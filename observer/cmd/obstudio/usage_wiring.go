package main

import (
	"context"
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

// installUsage returns the Reporter for a short-lived install command and a
// finish func that flushes it. Unlike the observer, the process exits right
// after the install, so finish must run before then or the counts are lost.
// Nothing is opened, and so nothing is created under ~/.obstudio, unless an A&U
// endpoint is configured.
func installUsage() (*usage.Reporter, func()) {
	return shortLivedUsage("cli")
}

func shortLivedUsage(launcher string) (*usage.Reporter, func()) {
	if strings.TrimSpace(os.Getenv(usage.EndpointEnv)) == "" {
		return nil, func() {}
	}
	uc := openUserConfig()
	r := newUsageReporter(uc.manager, launcher)
	return r, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := r.Shutdown(ctx); err != nil {
			log.Printf("[usage] flush: %v", err)
		}
		if uc.manager != nil {
			uc.manager.Close()
		}
	}
}

// reportStartFailure sends a failed-start count and waits for it (at most 3s).
// It is for the paths that end in log.Fatalf, which exits without running
// defers, so the observer's own Reporter would never get to flush. It uses a
// separate, short-lived Reporter and does nothing unless an A&U endpoint is set.
func reportStartFailure(errorType string) {
	r, flush := shortLivedUsage(envOr("OBSTUDIO_OWNER", "cli"))
	r.ObserverStartFailed(errorType)
	flush()
}

// fatalStart records a startup failure, then logs and exits like log.Fatalf.
func fatalStart(errorType, format string, args ...any) {
	reportStartFailure(errorType)
	log.Fatalf(format, args...)
}

// recordInstalls wraps an install func so each target's outcome is counted.
func recordInstalls(r *usage.Reporter, install func(target, sharedURL string) error) func(string, string) error {
	return func(target, sharedURL string) error {
		err := install(target, sharedURL)
		r.InstallAttempted(target, err)
		return err
	}
}
