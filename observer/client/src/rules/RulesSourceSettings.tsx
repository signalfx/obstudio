import React, { useCallback, useEffect, useId, useRef, useState } from "react";
import { connectionMatchesLink, useRulesOAuth } from "./useRulesOAuth";
import { ConnectionDialog } from "./ConnectionDialog";
import { ConfluenceImport } from "./ConfluenceImport";
import { ModelSelector } from "./ModelSelector";
import { ConversionProgressView } from "./ConversionProgressView";
import { SignInHandoff } from "./SignInHandoff";
import { SavedConnections } from "./SavedConnection";
import { connectWithOAuth, rulesRequest, RulesRequestError, type ConversionProgress, type RepositoryConnection, type RulesDocument, type RulesSourceConfig, type SavedConnectionStatus } from "./api";

function connectionDefaults(link: string, fallbackProvider: "github" | "gitlab" = "github") {
  let server = fallbackProvider === "gitlab" ? "https://gitlab.com" : "https://github.com";
  let provider: "github" | "gitlab" = fallbackProvider;
  try {
    const url = new URL(link);
    provider = url.pathname.includes("/-/") || url.pathname.includes("/api/v4/") || url.hostname.includes("gitlab") ? "gitlab" : "github";
    server = url.origin;
    const prefix = url.pathname.split(/\/api\/v[34](?:\/|$)/)[0];
    if (prefix !== url.pathname) server += prefix;
    if (["api.github.com", "raw.githubusercontent.com"].includes(url.hostname)) server = "https://github.com";
  } catch { /* The URL field reports incomplete links. */ }
  return { server, provider };
}
function rulesFileName(link: string) {
  try {
    const path = decodeURIComponent(new URL(link).pathname).replace(/\/raw$/, "");
    return path.split("/").filter(Boolean).at(-1) || "rules.yaml";
  } catch { return "rules.yaml"; }
}

function canOverrideServer(server: string) {
  const host = new URL(server).hostname;
  return host !== "github.com" && host !== "gitlab.com" && !host.endsWith(".ghe.com");
}

