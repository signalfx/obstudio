package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/zalando/go-keyring"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type statusCredentials struct {
	values             map[string]string
	readErr, deleteErr error
}

func (s *statusCredentials) Get(service, id string) (string, error) {
	if s.readErr != nil {
		return "", s.readErr
	}
	if value := s.values[service+id]; value != "" {
		return value, nil
	}
	return "", keyring.ErrNotFound
}

func (s *statusCredentials) Set(service, id, value string) error {
	s.values[service+id] = value
	return nil
}

func (s *statusCredentials) Delete(service, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	delete(s.values, service+id)
	return nil
}

func TestSavedConnectionStatusAndDisconnect(t *testing.T) {
	for _, provider := range []string{"github", "gitlab", "confluence-cloud", "confluence-datacenter"} {
		t.Run(provider, func(t *testing.T) {
			secrets := &statusCredentials{values: map[string]string{}}
			w := NewWorkspace(t.TempDir())
			w.RepositoryConnections = &ConnectionStore{Root: t.TempDir(), Secrets: secrets}
			w.DocumentConnections = &DocumentConnectionStore{Root: t.TempDir(), Secrets: secrets}
			id := strings.Repeat("a", 32)
			service := rulesCredentialService
			var path string
			if strings.HasPrefix(provider, "confluence") {
				c := DocumentConnection{ID: id, Name: "Telemetry standards", Provider: provider, ServerURL: "https://confluence.example.test"}
				if provider == "confluence-cloud" {
					c.ServerURL = "https://org.atlassian.net/wiki"
					c.CredentialType = "api-token"
				}
				if err := w.DocumentConnections.persist(c, documentCredential{AccessToken: "private-canary", Email: "reader@example.test"}); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(w.DocumentConnections.Root, id+".json")
				service = documentCredentialService
			} else {
				c := Connection{ID: id, Name: "Telemetry standards", Provider: provider, ServerURL: "https://git.example.test", CredentialType: "bearer"}
				b, _ := json.Marshal(c)
				path = filepath.Join(w.RepositoryConnections.Root, id+".json")
				if err := os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
				_ = secrets.Set(service, id, "private-canary")
			}
			other := strings.Repeat("b", 32)
			_ = secrets.Set(service, other, "unrelated-credential")
			before, _ := os.ReadFile(path)
			status, err := w.SavedConnectionStatus(id)
			if err != nil || status.Status != "connected" || status.Provider != provider {
				t.Fatal(status, err)
			}
			public, _ := json.Marshal(status)
			if strings.Contains(string(public), "private-canary") {
				t.Fatal("credential leaked")
			}
			secrets.deleteErr = errors.New("locked")
			if err := w.DisconnectStoredConnection(context.Background(), id); err == nil {
				t.Fatal("failed disconnect was accepted")
			}
			if status, _ := w.SavedConnectionStatus(id); status.Status != "connected" {
				t.Fatal(status)
			}
			secrets.deleteErr = nil
			if err := w.DisconnectStoredConnection(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			status, err = w.SavedConnectionStatus(id)
			if err != nil || status.Status != "disconnected" {
				t.Fatal(status, err)
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("disconnect changed source metadata")
			}
			if _, err = secrets.Get(service, id); !errors.Is(err, keyring.ErrNotFound) {
				t.Fatal("credential retained", err)
			}
			if value, _ := secrets.Get(service, other); value != "unrelated-credential" {
				t.Fatal("unrelated connection was changed")
			}
			if err := w.DisconnectStoredConnection(context.Background(), id); err != nil {
				t.Fatal("disconnect was not idempotent", err)
			}
			if provider == "github" || provider == "gitlab" {
				c, _ := w.RepositoryConnections.Get(id)
				if _, err = w.RepositoryConnections.credentialContext(context.Background(), c); err == nil {
					t.Fatal("disconnected credential was usable")
				}
			}
		})
	}
}

func TestReconnectAccountPromptIsProviderSpecific(t *testing.T) {
	for _, provider := range []string{"github", "gitlab", "confluence"} {
		pending := &rulesOAuthPending{input: RulesOAuthInput{Provider: provider, Connection: "existing"}}
		pending.discovery.Metadata.AuthorizationEndpoint = "https://provider.example.test/authorize"
		status := rulesOAuthAuthorization("signin", pending)
		link, err := url.Parse(status.AuthorizationURL)
		if err != nil {
			t.Fatal(err)
		}
		if provider == "github" {
			if link.Query().Get("prompt") != "select_account" {
				t.Fatal("GitHub account chooser was omitted")
			}
		} else if link.Query().Has("prompt") {
			t.Fatal("an unsupported provider account prompt was added")
		}
	}
}

func TestSavedOAuthStatusSupportsRefreshAndMissingCredentials(t *testing.T) {
	p, w := newOAuthTestProvider(t), oauthTestWorkspace(t)
	// Use the real registration and sign-in path to establish valid metadata.
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	start, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Cancel(start.ID)
	sessions.mu.Lock()
	pending := sessions.pending[start.ID]
	pending.token = rulesOAuthToken{AccessToken: "access-one", RefreshToken: "refresh-one", TokenType: "Bearer", ExpiresAt: time.Now().Add(-time.Minute)}
	sessions.mu.Unlock()
	result, err := sessions.Poll(context.Background(), start.ID, w)
	if err != nil {
		t.Fatal(err)
	}
	c := result.Connection.(Connection)
	status, err := w.SavedConnectionStatus(c.ID)
	if err != nil || status.Status != "connected" || p.refreshes.Load() != 0 {
		t.Fatal("status unexpectedly refreshed", status, err)
	}
	if err = w.RepositoryConnections.persistOAuth(c, rulesOAuthToken{AccessToken: "expired", TokenType: "Bearer", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	status, err = w.SavedConnectionStatus(c.ID)
	if err != nil || status.Status != "needs_sign_in" {
		t.Fatal(status, err)
	}
	if err = w.DisconnectStoredConnection(context.Background(), c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = w.RepositoryConnections.credentialContext(context.Background(), c); err == nil {
		t.Fatal("disconnected OAuth was refreshed")
	}
}

func TestDisconnectWaitsForOAuthRefresh(t *testing.T) {
	p, w := newOAuthTestProvider(t), oauthTestWorkspace(t)
	p.refreshStarted = make(chan struct{})
	p.releaseRefresh = make(chan struct{})
	release := sync.OnceFunc(func() { close(p.releaseRefresh) })
	defer release()
	sessions := &RulesOAuthSignIns{Listen: testOAuthListener}
	start, err := sessions.Start(context.Background(), p.input(), w)
	if err != nil {
		t.Fatal(err)
	}
	sessions.mu.Lock()
	sessions.pending[start.ID].token = rulesOAuthToken{AccessToken: "access-one", RefreshToken: "refresh-one", TokenType: "Bearer", ExpiresAt: time.Now().Add(-time.Minute)}
	sessions.mu.Unlock()
	result, err := sessions.Poll(context.Background(), start.ID, w)
	if err != nil {
		t.Fatal(err)
	}
	c := result.Connection.(Connection)
	refreshed, disconnected := make(chan error, 1), make(chan error, 1)
	go func() { _, err := w.RepositoryConnections.credentialContext(context.Background(), c); refreshed <- err }()
	select {
	case <-p.refreshStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh did not start")
	}
	go func() { disconnected <- w.DisconnectStoredConnection(context.Background(), c.ID) }()
	select {
	case err := <-disconnected:
		t.Fatal("disconnect passed an in-flight refresh", err)
	case <-time.After(30 * time.Millisecond):
	}
	release()
	if err := <-refreshed; err != nil {
		t.Fatal(err)
	}
	if err := <-disconnected; err != nil {
		t.Fatal(err)
	}
	if _, err := w.RepositoryConnections.credentialContext(context.Background(), c); err == nil {
		t.Fatal("refresh recreated a disconnected credential")
	}
}
