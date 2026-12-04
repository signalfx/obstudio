// Package api implements the REST API handler for telemetry queries.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/signalfx/obstudio/observer/internal/audit"
	"github.com/signalfx/obstudio/observer/internal/configstatus"
	"github.com/signalfx/obstudio/observer/internal/dashboards"
	"github.com/signalfx/obstudio/observer/internal/freeaccount"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/otlp"
	"github.com/signalfx/obstudio/observer/internal/store"
	"github.com/signalfx/obstudio/observer/internal/validator"
)

type ServerInfo struct {
	APIVersion string                  `json:"apiVersion"`
	Kind       string                  `json:"kind"`
	Mode       string                  `json:"mode"`
	Owner      string                  `json:"owner"`
	StartedAt  time.Time               `json:"startedAt"`
	Version    string                  `json:"version"`
	Exporters  map[string]ExporterInfo `json:"exporters,omitempty"`
	// ConfigManager reports whether the config Manager was built at startup,
	// so the config routes exist. The client shows the Config tab only when it
	// is true.
	ConfigManager bool `json:"configManager"`
}

// ExporterInfo describes optional non-secret outbound exporter state.
type ExporterInfo struct {
	Enabled  bool   `json:"enabled"`
	Endpoint string `json:"endpoint,omitempty"`
}

type healthResponse struct {
	ServerInfo
	Endpoints map[string]string `json:"endpoints"`
}

// EndpointConfig overrides externally advertised endpoints without adding
// credentials to health discovery.
type EndpointConfig struct {
	MCPURL string
}