export function RulesSourceSettings({ document, busy, onSelect, beforeSelect, onLoadingChange, onModeChange, actions, onChooseFile }: {
  actions?: React.ReactNode;
  onChooseFile?: () => void;
  onModeChange?: (mode: "local" | "remote") => void;
  document: RulesDocument | null;
  busy: boolean;
  onSelect: (config: RulesSourceConfig, signal?: AbortSignal, report?: (progress: ConversionProgress) => void) => void | Promise<void>;
  beforeSelect?: () => boolean | Promise<boolean>;
  onLoadingChange?: (loading: boolean) => void;
}): React.ReactElement {
  const [open, setOpen] = useState(false);
  const [needsConversion, setNeedsConversion] = useState(false);
  const [agent, setAgent] = useState<"codex" | "claude-code">("codex");
  const [models, setModels] = useState<Record<string, string>>({});
  const [efforts, setEfforts] = useState<Record<string, string>>({});
  const [modelBlocked, setModelBlocked] = useState(true);
  const [converting, setConverting] = useState(false);
  const [conversionStopping, setConversionStopping] = useState(false);
  const [progress, setProgress] = useState<ConversionProgress | null>(null);
  const [conversionStarted, setConversionStarted] = useState<number | null>(null);
  const [elapsed, setElapsed] = useState(0);
  const conversionAbort = useRef<AbortController | null>(null);
  const agentControl = useRef<HTMLSelectElement>(null);
  const model = models[agent] ?? "";
  const effortKey = `${agent}:${model}`;
  const effort = efforts[effortKey] ?? efforts[`${agent}:`] ?? "";
  useEffect(() => {
    if (conversionStarted === null) { setElapsed(0); return; }
    const timer = window.setInterval(() => setElapsed(Math.floor((Date.now() - conversionStarted) / 1000)), 1000);
    return () => window.clearInterval(timer);
  }, [conversionStarted]);
  useEffect(() => () => conversionAbort.current?.abort(), []);
  const [mode, setMode] = useState<"local" | "remote">("local");
  const [url, setURL] = useState("");
  const [connections, setConnections] = useState<RepositoryConnection[]>([]);
  const [connectionsReady, setConnectionsReady] = useState(false);
  const [connectionReload, setConnectionReload] = useState(0);
  const [connection, setConnection] = useState("");
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState("");
  const [provider, setProvider] = useState<"github" | "gitlab" | "confluence" | "url">("github");
  const [automaticProvider, setAutomaticProvider] = useState(true);
  const [server, setServer] = useState<string | null>(null);
  const [showServer, setShowServer] = useState(false);
  const [token, setToken] = useState("");
  const [credentialType, setCredentialType] = useState("bearer");
  const [authRequested, setAuthRequested] = useState(false);
  const [oauthPending, setOAuthPending] = useState(false);
  const [oauthStopping, setOAuthStopping] = useState(false);
  const [authorizationURL, setAuthorizationURL] = useState("");
  const [reconnectID, setReconnectID] = useState("");
  const [switchingAccount, setSwitchingAccount] = useState(false);
  const [confluenceReconnect, setConfluenceReconnect] = useState<SavedConnectionStatus | null>(null);
  const [documentConnections, setDocumentConnections] = useState<{id:string;provider:string;name:string}[]>([]);
  const [documentConnectionsReady, setDocumentConnectionsReady] = useState(false);
  const [documentConnectionsError, setDocumentConnectionsError] = useState("");
  const [disconnectedConnection, setDisconnectedConnection] = useState<{id:string;sequence:number} | null>(null);
  const [connectionBusy, setConnectionBusy] = useState(false);
  const [connectionRevision, setConnectionRevision] = useState(0);
  const receiveDocumentConnections = useCallback((items: {id:string;provider:string;name:string}[]) => { setDocumentConnections(items); setDocumentConnectionsReady(true); setConnectionRevision(value=>value+1); }, []);
  const oauthAbort = useRef<AbortController | null>(null);
  const connectionAbort = useRef<AbortController | null>(null);
  const closeAfterAbort = useRef(false);
  const confirmed = useRef(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [listError, setListError] = useState("");
  const [focus, setFocus] = useState<"change" | "source" | "link" | "submit" | "token" | "server" | "agent" | null>(null);
  const changeControl = useRef<HTMLButtonElement>(null);
  const sourceControl = useRef<HTMLInputElement>(null);
  const linkControl = useRef<HTMLInputElement>(null);
  const submitControl = useRef<HTMLButtonElement>(null);
  const tokenControl = useRef<HTMLInputElement>(null);
  const serverControl = useRef<HTMLInputElement>(null);
  const inFlight = useRef(false);
  useEffect(() => {
    if (loading && !authorizationURL) submitControl.current?.focus();
  }, [loading, authorizationURL]);
  const setupRequest = useRef(new URLSearchParams(window.location.search));
  const setupHandled = useRef(false);
  const id = useId();
  const config = document?.sourceConfig;
  const needsDocumentConnections = !open && config?.mode === "remote" && config.provider === "confluence";
  const needsConnections = (mode === "remote" && provider !== "confluence" && provider !== "url") || (config?.mode === "remote" && config.provider !== "confluence" && config.provider !== "url");
  const disabled = busy || loading || connectionBusy;
  const selected = connections.find(item => item.id === connection);
  const activeConnection = connections.find(item => item.id === config?.connection);
  const newConnection = connection === "new";
  const needsOAuth = connection === "oauth";
  const showCredentials = mode === "remote" && provider !== "url" && (newConnection || editing);
  const actualServer = server ?? connectionDefaults(url, provider === "gitlab" ? "gitlab" : "github").server;
  const { oauth, checking: checkingOAuth } = useRulesOAuth(provider, url, actualServer, open && authRequested && mode === "remote" && (provider === "github" || provider === "gitlab"));
  const matchingConnections = connections.filter(item => connectionMatchesLink(item, provider, url));
  const providerConnections = provider === "confluence" ? documentConnections : connections.filter(item => item.provider === provider);
  const checkingAccess = checkingOAuth && ((authRequested && !connection) || needsOAuth);
  const baseName = `${provider === "github" ? "GitHub" : "GitLab"} ${actualServer.replace(/^https?:\/\//, "")}`.slice(0, 120);
  const usedNames = new Set(connections.map(item => item.name));
  let defaultName = baseName;
  for (let number = 2; usedNames.has(defaultName); number++) {
    const suffix = ` ${number}`;
    defaultName = baseName.slice(0, 120 - suffix.length) + suffix;
  }

  useEffect(() => { onModeChange?.(mode); }, [mode, onModeChange]);
  useEffect(() => {
    if (!needsDocumentConnections) return;
    let current = true;
    const request = new AbortController();
    const deadline = window.setTimeout(()=>request.abort(),8000);
    setDocumentConnectionsReady(false); setDocumentConnectionsError("");
    rulesRequest<{connections: typeof documentConnections}>("documents/connections",undefined,request.signal)
      .then(result => {
        if (!Array.isArray(result.connections)) throw new Error("Connections could not be loaded.");
        if (current) { setDocumentConnections(result.connections); setDocumentConnectionsReady(true); }
      })
      .catch(cause => { if (current) { setDocumentConnectionsReady(true); setDocumentConnectionsError(request.signal.aborted ? "Connections took too long. Try again." : cause instanceof Error ? cause.message : "Connections could not be loaded."); } })
      .finally(()=>window.clearTimeout(deadline));
    return () => { current = false; window.clearTimeout(deadline); request.abort(); };
  }, [needsDocumentConnections, connectionReload]);
  useEffect(() => {
    if (!authRequested || checkingOAuth || connection || provider === "url") return;
    chooseConnection(oauth?.available ? "oauth" : "new", true);
    setFocus(null);
  }, [authRequested, checkingOAuth, oauth?.available, connection, provider]);
  useEffect(() => {
    if (connection === "oauth" && !checkingOAuth && !oauth?.available) {
      setReconnectID(""); chooseConnection("new");
    }
  }, [connection, checkingOAuth, oauth?.available]);
  useEffect(()=>()=>{ oauthAbort.current?.abort(); connectionAbort.current?.abort(); },[]);
  useEffect(() => {
    setMode(config?.mode ?? "local");
    setURL(config?.url ?? "");
    setConnection(config?.connection ?? "");
    setProvider(config?.provider ?? activeConnection?.provider ?? connectionDefaults(config?.url ?? "").provider);
    setAutomaticProvider(true);
  }, [config?.mode, config?.url, config?.connection, config?.provider]);
  useEffect(() => {
    if (!needsConnections) return;
    let current = true;
    const request = new AbortController();
    const deadline = window.setTimeout(()=>request.abort(),8000);
    setConnectionsReady(false); setListError("");
    rulesRequest<{ connections: RepositoryConnection[] }>("connections",undefined,request.signal)
      .then(result => {
        if (!Array.isArray(result.connections)) throw new Error("Connections could not be loaded.");
        if (current) { setConnections(result.connections); setConnectionsReady(true); setListError(""); }
      })
      .catch(cause => { if (current) { setConnectionsReady(true); setListError(request.signal.aborted ? "Connections took too long. Try again." : cause instanceof Error ? cause.message : "Connections could not be loaded."); } })
      .finally(()=>window.clearTimeout(deadline));
    return () => { current = false; window.clearTimeout(deadline); request.abort(); };
  }, [needsConnections, connectionReload]);
  useEffect(() => {
    if (!config?.provider && activeConnection && connection === config?.connection && automaticProvider) setProvider(activeConnection.provider);
  }, [activeConnection?.provider, connection, config?.connection, config?.provider, automaticProvider]);
  useEffect(() => {
    if (disabled || !focus) return;
    ({ change: changeControl, source: sourceControl, link: linkControl, submit: submitControl, token: tokenControl, server: serverControl, agent: agentControl }[focus].current)?.focus();
    setFocus(null);
  }, [disabled, focus, open]);
  useEffect(() => {
    const action = setupRequest.current.get("setup");
    if (!document?.setup || setupHandled.current || !["source", "connection"].includes(action ?? "")) return;
    const expected = setupRequest.current.get("studio");
    if (expected && expected !== document.setup.studioId) {
      setupHandled.current = true;
      setError("This setup link belongs to another Studio. Check the Studio address before connecting.");
      return;
    }
    if (action === "connection" && config?.mode === "remote" && config.provider !== "confluence" && !connectionsReady) return;
    setupHandled.current = true;
    reset(); setOpen(true); setFocus("source");
    if (action === "connection" && config?.mode === "remote" && config.provider !== "confluence") {
      if (activeConnection && !activeConnection.tokenEnv) updateToken();
      else if (!activeConnection && !listError) { setAuthRequested(true); setFocus("submit"); }
      else if (activeConnection) setError(`Set ${activeConnection.tokenEnv} in Studio's environment, then load rules again.`);
    }
  }, [document?.setup, config, connectionsReady, activeConnection, listError]);

  function finishSetup() {
    setupRequest.current.delete("setup"); setupRequest.current.delete("studio");
    const next = new URL(window.location.href);
    next.searchParams.delete("setup"); next.searchParams.delete("studio");
    window.history.replaceState(window.history.state, "", next);
  }

  function reset() {
    confirmed.current = false;
    setAuthRequested(false);
    setReconnectID("");
    setSwitchingAccount(false); setConfluenceReconnect(null); setDisconnectedConnection(null);
    setNeedsConversion(Boolean(config?.agent) && config?.provider !== "confluence");
    setAgent(config?.agent ?? "codex");
    setModels(config?.agent ? { [config.agent]: config.model ?? "" } : {});
    setEfforts(config?.agent ? { [`${config.agent}:${config.model ?? ""}`]: config.effort ?? "" } : {});
    setProgress(null);
    setMode(config?.mode ?? "local"); setURL(config?.url ?? ""); setConnection(config?.connection ?? "");
    setEditing(false); setToken(""); setError(""); setNotice(""); setName(""); setServer(null); setShowServer(false);
    setProvider(config?.provider ?? activeConnection?.provider ?? connectionDefaults(config?.url ?? "").provider); setAutomaticProvider(true);
  }
  function chooseConnection(value: string, preserveError = false) {
    setReconnectID("");
    setConnection(value); setEditing(false); setToken(""); if (!preserveError) setError(""); setNotice(""); setShowServer(false);
    if (value === "new") {
      const defaults = connectionDefaults(url);
      if (automaticProvider) setProvider(defaults.provider); setServer(null); setName("");
      setCredentialType((automaticProvider ? defaults.provider : provider) === "gitlab" ? "private-token" : "bearer");
      setFocus(url ? "token" : "link");
    }
  }
  function updateToken() {
    if (!activeConnection) return;
    editConnection(activeConnection);
  }
  function editConnection(item: Pick<RepositoryConnection, "id" | "name" | "provider" | "serverUrl" | "credentialType"> | SavedConnectionStatus) {
    if (item.provider.startsWith("confluence")) {
      reset(); setMode("remote"); setProvider("confluence"); setOpen(true); setConfluenceReconnect(item as SavedConnectionStatus); return;
    }
    if (!open) reset();
    setName(item.name); setProvider(item.provider as "github" | "gitlab"); setServer(item.serverUrl); setMode("remote");
    setCredentialType(item.credentialType); setConnection(item.id); setSwitchingAccount(true); setToken(""); setError("");
    setAuthRequested(true);
    if(item.credentialType==="oauth") {
      setReconnectID(item.id);
      setConnection("oauth");setEditing(false);setOpen(true);setFocus(null);

    } else { setEditing(true); setOpen(true); setFocus(null); }
  }
  function connectionLoading(value: boolean) { setConnectionBusy(value); onLoadingChange?.(value); }
  function disconnected(item: SavedConnectionStatus) {
    if (!open) reset();
    setMode("remote"); setOpen(true); setProvider(item.provider.startsWith("confluence") ? "confluence" : item.provider as "github" | "gitlab");
    setAutomaticProvider(false); setURL(""); setConnection(""); setToken(""); setName(""); setServer(null); setShowServer(false);
    setAuthRequested(false); setEditing(false); setReconnectID(""); setSwitchingAccount(false); setConfluenceReconnect(null);
    setNeedsConversion(false); setProgress(null); setError(""); setNotice(""); confirmed.current = false;
    if (item.provider.startsWith("confluence")) setDisconnectedConnection(previous=>({id:item.id,sequence:(previous?.sequence??0)+1}));
    else setDisconnectedConnection(null);
    if (!item.provider.startsWith("confluence")) setFocus("link");
  }
  function closeConnectionDialog() {
    setAuthRequested(false); setEditing(false); setToken(""); setError(""); setNotice("");
    setSwitchingAccount(false);
    setConnection(activeConnection && connectionMatchesLink(activeConnection, provider, url) ? activeConnection.id : "");
    confirmed.current = false; setFocus("submit");
  }
  function cancelConnection() {
    if (oauthPending || connectionAbort.current) {
      closeAfterAbort.current = true; setOAuthStopping(oauthPending);
      oauthAbort.current?.abort(); connectionAbort.current?.abort(); return;
    }
    if (!loading) closeConnectionDialog();
  }
  const feedback = error || (open ? authRequested ? listError : "" : document?.sourceError);
  return (
    <section className="rules-source-settings" aria-label="Rules source" aria-hidden={authRequested || undefined}>
      <div className="rules-source-summary">
        <div className="rules-source-current">
          <span className="rules-source-label">Rules source</span>
          <span>{config?.mode === "remote" ? `${config.provider === "confluence" ? "Confluence" : config.provider === "url" ? "URL" : "Repository link"} · ${rulesFileName(config.url ?? config.path ?? "")}` : document?.exists ? "Local file · rules.yaml" : "No rules loaded"}</span>
          {config?.mode === "remote" && activeConnection && <span className="rules-source-label">{activeConnection.name}</span>}
        </div>
        <div className="rules-source-summary-actions">
        {!open && <button ref={changeControl} type="button" disabled={disabled} aria-expanded={open} aria-controls={`${id}-form`}
          onClick={() => { reset(); setOpen(true); setFocus("source"); }}>
          Change source
        </button>}
        {!open && actions}
        </div>
      </div>
      {!open && config?.mode === "remote" && config.connection && <div className="rules-provider-connections">
        {(config.provider === "confluence" ? documentConnectionsError : listError) ? <>
          <p role="alert" className="rules-error">{config.provider === "confluence" ? documentConnectionsError : listError}</p>
          <button type="button" disabled={disabled} onClick={()=>setConnectionReload(value=>value+1)}>Retry connections</button>
        </> : !(config.provider === "confluence" ? documentConnectionsReady : connectionsReady) ? <span role="status">Checking saved connection…</span> :
          <SavedConnections compact ids={[config.connection,...(config.provider === "confluence" ? documentConnections : connections.filter(item=>item.provider===(config.provider??activeConnection?.provider))).map(item=>item.id)]} selectedId={config.connection} revision={connectionRevision} busy={disabled} onDisconnected={disconnected} onLoadingChange={connectionLoading} />}
      </div>}
      {!open && (config?.mode === "remote" || document?.rulesSource?.fetchedAt || document?.rulesSource?.rulesCommit || activeConnection) && <details className="rules-source-details">
        <summary>Details</summary>
        <dl>
          {config?.mode === "remote" && <><dt>Link</dt><dd>{config.url || `${config.repository} · ${config.branch} · ${config.path}`}</dd></>}
          {document?.rulesSource?.fetchedAt && <><dt>Last loaded</dt><dd>{new Date(document.rulesSource.fetchedAt).toLocaleString()}</dd></>}
          {document?.rulesSource?.rulesCommit && <><dt>Commit</dt><dd><code>{document.rulesSource.rulesCommit}</code></dd></>}
        </dl>
      </details>}
      {open && <div className="rules-source-choice">
          <fieldset className="rules-source-options" disabled={disabled}>
            <legend className="rules-sr-only">Rules source</legend>
            <label><input ref={mode === "local" ? sourceControl : undefined} type="radio" name={`${id}-mode`} value="local" checked={mode === "local"} onChange={() => { setMode("local"); setToken(""); setError(""); setNotice(""); }} />Local file</label>
            <label><input ref={mode === "remote" ? sourceControl : undefined} type="radio" name={`${id}-mode`} value="remote" checked={mode === "remote"} onChange={() => { setMode("remote"); setError(""); setNotice(""); }} />Remote</label>
          </fieldset>
          {mode === "remote" && <div className="rules-provider-row"><label className="rules-field">Provider
            <select value={provider} disabled={disabled} onChange={event => {
              const value = event.target.value as "github" | "gitlab" | "confluence" | "url";
              setReconnectID("");
              confirmed.current = false; setProvider(value); setAuthRequested(false); setNeedsConversion(false); setAutomaticProvider(false); setConnection(""); setEditing(false);
              setToken(""); setServer(null); setShowServer(false); setError(""); setNotice("");
              setCredentialType(value === "gitlab" ? "private-token" : "bearer");
            }}>
              <option value="github">GitHub</option><option value="gitlab">GitLab</option><option value="confluence">Confluence</option><option value="url">URL</option>
            </select>
          </label>
          </div>}
      {mode === "remote" && provider !== "url" && <div className="rules-provider-connections">
        <SavedConnections compact ids={providerConnections.map(item=>item.id)} revision={connectionRevision} busy={disabled} onDisconnected={disconnected} onLoadingChange={connectionLoading} />
      </div>}
      </div>}
      {open && mode === "remote" && provider === "confluence" && <ConfluenceImport
        embedded busy={busy} config={config} reconnect={confluenceReconnect} disconnected={disconnectedConnection} onConnectionsChange={receiveDocumentConnections} beforeLoad={beforeSelect ?? (() => true)} onRemote={async (next, signal, report) => { await onSelect(next, signal, report); }}
        onLoadingChange={value => onLoadingChange?.(value)}
        onClose={loaded => { finishSetup(); if (!loaded) reset(); setOpen(false); setFocus("change"); }}
      />}
      {open && !(mode === "remote" && provider === "confluence") && <form id={`${id}-form`} className="rules-source-form" aria-label="Change rules source" onSubmit={async event => {
        event.preventDefault();
        if (disabled || checkingAccess || inFlight.current || (mode === "remote" && !authRequested && needsConversion && (!model || modelBlocked))) return;
        inFlight.current = true; setLoading(true); setError(""); setNotice("");
        let started = false;
        let connecting = false;
        let attemptedConnection: RepositoryConnection | undefined;
        try {
          if (!confirmed.current && await beforeSelect?.() === false) { setFocus("submit"); return; }
          confirmed.current = true;
          started = true; onLoadingChange?.(true);
          let selectedID = authRequested ? connection : matchingConnections.some(item => item.id === connection) ? connection : matchingConnections.length === 1 ? matchingConnections[0].id : "";
          attemptedConnection = connections.find(item => item.id === selectedID);
          if(authRequested&&needsOAuth&&mode==="remote") {
            const controller=new AbortController();oauthAbort.current=controller;setOAuthPending(true);setOAuthStopping(false);
            const result=await connectWithOAuth({provider,url,serverUrl:actualServer,...(reconnectID?{connection:reconnectID}:{})},controller.signal,setAuthorizationURL);
            const saved=result.connection;
            if(!saved||(saved.provider!=="github"&&saved.provider!=="gitlab")) throw new Error("The provider did not confirm a repository connection.");
            setConnections(items=>[...items.filter(item=>item.id!==saved.id),saved]);setConnection(saved.id);selectedID=saved.id;attemptedConnection=saved;setOAuthPending(false);setConnectionRevision(value=>value+1);
          }
          if (authRequested && showCredentials) {
            connecting = true;
            const controller = new AbortController(); connectionAbort.current = controller;
            const saved = await rulesRequest<RepositoryConnection>("connections/save", {
              ...(editing ? { id: connection } : {}), name: editing ? name : defaultName, provider,
              serverUrl: actualServer, credentialType, token, url,
            }, controller.signal);
            if (controller.signal.aborted) throw new DOMException("Canceled", "AbortError");
            connectionAbort.current = null;
            connecting = false;
            setConnections(items => [...items.filter(item => item.id !== saved.id), saved]);
            setConnection(saved.id); setToken(""); setEditing(false); selectedID = saved.id; attemptedConnection = saved;
            setConnectionRevision(value=>value+1);
          }
          if (authRequested && needsConversion && (!model || modelBlocked)) {
            setAuthRequested(false); setNotice("Choose a model to convert this document."); setFocus("agent"); return;
          }
          const next: RulesSourceConfig = mode === "local" ? { mode } : { mode, url, ...(provider === "url" ? { provider: "url" as const } : selectedID ? { connection: selectedID } : {}), ...(needsConversion ? { agent, model, ...(effort ? { effort } : {}) } : {}) };
          if (next.agent) {
            setAuthRequested(false);
            const controller = new AbortController();
            conversionAbort.current = controller;
            setConverting(true); setConversionStopping(false); setProgress(null); setConversionStarted(Date.now());
            await onSelect(next, controller.signal, setProgress);
          } else await onSelect(next);
          confirmed.current = false; setAuthRequested(false);
          finishSetup(); setOpen(false); setToken(""); setFocus("change");
        } catch (cause) {
          if(cause instanceof DOMException&&cause.name==="AbortError") {setError("");setNotice(conversionAbort.current ? "Conversion cancelled." : "Sign-in cancelled.");setFocus("submit");return;}
          if (cause instanceof RulesRequestError && cause.code === "needs_conversion") { confirmed.current = false; setAuthRequested(false); setNeedsConversion(true); setFocus("agent"); setError(""); return; }
          const message = cause instanceof Error ? cause.message : "Rules could not be loaded. Try again.";
          if (cause instanceof RulesRequestError && ["needs_connection", "access_denied", "not_found_or_denied", "needs_credential"].includes(cause.code ?? "")) {
            if (provider === "url") {
              setError("This link could not be accessed. Check the URL or choose GitHub, GitLab, or Confluence to sign in.");
            } else {
              setAuthRequested(true); setError(message);
              const rejected = cause.code === "not_found_or_denied" ? undefined : attemptedConnection;
              if (rejected && !rejected.tokenEnv) {
                setConnection(rejected.credentialType === "oauth" ? "oauth" : rejected.id);
                setName(rejected.name); setServer(rejected.serverUrl); setCredentialType(rejected.credentialType);
                setEditing(rejected.credentialType !== "oauth");
                setReconnectID(rejected.credentialType === "oauth" ? rejected.id : "");
              } else if (!authRequested) setConnection("");
              setFocus(null);
            }
            return;
          }
          confirmed.current = false;
          setError(message);
          if (connecting && newConnection && canOverrideServer(connectionDefaults(url).server) && /HTTP 404|provide a (?:GitHub|GitLab) file link/i.test(message)) {
            setShowServer(true); setFocus("server");
          } else setFocus("submit");
        } finally { if (started) onLoadingChange?.(false); setLoading(false); connectionAbort.current=null; if (closeAfterAbort.current) { closeAfterAbort.current=false; closeConnectionDialog(); } setOAuthPending(false);setOAuthStopping(false);oauthAbort.current=null;conversionAbort.current=null;setConverting(false);setConversionStarted(null);setConversionStopping(false);inFlight.current = false; }
      }}>
        <>
          {mode === "remote" && <label className="rules-field">File URL
            <input ref={linkControl} type="url" required value={url} disabled={disabled} placeholder={provider === "url" ? "https://organization.example/rules.yaml" : provider === "gitlab" ? "https://gitlab.com/organization/repository/-/blob/main/rules.yaml" : "https://github.com/organization/repository/blob/main/rules.yaml"} aria-describedby={feedback ? `${id}-error` : undefined} onChange={event => {
              const value = event.target.value; confirmed.current = false; setURL(value); setAuthRequested(false); setNeedsConversion(false); setError(""); setNotice("");
              if (connectionDefaults(value).server !== connectionDefaults(url).server || (selected && !connectionMatchesLink(selected, provider, value))) {
                setServer(null); setShowServer(false); setToken(""); setConnection(current => current === "new" ? "new" : ""); setReconnectID("");
              }
              if (automaticProvider && (newConnection || !connection || needsOAuth)) {
                const inferred = connectionDefaults(value).provider;
                if (inferred !== provider) {
                  setProvider(inferred); setCredentialType(inferred === "github" ? "bearer" : "private-token");
                  if (needsOAuth) { setConnection(""); setReconnectID(""); }
                }
              }
            }} />
          </label>}
        </>
        {mode === "remote" && needsConversion && <div className="rules-document-agent">
          <label className="rules-field">Coding agent
            <select ref={agentControl} value={agent} disabled={disabled} onChange={event => setAgent(event.target.value as "codex" | "claude-code")}>
              <option value="codex">Codex</option><option value="claude-code">Claude Code</option>
            </select>
          </label>
          <ModelSelector agent={agent} value={model} effort={effort} onEffortChange={value => setEfforts(current => ({ ...current, [effortKey]: value }))} onChange={value => setModels(current => ({ ...current, [agent]: value }))} onBlockedChange={setModelBlocked} disabled={disabled} />
        </div>}
        {converting && <ConversionProgressView progress={progress} elapsed={elapsed} stopping={conversionStopping} />}
        {!authRequested && feedback && <p id={`${id}-error`} role="alert" className="rules-error">{feedback}</p>}
        {!authRequested && notice && <p role="status" className="rules-file-help">{notice}</p>}
        <div className="rules-source-actions">
          {mode === "local" && onChooseFile && <button className="rules-source-import" type="button" disabled={disabled} onClick={() => {
            finishSetup(); setOpen(false); setFocus("change"); onChooseFile();
          }}>Choose file</button>}
          <button type="button" disabled={disabled&&!oauthPending&&!converting} aria-disabled={oauthStopping || conversionStopping || (disabled&&!oauthPending&&!converting)} onClick={() => {
            if (converting) { if (!conversionStopping) { setConversionStopping(true); conversionAbort.current?.abort(); } return; }
            if (oauthStopping) return;
            if(oauthPending){setOAuthStopping(true);oauthAbort.current?.abort();return;}
            finishSetup(); reset(); setOpen(false); setFocus("change");
          }}>{converting ? "Cancel conversion" : oauthPending?"Cancel sign-in":"Cancel"}</button>
          {(mode === "remote" || !onChooseFile || config?.mode === "remote") && <button ref={authRequested ? undefined : submitControl} className="rules-save" type="submit" disabled={busy && !loading} aria-disabled={disabled || checkingAccess || (mode === "remote" && needsConversion && (!model || modelBlocked))} aria-busy={loading} aria-describedby={feedback ? `${id}-error` : undefined}>
            {converting ? conversionStopping ? "Stopping conversion…" : "Converting…" : loading ? "Loading rules…" : needsConversion ? "Convert and load" : mode === "remote" ? "Load rules" : "Use local rules"}
          </button>}
        </div>
      </form>}
      {open && authRequested && provider !== "confluence" && provider !== "url" && <ConnectionDialog busy={loading} provider={provider === "github" ? "GitHub" : "GitLab"} server={actualServer} onCancel={cancelConnection}>
        {switchingAccount && needsOAuth && <p className="rules-file-help">Choose another account in your browser. You may need to sign out there first.</p>}
        {feedback && <p role="alert" className="rules-error">{feedback}</p>}
        {checkingAccess ? <p role="status">Checking sign-in options…</p> : <>
          {!editing && matchingConnections.length > 0 && <label className="rules-field">Saved connection
            <select value={selected && matchingConnections.some(item => item.id === connection) ? connection : ""} disabled={disabled} onChange={event => chooseConnection(event.target.value || (oauth?.available ? "oauth" : "new"))}>
              <option value="">New connection</option>
              {matchingConnections.map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
            </select>
          </label>}
          {showCredentials && <fieldset className="rules-connection-fields" disabled={disabled} aria-label={editing ? "Update token" : "New connection"}>
            <label className="rules-field">Personal access token<input ref={tokenControl} form={`${id}-form`} required type="password" value={token} autoComplete="off" aria-describedby={`${id}-token-help`} onChange={event => setToken(event.target.value)} /></label>
            <p id={`${id}-token-help`} className="rules-file-help">{provider === "github" ? "Requires Contents read access." : "Requires read_repository access."}</p>
            {!editing && showServer && <label className="rules-field">Server URL<input ref={serverControl} form={`${id}-form`} required type="url" value={actualServer} onChange={event => { setServer(event.target.value); setError(""); }} /></label>}
          </fieldset>}
          {notice && <p role="status" className="rules-file-help">{notice}</p>}
        </>}
        {listError && <button type="button" disabled={disabled} onClick={() => { if(setupRequest.current.has("setup")) setupHandled.current=false; setConnectionsReady(false); setConnectionReload(value=>value+1); }}>Retry connections</button>}
        {authorizationURL ? <SignInHandoff url={authorizationURL} provider={provider === "github" ? "GitHub" : "GitLab"} stopping={oauthStopping} onCancel={() => { setOAuthStopping(true); oauthAbort.current?.abort(); }} /> : <>
          <div className="rules-source-actions">
            <button type="button" disabled={loading && !oauthPending && !connectionAbort.current} onClick={cancelConnection}>Cancel</button>
            {!checkingAccess && <button ref={submitControl} form={`${id}-form`} className="rules-save" type="submit" disabled={disabled} aria-busy={loading}>
              {loading ? oauthPending ? "Starting sign-in…" : showCredentials ? "Connecting…" : "Loading rules…" : needsOAuth ? `Sign in with ${provider === "github" ? "GitHub" : "GitLab"}` : showCredentials ? "Connect and load" : "Use connection"}
            </button>}
          </div>
          {!loading && !checkingAccess && oauth?.available && <button type="button" className="rules-connection-alternative" onClick={() => chooseConnection(needsOAuth ? "new" : "oauth")}>{needsOAuth ? "Use access token" : "Sign in with browser instead"}</button>}
        </>}
      </ConnectionDialog>}
      {!open && feedback && <p role="alert" className="rules-error">{feedback}</p>}
    </section>
  );
}
