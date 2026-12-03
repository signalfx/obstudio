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
//     to be a loopback name. The port is not checked: rebinding is decided by
//     the hostname, and mapped or forwarded ports (Docker, VS Code Remote) must
//     keep working.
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

// Options tunes Middleware for the one deployment where the observer is
// reached by a non-loopback name.
type Options struct {
	// AllowAnyHost skips the loopback requirement on Host and Origin. It is for
	// the Docker runtime eval harness, which binds non-loopback on purpose and
	// reaches the observer as http://observer:17900. Origin must still equal the
	// request's own Host, and the Sec-Fetch-Site check still applies.
	AllowAnyHost bool
}

// Middleware rejects requests whose Host is not a loopback name, or whose
// Origin is not the observer's own origin.
func Middleware(opts Options, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !opts.AllowAnyHost && !HostAllowed(r.Host) {
			http.Error(w, "request host is not allowed", http.StatusForbidden)

			return
		}

		if !originAllowed(r, !opts.AllowAnyHost) || (!isMCPPath(r.URL.Path) && !FetchSiteAllowed(r)) {
			http.Error(w, "cross-origin access is not allowed", http.StatusForbidden)

			return
		}

		next.ServeHTTP(w, r)
	})
}

// isMCPPath reports whether path is the MCP endpoint. Requests there skip the
// Fetch Metadata check: MCP clients are not browsers, a cross-site browser POST
// always carries an Origin that the Origin checks refuse, and DELETE needs a
// preflight that is refused. The only route left open is an idle event stream
// at GET /mcp, which a page cannot read and which runs no tool. Skipping the
// check keeps an Origin-less client that sends cross-site Fetch Metadata working.
func isMCPPath(path string) bool {
	return path == "/mcp" || strings.HasPrefix(path, "/mcp/")
}

// FetchSiteAllowed rejects requests a browser marks as coming from another
// site. Browsers send Sec-Fetch-Site on every request, including cross-site
// no-cors GETs (img, script, navigation) that carry no Origin header and whose
// responses the page cannot read but whose side effects would still run.
// "same-origin" and "none" (user typed the URL) pass, as do clients that send
// no header at all (MCP clients, curl, Node). A cross-site top-level page load
// of the UI is also allowed, so a plain link such as
// http://127.0.0.1:17900/?tab=cloud works from any web page.
func FetchSiteAllowed(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
	case "cross-site", "same-site":
		return isUIPageNavigation(r)
	default:
		return true
	}
}

// nonUIPrefixes are routes that are never a page a person navigates to.
var nonUIPrefixes = []string{"/api/", "/mcp", "/otel/", "/v2/"}

// isUIPageNavigation reports whether r is a top-level browser navigation (a
// link click or redirect) to a UI page. Framing is excluded by requiring the
// document destination, and the response is not readable by the linking page.
func isUIPageNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}

	if !strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate") ||
		!strings.EqualFold(r.Header.Get("Sec-Fetch-Dest"), "document") {
		return false
	}

	for _, prefix := range nonUIPrefixes {
		if strings.HasPrefix(r.URL.Path, prefix) {
			return false
		}
	}

	return true
}

// HostAllowed reports whether a Host header names a loopback host, on any port.
func HostAllowed(hostHeader string) bool {
	host, _, err := net.SplitHostPort(hostHeader)
	if err != nil {
		host = strings.Trim(hostHeader, "[]")
	}

	return IsLoopbackHostname(host)
}

// OriginAllowed reports whether the request carries no Origin header or an
// Origin identical to the request's own Host over loopback.
func OriginAllowed(r *http.Request) bool {
	return originAllowed(r, true)
}

// originAllowed is OriginAllowed with the loopback requirement made optional.
func originAllowed(r *http.Request, requireLoopback bool) bool {
	raw := strings.TrimSpace(r.Header.Get("Origin"))
	if raw == "" {
		return true
	}

	origin, ok := parseWebOrigin(raw)
	if !ok {
		return false
	}

	if requireLoopback && !IsLoopbackHostname(origin.Hostname()) {
		return false
	}

	return strings.EqualFold(origin.Host, r.Host)
}

// parseWebOrigin parses a serialized http or https origin: scheme and host
// only, with no credentials, path, query or fragment.
func parseWebOrigin(raw string) (*url.URL, bool) {
	origin, err := url.Parse(raw)
	if err != nil || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return nil, false
	}

	if origin.Scheme != "http" && origin.Scheme != "https" {
		return nil, false
	}

	return origin, true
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