// Register adds the REST API routes to the given mux.
// It registers handlers for querying traces, metrics, logs, and stats.
func Register(mux *http.ServeMux, s *store.Store, params ...any) {
	validationStore := validator.NewStore()
	var runner validator.Runner
	var dashboardsConfig dashboards.Config
	var auditConfig audit.Config
	var metricsController *otlp.SplunkMetricsExportController
	var tracesController *otlp.SplunkTracesExportController
	var splunkExportRefresher SplunkExportConfigurationRefresher
	var freeAccountSubmitter freeaccount.Submitter
	var endpointConfig EndpointConfig
	var logsSettings SplunkLogsSettings
	var saveConnection SplunkCloudSettingsSaver
	var savePreferences SplunkCloudPreferencesSaver
	var storageManaged SplunkCloudStorageManaged
	var cleanupPending SplunkCloudCleanupPending
	var userConfig UserConfig
	var configStatus *configstatus.Builder
	var rulesWorkspace *organizationrules.Workspace
	info := ServerInfo{
		Kind:       "obstudio",
		APIVersion: "v1",
		Version:    "dev",
		Owner:      "unknown",
		Mode:       "standalone",
		StartedAt:  time.Now().UTC(),
	}
	for _, param := range params {
		switch value := param.(type) {
		case UserConfig:
			if value != nil {
				userConfig = value
			}
		case *configstatus.Builder:
			if value != nil {
				configStatus = value
			}
		case *validator.Store:
			if value != nil {
				validationStore = value
			}
		case validator.Runner:
			if value != nil {
				runner = value
			}
		case ServerInfo:
			info = value
		case dashboards.Config:
			dashboardsConfig = value
		case *dashboards.Config:
			if value != nil {
				dashboardsConfig = *value
			}
		case audit.Config:
			auditConfig = value
		case *audit.Config:
			if value != nil {
				auditConfig = *value
			}
		case *otlp.SplunkMetricsExportController:
			metricsController = value
		case *otlp.SplunkTracesExportController:
			tracesController = value
		case SplunkExportConfigurationRefresher:
			splunkExportRefresher = value
		case freeaccount.Submitter:
			if value != nil {
				freeAccountSubmitter = value
			}
		case EndpointConfig:
			endpointConfig = value
		case *organizationrules.Workspace:
			rulesWorkspace = value
		case SplunkLogsSettings:
			logsSettings = value
		case SplunkCloudCleanupPending:
			cleanupPending = value
		case SplunkCloudStorageManaged:
			storageManaged = value
		case SplunkCloudPreferencesSaver:
			savePreferences = value
		case SplunkCloudSettingsSaver:
			saveConnection = value
		}
	}
	validationService := validator.NewService(validationStore, runner)
	var splunkExport *splunkExportService
	if metricsController != nil && tracesController != nil {
		splunkExport = newSplunkExportService(metricsController, tracesController, splunkExportRefresher)
		splunkExport.logs = logsSettings
		splunkExport.saveConnection = saveConnection
		splunkExport.savePreferences = savePreferences
		splunkExport.storageManaged = storageManaged
		splunkExport.cleanupPending = cleanupPending
		splunkExport.register(mux)
	}
	registerSplunkLogs(mux, s, logsSettings)
	workspace := newWorkspaceResolvers(s, dashboardsConfig, auditConfig)
	workspace.register(mux)
	if rulesWorkspace == nil {
		rulesWorkspace = organizationrules.NewWorkspace(auditConfig.WorkspaceRoot)
	}
	registerOrganizationRules(mux, rulesWorkspace)
	mux.HandleFunc("OPTIONS /api/", corsPreflightHandler())
	mux.HandleFunc("GET /api/health", queryHealth(s, info, endpointConfig))
	mux.HandleFunc("GET /api/query/traces", queryTraces(s))
	mux.HandleFunc("GET /api/query/traces/filter-values", queryTraceFilterValues(s))
	mux.HandleFunc("GET /api/query/traces/{traceId}", queryTraceDetail(s))
	mux.HandleFunc("GET /api/query/metrics", queryMetrics(s))
	mux.HandleFunc("GET /api/query/metrics/filter-values", queryMetricFilterValues(s))
	mux.HandleFunc("GET /api/query/logs", queryLogs(s))
	mux.HandleFunc("GET /api/query/logs/filter-values", queryLogFilterValues(s))
	mux.HandleFunc("GET /api/query/stats", queryStats(s))
	mux.HandleFunc("GET /api/query/stats/services", queryServiceStats(s))
	mux.HandleFunc("GET /api/dashboards/preview", workspace.scoped(queryDashboardPreview(workspace.dashboardsFor)))
	mux.HandleFunc("GET /api/audit/score", workspace.scoped(queryAuditScore(workspace.auditFor)))
	mux.HandleFunc("GET /api/artifacts", workspace.scoped(queryArtifacts(workspace.auditFor)))
	// The report links to its siblings relatively, so they must resolve under
	// the same path prefix or those links 404. A query parameter would not
	// survive those links, so one workspace's report lives under its own path.
	for _, prefix := range []string{"/api/audit/", WorkspaceScopedPrefix + "/audit/"} {
		mux.HandleFunc("GET "+prefix+"report", workspace.scoped(queryAuditReport(workspace.auditFor)))
		for name := range audit.ReportArtifacts {
			mux.HandleFunc("GET "+prefix+name, workspace.scoped(queryAuditArtifact(workspace.auditFor, name)))
		}
	}
	mux.HandleFunc("GET /api/query/validation/summary", queryValidationStatus(validationService))
	mux.HandleFunc("GET /api/query/validation/status", queryValidationStatus(validationService))
	mux.HandleFunc("GET /api/query/validation/latest", queryValidationLatest(validationService))
	mux.HandleFunc("POST /api/validation/run", localMutation(runValidation(validationService)))
	mux.HandleFunc("POST /api/validation/refresh", localMutation(refreshValidation(validationService)))
	mux.HandleFunc("POST /api/validation/analyze", localMutation(analyzeValidation(validationService)))
	mux.HandleFunc("GET /api/query/validation/findings", queryValidationFindings(validationService))
	mux.HandleFunc("DELETE /api/data", localMutation(clearData(s, validationStore)))
	if freeAccountSubmitter != nil {
		newFreeAccountAPI(freeAccountSubmitter).register(mux)
	}
	if userConfig != nil {
		registerUserConfigRoutes(mux, userConfig)
	}
	if configStatus != nil {
		registerConfigStatusRoute(mux, configStatus)
	}
	registerSISCIMDLoginRoutes(mux)
	registerO11yOAuthRoutes(mux)
	var o11yTokenApplier o11yOAuthTokenApplier
	if splunkExport != nil {
		o11yTokenApplier = splunkExport
	}
	registerO11yOAuthLoginRoutes(mux, o11yTokenApplier)
}

