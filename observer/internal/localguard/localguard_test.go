package localguard

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMiddleware(t *testing.T) {
	handler := Middleware(Options{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	tests := []struct {
		name   string
		host   string
		origin string
		want   int
	}{
		{"loopback ipv4", "127.0.0.1:17900", "", http.StatusOK},
		{"localhost", "localhost:17900", "", http.StatusOK},
		{"loopback ipv6", "[::1]:17900", "", http.StatusOK},
		{"same origin ipv4", "127.0.0.1:17900", "http://127.0.0.1:17900", http.StatusOK},
		{"same origin localhost", "localhost:17900", "http://localhost:17900", http.StatusOK},
		{"rebinding host", "evil.example.com:17900", "", http.StatusForbidden},
		{"rebinding host same origin", "evil.example.com:17900", "http://evil.example.com:17900", http.StatusForbidden},
		{"other port is fine", "127.0.0.1:9999", "", http.StatusOK},
		{"no port", "127.0.0.1", "", http.StatusOK},
		{"mapped port with matching origin", "127.0.0.1:27900", "http://127.0.0.1:27900", http.StatusOK},
		{"foreign origin", "127.0.0.1:17900", "https://evil.example.com", http.StatusForbidden},
		{"other loopback port origin", "127.0.0.1:17900", "http://127.0.0.1:3000", http.StatusForbidden},
		{"null origin", "127.0.0.1:17900", "null", http.StatusForbidden},
		{"extension origin", "127.0.0.1:17900", "vscode-webview://abc", http.StatusForbidden},
		{"origin with path", "127.0.0.1:17900", "http://127.0.0.1:17900/x", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/traces", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("host=%q origin=%q: got %d, want %d", tc.host, tc.origin, rec.Code, tc.want)
			}
		})
	}
}

func TestMiddlewareSecFetchSite(t *testing.T) {
	handler := Middleware(Options{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tests := []struct {
		site string
		want int
	}{
		{"", http.StatusOK},
		{"same-origin", http.StatusOK},
		{"none", http.StatusOK},
		{"cross-site", http.StatusForbidden},
		{"same-site", http.StatusForbidden},
		{"Cross-Site", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run("site="+tc.site, func(t *testing.T) {
			// No Origin header: models a cross-site no-cors GET such as an <img>.
			req := httptest.NewRequest(http.MethodGet, "/api/traces", nil)
			req.Host = "127.0.0.1:17900"
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("Sec-Fetch-Site=%q: got %d, want %d", tc.site, rec.Code, tc.want)
			}
		})
	}
}

func TestMiddlewareIgnoresPort(t *testing.T) {
	handler := Middleware(Options{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
	req.Host = "evil.example.com:12345"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

func TestMiddlewareAllowAnyHost(t *testing.T) {
	handler := Middleware(Options{AllowAnyHost: true}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tests := []struct {
		name, host, origin, site string
		want                     int
	}{
		{"docker service name", "observer:17900", "", "", http.StatusOK},
		{"docker service same origin", "observer:17900", "http://observer:17900", "", http.StatusOK},
		{"foreign origin still refused", "observer:17900", "https://evil.example.com", "", http.StatusForbidden},
		{"cross-site still refused", "observer:17900", "", "cross-site", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.site != "" {
				req.Header.Set("Sec-Fetch-Site", tc.site)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestMiddlewareCrossSiteNavigation(t *testing.T) {
	handler := Middleware(Options{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tests := []struct {
		name, method, path, mode, dest string
		want                           int
	}{
		{"link to UI root", http.MethodGet, "/", "navigate", "document", http.StatusOK},
		{"link to cloud tab", http.MethodGet, "/?tab=cloud", "navigate", "document", http.StatusOK},
		{"link to UI asset path", http.MethodGet, "/assets/main.js", "navigate", "document", http.StatusOK},
		{"HEAD navigation", http.MethodHead, "/", "navigate", "document", http.StatusOK},
		{"navigation to API", http.MethodGet, "/api/query/stats", "navigate", "document", http.StatusForbidden},
		{"navigation to MCP skips the check", http.MethodGet, "/mcp", "navigate", "document", http.StatusOK},
		{"navigation to otel", http.MethodGet, "/otel/v1/traces", "navigate", "document", http.StatusForbidden},
		{"iframe navigation", http.MethodGet, "/", "navigate", "iframe", http.StatusForbidden},
		{"fetch to UI root", http.MethodGet, "/", "cors", "empty", http.StatusForbidden},
		{"image load of UI root", http.MethodGet, "/", "no-cors", "image", http.StatusForbidden},
		{"POST navigation", http.MethodPost, "/", "navigate", "document", http.StatusForbidden},
		{"missing mode and dest", http.MethodGet, "/", "", "", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Host = "127.0.0.1:17900"
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			if tc.mode != "" {
				req.Header.Set("Sec-Fetch-Mode", tc.mode)
			}
			if tc.dest != "" {
				req.Header.Set("Sec-Fetch-Dest", tc.dest)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s %s mode=%q dest=%q: got %d, want %d", tc.method, tc.path, tc.mode, tc.dest, rec.Code, tc.want)
			}
		})
	}
}

func TestMiddlewareMCPSkipsFetchMetadataOnly(t *testing.T) {
	handler := Middleware(Options{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tests := []struct {
		name, method, path, host, origin, site string
		want                                   int
	}{
		{"cross-site POST without Origin", http.MethodPost, "/mcp", "127.0.0.1:17900", "", "cross-site", http.StatusOK},
		{"same-site POST without Origin", http.MethodPost, "/mcp", "127.0.0.1:17900", "", "same-site", http.StatusOK},
		{"cross-site GET stream without Origin", http.MethodGet, "/mcp", "127.0.0.1:17900", "", "cross-site", http.StatusOK},
		{"subpath is covered", http.MethodPost, "/mcp/session", "127.0.0.1:17900", "", "cross-site", http.StatusOK},
		{"foreign Origin is still refused", http.MethodPost, "/mcp", "127.0.0.1:17900", "https://evil.example.com", "cross-site", http.StatusForbidden},
		{"rebinding Host is still refused", http.MethodPost, "/mcp", "evil.example.com", "", "cross-site", http.StatusForbidden},
		{"editor-style Origin is still refused", http.MethodPost, "/mcp", "127.0.0.1:17900", "vscode-file://vscode-app", "cross-site", http.StatusForbidden},
		{"prefix lookalike is not exempt", http.MethodPost, "/mcpx", "127.0.0.1:17900", "", "cross-site", http.StatusForbidden},
		{"api is not exempt", http.MethodGet, "/api/query/stats", "127.0.0.1:17900", "", "cross-site", http.StatusForbidden},
		{"otel is not exempt", http.MethodPost, "/otel/v1/traces", "127.0.0.1:17900", "", "cross-site", http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Host = tc.host
			req.Header.Set("Sec-Fetch-Site", tc.site)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s %s origin=%q site=%q: got %d, want %d", tc.method, tc.path, tc.origin, tc.site, rec.Code, tc.want)
			}
		})
	}
}
