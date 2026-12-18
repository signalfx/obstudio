package organizationrules

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/zalando/go-keyring"
)

const rulesCredentialService = "com.splunk.obstudio.rules"

var connectionIDPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
var environmentNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var connectionsMu sync.Mutex

// Connection contains shareable settings; the credential remains in the OS
// store or the named process environment variable.
type Connection struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Provider       string            `json:"provider"`
	ServerURL      string            `json:"serverUrl"`
	CredentialType string            `json:"credentialType"`
	TokenEnv       string            `json:"tokenEnv,omitempty"`
	Account        string            `json:"account,omitempty"`
	OAuth          *RulesOAuthClient `json:"oauth,omitempty"`
}

type ConnectionInput struct {
	Connection
	Token string `json:"token,omitempty"`
}

type CredentialStore interface {
	Get(service, account string) (string, error)
	Set(service, account, secret string) error
	Delete(service, account string) error
}

type ConnectionStore struct {
	Root       string
	Secrets    CredentialStore
	HTTPClient *http.Client
}

func (w *Workspace) Connections() (*ConnectionStore, error) {
	if w.RepositoryConnections != nil {
		return w.RepositoryConnections, nil
	}
	if directory := os.Getenv("OBSTUDIO_RULES_CONNECTIONS_DIR"); directory != "" {
		if !filepath.IsAbs(directory) {
			return nil, errors.New("rules connections directory must be an absolute path")
		}
		return &ConnectionStore{Root: directory, Secrets: systemCredentialStore{}}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, errors.New("cannot find the rules connection directory")
	}
	return &ConnectionStore{Root: filepath.Join(home, ".obstudio", "rules-connections"), Secrets: systemCredentialStore{}}, nil
}

func validateConnection(c *Connection) error {
	if c.ID != "" && !connectionIDPattern.MatchString(c.ID) {
		return errors.New("invalid rules connection ID")
	}
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" || len(c.Name) > 120 {
		return errors.New("give the connection a name of up to 120 characters")
	}
	if c.Provider != "github" && c.Provider != "gitlab" {
		return errors.New("choose GitHub or GitLab")
	}
	u, err := rulesDownloadURL(c.ServerURL)
	if err != nil || u.RawQuery != "" {
		return errors.New("provide the GitHub or GitLab server URL")
	}
	if u.Scheme != "https" && !localRulesHost(u.Hostname()) {
		return errors.New("repository connections require HTTPS; HTTP is available for local servers")
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	if c.Provider == "github" {
		if u.Host == "api.github.com" || u.Host == "raw.githubusercontent.com" {
			u.Host = "github.com"
		}
		if strings.HasSuffix(u.Hostname(), ".ghe.com") {
			u.Host = strings.TrimPrefix(u.Host, "api.")
		}
		u.Path = strings.TrimSuffix(u.Path, "/api/v3")
	} else {
		u.Path = strings.TrimSuffix(u.Path, "/api/v4")
	}
	c.ServerURL = u.String()
	if c.CredentialType == "" {
		c.CredentialType = "bearer"
		if c.Provider == "gitlab" {
			c.CredentialType = "private-token"
		}
	}
	if c.CredentialType == "oauth" {
		if c.OAuth == nil {
			return errors.New("OAuth connection settings are missing; reconnect")
		}
		if err := c.OAuth.validate(c.ServerURL, c.Provider); err != nil {
			return err
		}
	} else if c.OAuth != nil {
		return errors.New("OAuth settings require an OAuth connection")
	} else if c.CredentialType != "bearer" && (c.Provider != "gitlab" || (c.CredentialType != "private-token" && c.CredentialType != "job-token")) {
		return errors.New("unsupported credential type for this provider")
	}
	if c.TokenEnv != "" && !environmentNamePattern.MatchString(c.TokenEnv) {
		return errors.New("provide the name of an environment variable containing the token")
	}
	return nil
}

func localRulesHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1" || strings.HasSuffix(host, ".localhost")
}

// Read metadata through the opened root and descriptor so a replaced file or
// a special file cannot turn connection discovery into an unbounded read.
func readConnectionMetadata(directory, name string) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := openReadOnlyFile(root, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("connection metadata must be a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxBytes {
		return nil, errors.New("connection metadata is too large")
	}
	return raw, nil
}