func queryTraces(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.QueryTraceSummariesFiltered(traceSummaryFilterFromRequest(r)))
	}
}

func queryTraceDetail(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		traceID := r.PathValue("traceId")
		detail := s.Trace(traceID, queryInt(r, "eventLimit", 12))
		if detail == nil {
			http.Error(w, "trace not found", http.StatusNotFound)
			return
		}
		writeJSON(w, detail)
	}
}

func queryMetrics(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.QueryMetricGroupsFiltered(metricGroupFilterFromRequest(r)))
	}
}

func queryDashboardPreview(resolver func(*http.Request) *dashboards.Resolver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, resolver(r).Build())
	}
}

// queryAuditScore returns the scored audit. Like queryAuditReport it carries
// content derived from the developer's working tree — finding text and file
// paths — so it omits the wildcard CORS header the telemetry routes use.
func queryAuditScore(resolver func(*http.Request) *audit.Resolver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeSameOriginJSON(w, resolver(r).Build())
	}
}

type artifactsResponse struct {
	Artifacts []audit.ArtifactFile `json:"artifacts"`
}

// queryArtifacts returns the latest skill artifacts for the Explorer's
// Instrumentation tab. They come from the developer's working tree, so like the
// audit score they are same-origin only.
func queryArtifacts(resolver func(*http.Request) *audit.Resolver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeSameOriginJSON(w, artifactsResponse{Artifacts: resolver(r).ReadSkillArtifacts()})
	}
}

// writeSameOriginJSON is writeJSON without Access-Control-Allow-Origin, for
// responses that must not be readable cross-origin.
func writeSameOriginJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[api] writeSameOriginJSON: %v", err)
	}
}

func localMutation(next http.HandlerFunc) http.HandlerFunc {
	return requireLocalObserverRequest(next, func(w http.ResponseWriter, status int, message string) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
			log.Printf("[api] localMutation: %v", err)
		}
	})
}

// auditReportCSP locks down the workspace-controlled report served on the
// Splunk Observability Studio's own origin. It extends the policy the $otel-audit report server
// applies with a sandbox, because that server is an isolated origin and this
// one also hosts the local APIs.
// The sandbox directive is the important part: it puts the document in an
// opaque origin, so its inline script cannot read same-origin API responses,
// storage, or cookies belonging to Splunk Observability Studio, and cannot navigate the top
// level. allow-scripts keeps the report interactive without granting it the
// Splunk Observability Studio's origin, which a policy built only from default-src would.
const auditReportCSP = "sandbox allow-scripts; default-src 'none'; style-src 'unsafe-inline'; " +
	"script-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'"

// queryAuditArtifact serves one allowlisted file the report links to, so the
// generated report's own relative links ("Canonical audit data (JSON)", the
// audit/instrumentation cross-links) resolve instead of 404ing.
func queryAuditArtifact(resolver func(*http.Request) *audit.Resolver, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, contentType, err := resolver(r).ReadArtifact(name)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, audit.ErrNoReport) {
				status = http.StatusNotFound
				err = fmt.Errorf("no %s found. Run $otel-audit to generate it", name)
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(status)
			fmt.Fprintln(w, err.Error())

			return
		}

		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		// HTML siblings are workspace-controlled markup on this origin and get
		// the same lockdown as the primary report.
		if strings.HasSuffix(name, ".html") {
			w.Header().Set("Content-Security-Policy", auditReportCSP)
		}
		if _, err := w.Write(raw); err != nil {
			log.Printf("[api] queryAuditArtifact %s: %v", name, err)
		}
	}
}

