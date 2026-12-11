package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestTracker() (*idleTracker, *fakeClock) {
	clock := &fakeClock{now: time.Unix(1_700_000_000, 0)}
	return newIdleTracker(clock.Now), clock
}

func TestParseIdleTimeout(t *testing.T) {
	cases := []struct {
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{"", defaultIdleTimeout, false},
		{"  ", defaultIdleTimeout, false},
		{"90m", 90 * time.Minute, false},
		{"2h", 2 * time.Hour, false},
		{"0", 0, false},
		{"off", 0, false},
		{"OFF", 0, false},
		{"-5m", 0, true},
		{"soon", 0, true},
	}
	for _, tc := range cases {
		got, err := parseIdleTimeout(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Fatalf("parseIdleTimeout(%q) error = %v, wantErr %v", tc.raw, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("parseIdleTimeout(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestIdleTimeoutAppliesOnlyToRuntimesStartedForAgentSessions(t *testing.T) {
	cases := []struct {
		name       string
		authorized bool
		owner      string
		mode       string
		want       bool
	}{
		{"obstudio start", true, "cli", managedObserverMode, true},
		{"obstudio start without the launch capability", false, "cli", managedObserverMode, false},
		{"claude plugin bootstrap", false, "claude-plugin", pluginManagedMode, true},
		{"codex plugin bootstrap", false, "codex-plugin", pluginManagedMode, true},
		{"vscode extension runtime", false, "vscode-extension", pluginManagedMode, false},
		{"plugin owner in standalone mode", false, "claude-plugin", "standalone", false},
		{"plain standalone run", false, "cli", "standalone", false},
		{"unknown owner", false, "someone-else", pluginManagedMode, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := idleTimeoutApplies(tc.authorized, tc.owner, tc.mode); got != tc.want {
				t.Fatalf("idleTimeoutApplies(%v, %q, %q) = %v, want %v", tc.authorized, tc.owner, tc.mode, got, tc.want)
			}
		})
	}
}

func TestIdleCheckEveryScalesWithTheTimeout(t *testing.T) {
	cases := map[time.Duration]time.Duration{
		4 * time.Hour:         time.Minute,
		4 * time.Minute:       time.Minute,
		2 * time.Minute:       30 * time.Second,
		3 * time.Second:       750 * time.Millisecond,
		50 * time.Millisecond: 100 * time.Millisecond,
	}
	for timeout, want := range cases {
		if got := idleCheckEvery(timeout); got != want {
			t.Fatalf("idleCheckEvery(%v) = %v, want %v", timeout, got, want)
		}
	}
}

func TestIdleTrackerBecomesIdleOnlyAfterTimeout(t *testing.T) {
	tracker, clock := newTestTracker()
	if tracker.Idle(time.Hour) {
		t.Fatal("a new tracker must not be idle")
	}
	clock.Advance(59 * time.Minute)
	if tracker.Idle(time.Hour) {
		t.Fatal("idle before the timeout elapsed")
	}
	clock.Advance(time.Minute)
	if !tracker.Idle(time.Hour) {
		t.Fatal("not idle once the timeout elapsed")
	}
	tracker.Touch()
	if tracker.Idle(time.Hour) {
		t.Fatal("Touch must reset idleness")
	}
}

func TestIdleTrackerInflightRequestBlocksIdleUntilItEnds(t *testing.T) {
	tracker, clock := newTestTracker()
	end := tracker.begin()
	clock.Advance(3 * time.Hour)
	if tracker.Idle(time.Hour) {
		t.Fatal("a running request must keep the runtime alive")
	}
	end()
	end() // ending twice must not underflow the counter
	if tracker.Idle(time.Hour) {
		t.Fatal("finishing a request counts as activity")
	}
	clock.Advance(time.Hour)
	if !tracker.Idle(time.Hour) {
		t.Fatal("idle after the request ended and the timeout elapsed")
	}
}

func TestIdleMiddlewareCountsOnlyAgentDrivenRequests(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		path       string
		wantActive bool
	}{
		{"mcp call", http.MethodPost, "/mcp", true},
		{"mcp stream open", http.MethodGet, "/mcp", true},
		{"mcp delete", http.MethodDelete, "/mcp", true},
		{"co-located otlp traces", http.MethodPost, "/otel/v1/traces", true},
		{"co-located agent traces", http.MethodPost, "/v2/trace/otlp", true},
		{"mutating api call", http.MethodPost, "/api/settings", true},
		{"ui polling read", http.MethodGet, "/api/workspaces", false},
		{"health probe", http.MethodGet, "/api/health", false},
		{"websocket upgrade", http.MethodGet, "/api/ws", false},
		{"static asset", http.MethodGet, "/assets/app.js", false},
		{"cors preflight", http.MethodOptions, "/api/settings", false},
		{"managed stop", http.MethodPost, managedStopPath, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracker, clock := newTestTracker()
			clock.Advance(2 * time.Hour)
			handler := tracker.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(tc.method, tc.path, nil))
			if response.Code != http.StatusNoContent {
				t.Fatalf("middleware must pass the request through, got %d", response.Code)
			}
			if active := !tracker.Idle(time.Hour); active != tc.wantActive {
				t.Fatalf("%s %s counted as activity = %v, want %v", tc.method, tc.path, active, tc.wantActive)
			}
		})
	}
}

