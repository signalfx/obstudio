import { cloudInitializeHostRequestTimeoutMs, cloudHostRequestTimeoutMs, logsHostRequestTimeoutMs } from "../../../../shared/connection-limits.cjs";
import { recoverableRulesDraft } from "../../../../shared/rules-draft.cjs";
import type { O11yOAuthSessionStatus, RegistrationAndAuthProtocol, SISCIMDSessionStatus, SplunkExportStatus } from "../api/types";

export const observerHostCloudActions = [
  "connect",
  "create-free-account",
  "detect-free-account-region",
  "disconnect-cimd",
  "disconnect-o11y-oauth",
  "forget",
  "get-o11y-oauth-session",
  "initialize",
  "login-cimd",
  "login-o11y-oauth",
  "open-audit-report",
  "open-free-edition",
  "open-free-edition-terms",
  "open-ingest-token-help",
  "open-credential-storage-help",
  "open-hec-endpoint-help",
  "open-hec-token-help",
  "open-splunk-platform-trial",
  "open-observability-cloud",
  "open-observability-metrics",
  "open-observability-traces",
  "open-splunk-search",
  "open-realm-help",
  "open-observability-cloud-demo",
  "open-observability-data-course",
  "open-observability-docs",
  "open-skill-docs",
  "register-o11y-oauth",
  "resolve-realm",
  "refresh",
  "set-enabled",
  "setup-cimd",
] as const;

export type ObserverHostCloudAction = typeof observerHostCloudActions[number];

// login-cimd/setup-cimd/login-o11y-oauth block on a human completing an out-of-band
// browser sign-in (or a slower SIS round trip), which can easily exceed the default
// cloud-action timeout below -- give them a much longer allowance.
const cimdCloudActions: ReadonlySet<ObserverHostCloudAction> = new Set(['login-cimd', 'login-o11y-oauth', 'setup-cimd']);

export const observerHostSkillIds = [
  "otel-audit",
  "otel-instrument",
  "otel-verify",
  "splunk-configure",
  "splunk-detector-publish",
  "splunk-dashboard-publish",
] as const;

export type ObserverHostSkillId = typeof observerHostSkillIds[number];

export interface ObserverHostCloudPayload {
  sessionOnly?: boolean;
  platform?: string;
  accessToken?: string;
  reuseSavedToken?: boolean;
  preserveEnabled?: boolean;
  adminToken?: string;
  clientId?: string;
  clientSecret?: string;
  destination?: string;
  email?: string;
  enabled?: boolean;
  expectedVersion?: string;
  firstName?: string;
  lastName?: string;
  orgId?: string;
  realm?: string;
  region?: string;
  skill?: ObserverHostSkillId;
  termsAccepted?: boolean;
  /** Registered repo name for open-audit-report; never a path or URL. */
  workspace?: string;
}

export interface ObserverHostCloudResponse {
  cimdRegistrationVerified?: boolean;
  cimdSession?: SISCIMDSessionStatus;
  freeAccount?: unknown;
  message?: string;
  o11yOAuthClientCreated?: boolean;
  o11yOAuthClientId?: string;
  o11yOAuthClientSecret?: string;
  o11yOAuthSession?: O11yOAuthSessionStatus;
  realm?: string;
  region?: string;
  registrationAndAuthProtocol?: RegistrationAndAuthProtocol;
  status?: SplunkExportStatus;
  warning?: string;
  warningCode?: string;
}

export interface ObserverHostTelemetryMessage {
  data?: unknown;
  signal?: string;
  type: "config-changed" | "connected" | "disconnected" | "paused-update" | "reload" | "update";
}

interface VSCodeWebviewAPI {
  postMessage(message: unknown): void;
  getState?(): unknown;
  setState?(state: unknown): void;
}

type ObserverHostRequest =
  | { kind: "view-state"; key: "organization-rules-draft"; state?: unknown }
  | { kind: "save-file"; fileName: string; content: string }
  | {
    body?: string;
    kind: "http";
    method: "GET" | "POST";
    path: string;
  }
  | {
    action: ObserverHostCloudAction;
    kind: "cloud";
    payload?: ObserverHostCloudPayload;
  };

interface ObserverHostRequestEnvelope {
  request: ObserverHostRequest;
  requestId: string;
  type: "obstudio.host.request";
}