// queryAuditReport serves the human-readable report the $otel-audit skill
// generates next to the JSON it scores. It is the skill's own artifact, served
// as-is; nosniff keeps the content type from being guessed.
//
// Unlike the telemetry routes, this returns a file from the developer's working
// tree, so it deliberately omits the wildcard CORS header: only the Splunk Observability Studio UI
// itself, which is same-origin, needs to read it.
func queryAuditReport(getResolver func(*http.Request) *audit.Resolver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		resolver := getResolver(r)
		raw, err := resolver.ReadHTML()
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, audit.ErrNoReport) {
				status = http.StatusNotFound
				err = fmt.Errorf("no instrumentation report found at %s. Run $otel-audit to generate it", resolver.HTMLSource())
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(status)
			fmt.Fprintln(w, err.Error())

			return
		}

		// The report is workspace-controlled markup served on Splunk Observability Studio's own
		// origin, so it is locked down the same way the skill's own report server
		// locks it down: inline style and script still work, but default-src
		// 'none' denies network access, so a tampered report cannot call the
		// local APIs or exfiltrate anything.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", auditReportCSP)
		if _, err := w.Write(raw); err != nil {
			log.Printf("[api] queryAuditReport: %v", err)
		}
	}
}

func queryTraceFilterValues(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		field, prefix, limit := filterValueRequest(r)
		writeJSON(w, s.QueryTraceSummaryFieldValues(field, prefix, traceSummaryFilterFromRequest(r), limit))
	}
}

func queryMetricFilterValues(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		field, prefix, limit := filterValueRequest(r)
		writeJSON(w, s.QueryMetricGroupFieldValues(field, prefix, metricGroupFilterFromRequest(r), limit))
	}
}

func queryLogFilterValues(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		field, prefix, limit := filterValueRequest(r)
		writeJSON(w, s.QueryLogRecordFieldValues(field, prefix, logRecordFilterFromRequest(r), limit))
	}
}

func queryLogs(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.QueryLogRecordsFiltered(logRecordFilterFromRequest(r)))
	}
}

func queryStats(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.Stats())
	}
}

func queryServiceStats(s *store.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.ServiceStatsAll())
	}
}

func queryValidationStatus(service *validator.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, service.Summary())
	}
}

func queryHealth(s *store.Store, info ServerInfo, endpointConfig EndpointConfig) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		var endpoints store.Endpoints
		if s != nil {
			endpoints = s.Endpoints()
		}

		mcpEndpoint := ""
		if endpoints.REST != "" {
			mcpEndpoint = endpoints.REST + "/mcp"
		}

		response := healthResponse{
			ServerInfo: info,
			Endpoints: map[string]string{
				"mcp":      mcpEndpoint,
				"otlpGrpc": endpoints.OTLPgRPC,
				"otlpHttp": endpoints.OTLPHTTP,
				"rest":     endpoints.REST,
			},
		}
		publicMCPURL := strings.TrimSpace(endpointConfig.MCPURL)
		if publicMCPURL == "" {
			publicMCPURL = mcpEndpoint
		}
		if publicMCPURL != "" {
			response.Endpoints["mcp"] = publicMCPURL
		}
		writeJSON(w, response)
	}
}

func queryValidationFindings(service *validator.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		findings, err := service.Findings(validationQueryFromRequest(r), r.URL.Query().Get("runId"))
		if err != nil {
			statusCode, payload := validationHTTPErrorPayload(err, http.MethodPost, "/api/validation/analyze")
			w.WriteHeader(statusCode)
			writeJSON(w, payload)
			return
		}
		writeJSON(w, findings)
	}
}

func queryValidationLatest(service *validator.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		snapshot, err := service.Latest(validationQueryFromRequest(r))
		if err != nil {
			statusCode, payload := validationHTTPErrorPayload(err, http.MethodPost, "/api/validation/analyze")
			w.WriteHeader(statusCode)
			writeJSON(w, payload)
			return
		}
		writeJSON(w, snapshot)
	}
}

