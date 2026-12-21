package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func lockOAuthCredential(ctx context.Context, root, id string) (*os.File, error) {
	if !connectionIDPattern.MatchString(id) {
		return nil, errors.New("invalid OAuth connection ID")
	}
	directory := filepath.Join(root, "oauth-locks")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, errors.New("cannot open the OAuth connection lock")
	}
	file, err := os.OpenFile(filepath.Join(directory, id+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, errors.New("cannot open the OAuth connection lock")
	}
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			_ = file.Close()
			return nil, ctx.Err()
		}
		if sourceLock(file) == nil {
			return file, nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (s *ConnectionStore) persistOAuth(c Connection, token rulesOAuthToken) error {
	lock := oauthCredentialLock(s.Root, c.ID)
	lock.Lock()
	defer lock.Unlock()
	file, err := lockOAuthCredential(context.Background(), s.Root, c.ID)
	if err != nil {
		return err
	}
	defer file.Close()
	return s.persistOAuthLocked(c, token)
}

func (s *ConnectionStore) persistOAuthLocked(c Connection, token rulesOAuthToken) error {
	if err := validateConnection(&c); err != nil {
		return err
	}
	directory := filepath.Join(s.Root, "oauth")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return errors.New("cannot create the connection directory")
	}
	settings, _ := json.Marshal(c)
	secret, _ := json.Marshal(token)
	file, err := os.CreateTemp(directory, ".oauth-")
	if err != nil {
		return errors.New("cannot save the OAuth connection")
	}
	defer os.Remove(file.Name())
	_, err = file.Write(settings)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.New("cannot save the OAuth connection")
	}
	destination := filepath.Join(directory, c.ID+".json")
	retained, err := retainNewConnection(file.Name(), destination)
	if err != nil {
		return errors.New("cannot save OAuth connection settings")
	}
	previous, _ := s.Secrets.Get(rulesCredentialService, c.ID)
	if err = s.Secrets.Set(rulesCredentialService, c.ID, string(secret)); err != nil {
		forgetUnwrittenConnection(destination, retained, err)
		return errors.New("cannot save OAuth credentials in the system credential store")
	}
	if !retained {
		if err = os.Rename(file.Name(), destination); err != nil {
			if previous != "" {
				_ = s.Secrets.Set(rulesCredentialService, c.ID, previous)
			} else {
				_ = s.Secrets.Delete(rulesCredentialService, c.ID)
			}
			return errors.New("cannot save OAuth connection settings")
		}
	}
	return nil
}

func validateOAuthReconnect(w *Workspace, input RulesOAuthInput, discoveredServer string) error {
	if input.Connection == "" {
		return nil
	}
	if input.Provider == "confluence" {
		store, err := w.Documents()
		if err != nil {
			return err
		}
		c, err := store.Get(input.Connection)
		server, _, linkErr := confluencePage(input.URL)
		if err != nil || linkErr != nil || c.CredentialType != "oauth-mcp" || server != c.ServerURL {
			return errors.New("choose the existing OAuth connection for this Confluence site")
		}
	} else {
		store, err := w.Connections()
		if err != nil {
			return err
		}
		c, err := store.Get(input.Connection)
		if err != nil || c.CredentialType != "oauth" || c.Provider != input.Provider || !rulesLinkMatchesConnection(input.URL, c) || discoveredServer != "" && c.ServerURL != discoveredServer {
			return errors.New("choose the existing OAuth connection for this repository server")
		}
	}
	return nil
}