interface ObserverHostCancelEnvelope {
  requestId: string;
  type: "obstudio.host.cancel";
}

interface ObserverHostResponseEnvelope {
  code?: string;
  platform?: string;
  error?: string;
  ok: boolean;
  requestId: string;
  result?: unknown;
  retrySafe?: boolean;
  type: "obstudio.host.response";
}

interface ObserverHostTelemetryEnvelope {
  message: ObserverHostTelemetryMessage;
  type: "obstudio.host.telemetry-message";
}

interface PendingHostRequest {
  cleanup?: () => void;
  reject: (error: Error) => void;
  resolve: (result: unknown) => void;
  timeoutId?: number;
}

const connectionCloudActions = new Set(["initialize", "connect", "forget", "set-enabled", "refresh"]);
const hostRequestTimeoutMs = 15_000;
const hostCloudRequestTimeoutMs = 60_000;
const cimdCloudRequestTimeoutMs = 6 * 60_000;

function isLogsMutation(request: ObserverHostRequest): boolean {
  return request.kind === "http" && request.method === "POST" && (request.path === "/api/splunk/logs" || request.path.startsWith("/api/splunk/logs/"));
}

function requestTimeoutMs(request: ObserverHostRequest): number {
  if (request.kind === "save-file") return 5 * 60_000;
  if (request.kind === "view-state") return hostRequestTimeoutMs;
  if (request.kind === "http" && request.path === "/api/organization/rules/models") return 30_000;
  if (request.kind === "http" && isLogsMutation(request)) return logsHostRequestTimeoutMs;
  if (request.kind === "http") {
    const path = request.path;
    if (path === "/api/organization/rules/source") return 600_000;
    if (path.startsWith("/api/organization/rules/connections/") || path.startsWith("/api/organization/rules/documents/")) return 60_000;
    return hostRequestTimeoutMs;
  }
  if (cimdCloudActions.has(request.action)) return cimdCloudRequestTimeoutMs;
  if (request.action === "initialize") return cloudInitializeHostRequestTimeoutMs;
  if (connectionCloudActions.has(request.action)) return cloudHostRequestTimeoutMs;
  return hostCloudRequestTimeoutMs;
}
const pendingHostRequests = new Map<string, PendingHostRequest>();
const telemetryListeners = new Set<(message: ObserverHostTelemetryMessage) => void>();
let acquiredFrom: (() => VSCodeWebviewAPI) | undefined;
let hostAPI: VSCodeWebviewAPI | null = null;
let messageListenerInstalled = false;

export class ObserverHostCloudTimeoutError extends Error {
  constructor(message = "The IDE did not confirm the cloud request. Reload the window to reconcile its final state before trying again.") {
    super(message);
    this.name = "ObserverHostCloudTimeoutError";
  }
}

export class ObserverHostCloudRequestError extends Error {
  constructor(
    message: string,
    readonly code?: string,
    readonly retrySafe?: boolean,
    readonly platform?: string,
  ) {
    super(message);
    this.name = "ObserverHostCloudRequestError";
  }
}

export function isObserverHostCloudTimeoutError(error: unknown): error is ObserverHostCloudTimeoutError {
  return error instanceof ObserverHostCloudTimeoutError;
}

export function isObserverIDEHost(): boolean {
  return observerHostAPI() !== null;
}

function hasHostCapability(name: string): boolean {
  return window.document.querySelector('meta[name="obstudio-host-capabilities"]')?.getAttribute("content")?.split(" ").includes(name) ?? false;
}

const viewStateRecoveryKey = "organization-rules-draft-recovery";

function viewStateSnapshot(api: VSCodeWebviewAPI | null): Record<string, unknown> | undefined {
  try {
    const state = api?.getState?.();
    return state && typeof state === "object" && !Array.isArray(state) ? state as Record<string, unknown> : undefined;
  } catch { return undefined; }
}

function viewStateRecovery(state: Record<string, unknown> | undefined): { operation: string; pending: boolean } | undefined {
  const recovery = state?.[viewStateRecoveryKey];
  if (recovery && typeof recovery === "object" && "operation" in recovery && typeof recovery.operation === "string" && "pending" in recovery && typeof recovery.pending === "boolean") return recovery as { operation: string; pending: boolean };
  return undefined;
}

