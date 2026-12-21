package organizationrules

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

type oauthTestProvider struct {
	badResource    bool
	fileContent    string
	server         *httptest.Server
	registrations  atomic.Int32
	refreshes      atomic.Int32
	reads          atomic.Int32
	cimd, dcr      bool
	badIssuer      bool
	truncated      bool
	repeatOffset   bool
	redirect       string
	challenge      string
	refreshStarted chan struct{}
	releaseRefresh chan struct{}
	tokenError     atomic.Value
}

type oauthWaitingTransport struct{ started chan struct{} }

func (transport oauthWaitingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	close(transport.started)
	<-request.Context().Done()
	return nil, request.Context().Err()
}

func TestOAuthInterruptedExchangeStopsWaiting(t *testing.T) {
	for _, name := range []string{"exchange_interrupted", "session_canceled"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			workspace := NewWorkspace(t.TempDir())
			pending := &rulesOAuthPending{workspace: workspace.Root, ctx: ctx, cancel: cancel, created: time.Now(), state: "state", redirect: "http://127.0.0.1:33419/callback", client: RulesOAuthClient{ClientID: "client", TokenEndpoint: "https://provider.example.test/token"}, server: &http.Server{}, timer: time.NewTimer(time.Hour)}
			started := make(chan struct{})
			sessions := &RulesOAuthSignIns{pending: map[string]*rulesOAuthPending{"id": pending}, Client: &http.Client{Transport: oauthWaitingTransport{started: started}}}
			t.Cleanup(func() { sessions.Cancel("id") })
			response := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				request := httptest.NewRequest(http.MethodGet, pending.redirect+"?state=state&code=code", nil)
				sessions.callback(pending, response, request)
			}()
			<-started
			if name == "session_canceled" {
				sessions.Cancel("id")
			} else {
				cancel()
			}
			<-done
			if name == "exchange_interrupted" && !pending.failed {
				t.Fatal("expired exchange leaves a live sign-in waiting")
			}
			if pending.token.AccessToken != "" || response.Code != http.StatusBadRequest {
				t.Fatal("interrupted exchange completed sign-in", response.Code)
			}
			if status, err := sessions.Poll(context.Background(), "id", workspace); err == nil || status.Status == "pending" {
				t.Fatal("poll kept waiting after an interrupted exchange", status, err)
			}
			if len(sessions.pending) != 0 {
				t.Fatal("failed sign-in cannot be retried with a fresh session")
			}
		})
	}
}

func TestOAuthRejectedDCRClientRegistersAgain(t *testing.T) {
	for _, phase := range []string{"token", "callback", "refresh"} {
		for _, code := range []string{"invalid_client", "unauthorized_client", "invalid_grant", "temporarily_unavailable"} {
			t.Run(phase+"/"+code, func(t *testing.T) {
				provider, workspace := newOAuthTestProvider(t), oauthTestWorkspace(t)
				provider.tokenError.Store(code)
				socket, err := testOAuthListener()
				if err != nil {
					t.Fatal(err)
				}
				address, first := socket.Addr().String(), true
				sessions := &RulesOAuthSignIns{Listen: func() (net.Listener, error) {
					if first {
						first = false
						return socket, nil
					}
					return net.Listen("tcp", address)
				}}
				pending, err := sessions.Start(context.Background(), provider.input(), workspace)
				if err != nil {
					t.Fatal(err)
				}
				defer sessions.Cancel(pending.ID)
				if phase == "refresh" {
					client := sessions.pending[pending.ID].client
					sessions.Cancel(pending.ID)
					store, _ := workspace.Connections()
					connection := Connection{ID: strings.Repeat("f", 32), Name: "GitLab", Provider: "gitlab", ServerURL: provider.server.URL, CredentialType: "oauth", OAuth: &client}
					if err := store.persistOAuth(connection, rulesOAuthToken{AccessToken: "expired", RefreshToken: "refresh", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
						t.Fatal(err)
					}
					before, _ := store.Secrets.Get(rulesCredentialService, connection.ID)
					if _, err := store.credentialContext(context.Background(), connection); err == nil {
						t.Fatal("rejected refresh succeeded")
					}
					after, _ := store.Secrets.Get(rulesCredentialService, connection.ID)
					if before != after {
						t.Fatal("failed refresh changed saved credentials")
					}
				} else {
					authorization, _ := url.Parse(pending.AuthorizationURL)
					query, wantStatus := "code=first", http.StatusBadRequest
					if phase == "callback" {
						query, wantStatus = "error="+code, http.StatusOK
					}
					response, err := http.Get(provider.redirect + "?" + query + "&state=" + url.QueryEscape(authorization.Query().Get("state")))
					if err != nil {
						t.Fatal(err)
					}
					body, _ := io.ReadAll(response.Body)
					response.Body.Close()
					if response.StatusCode != wantStatus || strings.Contains(string(body), "error-body-canary") {
						t.Fatal("failed sign-in exposed details or succeeded", response.StatusCode)
					}
				}
				sessions.Cancel(pending.ID)
				provider.tokenError.Store("")
				retry, err := sessions.Start(context.Background(), provider.input(), workspace)
				if err != nil {
					t.Fatal(err)
				}
				defer sessions.Cancel(retry.ID)
				want := int32(1)
				if code == "invalid_client" || code == "unauthorized_client" {
					want = 2
				}
				if got := provider.registrations.Load(); got != want {
					t.Fatalf("registration attempts = %d, want %d", got, want)
				}
				authorization, _ := url.Parse(retry.AuthorizationURL)
				response, err := http.Get(provider.redirect + "?code=retry&state=" + url.QueryEscape(authorization.Query().Get("state")))
				if err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Fatal("new sign-in could not exchange its authorization code")
				}
				connected, err := sessions.Poll(context.Background(), retry.ID, workspace)
				if err != nil || connected.Status != "complete" {
					t.Fatal("sign-in did not recover", connected.Status, err)
				}
			})
		}
	}
}

