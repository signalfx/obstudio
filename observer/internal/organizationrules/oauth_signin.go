package organizationrules

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type rulesOAuthToken struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresIn    int64     `json:"expires_in,omitempty"`
	TokenType    string    `json:"token_type"`
	ExpiresAt    time.Time `json:"expiresAt,omitempty"`
}

const rulesOAuthLifetime = 15 * time.Minute

var errRulesOAuthClientRejected = errors.New("OAuth client registration was rejected")

type RulesOAuthSignIns struct {
	mu       sync.Mutex
	pending  map[string]*rulesOAuthPending
	starting map[rulesOAuthStartKey]*rulesOAuthStart
	Client   *http.Client
	Listen   func() (net.Listener, error)
}

type rulesOAuthStartKey struct {
	input     RulesOAuthInput
	workspace string
}

type rulesOAuthStart struct {
	done chan struct{}
	err  error
}

type rulesOAuthPending struct {
	input                     RulesOAuthInput
	discovery                 rulesOAuthDiscovery
	client                    RulesOAuthClient
	verifier, state, redirect string
	token                     rulesOAuthToken
	server                    *http.Server
	created                   time.Time
	failed                    bool
	exchanging                bool
	completing                bool
	result                    *RulesOAuthStatus
	timer                     *time.Timer
	cancel                    context.CancelFunc
	ctx                       context.Context
	workspace                 string
	cachePath                 string
	failureMessage            string
}

type RulesOAuthStatus struct {
	ID               string          `json:"id,omitempty"`
	AuthorizationURL string          `json:"authorizationUrl,omitempty"`
	Status           string          `json:"status"`
	Connection       any             `json:"connection,omitempty"`
	Source           *SourceDocument `json:"source,omitempty"`
}

func (s *RulesOAuthSignIns) Discover(ctx context.Context, input RulesOAuthInput) (RulesOAuthCapabilities, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	d, err := discoverRulesOAuth(ctx, input, s.Client)
	return d.Capabilities, err
}

func (s *RulesOAuthSignIns) Start(ctx context.Context, input RulesOAuthInput, w *Workspace) (RulesOAuthStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	key := rulesOAuthStartKey{input: input, workspace: w.Root}
	for {
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return RulesOAuthStatus{}, err
		}
		for _, pending := range s.pending {
			if pending.input == input && pending.workspace == w.Root && !pending.failed && pending.result == nil && time.Since(pending.created) < rulesOAuthLifetime {
				id, err := documentID()
				if err != nil {
					s.mu.Unlock()
					return RulesOAuthStatus{}, err
				}
				s.pending[id] = pending
				s.mu.Unlock()
				return rulesOAuthAuthorization(id, pending), nil
			}
		}
		if starting := s.starting[key]; starting != nil {
			s.mu.Unlock()
			select {
			case <-starting.done:
				if starting.err != nil && !errors.Is(starting.err, context.Canceled) && !errors.Is(starting.err, context.DeadlineExceeded) {
					return RulesOAuthStatus{}, starting.err
				}
				continue
			case <-ctx.Done():
				return RulesOAuthStatus{}, ctx.Err()
			}
		}
		if s.starting == nil {
			s.starting = make(map[rulesOAuthStartKey]*rulesOAuthStart)
		}
		starting := &rulesOAuthStart{done: make(chan struct{})}
		s.starting[key] = starting
		s.mu.Unlock()
		status, err := s.start(ctx, input, w)
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		s.mu.Lock()
		starting.err = err
		delete(s.starting, key)
		close(starting.done)
		s.mu.Unlock()
		return status, err
	}
}