export async function readObserverViewState(key: "organization-rules-draft"): Promise<unknown> {
  const api = observerHostAPI();
  const initial = viewStateSnapshot(api);
  const before = viewStateRecovery(initial);
  function recoverWebviewDraft(state: Record<string, unknown> | undefined) {
    const raw = state?.[key];
    if (raw === undefined) return undefined;
    const draft = recoverableRulesDraft(raw);
    if (JSON.stringify(draft) !== JSON.stringify(raw)) {
      try { api?.setState?.({ ...state, [key]: draft }); } catch { /* The returned draft is already filtered. */ }
    }
    return draft;
  }
  const initialDraft = recoverWebviewDraft(initial);
  if (before?.pending) return initialDraft;
  if (api && hasHostCapability("view-state")) {
    try {
      const stored = await callObserverHost({ kind: "view-state", key });
      const latest = viewStateSnapshot(api);
      const recovery = viewStateRecovery(latest);
      if (recovery && (recovery.pending || recovery.operation !== before?.operation)) {
        return recoverWebviewDraft(latest);
      }
      return recoverableRulesDraft(stored);
    } catch { /* Use the webview snapshot if host storage is unavailable. */ }
  }
  return recoverWebviewDraft(viewStateSnapshot(api));
}

export async function writeObserverViewState(key: "organization-rules-draft", value: unknown): Promise<boolean> {
  const api = observerHostAPI();
  if (!api) return value === null;
  const draft = recoverableRulesDraft(value);
  const supportedSize = new TextEncoder().encode(JSON.stringify(draft)).length <= 3 * 1024 * 1024;
  const snapshot = supportedSize ? draft : null;
  const persistent = hasHostCapability("view-state");
  const operation = hostRequestId();
  let saved = false;
  if (api.getState && api.setState) {
    try {
      const state = api.getState();
      if (state == null || (typeof state === "object" && !Array.isArray(state))) {
        api.setState({ ...(state as Record<string, unknown> | null), [key]: snapshot, ...(persistent ? { [viewStateRecoveryKey]: { operation, pending: true } } : {}) });
        saved = true;
      }
    } catch { /* Persistent host storage can still save the draft. */ }
  }
  if (persistent) {
    try {
      await callObserverHost({ kind: "view-state", key, state: snapshot });
      saved = true;
      const state = viewStateSnapshot(api);
      if (viewStateRecovery(state)?.operation === operation) {
        try { api.setState?.({ ...state, [viewStateRecoveryKey]: { operation, pending: false } }); } catch { /* Keep the recoverable snapshot. */ }
      }
    } catch { /* Keep a successful webview snapshot if host storage fails. */ }
  }
  return supportedSize && saved;
}

export async function saveObserverFile(fileName: string, content: string): Promise<"saved" | "cancelled" | "started"> {
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$/.test(fileName))
    throw new Error("Choose a file name without folders or special characters.");
  if (new TextEncoder().encode(content).length > 1024 * 1024)
    throw new Error("File downloads must be smaller than 1 MiB.");
  if (observerHostAPI()) {
    if (!hasHostCapability("save-file"))
      throw new Error("File downloads need an updated Studio extension in this editor. Update it and reload the window.");
    const result = await callObserverHost({ kind: "save-file", fileName, content });
    if (!result || typeof result !== "object" || typeof (result as { saved?: unknown }).saved !== "boolean")
      throw new Error("The editor did not confirm the file download. Try again.");
    return (result as { saved: boolean }).saved ? "saved" : "cancelled";
  }
  const url = URL.createObjectURL(new Blob([content], { type: "application/yaml" }));
  const anchor = window.document.createElement("a");
  anchor.href = url;
  anchor.download = fileName;
  window.document.body.append(anchor);
  try { anchor.click(); } finally {
    anchor.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  return "started";
}