func analyzeValidation(service *validator.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		args := decodeJSONBodyMap(r)
		query := validationQueryFromMap(args)
		timeout := durationArgSeconds(args, "timeoutSeconds", 90*time.Second, 5*time.Second, 5*time.Minute)
		freshness := freshnessArg(args, "freshness", validator.FreshnessAuto)

		analysis, err := service.Analyze(r.Context(), query, freshness, timeout)
		if err != nil {
			nextMethod := http.MethodPost
			nextPath := "/api/validation/analyze"
			if freshness == validator.FreshnessLatestOK {
				nextPath = "/api/validation/refresh"
			}
			statusCode, payload := validationHTTPErrorPayload(err, nextMethod, nextPath)
			w.WriteHeader(statusCode)
			writeSameOriginJSON(w, payload)
			return
		}
		writeSameOriginJSON(w, analysis)
	}
}

func refreshValidation(service *validator.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		args := decodeJSONBodyMap(r)
		query := validationQueryFromMap(args)
		timeout := durationArgSeconds(args, "timeoutSeconds", 90*time.Second, 5*time.Second, 5*time.Minute)
		analysis, err := service.Refresh(r.Context(), query, timeout)
		if err != nil {
			statusCode, payload := validationHTTPErrorPayload(err, http.MethodGet, "/api/query/validation/status")
			w.WriteHeader(statusCode)
			writeSameOriginJSON(w, payload)
			return
		}
		writeSameOriginJSON(w, analysis)
	}
}

func runValidation(service *validator.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		summary, err := service.Run(r.Context())
		if err != nil {
			statusCode, payload := validationHTTPErrorPayload(err, http.MethodGet, "/api/query/validation/status")
			w.WriteHeader(statusCode)
			writeSameOriginJSON(w, payload)
			return
		}
		writeSameOriginJSON(w, summary)
	}
}

func clearData(s *store.Store, v *validator.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.Clear()
		v.Clear()
		writeSameOriginJSON(w, map[string]string{"status": "cleared"})
	}
}

func corsPreflightHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		requestedMethod := strings.ToUpper(strings.TrimSpace(r.Header.Get("Access-Control-Request-Method")))
		if strings.HasPrefix(r.URL.Path, "/api/splunk/") || isMutationMethod(requestedMethod) {
			http.Error(w, "cross-origin access is not allowed", http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		w.WriteHeader(http.StatusNoContent)
	}
}

func isMutationMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func validationQueryFromRequest(r *http.Request) validator.Query {
	return validator.Query{
		ServiceName: r.URL.Query().Get("serviceName"),
		SignalType:  r.URL.Query().Get("signalType"),
		Severity:    r.URL.Query().Get("severity"),
		RuleID:      r.URL.Query().Get("ruleId"),
		TraceID:     r.URL.Query().Get("traceId"),
		SpanID:      r.URL.Query().Get("spanId"),
		MetricName:  r.URL.Query().Get("metricName"),
		LogBody:     r.URL.Query().Get("logBody"),
		Limit:       queryInt(r, "limit", 0),
	}
}