func (s *ConnectionStore) Get(id string) (Connection, error) {
	if !connectionIDPattern.MatchString(id) {
		return Connection{}, errors.New("invalid rules connection ID")
	}
	raw, err := readConnectionMetadata(s.Root, id+".json")
	if errors.Is(err, os.ErrNotExist) {
		raw, err = readConnectionMetadata(s.Root, filepath.Join("oauth", id+".json"))
	}
	if err != nil {
		return Connection{}, setupFailure("needs_connection", "rules connection is unavailable; select or add a connection")
	}
	var c Connection
	if json.Unmarshal(raw, &c) != nil || c.ID != id || validateConnection(&c) != nil {
		return Connection{}, setupFailure("needs_connection", "rules connection settings are invalid")
	}
	return c, nil
}

func (s *ConnectionStore) List() ([]Connection, error) {
	items := []Connection{}
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return items, nil
	}
	if err != nil {
		return nil, errors.New("cannot read rules connections")
	}
	if oauthEntries, oauthErr := os.ReadDir(filepath.Join(s.Root, "oauth")); oauthErr == nil {
		entries = append(entries, oauthEntries...)
	} else if !errors.Is(oauthErr, os.ErrNotExist) {
		return nil, errors.New("cannot read OAuth connections")
	}
	for _, entry := range entries {
		id := strings.TrimSuffix(entry.Name(), ".json")
		if entry.IsDir() || !connectionIDPattern.MatchString(id) {
			continue
		}
		c, err := s.Get(id)
		if err != nil {
			continue
		}
		items = append(items, c)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items, nil
}

func connectionDisplayName(base, id string, existing map[string]string) string {
	if name := existing[id]; name != "" {
		return name
	}
	used := make(map[string]bool, len(existing))
	for _, name := range existing {
		used[name] = true
	}
	for number := 1; ; number++ {
		suffix := ""
		if number > 1 {
			suffix = " " + strconv.Itoa(number)
		}
		name := base
		for len(name)+len(suffix) > 120 {
			_, size := utf8.DecodeLastRuneInString(name)
			name = name[:len(name)-size]
		}
		if name += suffix; !used[name] {
			return name
		}
	}
}

type ConnectionTestResult struct {
	Status       string `json:"status"`
	RulesHash    string `json:"rulesHash,omitempty"`
	DocumentHash string `json:"documentHash,omitempty"`
}

func (w *Workspace) TestStoredConnection(ctx context.Context, id, link string) (ConnectionTestResult, error) {
	repositories, err := w.Connections()
	if err != nil {
		return ConnectionTestResult{}, err
	}
	_, repositoryErr := repositories.Get(id)
	if repositoryErr == nil {
		hash, err := repositories.Test(ctx, id, link)
		if err != nil {
			return ConnectionTestResult{}, err
		}
		return ConnectionTestResult{Status: "connected", RulesHash: hash}, nil
	}
	documents, err := w.Documents()
	if err != nil {
		return ConnectionTestResult{}, err
	}
	if _, err := documents.Get(id); err != nil {
		return ConnectionTestResult{}, repositoryErr
	}
	source, err := documents.Read(ctx, link, id)
	if err != nil {
		return ConnectionTestResult{}, err
	}
	return ConnectionTestResult{Status: "connected", DocumentHash: Digest([]byte(source.Content))}, nil
}

func (w *Workspace) RemoveStoredConnection(id string) error {
	repositories, err := w.Connections()
	if err != nil {
		return err
	}
	_, repositoryErr := repositories.Get(id)
	if repositoryErr == nil {
		return repositories.Remove(id)
	}
	documents, err := w.Documents()
	if err != nil {
		return err
	}
	if _, err := documents.Get(id); err != nil {
		return repositoryErr
	}
	return documents.Remove(id)
}

func (s *ConnectionStore) credential(c Connection) (string, error) {
	return s.credentialContext(context.Background(), c)
}

var oauthCredentialLocks sync.Map

