import { observerFetch } from "../host/transport";

export interface Rule {
  id: string;
  description: string;
  appliesTo?: string;
  target?: string;
  cases: string[];
  check: Record<string, unknown>;
}
export interface RulesSourceConfig {
 mode: "local" | "remote";
 provider?: "github" | "gitlab" | "confluence" | "url";
 agent?: "codex" | "claude-code";
 model?: string;
 effort?: string;
 connection?: string;
 url?: string;
 repository?: string;
 branch?: string;
 path?: string;
}
export interface ConversionModelCatalog {
  agent: string;
  defaultModel?: string;
  defaultAvailable?: boolean;
  models: { id: string; name: string; efforts?: { id: string; name: string }[]; defaultEffort?: string }[];
}
export interface RepositoryConnection {
  id: string;
  name: string;
  provider: "github" | "gitlab";
  serverUrl: string;
  credentialType: string;
  tokenEnv?: string;
  account?: string;
  oauth?: { clientId: string; registration: "cimd" | "dcr" };
}

export interface OAuthCapabilities {
  available: boolean;
  cimd: boolean;
  dcr: boolean;
  registration?: "cimd" | "dcr";
  needsClientMetadataUrl?: boolean;
}

export interface SavedConnectionStatus {
  id: string;
  name: string;
  provider: string;
  serverUrl: string;
  credentialType: string;
  tokenEnv?: string;
  account?: string;
  status: "connected" | "disconnected" | "needs_sign_in" | "unavailable";
}

export interface OAuthSignInResult {
  id?: string;
  authorizationUrl?: string;
  status: string;
  connection?: RepositoryConnection | {id:string;name:string;provider:"confluence-cloud";serverUrl:string};
  source?: import("./imports").SourceDocument;
}

export async function connectWithOAuth(input: {provider:string;url:string;connection?:string;serverUrl?:string;clientMetadataUrl?:string}, signal:AbortSignal, onAuthorization:(url:string)=>void):Promise<OAuthSignInResult> {
  let id="", completed=false;
  try {
    // Retain the start response so Cancel can close a session created just
    // before an abort, even when its ID has not reached the UI yet.
    let result=await rulesRequest<OAuthSignInResult>("connections/oauth/start",input);
    id=result.id??"";
    if(!id||!result.authorizationUrl) throw new Error("Studio could not start sign-in. Try again.");
    if(signal.aborted) throw new DOMException("Canceled","AbortError");
    onAuthorization(result.authorizationUrl);
    while(result.status==="pending") {
      await new Promise<void>((resolve,reject)=>{
        const stop=()=>{window.clearTimeout(timer);signal.removeEventListener("abort",stop);reject(new DOMException("Canceled","AbortError"));};
        const timer=window.setTimeout(()=>{signal.removeEventListener("abort",stop);resolve();},1500);
        signal.addEventListener("abort",stop,{once:true});if(signal.aborted)stop();
      });
      result=await rulesRequest<OAuthSignInResult>("connections/oauth/poll",{id},signal);
    }
    if(result.status!=="complete"||!result.connection) throw new Error("Sign-in did not complete. Try again or use a token.");
    completed=true;return result;
  } finally {
    if(id&&!completed) await rulesRequest("connections/oauth/cancel",{id}).catch(()=>{});
    onAuthorization("");
  }
}
export interface RulesDocument {
 conversion?: Conversion;
 setup?: {
   status: string;
   message?: string;
   studioId: string;
   studioFolder: string;
   uiPath?: string;
   uiUrl?: string;
   credentialEnvironment?: string;
   lastFailure?: { code: string; message: string };
 };
 sourceConfig?: RulesSourceConfig;
 rulesSource?: {mode: "local" | "remote"; provider?: string; documentVersion?: number; conversionVersion?: number; documentHash?: string; url?: string; etag?: string; lastModified?: string; repository?: string; branch?: string; path: string; rulesCommit?: string; fetchedAt?: string};
 sourceError?: string;
 localHash?: string;