func (s *RulesOAuthSignIns) start(ctx context.Context, input RulesOAuthInput, w *Workspace) (RulesOAuthStatus, error) {
	if err := validateOAuthReconnect(w, input, ""); err != nil {
		return RulesOAuthStatus{}, err
	}
	d, err := discoverRulesOAuth(ctx, input, s.Client)
	if err != nil {
		return RulesOAuthStatus{}, err
	}
	if err := validateOAuthReconnect(w, input, d.Server); err != nil {
		return RulesOAuthStatus{}, err
	}
	if d.Capabilities.NeedsClientMetadataURL {
		return RulesOAuthStatus{}, errors.New("OAuth needs an administrator-configured client metadata URL; use a token connection")
	}
	if !d.Capabilities.Available {
		return RulesOAuthStatus{}, errors.New("this server does not advertise automatic OAuth registration; use a token connection")
	}
	listener := s.Listen
	if listener == nil {
		listener = func() (net.Listener, error) { return listenRulesOAuth("127.0.0.1:33419", d.Capabilities.Registration) }
	}
	socket, err := listener()
	if err != nil {
		return RulesOAuthStatus{}, errors.New("cannot open the local sign-in callback; close any other sign-in and retry, or use a token")
	}
	ok := false
	defer func() {
		if !ok {
			_ = socket.Close()
		}
	}()
	redirect := "http://" + socket.Addr().String() + "/callback"
	client, err := s.register(ctx, d, redirect, w)
	if err != nil {
		return RulesOAuthStatus{}, err
	}
	sessionCtx, stop := context.WithCancel(context.Background())
	p := &rulesOAuthPending{input: input, discovery: d, client: client, verifier: newRulesOAuthVerifier(), state: newRulesOAuthVerifier(), redirect: redirect, created: time.Now(), ctx: sessionCtx, cancel: stop, workspace: w.Root}
	if client.Registration == "dcr" {
		store, err := w.Connections()
		if err != nil {
			stop()
			return RulesOAuthStatus{}, err
		}
		p.cachePath = rulesOAuthCachePath(store.Root, d, redirect)
	}
	id, err := documentID()
	if err != nil {
		stop()
		return RulesOAuthStatus{}, err
	}
	if err := ctx.Err(); err != nil {
		stop()
		return RulesOAuthStatus{}, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /callback", func(rw http.ResponseWriter, r *http.Request) { s.callback(p, rw, r) })
	p.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 35 * time.Second, MaxHeaderBytes: 16 << 10}
	s.mu.Lock()
	if s.pending == nil {
		s.pending = map[string]*rulesOAuthPending{}
	}
	s.pending[id] = p
	p.timer = time.AfterFunc(rulesOAuthLifetime, func() { s.expire(p) })
	s.mu.Unlock()
	go func() { _ = p.server.Serve(socket) }()
	ok = true
	return rulesOAuthAuthorization(id, p), nil
}

func listenRulesOAuth(preferred, registration string) (net.Listener, error) {
	socket, err := net.Listen("tcp", preferred)
	if err != nil && registration == "dcr" {
		return net.Listen("tcp", "127.0.0.1:0")
	}
	return socket, err
}

func rulesOAuthAuthorization(id string, p *rulesOAuthPending) RulesOAuthStatus {
	authorization, _ := url.Parse(p.discovery.Metadata.AuthorizationEndpoint)
	q := authorization.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.client.ClientID)
	q.Set("redirect_uri", p.redirect)
	q.Set("state", p.state)
	q.Set("code_challenge", rulesOAuthChallenge(p.verifier))
	q.Set("code_challenge_method", "S256")
	q.Set("scope", p.discovery.Scope)
	q.Set("resource", p.discovery.Resource)
	if p.input.Provider == "github" && p.input.Connection != "" {
		q.Set("prompt", "select_account")
	}
	authorization.RawQuery = q.Encode()
	return RulesOAuthStatus{ID: id, Status: "pending", AuthorizationURL: authorization.String()}
}

