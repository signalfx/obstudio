import type {
  LogRecord,
  MetricGroup,
  O11yOAuthLoginStartResult,
  O11yOAuthRegistrationResult,
  O11yOAuthSessionStatus,
  SISCIMDLoginStartResult,
  SISCIMDRegistrationResult,
  SISCIMDSessionStatus,
  SplunkExportStatus,
  SplunkLogsStatus,
  TraceDetail,
  TraceSummary,
} from "./types";
import type { PreviewResponse } from "../dashboards/types";
import { observerFetch } from "../host/transport";

const BASE = "";
type QueryScalar = string | number;

async function fetchJSON<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await observerFetch(`${BASE}${path}`, init);
  if (!response.ok) {
    throw new Error(`${response.status} ${response.statusText}`);
  }
  return response.json() as Promise<T>;
}

function normalizeArrayResponse<T>(value: T[] | null): T[] {
  return Array.isArray(value) ? value : [];
}

export interface RangeQueryValue {
  gt?: QueryScalar;
  gte?: QueryScalar;
  lt?: QueryScalar;
  lte?: QueryScalar;
}

export interface TimeQuery {
  after?: string;
  before?: string;
  from?: string;
  to?: string;
}

interface StructuredQuery {
  filters?: Record<string, QueryScalar | undefined>;
  notFilters?: Record<string, QueryScalar | undefined>;
  ranges?: Record<string, RangeQueryValue | undefined>;
  time?: TimeQuery;
  limit?: number;
  query?: string;
}

export interface MetricsQuery extends StructuredQuery {}

export interface TracesQuery extends StructuredQuery {}

export interface LogsQuery extends StructuredQuery {}

function buildSearchParams(query: StructuredQuery): URLSearchParams {
  const search = new URLSearchParams();
  if (query.query) {
    search.set("query", query.query);
  }
  if (query.limit !== undefined) {
    search.set("limit", String(query.limit));
  }
  for (const [key, value] of Object.entries(query.filters ?? {})) {
    if (value === undefined || value === "") continue;
    search.set(`filter[${key}][eq]`, String(value));
  }
  for (const [key, value] of Object.entries(query.notFilters ?? {})) {
    if (value === undefined || value === "") continue;
    search.set(`filter[${key}][neq]`, String(value));
  }
  for (const [key, value] of Object.entries(query.ranges ?? {})) {
    if (!value) continue;
    if (value.gt !== undefined && value.gt !== "") {
      search.set(`range[${key}][gt]`, String(value.gt));
    }
    if (value.gte !== undefined && value.gte !== "") {
      search.set(`range[${key}][gte]`, String(value.gte));
    }
    if (value.lt !== undefined && value.lt !== "") {
      search.set(`range[${key}][lt]`, String(value.lt));
    }
    if (value.lte !== undefined && value.lte !== "") {
      search.set(`range[${key}][lte]`, String(value.lte));
    }
  }
  if (query.time?.after) {
    search.set("time[after]", query.time.after);
  }
  if (query.time?.before) {
    search.set("time[before]", query.time.before);
  }
  if (query.time?.from) {
    search.set("time[from]", query.time.from);
  }
  if (query.time?.to) {
    search.set("time[to]", query.time.to);
  }
  return search;
}

function buildQueryString(query: StructuredQuery): string {
  const search = buildSearchParams(query);
  const encoded = search.toString();
  return encoded ? `?${encoded}` : "";
}

function buildValueSuggestionsQueryString(field: string, prefix: string, query: StructuredQuery, limit = 20): string {
  const search = buildSearchParams(query);
  search.set("field", field);
  search.set("limit", String(limit));
  if (prefix.trim() !== "") {
    search.set("prefix", prefix);
  }
  const encoded = search.toString();
  return encoded ? `?${encoded}` : "";
}

/** Fetch full trace detail (all spans) for a given trace ID. */
export async function fetchTraceDetail(traceId: string): Promise<TraceDetail> {
  return fetchJSON(`/api/query/traces/${traceId}`);
}