func TestIdleMiddlewareHoldsRuntimeAliveDuringALongMCPCall(t *testing.T) {
	testIdleMiddlewareHoldsRequest(t, "/mcp")
}

func TestIdleMiddlewareHoldsRuntimeAliveDuringOrganizationRuleRequest(t *testing.T) {
	testIdleMiddlewareHoldsRequest(t, "/api/organization/rules/source")
}

func testIdleMiddlewareHoldsRequest(t *testing.T, path string) {
	t.Helper()
	tracker, clock := newTestTracker()
	started := make(chan struct{})
	release := make(chan struct{})
	handler := tracker.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	done := make(chan struct{})
	t.Cleanup(func() { close(release); <-done })
	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil))
	}()
	<-started
	clock.Advance(5 * time.Hour)
	if tracker.Idle(time.Hour) {
		t.Fatal("idle while a request was still running", path)
	}
}

func TestWatchIdleRequestsOneStopWhenIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tracker, clock := newTestTracker()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tick := make(chan time.Time)
		stop := make(chan struct{}, 2)
		done := make(chan struct{})
		go func() {
			defer close(done)
			watchIdle(ctx, tracker, time.Hour, tick, stop)
		}()

		tick <- time.Time{}
		synctest.Wait() // Wait for the idle check before advancing the clock.
		select {
		case <-stop:
			t.Fatal("stop requested before the runtime was idle")
		default:
		}

		clock.Advance(time.Hour)
		tick <- time.Time{}
		<-done
		if len(stop) != 1 {
			t.Fatalf("want exactly one stop request, got %d", len(stop))
		}
	})
}

func TestWatchIdleStopsWhenContextEnds(t *testing.T) {
	tracker, _ := newTestTracker()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchIdle(ctx, tracker, time.Hour, make(chan time.Time), make(chan struct{}, 1))
	}()
	cancel()
	<-done
}

func TestWatchIdleDoesNotBlockWhenAStopIsAlreadyQueued(t *testing.T) {
	tracker, clock := newTestTracker()
	tick := make(chan time.Time)
	stop := make(chan struct{}, 1)
	stop <- struct{}{} // a manual stop is already queued
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchIdle(context.Background(), tracker, time.Hour, tick, stop)
	}()
	clock.Advance(time.Hour)
	tick <- time.Time{}
	<-done
}

func TestIdleTimeoutIsPreservedAcrossManagedRestart(t *testing.T) {
	t.Setenv(idleTimeoutEnv, "90m")
	merged := mergeManagedEnvironment(nil, currentManagedEnvironment())
	found := false
	for _, entry := range merged {
		if entry == idleTimeoutEnv+"=90m" {
			found = true
		}
	}
	if !found {
		t.Fatalf("%s must be part of the persisted managed environment, got %v", idleTimeoutEnv, merged)
	}
}
