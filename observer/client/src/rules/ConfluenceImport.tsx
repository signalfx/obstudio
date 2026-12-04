import { connectionMatchesLink, useRulesOAuth } from "./useRulesOAuth";
import React, { useEffect, useId, useRef, useState } from "react";
import { connectWithOAuth, rulesRequest, RulesRequestError, type ConversionProgress, type RulesSourceConfig, type SavedConnectionStatus } from "./api";
import { SavedConnections } from "./SavedConnection";
import { ConversionProgressView } from "./ConversionProgressView";
import { ModelSelector } from "./ModelSelector";
import { ConnectionDialog } from "./ConnectionDialog";
import { SignInHandoff } from "./SignInHandoff";
import type { SourceDocument } from "./imports";

interface DocumentConnection {
  id: string;
  name: string;
  provider: "confluence-cloud" | "confluence-datacenter";
  serverUrl: string;
  credentialType?: string;
}
interface SignIn {
  id?: string;
  authorizationUrl?: string;
  status: string;
  source?: SourceDocument;
  connection?: DocumentConnection;
}
function confluenceEdition(link: string): "cloud" | "datacenter" {
  try { return new URL(link).hostname.endsWith(".atlassian.net") ? "cloud" : "datacenter"; } catch { return "cloud"; }
}
export function ConfluenceImport({ onLoad, onRemote, config, reconnect, disconnected, onConnectionsChange, beforeLoad, onClose, onLoadingChange, busy = false, embedded = false }: {
  busy?: boolean;
  embedded?: boolean;
  onLoad?: (source: SourceDocument) => void;
  onRemote?: (config: RulesSourceConfig, signal?: AbortSignal, report?: (progress: ConversionProgress) => void) => Promise<void>;
  config?: RulesSourceConfig;
  reconnect?: SavedConnectionStatus | null;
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
  const [connection, setConnection] = useState(config?.provider === "confluence" ? config.connection ?? "" : "");
  const id = useId();
  const [authOpen, setAuthOpen] = useState(false);
  const [switchingAccount, setSwitchingAccount] = useState(false);
  const [connectionBusy, setConnectionBusy] = useState(false);
  const [connectionRevision, setConnectionRevision] = useState(0);
  const confirmed = useRef(false);
  const closeAfterAbort = useRef(false);
  const replacement = useRef("");
  const [token, setToken] = useState("");
  const [email, setEmail] = useState("");
  const [ready, setReady] = useState(false);
  const [cloudConfigured, setCloudConfigured] = useState(false);
  const [reconnectID, setReconnectID] = useState("");
  const [loading, setLoading] = useState(false);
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
  const [message, setMessage] = useState("");
  const [reload, setReload] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  const credentialControl = useRef<HTMLInputElement>(null);
  const abort = useRef<AbortController | null>(null);
  const signInID = useRef("");
  const inFlight = useRef(false);
  const mounted = useRef(true);
  useEffect(() => {
    if (restoreLink && !busy && !loading && !connectionBusy) { setRestoreLink(false); input.current?.focus(); }
  }, [restoreLink, busy, loading, connectionBusy]);
  useEffect(() => {
    mounted.current = true;
    input.current?.focus();
    return () => { mounted.current = false; abort.current?.abort(); };
  }, []);
  useEffect(() => {
    let current = true;
    setReady(false);
    rulesRequest<{ connections: DocumentConnection[]; cloudConfigured: boolean }>("documents/connections")
      .then(result => {
        if (!Array.isArray(result.connections)) throw new Error("Confluence connections could not be loaded.");
        if (current) { setConnections(result.connections); setCloudConfigured(result.cloudConfigured); setReady(true); setError(""); }
      }).catch(cause => { if (current) setError(cause instanceof Error ? cause.message : "Confluence connections could not be loaded."); });
    return () => { current = false; };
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
    if (connection === "signin" && !cloudConfigured && !checkingOAuth && !oauth?.available) {
      setConnection("new"); setMessage("Browser sign-in is unavailable for this link. Use an API token.");
      requestAnimationFrame(() => credentialControl.current?.focus());
    }
  }, [connection, cloudConfigured, checkingOAuth, oauth?.available]);
  const matchingConnections = connections.filter(item => connectionMatchesLink(item, `confluence-${provider}`, url));
  const selected = matchingConnections.find(item => item.id === connection);
  const reconnectHandled = useRef("");
  useEffect(() => {
    if (ready && reconnect && reconnectHandled.current !== reconnect.id) {
      reconnectHandled.current = reconnect.id; editConnection(reconnect);
    }
  }, [ready, reconnect]);
  useEffect(() => {
    if (authOpen && !connection && !checkingOAuth) setConnection(provider === "cloud" && (cloudConfigured || oauth?.available) ? "signin" : "new");
  }, [authOpen, connection, checkingOAuth, cloudConfigured, oauth?.available, provider]);
  const needsToken = connection === "new";
  const needsAPIToken = needsToken && provider === "cloud";
  const needsSignIn = connection === "signin";
  const unavailable = authOpen && Boolean(connection) && !selected && !needsToken && !needsSignIn;
  let destination = "";
  try { destination = new URL(url).origin; } catch { /* Show the edition until a URL is available. */ }
  function clearConnection() {
    setURL(""); setConnection(""); setToken(""); setEmail(""); setAuthOpen(false); setReconnectID("");
    setSwitchingAccount(false); setError(""); setMessage(""); replacement.current=""; confirmed.current=false;
    setRestoreLink(true);
    setNeedsConversion(false);
  }
  function editConnection(item: SavedConnectionStatus) {
    setSwitchingAccount(true); setError(""); setMessage(""); setToken(""); setEmail(""); setAuthOpen(true);
    const oauth = item.credentialType === "oauth-mcp" || item.provider === "confluence-cloud" && !item.credentialType;
    replacement.current = oauth ? "" : item.id;
    setReconnectID(oauth ? item.id : ""); setConnection(oauth ? "signin" : "new");
  }
  function closeConnectionDialog() {
    setAuthOpen(false); setToken(""); setEmail(""); setError(""); setMessage(""); confirmed.current = false;
    setSwitchingAccount(false); setReconnectID(""); replacement.current = "";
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
  return <form id={`${id}-form`} className={`rules-source-form rules-confluence-form${embedded ? " rules-confluence-embedded" : ""}`} aria-label={onRemote ? "Confluence rules source" : "Import Confluence page"} aria-hidden={authOpen || undefined} onSubmit={async event => {
    event.preventDefault();
    if (busy || connectionBusy || inFlight.current || !ready || (authOpen && checkingOAuth && !connection) || (onRemote && !authOpen && needsConversion && (!model || modelBlocked))) return;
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
      if (!authOpen && !chosen) { setConnection(""); setAuthOpen(true); return; }
      setLoading(true); started = true; onLoadingChange(true);
      let source: SourceDocument | undefined;
      let selectedID = chosen?.id;
      if (chosen && !onRemote) source = await rulesRequest<SourceDocument>("documents/load", { url, connection: chosen.id }, controller.signal);
      else if (needsToken) {
        const result = await rulesRequest<{ source: SourceDocument; connection: DocumentConnection }>("documents/connect", { url, token, ...(replacement.current ? { connection: replacement.current } : {}), ...(needsAPIToken ? { email, credentialType: "api-token" } : {}) }, controller.signal);
        source = result.source;
        selectedID = result.connection?.id;
        if (result.connection) { setConnections(items => [...items.filter(item => item.id !== result.connection.id), result.connection]); setConnection(result.connection.id); setToken(""); }
        setConnectionRevision(value=>value+1);
      } else if (needsSignIn) {
        stage = "signin";
        setSignInPending(true);
        if(oauth?.available){
          const result=await connectWithOAuth({provider:"confluence",url,...(reconnectID?{connection:reconnectID}:{})},controller.signal,setAuthorizationURL);
          if(!result.source||!result.connection||result.connection.provider!=="confluence-cloud")throw new Error("Atlassian did not confirm the page connection.");
          source=result.source;selectedID=result.connection.id;
          const saved=result.connection;
          setConnections(items=>[...items.filter(item=>item.id!==saved.id),saved]);setConnection(saved.id);
          setConnectionRevision(value=>value+1);
        }else{
        const start = await rulesRequest<SignIn>("documents/signin", { url, ...(reconnectID ? { connection: reconnectID } : {}) }, controller.signal);
        if (!start.id || !start.authorizationUrl) throw new Error("Studio could not start Atlassian sign-in. Try again.");
        signInID.current = start.id;
        setAuthorizationURL(start.authorizationUrl);
        // A normal HTTPS link works in both editor webviews and the web UI.
        let result: SignIn = start;
        while (result.status === "pending") {
          await new Promise<void>((resolve, reject) => {
            const done = () => { window.clearTimeout(timer); reject(new DOMException("Cancelled", "AbortError")); };
            const timer = window.setTimeout(() => { controller.signal.removeEventListener("abort", done); resolve(); }, 1500);
            controller.signal.addEventListener("abort", done, { once: true });
            if (controller.signal.aborted) done();
          });
          result = await rulesRequest<SignIn>("documents/poll", { id: start.id }, controller.signal);
        }
        if (result.status !== "complete" || !result.source) throw new Error("Atlassian sign-in did not complete. Connect again.");
        signInID.current = ""; source = result.source; selectedID = result.connection?.id;
        if (result.connection) { setConnections(items => [...items.filter(item => item.id !== result.connection!.id), result.connection!]); setConnection(result.connection.id); }
        setConnectionRevision(value=>value+1);
        setAuthorizationURL("");
        }
        setSignInPending(false);
        stage = "read";
      }
      if (onRemote) {
        if (!selectedID) throw new Error("Studio did not confirm the Confluence connection. Connect again.");
        if (needsConversion && (!model || modelBlocked)) { setAuthOpen(false); setMessage("Choose a model to convert this document."); return; }
        stage = needsConversion ? "conversion" : "read";
        setAuthOpen(false);
        setProgress(null); setStopping(false); setApplying(needsConversion);
        await onRemote({ mode: "remote", provider: "confluence", url, connection: selectedID, ...(needsConversion ? { agent, model, ...(effort ? { effort } : {}) } : {}) }, controller.signal, setProgress);
        if (mounted.current) { setToken(""); onClose(true); }
        return;
      } else if (!source || typeof source.content !== "string" || !source.content.trim() || typeof source.name !== "string") throw new Error("Confluence returned an incomplete document. Try again.");
      if (!controller.signal.aborted) { setToken(""); if (source && !onRemote) onLoad?.(source); onClose(true); }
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
        if (rejected && /sign.in|credential|token|HTTP 401|HTTP 403|access/i.test(message) && !/rate.limit|SSO|request limit/i.test(message)) {
          setAuthOpen(true);
          if (rejected.credentialType === "oauth-mcp" || rejected.provider === "confluence-cloud" && !rejected.credentialType) { setReconnectID(rejected.id); setConnection("signin"); }
          else { replacement.current = rejected.id; setConnection("new"); }
        }
        setError(message); setAuthorizationURL("");
      }
    } finally {
      if (signInID.current) {
        const id = signInID.current; signInID.current = "";
        await rulesRequest("documents/cancel", { id }).catch(() => {});
      }
      if (started) onLoadingChange(false); inFlight.current = false;
      if (closeAfterAbort.current) { closeAfterAbort.current = false; closeConnectionDialog(); }
      if (mounted.current) { setAuthorizationURL(""); setSignInPending(false); setLoading(false); setApplying(false); setStopping(false); }
      abort.current = null;
    }
  }}>
    {!embedded && <h2>Import Confluence page</h2>}
    {!embedded && <div className="rules-provider-connections"><SavedConnections compact ids={connections.map(item=>item.id)} revision={connectionRevision} busy={loading || busy || connectionBusy} onDisconnected={clearConnection} onLoadingChange={value=>{setConnectionBusy(value);onLoadingChange(value);}} /></div>}
    <div className="rules-source-url"><label className="rules-field">Page URL
      <input ref={input} type="url" required value={url} disabled={loading || busy || connectionBusy} aria-describedby={onRemote ? `${id}-refresh` : undefined} placeholder="https://your-site.atlassian.net/wiki/spaces/SPACE/pages/123/Page" onChange={event => {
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
    {onRemote && <p id={`${id}-refresh`} className="rules-file-help">Fetches the page before each run.</p>}</div>
    {onRemote && needsConversion && <div className="rules-confluence-agent"><label className="rules-field">Coding agent
      <select ref={agentControl} value={agent} disabled={loading || busy} onChange={event => { setAgent(event.target.value as "codex" | "claude-code"); setError(""); }}>
        <option value="codex">Codex</option><option value="claude-code">Claude Code</option>
      </select>
    </label>
    <ModelSelector agent={agent} value={model} effort={effort} onEffortChange={value => { setEfforts(current => ({ ...current, [effortKey]: value })); setError(""); }} disabled={loading || busy} onBlockedChange={setModelBlocked} onChange={value => { setModels(current => ({ ...current, [agent]: value })); setError(""); }} /></div>}
    {applying && <ConversionProgressView progress={progress} elapsed={elapsed} stopping={stopping} />}
    {!authOpen && message && <p role="status" className="rules-file-help">{message}</p>}
    {!authOpen && error && <p role="alert" className="rules-error">{error}</p>}
    {!ready && error && <button type="button" onClick={() => setReload(value => value + 1)}>Retry connections</button>}
    <div className="rules-source-actions">
      <button ref={cancelControl} type="button" disabled={connectionBusy} aria-disabled={stopping || connectionBusy} onClick={() => void cancel()}>{applying ? "Cancel conversion" : "Cancel"}</button>
      {!applying && <button ref={submitControl} type="submit" className="rules-save" disabled={(busy && !loading) || connectionBusy || !ready || (Boolean(onRemote) && needsConversion && (!model || modelBlocked))} aria-disabled={loading || busy || connectionBusy} aria-busy={loading}>
        {loading ? "Reading page…" : onRemote ? needsConversion ? "Convert and load" : "Load rules" : "Load document"}
      </button>}
    </div>
    {authOpen && <ConnectionDialog busy={loading} provider="Confluence" server={destination} onCancel={cancelConnection}>
      <p className="rules-file-help">{switchingAccount && needsSignIn ? "Choose another account in your browser. You may need to sign out there first." : "Connect to read this page."}</p>
      {error && <p role="alert" className="rules-error">{error}</p>}
      {matchingConnections.length > 0 && <label className="rules-field">Saved connection
        <select value={selected?.id ?? ""} disabled={loading || busy} onChange={event => { replacement.current=""; setReconnectID(""); setConnection(event.target.value || (cloudConfigured || oauth?.available ? "signin" : "new")); setToken(""); setEmail(""); setError(""); setMessage(""); }}>
          <option value="">New connection</option>
          {matchingConnections.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
        </select>
      </label>}
      {checkingOAuth && (!connection || needsSignIn) ? <p role="status">Checking sign-in options…</p> : <>
    {needsToken && <fieldset className="rules-connection-fields" disabled={loading || busy} aria-label="Connection credentials">
      <p className="rules-token-destination">Confluence {provider === "cloud" ? "Cloud" : "Data Center"}{destination && ` · ${destination}`}</p>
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
        <div className="rules-source-actions">
          <button type="button" onClick={cancelConnection}>Cancel</button>
          {connection && !(needsSignIn && checkingOAuth) && <button type="submit" form={`${id}-form`} className="rules-save" disabled={loading || busy || unavailable || (needsSignIn && !cloudConfigured && !oauth?.available)} aria-busy={loading}>
            {loading ? signInPending ? "Starting sign-in…" : "Connecting…" : needsSignIn ? "Sign in with Atlassian" : selected ? "Use connection" : "Connect and load"}
          </button>}
        </div>
        {!loading && provider === "cloud" && (cloudConfigured || oauth?.available) && <button type="button" className="rules-connection-alternative" onClick={() => { setConnection(needsSignIn ? "new" : "signin"); setToken(""); setEmail(""); setError(""); setMessage(""); }}>{needsSignIn ? "Use API token" : "Sign in with browser instead"}</button>}
      </>}
    </ConnectionDialog>}

  </form>;
}