/** Fetch trace summaries using the REST query endpoint with optional server-side filters. */
export async function fetchTraces(query: TracesQuery = {}, signal?: AbortSignal): Promise<TraceSummary[]> {
  const qs = buildQueryString(query);
  const data = await fetchJSON<TraceSummary[] | null>(`/api/query/traces${qs}`, { signal });
  return normalizeArrayResponse(data);
}

/** Fetch metric groups using the REST query endpoint with optional server-side filters. */
export async function fetchMetrics(query: MetricsQuery = {}, signal?: AbortSignal): Promise<MetricGroup[]> {
  const qs = buildQueryString(query);
  const data = await fetchJSON<MetricGroup[] | null>(`/api/query/metrics${qs}`, { signal });
  return normalizeArrayResponse(data);
}

/** Fetch log records using the REST query endpoint with optional server-side filters. */
export async function fetchLogs(query: LogsQuery = {}, signal?: AbortSignal): Promise<LogRecord[]> {
  const qs = buildQueryString(query);
  const data = await fetchJSON<LogRecord[] | null>(`/api/query/logs${qs}`, { signal });
  return normalizeArrayResponse(data);
}

async function fetchValueSuggestions(path: string, field: string, prefix: string, query: StructuredQuery = {}, signal?: AbortSignal): Promise<string[]> {
  const qs = buildValueSuggestionsQueryString(field, prefix, query);
  const data = await fetchJSON<string[] | null>(`${path}${qs}`, { signal });
  return normalizeArrayResponse(data);
}

export async function fetchTraceFilterValues(field: string, prefix: string, query: TracesQuery = {}, signal?: AbortSignal): Promise<string[]> {
  return fetchValueSuggestions("/api/query/traces/filter-values", field, prefix, query, signal);
}

export async function fetchMetricFilterValues(field: string, prefix: string, query: MetricsQuery = {}, signal?: AbortSignal): Promise<string[]> {
  return fetchValueSuggestions("/api/query/metrics/filter-values", field, prefix, query, signal);
}

export async function fetchLogFilterValues(field: string, prefix: string, query: LogsQuery = {}, signal?: AbortSignal): Promise<string[]> {
  return fetchValueSuggestions("/api/query/logs/filter-values", field, prefix, query, signal);
}

/**
 * Fetch the approximate local-data dashboard preview. Returns the full
 * PreviewResponse, including the available:false case (the caller renders an
 * actionable empty state from `message`).
 */
export async function fetchDashboardPreview(signal?: AbortSignal, workspace?: string | null): Promise<PreviewResponse> {
  return fetchJSON<PreviewResponse>(withWorkspace("/api/dashboards/preview", workspace), { signal });
}

/**
 * Adds the repo switcher's choice to an artifact request. Without one the
 * server reads the active (most recently registered) workspace.
 */
export function withWorkspace(path: string, workspace?: string | null): string {
  return workspace ? `${path}?workspace=${encodeURIComponent(workspace)}` : path;
}

/** Name (basename only) of the repo whose .observe artifacts are being read. */
export interface WorkspaceInfo {
  name: string;
}

export async function fetchWorkspace(signal?: AbortSignal, workspace?: string | null): Promise<WorkspaceInfo> {
  return fetchJSON<WorkspaceInfo>(withWorkspace("/api/workspace", workspace), { signal });
}

/** One repo a local launch registered with this instance (GET /api/workspaces). */
export interface RegisteredWorkspace {
  /** Unique display name; a repeated folder name gets a " (2)" suffix. */
  name: string;
  /** The repo folder's own name, used to guess its service without an audit. */
  folder: string;
  /** meta.service_name from the repo's otel-audit.json, absent without an audit. */
  service?: string;
}

export interface WorkspaceList {
  /** The workspace a request that names none reads. */
  active: string;
  workspaces: RegisteredWorkspace[];
}

export async function fetchWorkspaces(signal?: AbortSignal): Promise<WorkspaceList> {
  const data = await fetchJSON<Partial<WorkspaceList> | null>("/api/workspaces", { signal });
  return {
    active: typeof data?.active === "string" ? data.active : "",
    workspaces: Array.isArray(data?.workspaces) ? data.workspaces : [],
  };
}