func (s *RulesOAuthSignIns) register(ctx context.Context, d rulesOAuthDiscovery, redirect string, w *Workspace) (RulesOAuthClient, error) {
	result := RulesOAuthClient{Issuer: d.Metadata.Issuer, TokenEndpoint: d.Metadata.TokenEndpoint, Resource: d.Resource, Registration: d.Capabilities.Registration}
	if result.Registration == "cimd" {
		target, err := confluenceURL(d.MetadataURL)
		if err != nil || target.Scheme != "https" || target.Path == "" || target.Path == "/" || target.RawQuery != "" {
			return result, errors.New("configure a public HTTPS client metadata URL for CIMD")
		}
		raw, _, err := rulesOAuthRequest(ctx, s.Client, http.MethodGet, target.String(), "", "", nil)
		if err != nil {
			return result, err
		}
		var doc struct {
			ClientID     string   `json:"client_id"`
			RedirectURIs []string `json:"redirect_uris"`
			AuthMethod   string   `json:"token_endpoint_auth_method"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.ClientID != target.String() || doc.AuthMethod != "none" {
			return result, errors.New("client metadata must identify its URL and use public-client authentication")
		}
		found := false
		for _, uri := range doc.RedirectURIs {
			found = found || uri == redirect
		}
		if !found {
			return result, errors.New("client metadata must allow the Studio loopback callback " + redirect)
		}
		result.ClientID = target.String()
		return result, nil
	}
	store, err := w.Connections()
	if err != nil {
		return result, err
	}
	cache := rulesOAuthCachePath(store.Root, d, redirect)
	if raw, err := readConnectionMetadata(filepath.Dir(cache), filepath.Base(cache)); err == nil {
		var saved RulesOAuthClient
		if json.Unmarshal(raw, &saved) == nil && saved.Issuer == result.Issuer && saved.Resource == result.Resource && saved.TokenEndpoint == result.TokenEndpoint && saved.Registration == "dcr" && saved.ClientID != "" {
			return saved, nil
		}
	}
	request, _ := json.Marshal(map[string]any{"client_name": "Splunk Observability Studio", "redirect_uris": []string{redirect}, "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none", "scope": d.Scope})
	raw, _, err := rulesOAuthRequest(ctx, s.Client, http.MethodPost, d.Metadata.RegistrationEndpoint, "application/json", "", request)
	if err != nil {
		return result, err
	}
	var registration struct {
		ClientID   string `json:"client_id"`
		AuthMethod string `json:"token_endpoint_auth_method"`
	}
	if json.Unmarshal(raw, &registration) != nil || registration.ClientID == "" || registration.AuthMethod != "none" {
		return result, errors.New("the provider did not register a public OAuth client; use a token connection")
	}
	result.ClientID = registration.ClientID
	if err = os.MkdirAll(filepath.Dir(cache), 0700); err != nil {
		return result, errors.New("cannot save the OAuth client registration")
	}
	data, _ := json.Marshal(result)
	if err = os.WriteFile(cache, data, 0600); err != nil {
		return result, errors.New("cannot save the OAuth client registration")
	}
	return result, nil
}

func rulesOAuthCachePath(root string, d rulesOAuthDiscovery, redirect string) string {
	key := Digest([]byte(d.Metadata.Issuer + "\n" + redirect + "\n" + d.Scope))
	return filepath.Join(root, "oauth-clients", key+".json")
}

func (s *RulesOAuthSignIns) callback(p *rulesOAuthPending, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	expected, _ := url.Parse(p.redirect)
	if r.Host != expected.Host || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(p.state)) != 1 {
		http.Error(w, "Invalid sign-in response.", 400)
		return
	}
	s.mu.Lock()
	if p.ctx.Err() != nil || p.exchanging || p.token.AccessToken != "" || p.failed || p.result != nil {
		s.mu.Unlock()
		http.Error(w, "Sign-in is no longer available.", 400)
		return
	}
	if code := r.URL.Query().Get("error"); code != "" {
		p.failed = true
		if rejectedRulesOAuthClient(code) {
			if err := invalidateRulesOAuthClient(p.cachePath, p.client); err != nil {
				p.failureMessage = err.Error()
			}
		}
		s.mu.Unlock()
		_, _ = w.Write([]byte("Sign-in was declined. Return to Studio."))
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" || len(code) > 8192 {
		s.mu.Unlock()
		http.Error(w, "Missing authorization code.", 400)
		return
	}
	p.exchanging = true
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(p.ctx, 30*time.Second)
	defer cancel()
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {p.client.ClientID}, "redirect_uri": {p.redirect}, "code": {code}, "code_verifier": {p.verifier}, "resource": {p.client.Resource}}
	token, err := exchangeRulesOAuth(ctx, s.Client, p.client, form)
	var cacheErr error
	if errors.Is(err, errRulesOAuthClientRejected) {
		cacheErr = invalidateRulesOAuthClient(p.cachePath, p.client)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p.exchanging = false
	if !s.hasPending(p) {
		http.Error(w, "Sign-in was cancelled.", 400)
		return
	}
	if err != nil || ctx.Err() != nil {
		p.failed = true
		message := "Sign-in could not finish. Return to Studio and retry."
		if cacheErr != nil {
			p.failureMessage = cacheErr.Error()
			message = p.failureMessage
		}
		http.Error(w, message, 400)
		return
	}
	p.token = token
	_, _ = w.Write([]byte("Sign-in complete. Return to Studio."))
}

func exchangeRulesOAuth(ctx context.Context, client *http.Client, c RulesOAuthClient, form url.Values) (rulesOAuthToken, error) {
	var token rulesOAuthToken
	raw, _, err := rulesOAuthRequest(ctx, client, http.MethodPost, c.TokenEndpoint, "application/x-www-form-urlencoded", "", []byte(form.Encode()))
	if err != nil {
		var status *rulesOAuthHTTPError
		if errors.As(err, &status) && (status.status == 400 || status.status == 401 || status.status == 403) {
			failure := setupFailure("needs_credential", "OAuth authorization expired or was rejected; reconnect")
			if rejectedRulesOAuthClient(status.code) {
				return token, errors.Join(failure, errRulesOAuthClientRejected)
			}
			return token, failure
		}
		return token, setupFailure("unavailable", "OAuth service is unavailable; try again")
	}
	if json.Unmarshal(raw, &token) != nil || !strings.EqualFold(token.TokenType, "bearer") || token.ExpiresIn < 0 || token.ExpiresIn > int64((1<<63-1)/time.Second) {
		return token, errors.New("the provider returned invalid OAuth credentials")
	}
	if _, err := cleanRulesToken(token.AccessToken); err != nil {
		return token, errors.New("the provider returned an invalid OAuth access token")
	}
	if token.ExpiresIn > 0 {
		token.ExpiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	return token, nil
}

func invalidateRulesOAuthClient(cachePath string, client RulesOAuthClient) error {
	if client.Registration != "dcr" || cachePath == "" {
		return nil
	}
	message := "Saved sign-in could not be reset; use a token connection"
	raw, err := readConnectionMetadata(filepath.Dir(cachePath), filepath.Base(cachePath))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New(message)
	}
	var saved RulesOAuthClient
	if json.Unmarshal(raw, &saved) != nil || saved != client {
		return nil
	}
	if err := os.Remove(cachePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New(message)
	}
	return nil
}

func rejectedRulesOAuthClient(code string) bool {
	return code == "invalid_client" || code == "unauthorized_client"
}

func invalidateRulesOAuthRegistrations(root string, client RulesOAuthClient) error {
	if client.Registration != "dcr" {
		return nil
	}
	directory := filepath.Join(root, "oauth-clients")
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("Saved sign-in could not be reset; use a token connection")
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			if err := invalidateRulesOAuthClient(filepath.Join(directory, entry.Name()), client); err != nil {
				return err
			}
		}
	}
	return nil
}

func refreshRulesOAuth(ctx context.Context, client *http.Client, c RulesOAuthClient, previous rulesOAuthToken, registrationRoot string) (rulesOAuthToken, error) {
	remaining := time.Until(previous.ExpiresAt)
	if previous.ExpiresAt.IsZero() || remaining > time.Minute || previous.RefreshToken == "" && remaining > 0 {
		return previous, nil
	}
	if previous.RefreshToken == "" {
		return previous, setupFailure("needs_credential", "OAuth session expired; reconnect")
	}
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {c.ClientID}, "refresh_token": {previous.RefreshToken}, "resource": {c.Resource}}
	next, err := exchangeRulesOAuth(ctx, client, c, form)
	if err != nil {
		if errors.Is(err, errRulesOAuthClientRejected) {
			if resetErr := invalidateRulesOAuthRegistrations(registrationRoot, c); resetErr != nil {
				return previous, resetErr
			}
		}
		return previous, err
	}
	if next.RefreshToken == "" {
		next.RefreshToken = previous.RefreshToken
	}
	return next, nil
}

func (s *RulesOAuthSignIns) Cancel(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pending[id]
	if p == nil {
		return
	}
	delete(s.pending, id)
	if !s.hasPending(p) {
		p.close()
	}
}

// Call under s.mu. Several callers can await the same OAuth callback.
func (s *RulesOAuthSignIns) hasPending(p *rulesOAuthPending) bool {
	for _, pending := range s.pending {
		if pending == p {
			return true
		}
	}
	return false
}

func (s *RulesOAuthSignIns) expire(p *rulesOAuthPending) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, pending := range s.pending {
		if pending == p {
			delete(s.pending, id)
		}
	}
	p.close()
}

func (p *rulesOAuthPending) close() {
	p.cancel()
	p.timer.Stop()
	_ = p.server.Close()
}

func rulesOAuthChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
func newRulesOAuthVerifier() string { return rand.Text() + rand.Text() }