  yaml: string;
  path?: string;
  hash: string;
  exists: boolean;
  file?: {
    apiVersion: string;
    rules: Rule[];
    guidance?: {
      id: string;
      text: string;
      review?: "agent" | "human";
      relatedRules?: string[];
    }[];
  };
  diagnostics: { rule?: string; field: string; message: string }[];
}
export interface Conversion {
  original: string;
  yaml: string;
  status: string;
  issues: { kind: string; source: string; reason: string }[];
  diagnostics: RulesDocument["diagnostics"];
  units?: {
    id: string;
    line: number;
    start: number;
    end: number;
    text?: string;
  }[];
  requirements?: {
    unit: string;
    outcome: string;
    rules: string[] | null;
    guidance?: string[];
    uncovered: string[] | null;
    missing: string[] | null;
    unreadable?: string[];
    missingSources?: string[];
    relatedSources?: { unit: string; line: number; text: string }[];
    reason: string;
  }[];
  coverage?: {
    units: number;
    accounted: number;
    completeness: "accounted" | "partial";
    byOutcome: Record<string, number>;
    unreadableSources?: number;
  };
  attempts?: {
    batch: number;
    units: number;
    elapsedMs: number;
    status: string;
  }[];
}
export interface ConversionProgress {
  phase: string;
  completed: number;
  total: number;
}
interface ConversionJob {
  id: string;
  state: "running" | "stopping" | "completed" | "canceled";
  progress: ConversionProgress;
  status?: number;
  result?: unknown;
}

export async function conversionRequest<T>(
  action: "convert" | "source",
  input: unknown,
  signal: AbortSignal,
  onProgress: (progress: ConversionProgress) => void,
): Promise<T> {
  if (signal.aborted) throw new DOMException("Canceled", "AbortError");
  // Finish the short start request even if Cancel is clicked before the ID arrives.
  let job = await rulesRequest<ConversionJob>("jobs", { action, input });
  if (!job.id) throw new Error("Studio could not start conversion. Try again.");
  let cancelSent = false;
  async function requestJob(path: string, payload?: unknown, readSignal?: AbortSignal): Promise<ConversionJob> {
    for (let attempt = 0; ; attempt++) {
      const request = new AbortController();
      const abort = () => request.abort();
      const timer = window.setTimeout(abort, 30_000);
      readSignal?.addEventListener("abort", abort, { once: true });
      if (readSignal?.aborted) abort();
      try { return await rulesRequest<ConversionJob>(path, payload, request.signal); }
      catch (cause) {
        if (readSignal?.aborted) throw new DOMException("Canceled", "AbortError");
        if (attempt >= 2) {
          if (request.signal.aborted) throw new Error("Checking conversion progress took too long. Check the Studio connection and retry.");
          throw cause;
        }
        if (cause instanceof RulesRequestError && cause.status < 500) throw cause;
        await new Promise(resolve => window.setTimeout(resolve, 250 * (attempt + 1)));
      } finally {
        window.clearTimeout(timer);
        readSignal?.removeEventListener("abort", abort);
      }
    }
  }
  try { while (true) {
    if (!job.id || !["running", "stopping", "completed", "canceled"].includes(job.state) ||
        !job.progress || !Number.isInteger(job.progress.completed) || !Number.isInteger(job.progress.total)) {
      throw new Error("Studio returned incomplete conversion progress. Try again.");
    }
    if (signal.aborted && !cancelSent) {
      job = await requestJob(`jobs/cancel?id=${encodeURIComponent(job.id)}`, {});
      cancelSent = true;
    }
    onProgress(job.progress);
    if (job.state === "canceled") throw new DOMException("Canceled", "AbortError");
    if (job.state === "completed") {
      const response = job.result as { error?: string } | undefined;
      if (!response || !job.status || (job.status >= 400 && !(job.status === 422 && Array.isArray((response as {diagnostics?: unknown}).diagnostics)))) {
        throw new RulesRequestError(response?.error ?? "Conversion could not finish. Try again.", job.status ?? 500);
      }
      const value = response as Record<string, unknown>;
      if (typeof value.yaml !== "string" || !Array.isArray(value.diagnostics) ||
          (action === "source" ? typeof value.hash !== "string" || typeof value.exists !== "boolean"
            : typeof value.original !== "string" || typeof value.status !== "string" || !Array.isArray(value.issues))) {
        throw new Error("Studio returned an incomplete conversion result. Your document is still available; try again.");
      }
      return response as T;
    }
    await new Promise<void>(resolve => {
      const done = () => { window.clearTimeout(timer); signal.removeEventListener("abort", done); resolve(); };
      const timer = window.setTimeout(done, 1000);
      if (!cancelSent) signal.addEventListener("abort", done, { once: true });
      if (signal.aborted && !cancelSent) done();
    });
    try {
      job = await requestJob(`jobs?id=${encodeURIComponent(job.id)}`, undefined, cancelSent ? undefined : signal);
    } catch (cause) {
      if (!signal.aborted || cancelSent) throw cause;
    }
  } } catch (cause) {
    // A failed polling connection must not leave an unreachable conversion running.
    if (job.state !== "completed" && job.state !== "canceled")
      void requestJob(`jobs/cancel?id=${encodeURIComponent(job.id)}`, {}).catch(() => {});
    throw cause;
  }
}

