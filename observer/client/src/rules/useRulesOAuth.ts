import { useEffect, useState } from "react";
import { rulesRequest, type OAuthCapabilities } from "./api";

export function useRulesOAuth(provider: string, url: string, serverUrl?: string, enabled = true) {
  const [result, setResult] = useState<{ key: string; oauth: OAuthCapabilities | null; checking: boolean }>({ key: "", oauth: null, checking: false });
  const key = JSON.stringify([provider, url, serverUrl, enabled]);
  let valid = enabled;
  try { const parsed = new URL(url); valid &&= ["http:", "https:"].includes(parsed.protocol) && Boolean(parsed.hostname); } catch { valid = false; }
  useEffect(() => {
    if (!valid) { setResult({ key, oauth: null, checking: false }); return; }
    const controller = new AbortController();
    let current = true;
    setResult({ key, oauth: null, checking: true });
    const deadline = window.setTimeout(() => {
      if (current) { current = false; controller.abort(); setResult({ key, oauth: null, checking: false }); }
    }, 8000);
    const timer = window.setTimeout(() => {
      rulesRequest<OAuthCapabilities>("connections/oauth/discover", { provider, url, ...(serverUrl ? { serverUrl } : {}) }, controller.signal)
        .then(oauth => { if (current) setResult({ key, oauth: { ...oauth, available: Boolean(oauth.available && !oauth.needsClientMetadataUrl) }, checking: false }); })
        .catch(() => { if (current) setResult({ key, oauth: null, checking: false }); })
        .finally(() => window.clearTimeout(deadline));
    }, 350);
    return () => { current = false; window.clearTimeout(timer); window.clearTimeout(deadline); controller.abort(); };
  }, [key]);
  return result.key === key ? result : { oauth: null, checking: valid };
}

export function connectionMatchesLink(connection: { provider: string; serverUrl: string }, provider: string, link: string) {
  if (connection.provider !== provider) return false;
  try {
    const url = new URL(link);
    const server = new URL(connection.serverUrl);
    if (provider === "github" && server.origin === "https://github.com" && ["api.github.com", "raw.githubusercontent.com"].includes(url.hostname) && url.protocol === "https:") return true;
    const prefix = server.pathname.replace(/\/$/, "");
    return url.origin === server.origin && (!prefix || url.pathname === prefix || url.pathname.startsWith(prefix + "/"));
  } catch { return false; }
}