/** What the artifacts view can show for one skill file. */
export type SkillArtifactStatus = "ok" | "missing" | "invalid" | "too_large" | "error";

/** One skill's latest machine-readable output (GET /api/artifacts). */
export interface SkillArtifact {
  /** Basename in the repo's .observe directory, e.g. "otel-verify.json". */
  name: string;
  /** Skill that writes it, without the "$", e.g. "otel-verify". */
  skill: string;
  status: SkillArtifactStatus;
  /** RFC 3339 modification time, absent when the file is missing. */
  modifiedAt?: string;
  size?: number;
  /** The file's parsed JSON, present only when status is "ok". */
  content?: unknown;
  message?: string;
}

export async function fetchArtifacts(signal?: AbortSignal, workspace?: string | null): Promise<SkillArtifact[]> {
  const data = await fetchJSON<{ artifacts?: SkillArtifact[] } | null>(withWorkspace("/api/artifacts", workspace), { signal });
  return Array.isArray(data?.artifacts) ? data.artifacts : [];
}

/** Where one repo's audit report lives; the report's relative links resolve under it. */
export function auditReportPath(workspace?: string | null): string {
  return workspace ? `/api/workspaces/${encodeURIComponent(workspace)}/audit/report` : "/api/audit/report";
}

/** Fetch secret-free Splunk Observability Cloud export status. */
export async function fetchSplunkExportStatus(signal?: AbortSignal): Promise<SplunkExportStatus> {
  return fetchJSON<SplunkExportStatus>("/api/splunk/export", { signal });
}

export async function fetchSplunkLogsStatus(signal?: AbortSignal): Promise<SplunkLogsStatus> {
  return requireSplunkLogsStatus(await fetchJSON<unknown>("/api/splunk/logs", { signal, cache: "no-store" }));
}

export async function configureSplunkLogs(settings: {
  endpoint: string; token: string; index: string; source: string;
  enabled?: boolean; insecureSkipVerify: boolean; expectedVersion: string;
  sessionOnly?: boolean;
  verifyConnection?: boolean;
  preserveEnabled?: boolean;
}): Promise<SplunkLogsStatus> {
  return requireSplunkLogsStatus(await postSplunkBrowserJSON("/api/splunk/logs", settings));
}

export async function setSplunkLogsEnabled(enabled: boolean, expectedVersion: string): Promise<SplunkLogsStatus> {
  return requireSplunkLogsStatus(await postSplunkBrowserJSON("/api/splunk/logs/enabled", { enabled, expectedVersion }));
}

export async function refreshSplunkLogs(): Promise<SplunkLogsStatus> {
  return requireSplunkLogsStatus(await postSplunkBrowserJSON("/api/splunk/logs/refresh", {}));
}

export async function disconnectSplunkLogs(expectedVersion: string): Promise<SplunkLogsStatus> {
  return requireSplunkLogsStatus(await postSplunkBrowserJSON("/api/splunk/logs/disconnect", { expectedVersion }));
}

function requireSplunkLogsStatus(value: unknown): SplunkLogsStatus {
  const status = value as Partial<SplunkLogsStatus> | null;
  if (!status || typeof status.version !== "string" || typeof status.enabled !== "boolean"
    || (status.sessionOnly !== undefined && typeof status.sessionOnly !== "boolean")
    || (status.connected !== undefined && typeof status.connected !== "boolean")
    || (status.cleanupPending !== undefined && typeof status.cleanupPending !== "boolean")
    || (status.canDisconnect !== undefined && typeof status.canDisconnect !== "boolean")
    || typeof status.configured !== "boolean" || typeof status.tokenConfigured !== "boolean"
    || typeof status.endpoint !== "string" || typeof status.index !== "string"
    || typeof status.source !== "string" || typeof status.insecureSkipVerify !== "boolean"
    || !Number.isFinite(status.exportedRecords) || (status.exportedRecords ?? -1) < 0
    || !Number.isFinite(status.failedBatches) || (status.failedBatches ?? -1) < 0
    || [status.exportedBatches, status.lastHTTPStatus, status.lastHECCode].some((count) => count !== undefined && (!Number.isSafeInteger(count) || count < 0))) {
    throw new Error("Logs status is unavailable from this collector. Refresh after updating Splunk Observability Studio.");
  }
  return status as SplunkLogsStatus;
}

