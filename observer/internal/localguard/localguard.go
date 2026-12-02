// Package localguard restricts the observer HTTP surface to the local app.
//
// The observer binds to loopback and trusts local processes, but a web page
// open in the user's browser can still reach 127.0.0.1. Two attacks matter:
//
//   - Cross-origin reads and writes: a foreign page fetching telemetry or
//     opening a WebSocket. Blocked by requiring any browser Origin header to be
//     the observer's own origin.
//   - DNS rebinding: a foreign hostname that resolves to 127.0.0.1 makes the
//     page same-origin with the observer. Blocked by requiring the Host header
//     to be a loopback name on the bound port.
//
// Requests without an Origin header (MCP clients, curl, OTLP exporters) are
// allowed as long as the Host check passes.
package localguard

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Middleware rejects requests whose Host is not a loopback name on port, or
// whose Origin is not the observer's own origin. An empty port skips the port
// comparison but still requires a loopback hostname.
func Middleware(port string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !HostAllowed(r.Host, port) {
			http.Error(w, "request host is not allowed", http.StatusForbidden)

			return
		}

		if !OriginAllowed(r) || !FetchSiteAllowed(r) {
			http.Error(w, "cross-origin access is not allowed", http.StatusForbidden)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// FetchSiteAllowed rejects requests a browser marks as coming from another
// site. Browsers send Sec-Fetch-Site on every request, including cross-site
// no-cors GETs (img, script, navigation) that carry no Origin header and whose
// responses the page cannot read but whose side effects would still run.
// "same-origin" and "none" (user typed the URL) pass, as do clients that send
// no header at all (MCP clients, curl, Node).
func FetchSiteAllowed(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
	case "cross-site", "same-site":
		return false
	default:
		return true
	}
}

// HostAllowed reports whether a Host header names loopback on the bound port.
func HostAllowed(hostHeader, port string) bool {
	host, hostPort, err := net.SplitHostPort(hostHeader)
	if err != nil {
		// No port in the header means the scheme default (http, 80).
		host, hostPort = strings.Trim(hostHeader, "[]"), "80"
	}

	if !IsLoopbackHostname(host) {
		return false
	}

	return port == "" || hostPort == port
}

// OriginAllowed reports whether the request carries no Origin header or an
// Origin identical to the request's own Host over loopback.
func OriginAllowed(r *http.Request) bool {
	raw := strings.TrimSpace(r.Header.Get("Origin"))
	if raw == "" {
		return true
	}

	origin, err := url.Parse(raw)
	if err != nil || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return false
	}

	if origin.Scheme != "http" && origin.Scheme != "https" {
		return false
	}

	return IsLoopbackHostname(origin.Hostname()) && strings.EqualFold(origin.Host, r.Host)
}

// IsLoopbackHostname reports whether host is localhost or a loopback IP.
func IsLoopbackHostname(host string) bool {
	host = strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), ".")
	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)

	return ip != nil && ip.IsLoopback()
}