export function conversionProgressText(progress: ConversionProgress | null): string {
  switch (progress?.phase) {
    case "classifying": return "Reading document requirements…";
    case "converting": return `${progress.completed} of ${progress.total} sections converted`;
    case "rewriting": return "Writing clear rules…";
    case "reviewing": return "Checking conditions, exceptions, and conflicts…";
    case "validating": return "Checking draft rules…";
    default: return "Reading document…";
  }
}
export class RulesRequestError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code?: string,
  ) {
    super(message);
    this.name = "RulesRequestError";
  }
}
export async function rulesRequest<T>(
  action = "",
  payload?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const request = new AbortController();
  const abort = () => request.abort();
  const path = action.split("?")[0];
  let timeout = 30_000;
  switch (path) {
    case "source":
    case "documents/connect":
    case "connections/save":
    case "connections/oauth/poll": timeout = 60_000; break;
    case "connections/oauth/start": timeout = 40_000; break;
    case "connections/oauth/discover": timeout = 25_000; break;
  }
  const deadline = window.setTimeout(abort, timeout);
  signal?.addEventListener("abort", abort, { once: true });
  if (signal?.aborted) abort();
  try {
    return await performRulesRequest<T>(action, payload, request.signal);
  } catch (cause) {
    if (request.signal.aborted && !signal?.aborted)
      throw new RulesRequestError("Studio took too long to respond. Try again.", 408);
    throw cause;
  } finally {
    window.clearTimeout(deadline);
    signal?.removeEventListener("abort", abort);
  }
}

async function performRulesRequest<T>(
  action = "",
  payload?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const response = await observerFetch(
    `/api/organization/rules${action ? `/${action}` : ""}`,
    payload === undefined
      ? signal ? { signal } : undefined
      : {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            "X-Obstudio-Browser-Request": "1",
          },
          body: JSON.stringify(payload),
          signal,
        },
  );
  let result: Record<string, unknown> | null;
  try {
    result = await response.json();
  } catch (cause) {
    if (cause instanceof Error && cause.name === "AbortError") throw cause;
    throw new RulesRequestError(
      "Studio could not read this response. Try again or reload Studio.",
      response.status,
    );
  }
  if (result === null || typeof result !== "object" || Array.isArray(result)) {
    if (response.ok && action === "conversion" && result === null) return null as T;
    throw new RulesRequestError(
      action === "conversion"
        ? "Studio returned an incomplete conversion. Your document is still available; try again."
        : "Studio returned an incomplete response. Try again.",
      response.status,
    );
  }
  if (!response.ok && !(response.status === 422 && Array.isArray(result.diagnostics)))
    throw new RulesRequestError(
      typeof result.error === "string" ? result.error : `Rules request failed (${response.status})`,
      response.status,
    );
  if (
    ["", "validate", "save", "source"].includes(action) &&
    (typeof result.yaml !== "string" ||
      typeof result.hash !== "string" ||
      typeof result.exists !== "boolean" ||
      !Array.isArray(result.diagnostics))
  )
    throw new RulesRequestError(
      "Studio returned an incomplete rules file. Try loading it again.",
      response.status,
    );
  if (
    (action === "conversion") &&
    (typeof result.yaml !== "string" ||
      typeof result.original !== "string" ||
      typeof result.status !== "string" ||
      !Array.isArray(result.issues) ||
      !Array.isArray(result.diagnostics))
  )
    throw new RulesRequestError(
      "Studio returned an incomplete conversion. Your document is still available; try again.",
      response.status,
    );
  return result as T;
}
