// Package usage sends the observer's Adoption & Usage telemetry to the Obstudio
// ingest proxy as OTLP/HTTP metrics.
//
// What may be sent, and in what shape, is fixed by the proxy's contract: the
// proxy silently drops anything that does not match it. Two rules matter most
// here. Counters must use delta temporality, and service.version must be a
// semantic version. A build whose version is not one (a plain "go run" reports
// "dev") would have every data point dropped, so Reporter is disabled for it.
//
// Nothing is sent unless an endpoint is configured and the user's
// telemetry.enabled setting is true. The setting is read on every record and
// again when a batch is exported, so turning it off takes effect without a
// restart and discards anything not yet sent.
package usage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os/exec"
	"os/user"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
)

const (
	// EndpointEnv is the base URL of the ingest proxy for Adoption & Usage (A&U)
	// telemetry, for example https://ingest.example.com.
	// There is no default: a build sends nothing until it is pointed somewhere.
	// The AU in the name keeps this telemetry, which is about Obstudio itself,
	// apart at a glance from the user's own OpenTelemetry settings.
	EndpointEnv = "OBSTUDIO_AU_TELEMETRY_ENDPOINT"
	// IntervalEnv overrides the A&U export interval, as a Go duration such as 10s.
	IntervalEnv = "OBSTUDIO_AU_TELEMETRY_INTERVAL"

	// DefaultInterval is the contract's export interval.
	DefaultInterval = 60 * time.Second

	serviceName = "obstudio"

	// metricsPath is where the proxy accepts metrics. The exporter does not add it
	// to a URL that has no path, so it is appended here.
	metricsPath = "/v1/metrics"

	startCountName = "obstudio.observer.start.count"
	stopCountName  = "obstudio.observer.stop.count"
	uptimeName     = "obstudio.observer.uptime"
	installName    = "obstudio.install.count"
	toolCountName  = "obstudio.mcp.tool.count"
	toolDurName    = "obstudio.mcp.tool.duration"
	attemptUnit    = "{attempt}"
	executionUnit  = "{execution}"

	// Values of the contract's closed vocabularies.
	StatusSuccess = "success"
	StatusFailure = "failure"
	StopSignal    = "signal"
	StopCrash     = "crash"

	// Values of the MCP tool transport.
	TransportStdio = "stdio"
	TransportHTTP  = "http"

	// Values of error.type on a failed start.
	ErrPortInUse        = "port_in_use"
	ErrConfigInvalid    = "config_invalid"
	ErrPermissionDenied = "permission_denied"
	ErrUnknown          = "unknown"
)

