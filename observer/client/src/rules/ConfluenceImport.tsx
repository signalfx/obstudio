import { connectionMatchesLink, useRulesOAuth } from "./useRulesOAuth";
import React, { useEffect, useId, useRef, useState } from "react";
import { connectWithOAuth, rulesRequest, RulesRequestError, type ConversionProgress, type RulesSourceConfig } from "./api";
import { ConversionProgressView } from "./ConversionProgressView";
import { ModelSelector } from "./ModelSelector";
import { ConnectionDialog } from "./ConnectionDialog";
import { SignInHandoff } from "./SignInHandoff";

interface DocumentConnection {
  id: string;
  name: string;
  provider: "confluence-cloud" | "confluence-datacenter";
  serverUrl: string;
  credentialType?: string;
}
function confluenceEdition(link: string): "cloud" | "datacenter" {
  try { return new URL(link).hostname.endsWith(".atlassian.net") ? "cloud" : "datacenter"; } catch { return "cloud"; }
}
export function ConfluenceImport({ onRemote, config, disconnected, onConnectionsChange, beforeLoad, onClose, onLoadingChange, busy = false, requestConnection = false }: {
  requestConnection?: boolean;
  busy?: boolean;
  onRemote: (config: RulesSourceConfig, signal?: AbortSignal, report?: (progress: ConversionProgress) => void) => Promise<void>;
  config?: RulesSourceConfig;
  disconnected?: {id:string;sequence:number} | null;
  onConnectionsChange?(connections: DocumentConnection[]): void;
  beforeLoad(): boolean | Promise<boolean>;
  onClose(loaded?: boolean): void;
  onLoadingChange(loading: boolean): void;
}) {
  const [url, setURL] = useState(config?.provider === "confluence" ? config.url ?? "" : "");
  const [agent, setAgent] = useState<"codex" | "claude-code">(config?.agent ?? "codex");
  const [models, setModels] = useState<Record<string, string>>({ [config?.agent ?? "codex"]: config?.model ?? "" });
  const [efforts, setEfforts] = useState<Record<string, string>>(config?.agent ? { [`${config.agent}:${config.model ?? ""}`]: config.effort ?? "" } : {});
  const [modelBlocked, setModelBlocked] = useState(true);
  const [needsConversion, setNeedsConversion] = useState(config?.provider === "confluence" && Boolean(config.agent));
  const agentControl = useRef<HTMLSelectElement>(null);
  const model = models[agent] ?? "";
  const effortKey = `${agent}:${model}`;
  const effort = efforts[effortKey] ?? efforts[`${agent}:`] ?? "";
  const [connections, setConnections] = useState<DocumentConnection[]>([]);
  const [connection, setConnection] = useState(!requestConnection && config?.provider === "confluence" ? config.connection ?? "" : "");
  const id = useId();
  const [authOpen, setAuthOpen] = useState(false);
  const confirmed = useRef(false);
  const beforeLoadRef = useRef(beforeLoad);
  beforeLoadRef.current = beforeLoad;
  const requestedConnection = useRef(false);
  const closeAfterAbort = useRef(false);
  const replacement = useRef("");
  const [token, setToken] = useState("");
  const [email, setEmail] = useState("");
  const [ready, setReady] = useState(false);
  const [reconnectID, setReconnectID] = useState("");
  const [loading, setLoading] = useState(false);
  useEffect(() => {
    if (!authOpen && !loading) confirmed.current = false;
  });
  const [applying, setApplying] = useState(false);
  const [signInPending, setSignInPending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [progress, setProgress] = useState<ConversionProgress | null>(null);
  const [elapsed, setElapsed] = useState(0);
  const cancelControl = useRef<HTMLButtonElement>(null);
  const [restoreLink, setRestoreLink] = useState(false);
  const submitControl = useRef<HTMLButtonElement>(null);
  const restoreSubmit = useRef(false);
  useEffect(() => {
    if (!loading && !authOpen && restoreSubmit.current) {
      restoreSubmit.current = false;
      submitControl.current?.focus();
    }
  }, [loading, authOpen]);
  useEffect(() => {
    if (!applying) return;
    const started = Date.now();
    setElapsed(0);
    cancelControl.current?.focus();
    const timer = window.setInterval(() => setElapsed(Math.floor((Date.now() - started) / 1000)), 1000);
    return () => window.clearInterval(timer);
  }, [applying]);
  const [authorizationURL, setAuthorizationURL] = useState("");
  const [error, setError] = useState("");
  const [connectionsError, setConnectionsError] = useState("");
  const [message, setMessage] = useState("");
  const [reload, setReload] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  const credentialControl = useRef<HTMLInputElement>(null);
  const abort = useRef<AbortController | null>(null);
  const inFlight = useRef(false);
  const mounted = useRef(true);
  useEffect(() => {
    if (restoreLink && !busy && !loading) { setRestoreLink(false); input.current?.focus(); }
  }, [restoreLink, busy, loading]);
  useEffect(() => {
    mounted.current = true;
    input.current?.focus();
    return () => { mounted.current = false; abort.current?.abort(); };
  }, []);
  useEffect(() => {
    if (!requestConnection || !ready || requestedConnection.current) return;
    requestedConnection.current = true;
    let current = true;
    void Promise.resolve().then(() => beforeLoadRef.current()).then(approved => {
      if (current && approved) { confirmed.current = true; setAuthOpen(true); }
    }).catch(cause => { if (current) setError(cause instanceof Error ? cause.message : "The connection could not be opened."); });
    return () => { current = false; };
  }, [requestConnection, ready]);
  useEffect(() => {
    let current = true;
    const request = new AbortController();
    const deadline = window.setTimeout(() => request.abort(), 8000);
    setReady(false);
    setConnectionsError("");
    rulesRequest<{ connections: DocumentConnection[] }>("documents/connections", undefined, request.signal)
      .then(result => {
        if (!Array.isArray(result.connections)) throw new Error("Confluence connections could not be loaded.");
        if (current) setConnections(result.connections);
      }).catch(cause => { if (current) setConnectionsError(request.signal.aborted ? "Loading Confluence connections took too long. Try again." : cause instanceof Error ? cause.message : "Confluence connections could not be loaded."); })
      .finally(() => { window.clearTimeout(deadline); if (current) setReady(true); });
    return () => { current = false; window.clearTimeout(deadline); request.abort(); };
  }, [reload]);
  useEffect(() => { onConnectionsChange?.(connections); }, [connections, onConnectionsChange]);
  const clearedConnection = useRef(0);
  useEffect(() => {
    if (disconnected && clearedConnection.current !== disconnected.sequence && !busy && !loading) {
      clearedConnection.current = disconnected.sequence; clearConnection();
    }
  }, [disconnected, busy, loading]);
  const provider = confluenceEdition(url);
  const { oauth, checking: checkingOAuth } = useRulesOAuth("confluence", url, undefined, authOpen && provider === "cloud");
  useEffect(() => {
    if (connection === "signin" && !checkingOAuth && !oauth?.available) {
      setConnection("new"); setMessage("Browser sign-in is unavailable for this link. Use an API token.");
      requestAnimationFrame(() => credentialControl.current?.focus());
    }
  }, [connection, checkingOAuth, oauth?.available]);
  const matchingConnections = connections.filter(item => connectionMatchesLink(item, `confluence-${provider}`, url));
  const selected = matchingConnections.find(item => item.id === connection);
  useEffect(() => {
    if (authOpen && !connection && !checkingOAuth) setConnection(provider === "cloud" && oauth?.available ? "signin" : "new");
  }, [authOpen, connection, checkingOAuth, oauth?.available, provider]);
  const needsToken = connection === "new";
  const needsAPIToken = needsToken && provider === "cloud";
  const needsSignIn = connection === "signin";
  const unavailable = authOpen && Boolean(connection) && !selected && !needsToken && !needsSignIn;
  let destination = "";
  try { destination = new URL(url).origin; } catch { /* Show the edition until a URL is available. */ }
  function clearConnection() {
    setURL(""); setConnection(""); setToken(""); setEmail(""); setAuthOpen(false); setReconnectID("");
    setError(""); setMessage(""); replacement.current=""; confirmed.current=false;
    setRestoreLink(true);
    setNeedsConversion(false);
  }
  function closeConnectionDialog() {
    setAuthOpen(false); setToken(""); setEmail(""); setError(""); setMessage(""); confirmed.current = false;
    setReconnectID(""); replacement.current = "";
    setConnection(config?.provider === "confluence" ? config.connection ?? "" : "");
    restoreSubmit.current = true;
    submitControl.current?.focus();
  }
  function cancelConnection() {
    if (loading) { closeAfterAbort.current = true; setStopping(true); abort.current?.abort(); }
    else closeConnectionDialog();
  }
  async function cancel() {
    if (stopping) return;
    if (loading) {
      setStopping(true);
      abort.current?.abort();
      return;
    }
    onClose(false);
  }
  return <form id={`${id}-form`} className="rules-source-form rules-confluence-form rules-confluence-embedded" aria-label="Confluence rules source" aria-hidden={authOpen || undefined} onSubmit={async event => {
    event.preventDefault();
    if (busy || inFlight.current || !ready || (authOpen && checkingOAuth && !connection) || (!authOpen && needsConversion && (!model || modelBlocked))) return;
    inFlight.current = true; setError(""); setMessage("");
    const controller = new AbortController(); abort.current = controller;
    let started = false;
    let attemptedConnection: DocumentConnection | undefined;
    let stage: "signin" | "read" | "conversion" = "read";
    try {
      if (!confirmed.current && !await beforeLoad()) return;
      confirmed.current = true;
      if (controller.signal.aborted) return;
      const chosen = selected ?? (!authOpen && matchingConnections.length === 1 ? matchingConnections[0] : undefined);
      attemptedConnection = chosen;
      setLoading(true); started = true; onLoadingChange(true);
      let selectedID = chosen?.id;
      if (needsToken) {
        const result = await rulesRequest<{ connection: DocumentConnection }>("documents/connect", { url, token, ...(replacement.current ? { connection: replacement.current } : {}), ...(needsAPIToken ? { email, credentialType: "api-token" } : {}) }, controller.signal);
        selectedID = result.connection?.id;
        if (result.connection) { setConnections(items => [...items.filter(item => item.id !== result.connection.id), result.connection]); setConnection(result.connection.id); setToken(""); }
      } else if (needsSignIn) {
        stage = "signin";
        setSignInPending(true);
        if (!oauth?.available) throw new Error("Browser sign-in is unavailable for this link. Use an API token.");
        const result = await connectWithOAuth({ provider: "confluence", url, ...(reconnectID ? { connection: reconnectID } : {}) }, controller.signal, setAuthorizationURL);
        if (!result.source || !result.connection || result.connection.provider !== "confluence-cloud") throw new Error("Atlassian did not confirm the page connection.");
        selectedID = result.connection.id;
        const saved = result.connection;
        setConnections(items => [...items.filter(item => item.id !== saved.id), saved]);
        setConnection(saved.id);
        setSignInPending(false);
        stage = "read";
      }
      if (authOpen && !selectedID) throw new Error("Studio did not confirm the Confluence connection. Connect again.");
      if (needsConversion && (!model || modelBlocked)) { setAuthOpen(false); setMessage("Choose a model to convert this document."); return; }
      stage = needsConversion ? "conversion" : "read";
      setAuthOpen(false);
      setProgress(null); setStopping(false); setApplying(needsConversion);
      await onRemote({ mode: "remote", provider: "confluence", url, ...(selectedID ? {connection: selectedID} : {}), ...(needsConversion ? { agent, model, ...(effort ? { effort } : {}) } : {}) }, controller.signal, setProgress);
      if (mounted.current) { setToken(""); onClose(true); }
    } catch (cause) {
      if (cause instanceof DOMException && cause.name === "AbortError" && mounted.current) {
        setMessage(stage === "signin" ? "Sign-in cancelled." : stage === "conversion" ? "Conversion stopped. You can retry." : "Loading stopped. You can retry.");
        restoreSubmit.current = true;
      }
      else if (mounted.current) {
        if (cause instanceof RulesRequestError && cause.code === "needs_conversion") {
          setNeedsConversion(true); setAuthOpen(false); setError(""); setMessage("");
          requestAnimationFrame(() => agentControl.current?.focus());
          return;
        }
        const message = cause instanceof Error ? cause.message : "Confluence page could not be loaded.";
        const rejected = attemptedConnection ?? selected;
        const missingOrDenied = cause instanceof RulesRequestError && cause.code === "not_found_or_denied";
        const setupRequired = cause instanceof RulesRequestError && (["needs_connection", "needs_credential"].includes(cause.code ?? "") || !rejected && (cause.code === "access_denied" || missingOrDenied));
        if (setupRequired) {
          setAuthOpen(true); setConnection("");
          const existing = cause.code === "needs_credential" ? rejected : undefined;
          if (cause.code === "needs_connection" && rejected) setConnections(items => items.filter(item => item.id !== rejected.id));
          setReconnectID(existing && (existing.credentialType?.startsWith("oauth") || existing.provider === "confluence-cloud" && !existing.credentialType) ? existing.id : "");
          replacement.current = existing && !existing.credentialType?.startsWith("oauth") ? existing.id : "";
        } else if (rejected && !missingOrDenied && /sign.in|credential|token|HTTP 401|HTTP 403|access/i.test(message) && !/rate.limit|SSO|request limit/i.test(message)) {
          setAuthOpen(true);
          if (rejected.credentialType === "oauth-mcp" || rejected.provider === "confluence-cloud" && !rejected.credentialType) { setReconnectID(rejected.id); setConnection("signin"); }
          else { replacement.current = rejected.id; setConnection("new"); }
        }
        setError(setupRequired && !missingOrDenied ? "" : message); setAuthorizationURL("");
      }
    } finally {
      if (started) onLoadingChange(false); inFlight.current = false;
      if (closeAfterAbort.current) { closeAfterAbort.current = false; closeConnectionDialog(); }
      if (mounted.current) { setAuthorizationURL(""); setSignInPending(false); setLoading(false); setApplying(false); setStopping(false); }
      abort.current = null;
    }
  }}>
    <div className="rules-source-url"><label className="rules-field">Page URL
      <input ref={input} type="url" required value={url} disabled={loading || busy} aria-describedby={`${id}-refresh`} placeholder="https://your-site.atlassian.net/wiki/spaces/SPACE/pages/123/Page" onChange={event => {
        const value = event.target.value; confirmed.current = false; replacement.current = ""; setAuthOpen(false); setURL(value); setError(""); setMessage(""); setReconnectID(""); setNeedsConversion(false);
        try {
          const page = new URL(value);
          const previous = new URL(url);
          if (page.origin !== previous.origin) { setConnection(""); setToken(""); setEmail(""); }
        } catch { /* Validate a complete link on submit. */ }
        if (confluenceEdition(value) !== provider) { setConnection(""); setToken(""); setEmail(""); }
        if (selected) { try { if (new URL(value).origin !== new URL(selected.serverUrl).origin) { setConnection(""); setToken(""); setEmail(""); } } catch { /* Keep selection while typing. */ } }
      }} />
    </label>
    <p id={`${id}-refresh`} className="rules-file-help">Fetches the page before each run.</p></div>
    {needsConversion && <div className="rules-confluence-agent"><label className="rules-field">Coding agent
      <select ref={agentControl} value={agent} disabled={loading || busy} onChange={event => { setAgent(event.target.value as "codex" | "claude-code"); setError(""); }}>
        <option value="codex">Codex</option><option value="claude-code">Claude Code</option>
      </select>
    </label>
    <ModelSelector agent={agent} value={model} effort={effort} onEffortChange={value => { setEfforts(current => ({ ...current, [effortKey]: value })); setError(""); }} disabled={loading || busy} onBlockedChange={setModelBlocked} onChange={value => { setModels(current => ({ ...current, [agent]: value })); setError(""); }} /></div>}
    {applying && <ConversionProgressView progress={progress} elapsed={elapsed} stopping={stopping} />}
    {!authOpen && message && <p role="status" className="rules-file-help">{message}</p>}
    {!authOpen && error && <p role="alert" className="rules-error">{error}</p>}
    {!authOpen && connectionsError && <div>
      <p role="alert" className="rules-error">{connectionsError}</p>
      <button type="button" disabled={loading || busy} onClick={() => setReload(value => value + 1)}>Retry connections</button>
    </div>}
    <div className="rules-source-actions">
      <button ref={cancelControl} type="button" aria-disabled={stopping} onClick={() => void cancel()}>{applying ? "Cancel conversion" : "Cancel"}</button>
      {!applying && <button ref={submitControl} type="submit" className="rules-save" disabled={(busy && !loading) || !ready || (needsConversion && (!model || modelBlocked))} aria-disabled={loading || busy} aria-busy={loading}>
        {loading ? "Reading page…" : needsConversion ? "Convert and load" : "Load rules"}
      </button>}
    </div>
    {authOpen && <ConnectionDialog busy={loading} provider="Confluence" server={destination} onCancel={cancelConnection}>
      {error && <p role="alert" className="rules-error">{error}</p>}
      {matchingConnections.length > 0 && <label className="rules-field">Saved connection
        <select value={selected?.id ?? ""} disabled={loading || busy} onChange={event => { replacement.current=""; setReconnectID(""); setConnection(event.target.value || (oauth?.available ? "signin" : "new")); setToken(""); setEmail(""); setError(""); setMessage(""); }}>
          <option value="">New connection</option>
          {matchingConnections.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
        </select>
      </label>}
      {checkingOAuth && (!connection || needsSignIn) ? <p role="status">Checking sign-in options…</p> : <>
    {needsToken && <fieldset className="rules-connection-fields" disabled={loading || busy} aria-label="Connection credentials">
      {needsAPIToken && <label className="rules-field">Atlassian email
        <input ref={credentialControl} form={`${id}-form`} type="email" required autoComplete="username" value={email} onChange={event => setEmail(event.target.value)} />
      </label>}
      <label className="rules-field">{needsAPIToken ? "API token" : "Personal access token"}
        <input ref={needsAPIToken ? undefined : credentialControl} form={`${id}-form`} required type="password" autoComplete="off" value={token} onChange={event => setToken(event.target.value)} />
      </label>
      {needsAPIToken && <a href="https://id.atlassian.com/manage-profile/security/api-tokens" target="_blank" rel="noopener noreferrer">Create API token</a>}
    </fieldset>}
        {unavailable && <p role="alert" className="rules-error">Choose a saved connection or reconnect.</p>}
        {message && <p role="status" className="rules-file-help">{message}</p>}
      </>}
      {signInPending && authorizationURL ? <SignInHandoff url={authorizationURL} provider="Atlassian" stopping={stopping} onCancel={() => void cancel()} /> : <>
        <div className={`rules-source-actions${needsSignIn ? " rules-auth-choices" : ""}`}>
          {!needsSignIn && <button type="button" onClick={cancelConnection}>Cancel</button>}
          {connection && !(needsSignIn && checkingOAuth) && <button type="submit" form={`${id}-form`} className="rules-save" disabled={loading || busy || unavailable || (needsSignIn && !oauth?.available)} aria-busy={loading}>
            {loading ? signInPending ? "Starting sign-in…" : "Connecting…" : needsSignIn ? "Sign in with Atlassian" : selected ? "Use connection" : "Connect and load"}
          </button>}
          {!loading && needsSignIn && provider === "cloud" && oauth?.available && <button type="button" className="rules-token-choice" onClick={() => { setConnection("new"); setToken(""); setEmail(""); setError(""); setMessage(""); requestAnimationFrame(() => credentialControl.current?.focus()); }}>Use API token</button>}
          {needsSignIn && <button type="button" onClick={cancelConnection}>Cancel</button>}
        </div>
        {!loading && (needsToken || selected) && provider === "cloud" && oauth?.available && <button type="button" className="rules-connection-alternative" onClick={() => { setConnection("signin"); setToken(""); setEmail(""); setError(""); setMessage(""); }}>Sign in with Atlassian</button>}
      </>}
    </ConnectionDialog>}

  </form>;
}
