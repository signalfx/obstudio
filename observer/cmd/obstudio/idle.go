package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	idleTimeoutEnv     = "OBSTUDIO_IDLE_TIMEOUT"
	defaultIdleTimeout = 4 * time.Hour
	idleCheckInterval  = time.Minute
)

// pluginManagedMode is the OBSTUDIO_MODE the Claude Code and Codex plugin
// bootstraps pass when they start the runtime directly.
const pluginManagedMode = "managed"

// idleTimeoutApplies reports whether this runtime was started for an agent
// session and should stop itself when idle: either by `obstudio start`, or
// directly by a plugin bootstrap. A runtime owned by the VS Code extension, or
// a standalone run, is never stopped this way.
func idleTimeoutApplies(managedLaunchAuthorized bool, owner, mode string) bool {
	switch {
	case managedLaunchAuthorized && owner == "cli" && mode == managedObserverMode:
		return true
	case mode == pluginManagedMode && (owner == "claude-plugin" || owner == "codex-plugin"):
		return true
	default:
		return false
	}
}

// idleCheckEvery is how often the watcher looks for idleness: a quarter of the
// timeout, never slower than a minute and never faster than 100ms, so short
// timeouts stay responsive without busy polling.
func idleCheckEvery(timeout time.Duration) time.Duration {
	interval := timeout / 4
	if interval > idleCheckInterval {
		interval = idleCheckInterval
	}
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	return interval
}

// parseIdleTimeout reads the managed runtime idle timeout. An empty value uses
// the default; "0" or "off" disables the timeout.
func parseIdleTimeout(raw string) (time.Duration, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return defaultIdleTimeout, nil
	}
	if strings.EqualFold(value, "off") {
		return 0, nil
	}
	timeout, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be a duration such as 4h, or 0 or off to disable: %w", idleTimeoutEnv, err)
	}
	if timeout < 0 {
		return 0, fmt.Errorf("%s must not be negative", idleTimeoutEnv)
	}
	return timeout, nil
}

// idleTracker records the last time the runtime did real work for an agent.
// Passive traffic (UI polling, health probes, open websockets) never counts, so
// a forgotten browser tab cannot keep the runtime alive.
type idleTracker struct {
	mu       sync.Mutex
	last     time.Time
	inflight int
	now      func() time.Time
}

func newIdleTracker(now func() time.Time) *idleTracker {
	if now == nil {
		now = time.Now
	}
	return &idleTracker{last: now(), now: now}
}

// Touch records activity now.
func (t *idleTracker) Touch() {
	t.mu.Lock()
	t.last = t.now()
	t.mu.Unlock()
}

// begin marks a request that must not be interrupted by an idle stop, such as
// a long validation. The returned function ends it and counts as activity.
func (t *idleTracker) begin() func() {
	t.mu.Lock()
	t.inflight++
	t.last = t.now()
	t.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			t.mu.Lock()
			t.inflight--
			t.last = t.now()
			t.mu.Unlock()
		})
	}
}

// Idle reports whether nothing has happened for at least timeout and no
// tracked request is still running.
func (t *idleTracker) Idle(timeout time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.inflight == 0 && t.now().Sub(t.last) >= timeout
}

// Middleware counts agent-driven requests as activity: MCP calls, OTLP ingest
// on the co-located paths, and mutating API calls. Everything else, including
// the websocket, health and status probes and the UI's polling reads, is
// ignored.
func (t *idleTracker) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch classifyActivity(r) {
		case activityTracked:
			defer t.begin()()
		case activityTouch:
			t.Touch()
		}
		next.ServeHTTP(w, r)
	})
}

type activityKind int

const (
	activityIgnored activityKind = iota
	activityTouch
	activityTracked
)

func classifyActivity(r *http.Request) activityKind {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && (path == "/mcp" || path == "/v2/trace/otlp" || strings.HasPrefix(path, "/otel/")):
		return activityTracked
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/organization/rules/"):
		return activityTracked
	case path == managedStopPath:
		return activityIgnored
	case r.Method == http.MethodGet && path == "/mcp":
		// The MCP event stream stays open for the life of a client.
		return activityTouch
	case r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions:
		return activityIgnored
	default:
		return activityTouch
	}
}

// watchIdle asks for a managed stop once the tracker has been idle for timeout.
// It sends at most one request and returns when ctx ends or the request is sent.
func watchIdle(ctx context.Context, tracker *idleTracker, timeout time.Duration, tick <-chan time.Time, stop chan<- struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			if !tracker.Idle(timeout) {
				continue
			}
			select {
			case stop <- struct{}{}:
			default:
			}
			return
		}
	}
}