func (s *RulesOAuthSignIns) Poll(ctx context.Context, id string, w *Workspace) (RulesOAuthStatus, error) {
	s.mu.Lock()
	p := s.pending[id]
	if p == nil || time.Since(p.created) > rulesOAuthLifetime {
		s.mu.Unlock()
		s.Cancel(id)
		return RulesOAuthStatus{}, errors.New("sign-in expired; try again")
	}
	if p.workspace != w.Root {
		s.mu.Unlock()
		return RulesOAuthStatus{}, errors.New("sign-in belongs to another Studio workspace")
	}
	if p.result != nil {
		result := *p.result
		s.mu.Unlock()
		s.Cancel(id)
		return result, nil
	}
	if p.failed {
		message := p.failureMessage
		if message == "" {
			message = "sign-in was declined or could not finish; try again or use a token"
		}
		s.mu.Unlock()
		s.Cancel(id)
		return RulesOAuthStatus{}, errors.New(message)
	}
	if p.token.AccessToken == "" || p.completing {
		s.mu.Unlock()
		return RulesOAuthStatus{Status: "pending"}, nil
	}
	p.completing = true
	token := p.token
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		p.completing = false
		s.mu.Unlock()
		s.Cancel(id)
	}()
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	stop := context.AfterFunc(p.ctx, cancel)
	defer stop()
	connectionID := p.input.Connection
	if connectionID == "" {
		var err error
		connectionID, err = documentID()
		if err != nil {
			return RulesOAuthStatus{}, err
		}
	}
	var result RulesOAuthStatus
	var commit func() error
	var repositoryLock *sync.Mutex
	var credentialRoot string
	storeLock := &connectionsMu
	if p.input.Provider == "confluence" {
		store, err := w.Documents()
		if err != nil {
			return result, err
		}
		c := DocumentConnection{ID: connectionID, Name: "Confluence · " + strings.TrimPrefix(p.discovery.Server, "https://"), Provider: "confluence-cloud", ServerURL: p.discovery.Server, CredentialType: "oauth-mcp", OAuth: &p.client}
		credentialRoot = store.Root
		source, err := readOAuthConfluence(ctx, c, token.AccessToken, s.Client, p.input.URL)
		if err != nil {
			return result, err
		}
		result = RulesOAuthStatus{Status: "complete", Connection: c, Source: &source}
		storeLock = &documentConnectionsMu
		commit = func() error {
			items, err := store.List()
			if err != nil {
				return err
			}
			names := map[string]string{}
			for _, item := range items {
				names[item.ID] = item.Name
			}
			c.Name = connectionDisplayName(c.Name, c.ID, names)
			result.Connection = c
			return store.persist(c, documentCredential{AccessToken: token.AccessToken, RefreshToken: token.RefreshToken, ExpiresAt: token.ExpiresAt})
		}
	} else {
		store, err := w.Connections()
		if err != nil {
			return result, err
		}
		name := "GitLab"
		if p.input.Provider == "github" {
			name = "GitHub"
		}
		c := Connection{ID: connectionID, Name: name + " · " + strings.TrimPrefix(p.discovery.Server, "https://"), Provider: p.input.Provider, ServerURL: p.discovery.Server, CredentialType: "oauth", OAuth: &p.client}
		credentialRoot = store.Root
		if _, _, err = readOAuthRepository(ctx, c, token.AccessToken, s.Client, p.input.URL); err != nil {
			return result, err
		}
		result = RulesOAuthStatus{Status: "complete", Connection: c}
		repositoryLock = oauthCredentialLock(store.Root, c.ID)
		commit = func() error {
			items, err := store.List()
			if err != nil {
				return err
			}
			names := map[string]string{}
			for _, item := range items {
				names[item.ID] = item.Name
			}
			c.Name = connectionDisplayName(c.Name, c.ID, names)
			result.Connection = c
			return store.persistOAuthLocked(c, token)
		}
	}
	storeLock.Lock()
	defer storeLock.Unlock()
	if repositoryLock != nil {
		repositoryLock.Lock()
		defer repositoryLock.Unlock()
	}
	file, err := lockOAuthCredential(ctx, credentialRoot, connectionID)
	if err != nil {
		return RulesOAuthStatus{}, err
	}
	defer file.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending[id] != p || ctx.Err() != nil {
		return RulesOAuthStatus{}, errors.New("sign-in was cancelled before the connection was saved")
	}
	if err := validateOAuthReconnect(w, p.input, p.discovery.Server); err != nil {
		return RulesOAuthStatus{}, err
	}
	if err := commit(); err != nil {
		return RulesOAuthStatus{}, err
	}
	p.result = &result
	p.token = rulesOAuthToken{}
	// All waiting callers can read the result, while the callback port is freed immediately.
	_ = p.server.Close()
	return result, nil
}