// durationBounds are the contract's histogram buckets, in seconds. The proxy
// checks them, so every client must use these.
var durationBounds = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// The proxy's own patterns for the values it checks.
var (
	semverPattern   = regexp.MustCompile(`^[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.-]{1,32})?([+][0-9A-Za-z.-]{1,32})?$`)
	resourcePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	targetPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// Config is what a Reporter needs.
type Config struct {
	// Endpoint is the proxy's base URL (scheme and host, no path). Empty
	// disables the Reporter.
	Endpoint string
	// Version is the observer's version, reported as service.version.
	Version string
	// Launcher is what started the observer (obstudio.launcher).
	Launcher string
	// Enabled reports whether the user allows usage data. It is called on every
	// record and every export. A nil Enabled means disabled.
	Enabled func() bool
	// Interval is the export interval. Zero means DefaultInterval.
	Interval time.Duration
	// Logf receives diagnostics. Nil discards them.
	Logf func(format string, args ...any)
}

// Reporter records the observer's usage signals. A nil *Reporter is valid and
// does nothing, so callers need no checks.
type Reporter struct {
	endpoint string
	provider *sdkmetric.MeterProvider
	enabled  func() bool
	starts   metric.Int64Counter
	stops    metric.Int64Counter
	installs metric.Int64Counter
	tools    metric.Int64Counter
	toolDur  metric.Float64Histogram
	started  time.Time
	now      func() time.Time // replaced by tests
}

// New returns a Reporter, or nil when usage telemetry is not configured or
// cannot work with this build (empty or malformed endpoint, non-semver
// version). The reason is logged. It does not contact the endpoint.
func New(cfg Config) (*Reporter, error) {
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return nil, nil
	}
	if err := validateEndpoint(endpoint); err != nil {
		logf("[usage] telemetry is off: %v", err)
		return nil, nil
	}
	if !semverPattern.MatchString(cfg.Version) {
		logf("[usage] telemetry is off: version %q is not a semantic version, so the proxy would drop it (build with make build)", cfg.Version)
		return nil, nil
	}
	if cfg.Enabled == nil {
		return nil, errors.New("usage: Config.Enabled is required")
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}

	exp, err := otlpmetrichttp.New(context.Background(),
		otlpmetrichttp.WithEndpointURL(strings.TrimRight(endpoint, "/")+metricsPath),
		otlpmetrichttp.WithTemporalitySelector(deltaForCountersAndHistograms),
		otlpmetrichttp.WithTimeout(10*time.Second),
	)
	if err != nil {
		return nil, fmt.Errorf("usage: create exporter: %w", err)
	}

	attrs := []attribute.KeyValue{
		attribute.String("service.name", serviceName),
		attribute.String("service.version", cfg.Version),
		attribute.String("os.type", runtime.GOOS),
		attribute.String("host.arch", runtime.GOARCH),
		attribute.String("obstudio.launcher", sanitizeLauncher(cfg.Launcher)),
	}
	if h := userHash(lookupHostID(), lookupUsername()); h != "" {
		attrs = append(attrs, attribute.String("obstudio.user_hash", h))
	} else {
		logf("[usage] user_hash omitted: host ID or user name is unavailable")
	}
	res := resource.NewSchemaless(attrs...)
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(
			&gatedExporter{Exporter: exp, enabled: cfg.Enabled},
			sdkmetric.WithInterval(interval),
		)),
	)
	meter := provider.Meter("github.com/signalfx/obstudio/observer/internal/usage")
	starts, err := meter.Int64Counter(startCountName, metric.WithUnit(attemptUnit))
	if err != nil {
		return nil, fmt.Errorf("usage: create %s: %w", startCountName, err)
	}
	stops, err := meter.Int64Counter(stopCountName, metric.WithUnit(attemptUnit))
	if err != nil {
		return nil, fmt.Errorf("usage: create %s: %w", stopCountName, err)
	}
	installs, err := meter.Int64Counter(installName, metric.WithUnit(attemptUnit))
	if err != nil {
		return nil, fmt.Errorf("usage: create %s: %w", installName, err)
	}
	tools, err := meter.Int64Counter(toolCountName, metric.WithUnit(executionUnit))
	if err != nil {
		return nil, fmt.Errorf("usage: create %s: %w", toolCountName, err)
	}
	toolDur, err := meter.Float64Histogram(toolDurName,
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(durationBounds...),
	)
	if err != nil {
		return nil, fmt.Errorf("usage: create %s: %w", toolDurName, err)
	}
	r := &Reporter{endpoint: endpoint, provider: provider, enabled: cfg.Enabled, starts: starts, stops: stops, installs: installs, tools: tools, toolDur: toolDur, started: time.Now(), now: time.Now}
	// uptime is a gauge read at each export: seconds since the Reporter was
	// created, which is at observer startup. It is skipped while the user has
	// usage data turned off.
	if _, err := meter.Float64ObservableGauge(uptimeName,
		metric.WithUnit("s"),
		metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
			if r.enabled() {
				o.Observe(r.now().Sub(r.started).Seconds())
			}
			return nil
		}),
	); err != nil {
		return nil, fmt.Errorf("usage: create %s: %w", uptimeName, err)
	}
	logf("[usage] telemetry configured: endpoint=%s interval=%s (sent only while telemetry.enabled is true)", endpoint, interval)
	return r, nil
}