func oauthCredentialLock(root, id string) *sync.Mutex {
	lock, _ := oauthCredentialLocks.LoadOrStore(root+"/"+id, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (s *ConnectionStore) credentialContext(ctx context.Context, c Connection) (string, error) {
	if c.CredentialType == "oauth" && c.TokenEnv == "" {
		lock := oauthCredentialLock(s.Root, c.ID)
		lock.Lock()
		defer lock.Unlock()
		file, err := lockOAuthCredential(ctx, s.Root, c.ID)
		if err != nil {
			return "", err
		}
		defer file.Close()
		c, err = s.Get(c.ID)
		if err != nil {
			return "", err
		}
	}
	var token string
	var err error
	if c.TokenEnv != "" {
		token = os.Getenv(c.TokenEnv)
	} else {
		token, err = s.Secrets.Get(rulesCredentialService, c.ID)
	}
	if err != nil || token == "" {
		return "", setupFailure("needs_credential", "rules credential is unavailable; reconnect or configure its environment variable")
	}
	if c.CredentialType == "oauth" {
		var secret rulesOAuthToken
		if len(token) > 64<<10 || json.Unmarshal([]byte(token), &secret) != nil || c.OAuth == nil {
			return "", setupFailure("needs_credential", "OAuth credentials are unavailable; reconnect")
		}
		if c.TokenEnv != "" {
			if !secret.ExpiresAt.IsZero() && time.Now().After(secret.ExpiresAt) {
				return "", setupFailure("needs_credential", "the CI OAuth credential expired; supply a current credential")
			}
		} else {
			next, refreshErr := refreshRulesOAuth(ctx, s.HTTPClient, *c.OAuth, secret, s.Root)
			if refreshErr != nil {
				return "", refreshErr
			}
			if next != secret {
				raw, _ := json.Marshal(next)
				if err := s.Secrets.Set(rulesCredentialService, c.ID, string(raw)); err != nil {
					return "", errors.New("cannot save refreshed OAuth credentials")
				}
				secret = next
			}
		}
		return cleanRulesToken(secret.AccessToken)
	}
	clean, err := cleanRulesToken(token)
	if err != nil {
		return "", setupFailure("needs_credential", err.Error())
	}
	return clean, nil
}

func cleanRulesToken(token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 8192 || strings.ContainsAny(token, "\r\n\x00") {
		return "", errors.New("provide a valid repository access token")
	}
	return token, nil
}

// Save tests the actual rules file before changing an existing credential.
func (s *ConnectionStore) Save(ctx context.Context, input ConnectionInput, rulesURL string) (Connection, error) {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	connectionsMu.Lock()
	defer connectionsMu.Unlock()
	c := input.Connection
	if err := validateConnection(&c); err != nil {
		return Connection{}, err
	}
	if c.CredentialType == "oauth" {
		return Connection{}, errors.New("use OAuth sign-in to add or reconnect an OAuth connection")
	}
	if c.ID == "" && c.Provider == "gitlab" && c.CredentialType != "private-token" {
		return Connection{}, errors.New("new GitLab connections use a personal access token; omit credentialType")
	}
	var old Connection
	if c.ID == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return Connection{}, err
		}
		c.ID = hex.EncodeToString(id[:])
	} else {
		var err error
		old, err = s.Get(c.ID)
		if err != nil {
			return Connection{}, err
		}
		if old.Provider != c.Provider || old.ServerURL != c.ServerURL || old.CredentialType != c.CredentialType || old.TokenEnv != c.TokenEnv {
			return Connection{}, errors.New("add a new connection to change its server or credential type")
		}
	}
	if c.TokenEnv != "" && input.Token != "" {
		return Connection{}, errors.New("choose a stored token or an environment variable")
	}
	token := input.Token
	var err error
	if c.TokenEnv != "" || (token == "" && old.ID != "") {
		token, err = s.credentialContext(ctx, c)
	} else {
		token, err = cleanRulesToken(token)
	}
	if err != nil {
		return Connection{}, err
	}
	if _, _, err := downloadConnectedRules(ctx, rulesURL, c, token); err != nil {
		return Connection{}, err
	}
	// File-read credentials can lack profile access. Keep their access narrow.
	c.Account = connectionAccount(ctx, c, token)
	if err := ctx.Err(); err != nil {
		return Connection{}, err
	}
	if err := os.MkdirAll(s.Root, 0700); err != nil {
		return Connection{}, errors.New("cannot create the rules connection directory")
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	tmp, err := os.CreateTemp(s.Root, ".connection-")
	if err != nil {
		return Connection{}, errors.New("cannot save rules connection settings")
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(append(raw, '\n'))
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return Connection{}, errors.New("cannot save rules connection settings")
	}
	destination := filepath.Join(s.Root, c.ID+".json")
	retained := false
	previousToken := ""
	if c.TokenEnv == "" {
		retained, err = retainNewConnection(tmp.Name(), destination)
		if err != nil {
			return Connection{}, errors.New("cannot save rules connection settings")
		}
		if old.ID != "" {
			previousToken, _ = s.Secrets.Get(rulesCredentialService, c.ID)
		}
		if err := s.Secrets.Set(rulesCredentialService, c.ID, token); err != nil {
			forgetUnwrittenConnection(destination, retained, err)
			return Connection{}, errors.New("cannot save the token in the system credential store; use an environment credential on headless systems")
		}
	}
	if !retained {
		if err := os.Rename(tmp.Name(), destination); err != nil {
			if c.TokenEnv == "" {
				if previousToken != "" {
					_ = s.Secrets.Set(rulesCredentialService, c.ID, previousToken)
				} else {
					_ = s.Secrets.Delete(rulesCredentialService, c.ID)
				}
			}
			return Connection{}, errors.New("cannot save rules connection settings")
		}
	}
	return c, nil
}

func (s *ConnectionStore) Remove(id string) error {
	connectionsMu.Lock()
	defer connectionsMu.Unlock()
	c, err := s.Get(id)
	if err != nil {
		return err
	}
	if c.CredentialType == "oauth" {
		lock := oauthCredentialLock(s.Root, c.ID)
		lock.Lock()
		defer lock.Unlock()
		file, err := lockOAuthCredential(context.Background(), s.Root, c.ID)
		if err != nil {
			return err
		}
		defer file.Close()
	}
	if c.TokenEnv == "" {
		if err := s.Secrets.Delete(rulesCredentialService, c.ID); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return errors.New("cannot remove the stored rules credential")
		}
	}
	directory := s.Root
	if c.CredentialType == "oauth" {
		directory = filepath.Join(directory, "oauth")
	}
	return os.Remove(filepath.Join(directory, id+".json"))
}

