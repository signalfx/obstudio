package usage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
)

// fakeProxy records what the exporter posts.
type fakeProxy struct {
	*httptest.Server
	mu       sync.Mutex
	paths    []string
	requests []pmetric.Metrics
}

func newFakeProxy(t *testing.T) *fakeProxy {
	t.Helper()
	p := &fakeProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := pmetricotlp.NewExportRequest()
		if err := req.UnmarshalProto(body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		p.paths = append(p.paths, r.Method+" "+r.URL.Path)
		p.requests = append(p.requests, req.Metrics())
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *fakeProxy) received() ([]string, []pmetric.Metrics) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.paths...), append([]pmetric.Metrics(nil), p.requests...)
}

func newReporter(t *testing.T, endpoint string, enabled func() bool) *Reporter {
	t.Helper()
	r, err := New(Config{
		Endpoint: endpoint,
		Version:  "0.1.0",
		Launcher: "cli",
		Enabled:  enabled,
		Interval: time.Hour, // exports happen only on Shutdown
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if r == nil {
		t.Fatal("New returned a nil Reporter")
	}
	return r
}

func always() bool { return true }

func resourceAttrs(t *testing.T, rm pmetric.ResourceMetrics) map[string]string {
	t.Helper()
	out := map[string]string{}
	rm.Resource().Attributes().Range(func(k string, v pcommon.Value) bool {
		out[k] = v.AsString()
		return true
	})
	return out
}

// pinIdentity replaces the host ID and user name lookups for one test.
func pinIdentity(t *testing.T, hostID, username string) {
	t.Helper()
	oldHost, oldUser := lookupHostID, lookupUsername
	lookupHostID = func() string { return hostID }
	lookupUsername = func() string { return username }
	t.Cleanup(func() { lookupHostID, lookupUsername = oldHost, oldUser })
}

func TestShutdownFlushesStartAndStopAsDeltaCounters(t *testing.T) {
	pinIdentity(t, "host-1", "alice")
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, always)

	r.ObserverStarted()
	r.ObserverStopped(StopSignal)
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	paths, reqs := p.received()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1 (paths %v)", len(reqs), paths)
	}
	if paths[0] != "POST /v1/metrics" {
		t.Errorf("request = %q, want POST /v1/metrics", paths[0])
	}

	rm := reqs[0].ResourceMetrics().At(0)
	wantRes := map[string]string{
		"service.name":       "obstudio",
		"service.version":    "0.1.0",
		"obstudio.launcher":  "cli",
		"obstudio.user_hash": userHash("host-1", "alice"),
	}
	got := resourceAttrs(t, rm)
	for k, v := range wantRes {
		if got[k] != v {
			t.Errorf("resource %s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range []string{"os.type", "host.arch"} {
		if !resourcePattern.MatchString(got[k]) {
			t.Errorf("resource %s = %q does not match the proxy's pattern", k, got[k])
		}
	}
	if len(got) != 6 {
		t.Errorf("resource has %d attributes (%v), want exactly the 6 contract ones", len(got), got)
	}

	type point struct{ attr, value string }
	want := map[string]point{
		startCountName: {"status", StatusSuccess},
		stopCountName:  {"reason", StopSignal},
	}
	seen := map[string]bool{}
	sms := rm.ScopeMetrics()
	for i := 0; i < sms.Len(); i++ {
		ms := sms.At(i).Metrics()
		for j := 0; j < ms.Len(); j++ {
			m := ms.At(j)
			if m.Name() == uptimeName {
				continue // covered by TestUptimeIsAGaugeOfSecondsSinceStart
			}
			w, ok := want[m.Name()]
			if !ok {
				t.Errorf("unexpected metric %q", m.Name())
				continue
			}
			seen[m.Name()] = true
			if m.Type() != pmetric.MetricTypeSum {
				t.Errorf("%s type = %v, want Sum", m.Name(), m.Type())
				continue
			}
			sum := m.Sum()
			if !sum.IsMonotonic() {
				t.Errorf("%s is not monotonic", m.Name())
			}
			if sum.AggregationTemporality() != pmetric.AggregationTemporalityDelta {
				t.Errorf("%s temporality = %v, want Delta", m.Name(), sum.AggregationTemporality())
			}
			if sum.DataPoints().Len() != 1 {
				t.Fatalf("%s has %d data points, want 1", m.Name(), sum.DataPoints().Len())
			}
			dp := sum.DataPoints().At(0)
			if dp.IntValue() != 1 {
				t.Errorf("%s value = %d, want 1", m.Name(), dp.IntValue())
			}
			if v, _ := dp.Attributes().Get(w.attr); v.AsString() != w.value {
				t.Errorf("%s %s = %q, want %q", m.Name(), w.attr, v.AsString(), w.value)
			}
			if dp.Attributes().Len() != 1 {
				t.Errorf("%s has %d attributes, want only %s", m.Name(), dp.Attributes().Len(), w.attr)
			}
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("metric %s was not sent", name)
		}
	}
}

func TestNothingIsSentWhileDisabled(t *testing.T) {
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, func() bool { return false })

	r.ObserverStarted()
	r.ObserverStopped(StopSignal)
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, reqs := p.received(); len(reqs) != 0 {
		t.Fatalf("sent %d requests while telemetry was disabled", len(reqs))
	}
}

func TestDisablingBeforeTheExportDiscardsRecordedData(t *testing.T) {
	p := newFakeProxy(t)
	var on atomic.Bool
	on.Store(true)
	r := newReporter(t, p.URL, on.Load)

	r.ObserverStarted() // recorded while enabled
	on.Store(false)     // the user turns it off before the interval elapses
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, reqs := p.received(); len(reqs) != 0 {
		t.Fatalf("sent %d requests after the user disabled telemetry", len(reqs))
	}
}

func TestEnablingLaterSendsOnlyWhatWasRecordedAfter(t *testing.T) {
	p := newFakeProxy(t)
	var on atomic.Bool
	r := newReporter(t, p.URL, on.Load)

	r.ObserverStarted() // dropped: disabled
	on.Store(true)
	r.ObserverStopped(StopSignal)
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	_, reqs := p.received()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	var names []string
	ms := reqs[0].ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	for i := 0; i < ms.Len(); i++ {
		if ms.At(i).Name() != uptimeName { // a gauge: always sent while enabled
			names = append(names, ms.At(i).Name())
		}
	}
	if len(names) != 1 || names[0] != stopCountName {
		t.Fatalf("sent metrics %v, want only %s", names, stopCountName)
	}
}

func TestNotConfiguredReturnsANilReporterThatIsSafeToUse(t *testing.T) {
	var logged []string
	logf := func(f string, _ ...any) { logged = append(logged, f) }
	cases := []struct {
		name string
		cfg  Config
		log  bool
	}{
		{"no endpoint", Config{Version: "0.1.0", Enabled: always}, false},
		{"endpoint with a path", Config{Endpoint: "https://x.example/v1/metrics", Version: "0.1.0", Enabled: always}, true},
		{"endpoint without a scheme", Config{Endpoint: "x.example:14320", Version: "0.1.0", Enabled: always}, true},
		{"dev version", Config{Endpoint: "https://x.example", Version: "dev", Enabled: always}, true},
		{"empty version", Config{Endpoint: "https://x.example", Version: "", Enabled: always}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logged = nil
			tc.cfg.Logf = logf
			r, err := New(tc.cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if r != nil {
				t.Fatal("expected a nil Reporter")
			}
			if tc.log && len(logged) == 0 {
				t.Error("expected the reason to be logged")
			}
			r.ObserverStarted()
			r.ObserverStopped(StopSignal)
			if err := r.Shutdown(context.Background()); err != nil {
				t.Fatalf("nil Shutdown: %v", err)
			}
		})
	}
}

func TestNewRequiresAGate(t *testing.T) {
	if _, err := New(Config{Endpoint: "https://x.example", Version: "0.1.0"}); err == nil {
		t.Fatal("expected an error when Enabled is nil")
	}
}

func TestSanitizeLauncher(t *testing.T) {
	for in, want := range map[string]string{
		"cli":       "cli",
		"VSCode":    "vscode",
		"  claude":  "claude",
		"":          "unknown",
		"has space": "unknown",
		"a/b":       "unknown",
	} {
		if got := sanitizeLauncher(in); got != want {
			t.Errorf("sanitizeLauncher(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSemverPatternAcceptsTheVersionsWeShip(t *testing.T) {
	for _, v := range []string{"0.1.0", "0.5.2", "1.2.3-rc.1", "1.2.3+build.5"} {
		if !semverPattern.MatchString(v) {
			t.Errorf("%q should be accepted", v)
		}
	}
	for _, v := range []string{"dev", "v0.1.0", "0.1", "", "0.1.0 "} {
		if semverPattern.MatchString(v) {
			t.Errorf("%q should be rejected", v)
		}
	}
}

func TestUserHashIsStable16LowercaseHexOfHostAndUser(t *testing.T) {
	h := userHash("host-1", "alice")
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(h) {
		t.Fatalf("userHash = %q, want 16 lowercase hex characters", h)
	}
	if h != userHash("host-1", "alice") {
		t.Error("userHash is not stable for the same inputs")
	}
	if h == userHash("host-2", "alice") || h == userHash("host-1", "bob") {
		t.Error("userHash does not distinguish host or user")
	}
	sum := sha256.Sum256([]byte("host-1:alice"))
	if want := hex.EncodeToString(sum[:8]); h != want {
		t.Errorf("userHash = %q, want first 8 bytes of SHA-256(host:user) = %q", h, want)
	}
}

func TestUserHashIsOmittedWhenAnInputIsUnknown(t *testing.T) {
	for _, c := range []struct{ host, user string }{{"", "alice"}, {"host-1", ""}, {"", ""}} {
		if h := userHash(c.host, c.user); h != "" {
			t.Errorf("userHash(%q, %q) = %q, want empty", c.host, c.user, h)
		}
	}

	pinIdentity(t, "host-1", "")
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, always)
	r.ObserverStarted()
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	_, reqs := p.received()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	got := resourceAttrs(t, reqs[0].ResourceMetrics().At(0))
	if _, ok := got["obstudio.user_hash"]; ok {
		t.Errorf("user_hash present with no user name: %v", got)
	}
	if len(got) != 5 {
		t.Errorf("resource has %d attributes (%v), want the 5 without user_hash", len(got), got)
	}
}

func TestNormalizeRemoteMakesEveryFormOfOneRepoEqual(t *testing.T) {
	same := []string{
		"https://github.com/Org/Repo.git",
		"https://user:secret@github.com/org/repo",
		"https://github.com:8443/org/repo/",
		"ssh://git@github.com/org/repo.git",
		"git@github.com:org/repo.git",
		"github.com:org/repo",
		"  https://GitHub.com/org/repo.git\n",
	}
	for _, r := range same {
		if got := normalizeRemote(r); got != "github.com/org/repo" {
			t.Errorf("normalizeRemote(%q) = %q, want github.com/org/repo", r, got)
		}
	}
	for _, r := range []string{"", "/srv/git/repo.git", "../repo", "file:///srv/repo.git", "https://github.com", "https://github.com/"} {
		if got := normalizeRemote(r); got != "" {
			t.Errorf("normalizeRemote(%q) = %q, want empty", r, got)
		}
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestRepoHash(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)

	plain := t.TempDir()
	if h := RepoHash(plain); h != "" {
		t.Errorf("plain folder: RepoHash = %q, want empty", h)
	}

	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	if h := RepoHash(repo); h != "" {
		t.Errorf("repo without a remote: RepoHash = %q, want empty", h)
	}

	gitIn(t, repo, "remote", "add", "origin", "git@github.com:Org/Repo.git")
	h := RepoHash(repo)
	sum := sha256.Sum256([]byte("github.com/org/repo"))
	if want := hex.EncodeToString(sum[:8]); h != want {
		t.Fatalf("RepoHash = %q, want %q", h, want)
	}

	sub := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := RepoHash(sub); got != h {
		t.Errorf("subfolder RepoHash = %q, want the repository's %q", got, h)
	}

	other := t.TempDir()
	gitIn(t, other, "init", "-q")
	gitIn(t, other, "remote", "add", "origin", "https://github.com/org/repo")
	if got := RepoHash(other); got != h {
		t.Errorf("same repo via https: RepoHash = %q, want %q", got, h)
	}

	local := t.TempDir()
	gitIn(t, local, "init", "-q")
	gitIn(t, local, "remote", "add", "origin", "/srv/git/repo.git")
	if got := RepoHash(local); got != "" {
		t.Errorf("local-path remote: RepoHash = %q, want empty", got)
	}
}

func TestUptimeIsAGaugeOfSecondsSinceStart(t *testing.T) {
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, always)
	r.now = func() time.Time { return r.started.Add(90 * time.Second) }

	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	_, reqs := p.received()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	var found bool
	sms := reqs[0].ResourceMetrics().At(0).ScopeMetrics()
	for i := 0; i < sms.Len(); i++ {
		ms := sms.At(i).Metrics()
		for j := 0; j < ms.Len(); j++ {
			m := ms.At(j)
			if m.Name() != uptimeName {
				continue
			}
			found = true
			if m.Type() != pmetric.MetricTypeGauge {
				t.Fatalf("type = %v, want Gauge", m.Type())
			}
			if m.Unit() != "s" {
				t.Errorf("unit = %q, want s", m.Unit())
			}
			dps := m.Gauge().DataPoints()
			if dps.Len() != 1 {
				t.Fatalf("got %d data points, want 1", dps.Len())
			}
			if v := dps.At(0).DoubleValue(); v != 90 {
				t.Errorf("value = %v, want 90", v)
			}
			if n := dps.At(0).Attributes().Len(); n != 0 {
				t.Errorf("has %d attributes, want none", n)
			}
		}
	}
	if !found {
		t.Errorf("%s was not sent", uptimeName)
	}
}

func TestUptimeIsNotSentWhileDisabled(t *testing.T) {
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, func() bool { return false })
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, reqs := p.received(); len(reqs) != 0 {
		t.Errorf("got %d requests while disabled, want 0", len(reqs))
	}
}

func TestInstallAttemptedCountsEachTargetAndOutcome(t *testing.T) {
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, always)

	r.InstallAttempted("claude-code", nil)
	r.InstallAttempted("claude-code", nil)
	r.InstallAttempted("cursor", errors.New("boom"))
	r.InstallAttempted("Bad Target!", nil)
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	_, reqs := p.received()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	got := map[string]int64{}
	sms := reqs[0].ResourceMetrics().At(0).ScopeMetrics()
	for i := 0; i < sms.Len(); i++ {
		ms := sms.At(i).Metrics()
		for j := 0; j < ms.Len(); j++ {
			m := ms.At(j)
			if m.Name() != installName {
				continue
			}
			if m.Sum().AggregationTemporality() != pmetric.AggregationTemporalityDelta || !m.Sum().IsMonotonic() {
				t.Errorf("%s must be a monotonic delta sum", installName)
			}
			if m.Unit() != attemptUnit {
				t.Errorf("unit = %q, want %s", m.Unit(), attemptUnit)
			}
			dps := m.Sum().DataPoints()
			for k := 0; k < dps.Len(); k++ {
				dp := dps.At(k)
				if dp.Attributes().Len() != 2 {
					t.Errorf("data point has %d attributes, want target and status", dp.Attributes().Len())
				}
				tv, _ := dp.Attributes().Get("target")
				sv, _ := dp.Attributes().Get("status")
				got[tv.AsString()+"/"+sv.AsString()] = dp.IntValue()
			}
		}
	}
	want := map[string]int64{
		"claude-code/success": 2,
		"cursor/failure":      1,
		"unknown/success":     1,
	}
	if len(got) != len(want) {
		t.Fatalf("data points = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
}

func TestInstallAttemptedIsSilentWhileDisabledAndOnANilReporter(t *testing.T) {
	var nilReporter *Reporter
	nilReporter.InstallAttempted("cursor", nil) // must not panic

	p := newFakeProxy(t)
	r := newReporter(t, p.URL, func() bool { return false })
	r.InstallAttempted("cursor", nil)
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, reqs := p.received(); len(reqs) != 0 {
		t.Errorf("got %d requests while disabled, want 0", len(reqs))
	}
}

func TestObserverStartFailedCountsEachErrorTypeAndKeepsUnknownsClosed(t *testing.T) {
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, always)

	r.ObserverStartFailed(ErrPortInUse)
	r.ObserverStartFailed(ErrPortInUse)
	r.ObserverStartFailed(ErrConfigInvalid)
	r.ObserverStartFailed("something we invented") // must not leak a new value
	r.ObserverStarted()
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	_, reqs := p.received()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	got := map[string]int64{}
	sms := reqs[0].ResourceMetrics().At(0).ScopeMetrics()
	for i := 0; i < sms.Len(); i++ {
		ms := sms.At(i).Metrics()
		for j := 0; j < ms.Len(); j++ {
			if ms.At(j).Name() != startCountName {
				continue
			}
			dps := ms.At(j).Sum().DataPoints()
			for k := 0; k < dps.Len(); k++ {
				a := dps.At(k).Attributes()
				sv, _ := a.Get("status")
				errType := ""
				if ev, ok := a.Get("error.type"); ok {
					errType = ev.AsString()
				}
				got[sv.AsString()+"/"+errType] = dps.At(k).IntValue()
				if sv.AsString() == StatusSuccess && a.Len() != 1 {
					t.Errorf("a success has %d attributes, want only status", a.Len())
				}
			}
		}
	}
	want := map[string]int64{
		"failure/port_in_use":    2,
		"failure/config_invalid": 1,
		"failure/unknown":        1,
		"success/":               1,
	}
	if len(got) != len(want) {
		t.Fatalf("data points = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
}

func TestStartFailureIsSilentWhileDisabledAndOnANilReporter(t *testing.T) {
	var nilReporter *Reporter
	nilReporter.ObserverStartFailed(ErrPortInUse) // must not panic

	p := newFakeProxy(t)
	r := newReporter(t, p.URL, func() bool { return false })
	r.ObserverStartFailed(ErrPortInUse)
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, reqs := p.received(); len(reqs) != 0 {
		t.Errorf("got %d requests while disabled, want 0", len(reqs))
	}
}

func TestClassifyStartErrorOnRealListenFailures(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, inUse := net.Listen("tcp", l.Addr().String())
	if got := ClassifyStartError(inUse); got != ErrPortInUse {
		t.Errorf("a real address-in-use error = %q, want %q", got, ErrPortInUse)
	}

	cases := []struct {
		name string
		err  error
		want string
	}{
		{"wrapped in use", fmt.Errorf("start: %w", &net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EADDRINUSE)}), ErrPortInUse},
		{"permission", fmt.Errorf("start: %w", &net.OpError{Op: "listen", Err: os.NewSyscallError("bind", syscall.EACCES)}), ErrPermissionDenied},
		{"fs permission", fs.ErrPermission, ErrPermissionDenied},
		{"anything else", errors.New("boom"), ErrUnknown},
		{"nil", nil, ErrUnknown},
	}
	for _, tc := range cases {
		if got := ClassifyStartError(tc.err); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMCPToolCalledRecordsCountAndDurationWithTheContractsDimensions(t *testing.T) {
	p := newFakeProxy(t)
	r := newReporter(t, p.URL, always)

	r.MCPToolCalled("observer_status", TransportStdio, false, 20*time.Millisecond)
	r.MCPToolCalled("observer_status", TransportStdio, false, 2*time.Second)
	r.MCPToolCalled("observer_status", TransportHTTP, true, 50*time.Millisecond)
	r.MCPToolCalled("observer_status", "grpc", false, time.Second)     // not a transport the observer has
	r.MCPToolCalled("Not A Tool!", TransportStdio, false, time.Second) // would be dropped by the proxy
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	_, reqs := p.received()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	counts := map[string]int64{}
	type hist struct {
		count  uint64
		bounds []float64
		attrs  int
	}
	hists := map[string]hist{}
	sms := reqs[0].ResourceMetrics().At(0).ScopeMetrics()
	for i := 0; i < sms.Len(); i++ {
		ms := sms.At(i).Metrics()
		for j := 0; j < ms.Len(); j++ {
			m := ms.At(j)
			switch m.Name() {
			case toolCountName:
				if m.Unit() != executionUnit || !m.Sum().IsMonotonic() || m.Sum().AggregationTemporality() != pmetric.AggregationTemporalityDelta {
					t.Errorf("%s must be a monotonic delta sum in %s", toolCountName, executionUnit)
				}
				dps := m.Sum().DataPoints()
				for k := 0; k < dps.Len(); k++ {
					a := dps.At(k).Attributes()
					if a.Len() != 3 {
						t.Errorf("count point has %d attributes, want tool, transport, status", a.Len())
					}
					tool, _ := a.Get("tool")
					tr, _ := a.Get("transport")
					st, _ := a.Get("status")
					counts[tool.AsString()+"/"+tr.AsString()+"/"+st.AsString()] = dps.At(k).IntValue()
				}
			case toolDurName:
				if m.Unit() != "s" || m.Histogram().AggregationTemporality() != pmetric.AggregationTemporalityDelta {
					t.Errorf("%s must be a delta histogram in seconds", toolDurName)
				}
				dps := m.Histogram().DataPoints()
				for k := 0; k < dps.Len(); k++ {
					a := dps.At(k).Attributes()
					tool, _ := a.Get("tool")
					st, _ := a.Get("status")
					hists[tool.AsString()+"/"+st.AsString()] = hist{dps.At(k).Count(), dps.At(k).ExplicitBounds().AsRaw(), a.Len()}
				}
			}
		}
	}
	wantCounts := map[string]int64{
		"observer_status/stdio/success": 2,
		"observer_status/http/failure":  1,
	}
	if len(counts) != len(wantCounts) {
		t.Fatalf("counts = %v, want %v", counts, wantCounts)
	}
	for k, v := range wantCounts {
		if counts[k] != v {
			t.Errorf("%s = %d, want %d (all %v)", k, counts[k], v, counts)
		}
	}
	if h := hists["observer_status/success"]; h.count != 2 || h.attrs != 2 {
		t.Errorf("success histogram = %+v, want 2 observations on tool and status only", h)
	}
	if h := hists["observer_status/failure"]; h.count != 1 {
		t.Errorf("failure histogram = %+v, want 1 observation", h)
	}
	for k, h := range hists {
		if len(h.bounds) != len(durationBounds) {
			t.Fatalf("%s has bounds %v, want the contract's %v", k, h.bounds, durationBounds)
		}
		for i := range durationBounds {
			if h.bounds[i] != durationBounds[i] {
				t.Errorf("%s bound %d = %v, want %v", k, i, h.bounds[i], durationBounds[i])
			}
		}
	}
}

func TestMCPToolCalledIsSilentWhileDisabledAndOnANilReporter(t *testing.T) {
	var nilReporter *Reporter
	nilReporter.MCPToolCalled("observer_status", TransportStdio, false, time.Second) // must not panic

	p := newFakeProxy(t)
	r := newReporter(t, p.URL, func() bool { return false })
	r.MCPToolCalled("observer_status", TransportStdio, false, time.Second)
	if err := r.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, reqs := p.received(); len(reqs) != 0 {
		t.Errorf("got %d requests while disabled, want 0", len(reqs))
	}
}