export type SplunkExportBrowserAction = "connect" | "forget" | "set-enabled" | "refresh";

export class SplunkExportBrowserActionError extends Error {
  constructor(
    message: string,
    readonly statusCode: number,
    readonly code?: string,
    readonly retrySafe?: boolean,
    readonly platform?: string,
  ) {
    super(message);
    this.name = "SplunkExportBrowserActionError";
  }
}

const splunkBrowserRequestHeader = "X-Obstudio-Browser-Request";

/** Run a cloud mutation directly from the trusted standalone browser origin. */
export async function runSplunkExportBrowserAction(
  action: SplunkExportBrowserAction,
  payload: {
    sessionOnly?: boolean;
    accessToken?: string;
    reuseSavedToken?: boolean;
    preserveEnabled?: boolean;
    enabled?: boolean;
    expectedVersion?: string;
    realm?: string;
  },
): Promise<SplunkExportStatus> {
  const path = action === "connect"
    ? "/api/splunk/export"
    : action === "forget"
      ? "/api/splunk/export/forget"
      : action === "refresh"
        ? "/api/splunk/export/refresh"
        : "/api/splunk/export/enabled";
  return postSplunkBrowserJSON(path, payload) as Promise<SplunkExportStatus>;
}

/** Resolve a pasted Splunk URL to its canonical realm without sending an access token. */
export async function resolveSplunkCloudRealm(
  destination: string,
): Promise<string> {
  const response = await postSplunkBrowserJSON(
    "/api/splunk/export/realm",
    { destination },
  );
  const realm = typeof response === "object"
    && response !== null
    && typeof (response as Record<string, unknown>).realm === "string"
    ? (response as Record<string, string>).realm
    : "";
  if (!/^[a-z]{2,12}[0-9]+$/.test(realm)) {
    throw new Error("Splunk Observability Studio returned an invalid Splunk Observability Cloud realm.");
  }
  return realm;
}

export interface SplunkFreeAccountRequest {
  email: string;
  firstName: string;
  lastName: string;
  region: string;
  termsAccepted: true;
}

/** Detect the suggested Free Edition region from Splunk Observability Studio's same-origin browser API. */
export async function detectSplunkFreeAccountRegion(
  signal?: AbortSignal,
): Promise<{ region?: unknown }> {
  const response = await fetchSplunkBrowserJSON("/api/splunk/free-account/region", { signal });
  return typeof response === "object" && response !== null
    ? response as { region?: unknown }
    : {};
}

/** Submit a Free Edition request through Splunk Observability Studio's same-origin browser API. */
export async function submitSplunkFreeAccount(
  request: SplunkFreeAccountRequest,
  signal?: AbortSignal,
): Promise<unknown> {
  return postSplunkBrowserJSON("/api/splunk/free-account", request, signal);
}

async function postSplunkBrowserJSON(
  path: string,
  body: object,
  signal?: AbortSignal,
): Promise<unknown> {
  return fetchSplunkBrowserJSON(path, {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method: "POST",
    signal,
  });
}

async function fetchSplunkBrowserJSON(
  path: string,
  init: RequestInit = {},
): Promise<unknown> {
  const headers = new Headers(init.headers);
  headers.set(splunkBrowserRequestHeader, "1");
  const response = await observerFetch(`${BASE}${path}`, {
    ...init,
    cache: "no-store",
    credentials: "same-origin",
    headers,
  });
  let parsed: unknown;
  try {
    parsed = await response.json();
  } catch {
    parsed = null;
  }
  if (!response.ok) {
    const errorResponse = typeof parsed === "object" && parsed !== null
      ? parsed as Record<string, unknown>
      : {};
    const message = typeof errorResponse.error === "string"
      ? errorResponse.error
      : `Splunk Observability Studio request failed with HTTP ${response.status}.`;
    const code = typeof errorResponse.code === "string" ? errorResponse.code : undefined;
    const retrySafe = typeof errorResponse.retrySafe === "boolean" ? errorResponse.retrySafe : undefined;
    throw new SplunkExportBrowserActionError(message, response.status, code, retrySafe, typeof errorResponse.platform === "string" ? errorResponse.platform : undefined);
  }
  return parsed;
}