func (s *ConnectionStore) Test(ctx context.Context, id, rulesURL string) (string, error) {
	c, err := s.Get(id)
	if err != nil {
		return "", err
	}
	token, err := s.credentialContext(ctx, c)
	if err != nil {
		return "", err
	}
	raw, _, err := downloadConnectedRulesWithClient(ctx, rulesURL, c, token, s.HTTPClient)
	if err != nil {
		return "", err
	}
	return Digest(raw), nil
}

func connectionAPI(c Connection) string {
	if c.Provider == "github" {
		if c.ServerURL == "https://github.com" {
			return "https://api.github.com"
		}
		server, _ := url.Parse(c.ServerURL)
		if strings.HasSuffix(server.Hostname(), ".ghe.com") {
			server.Host = "api." + server.Host
			return server.String()
		}
		return c.ServerURL + "/api/v3"
	}
	return c.ServerURL + "/api/v4"
}

func connectionHeader(c Connection) string {
	switch c.CredentialType {
	case "job-token":
		return "JOB-TOKEN"
	case "private-token":
		return "PRIVATE-TOKEN"
	default:
		return "Authorization"
	}
}

func connectionAccount(ctx context.Context, c Connection, token string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if c.CredentialType == "job-token" {
		return ""
	}
	raw, _, err := rulesHTTPGet(ctx, connectionAPI(c)+"/user", "application/json", connectionHeader(c), token)
	if err != nil {
		return ""
	}
	var account struct {
		Login    string `json:"login"`
		Username string `json:"username"`
	}
	if json.Unmarshal(raw, &account) != nil {
		return ""
	}
	if c.Provider == "github" {
		return account.Login
	}
	return account.Username
}

func sameRulesOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}
