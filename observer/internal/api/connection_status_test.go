package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
	"github.com/zalando/go-keyring"
)

type savedAPICredentials map[string]string

func (s savedAPICredentials) Get(service, id string) (string, error) {
	if v := s[service+id]; v != "" {
		return v, nil
	}
	return "", keyring.ErrNotFound
}
func (s savedAPICredentials) Set(service, id, value string) error { s[service+id] = value; return nil }
func (s savedAPICredentials) Delete(service, id string) error     { delete(s, service+id); return nil }

func TestConnectionStatusAndDisconnectAPI(t *testing.T) {
	for _, provider := range []string{"github", "gitlab", "confluence"} {
		t.Run(provider, func(t *testing.T) {
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/user") {
					w.WriteHeader(403)
					return
				}
				if provider == "confluence" {
					_, _ = w.Write([]byte(`{"id":"123","title":"Policy","version":{"number":1},"body":{"storage":{"value":"<p>Use JSON logs</p>"}}}`))
					return
				}
				_, _ = w.Write([]byte("apiVersion: obstudio.rules/v1alpha5\nscope: organization\nguidance:\n  - id: R1\n    text: Use JSON logs\n"))
			}))
			defer server.Close()
			workspace := organizationrules.NewWorkspace(t.TempDir())
			secrets := savedAPICredentials{}
			workspace.RepositoryConnections = &organizationrules.ConnectionStore{Root: t.TempDir(), Secrets: secrets}
			workspace.DocumentConnections = &organizationrules.DocumentConnectionStore{Root: t.TempDir(), Secrets: secrets}
			link := server.URL + "/org/policy/-/blob/main/rules.yaml"
			id := ""
			if provider == "confluence" {
				link = server.URL + "/pages/123"
				c, _, err := workspace.DocumentConnections.ConnectPAT(context.Background(), link, "credential-canary", "")
				if err != nil {
					t.Fatal(err)
				}
				id = c.ID
			} else {
				if provider == "github" {
					link = server.URL + "/org/policy/blob/main/rules.yaml"
				}
				c, err := workspace.RepositoryConnections.Save(context.Background(), organizationrules.ConnectionInput{Connection: organizationrules.Connection{Name: "Rules connection", Provider: provider, ServerURL: server.URL}, Token: "credential-canary"}, link)
				if err != nil {
					t.Fatal(err)
				}
				id = c.ID
			}
			config := organizationrules.SourceConfig{Mode: "remote", URL: link, Connection: id}
			if provider == "confluence" {
				config.Provider = "confluence"
				config.Agent = "codex"
			}
			if err := workspace.SetSource(config); err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			registerRulesConnections(mux, workspace)
			call := func(method, path string, body any) *httptest.ResponseRecorder {
				b, _ := json.Marshal(body)
				req := httptest.NewRequest(method, "http://127.0.0.1:3000/api/organization/rules/connections/"+path, bytes.NewReader(b))
				req.RemoteAddr = "127.0.0.1:1234"
				req.Header.Set("Content-Type", "application/json")
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, req)
				return res
			}
			status := call("GET", "status?id="+id, nil)
			if status.Code != 200 || !strings.Contains(status.Body.String(), `"status":"connected"`) || strings.Contains(status.Body.String(), "credential-canary") {
				t.Fatal(status.Code, status.Body)
			}
			disconnected := call("POST", "disconnect", map[string]string{"id": id})
			if disconnected.Code != 200 || !strings.Contains(disconnected.Body.String(), `"status":"disconnected"`) {
				t.Fatal(disconnected.Code, disconnected.Body)
			}
			after, err := workspace.SourceConfig()
			if err != nil || after.Connection != id || after.URL != link || after.Mode != "remote" {
				t.Fatal("disconnect changed selected source", after, err)
			}
			if result := call("POST", "test", map[string]string{"id": id, "url": link}); result.Code != 422 {
				t.Fatal("disconnected credential was used", result.Code)
			}
			if result := call("GET", "status?id=../../wrong", nil); result.Code != 422 {
				t.Fatal("invalid ID accepted", result.Code)
			}
			if result := call("POST", "disconnect", map[string]string{"id": id}); result.Code != 200 {
				t.Fatal("retry failed", result.Code, result.Body)
			}
		})
	}
}