// Endpoint returns the proxy base URL, or "" for a nil Reporter.
func (r *Reporter) Endpoint() string {
	if r == nil {
		return ""
	}
	return r.endpoint
}

// ObserverStarted records a successful start.
func (r *Reporter) ObserverStarted() {
	if r == nil || !r.enabled() {
		return
	}
	r.starts.Add(context.Background(), 1, metric.WithAttributes(attribute.String("status", StatusSuccess)))
}

// ObserverStartFailed records a start that failed. errorType is one of the Err*
// values; anything else is reported as ErrUnknown.
func (r *Reporter) ObserverStartFailed(errorType string) {
	if r == nil || !r.enabled() {
		return
	}
	switch errorType {
	case ErrPortInUse, ErrConfigInvalid, ErrPermissionDenied:
	default:
		errorType = ErrUnknown
	}
	r.starts.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String("status", StatusFailure),
		attribute.String("error.type", errorType),
	))
}

// ClassifyStartError maps an error from binding a listener to an error.type: a
// port already in use, a permission problem, or ErrUnknown. Configuration
// errors are not detectable from the error alone, so callers that know they
// have one pass ErrConfigInvalid to ObserverStartFailed directly.
func ClassifyStartError(err error) string {
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return ErrPortInUse
	case errors.Is(err, fs.ErrPermission):
		return ErrPermissionDenied
	default:
		return ErrUnknown
	}
}

// ObserverStopped records a stop. reason is StopSignal or StopCrash.
func (r *Reporter) ObserverStopped(reason string) {
	if r == nil || !r.enabled() {
		return
	}
	r.stops.Add(context.Background(), 1, metric.WithAttributes(attribute.String("reason", reason)))
}

// InstallAttempted records one attempt to install the integration for target (an
// agent target name such as "claude-code"). A target the proxy would not accept
// is reported as "unknown".
func (r *Reporter) InstallAttempted(target string, err error) {
	if r == nil || !r.enabled() {
		return
	}
	status := StatusSuccess
	if err != nil {
		status = StatusFailure
	}
	r.installs.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String("target", sanitizeTarget(target)),
		attribute.String("status", status),
	))
}

// MCPToolCalled records one executed MCP tool call: its name, the transport it
// arrived on (TransportStdio or TransportHTTP), whether it failed, and how long
// it took. A call the proxy would reject (an unknown transport, a tool name that
// does not fit the pattern) is not recorded, rather than sent to be dropped.
// transport is not a dimension of the duration, which the contract keeps to tool
// and status.
func (r *Reporter) MCPToolCalled(tool, transport string, failed bool, took time.Duration) {
	if r == nil || !r.enabled() {
		return
	}
	if (transport != TransportStdio && transport != TransportHTTP) || !targetPattern.MatchString(tool) {
		return
	}
	status := StatusSuccess
	if failed {
		status = StatusFailure
	}
	ctx := context.Background()
	r.tools.Add(ctx, 1, metric.WithAttributes(
		attribute.String("tool", tool),
		attribute.String("transport", transport),
		attribute.String("status", status),
	))
	r.toolDur.Record(ctx, took.Seconds(), metric.WithAttributes(
		attribute.String("tool", tool),
		attribute.String("status", status),
	))
}

// Shutdown exports what is pending and stops the Reporter. Call it on a clean
// shutdown, after the last record, so the final deltas are not lost.
func (r *Reporter) Shutdown(ctx context.Context) error {
	if r == nil {
		return nil
	}
	return r.provider.Shutdown(ctx)
}

func validateEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL: %w", EndpointEnv, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be an http or https URL with a host", EndpointEnv)
	}
	if p := strings.Trim(u.Path, "/"); p != "" {
		return fmt.Errorf("%s must be a base URL without a path (the exporter adds /v1/metrics)", EndpointEnv)
	}
	return nil
}

