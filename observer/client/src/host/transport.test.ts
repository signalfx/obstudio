// @vitest-environment happy-dom

import { cloudInitializeHostRequestTimeoutMs, cloudHostRequestTimeoutMs, logsHostRequestTimeoutMs } from "../../../../shared/connection-limits.cjs";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  callObserverHostCloud,
  ObserverHostCloudRequestError,
  observerFetch,
  saveObserverFile,
  readObserverViewState,
  writeObserverViewState,
  subscribeObserverHostTelemetry,
} from "./transport";

type PostedMessage = {
  request?: {
    action?: string;
    body?: string;
    kind?: string;
    method?: string;
    path?: string;
    payload?: Record<string, unknown>;
  };
  requestId?: string;
  type?: string;
};

afterEach(() => {
  document.querySelector('meta[name="obstudio-host-capabilities"]')?.remove();
  vi.restoreAllMocks();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("Splunk Observability Studio host transport", () => {
  it("allows initialization to finish its refresh and credential-import budget", async () => {
    vi.useFakeTimers();
    const { posted } = installHost();
    const pending = callObserverHostCloud("initialize");
    const request = posted.at(-1);
    await vi.advanceTimersByTimeAsync(cloudInitializeHostRequestTimeoutMs - 1);
    respond(request, true, { status: disconnectedStatus() });
    expect(await pending).toEqual({ status: disconnectedStatus() });
    expect(posted.some((message) => message.type === "obstudio.host.cancel")).toBe(false);
  });

  it("routes logs settings through the IDE adapter without affecting unrelated requests after failure", async () => {
    const { posted } = installHost();
    const settings = observerFetch("/api/splunk/logs", {method:"POST",body:JSON.stringify({token:"synthetic-token",index:"studio"})});
    const request=posted.at(-1);
    expect(request?.request).toMatchObject({kind:"http",method:"POST",path:"/api/splunk/logs"});
    respond(request,true,{body:JSON.stringify({error:"HEC rejected token"}),status:502,statusText:"Bad Gateway"});
    expect((await settings).status).toBe(502);
    const health=observerFetch("/api/health");
    respond(posted.at(-1),true,{body:JSON.stringify({kind:"obstudio"}),status:200,statusText:"OK"});
    await expect((await health).json()).resolves.toEqual({kind:"obstudio"});
  });
  it.each(["", "/enabled", "/disconnect", "/refresh"])("waits for logs storage and reports an uncertain outcome without cancellation (%s)", async (suffix) => {
    vi.useFakeTimers();
    const { posted } = installHost();
    const pending = observerFetch(`/api/splunk/logs${suffix}`, { method: "POST", body: "{}" });
    const timedOut = expect(pending).rejects.toThrow(/Reload saved logs settings/);
    await vi.advanceTimersByTimeAsync(15_000);
    expect(posted).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(logsHostRequestTimeoutMs - 15_000);
    await timedOut;
    expect(posted.some((message) => message.type === "obstudio.host.cancel")).toBe(false);
    const health = observerFetch("/api/health");
    respond(posted.at(-1), true, { body: "{}", status: 200, statusText: "OK" });
    expect((await health).status).toBe(200);
  });

  it("stores recoverable UI drafts without replacing other host state", async () => {
    let state: unknown = { otherPanel: { enabled: true } };
    const api = { postMessage: vi.fn(), getState: () => state, setState: (value: unknown) => { state = value; } };
    vi.stubGlobal("acquireVsCodeApi", () => api);
    await writeObserverViewState("organization-rules-draft", { yaml: "draft" });
    expect(await readObserverViewState("organization-rules-draft")).toEqual({ yaml: "draft" });
    expect(state).toEqual({ otherPanel: { enabled: true }, "organization-rules-draft": { yaml: "draft" } });
    await writeObserverViewState("organization-rules-draft", null);
    expect(state).toEqual({ otherPanel: { enabled: true }, "organization-rules-draft": null });
  });
  it("removes original text and file bytes from legacy and new draft snapshots", async () => {
    const legacy = {
      version: 1, yaml: "draft", saved: "", savedHash: "",
      source: { format: "docx", data: "private-file-bytes" },
      conversion: { original: "private document text", issues: ["private excerpt"] },
    };
    const recovered = { version: 1, yaml: "draft", saved: "", savedHash: "", reviewDocument: true };
    let state: unknown = { otherPanel: true, "organization-rules-draft": legacy };
    const posted: PostedMessage[] = [];
    vi.stubGlobal("acquireVsCodeApi", () => ({
      postMessage: (value: PostedMessage) => posted.push(value),
      getState: () => state,
      setState: (next: unknown) => { state = next; },
    }));
    const meta = document.createElement("meta");
    meta.name = "obstudio-host-capabilities";
    meta.content = "view-state";
    document.head.append(meta);
    const read = readObserverViewState("organization-rules-draft");
    respond(posted.at(-1), true, legacy);
    expect(await read).toEqual(recovered);
    expect(state).toMatchObject({ otherPanel: true, "organization-rules-draft": recovered });
    expect(JSON.stringify(state)).not.toContain("private");
    const write = writeObserverViewState("organization-rules-draft", legacy);
    expect(posted.at(-1)?.request).toEqual({ kind: "view-state", key: "organization-rules-draft", state: recovered });
    respond(posted.at(-1), true, null);
    expect(await write).toBe(true);
    expect(JSON.stringify(state)).not.toContain("private");
  });
  it.each(["other-panel", 3, ["other-panel"]])("does not claim a draft was saved over an incompatible host snapshot (%j)", async state => {
    const setState = vi.fn();
    vi.stubGlobal("acquireVsCodeApi", () => ({ postMessage: vi.fn(), getState: () => state, setState }));
    expect(await writeObserverViewState("organization-rules-draft", { yaml: "draft" })).toBe(false);
    expect(setState).not.toHaveBeenCalled();
  });
  it("uses advertised persistent storage when the legacy snapshot is incompatible", async () => {
    const posted: PostedMessage[] = [];
    const setState = vi.fn();
    vi.stubGlobal("acquireVsCodeApi", () => ({ postMessage: (value: PostedMessage) => posted.push(value), getState: () => ["other-panel"], setState }));
    const meta = document.createElement("meta"); meta.name = "obstudio-host-capabilities"; meta.content = "view-state"; document.head.append(meta);
    const pending = writeObserverViewState("organization-rules-draft", { yaml: "draft" });
    respond(posted.at(-1), true, null);
    expect(await pending).toBe(true);
    expect(setState).not.toHaveBeenCalled();
  });
  it.each([
    [{ yaml: "new draft" }, null], [{ yaml: "new draft" }, { yaml: "old draft" }],
    [null, { yaml: "old draft" }],
  ])("recovers the newest fallback after a persistent write fails (%j)", async (value, stale) => {
    let state: unknown = { otherPanel: true };
    const posted: PostedMessage[] = [];
    const api = { postMessage: (m: PostedMessage) => posted.push(m), getState: () => state, setState: (next: unknown) => { state = next; } };
    vi.stubGlobal("acquireVsCodeApi", () => api);
    const meta = document.createElement("meta"); meta.name = "obstudio-host-capabilities"; meta.content = "view-state"; document.head.append(meta);
    const write = writeObserverViewState("organization-rules-draft", value);
    respond(posted.at(-1), false);
    expect(await write).toBe(true);
    vi.stubGlobal("acquireVsCodeApi", () => api);
    const count = posted.length;
    const read = readObserverViewState("organization-rules-draft");
    if (posted.length > count) respond(posted.at(-1), true, stale);
    expect(await read).toEqual(value);
    expect(state).toMatchObject({ otherPanel: true });
  });
  it("does not let an older write acknowledgement discard a newer fallback", async () => {
    let state: unknown = {};
    const posted: PostedMessage[] = [];
    vi.stubGlobal("acquireVsCodeApi", () => ({ postMessage: (m: PostedMessage) => posted.push(m), getState: () => state, setState: (next: unknown) => { state = next; } }));
    const meta = document.createElement("meta"); meta.name = "obstudio-host-capabilities"; meta.content = "view-state"; document.head.append(meta);
    const first = writeObserverViewState("organization-rules-draft", { yaml: "first" }); const firstRequest = posted.at(-1);
    const second = writeObserverViewState("organization-rules-draft", { yaml: "second" });
    respond(posted.at(-1), false); expect(await second).toBe(true);
    respond(firstRequest, true, null); expect(await first).toBe(true);
    const count = posted.length; const read = readObserverViewState("organization-rules-draft");
    if (posted.length > count) respond(posted.at(-1), true, { yaml: "first" });
    expect(await read).toEqual({ yaml: "second" });
  });
  it("uses persistent state after a confirmed write and keeps a newer write over an in-flight read", async () => {
    let state: unknown = {};
    const posted: PostedMessage[] = [];
    vi.stubGlobal("acquireVsCodeApi", () => ({ postMessage: (m: PostedMessage) => posted.push(m), getState: () => state, setState: (next: unknown) => { state = next; } }));
    const meta = document.createElement("meta"); meta.name = "obstudio-host-capabilities"; meta.content = "view-state"; document.head.append(meta);
    const write = writeObserverViewState("organization-rules-draft", { yaml: "first" });
    respond(posted.at(-1), true, null); await write;
    const confirmed = readObserverViewState("organization-rules-draft");
    respond(posted.at(-1), true, { yaml: "host update" });
    expect(await confirmed).toEqual({ yaml: "host update" });
    const reading = readObserverViewState("organization-rules-draft"); const readRequest = posted.at(-1);
    const newer = writeObserverViewState("organization-rules-draft", null);
    respond(posted.at(-1), true, null); await newer;
    respond(readRequest, true, { yaml: "old draft" });
    expect(await reading).toBeNull();
  });
  it("reports unsaved browser drafts instead of claiming recovery is available", async () => {
    expect(await writeObserverViewState("organization-rules-draft", {yaml:"uploaded draft"})).toBe(false);
    expect(await readObserverViewState("organization-rules-draft")).toBeUndefined();
    expect(await writeObserverViewState("organization-rules-draft", null)).toBe(true);
  });
  it.each(["get", "set"])("uses persistent storage when legacy %sState fails", async failing => {
    const posted: PostedMessage[] = [];
    vi.stubGlobal("acquireVsCodeApi", () => ({postMessage:(value:PostedMessage)=>posted.push(value), getState:()=>{if(failing==="get")throw Error("unavailable"); return {};}, setState:()=>{throw Error("unavailable");}}));
    const meta = document.createElement("meta"); meta.name="obstudio-host-capabilities"; meta.content="view-state"; document.head.append(meta);
    const pending = writeObserverViewState("organization-rules-draft", {yaml:"draft"});
    respond(posted.at(-1), true, null);
    expect(await pending).toBe(true);
  });
  it("isolates unavailable or failing draft storage from normal host requests", async () => {
    const posted: PostedMessage[] = [];
    vi.stubGlobal("acquireVsCodeApi", () => ({ postMessage: (m: PostedMessage) => posted.push(m), getState: () => { throw Error("storage unavailable"); }, setState: vi.fn() }));
    expect(await readObserverViewState("organization-rules-draft")).toBeUndefined();
    expect(await writeObserverViewState("organization-rules-draft", {})).toBe(false);
    const health = observerFetch("/api/health");
    respond(posted.at(-1), true, { body: "{}", status: 200, statusText: "OK" });
    expect((await health).status).toBe(200);
  });
  it("clears an oversized recovery snapshot instead of silently keeping an older draft", async () => {
    const { posted } = installHost();
    const meta = document.createElement("meta"); meta.name = "obstudio-host-capabilities"; meta.content = "view-state"; document.head.append(meta);
    const writing = writeObserverViewState("organization-rules-draft", {yaml: "x".repeat(3 * 1024 * 1024)});
    expect(posted.at(-1)?.request).toEqual({ kind: "view-state", key: "organization-rules-draft", state: null });
    respond(posted.at(-1), true, null);
    expect(await writing).toBe(false);
  });
  it("accepts the conversion job upload envelope and rejects oversized requests before waiting on the editor", async () => {
    const path = "/api/organization/rules/jobs";
    const { posted } = installHost();
    const input = {source:{content:"x".repeat(1024 * 1024)}};
    const body = JSON.stringify({ action: "convert", input });
    const pending = observerFetch(path, {method:"POST",body});
    expect(posted.at(-1)?.request?.body).toBe(body);
    respond(posted.at(-1),true,{status:200,statusText:"OK",body:"{}"});
    expect((await pending).status).toBe(200);
    await expect(observerFetch(path, {method:"POST",body:"x".repeat(2 * 1024 * 1024 + 1)})).rejects.toThrow("too large");
    const health = observerFetch("/api/health");
    respond(posted.at(-1),true,{status:200,statusText:"OK",body:"{}"});
    expect((await health).status).toBe(200);
  });
  it("downloads in a browser with the full content and delayed URL cleanup", async () => {
    vi.useFakeTimers();
    const createObjectURL = vi.fn((_blob: Blob) => "blob:rules");
    const revokeObjectURL = vi.fn();
    vi.stubGlobal("URL", class extends URL {
      static createObjectURL = createObjectURL;
      static revokeObjectURL = revokeObjectURL;
    });
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      expect(this.isConnected).toBe(true);
      expect(this.download).toBe("rules.yaml");
    });
    await expect(saveObserverFile("rules.yaml", "# unfinished draft\nrules: [")).resolves.toBe("started");
    expect(click).toHaveBeenCalledOnce();
    expect(await (createObjectURL.mock.calls[0][0] as Blob).text()).toBe("# unfinished draft\nrules: [");
    expect(revokeObjectURL).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1000);
    expect(revokeObjectURL).toHaveBeenCalledWith("blob:rules");
    expect(document.querySelector('a[download="rules.yaml"]')).toBeNull();
  });

  it("uses the native save adapter and distinguishes completion, cancellation, and failure", async () => {
    const { posted } = installHost();
    const meta = document.createElement("meta");
    meta.name = "obstudio-host-capabilities"; meta.content = "save-file"; document.head.append(meta);
    const saved = saveObserverFile("rules.yaml", "rules: []");
    const request = posted.at(-1);
    expect(request?.request).toEqual({kind:"save-file",fileName:"rules.yaml",content:"rules: []"});
    respond(request,true,{saved:true}); await expect(saved).resolves.toBe("saved");
    const cancelled = saveObserverFile("rules.yaml", "draft");
    respond(posted.at(-1),true,{saved:false}); await expect(cancelled).resolves.toBe("cancelled");
    const failed = saveObserverFile("rules.yaml", "draft");
    const failure = expect(failed).rejects.toThrow("The IDE request failed");
    respond(posted.at(-1),false); await failure;
    const health = observerFetch("/api/health");
    respond(posted.at(-1),true,{body:"{}",status:200,statusText:"OK"});
    expect((await health).status).toBe(200);
  });

  it("fails only the missing save capability while existing editor requests still work", async () => {
    const { posted } = installHost();
    await expect(saveObserverFile("rules.yaml", "draft")).rejects.toThrow("updated Studio extension");
    expect(posted).toHaveLength(0);
    const health = observerFetch("/api/health");
    respond(posted.at(-1),true,{body:"{}",status:200,statusText:"OK"});
    expect((await health).status).toBe(200);
  });
  it("gives connection setup and disconnect their longer deadline", async () => {
    vi.useFakeTimers();
    const { posted } = installHost();
    const connecting = observerFetch("/api/organization/rules/connections/save", { method: "POST" });
    const connectionRequest = posted.at(-1);
    const health = observerFetch("/api/health");
    const timeout = expect(health).rejects.toThrow();
    await vi.advanceTimersByTimeAsync(45_000);
    await timeout;
    respond(connectionRequest, true, { body: '{"id":"saved"}', status: 200, statusText: "OK" });
    expect(await (await connecting).json()).toEqual({ id: "saved" });
    const disconnecting = observerFetch("/api/organization/rules/connections/disconnect", { method: "POST" });
    const disconnectTimeout = expect(disconnecting).rejects.toThrow();
    await vi.advanceTimersByTimeAsync(60_001);
    await disconnectTimeout;
  });

  it("allows model discovery to use its backend budget and isolates a failure from other requests", async () => {
    vi.useFakeTimers();
    const { posted } = installHost();
    const models = observerFetch("/api/organization/rules/models", { method: "POST", body: JSON.stringify({agent:"codex"}) });
    const request = posted.at(-1);
    expect(request?.request?.path).toBe("/api/organization/rules/models");
    await vi.advanceTimersByTimeAsync(20_001);
    respond(request, true, { body: '{"agent":"codex","models":[]}', status: 200, statusText: "OK" });
    expect(await (await models).json()).toEqual({ agent:"codex", models:[] });
    const failing = observerFetch("/api/organization/rules/models", { method: "POST" });
    const rejected = expect(failing).rejects.toThrow();
    await vi.advanceTimersByTimeAsync(30_001); await rejected;
    const health = observerFetch("/api/health");
    respond(posted.at(-1), true, { body:"{}", status:200, statusText:"OK" });
    expect((await health).status).toBe(200);
  });

  it("keeps native fetch for the standalone browser", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response("browser", { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    const response = await observerFetch("/api/health");

    expect(await response.text()).toBe("browser");
    expect(fetchMock).toHaveBeenCalledWith("/api/health", undefined);
  });

  it("routes IDE HTTP through the extension host and reconstructs a Response", async () => {
    const { posted } = installHost();
    const pending = observerFetch("/api/validation/run", {
      body: JSON.stringify({ ignored: false }),
      method: "POST",
    });
    const request = posted.at(-1);
    expect(request).toMatchObject({
      request: {
        body: '{"ignored":false}',
        kind: "http",
        method: "POST",
        path: "/api/validation/run",
      },
      type: "obstudio.host.request",
    });

    respond(request, true, {
      body: JSON.stringify({ ok: true }),
      headers: { "content-type": "application/json" },
      status: 202,
      statusText: "Accepted",
    });

    const response = await pending;
    expect(response.status).toBe(202);
    expect(response.statusText).toBe("Accepted");
    await expect(response.json()).resolves.toEqual({ ok: true });
  });

  it("refuses HTTP methods the host does not forward", async () => {
    const { posted } = installHost();
    for (const method of ["PUT", "PATCH", "DELETE"]) {
      await expect(observerFetch("/api/config", { body: "{}", method })).rejects.toThrow(
        `Splunk Observability Studio host transport does not support ${method} requests.`,
      );
    }
    expect(posted).toHaveLength(0);
  });

  it("serves the Config tab's API calls through the host", async () => {
    const { posted } = installHost();

    const definitions = observerFetch("/api/config/definitions");
    expect(posted.at(-1)).toMatchObject({ request: { kind: "http", method: "GET", path: "/api/config/definitions" } });
    respond(posted.at(-1), true, {
      body: JSON.stringify({ type: "object", properties: {} }),
      headers: { "content-type": "application/json" },
      status: 200,
      statusText: "OK",
    });
    await expect((await definitions).json()).resolves.toEqual({ type: "object", properties: {} });

    const values = observerFetch("/api/config");
    expect(posted.at(-1)).toMatchObject({ request: { kind: "http", method: "GET", path: "/api/config" } });
    respond(posted.at(-1), true, {
      body: JSON.stringify({ telemetry: { enabled: true } }),
      headers: { "content-type": "application/json" },
      status: 200,
      statusText: "OK",
    });
    await expect((await values).json()).resolves.toEqual({ telemetry: { enabled: true } });

    const rejected = observerFetch("/api/config", {
      body: '{"telemetry":{"enabled":null}}',
      headers: { "Content-Type": "application/json" },
      method: "POST",
    });
    expect(posted.at(-1)).toMatchObject({
      request: { body: '{"telemetry":{"enabled":null}}', kind: "http", method: "POST", path: "/api/config" },
    });
    respond(posted.at(-1), true, {
      body: JSON.stringify({ error: "telemetry.enabled: null is not a valid value" }),
      headers: { "content-type": "application/json" },
      status: 400,
      statusText: "Bad Request",
    });
    const response = await rejected;
    expect(response.status).toBe(400);
    await expect(response.json()).resolves.toEqual({ error: "telemetry.enabled: null is not a valid value" });
  });

  it("sends bounded cloud actions and validates the host status", async () => {
    const { posted } = installHost();
    const pending = callObserverHostCloud("connect", {
      accessToken: "opaque-token",
      realm: "us1",
    });
    const request = posted.at(-1);
    expect(request).toMatchObject({
      request: {
        action: "connect",
        kind: "cloud",
        payload: { accessToken: "opaque-token", realm: "us1" },
      },
    });
    respond(request, true, { status: disconnectedStatus() });
    await expect(pending).resolves.toEqual({ status: disconnectedStatus() });

    const legacy = callObserverHostCloud("initialize");
    respond(posted.at(-1), true, { status: legacyDisconnectedStatus() });
    await expect(legacy).resolves.toEqual({ status: legacyDisconnectedStatus() });

    const logsStatus = { ...disconnectedStatus(), logs: { ...disconnectedStatus().metrics, configured: true, exportedItems: 4 } };
    const logs = callObserverHostCloud("initialize");
    respond(posted.at(-1), true, { status: logsStatus });
    await expect(logs).resolves.toEqual({ status: logsStatus });

    const invalidLogs = callObserverHostCloud("initialize");
    respond(posted.at(-1), true, { status: { ...logsStatus, logs: { exportedItems: "four" } } });
    await expect(invalidLogs).rejects.toThrow("invalid cloud response");

    for (const cloudVersion of [17, null, "invalid"]) {
      const invalidVersion = callObserverHostCloud("initialize");
      respond(posted.at(-1), true, { status: { ...disconnectedStatus(), cloudVersion } });
      await expect(invalidVersion).rejects.toThrow("invalid cloud response");
    }

    const invalid = callObserverHostCloud("initialize");
    respond(posted.at(-1), true, { status: { connected: "yes" } });
    await expect(invalid).rejects.toThrow("invalid cloud response");

    // An unrecognized value must not pass validation and end up truthy in the UI.
    const invalidProtocol = callObserverHostCloud("initialize");
    respond(posted.at(-1), true, {
      status: { ...disconnectedStatus(), registrationAndAuthProtocol: "cimd" },
    });
    await expect(invalidProtocol).rejects.toThrow("invalid cloud response");
  });

  it.each(["yes", "false", 1, null])("rejects malformed credential cleanup status from host mutations (%s)", async (cleanupPending) => {
    const { posted } = installHost();
    const pending = callObserverHostCloud("refresh");
    respond(posted.at(-1), true, { status: { ...disconnectedStatus(), cleanupPending } });
    await expect(pending).rejects.toThrow("invalid cloud response");
  });

  it("preserves allowlisted cloud failure metadata for outcome handling", async () => {
    const { posted } = installHost();
    const pending = callObserverHostCloud("create-free-account", {
      email: "person@example.com",
      firstName: "Example",
      lastName: "Person",
      region: "us",
      termsAccepted: true,
    });
    const request = posted.at(-1);
    if (!request?.requestId) throw new Error("host request was not posted");

    window.dispatchEvent(new MessageEvent("message", {
      data: {
        code: "outcome_unknown",
        error: "The upstream result could not be confirmed.",
        ok: false,
        requestId: request.requestId,
        retrySafe: false,
        type: "obstudio.host.response",
      },
    }));

    await expect(pending).rejects.toEqual(expect.objectContaining({
      code: "outcome_unknown",
      message: "The upstream result could not be confirmed.",
      name: "ObserverHostCloudRequestError",
      retrySafe: false,
    } satisfies Partial<ObserverHostCloudRequestError>));
  });

  it("cancels the host request when its AbortSignal is aborted", async () => {
    const { posted } = installHost();
    const controller = new AbortController();
    const pending = observerFetch("/api/query/stats", { signal: controller.signal });
    const request = posted.at(-1);

    controller.abort();

    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
    expect(posted.at(-1)).toEqual({
      requestId: request?.requestId,
      type: "obstudio.host.cancel",
    });
  });

  it("bounds the cloud wait without sending a cancellation or permitting an uncertain retry", async () => {
    vi.useFakeTimers();
    const { posted } = installHost();
    const pending = callObserverHostCloud("connect", {
      accessToken: "opaque-token",
      realm: "us1",
    });
    const request = posted.at(-1);
    const timedOut = expect(pending).rejects
      .toThrow(/Reload saved connection/);

    await vi.advanceTimersByTimeAsync(cloudHostRequestTimeoutMs);

    await timedOut;
    expect(posted.some((message) => message.type === "obstudio.host.cancel")).toBe(false);

    // A late completion is ignored because the caller must reload and reconcile.
    respond(request, true, { status: disconnectedStatus() });
  });

  it("subscribes to host telemetry and forwards pause, resume, and dispose", () => {
    const { posted } = installHost();
    const listener = vi.fn();
    const subscription = subscribeObserverHostTelemetry(listener);
    expect(subscription).not.toBeNull();
    expect(posted.at(-1)).toEqual({ command: "subscribe", type: "obstudio.host.telemetry" });

    window.dispatchEvent(new MessageEvent("message", {
      data: {
        message: { data: [], signal: "traces", type: "update" },
        type: "obstudio.host.telemetry-message",
      },
    }));
    expect(listener).toHaveBeenCalledWith({ data: [], signal: "traces", type: "update" });

    subscription?.pause();
    subscription?.resume();
    subscription?.dispose();
    expect(posted.slice(-3)).toEqual([
      { command: "pause", type: "obstudio.host.telemetry" },
      { command: "resume", type: "obstudio.host.telemetry" },
      { command: "unsubscribe", type: "obstudio.host.telemetry" },
    ]);
  });
});

function installHost(): { posted: PostedMessage[] } {
  const posted: PostedMessage[] = [];
  const acquire = vi.fn(() => ({
    postMessage(message: PostedMessage) {
      posted.push(message);
    },
  }));
  vi.stubGlobal("acquireVsCodeApi", acquire);
  return { posted };
}

function respond(request: PostedMessage | undefined, ok: boolean, result?: unknown): void {
  if (!request?.requestId) throw new Error("host request was not posted");
  window.dispatchEvent(new MessageEvent("message", {
    data: {
      ok,
      requestId: request.requestId,
      result,
      type: "obstudio.host.response",
    },
  }));
}

function disconnectedStatus() {
  return {
    registrationAndAuthProtocol: "NONE",
    connected: false,
    enabled: false,
    version: "V".repeat(43),
    metrics: {
      configured: false,
      enabled: false,
      exportedBatches: 0,
      exportedItems: 0,
      failedBatches: 0,
    },
    traces: {
      configured: false,
      enabled: false,
      exportedBatches: 0,
      exportedItems: 0,
      failedBatches: 0,
    },
  };
}

function legacyDisconnectedStatus() {
  const { registrationAndAuthProtocol: _registrationAndAuthProtocol, ...status } = disconnectedStatus();
  return status;
}