/**
 * Probe SIS CIMD client registration directly through Splunk Observability Studio's own backend, for use
 * when there is no IDE bridge (e.g. standalone `go run ./cmd/obstudio` + browser dev).
 * Stores no secret, but the probe itself has side effects on SIS and its response
 * reveals federation redirect/cookie details, so Splunk Observability Studio accepts it only from its
 * same-origin local page.
 */
export async function registerSISCIMDClient(signal?: AbortSignal): Promise<SISCIMDRegistrationResult> {
  return fetchSISCIMDLocal<SISCIMDRegistrationResult>("/api/splunk/cimd/register", { method: "POST", signal });
}

async function fetchSISCIMDLocal<T>(path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(`${BASE}${path}`, {
    ...init,
    cache: "no-store",
    credentials: "same-origin",
    headers: { ...init.headers, [splunkBrowserRequestHeader]: "1" },
  });
  return parseSISCIMDJSONResponse<T>(response);
}

async function parseSISCIMDJSONResponse<T>(response: Response): Promise<T> {
  const body: unknown = await response.json().catch(() => undefined);
  if (!response.ok) {
    const message = body && typeof body === "object" && "error" in body && typeof body.error === "string"
      ? body.error
      : `${response.status} ${response.statusText}`;
    throw new Error(message);
  }
  return body as T;
}

/**
 * Start SIS CIMD sign-in directly through Splunk Observability Studio's own backend, for use when there is
 * no IDE bridge. Returns the authorization URL for the caller to open (e.g.
 * window.open from the click handler, to avoid popup blockers) -- the actual token
 * exchange happens in the background on Splunk Observability Studio; poll fetchSISCIMDSession for the
 * result.
 */
export async function loginSISCIMD(): Promise<SISCIMDLoginStartResult> {
  return fetchSISCIMDLocal<SISCIMDLoginStartResult>("/api/splunk/cimd/login", { method: "POST" });
}

/** Poll the redacted SIS CIMD session status. Never returns a raw access token. */
export async function fetchSISCIMDSession(signal?: AbortSignal): Promise<SISCIMDSessionStatus> {
  return fetchSISCIMDLocal<SISCIMDSessionStatus>("/api/splunk/cimd/session", { signal });
}

/** Clear the in-memory SIS CIMD session held by Splunk Observability Studio's own backend. */
export async function disconnectSISCIMDSession(): Promise<SISCIMDSessionStatus> {
  return fetchSISCIMDLocal<SISCIMDSessionStatus>("/api/splunk/cimd/session/disconnect", { method: "POST" });
}

/**
 * Register obstudio as an O11y OAuth MCP client directly through Splunk Observability
 * Studio's own backend, for use when there is no IDE bridge. The admin token is sent
 * once and never stored by Splunk Observability Studio; see
 * docs/o11y-oauth-mcp-gateway-impact.md §6. Reuses fetchSISCIMDLocal -- that helper is
 * generic despite its name, just currently only called for CIMD elsewhere.
 */
export async function registerO11yOAuthClient(
  realm: string,
  adminToken: string,
  signal?: AbortSignal,
): Promise<O11yOAuthRegistrationResult> {
  return fetchSISCIMDLocal<O11yOAuthRegistrationResult>("/api/splunk/o11y-oauth/register", {
    body: JSON.stringify({ adminToken, realm }),
    headers: { "Content-Type": "application/json" },
    method: "POST",
    signal,
  });
}

