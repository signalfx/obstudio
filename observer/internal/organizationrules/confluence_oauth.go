package organizationrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/signalfx/obstudio/observer/internal/confluenceauth"
)

type ConfluenceSignIns struct {
	mu      sync.Mutex
	pending map[string]*confluenceSignIn
}
type confluenceSignIn struct {
	connection string
	brokerID   string
	verifier   string
	service    string
	link       string
	server     string
	created    time.Time
	polling    bool
}

func (s *ConfluenceSignIns) StartReconnect(ctx context.Context, link, connection string, store *DocumentConnectionStore) (ConfluenceSignInStatus, error) {
	if connection != "" {
		c, err := store.Get(connection)
		server, _, linkErr := confluencePage(link)
		if err != nil || linkErr != nil || c.Provider != "confluence-cloud" || c.OAuthService == "" || c.ServerURL != server || c.OAuthService != ConfluenceOAuthService() {
			return ConfluenceSignInStatus{}, errors.New("choose the existing sign-in connection for this Confluence site")
		}
	}
	status, err := s.Start(ctx, link)
	if err == nil {
		s.mu.Lock()
		s.pending[status.ID].connection = connection
		s.mu.Unlock()
	}
	return status, err
}

type ConfluenceSignInStatus struct {
	ID               string              `json:"id,omitempty"`
	AuthorizationURL string              `json:"authorizationUrl,omitempty"`
	Status           string              `json:"status"`
	Connection       *DocumentConnection `json:"connection,omitempty"`
	Source           *SourceDocument     `json:"source,omitempty"`
}