func TestOAuthClientRejectionPreservesNewRegistrationAndReportsResetFailure(t *testing.T) {
	for _, unreadable := range []bool{false, true} {
		t.Run(fmt.Sprint("unreadable=", unreadable), func(t *testing.T) {
			provider, workspace := newOAuthTestProvider(t), oauthTestWorkspace(t)
			provider.tokenError.Store("invalid_client")
			sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
			status, err := sessions.Start(context.Background(), provider.input(), workspace)
			if err != nil {
				t.Fatal(err)
			}
			defer sessions.Cancel(status.ID)
			pending := sessions.pending[status.ID]
			replacement := pending.client
			replacement.ClientID += "-replacement"
			if unreadable {
				if err := os.Remove(pending.cachePath); err != nil {
					t.Fatal(err)
				}
				err = os.Mkdir(pending.cachePath, 0700)
			} else {
				raw, _ := json.Marshal(replacement)
				err = os.WriteFile(pending.cachePath, raw, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			authorization, _ := url.Parse(status.AuthorizationURL)
			response, err := http.Get(provider.redirect + "?code=rejected&state=" + url.QueryEscape(authorization.Query().Get("state")))
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			_, err = sessions.Poll(context.Background(), status.ID, workspace)
			if err == nil || strings.Contains(err.Error(), "error-body-canary") {
				t.Fatal("failed sign-in did not return a safe error", err)
			}
			if unreadable {
				if !strings.Contains(err.Error(), "use a token connection") {
					t.Fatal("cache failure has no recovery action", err)
				}
			} else {
				raw, readErr := os.ReadFile(pending.cachePath)
				var saved RulesOAuthClient
				if readErr != nil || json.Unmarshal(raw, &saved) != nil || saved != replacement {
					t.Fatal("rejected earlier attempt removed a different registration", readErr)
				}
			}
		})
	}
}

func TestOAuthResumesPendingSignIn(t *testing.T) {
	p, w := newOAuthTestProvider(t), oauthTestWorkspace(t)
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	first, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Cancel(first.ID)
	resumed, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil || resumed.ID == "" || resumed.ID == first.ID || resumed.AuthorizationURL != first.AuthorizationURL || p.registrations.Load() != 1 {
		t.Fatal("pending sign-in was not resumed", resumed, err)
	}
	sessions.Cancel(resumed.ID)
	if _, err := sessions.Poll(context.Background(), resumed.ID, w); err == nil {
		t.Fatal("resumed sign-in could not be cancelled")
	}
	if status, err := sessions.Poll(context.Background(), first.ID, w); err != nil || status.Status != "pending" {
		t.Fatal("cancelling the second caller interrupted the original sign-in", status, err)
	}
}

func TestOAuthConcurrentStartsReserveOneListener(t *testing.T) {
	p, w := newOAuthTestProvider(t), oauthTestWorkspace(t)
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	var listens atomic.Int32
	sessions := &RulesOAuthSignIns{Listen: func() (net.Listener, error) {
		if listens.Add(1) != 1 {
			return nil, errors.New("callback port is already reserved")
		}
		close(entered)
		<-release
		return testOAuthListener()
	}}
	type startResult struct {
		status RulesOAuthStatus
		err    error
	}
	start := func(ctx context.Context) <-chan startResult {
		done := make(chan startResult, 1)
		go func() {
			status, err := sessions.Start(ctx, p.input(), w)
			done <- startResult{status, err}
		}()
		return done
	}
	first := start(context.Background())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first start did not reach listener setup")
	}
	waiter, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if result := <-start(waiter); !errors.Is(result.err, context.DeadlineExceeded) {
		t.Fatalf("an overlapping request should wait and leave the first start alone: %v", result.err)
	}
	second := start(context.Background())
	unblock()
	owner, resumed := <-first, <-second
	t.Cleanup(func() {
		sessions.Cancel(owner.status.ID)
		sessions.Cancel(resumed.status.ID)
	})
	if owner.err != nil || resumed.err != nil || owner.status.ID == "" || resumed.status.ID == "" || resumed.status.ID == owner.status.ID ||
		resumed.status.AuthorizationURL != owner.status.AuthorizationURL || listens.Load() != 1 || p.registrations.Load() != 1 {
		t.Fatalf("overlapping starts did not share one session: %+v, %+v, listeners=%d", owner, resumed, listens.Load())
	}
	extra, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	sessions.Cancel(owner.status.ID)
	auth, err := url.Parse(resumed.status.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	callback := auth.Query().Get("redirect_uri") + "?state=" + url.QueryEscape(auth.Query().Get("state")) + "&code=one"
	response, err := (&http.Client{Timeout: 5 * time.Second}).Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("the remaining callers could not finish sign-in", response.StatusCode)
	}
	primary, err := sessions.Poll(context.Background(), resumed.status.ID, w)
	if err != nil || primary.Status != "complete" {
		t.Fatal(primary, err)
	}
	follower, err := sessions.Poll(context.Background(), extra.ID, w)
	if err != nil || follower.Status != "complete" || follower.Connection != primary.Connection || p.reads.Load() != 1 {
		t.Fatal("callers did not receive the same saved connection", follower, err)
	}
}

func TestOAuthFailedStartReleasesReservation(t *testing.T) {
	p, w := newOAuthTestProvider(t), oauthTestWorkspace(t)
	listens := 0
	sessions := &RulesOAuthSignIns{Listen: func() (net.Listener, error) {
		listens++
		if listens == 1 {
			return nil, errors.New("callback port temporarily unavailable")
		}
		return testOAuthListener()
	}}
	if _, err := sessions.Start(context.Background(), p.input(), w); err == nil {
		t.Fatal("initial listener failure did not reach the caller")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	next, err := sessions.Start(ctx, p.input(), w)
	t.Cleanup(func() { sessions.Cancel(next.ID) })
	if err != nil || next.ID == "" || listens != 2 {
		t.Fatalf("retry did not reserve a listener: %+v, %v", next, err)
	}
}

func TestOAuthCancellationKeepsReusableDCRClient(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(fmt.Sprint("cached=", cached), func(t *testing.T) {
			p, w := newOAuthTestProvider(t), oauthTestWorkspace(t)
			socket, err := testOAuthListener()
			if err != nil {
				t.Fatal(err)
			}
			defer socket.Close()
			address := socket.Addr().String()
			first := true
			sessions := &RulesOAuthSignIns{Listen: func() (net.Listener, error) {
				if first {
					first = false
					return socket, nil
				}
				return net.Listen("tcp", address)
			}}
			if cached {
				d, err := discoverRulesOAuth(context.Background(), p.input(), nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := sessions.register(context.Background(), d, "http://"+address+"/callback", w); err != nil {
					t.Fatal(err)
				}
			}
			pending, err := sessions.Start(context.Background(), p.input(), w)
			if err != nil {
				t.Fatal(err)
			}
			defer sessions.Cancel(pending.ID)
			sessions.Cancel(pending.ID)
			retry, err := sessions.Start(context.Background(), p.input(), w)
			if err != nil {
				t.Fatal(err)
			}
			defer sessions.Cancel(retry.ID)
			if p.registrations.Load() != 1 {
				t.Fatal("cancelled sign-in discarded its reusable public client registration")
			}
			store, err := w.Connections()
			if err != nil {
				t.Fatal(err)
			}
			if connections, err := store.List(); err != nil || len(connections) != 0 {
				t.Fatal("cancelled sign-in saved an account connection", connections, err)
			}
		})
	}
}

func TestOAuthDCRUsesAvailableLoopbackPort(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	fallback, err := listenRulesOAuth(occupied.Addr().String(), "dcr")
	if err != nil {
		t.Fatal(err)
	}
	defer fallback.Close()
	if fallback.Addr().String() == occupied.Addr().String() {
		t.Fatal("busy callback port was reused")
	}
	if socket, err := listenRulesOAuth(occupied.Addr().String(), "cimd"); err == nil {
		socket.Close()
		t.Fatal("CIMD changed its registered callback port")
	}
}

func TestOAuthShortLivedTokenUsesActualExpiryWithoutRefresh(t *testing.T) {
	for _, remaining := range []time.Duration{30 * time.Second, -time.Second} {
		previous := rulesOAuthToken{AccessToken: "short-lived", ExpiresAt: time.Now().Add(remaining)}
		next, err := refreshRulesOAuth(context.Background(), nil, RulesOAuthClient{}, previous, t.TempDir())
		if remaining > 0 {
			if err != nil || next != previous {
				t.Fatal("valid short-lived token was rejected", err)
			}
		} else if failureCode(err) != "needs_credential" {
			t.Fatal("expired token was reused", err)
		}
	}
}

func TestOAuthRefreshOutageDoesNotRequestNewCredentials(t *testing.T) {
	var status atomic.Int32
	status.Store(503)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status.Load() != 200 {
			w.WriteHeader(int(status.Load()))
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"recovered","refresh_token":"next","token_type":"Bearer","expires_in":3600}`)
	}))
	defer server.Close()
	store := connectionTestStore(t)
	c := Connection{ID: strings.Repeat("d", 32), Name: "GitLab", Provider: "gitlab", ServerURL: server.URL, CredentialType: "oauth", OAuth: &RulesOAuthClient{Issuer: server.URL, ClientID: "client", TokenEndpoint: server.URL + "/token", Resource: server.URL + "/api/v4/mcp", Registration: "dcr"}}
	if err := store.persistOAuth(c, rulesOAuthToken{AccessToken: "previous", RefreshToken: "refresh", TokenType: "Bearer", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	before, _ := store.Secrets.Get(rulesCredentialService, c.ID)
	if _, err := store.credentialContext(context.Background(), c); err == nil || failureCode(err) != "unavailable" {
		t.Fatal("outage was classified as a credential failure", err)
	}
	after, _ := store.Secrets.Get(rulesCredentialService, c.ID)
	if after != before {
		t.Fatal("outage changed credentials")
	}
	status.Store(400)
	if _, err := store.credentialContext(context.Background(), c); err == nil || failureCode(err) != "needs_credential" {
		t.Fatal("rejected grant was not classified as a credential failure", err)
	}
	status.Store(200)
	if token, err := store.credentialContext(context.Background(), c); err != nil || token != "recovered" {
		t.Fatal("retry could not recover", err)
	}
}

type oauthFileCredentials struct{ root string }

func (s oauthFileCredentials) path(service, account string) string {
	return filepath.Join(s.root, Digest([]byte(service+"\x00"+account)))
}
func (s oauthFileCredentials) Get(service, account string) (string, error) {
	b, e := os.ReadFile(s.path(service, account))
	return string(b), e
}
func (s oauthFileCredentials) Set(service, account, value string) error {
	return os.WriteFile(s.path(service, account), []byte(value), 0600)
}
func (s oauthFileCredentials) Delete(service, account string) error {
	return os.Remove(s.path(service, account))
}

func TestOAuthRefreshProcessHelper(t *testing.T) {
	root := os.Getenv("OBSTUDIO_TEST_OAUTH_PROCESS_ROOT")
	if root == "" {
		t.Skip("subprocess fixture")
	}
	store := &ConnectionStore{Root: root, Secrets: oauthFileCredentials{filepath.Join(root, "secrets")}}
	c, err := store.Get(strings.Repeat("e", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("OBSTUDIO_TEST_OAUTH_PROCESS_READY"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if token, err := store.credentialContext(ctx, c); err != nil || token != "shared-access" {
		t.Fatal("shared credential refresh failed", err)
	}
}

func TestOAuthRefreshIsSerializedAcrossProcesses(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	released := false
	var refreshes atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refreshes.Add(1) != 1 {
			http.Error(w, "invalid_grant", 400)
			return
		}
		close(entered)
		<-release
		_, _ = io.WriteString(w, `{"access_token":"shared-access","refresh_token":"rotated","token_type":"Bearer","expires_in":3600}`)
	}))
	defer provider.Close()
	defer func() {
		if !released {
			close(release)
		}
	}()
	root := t.TempDir()
	secrets := filepath.Join(root, "secrets")
	if err := os.Mkdir(secrets, 0700); err != nil {
		t.Fatal(err)
	}
	store := &ConnectionStore{Root: root, Secrets: oauthFileCredentials{secrets}}
	c := Connection{ID: strings.Repeat("e", 32), Name: "Shared", Provider: "gitlab", ServerURL: provider.URL, CredentialType: "oauth", OAuth: &RulesOAuthClient{Issuer: provider.URL, ClientID: "client", TokenEndpoint: provider.URL + "/token", Resource: provider.URL + "/api/v4/mcp", Registration: "dcr"}}
	if err := store.persistOAuth(c, rulesOAuthToken{AccessToken: "expired", RefreshToken: "one-use", TokenType: "Bearer", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	start := func(name string) (<-chan error, string) {
		ready := filepath.Join(root, name)
		cmd := exec.Command(os.Args[0], "-test.run=^TestOAuthRefreshProcessHelper$", "-test.count=1")
		cmd.Env = append(os.Environ(), "OBSTUDIO_TEST_OAUTH_PROCESS_ROOT="+root, "OBSTUDIO_TEST_OAUTH_PROCESS_READY="+ready)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		return done, ready
	}
	first, _ := start("first-ready")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first process did not refresh")
	}
	second, ready := start("second-ready")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second process did not start")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-second:
		t.Fatalf("second process did not wait for the shared refresh: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	released = true
	for _, done := range []<-chan error{first, second} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("credential process did not finish")
		}
	}
	if refreshes.Load() != 1 {
		t.Fatal("refresh token was reused", refreshes.Load())
	}
}

func newOAuthTestProvider(t *testing.T) *oauthTestProvider {
	t.Helper()
	p := &oauthTestProvider{dcr: true}
	p.server = ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			issuer := p.server.URL
			if p.badIssuer {
				issuer = "https://unexpected.example"
			}
			meta := map[string]any{"issuer": issuer, "authorization_endpoint": p.server.URL + "/oauth/authorize", "token_endpoint": p.server.URL + "/oauth/token", "code_challenge_methods_supported": []string{"S256"}, "client_id_metadata_document_supported": p.cimd}
			if p.dcr {
				meta["registration_endpoint"] = p.server.URL + "/oauth/register"
			}
			_ = json.NewEncoder(w).Encode(meta)
		case "/.well-known/oauth-protected-resource/api/v4/mcp":
			resource := p.server.URL + "/api/v4/mcp"
			if p.badResource {
				resource = "https://other.example/mcp"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": resource, "authorization_servers": []string{p.server.URL}})
		case "/oauth/register":
			p.registrations.Add(1)
			var input map[string]any
			_ = json.NewDecoder(r.Body).Decode(&input)
			if input["token_endpoint_auth_method"] != "none" || input["scope"] != "mcp" {
				t.Error("wrong public-client registration", input)
			}
			redirects := input["redirect_uris"].([]any)
			p.redirect = redirects[0].(string)
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "registered-client", "token_endpoint_auth_method": "none", "client_secret": "must-never-be-saved"})
		case "/oauth/token":
			_ = r.ParseForm()
			if code, _ := p.tokenError.Load().(string); code != "" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": "error-body-canary"})
				return
			}
			if r.Form.Get("grant_type") == "refresh_token" {
				if p.refreshStarted != nil {
					close(p.refreshStarted)
					<-p.releaseRefresh
				}
				p.refreshes.Add(1)
				if r.Form.Get("refresh_token") != "refresh-one" {
					t.Error("refresh token was lost")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access-two", "refresh_token": "refresh-two", "token_type": "Bearer", "expires_in": 3600})
				return
			}
			if p.challenge != "" && confluencePKCE(r.Form.Get("code_verifier")) != p.challenge {
				t.Error("PKCE verifier does not match")
			}
			if r.Form.Get("client_id") != "registered-client" || r.Form.Get("resource") != p.server.URL+"/api/v4/mcp" {
				t.Error("token exchange lost client or resource")
			}
			if r.Form.Get("code") == "reconnect" {
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "new-grant", "refresh_token": "new-refresh", "token_type": "Bearer", "expires_in": 3600})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access-one", "refresh_token": "refresh-one", "token_type": "Bearer", "expires_in": 3600})
		case "/api/v4/mcp":
			if r.Header.Get("Authorization") != "Bearer access-one" && r.Header.Get("Authorization") != "Bearer access-two" && r.Header.Get("Authorization") != "Bearer new-grant" {
				t.Error("file reader received wrong credential")
			}
			var rpc struct {
				ID     int            `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			var result any
			switch rpc.Method {
			case "initialize":
				w.Header().Set("Mcp-Session-Id", "test-session")
				result = map[string]any{"protocolVersion": "2025-11-25"}
			case "notifications/initialized":
				w.WriteHeader(202)
				return
			case "tools/list":
				result = map[string]any{"tools": []any{map[string]any{"name": "get_repository_file"}}}
			case "tools/call":
				p.reads.Add(1)
				if rpc.Params["name"] != "get_repository_file" {
					t.Error("OAuth attempted another tool")
				}
				content, truncated, instruction := sourceRulesA, false, ""
				if p.fileContent != "" {
					content = p.fileContent
				}
				if p.truncated {
					args := rpc.Params["arguments"].(map[string]any)
					mid := strings.Index(content, "\n") + 1
					if args["offset"] == float64(0) {
						content, truncated, instruction = content[:mid], true, "Read the remainder with offset=1"
						if p.repeatOffset {
							instruction = "Read the remainder with offset=0"
						}
					} else {
						content = content[mid:]
					}
				}
				size := len(sourceRulesA)
				if p.fileContent != "" {
					size = len(p.fileContent)
				}
				result = map[string]any{"structuredContent": map[string]any{"content": content, "system_instruction": instruction, "metadata": map[string]any{"size_bytes": size, "truncated": truncated}}}
			default:
				t.Error("unexpected provider method", rpc.Method)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.server.Close)
	return p
}

func TestOAuthReconnectWaitsForInFlightRefresh(t *testing.T) {
	p := newOAuthTestProvider(t)
	p.refreshStarted = make(chan struct{})
	p.releaseRefresh = make(chan struct{})
	releaseRefresh := sync.OnceFunc(func() { close(p.releaseRefresh) })
	defer releaseRefresh()
	w := oauthTestWorkspace(t)
	store, _ := w.Connections()
	c := Connection{ID: strings.Repeat("a", 32), Name: "GitLab", Provider: "gitlab", ServerURL: p.server.URL, CredentialType: "oauth", OAuth: &RulesOAuthClient{Issuer: p.server.URL, ClientID: "registered-client", TokenEndpoint: p.server.URL + "/oauth/token", Resource: p.server.URL + "/api/v4/mcp", Registration: "dcr"}}
	if err := store.persistOAuth(c, rulesOAuthToken{AccessToken: "access-one", RefreshToken: "refresh-one", TokenType: "Bearer", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	refreshed := make(chan error, 1)
	go func() { _, err := store.credentialContext(context.Background(), c); refreshed <- err }()
	<-p.refreshStarted
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	reconnect := p.input()
	reconnect.Connection = c.ID
	status, err := sessions.Start(context.Background(), reconnect, w)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Cancel(status.ID)
	authorization, _ := url.Parse(status.AuthorizationURL)
	response, err := http.Get(p.redirect + "?state=" + url.QueryEscape(authorization.Query().Get("state")) + "&code=reconnect")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	reconnected := make(chan error, 1)
	go func() {
		_, err := sessions.Poll(context.Background(), status.ID, w)
		reconnected <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for p.reads.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if p.reads.Load() == 0 {
		t.Fatal("reconnect did not verify the selected file")
	}
	select {
	case err := <-reconnected:
		t.Fatalf("reconnect committed before the in-flight refresh finished: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	releaseRefresh()
	if err := <-refreshed; err != nil {
		t.Fatal(err)
	}
	if err := <-reconnected; err != nil {
		t.Fatal(err)
	}
	secret, _ := store.Secrets.Get(rulesCredentialService, c.ID)
	if !strings.Contains(secret, "new-refresh") || strings.Contains(secret, "refresh-two") {
		t.Fatal("refresh replaced reconnected credentials")
	}
	input := p.input()
	input.Connection = c.ID
	if err := validateOAuthReconnect(w, input, p.server.URL+"/different"); err == nil {
		t.Fatal("reconnect changed server prefix")
	}
}

func TestOAuthRepeatedSignInNamesAndReconnect(t *testing.T) {
	p, w := newOAuthTestProvider(t), oauthTestWorkspace(t)
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	login := func(connection string) Connection {
		t.Helper()
		input := p.input()
		input.Connection = connection
		status, err := sessions.Start(context.Background(), input, w)
		if err != nil {
			t.Fatal(err)
		}
		defer sessions.Cancel(status.ID)
		authorization, _ := url.Parse(status.AuthorizationURL)
		response, err := http.Get(p.redirect + "?state=" + url.QueryEscape(authorization.Query().Get("state")) + "&code=one")
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		result, err := sessions.Poll(context.Background(), status.ID, w)
		if err != nil {
			t.Fatal(err)
		}
		return result.Connection.(Connection)
	}
	first, second := login(""), login("")
	if first.ID == second.ID || first.Name == second.Name {
		t.Fatal("separate sign-ins cannot be distinguished", first.Name, second.Name)
	}
	resumed := login(second.ID)
	if resumed.ID != second.ID || resumed.Name != second.Name {
		t.Fatal("reconnect changed the existing connection identity")
	}
}

func TestOAuthCancelWhileWaitingForConnectionStorePreventsCommit(t *testing.T) {
	p := newOAuthTestProvider(t)
	w := oauthTestWorkspace(t)
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	status, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Cancel(status.ID)
	u, _ := url.Parse(status.AuthorizationURL)
	response, err := http.Get(p.redirect + "?state=" + url.QueryEscape(u.Query().Get("state")) + "&code=one")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	connectionsMu.Lock()
	locked := true
	defer func() {
		if locked {
			connectionsMu.Unlock()
		}
	}()
	finished := make(chan error, 1)
	go func() { _, err := sessions.Poll(context.Background(), status.ID, w); finished <- err }()
	deadline := time.Now().Add(2 * time.Second)
	for p.reads.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if p.reads.Load() == 0 {
		t.Fatal("reader did not run")
	}
	// The completed read must wait behind the store lock held by this test.
	time.Sleep(20 * time.Millisecond)
	canceled := make(chan struct{})
	go func() { sessions.Cancel(status.ID); close(canceled) }()
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("Cancel waited behind an unrelated store operation")
	}
	connectionsMu.Unlock()
	locked = false
	if err := <-finished; err == nil {
		t.Fatal("canceled connection was committed")
	}
	store, _ := w.Connections()
	items, _ := store.List()
	if len(items) != 0 {
		t.Fatal("canceled sign-in saved a connection")
	}
}
func confluencePKCE(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
func oauthTestWorkspace(t *testing.T) *Workspace {
	w := NewWorkspace(t.TempDir())
	w.RepositoryConnections = &ConnectionStore{Root: filepath.Join(t.TempDir(), "connections"), Secrets: &testCredentials{values: map[string]string{}}}
	return w
}
func (p *oauthTestProvider) input() RulesOAuthInput {
	return RulesOAuthInput{Provider: "gitlab", ServerURL: p.server.URL, URL: p.server.URL + "/group/project/-/blob/main/rules.yaml"}
}
func testOAuthListener() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }

func TestOAuthDiscoveryOnlyOffersAdvertisedAutomaticRegistration(t *testing.T) {
	for _, tt := range []struct {
		name                                string
		cimd, dcr, available, needsMetadata bool
		method                              string
	}{{"neither", false, false, false, false, ""}, {"cimd", true, false, false, true, "cimd"}, {"dcr", false, true, true, false, "dcr"}, {"both", true, true, true, false, "dcr"}} {
		t.Run(tt.name, func(t *testing.T) {
			p := newOAuthTestProvider(t)
			p.cimd, p.dcr = tt.cimd, tt.dcr
			caps, err := (&RulesOAuthSignIns{}).Discover(context.Background(), p.input())
			if err != nil || caps.Available != tt.available || caps.Registration != tt.method || caps.NeedsClientMetadataURL != tt.needsMetadata {
				t.Fatal(caps, err)
			}
		})
	}
	p := newOAuthTestProvider(t)
	p.badIssuer = true
	if _, err := (&RulesOAuthSignIns{}).Discover(context.Background(), p.input()); err == nil {
		t.Fatal("foreign issuer accepted")
	}
}

func TestOAuthDCRSignInReadRefreshAndCredentialIsolation(t *testing.T) {
	p := newOAuthTestProvider(t)
	w := oauthTestWorkspace(t)
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	status, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Cancel(status.ID)
	authorization, _ := url.Parse(status.AuthorizationURL)
	p.challenge = authorization.Query().Get("code_challenge")
	if p.challenge == "" || authorization.Query().Get("code_challenge_method") != "S256" || authorization.Query().Get("scope") != "mcp" {
		t.Fatal("wrong authorization request")
	}
	callback := p.redirect + "?state=wrong&code=one"
	response, err := http.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != 400 {
		t.Fatal("bad state accepted")
	}
	pending, err := sessions.Poll(context.Background(), status.ID, w)
	if err != nil || pending.Status != "pending" {
		t.Fatal(pending, err)
	}
	callback = p.redirect + "?state=" + url.QueryEscape(authorization.Query().Get("state")) + "&code=one"
	response, err = http.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	text, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != 200 || strings.Contains(string(text), "access-one") {
		t.Fatal(response.StatusCode, string(text))
	}
	complete, err := sessions.Poll(context.Background(), status.ID, w)
	if err != nil || complete.Status != "complete" {
		t.Fatal(complete, err)
	}
	public, _ := json.Marshal(complete)
	if strings.Contains(string(public), "access-one") || strings.Contains(string(public), "refresh-one") || strings.Contains(string(public), "must-never") {
		t.Fatal("OAuth secret escaped into public metadata")
	}
	connection := complete.Connection.(Connection)
	store, _ := w.Connections()
	saved, err := store.Get(connection.ID)
	if err != nil || saved.CredentialType != "oauth" {
		t.Fatal(saved, err)
	}
	if _, err = os.Stat(filepath.Join(store.Root, connection.ID+".json")); !os.IsNotExist(err) {
		t.Fatal("OAuth metadata would break older clients")
	}
	metadata, _ := os.ReadFile(filepath.Join(store.Root, "oauth", connection.ID+".json"))
	if strings.Contains(string(metadata), "access-one") || strings.Contains(string(metadata), "refresh-one") {
		t.Fatal("secret saved outside keyring")
	}
	raw, _ := store.Secrets.Get(rulesCredentialService, connection.ID)
	var secret rulesOAuthToken
	_ = json.Unmarshal([]byte(raw), &secret)
	secret.ExpiresAt = time.Now().Add(-time.Minute)
	encoded, _ := json.Marshal(secret)
	_ = store.Secrets.Set(rulesCredentialService, connection.ID, string(encoded))
	token, err := store.credentialContext(context.Background(), saved)
	if err != nil || token != "access-two" || p.refreshes.Load() != 1 {
		t.Fatal(token, err)
	}
	rotated, _ := store.Secrets.Get(rulesCredentialService, connection.ID)
	if !strings.Contains(rotated, "refresh-two") {
		t.Fatal("rotating refresh token was not retained")
	}
	items, err := store.List()
	if err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	if _, err = sessions.Poll(context.Background(), status.ID, w); err == nil {
		t.Fatal("sign-in result was reusable")
	}
	// Reconnect replaces this connection's credentials instead of adding a duplicate.
	reconnect := p.input()
	reconnect.Connection = saved.ID
	status, err = sessions.Start(context.Background(), reconnect, w)
	if err != nil {
		t.Fatal(err)
	}
	authorization, _ = url.Parse(status.AuthorizationURL)
	p.challenge = authorization.Query().Get("code_challenge")
	response, err = http.Get(p.redirect + "?state=" + url.QueryEscape(authorization.Query().Get("state")) + "&code=two")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	complete, err = sessions.Poll(context.Background(), status.ID, w)
	if err != nil || complete.Connection.(Connection).ID != saved.ID {
		t.Fatal(complete, err)
	}
	items, err = store.List()
	if err != nil || len(items) != 1 {
		t.Fatal("reconnect created duplicate", items, err)
	}
	if err = store.Remove(connection.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Secrets.Get(rulesCredentialService, connection.ID); err == nil {
		t.Fatal("removed connection kept its token")
	}
}

func TestOAuthRepositoryReadsEveryPageAndRejectsRepeatedOffsets(t *testing.T) {
	p := newOAuthTestProvider(t)
	p.truncated = true
	c := Connection{Provider: "gitlab", ServerURL: p.server.URL, OAuth: &RulesOAuthClient{Resource: p.server.URL + "/api/v4/mcp"}}
	raw, _, err := readOAuthRepository(context.Background(), c, "access-one", nil, p.input().URL)
	if err != nil || string(raw) != sourceRulesA {
		t.Fatal(string(raw), err)
	}
	p.repeatOffset = true
	if _, _, err = readOAuthRepository(context.Background(), c, "access-one", nil, p.input().URL); err == nil {
		t.Fatal("repeated offset accepted")
	}
}

func TestOAuthCancellationAndMissingCIMDMetadataLeaveNoConnection(t *testing.T) {
	p := newOAuthTestProvider(t)
	w := oauthTestWorkspace(t)
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	status, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	sessions.Cancel(status.ID)
	if _, err = sessions.Poll(context.Background(), status.ID, w); err == nil {
		t.Fatal("canceled sign-in could complete")
	}
	store, _ := w.Connections()
	items, _ := store.List()
	if len(items) != 0 {
		t.Fatal("cancel persisted a connection")
	}
	p.cimd, p.dcr = true, false
	if _, err = sessions.Start(context.Background(), p.input(), w); err == nil || !strings.Contains(err.Error(), "metadata URL") {
		t.Fatal("CIMD-only server accepted missing client metadata", err)
	}
}

func TestOAuthCIMDUsesValidatedMetadataWithoutDCR(t *testing.T) {
	p := newOAuthTestProvider(t)
	p.cimd = true
	redirect := "http://127.0.0.1:33419/callback"
	bad := ""
	var metadata *httptest.Server
	metadata = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/client.json" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected metadata request", r.URL)
		}
		clientID := metadata.URL + "/client.json"
		if bad == "identity" {
			clientID = "https://other.example/client.json"
		}
		allowed := redirect
		if bad == "redirect" {
			allowed = "http://127.0.0.1:1/callback"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": clientID, "client_name": "Studio", "redirect_uris": []string{allowed}, "token_endpoint_auth_method": "none"})
	}))
	defer metadata.Close()
	input := p.input()
	input.ClientMetadataURL = metadata.URL + "/client.json"
	d, err := discoverRulesOAuth(context.Background(), input, nil)
	if err != nil || d.Capabilities.Registration != "cimd" || d.Capabilities.NeedsClientMetadataURL {
		t.Fatal(d.Capabilities, err)
	}
	sessions := &RulesOAuthSignIns{Client: metadata.Client()}
	client, err := sessions.register(context.Background(), d, redirect, oauthTestWorkspace(t))
	if err != nil || client.ClientID != input.ClientMetadataURL || p.registrations.Load() != 0 {
		t.Fatal(client, err)
	}
	for _, problem := range []string{"identity", "redirect"} {
		bad = problem
		if _, err := sessions.register(context.Background(), d, redirect, oauthTestWorkspace(t)); err == nil {
			t.Fatal("invalid CIMD accepted", problem)
		}
	}
}

func TestOAuthDeclinedSignInPreservesExistingConnections(t *testing.T) {
	p := newOAuthTestProvider(t)
	w := oauthTestWorkspace(t)
	store, _ := w.Connections()
	_ = store.Secrets.Set(rulesCredentialService, "existing", "pat-canary")
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	status, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Cancel(status.ID)
	authorization, _ := url.Parse(status.AuthorizationURL)
	response, err := http.Get(p.redirect + "?error=access_denied&state=" + url.QueryEscape(authorization.Query().Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if _, err = sessions.Poll(context.Background(), status.ID, w); err == nil {
		t.Fatal("declined sign-in passed")
	}
	items, err := store.List()
	if err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	if value, _ := store.Secrets.Get(rulesCredentialService, "existing"); value != "pat-canary" {
		t.Fatal("unrelated credential changed")
	}
}

func TestOAuthRepositoryReaderAcceptsDocumentsForConversion(t *testing.T) {
	p := newOAuthTestProvider(t)
	p.fileContent = "# Telemetry standards\nNever log passwords or access tokens.\n"
	c := Connection{Provider: "gitlab", ServerURL: p.server.URL, CredentialType: "oauth", OAuth: &RulesOAuthClient{Resource: p.server.URL + "/api/v4/mcp"}}
	raw, _, err := readOAuthRepository(context.Background(), c, "access-one", nil, strings.Replace(p.input().URL, "rules.yaml", "README.md", 1))
	if err != nil || string(raw) != p.fileContent {
		t.Fatalf("document read=%q error=%v", raw, err)
	}
}

func TestOAuthRemoteSourceSizeLimits(t *testing.T) {
	for _, test := range remoteSourceSizeCases() {
		for _, paginated := range []bool{false, true} {
			name := test.name
			if paginated {
				name += "/paginated"
			}
			t.Run(name, func(t *testing.T) {
				provider := newOAuthTestProvider(t)
				provider.fileContent = test.content
				provider.truncated = paginated
				workspace := oauthTestWorkspace(t)
				connection := Connection{ID: strings.Repeat("a", 32), Name: "Policy", Provider: "gitlab", ServerURL: provider.server.URL, CredentialType: "oauth", OAuth: &RulesOAuthClient{Issuer: provider.server.URL, ClientID: "client", TokenEndpoint: provider.server.URL + "/oauth/token", Resource: provider.server.URL + "/api/v4/mcp", Registration: "dcr"}}
				if err := workspace.RepositoryConnections.persistOAuth(connection, rulesOAuthToken{AccessToken: "access-one", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
				conversions := 0
				workspace.RemoteDocumentConverter = func(_ context.Context, _ string, source SourceDocument) (Conversion, error) {
					conversions++
					if source.Content != test.content || source.Format != "md" {
						t.Fatal("conversion did not receive the complete Markdown document")
					}
					return Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
				}
				link := strings.Replace(provider.input().URL, "rules.yaml", "README.md", 1)
				if err := workspace.SetSource(SourceConfig{Mode: "remote", URL: link, Connection: connection.ID, Agent: "codex"}); err != nil {
					t.Fatal(err)
				}
				doc, err := workspace.Resolve(context.Background())
				if test.wantError {
					if err == nil || conversions != 0 {
						t.Fatal("oversized input reached conversion or activation", err, conversions)
					}
					return
				}
				if err != nil || conversions != 1 || doc.YAML != sourceRulesA || doc.RulesSource.DocumentHash == "" {
					t.Fatal("supported document did not activate converted rules", err, conversions)
				}
			})
		}
	}
}

func TestOAuthDiscoveryRequiresTheSelectedGitLabFileReader(t *testing.T) {
	p := newOAuthTestProvider(t)
	p.badResource = true
	caps, err := (&RulesOAuthSignIns{}).Discover(context.Background(), p.input())
	if err == nil || caps.Available {
		t.Fatal("offered an unverified file reader", caps, err)
	}
}