/**
 * Start O11y OAuth user sign-in (Step 2) directly through Splunk Observability Studio's
 * own backend, for use when there is no IDE bridge. Returns the authorization URL for the
 * caller to open (e.g. window.open from the click handler, to avoid popup blockers) --
 * the actual code exchange, and the second O11y-access-token exchange hop, happen in the
 * background on Splunk Observability Studio; poll fetchO11yOAuthSession for the result.
 */
export async function loginO11yOAuth(
  realm: string,
  orgId: string,
  clientId: string,
  clientSecret: string,
  signal?: AbortSignal,
): Promise<O11yOAuthLoginStartResult> {
  return fetchSISCIMDLocal<O11yOAuthLoginStartResult>("/api/splunk/o11y-oauth/login", {
    body: JSON.stringify({ clientId, clientSecret, orgId, realm }),
    headers: { "Content-Type": "application/json" },
    method: "POST",
    signal,
  });
}

/** Poll the redacted O11y OAuth session status. Never returns a raw access token. */
export async function fetchO11yOAuthSession(signal?: AbortSignal): Promise<O11yOAuthSessionStatus> {
  return fetchSISCIMDLocal<O11yOAuthSessionStatus>("/api/splunk/o11y-oauth/session", { signal });
}

/** Clear the in-memory O11y OAuth session held by Splunk Observability Studio's own backend. */
export async function disconnectO11yOAuthSession(): Promise<O11yOAuthSessionStatus> {
  return fetchSISCIMDLocal<O11yOAuthSessionStatus>("/api/splunk/o11y-oauth/session/disconnect", { method: "POST" });
}

/** Fetch per-service aggregates computed from the full span store. */
export async function fetchServiceStats(signal?: AbortSignal): Promise<ServiceStats[]> {
  const data = await fetchJSON<ServiceStats[] | null>("/api/query/stats/services", { signal });
  return Array.isArray(data) ? data : [];
}

export interface ServiceStats {
  name: string;
  traceCount: number;
  spanCount: number;
  errorCount: number;
  avgDurationMs: number | null;
  avgClientDurationMs: number | null;
  avgServerDurationMs: number | null;
}

/** One scored line item behind an instrumentation score. */
export interface InstrumentationScoreComponent {
  label: string;
  earned: number;
  max: number;
  detail: string;
}

/**
 * Instrumentation score derived from `.observe/otel-audit.json`, the canonical
 * report written by `$otel-audit`. `available` is false when no audit exists.
 */
export interface InstrumentationScore {
  available: boolean;
  source: string;
  message?: string;
  serviceName?: string;
  language?: string;
  framework?: string;
  generatedAt?: string;
  score: number;
  breakdown: {
    coverage: number;
    coverageMax: number;
    quality: number;
    qualityMax: number;
    components: InstrumentationScoreComponent[];
  };
  /** The audit's own verdict: Pass, Partial, or Blocked. */
  status?: string;
  /** Commit the audit ran against, and the checkout's current HEAD. */
  auditCommit?: string;
  workspaceCommit?: string;
  /**
   * Whether the audit no longer describes the working tree, and which check
   * found it: "commit" when HEAD moved, "changes" when files were edited after
   * the audit was written. Both are conservative — anything indeterminate
   * reports not-stale rather than warning wrongly.
   */
  stale: boolean;
  staleReason?: "commit" | "changes";
  /** Whether the skill's human-readable otel.html sits next to the JSON. */
  hasHtmlReport: boolean;
  hasSpans: boolean;
  hasMetrics: boolean;
  hasLogs: boolean;
  gapCount: number;
  antiPatternCount: number;
  recommendationCount: number;
  /** Verbatim bullet text from the report's corresponding sections. */
  gaps: string[];
  antiPatterns: string[];
  recommendations: string[];
}

/** Fetch the instrumentation score derived from the latest $otel-audit report. */
export async function fetchInstrumentationScore(signal?: AbortSignal, workspace?: string | null): Promise<InstrumentationScore> {
  return fetchJSON<InstrumentationScore>(withWorkspace("/api/audit/score", workspace), { signal });
}