func ConfluenceOAuthService() string {
	return strings.TrimRight(os.Getenv("OBSTUDIO_CONFLUENCE_OAUTH_URL"), "/")
}
func (s *ConfluenceSignIns) Start(ctx context.Context, link string) (ConfluenceSignInStatus, error) {
	server, _, err := confluencePage(link)
	if err != nil {
		return ConfluenceSignInStatus{}, err
	}
	u, _ := url.Parse(server)
	if u.Scheme != "https" || !strings.HasSuffix(u.Hostname(), ".atlassian.net") || u.Path != "/wiki" {
		return ConfluenceSignInStatus{}, errors.New("provide a Confluence Cloud page link from your atlassian.net site")
	}
	service := ConfluenceOAuthService()
	if service == "" {
		return ConfluenceSignInStatus{}, errors.New("Confluence Cloud sign-in is not configured for this installation; ask your Studio administrator to configure the Atlassian connection service")
	}
	verifier := confluenceauth.NewVerifier()
	var response struct {
		ID               string `json:"id"`
		AuthorizationURL string `json:"authorizationUrl"`
	}
	if err = confluenceOAuthRequest(ctx, service, "start", map[string]string{"challenge": confluenceauth.Challenge(verifier)}, &response); err != nil {
		return ConfluenceSignInStatus{}, err
	}
	auth, err := url.Parse(response.AuthorizationURL)
	if err != nil || auth.Scheme != "https" || auth.Host != "auth.atlassian.com" || auth.User != nil || auth.Path != "/authorize" || response.ID == "" {
		return ConfluenceSignInStatus{}, errors.New("Confluence sign-in service returned an invalid authorization link")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		s.pending = map[string]*confluenceSignIn{}
	}
	for id, p := range s.pending {
		if time.Since(p.created) > confluenceauth.Lifetime {
			delete(s.pending, id)
		}
	}
	if len(s.pending) >= 16 {
		return ConfluenceSignInStatus{}, errors.New("finish or cancel an existing Confluence sign-in")
	}
	id, err := documentID()
	if err != nil {
		return ConfluenceSignInStatus{}, err
	}
	s.pending[id] = &confluenceSignIn{verifier: verifier, service: service, link: link, server: server, created: time.Now()}
	// The broker's session ID is public OAuth state; only the backend holds the
	// verifier that can collect the resulting tokens.
	s.pending[id].service = service
	s.pending[id].brokerID = response.ID
	return ConfluenceSignInStatus{ID: id, AuthorizationURL: response.AuthorizationURL, Status: "pending"}, nil
}
func (s *ConfluenceSignIns) Cancel(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, id)
}
func (s *ConfluenceSignIns) Poll(ctx context.Context, id string, store *DocumentConnectionStore) (ConfluenceSignInStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	s.mu.Lock()
	p := s.pending[id]
	if p == nil || time.Since(p.created) > confluenceauth.Lifetime {
		delete(s.pending, id)
		s.mu.Unlock()
		return ConfluenceSignInStatus{}, errors.New("Confluence sign-in expired; connect again")
	}
	if p.polling {
		s.mu.Unlock()
		return ConfluenceSignInStatus{Status: "pending"}, nil
	}
	p.polling = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); p.polling = false; s.mu.Unlock() }()
	brokerID, verifier := p.brokerID, p.verifier
	var response struct {
		Status string               `json:"status"`
		Token  confluenceauth.Token `json:"token"`
	}
	err := confluenceOAuthRequest(ctx, p.service, "poll", map[string]string{"id": brokerID, "verifier": verifier}, &response)
	if err != nil {
		s.Cancel(id)
		return ConfluenceSignInStatus{}, err
	}
	if response.Status == "pending" {
		return ConfluenceSignInStatus{Status: "pending"}, nil
	}
	defer s.Cancel(id)
	if response.Status != "complete" || response.Token.AccessToken == "" || response.Token.ExpiresIn < 1 {
		return ConfluenceSignInStatus{}, errors.New("Confluence sign-in returned an incomplete response; connect again")
	}
	raw, err := confluenceHTTP(ctx, http.MethodGet, "https://api.atlassian.com/oauth/token/accessible-resources", response.Token.AccessToken, nil)
	if err != nil {
		return ConfluenceSignInStatus{}, err
	}
	var sites []struct {
		ID     string   `json:"id"`
		URL    string   `json:"url"`
		Scopes []string `json:"scopes"`
	}
	if json.Unmarshal(raw, &sites) != nil {
		return ConfluenceSignInStatus{}, errors.New("cannot read Atlassian site access")
	}
	cloudID := ""
	for _, site := range sites {
		siteURL, err := confluenceURL(site.URL)
		if err != nil {
			continue
		}
		siteURL.Path = strings.TrimRight(siteURL.Path, "/")
		if siteURL.Path == "" {
			siteURL.Path = "/wiki"
		}
		if siteURL.String() != p.server {
			continue
		}
		for _, scope := range site.Scopes {
			if scope == "read:page:confluence" {
				cloudID = site.ID
			}
		}
	}
	if !cloudIDPattern.MatchString(cloudID) {
		return ConfluenceSignInStatus{}, errors.New("this Atlassian account did not grant page access to the selected site; connect again and allow that site")
	}
	connectionID := p.connection
	if connectionID == "" {
		connectionID, err = documentID()
		if err != nil {
			return ConfluenceSignInStatus{}, err
		}
	}
	c := DocumentConnection{ID: connectionID, Name: "Confluence · " + strings.TrimPrefix(p.server, "https://"), Provider: "confluence-cloud", ServerURL: p.server, CloudID: cloudID, OAuthService: p.service}
	source, err := readConfluencePage(ctx, p.link, c, response.Token.AccessToken)
	if err != nil {
		return ConfluenceSignInStatus{}, err
	}
	documentConnectionsMu.Lock()
	defer documentConnectionsMu.Unlock()
	file, err := lockOAuthCredential(ctx, store.Root, c.ID)
	if err != nil {
		return ConfluenceSignInStatus{}, err
	}
	defer file.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[id] != p || ctx.Err() != nil {
		return ConfluenceSignInStatus{}, errors.New("Confluence sign-in was cancelled or timed out")
	}
	if p.connection != "" {
		previous, err := store.Get(p.connection)
		if err != nil || previous.Provider != c.Provider || previous.ServerURL != c.ServerURL || previous.OAuthService != p.service {
			return ConfluenceSignInStatus{}, errors.New("the Confluence connection changed; start sign-in again")
		}
	}
	items, err := store.List()
	if err != nil {
		return ConfluenceSignInStatus{}, err
	}
	names := map[string]string{}
	for _, item := range items {
		names[item.ID] = item.Name
	}
	c.Name = connectionDisplayName(c.Name, c.ID, names)
	if err = store.persist(c, credentialFromToken(response.Token, "")); err != nil {
		return ConfluenceSignInStatus{}, err
	}
	return ConfluenceSignInStatus{Status: "complete", Connection: &c, Source: &source}, nil
}
func credentialFromToken(token confluenceauth.Token, previous string) documentCredential {
	if token.RefreshToken == "" {
		token.RefreshToken = previous
	}
	return documentCredential{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, ExpiresAt: time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)}
}
func refreshConfluence(ctx context.Context, c DocumentConnection, secret documentCredential) (documentCredential, error) {
	if secret.RefreshToken == "" {
		return secret, errors.New("Atlassian session expired; reconnect")
	}
	var token confluenceauth.Token
	if err := confluenceOAuthRequest(ctx, c.OAuthService, "refresh", map[string]string{"refresh_token": secret.RefreshToken}, &token); err != nil {
		return secret, err
	}
	if token.AccessToken == "" || token.ExpiresIn < 1 || !strings.EqualFold(token.TokenType, "bearer") {
		return secret, errors.New("Atlassian session could not be refreshed; reconnect")
	}
	return credentialFromToken(token, secret.RefreshToken), nil
}
func confluenceOAuthRequest(ctx context.Context, service, action string, input, output any) error {
	u, err := confluenceURL(service)
	if err != nil || u.RawQuery != "" {
		return errors.New("configure an HTTPS Confluence sign-in service URL")
	}
	b, _ := json.Marshal(input)
	raw, err := confluenceHTTP(ctx, http.MethodPost, strings.TrimRight(service, "/")+"/"+action, "", bytes.NewReader(b))
	if err != nil {
		var status *confluenceHTTPError
		if errors.As(err, &status) && (status.Status == 401 || status.Status == 410) {
			return errors.New("Atlassian sign-in expired or was declined; connect again")
		}
		return errors.New("cannot reach the Confluence sign-in service; try again")
	}
	if json.Unmarshal(raw, output) != nil {
		return errors.New("Confluence sign-in service returned an incomplete response")
	}
	return nil
}