func traceSummaryFilterFromRequest(r *http.Request) store.TraceSummaryFilter {
	q := r.URL.Query()
	filter := store.TraceSummaryFilter{
		Query:               q.Get("query"),
		TraceID:             queryEqString(q, "traceId", "traceId"),
		ExcludeTraceID:      queryNeqString(q, "traceId"),
		RootSpanName:        queryEqString(q, "rootSpanName", "rootSpanName"),
		ExcludeRootSpanName: queryNeqString(q, "rootSpanName"),
		ServiceName:         queryEqString(q, "serviceName", "serviceName"),
		ExcludeServiceName:  queryNeqString(q, "serviceName"),
		// Any span's service, so a repo whose service never starts a trace
		// still finds the traces it takes part in.
		SpanServiceName:        queryEqString(q, "spanServiceName"),
		ExcludeSpanServiceName: queryNeqString(q, "spanServiceName"),
		Status:                 queryEqString(q, "status", "status"),
		ExcludeStatus:          queryNeqString(q, "status"),
		Limit:                  queryInt(r, "limit", 100),
		SpanPreviewCap:         8,
	}
	if n, ok := queryOptionalIntValues(q.Get("filter[spanCount][eq]"), q.Get("filter[spanCount]"), q.Get("spanCount")); ok {
		filter.SpanCount = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[spanCount][gt]")); ok {
		filter.SpanCountGT = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[spanCount][lt]")); ok {
		filter.SpanCountLT = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[spanCount][gte]"), q.Get("minSpanCount")); ok {
		filter.MinSpanCount = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[spanCount][lte]"), q.Get("maxSpanCount")); ok {
		filter.MaxSpanCount = &n
	}
	if n, ok := queryOptionalFloatValues(q.Get("filter[durationMs][eq]"), q.Get("filter[durationMs]"), q.Get("durationMs")); ok {
		filter.DurationMs = &n
	}
	if n, ok := queryOptionalFloatValues(q.Get("range[durationMs][gt]")); ok {
		filter.DurationMsGT = &n
	}
	if n, ok := queryOptionalFloatValues(q.Get("range[durationMs][lt]")); ok {
		filter.DurationMsLT = &n
	}
	if n, ok := queryOptionalFloatValues(q.Get("range[durationMs][gte]"), q.Get("minDurationMs")); ok {
		filter.MinDurationMs = &n
	}
	if n, ok := queryOptionalFloatValues(q.Get("range[durationMs][lte]"), q.Get("maxDurationMs")); ok {
		filter.MaxDurationMs = &n
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[from]")); ok {
		filter.TimeFrom = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[to]")); ok {
		filter.TimeTo = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[after]")); ok {
		filter.TimeAfter = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[before]")); ok {
		filter.TimeBefore = &ts
	}
	return filter
}

func metricGroupFilterFromRequest(r *http.Request) store.MetricGroupFilter {
	q := r.URL.Query()
	filter := store.MetricGroupFilter{
		Query:             q.Get("query"),
		MetricName:        queryEqString(q, "metricName", "metricName"),
		ExcludeMetricName: queryNeqString(q, "metricName"),
		DescriptionContains: firstNonEmpty(
			q.Get("filter[descriptionContains][eq]"),
			q.Get("filter[descriptionContains]"),
			q.Get("description"),
		),
		ExcludeDescriptionContains: q.Get("filter[descriptionContains][neq]"),
		Unit:                       queryEqString(q, "unit", "unit"),
		ExcludeUnit:                queryNeqString(q, "unit"),
		Type:                       queryEqString(q, "type", "type"),
		ExcludeType:                queryNeqString(q, "type"),
		ServiceName:                queryEqString(q, "serviceName", "serviceName"),
		ExcludeServiceName:         queryNeqString(q, "serviceName"),
		ScopeName:                  queryEqString(q, "scopeName", "scopeName"),
		ExcludeScopeName:           queryNeqString(q, "scopeName"),
		Limit:                      queryInt(r, "limit", 100),
	}
	if n, ok := queryOptionalIntValues(q.Get("filter[dataPointCount][eq]"), q.Get("filter[dataPointCount]"), q.Get("dataPointCount")); ok {
		filter.DataPointCount = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[dataPointCount][gt]")); ok {
		filter.DataPointCountGT = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[dataPointCount][lt]")); ok {
		filter.DataPointCountLT = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[dataPointCount][gte]"), q.Get("minDataPointCount")); ok {
		filter.MinDataPointCount = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[dataPointCount][lte]"), q.Get("maxDataPointCount")); ok {
		filter.MaxDataPointCount = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("filter[seriesCount][eq]"), q.Get("filter[seriesCount]"), q.Get("seriesCount")); ok {
		filter.SeriesCount = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[seriesCount][gt]")); ok {
		filter.SeriesCountGT = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[seriesCount][lt]")); ok {
		filter.SeriesCountLT = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[seriesCount][gte]"), q.Get("minSeriesCount")); ok {
		filter.MinSeriesCount = &n
	}
	if n, ok := queryOptionalIntValues(q.Get("range[seriesCount][lte]"), q.Get("maxSeriesCount")); ok {
		filter.MaxSeriesCount = &n
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[from]")); ok {
		filter.TimeFrom = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[to]")); ok {
		filter.TimeTo = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[after]")); ok {
		filter.TimeAfter = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[before]")); ok {
		filter.TimeBefore = &ts
	}
	return filter
}

