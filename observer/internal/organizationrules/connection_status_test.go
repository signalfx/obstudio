package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/zalando/go-keyring"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