// Lookups for the two inputs of user_hash. Variables so tests can replace them.
var (
	lookupHostID   = detectHostID
	lookupUsername = currentUsername
)

// detectHostID returns the OpenTelemetry host.id for this machine, or "" if it
// cannot be determined.
func detectHostID() string {
	res, _ := resource.New(context.Background(), resource.WithHostID())
	if res == nil {
		return ""
	}
	if v, ok := res.Set().Value(attribute.Key("host.id")); ok {
		return v.AsString()
	}
	return ""
}

// currentUsername returns the effective user's name, or "" if it cannot be
// determined (for example a container UID with no passwd entry).
func currentUsername() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Username)
}

// userHash identifies one machine-and-user pair: the first 16 hex characters
// (64 bits) of SHA-256("<host.id>:<user name>"). It is "" when either input is
// missing, so an unknown user is omitted rather than hashed as an empty string.
func userHash(hostID, username string) string {
	if hostID == "" || username == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(hostID + ":" + username))
	return hex.EncodeToString(sum[:8])
}

// sanitizeLauncher returns launcher if the proxy would accept it, else
// "unknown", because a resource value that does not match drops every data
// point.
func sanitizeLauncher(launcher string) string {
	l := strings.ToLower(strings.TrimSpace(launcher))
	if resourcePattern.MatchString(l) {
		return l
	}
	return "unknown"
}

// sanitizeTarget returns target if the proxy would accept it as a dimension
// value, else "unknown".
func sanitizeTarget(target string) string {
	if targetPattern.MatchString(target) {
		return target
	}
	return "unknown"
}

// deltaForCountersAndHistograms is the contract's temporality: delta for
// counters and histograms. Everything else (a gauge has none) stays cumulative.
func deltaForCountersAndHistograms(k sdkmetric.InstrumentKind) metricdata.Temporality {
	switch k {
	case sdkmetric.InstrumentKindCounter, sdkmetric.InstrumentKindHistogram:
		return metricdata.DeltaTemporality
	default:
		return metricdata.CumulativeTemporality
	}
}

// gatedExporter drops a batch when the user has turned usage data off since it
// was recorded.
type gatedExporter struct {
	sdkmetric.Exporter
	enabled func() bool
}

func (g *gatedExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	if !g.enabled() {
		return nil
	}
	return g.Exporter.Export(ctx, rm)
}

// scpRemote matches the scp-like git remote form, user@host:path.
var scpRemote = regexp.MustCompile(`^(?:[^@/\s]+@)?([^:/\s]+):(.+)$`)

// RepoHash identifies the git repository containing dir: the first 16 hex
// characters of SHA-256 of its normalized origin remote URL, so everyone who
// works on the same repository gets the same value. It is "" when dir is not
// in a git repository, the repository has no origin remote, or the remote is
// not a host-and-path URL (a local path is specific to one machine). Callers
// put it only on signals that are about a repository.
func RepoHash(dir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "config", "--get", "remote.origin.url").Output()
	if err != nil {
		return ""
	}
	n := normalizeRemote(string(out))
	if n == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(n))
	return hex.EncodeToString(sum[:8])
}

// normalizeRemote reduces a git remote URL to "host/path" in lower case,
// without scheme, credentials, port or a ".git" suffix, so the https, ssh and
// scp-like forms of one repository compare equal. It returns "" for anything
// that is not a host-and-path remote.
func normalizeRemote(raw string) string {
	raw = strings.TrimSpace(raw)
	var host, path string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "file" {
			return ""
		}
		host, path = u.Hostname(), u.Path
	} else if m := scpRemote.FindStringSubmatch(raw); m != nil {
		host, path = m[1], m[2]
	} else {
		return ""
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	path = strings.Trim(path, "/")
	if host == "" || path == "" {
		return ""
	}
	return strings.ToLower(host + "/" + path)
}