export async function observerFetch(path: string, init?: RequestInit): Promise<Response> {
  const api = observerHostAPI();
  if (!api) return fetch(path, init);

  const method = (init?.method ?? "GET").toUpperCase();
  if (method !== "GET" && method !== "POST") {
    throw new Error(`Splunk Observability Studio host transport does not support ${method} requests.`);
  }
  if (init?.body !== undefined && typeof init.body !== "string") {
    throw new Error("Splunk Observability Studio host transport accepts only string request bodies.");
  }
  const bodyLimit = path.split("?")[0] === "/api/organization/rules/jobs"
    ? 2 * 1024 * 1024 : 1024 * 1024;
  if (typeof init?.body === "string" && new TextEncoder().encode(init.body).length > bodyLimit) {
    throw new Error("This request is too large for the editor. Use a smaller file or draft.");
  }

  const result = await callObserverHost({
    body: init?.body,
    kind: "http",
    method,
    path,
  }, init?.signal ?? undefined);
  if (!isObserverHostHTTPResult(result)) {
    throw new Error("The IDE returned an invalid Splunk Observability Studio response.");
  }
  const body = result.status === 204 || result.status === 205 || result.status === 304
    ? null
    : result.body;
  return new Response(body, {
    headers: result.headers,
    status: result.status,
    statusText: result.statusText,
  });
}

export async function callObserverHostCloud(
  action: ObserverHostCloudAction,
  payload?: ObserverHostCloudPayload,
): Promise<ObserverHostCloudResponse> {
  if (!observerHostAPI()) {
    throw new Error("Cloud connection changes are not available in the IDE.");
  }
  const result = await callObserverHost({ action, kind: "cloud", payload });
  if (!isObserverHostCloudResponse(result)) {
    throw new Error("The IDE returned an invalid cloud response.");
  }
  return result;
}

export interface ObserverHostTelemetrySubscription {
  pause(): void;
  resume(): void;
  dispose(): void;
}

export function subscribeObserverHostTelemetry(
  listener: (message: ObserverHostTelemetryMessage) => void,
): ObserverHostTelemetrySubscription | null {
  const api = observerHostAPI();
  if (!api) return null;
  const firstListener = telemetryListeners.size === 0;
  telemetryListeners.add(listener);
  if (firstListener) {
    api.postMessage({ command: "subscribe", type: "obstudio.host.telemetry" });
  }
  let disposed = false;
  return {
    pause() {
      if (!disposed) api.postMessage({ command: "pause", type: "obstudio.host.telemetry" });
    },
    resume() {
      if (!disposed) api.postMessage({ command: "resume", type: "obstudio.host.telemetry" });
    },
    dispose() {
      if (disposed) return;
      disposed = true;
      telemetryListeners.delete(listener);
      if (telemetryListeners.size === 0) {
        api.postMessage({ command: "unsubscribe", type: "obstudio.host.telemetry" });
      }
    },
  };
}

function observerHostAPI(): VSCodeWebviewAPI | null {
  const acquire = (
    globalThis as typeof globalThis & { acquireVsCodeApi?: () => VSCodeWebviewAPI }
  ).acquireVsCodeApi;
  if (typeof acquire !== "function") {
    return null;
  }
  if (acquiredFrom !== acquire) {
    rejectPendingHostRequests("The IDE host changed before responding.");
    acquiredFrom = acquire;
    hostAPI = acquire();
  }
  installMessageListener();
  return hostAPI;
}

function installMessageListener(): void {
  if (messageListenerInstalled) return;
  messageListenerInstalled = true;
  window.addEventListener("message", (event: MessageEvent<unknown>) => {
    if (isObserverHostResponseEnvelope(event.data)) {
      const pending = pendingHostRequests.get(event.data.requestId);
      if (!pending) return;
      pendingHostRequests.delete(event.data.requestId);
      if (pending.timeoutId !== undefined) window.clearTimeout(pending.timeoutId);
      pending.cleanup?.();
      if (event.data.ok) {
        pending.resolve(event.data.result);
      } else {
        const message = event.data.error ?? "The IDE request failed.";
        pending.reject(event.data.code !== undefined || event.data.retrySafe !== undefined
          ? new ObserverHostCloudRequestError(message, event.data.code, event.data.retrySafe, event.data.platform)
          : new Error(message));
      }
      return;
    }
    if (isObserverHostTelemetryEnvelope(event.data)) {
      for (const listener of telemetryListeners) listener(event.data.message);
    }
  });
}

