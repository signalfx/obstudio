// Package confluenceauth provides the server-side Atlassian token exchange.
// Deploy it behind HTTPS; client secrets never belong in editor packages.
package confluenceauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const Lifetime = 5 * time.Minute
const Scope = "read:page:confluence offline_access"

type Token struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
	TokenType    string `json:"token_type"`
}
type Config struct {
	// TrustedProxyCIDR authorizes only that proxy to supply a single X-Real-IP.
	// The proxy must overwrite the header with the client address.
	TrustedProxyCIDR string
	ClientID         string
	ClientSecret     string
	CallbackURL      string
	// Endpoints and Client allow deterministic provider tests. Production uses
	// Atlassian's fixed endpoints and system certificate validation.
	AuthorizeURL string
	TokenURL     string
	Client       *http.Client
}
type session struct {
	Client     string
	Challenge  string
	Created    time.Time
	Exchanging bool
	Token      *Token
	Failed     bool
}
type Broker struct {
	cfg          Config
	mu           sync.Mutex
	sessions     map[string]*session
	trustedProxy netip.Prefix
}

func New(cfg Config) (*Broker, error) {
	u, err := url.Parse(cfg.CallbackURL)
	if cfg.ClientID == "" || cfg.ClientSecret == "" || err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost"))) {
		return nil, errors.New("configure the Atlassian client ID, client secret, and HTTPS callback URL")
	}
	if cfg.AuthorizeURL == "" {
		cfg.AuthorizeURL = "https://auth.atlassian.com/authorize"
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = "https://auth.atlassian.com/oauth/token"
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	var trustedProxy netip.Prefix
	if cfg.TrustedProxyCIDR != "" {
		trustedProxy, err = netip.ParsePrefix(cfg.TrustedProxyCIDR)
		if err != nil {
			return nil, errors.New("provide a valid trusted-proxy CIDR")
		}
	}
	return &Broker{cfg: cfg, sessions: map[string]*session{}, trustedProxy: trustedProxy}, nil
}
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
func NewVerifier() string { return rand.Text() + rand.Text() }
func validChallenge(challenge string) bool {
	b, err := base64.RawURLEncoding.DecodeString(challenge)
	return err == nil && len(b) == sha256.Size
}
func (b *Broker) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /start", b.start)
	mux.HandleFunc("POST /poll", b.poll)
	mux.HandleFunc("POST /refresh", b.refresh)
	mux.HandleFunc("GET /callback", b.callback)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
}
func decode(w http.ResponseWriter, r *http.Request, target any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "use application/json", 415)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(target) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid request", 400)
		return false
	}
	return true
}
func write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func (b *Broker) prune() {
	for id, s := range b.sessions {
		if time.Since(s.Created) > Lifetime {
			delete(b.sessions, id)
		}
	}
}
func (b *Broker) start(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Challenge string `json:"challenge"`
	}
	if !decode(w, r, &input) {
		return
	}
	if !validChallenge(input.Challenge) {
		http.Error(w, "invalid challenge", 400)
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prune()
	if len(b.sessions) >= 256 {
		http.Error(w, "sign-in service is busy; try again later", 429)
		return
	}
	client, _, _ := net.SplitHostPort(r.RemoteAddr)
	if remote, err := netip.ParseAddr(client); err == nil && b.trustedProxy.IsValid() && b.trustedProxy.Contains(remote) {
		forwarded, err := netip.ParseAddr(r.Header.Get("X-Real-IP"))
		if err != nil {
			http.Error(w, "trusted proxy must supply a single X-Real-IP client address", 400)
			return
		}
		client = forwarded.String()
	}
	active := 0
	for _, s := range b.sessions {
		if s.Client == client {
			active++
		}
	}
	if active >= 8 {
		http.Error(w, "too many sign-in attempts; finish an existing sign-in or try again later", 429)
		return
	}
	id := rand.Text()
	b.sessions[id] = &session{Challenge: input.Challenge, Created: time.Now(), Client: client}
	u, _ := url.Parse(b.cfg.AuthorizeURL)
	q := u.Query()
	q.Set("audience", "api.atlassian.com")
	q.Set("client_id", b.cfg.ClientID)
	q.Set("scope", Scope)
	q.Set("redirect_uri", b.cfg.CallbackURL)
	q.Set("response_type", "code")
	q.Set("prompt", "consent")
	q.Set("state", id)
	u.RawQuery = q.Encode()
	write(w, map[string]string{"id": id, "authorizationUrl": u.String()})
}
func (b *Broker) poll(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ID       string `json:"id"`
		Verifier string `json:"verifier"`
	}
	if !decode(w, r, &input) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.prune()
	s := b.sessions[input.ID]
	if s == nil || len(input.Verifier) < 40 || Challenge(input.Verifier) != s.Challenge {
		http.Error(w, "sign-in expired; connect again", 410)
		return
	}
	if s.Failed {
		delete(b.sessions, input.ID)
		http.Error(w, "Atlassian sign-in failed or was declined; connect again", 401)
		return
	}
	if s.Token == nil {
		write(w, map[string]string{"status": "pending"})
		return
	}
	token := *s.Token
	delete(b.sessions, input.ID)
	write(w, map[string]any{"status": "complete", "token": token})
}
func (b *Broker) callback(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("state")
	b.mu.Lock()
	b.prune()
	s := b.sessions[id]
	if s == nil || s.Exchanging || s.Failed || s.Token != nil {
		b.mu.Unlock()
		http.Error(w, "sign-in expired or already used; return to Studio", 400)
		return
	}
	s.Exchanging = true
	b.mu.Unlock()
	var token Token
	var err error
	code := r.URL.Query().Get("code")
	if code == "" || r.URL.Query().Get("error") != "" {
		err = errors.New("declined")
	} else {
		token, err = b.exchange(r.Context(), map[string]string{"grant_type": "authorization_code", "code": code, "redirect_uri": b.cfg.CallbackURL})
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessions[id] != s {
		return
	}
	if err != nil {
		s.Failed = true
		http.Error(w, "Atlassian sign-in failed. Return to Studio and connect again.", 400)
		return
	}
	s.Token = &token
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "Connected to Atlassian. Return to Studio to load your document.")
}
func (b *Broker) refresh(w http.ResponseWriter, r *http.Request) {
	var input struct {
		RefreshToken string `json:"refresh_token"`
	}
	if !decode(w, r, &input) {
		return
	}
	if input.RefreshToken == "" || len(input.RefreshToken) > 16000 {
		http.Error(w, "reconnect to Atlassian", 400)
		return
	}
	token, err := b.exchange(r.Context(), map[string]string{"grant_type": "refresh_token", "refresh_token": input.RefreshToken})
	if err != nil {
		http.Error(w, "Atlassian session expired; reconnect", 401)
		return
	}
	write(w, token)
}
func (b *Broker) exchange(ctx context.Context, fields map[string]string) (Token, error) {
	fields["client_id"] = b.cfg.ClientID
	fields["client_secret"] = b.cfg.ClientSecret
	raw, _ := json.Marshal(fields)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.TokenURL, bytes.NewReader(raw))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := b.cfg.Client.Do(req)
	if err != nil {
		return Token{}, errors.New("token exchange failed")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 32<<10))
	var token Token
	if err != nil || response.StatusCode != 200 || json.Unmarshal(body, &token) != nil || token.AccessToken == "" || !strings.EqualFold(token.TokenType, "bearer") || token.ExpiresIn < 1 {
		return Token{}, errors.New("token exchange failed")
	}
	return token, nil
}
