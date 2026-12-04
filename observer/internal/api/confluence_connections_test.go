package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

type confluenceAPICredentials map[string]string

func (c confluenceAPICredentials) Get(_, id string) (string, error) {
	if c[id] == "" {
		return "", errors.New("missing")
	}
	return c[id], nil
}
func (c confluenceAPICredentials) Set(_, id, secret string) error { c[id] = secret; return nil }
func (c confluenceAPICredentials) Delete(_, id string) error      { delete(c, id); return nil }

func TestConfluenceCloudAPITokenAPI(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "org.atlassian.net" || r.URL.Path != "/wiki/api/v2/pages/123" {
			t.Fatalf("unexpected Cloud request %s", r.URL)
		}
		email, token, ok := r.BasicAuth()
		if !ok || email != "reader@example.com" || token != "cloud-canary-token" {
			t.Fatal("missing API-token credentials")
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Request: r, Body: io.NopCloser(strings.NewReader(`{"id":"123","title":"Telemetry","version":{"number":8},"body":{"storage":{"value":"<p>Use JSON logs</p>"}}}`))}, nil
	})
	workspace := organizationrules.NewWorkspace(t.TempDir())
	workspace.DocumentConnections = &organizationrules.DocumentConnectionStore{Root: t.TempDir(), Secrets: confluenceAPICredentials{}}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	call := func(action string, input map[string]string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(input)
		r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/documents/"+action, bytes.NewReader(raw))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), "cloud-canary-token") || strings.Contains(w.Body.String(), "reader@example.com") {
			t.Fatal("credentials returned by API")
		}
		return w
	}
	input := map[string]string{"url": "https://org.atlassian.net/wiki/spaces/S/pages/123", "credentialType": "api-token", "email": "reader@example.com", "token": "cloud-canary-token"}
	connected := call("connect", input)
	if connected.Code != 200 {
		t.Fatal(connected.Code, connected.Body)
	}
	var result struct {
		Connection organizationrules.DocumentConnection `json:"connection"`
	}
	_ = json.Unmarshal(connected.Body.Bytes(), &result)
	if result.Connection.CredentialType != "api-token" {
		t.Fatal(result)
	}
	if loaded := call("load", map[string]string{"url": input["url"], "connection": result.Connection.ID}); loaded.Code != 200 {
		t.Fatal(loaded.Code, loaded.Body)
	}
	delete(input, "email")
	if failed := call("connect", input); failed.Code != 422 {
		t.Fatal(failed.Code, failed.Body)
	}
	input["credentialType"] = "unknown"
	if failed := call("connect", input); failed.Code != 422 {
		t.Fatal(failed.Code, failed.Body)
	}
}

func TestConfluenceDocumentAPI(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer api-canary-token" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"id":"123","title":"Telemetry","version":{"number":8},"body":{"storage":{"value":"<p>Use JSON logs</p>"}}}`))
	}))
	defer provider.Close()
	workspace := organizationrules.NewWorkspace(t.TempDir())
	workspace.DocumentConnections = &organizationrules.DocumentConnectionStore{Root: t.TempDir(), Secrets: confluenceAPICredentials{}}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules/documents/"+path, bytes.NewReader(raw))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	result := call("POST", "connect", map[string]string{"url": provider.URL + "/pages/123", "token": "api-canary-token"})
	if result.Code != 200 || strings.Contains(result.Body.String(), "api-canary-token") {
		t.Fatal(result.Code, result.Body)
	}
	var connected struct {
		Connection organizationrules.DocumentConnection `json:"connection"`
		Source     organizationrules.SourceDocument     `json:"source"`
	}
	_ = json.Unmarshal(result.Body.Bytes(), &connected)
	if connected.Source.Version != 8 {
		t.Fatal(connected.Source)
	}
	result = call("POST", "load", map[string]string{"url": provider.URL + "/pages/123", "connection": connected.Connection.ID})
	if result.Code != 200 {
		t.Fatal(result.Code, result.Body)
	}
	result = call("GET", "connections", nil)
	if result.Code != 200 || strings.Contains(result.Body.String(), "api-canary-token") {
		t.Fatal(result.Code, result.Body)
	}
	result = call("POST", "connect", map[string]string{"url": provider.URL + "/pages/123", "token": "invalid"})
	if result.Code != 422 || !strings.Contains(result.Body.String(), "401") {
		t.Fatal(result.Code, result.Body)
	}
	document, err := workspace.Read()
	if err != nil || document.Exists {
		t.Fatal("document import saved active rules", document, err)
	}
	// Failed document access leaves unrelated rules APIs usable.
	r := httptest.NewRequest("GET", "http://127.0.0.1:3000/api/organization/rules", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}

func TestConfluenceRemoteSourceAPIUsesFreshPageAndLeavesLocalRulesAlone(t *testing.T) {
	calls := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"id":"123","title":"Telemetry","version":{"number":8},"body":{"storage":{"value":"<p>Use JSON logs</p>"}}}`))
	}))
	defer provider.Close()
	workspace := organizationrules.NewWorkspace(t.TempDir())
	conversions := 0
	const rules = "apiVersion: obstudio.rules/v1alpha4\nscope: organization\nrules: []\nguidance:\n  - id: R1\n    text: Use JSON logs.\n"
	workspace.RemoteDocumentConverter = func(_ context.Context, agent string, source organizationrules.SourceDocument) (organizationrules.Conversion, error) {
		conversions++
		return organizationrules.Conversion{YAML: rules, Coverage: organizationrules.ConversionCoverage{Completeness: "accounted"}}, nil
	}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	call := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/"+path, bytes.NewReader(raw))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	result := call("source", organizationrules.SourceConfig{Mode: "remote", Provider: "confluence", URL: provider.URL + "/pages/123", Agent: "codex"})
	if result.Code != 200 {
		t.Fatal(result.Code, result.Body)
	}
	var doc organizationrules.Document
	_ = json.Unmarshal(result.Body.Bytes(), &doc)
	if doc.SourceConfig.Provider != "confluence" || doc.RulesSource.DocumentVersion != 8 || doc.YAML != rules {
		t.Fatal(doc)
	}
	result = call("resolve", organizationrules.LoadRequest{Required: true})
	if result.Code != 200 {
		t.Fatal(result.Code, result.Body)
	}
	if calls != 2 || conversions != 1 {
		t.Fatal(calls, conversions)
	}
	local, err := workspace.Read()
	if err != nil || local.Exists {
		t.Fatal("changed the local file", local, err)
	}
}
