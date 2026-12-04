package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

func TestRulesOAuthAPIRegistrationAndCancel(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", t.TempDir())
	var provider *httptest.Server
	provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("public discovery received credentials")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{"issuer": provider.URL, "authorization_endpoint": provider.URL + "/authorize", "token_endpoint": provider.URL + "/token", "registration_endpoint": provider.URL + "/register", "code_challenge_methods_supported": []string{"S256"}})
		case "/.well-known/oauth-protected-resource/api/v4/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": provider.URL + "/api/v4/mcp", "authorization_servers": []string{provider.URL}})
		case "/register":
			fmt.Fprint(w, `{"client_id":"registered","token_endpoint_auth_method":"none"}`)
		default:
			t.Error("unexpected request", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	mux := http.NewServeMux()
	registerRulesOAuthWithSessions(mux, organizationrules.NewWorkspace(t.TempDir()), &organizationrules.RulesOAuthSignIns{Listen: func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }})
	call := func(action, body, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://127.0.0.1:3000/api/organization/rules/connections/oauth/"+action, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, r)
		return response
	}
	input, _ := json.Marshal(map[string]string{"provider": "gitlab", "url": provider.URL + "/org/policy/-/blob/main/rules.yaml"})
	if response := call("discover", string(input), "https://unrelated.example"); response.Code != 403 {
		t.Fatal("foreign browser origin accepted", response.Code)
	}
	if response := call("discover", `{"provider":"gitlab","unexpected":true}`, ""); response.Code != 400 {
		t.Fatal(response.Code, response.Body)
	}
	response := call("discover", string(input), "")
	if response.Code != 200 || !bytes.Contains(response.Body.Bytes(), []byte(`"registration":"dcr"`)) {
		t.Fatal(response.Code, response.Body)
	}
	response = call("start", string(input), "")
	if response.Code != 200 {
		t.Fatal(response.Code, response.Body)
	}
	var status organizationrules.RulesOAuthStatus
	_ = json.Unmarshal(response.Body.Bytes(), &status)
	if status.ID == "" || !strings.HasPrefix(status.AuthorizationURL, provider.URL+"/authorize?") {
		t.Fatal(status)
	}
	payload, _ := json.Marshal(map[string]string{"id": status.ID})
	if response = call("poll", string(payload), ""); response.Code != 200 || !strings.Contains(response.Body.String(), `"pending"`) {
		t.Fatal(response.Code, response.Body)
	}
	if response = call("cancel", string(payload), ""); response.Code != 200 {
		t.Fatal(response.Code, response.Body)
	}
	if response = call("poll", string(payload), ""); response.Code != 422 {
		t.Fatal("canceled login could resume", response.Code, response.Body)
	}
}