func logRecordFilterFromRequest(r *http.Request) store.LogRecordFilter {
	q := r.URL.Query()
	filter := store.LogRecordFilter{
		ServiceName:            queryEqString(q, "serviceName", "serviceName"),
		ExcludeServiceName:     queryNeqString(q, "serviceName"),
		SeverityDisplay:        queryEqString(q, "severityDisplay", "severityDisplay"),
		ExcludeSeverityDisplay: queryNeqString(q, "severityDisplay"),
		SeverityText:           queryEqString(q, "severityText", "severityText"),
		ExcludeSeverityText:    queryNeqString(q, "severityText"),
		MessageContains:        firstNonEmpty(q.Get("filter[messageContains][eq]"), q.Get("filter[messageContains]")),
		ExcludeMessageContains: q.Get("filter[messageContains][neq]"),
		BodyContains:           firstNonEmpty(q.Get("filter[bodyContains][eq]"), q.Get("filter[bodyContains]"), q.Get("body")),
		ExcludeBodyContains:    q.Get("filter[bodyContains][neq]"),
		TraceID:                queryEqString(q, "traceId", "traceId"),
		ExcludeTraceID:         queryNeqString(q, "traceId"),
		SpanID:                 queryEqString(q, "spanId", "spanId"),
		ExcludeSpanID:          queryNeqString(q, "spanId"),
		ScopeName:              queryEqString(q, "scopeName", "scopeName"),
		ExcludeScopeName:       queryNeqString(q, "scopeName"),
		Query:                  q.Get("query"),
		Limit:                  queryInt(r, "limit", 100),
	}
	if n, ok := queryOptionalIntValues(q.Get("filter[severityNumber][eq]"), q.Get("filter[severityNumber]")); ok {
		severity := int32(n)
		filter.SeverityNumber = &severity
	}
	if n, ok := queryOptionalIntValues(q.Get("filter[severityNumber][neq]")); ok {
		severity := int32(n)
		filter.ExcludeSeverityNumber = &severity
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[from]")); ok {
		filter.TimeFrom = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[to]")); ok {
		filter.TimeTo = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[after]")); ok {
		filter.TimeAfter = &ts
	}
	if ts, ok := queryOptionalTimeValues(q.Get("time[before]")); ok {
		filter.TimeBefore = &ts
	}
	return filter
}

func validationQueryFromMap(args map[string]any) validator.Query {
	return validator.Query{
		ServiceName: stringArg(args, "serviceName"),
		SignalType:  stringArg(args, "signalType"),
		Severity:    stringArg(args, "severity"),
		RuleID:      stringArg(args, "ruleId"),
		TraceID:     stringArg(args, "traceId"),
		SpanID:      stringArg(args, "spanId"),
		MetricName:  stringArg(args, "metricName"),
		LogBody:     stringArg(args, "logBody"),
		Limit:       intArg(args, "limit", 50),
	}
}

