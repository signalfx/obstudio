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
    const matches = (base: URL) => {
      const prefix = base.pathname.replace(/\/$/, "");
      return url.origin === base.origin && (!prefix || url.pathname === prefix || url.pathname.startsWith(prefix + "/"));
    };
    if (matches(server)) return true;
    if (provider !== "github") return false;
    if (server.href === "https://github.com/") return matches(new URL("https://api.github.com")) || matches(new URL("https://raw.githubusercontent.com"));
    if (server.hostname.endsWith(".ghe.com")) {
      server.hostname = "api." + server.hostname;
      return matches(server);
    }
    return false;
  } catch { return false; }
}
