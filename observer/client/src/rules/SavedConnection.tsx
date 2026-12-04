import React, { useEffect, useId, useRef, useState } from "react";
import { rulesRequest, type SavedConnectionStatus } from "./api";

interface ConnectionProps {
  revision?: number;
  busy: boolean;
  onConnect?(connection: SavedConnectionStatus): void;
  onLoadingChange?(loading: boolean): void;
  compact?: boolean;
  onDisconnected?(connection: SavedConnectionStatus): void;
}

export function SavedConnection({ id, ...props }: ConnectionProps & { id: string }) {
  return <SavedConnections ids={[id]} {...props} />;
}

interface ConnectionResult {
  id: string;
  status?: SavedConnectionStatus;
  error?: string;
}

function connectionKey(value: ConnectionResult) {
  const item = value.status;
  if (!item || typeof item.account !== "string" || !item.account.trim() || typeof item.serverUrl !== "string" || !item.credentialType || item.tokenEnv || !["connected", "needs_sign_in"].includes(item.status)) return value.id;
  try {
    const site = new URL(item.serverUrl);
    return JSON.stringify([item.provider, site.origin + site.pathname.replace(/\/+$/, ""), item.credentialType, item.account.trim()]);
  } catch { return value.id; }
}

export function SavedConnections({ ids, selectedId, revision = 0, ...props }: ConnectionProps & { ids: string[]; selectedId?: string }) {
  const key = JSON.stringify([...new Set(ids)].sort());
  const [results, setResults] = useState<{ key: string; values: ConnectionResult[] } | null>(null);
  const [retry, setRetry] = useState(0);
  useEffect(() => {
    const requests: AbortController[] = [];
    let active = true;
    setResults(null);
    void Promise.all((JSON.parse(key) as string[]).map(async id => {
      const request = new AbortController();
      requests.push(request);
      const deadline = window.setTimeout(() => request.abort(), 8000);
      try {
        const value = await rulesRequest<SavedConnectionStatus>(`connections/status?id=${encodeURIComponent(id)}`, undefined, request.signal);
        if (value.id !== id || typeof value.credentialType !== "string" || typeof value.provider !== "string" || !["connected", "disconnected", "needs_sign_in", "unavailable"].includes(value.status)) throw new Error("Connection status could not be read.");
        return { id, status: value };
      } catch (cause) {
        return { id, error: request.signal.aborted ? "Connection status took too long. Try again." : cause instanceof Error ? cause.message : "Connection status could not be read." };
      } finally { window.clearTimeout(deadline); }
    })).then(values => { if (active) setResults({ key, values }); });
    return () => { active = false; requests.forEach(request => request.abort()); };
  }, [key, revision, retry]);
  if (key === "[]") return null;
  if (results?.key !== key) return <div className={`rules-saved-connection${props.compact ? " rules-saved-connection-compact" : ""}`} role="group" aria-label="Saved connection"><span role="status">Checking saved connection…</span></div>;
  const groups = new Map<string, ConnectionResult[]>();
  for (const result of results.values) {
    const group = props.compact ? connectionKey(result) : result.id;
    groups.set(group, [...(groups.get(group) ?? []), result]);
  }
  return <>{[...groups.values()].filter(group => !selectedId || group.some(item => item.id === selectedId)).map(group => {
    const primary = group.find(item => item.id === selectedId) ?? group[0];
    return <ConnectionDetails key={primary.id} {...props} entries={group} initial={primary} onRetry={() => setRetry(value => value + 1)} />;
  })}</>;
}