function callObserverHost(request: ObserverHostRequest, signal?: AbortSignal): Promise<unknown> {
  const api = observerHostAPI();
  if (!api) return Promise.reject(new Error("The IDE host is not available."));
  if (signal?.aborted) return Promise.reject(abortError());

  const requestId = hostRequestId();
  return new Promise((resolve, reject) => {
    const timeoutId = window.setTimeout(() => {
        const pending = pendingHostRequests.get(requestId);
        if (!pending) return;
        pendingHostRequests.delete(requestId);
        pending.cleanup?.();
        if (request.kind !== "cloud" && !(request.kind === "http" && isLogsMutation(request))) {
          api.postMessage({ requestId, type: "obstudio.host.cancel" } satisfies ObserverHostCancelEnvelope);
          reject(new Error("The IDE did not respond. Try again."));
          return;
        }
        // Do not cancel an accepted cloud mutation: the extension must finish
        // synchronizing Splunk Observability Studio state and secure storage. The caller fails
        // closed until reload instead of permitting an uncertain retry.
        let message: string | undefined;
        if (isLogsMutation(request)) message = "The logs request outcome is unknown. Reload saved logs settings before trying again.";
        else if (request.kind === "cloud" && connectionCloudActions.has(request.action)) message = "The connection request outcome is unknown. Reload saved connection before trying again.";
        reject(new ObserverHostCloudTimeoutError(message));
      }, requestTimeoutMs(request));
    const abort = signal
      ? () => {
        const pending = pendingHostRequests.get(requestId);
        if (!pending) return;
        pendingHostRequests.delete(requestId);
        window.clearTimeout(timeoutId);
        api.postMessage({ requestId, type: "obstudio.host.cancel" } satisfies ObserverHostCancelEnvelope);
        reject(abortError());
      }
      : undefined;
    if (abort) signal?.addEventListener("abort", abort, { once: true });
    pendingHostRequests.set(requestId, {
      cleanup: abort ? () => signal?.removeEventListener("abort", abort) : undefined,
      reject,
      resolve,
      timeoutId,
    });
    api.postMessage({ request, requestId, type: "obstudio.host.request" } satisfies ObserverHostRequestEnvelope);
  });
}

function rejectPendingHostRequests(message: string): void {
  for (const pending of pendingHostRequests.values()) {
    if (pending.timeoutId !== undefined) window.clearTimeout(pending.timeoutId);
    pending.cleanup?.();
    pending.reject(new Error(message));
  }
  pendingHostRequests.clear();
}

function abortError(): DOMException {
  return new DOMException("The operation was aborted.", "AbortError");
}

function hostRequestId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `host-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`;
}

function isObserverHostHTTPResult(value: unknown): value is {
  body: string;
  headers?: Record<string, string>;
  status: number;
  statusText: string;
} {
  if (typeof value !== "object" || value === null) return false;
  const result = value as Record<string, unknown>;
  return typeof result.body === "string"
    && typeof result.status === "number"
    && Number.isInteger(result.status)
    && result.status >= 100
    && result.status <= 599
    && typeof result.statusText === "string"
    && (result.headers === undefined || isStringRecord(result.headers));
}

function isObserverHostCloudResponse(value: unknown): value is ObserverHostCloudResponse {
  if (typeof value !== "object" || value === null) return false;
  const response = value as Record<string, unknown>;
  return (response.freeAccount === undefined
      || (typeof response.freeAccount === "object" && response.freeAccount !== null))
    && (response.region === undefined || typeof response.region === "string")
    && (response.status === undefined || isSplunkExportStatus(response.status))
    && (response.warning === undefined || typeof response.warning === "string")
    && (response.warningCode === undefined || typeof response.warningCode === "string")
    && (response.message === undefined || typeof response.message === "string")
    && (response.registrationAndAuthProtocol === undefined || isRegistrationAndAuthProtocol(response.registrationAndAuthProtocol))
    && (response.cimdRegistrationVerified === undefined || typeof response.cimdRegistrationVerified === "boolean")
    && (response.cimdSession === undefined || isSISCIMDSessionStatus(response.cimdSession))
    && (response.o11yOAuthClientId === undefined || typeof response.o11yOAuthClientId === "string")
    && (response.o11yOAuthClientCreated === undefined || typeof response.o11yOAuthClientCreated === "boolean")
    && (response.o11yOAuthClientSecret === undefined || typeof response.o11yOAuthClientSecret === "string")
    && (response.o11yOAuthSession === undefined || isO11yOAuthSessionStatus(response.o11yOAuthSession));
}

