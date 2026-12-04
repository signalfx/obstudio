package confluenceauth

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestBrokerOAuthProofAndSingleUse(t *testing.T) {
	exchanges := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges++
		var input map[string]string
		_ = json.NewDecoder(r.Body).Decode(&input)
		if input["client_secret"] != "server-secret" || input["client_id"] != "app-id" {
			t.Error("missing confidential client authentication")
		}
		if input["grant_type"] == "authorization_code" && input["code"] != "auth-code" {
			t.Error(input)
		}
		_ = json.NewEncoder(w).Encode(Token{AccessToken: "oauth-secret", RefreshToken: "rotated-refresh", ExpiresIn: 3600, TokenType: "Bearer"})
	}))
	defer provider.Close()
	broker, err := New(Config{ClientID: "app-id", ClientSecret: "server-secret", CallbackURL: "https://connections.example.test/callback", TokenURL: provider.URL})
	if err != nil {
		t.Fatal(err)
	}
	h := broker.Handler()
	call := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	verifier := NewVerifier()
	start := call("/start", map[string]string{"challenge": Challenge(verifier)})
	var session struct {
		ID  string `json:"id"`
		URL string `json:"authorizationUrl"`
	}
	_ = json.Unmarshal(start.Body.Bytes(), &session)
	auth, _ := url.Parse(session.URL)
	if auth.Host != "auth.atlassian.com" || auth.Query().Get("state") != session.ID || auth.Query().Get("scope") != Scope {
		t.Fatal(session)
	}
	if strings.Contains(start.Body.String(), "secret") {
		t.Fatal("secret exposed before sign-in")
	}
	poll := func(v string) *httptest.ResponseRecorder {
		return call("/poll", map[string]string{"id": session.ID, "verifier": v})
	}
	if poll("wrong").Code != 410 {
		t.Fatal("unproven poll accepted")
	}
	if !strings.Contains(poll(verifier).Body.String(), "pending") {
		t.Fatal("missing pending status")
	}
	callback := httptest.NewRecorder()
	h.ServeHTTP(callback, httptest.NewRequest("GET", "/callback?state="+session.ID+"&code=auth-code", nil))
	if callback.Code != 200 || strings.Contains(callback.Body.String(), "oauth-secret") {
		t.Fatal(callback.Code, callback.Body)
	}
	if !strings.Contains(poll(verifier).Body.String(), "oauth-secret") {
		t.Fatal("token not delivered to proven client")
	}
	if poll(verifier).Code != 410 {
		t.Fatal("token delivered twice")
	}
	callback = httptest.NewRecorder()
	h.ServeHTTP(callback, httptest.NewRequest("GET", "/callback?state="+session.ID+"&code=auth-code", nil))
	if callback.Code != 400 || exchanges != 1 {
		t.Fatal(callback.Code, exchanges)
	}
	refreshed := call("/refresh", map[string]string{"refresh_token": "old-refresh"})
	if refreshed.Code != 200 || !strings.Contains(refreshed.Body.String(), "rotated-refresh") {
		t.Fatal(refreshed.Code)
	}
	for _, path := range []string{"/start", "/poll", "/refresh"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader("{}")))
		if w.Code != 415 {
			t.Fatal(path, w.Code)
		}
	}
}
func TestBrokerDeniedExpiredAndBusy(t *testing.T) {
	b, _ := New(Config{ClientID: "app", ClientSecret: "secret", CallbackURL: "https://connections.example.test/callback"})
	h := b.Handler()
	verifier := NewVerifier()
	b.sessions["expired"] = &session{Challenge: Challenge(verifier), Created: time.Now().Add(-Lifetime - time.Second)}
	b.sessions["denied"] = &session{Challenge: Challenge(verifier), Created: time.Now()}
	callback := httptest.NewRecorder()
	h.ServeHTTP(callback, httptest.NewRequest("GET", "/callback?state=denied&error=access_denied", nil))
	if callback.Code != 400 {
		t.Fatal(callback.Code)
	}
	for _, id := range []string{"expired", "denied"} {
		raw, _ := json.Marshal(map[string]string{"id": id, "verifier": verifier})
		req := httptest.NewRequest("POST", "/poll", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code == 200 {
			t.Fatal(id, w.Body)
		}
	}
	if _, err := New(Config{ClientID: "app", ClientSecret: "secret", CallbackURL: "http://external.test/callback"}); err == nil {
		t.Fatal("unencrypted callback accepted")
	}
	// Provider response bodies (including secrets) never reach browser errors.
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = io.WriteString(w, "provider-secret")
	}))
	defer p.Close()
	b.cfg.TokenURL = p.URL
	b.sessions["failed"] = &session{Challenge: Challenge(verifier), Created: time.Now()}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/callback?state=failed&code=x", nil))
	if strings.Contains(w.Body.String(), "provider-secret") {
		t.Fatal("provider error leaked")
	}
}

func TestBrokerOneClientCannotFillGlobalSessionLimit(t *testing.T) {
	broker, _ := New(Config{ClientID: "app", ClientSecret: "secret", CallbackURL: "https://connections.example.test/callback"})
	h := broker.Handler()
	body, _ := json.Marshal(map[string]string{"challenge": Challenge(NewVerifier())})
	call := func(address string) int {
		r := httptest.NewRequest("POST", "/start", bytes.NewReader(body))
		r.RemoteAddr = address
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 8; i++ {
		if code := call("192.0.2.1:1234"); code != 200 {
			t.Fatal(code)
		}
	}
	if code := call("192.0.2.1:1234"); code != 429 {
		t.Fatal("client limit missing", code)
	}
	if code := call("192.0.2.2:1234"); code != 200 {
		t.Fatal("another client blocked", code)
	}
}

func TestBrokerTrustedProxyKeepsClientLimitsSeparate(t *testing.T) {
	broker, err := New(Config{ClientID: "app", ClientSecret: "secret", CallbackURL: "https://connections.example.test/callback", TrustedProxyCIDR: "127.0.0.1/32"})
	if err != nil {
		t.Fatal(err)
	}
	h := broker.Handler()
	body, _ := json.Marshal(map[string]string{"challenge": Challenge(NewVerifier())})
	call := func(remote, client string) int {
		r := httptest.NewRequest("POST", "/start", bytes.NewReader(body))
		r.RemoteAddr = remote
		r.Header.Set("X-Real-IP", client)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := 0; i < 8; i++ {
		if code := call("127.0.0.1:1234", "192.0.2.1"); code != 200 {
			t.Fatal(code)
		}
	}
	if code := call("127.0.0.1:1234", "192.0.2.1"); code != 429 {
		t.Fatal(code)
	}
	if code := call("127.0.0.1:1234", "192.0.2.2"); code != 200 {
		t.Fatal("proxy merged users", code)
	}
	if code := call("127.0.0.1:1234", ""); code != 400 {
		t.Fatal("missing client IP accepted", code)
	}
	for i := 0; i < 8; i++ {
		if code := call("192.0.2.3:1234", "198.51.100.1"); code != 200 {
			t.Fatal(code)
		}
	}
	if code := call("192.0.2.3:1234", "198.51.100.2"); code != 429 {
		t.Fatal("untrusted forwarding header bypassed limit", code)
	}
}