function ConnectionDetails({ entries, initial, busy, onConnect, onLoadingChange, compact = false, onDisconnected, onRetry }: ConnectionProps & { entries: ConnectionResult[]; initial: ConnectionResult; onRetry(): void }) {
  const [result, setResult] = useState(initial.status ?? null);
  const [error, setError] = useState(initial.error ?? "");
  const [disconnecting, setDisconnecting] = useState(false);
  const removed = useRef(new Set<string>());
  const summaryId = useId();
  const controller = useRef<AbortController | null>(null);
  const action = useRef<HTMLButtonElement>(null);
  const disconnectAction = useRef<HTMLButtonElement>(null);
  const restoreFocus = useRef(false);
  const mounted = useRef(true);
  useEffect(() => { mounted.current = true; return () => { mounted.current = false; controller.current?.abort(); }; }, []);
  useEffect(() => {
    if (!busy && !disconnecting && restoreFocus.current) { restoreFocus.current = false; (result?.status === "disconnected" ? action.current : disconnectAction.current)?.focus(); }
  }, [busy, disconnecting]);
  const current = result;
  const connected = current?.status === "connected";
  const unavailable = current?.status === "unavailable";
  if (compact && current?.status === "disconnected" && !error) return null;
  return <div className={`rules-saved-connection${compact ? " rules-saved-connection-compact" : ""}`} role="group" aria-label={current ? `Saved connection ${current.name}${current.account ? ` · ${current.account}` : ""}` : "Saved connection"}>
    <div id={summaryId} className="rules-saved-connection-summary">
      {!compact && <span className="rules-source-label">Connection</span>}
      <span role="status">{disconnecting ? "Disconnecting…" : current ? connected ? "Connected" : current.status === "needs_sign_in" ? "Sign-in required" : unavailable ? "Status unavailable" : "Disconnected" : error ? "Status unavailable" : "Checking saved connection…"}</span>
      {current && <span className="rules-source-label">{compact ? `${current.account ? current.account + " · " : ""}${current.name}` : current.account || current.name}{!compact && ` · ${current.tokenEnv ? "Environment variable" : current.credentialType.startsWith("oauth") || (current.provider === "confluence-cloud" && !current.credentialType) ? "Browser sign-in" : "Access token"}`}</span>}
    </div>
    {current?.tokenEnv ? <p className="rules-file-help">Managed by Studio’s {current.tokenEnv} environment variable.</p> : current && !unavailable && <div className="rules-saved-connection-actions">
      {!compact && onConnect && <button ref={action} type="button" disabled={busy || disconnecting} onClick={() => onConnect(current)}>{connected ? "Switch account" : "Connect"}</button>}
      {current.status !== "disconnected" && <button ref={disconnectAction} type="button" disabled={busy || disconnecting} aria-describedby={summaryId} title="Remove saved access for this account from Studio" onClick={async () => {
        if (disconnecting || busy) return;
        const request = new AbortController(); controller.current = request;
        setDisconnecting(true); setError(""); onLoadingChange?.(true);
        try {
          // Keep the displayed credential until its copies have been removed.
          const ordered = [...entries.filter(entry => entry.id !== current.id), ...entries.filter(entry => entry.id === current.id)];
          for (const entry of ordered) {
            if (request.signal.aborted) throw new DOMException("Canceled", "AbortError");
            if (removed.current.has(entry.id)) continue;
            const value = await rulesRequest<SavedConnectionStatus>("connections/disconnect", { id: entry.id }, request.signal);
            if (value.id !== entry.id || value.status !== "disconnected") throw new Error("Studio could not confirm the disconnect. Check the connection again.");
            removed.current.add(entry.id);
          }
          if (mounted.current) { const value = { ...current, status: "disconnected" as const }; setResult(value); restoreFocus.current = true; onDisconnected?.(value); }
        } catch (cause) {
          if (mounted.current && !request.signal.aborted) { restoreFocus.current = true; setError((entries.length > 1 ? "Disconnect incomplete. " : "") + (cause instanceof Error ? cause.message : "Disconnect failed. Try again.")); }
        } finally {
          controller.current = null;
          if (mounted.current) setDisconnecting(false);
          onLoadingChange?.(false);
        }
      }}>Disconnect</button>}
    </div>}
    {error && <p role="alert" className="rules-error">{error}</p>}
    {(error || unavailable) && <button type="button" disabled={busy || disconnecting} onClick={onRetry}>Retry connection status</button>}
  </div>;
}
