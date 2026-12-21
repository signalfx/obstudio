package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/zalando/go-keyring"
)

// SavedConnectionStatus describes locally saved access, without contacting the
// provider or exposing credentials. Permission changes are detected on file reads.
type SavedConnectionStatus struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Provider       string `json:"provider"`
	ServerURL      string `json:"serverUrl"`
	CredentialType string `json:"credentialType"`
	Account        string `json:"account,omitempty"`
	TokenEnv       string `json:"tokenEnv,omitempty"`
	Status         string `json:"status"`
}

func savedCredentialStatus(raw string, err error) string {
	if errors.Is(err, keyring.ErrNotFound) || err == nil && raw == "" {
		return "disconnected"
	}
	if err != nil {
		return "unavailable"
	}
	return "connected"
}

func (w *Workspace) SavedConnectionStatus(id string) (SavedConnectionStatus, error) {
	repositories, err := w.Connections()
	if err != nil {
		return SavedConnectionStatus{}, err
	}
	if c, err := repositories.Get(id); err == nil {
		result := SavedConnectionStatus{ID: c.ID, Name: c.Name, Provider: c.Provider, ServerURL: c.ServerURL, CredentialType: c.CredentialType, Account: c.Account, TokenEnv: c.TokenEnv}
		var raw string
		if c.TokenEnv != "" {
			raw = os.Getenv(c.TokenEnv)
		} else {
			raw, err = repositories.Secrets.Get(rulesCredentialService, c.ID)
		}
		result.Status = savedCredentialStatus(raw, err)
		if result.Status == "connected" && c.CredentialType == "oauth" {
			var secret rulesOAuthToken
			if json.Unmarshal([]byte(raw), &secret) != nil || secret.AccessToken == "" || !secret.ExpiresAt.IsZero() && time.Now().After(secret.ExpiresAt) && (secret.RefreshToken == "" || c.TokenEnv != "") {
				result.Status = "needs_sign_in"
			}
		}
		return result, nil
	}
	documents, err := w.Documents()
	if err != nil {
		return SavedConnectionStatus{}, err
	}
	c, err := documents.Get(id)
	if err != nil {
		return SavedConnectionStatus{}, err
	}
	result := SavedConnectionStatus{ID: c.ID, Name: c.Name, Provider: c.Provider, ServerURL: c.ServerURL, CredentialType: c.CredentialType}
	raw, err := documents.Secrets.Get(documentCredentialService, c.ID)
	result.Status = savedCredentialStatus(raw, err)
	if result.Status == "connected" {
		var secret documentCredential
		if json.Unmarshal([]byte(raw), &secret) != nil || secret.AccessToken == "" || c.CredentialType == "api-token" && !validConfluenceEmail(secret.Email) || !secret.ExpiresAt.IsZero() && time.Now().After(secret.ExpiresAt) && secret.RefreshToken == "" {
			result.Status = "needs_sign_in"
		} else {
			result.Account = secret.Email
		}
	}
	return result, nil
}

// Disconnect keeps source references intact so a later run asks to reconnect
// instead of silently falling back to public access or a different rules file.
func (w *Workspace) DisconnectStoredConnection(ctx context.Context, id string) error {
	repositories, err := w.Connections()
	if err != nil {
		return err
	}
	if c, err := repositories.Get(id); err == nil {
		if c.TokenEnv != "" {
			return errors.New("this connection is managed by Studio's environment; remove its token environment variable to disconnect")
		}
		connectionsMu.Lock()
		defer connectionsMu.Unlock()
		lock := oauthCredentialLock(repositories.Root, c.ID)
		lock.Lock()
		defer lock.Unlock()
		file, err := lockOAuthCredential(ctx, repositories.Root, c.ID)
		if err != nil {
			return err
		}
		defer file.Close()
		if err := repositories.Secrets.Delete(rulesCredentialService, c.ID); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return errors.New("cannot disconnect; the saved credential could not be removed")
		}
		return nil
	}
	documents, err := w.Documents()
	if err != nil {
		return err
	}
	documentConnectionsMu.Lock()
	defer documentConnectionsMu.Unlock()
	c, err := documents.Get(id)
	if err != nil {
		return err
	}
	file, err := lockOAuthCredential(ctx, documents.Root, c.ID)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := documents.Secrets.Delete(documentCredentialService, c.ID); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return errors.New("cannot disconnect; the saved Confluence credential could not be removed")
	}
	return nil
}
