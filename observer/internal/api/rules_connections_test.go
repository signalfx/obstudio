package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func TestRulesConnectionAPI(t *testing.T) {
	t.Setenv("RULES_API_TOKEN", "file-read-credential")
	raw, _ := os.ReadFile("../organizationrules/testdata/rules.yaml")
	provider := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "file-read-credential" {
			w.WriteHeader(401)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/user") {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write(raw)
	}))
	defer provider.Close()
	workspace := organizationrules.NewWorkspace(t.TempDir())
	workspace.RepositoryConnections = &organizationrules.ConnectionStore{Root: t.TempDir(), Secrets: savedAPICredentials{}}
	mux := http.NewServeMux()
	registerOrganizationRules(mux, workspace)
	call := func(method, path string, body any) *httptest.ResponseRecorder {
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules"+path, bytes.NewReader(data))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, r)
		return response
	}
	link := provider.URL + "/org/rules/-/blob/main/rules.yaml"
	for _, value := range []any{"RULES_API_TOKEN", "", nil} {
		result := call("POST", "/connections/save", map[string]any{"tokenEnv": value})
		if result.Code != http.StatusBadRequest || !strings.Contains(result.Body.String(), "Studio CLI") {
			t.Fatalf("expected web Save to reject tokenEnv, got %d %s", result.Code, result.Body)
		}
	}
	connected := call("POST", "/connections/save", map[string]string{
		"name": "Private GitLab", "provider": "gitlab", "serverUrl": provider.URL, "token": "file-read-credential", "url": link,
	})
	if connected.Code != http.StatusOK {
		t.Fatal(connected.Code, connected.Body)
	}
	c, err := workspace.RepositoryConnections.Save(context.Background(), organizationrules.ConnectionInput{
		Connection: organizationrules.Connection{Name: "CLI-managed GitLab", Provider: "gitlab", ServerURL: provider.URL, TokenEnv: "RULES_API_TOKEN"},
	}, link)
	if err != nil {
		t.Fatal(err)
	}
	for _, response := range []*httptest.ResponseRecorder{connected, call("GET", "/connections", nil)} {
		if strings.Contains(response.Body.String(), "file-read-credential") {
			t.Fatal("API exposed token")
		}
	}
	selected := call("POST", "/source", organizationrules.SourceConfig{Mode: "remote", URL: link, Connection: c.ID})
	if selected.Code != 200 {
		t.Fatal(selected.Code, selected.Body)
	}
	if result := call("POST", "/connections/remove", map[string]string{"id": c.ID}); result.Code != 409 {
		t.Fatal(result.Code)
	}
	if result := call("POST", "/connections/test", map[string]string{"id": c.ID, "url": link}); result.Code != 200 {
		t.Fatal(result.Code, result.Body)
	}
	t.Setenv("RULES_API_TOKEN", "bad")
	if result := call("POST", "/connections/test", map[string]string{"id": c.ID, "url": link}); result.Code != 422 || !strings.Contains(result.Body.String(), "401") {
		t.Fatal(result.Code, result.Body)
	}
	if result := call("POST", "/source", organizationrules.SourceConfig{Mode: "local"}); result.Code != 200 {
		t.Fatal(result.Code)
	}
	if result := call("POST", "/connections/remove", map[string]string{"id": c.ID}); result.Code != 200 {
		t.Fatal(result.Code, result.Body)
	}
}

func TestConnectionAPIHandlesConfluenceConnections(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	provider := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer document-token" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"id":"123","title":"Policy","version":{"number":1},"body":{"storage":{"value":"<p>Use JSON logs.</p>"}}}`))
	}))
	defer provider.Close()
	credentials := confluenceAPICredentials{}
	documents := &organizationrules.DocumentConnectionStore{Root: t.TempDir(), Secrets: credentials}
	link := provider.URL + "/pages/123"
	connection, _, err := documents.ConnectPAT(context.Background(), link, "document-token", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace := organizationrules.NewWorkspace(t.TempDir())
	workspace.DocumentConnections = documents
	mux := http.NewServeMux()
	registerRulesConnections(mux, workspace)
	call := func(action string) *httptest.ResponseRecorder {
		data, _ := json.Marshal(map[string]string{"id": connection.ID, "url": link})
		r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/connections/"+action, bytes.NewReader(data))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		result := httptest.NewRecorder()
		mux.ServeHTTP(result, r)
		return result
	}
	verified := call("test")
	if verified.Code != 200 || !strings.Contains(verified.Body.String(), `"documentHash"`) || strings.Contains(verified.Body.String(), `"rulesHash"`) {
		t.Fatal("document connection was treated as a repository", verified.Code, verified.Body)
	}
	if err := workspace.SetSource(organizationrules.SourceConfig{Mode: "remote", Provider: "confluence", URL: link, Connection: connection.ID, Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	if result := call("remove"); result.Code != 409 {
		t.Fatal("removed the selected Confluence connection", result.Code)
	}
	if err := workspace.SetSource(organizationrules.SourceConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	if result := call("remove"); result.Code != 200 {
		t.Fatal(result.Code, result.Body)
	}
	if len(credentials) != 0 {
		t.Fatal("document credential was retained")
	}
	if items, err := documents.List(); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
}

func TestRulesConnectionRemoveReportsUnreadableSourceSettings(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	workspace := organizationrules.NewWorkspace(t.TempDir())
	if err := workspace.SetSource(organizationrules.SourceConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workspace.RootPath(organizationrules.SourceConfigPath), []byte("{broken settings"), 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerRulesConnections(mux, workspace)
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:3000/api/organization/rules/connections/remove", strings.NewReader(`{"id":"unused-connection"}`))
	request.RemoteAddr = "127.0.0.1:12345"
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "cannot read rules source settings") || strings.Contains(response.Body.String(), "select another") {
		t.Fatal("source read failure became a selected-connection conflict", response.Code, response.Body)
	}
}