function isSISCIMDSessionStatus(value: unknown): value is SISCIMDSessionStatus {
  if (typeof value !== "object" || value === null) return false;
  const status = value as Record<string, unknown>;
  return (status.phase === "disconnected" || status.phase === "pending"
    || status.phase === "connected" || status.phase === "error")
    && (status.error === undefined || typeof status.error === "string")
    && (status.issuer === undefined || typeof status.issuer === "string")
    && (status.scope === undefined || typeof status.scope === "string")
    && (status.connectedAt === undefined || typeof status.connectedAt === "string")
    && (status.expiresAt === undefined || typeof status.expiresAt === "string");
}

function isO11yOAuthSessionStatus(value: unknown): value is O11yOAuthSessionStatus {
  if (typeof value !== "object" || value === null) return false;
  const status = value as Record<string, unknown>;
  return (status.phase === "disconnected" || status.phase === "pending"
    || status.phase === "connected" || status.phase === "error")
    && (status.error === undefined || typeof status.error === "string")
    && (status.issuer === undefined || typeof status.issuer === "string")
    && (status.realm === undefined || typeof status.realm === "string")
    && (status.orgId === undefined || typeof status.orgId === "string")
    && (status.connectedAt === undefined || typeof status.connectedAt === "string")
    && (status.expiresAt === undefined || typeof status.expiresAt === "string");
}

export function isSplunkExportStatus(value: unknown): value is SplunkExportStatus {
  if (typeof value !== "object" || value === null) return false;
  const status = value as Record<string, unknown>;
  return (status.sessionOnly === undefined || typeof status.sessionOnly === "boolean")
    && (status.cleanupPending === undefined || typeof status.cleanupPending === "boolean")
    && typeof status.connected === "boolean"
    && typeof status.enabled === "boolean"
    && (status.realm === undefined || typeof status.realm === "string")
    && typeof status.version === "string"
    && /^[A-Za-z0-9_-]{43}$/.test(status.version)
    && (status.cloudVersion === undefined
      || (typeof status.cloudVersion === "string" && /^[A-Za-z0-9_-]{43}$/.test(status.cloudVersion)))
    && isSplunkExportSignalStatus(status.metrics)
    && isSplunkExportSignalStatus(status.traces)
    && (status.logs === undefined || isSplunkExportSignalStatus(status.logs))
    && (status.registrationAndAuthProtocol === undefined
      || isRegistrationAndAuthProtocol(status.registrationAndAuthProtocol));
}

function isRegistrationAndAuthProtocol(value: unknown): value is RegistrationAndAuthProtocol {
  return value === "NONE" || value === "CIMD" || value === "O11Y_OAUTH";
}

function isSplunkExportSignalStatus(value: unknown): boolean {
  if (typeof value !== "object" || value === null) return false;
  const status = value as Record<string, unknown>;
  return typeof status.configured === "boolean"
    && typeof status.enabled === "boolean"
    && typeof status.exportedBatches === "number"
    && typeof status.exportedItems === "number"
    && typeof status.failedBatches === "number";
}

function isStringRecord(value: unknown): value is Record<string, string> {
  return typeof value === "object"
    && value !== null
    && Object.values(value).every((entry) => typeof entry === "string");
}

function isObserverHostResponseEnvelope(value: unknown): value is ObserverHostResponseEnvelope {
  if (typeof value !== "object" || value === null) return false;
  const response = value as Record<string, unknown>;
  return response.type === "obstudio.host.response"
    && typeof response.requestId === "string"
    && /^[A-Za-z0-9_-]{8,128}$/.test(response.requestId)
    && typeof response.ok === "boolean"
    && (response.code === undefined
      || (typeof response.code === "string" && /^[a-z0-9_]{1,64}$/.test(response.code)))
    && (response.platform === undefined || typeof response.platform === "string")
    && (response.error === undefined || typeof response.error === "string")
    && (response.retrySafe === undefined || typeof response.retrySafe === "boolean");
}

function isObserverHostTelemetryEnvelope(value: unknown): value is ObserverHostTelemetryEnvelope {
  if (typeof value !== "object" || value === null) return false;
  const envelope = value as Record<string, unknown>;
  if (envelope.type !== "obstudio.host.telemetry-message") return false;
  if (typeof envelope.message !== "object" || envelope.message === null) return false;
  const message = envelope.message as Record<string, unknown>;
  return typeof message.type === "string"
    && ["config-changed", "connected", "disconnected", "paused-update", "reload", "update"].includes(message.type)
    && (message.signal === undefined || typeof message.signal === "string");
}