func validationHTTPErrorPayload(err error, nextMethod, nextPath string) (int, map[string]any) {
	var serviceErr *validator.ServiceError
	if !errors.As(err, &serviceErr) {
		return http.StatusConflict, map[string]any{
			"error":      err.Error(),
			"nextAction": map[string]string{"method": nextMethod, "path": nextPath},
		}
	}

	payload := map[string]any{
		"error":      serviceErr.Error(),
		"summary":    serviceErr.Summary,
		"nextAction": map[string]string{"method": nextMethod, "path": nextPath},
	}
	if serviceErr.RequestedRunID != "" {
		payload["requestedRunId"] = serviceErr.RequestedRunID
	}
	if serviceErr.AvailableResultID != "" {
		payload["availableResultId"] = serviceErr.AvailableResultID
	}

	switch serviceErr.Kind {
	case validator.ErrRunnerUnavailable:
		return http.StatusServiceUnavailable, payload
	case validator.ErrRunStillRunning:
		payload["nextAction"] = map[string]string{"method": http.MethodGet, "path": "/api/query/validation/status"}
		return http.StatusConflict, payload
	case validator.ErrRunTimeout, validator.ErrRunFailed, validator.ErrNoAnalysis, validator.ErrNoRetainedResult, validator.ErrRunNotRetained:
		return http.StatusConflict, payload
	default:
		return http.StatusConflict, payload
	}
}

func decodeJSONBodyMap(r *http.Request) map[string]any {
	if r.Body == nil {
		return map[string]any{}
	}
	defer r.Body.Close()
	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return map[string]any{}
	}
	return payload
}

func stringArg(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func intArg(m map[string]any, key string, def int) int {
	switch v := m[key].(type) {
	case float64:
		n := int(v)
		if n < 0 {
			return def
		}
		if n > maxLimit {
			return maxLimit
		}
		return n
	case int:
		if v < 0 {
			return def
		}
		if v > maxLimit {
			return maxLimit
		}
		return v
	default:
		return def
	}
}

func durationArgSeconds(m map[string]any, key string, def, min, max time.Duration) time.Duration {
	seconds := intArg(m, key, int(def/time.Second))
	duration := time.Duration(seconds) * time.Second
	if duration < min {
		return min
	}
	if duration > max {
		return max
	}
	return duration
}

func freshnessArg(m map[string]any, key string, def validator.FreshnessMode) validator.FreshnessMode {
	switch value := stringArg(m, key); value {
	case string(validator.FreshnessAuto):
		return validator.FreshnessAuto
	case string(validator.FreshnessFreshRequired):
		return validator.FreshnessFreshRequired
	case string(validator.FreshnessLatestOK):
		return validator.FreshnessLatestOK
	default:
		return def
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("[api] writeJSON: %v", err)
	}
}

const maxLimit = 10_000

func queryInt(r *http.Request, key string, def int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return def
	}
	if n > maxLimit {
		return maxLimit
	}
	return n
}

func queryOptionalInt(r *http.Request, key string) (int, bool) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, false
	}
	if n > maxLimit {
		return maxLimit, true
	}
	return n, true
}

func queryOptionalFloat(r *http.Request, key string) (float64, bool) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return 0, false
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func queryOptionalIntValues(values ...string) (int, bool) {
	for _, value := range values {
		if value == "" {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return 0, false
		}
		if n > maxLimit {
			return maxLimit, true
		}
		return n, true
	}
	return 0, false
}

func queryOptionalFloatValues(values ...string) (float64, bool) {
	for _, value := range values {
		if value == "" {
			continue
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

func queryOptionalTimeValues(values ...string) (time.Time, bool) {
	for _, value := range values {
		if value == "" {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return time.Time{}, false
		}
		return ts, true
	}
	return time.Time{}, false
}

func queryEqString(q map[string][]string, key string, legacyKeys ...string) string {
	values := []string{
		firstQueryValue(q, "filter["+key+"][eq]"),
		firstQueryValue(q, "filter["+key+"]"),
	}
	for _, legacyKey := range legacyKeys {
		values = append(values, firstQueryValue(q, legacyKey))
	}
	return firstNonEmpty(values...)
}

func queryNeqString(q map[string][]string, key string) string {
	return firstQueryValue(q, "filter["+key+"][neq]")
}

func filterValueRequest(r *http.Request) (field, prefix string, limit int) {
	q := r.URL.Query()
	return q.Get("field"), q.Get("prefix"), queryInt(r, "limit", 20)
}

func firstQueryValue(q map[string][]string, key string) string {
	if values, ok := q[key]; ok && len(values) > 0 {
		return values[0]
	}
	return ""
}
