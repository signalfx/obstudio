package organizationrules

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zalando/go-keyring"
	"golang.org/x/net/html"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

func confluenceStorageHTML(content string) (string, error) {
	if !strings.Contains(content, "<ac:") && !strings.Contains(content, "<ri:") && !strings.Contains(content, "<time") && !strings.Contains(content, "<![CDATA[") {
		return content, nil
	}
	var out strings.Builder
	var literals []string
	remaining, offset := content, 0
	tokenizer := html.NewTokenizer(strings.NewReader(remaining))
	for {
		kind := tokenizer.Next()
		raw := string(tokenizer.Raw())
		// HTML treats XML CDATA as a comment, potentially ending at the first '>'.
		// Read through the actual CDATA terminator before resuming tokenization.
		if (kind == html.CommentToken || kind == html.ErrorToken) && strings.HasPrefix(raw, "<![CDATA[") {
			end := strings.Index(remaining[offset+9:], "]]>")
			if end < 0 {
				return "", errors.New("Confluence literal content is missing its CDATA terminator")
			}
			out.WriteString(html.EscapeString(remaining[offset+9 : offset+9+end]))
			remaining = remaining[offset+9+end+3:]
			offset = 0
			tokenizer = html.NewTokenizer(strings.NewReader(remaining))
			continue
		}
		if kind == html.ErrorToken {
			if tokenizer.Err() != io.EOF {
				return "", errors.New("Confluence content could not be read")
			}
			if len(literals) > 0 {
				return "", errors.New("Confluence literal content is missing its closing tag")
			}
			return out.String(), nil
		}
		offset += len(raw)
		if kind == html.StartTagToken || kind == html.EndTagToken || kind == html.SelfClosingTagToken {
			token := tokenizer.Token()
			literal := token.Data == "ac:plain-text-body" || token.Data == "ac:plain-text-link-body"
			if literal && kind == html.StartTagToken {
				literals = append(literals, token.Data)
			}
			if literal && kind == html.EndTagToken {
				if len(literals) == 0 || literals[len(literals)-1] != token.Data {
					return "", errors.New("Confluence literal content has mismatched closing tags")
				}
				literals = literals[:len(literals)-1]
			}
			if kind == html.SelfClosingTagToken && !strings.Contains(" area base br col embed hr img input link meta param source track wbr ", " "+token.Data+" ") {
				raw = strings.TrimSuffix(raw, "/>") + ">" + "</" + token.Data + ">"
			}
		}
		out.WriteString(raw)
	}
}

func confluenceAttribute(node *html.Node, name string) string {
	for _, attribute := range node.Attr {
		if attribute.Key == name {
			return attribute.Val
		}
	}
	return ""
}

func confluenceReference(node *html.Node) string {
	if node.Type != html.ElementNode || !strings.HasPrefix(node.Data, "ri:") {
		return ""
	}
	switch node.Data {
	case "ri:page", "ri:blog-post":
		title := confluenceAttribute(node, "ri:content-title")
		id := confluenceAttribute(node, "ri:content-id")
		if title == "" {
			title, id = id, ""
		}
		if title != "" {
			if space := confluenceAttribute(node, "ri:space-key"); space != "" {
				title += " (" + space + ")"
			}
			if id != "" {
				title += " [" + id + "]"
			}
			return title
		}
	case "ri:url":
		if name := confluenceAttribute(node, "ri:value"); name != "" {
			if parsed, err := url.Parse(name); err == nil {
				parsed.User = nil
				return parsed.String()
			}
			return name
		}
	case "ri:attachment":
		// Signed query strings can occur in image attachment metadata. Only the
		// readable filename belongs in the model's source text and diagnostics.
		name, _, _ := strings.Cut(confluenceAttribute(node, "ri:filename"), "?")
		name, _, _ = strings.Cut(name, "#")
		if parsed, err := url.Parse(name); err == nil && parsed.Host != "" {
			parsed.User = nil
			name = parsed.String()
		}
		if name != "" {
			if owner := confluenceElement(node, "ri:page", 0); owner != nil {
				name += " on " + confluenceReference(owner)
			}
			return name
		}
	case "ri:user":
		for _, attribute := range []string{"ri:account-id", "ri:userkey", "ri:username"} {
			if name := confluenceAttribute(node, attribute); name != "" {
				return name
			}
		}
	case "ri:space":
		if name := confluenceAttribute(node, "ri:space-key"); name != "" {
			return name
		}
	case "ri:content-entity":
		if name := confluenceAttribute(node, "ri:content-id"); name != "" {
			return name
		}
	}
	return node.Data
}

func confluenceReadableReference(node *html.Node) bool {
	name := strings.TrimSpace(confluenceReference(node))
	if name == "" || name == node.Data {
		return false
	}
	switch node.Data {
	case "ri:page", "ri:blog-post", "ri:url", "ri:user", "ri:space", "ri:content-entity":
		return true
	case "ri:attachment":
		for parent, depth := node.Parent, 0; parent != nil && depth < maxDocumentDepth; parent, depth = parent.Parent, depth+1 {
			if parent.Data == "ac:image" {
				return false
			}
			if parent.Data == "ac:link" {
				return true
			}
		}
	}
	return false
}

func confluenceMacroName(node *html.Node) string {
	for _, attribute := range node.Attr {
		if attribute.Key == "ac:name" {
			return attribute.Val
		}
	}
	return ""
}

func confluenceElement(node *html.Node, name string, depth int) *html.Node {
	if depth > maxDocumentDepth {
		return nil
	}
	if node.Type == html.ElementNode && node.Data == name {
		return node
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if found := confluenceElement(child, name, depth+1); found != nil {
			return found
		}
	}
	return nil
}

func confluenceFormattingNode(node *html.Node, depth int) bool {
	if node.Type != html.ElementNode {
		return false
	}
	switch node.Data {
	case "ac:parameter":
		return confluenceMacroName(node) != "title"
	case "ac:adf-attribute", "ac:task-id", "ac:task-status":
		return true
	case "ac:adf-fallback":
		if node.Parent != nil {
			found, complete := confluenceADFContentState(node.Parent, depth)
			return found && complete
		}
		return false
	case "ac:structured-macro":
		return confluenceMacroName(node) == "toc"
	}
	return false
}

func confluenceReadableText(node *html.Node, depth int) bool {
	if depth > maxDocumentDepth {
		return false
	}
	if node.Type == html.TextNode {
		return strings.TrimSpace(node.Data) != ""
	}
	switch node.Data {
	case "script", "style", "iframe", "ac:adf-attribute", "ac:task-id", "ac:task-status":
		return false
	case "ac:parameter":
		if confluenceMacroName(node) != "title" {
			return false
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if confluenceReadableText(child, depth+1) {
			return true
		}
	}
	return false
}

func confluenceADFContentState(node *html.Node, depth int) (bool, bool) {
	found, complete := false, true
	var inspect func(*html.Node, int)
	inspect = func(child *html.Node, depth int) {
		if depth > maxDocumentDepth {
			complete = false
			return
		}
		if child.Data == "ac:adf-fallback" {
			return
		}
		if child.Data == "ac:adf-content" {
			found = true
			complete = complete && confluenceReadableText(child, depth+1)
			return
		}
		for c := child.FirstChild; c != nil; c = c.NextSibling {
			inspect(c, depth+1)
		}
	}
	inspect(node, depth)
	return found, complete
}

func confluenceContentIssues(content, format string) []ConversionIssue {
	issues := []ConversionIssue{}
	if format != "html" {
		return issues
	}
	normalized, err := confluenceStorageHTML(content)
	if err != nil {
		return []ConversionIssue{{Kind: "unreadable", Source: "Confluence document", Reason: err.Error()}}
	}
	doc, err := html.Parse(strings.NewReader(normalized))
	if err != nil {
		return issues
	}
	var walk func(*html.Node, int)
	walk = func(node *html.Node, depth int) {
		if depth > maxDocumentDepth || len(issues) >= 1000 {
			return
		}
		if node.Type == html.ElementNode {
			unread := node.Data == "ac:image" || (strings.HasPrefix(node.Data, "ri:") && !confluenceReadableReference(node))
			for _, attr := range node.Attr {
				if attr.Key == "data-type" && attr.Val == "media" {
					unread = true
				}
				if attr.Key == "data-type" && attr.Val == "extension" {
					macro := ""
					for _, field := range node.Attr {
						if field.Key == "data-extension-key" {
							macro = field.Val
						}
					}
					switch macro {
					case "toc", "code", "noformat", "info", "note", "warning", "tip", "panel", "expand", "status":
					default:
						unread = true
					}
				}
			}
			if node.Data == "ac:adf-extension" {
				found, complete := confluenceADFContentState(node, depth)
				fallback := confluenceElement(node, "ac:adf-fallback", depth)
				unread = ((found && !complete) || !confluenceReadableText(node, depth)) && (fallback == nil || !confluenceReadableText(fallback, depth))
			}
			if node.Data == "ac:structured-macro" {
				switch confluenceMacroName(node) {
				case "toc", "code", "noformat", "info", "note", "warning", "tip", "panel", "expand", "status":
				default:
					unread = true
				}
			}
			if unread {
				source := "Confluence " + node.Data
				if name := confluenceReference(node); name != "" {
					source += ": " + name
				}
				issues = append(issues, ConversionIssue{Kind: "unreadable", Source: source, Reason: "Linked or embedded content was not loaded; import its requirements as text before treating this document as complete"})
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child, depth+1)
		}
	}
	walk(doc, 0)
	return issues
}

const documentCredentialService = "com.splunk.obstudio.documents"

type DocumentConnection struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Provider       string            `json:"provider"`
	ServerURL      string            `json:"serverUrl"`
	CloudID        string            `json:"cloudId,omitempty"`
	CredentialType string            `json:"credentialType,omitempty"`
	OAuth          *RulesOAuthClient `json:"oauth,omitempty"`
}

type DocumentConnectionStore struct {
	Root       string
	Secrets    CredentialStore
	HTTPClient *http.Client
}

type documentCredential struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expiresAt,omitempty"`
	Email        string    `json:"email,omitempty"`
}

func (w *Workspace) Documents() (*DocumentConnectionStore, error) {
	if w.DocumentConnections != nil {
		return w.DocumentConnections, nil
	}
	repositories, err := w.Connections()
	if err != nil {
		return nil, err
	}
	// Serialize credential rotation across store instances created for API calls.
	return &DocumentConnectionStore{Root: filepath.Join(repositories.Root, "documents"), Secrets: repositories.Secrets, HTTPClient: repositories.HTTPClient}, nil
}

var documentConnectionsMu sync.Mutex

var pageIDPattern = regexp.MustCompile(`^[0-9]+$`)

var cloudIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

func confluenceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && localRulesHost(u.Hostname()))) {
		return nil, errors.New("provide an HTTPS Confluence page link without credentials")
	}
	for key := range u.Query() {
		switch strings.ToLower(key) {
		case "token", "access_token", "private_token", "password":
			return nil, errors.New("keep Confluence credentials in the connection, outside the page URL")
		}
	}
	u.Host = strings.ToLower(u.Host)
	return u, nil
}

func confluencePage(raw string) (server string, id string, err error) {
	u, e := confluenceURL(raw)
	if e != nil {
		return "", "", e
	}
	path := u.Path
	if strings.HasSuffix(path, "/pages/viewpage.action") {
		id = u.Query().Get("pageId")
		path = strings.TrimSuffix(path, "/pages/viewpage.action")
	} else {
		index := strings.Index(path, "/spaces/")
		if index >= 0 {
			parts := strings.Split(strings.TrimPrefix(path[index:], "/"), "/")
			if len(parts) >= 4 && parts[2] == "pages" {
				id = parts[3]
				path = path[:index]
			}
		} else if index = strings.Index(path, "/pages/"); index >= 0 {
			id = strings.Split(path[index+7:], "/")[0]
			path = path[:index]
		}
	}
	if !pageIDPattern.MatchString(id) {
		return "", "", errors.New("copy the full Confluence page URL containing /pages/<page-id> or pageId; short sharing links are not supported")
	}
	u.Path = strings.TrimRight(path, "/")
	u.RawPath = ""
	u.RawQuery = ""
	return u.String(), id, nil
}

func validateDocumentConnection(c DocumentConnection) error {
	if !connectionIDPattern.MatchString(c.ID) {
		return errors.New("invalid document connection ID")
	}
	u, err := confluenceURL(c.ServerURL)
	if err != nil || u.RawQuery != "" || strings.HasSuffix(u.Path, "/") {
		return errors.New("invalid Confluence server URL")
	}
	if c.Provider != "confluence-cloud" && c.Provider != "confluence-datacenter" {
		return errors.New("choose Confluence Cloud or Data Center")
	}
	if c.Provider == "confluence-cloud" {
		if u.Scheme != "https" {
			return errors.New("invalid Confluence Cloud site")
		}
		if c.CredentialType == "oauth-mcp" {
			if !strings.HasSuffix(u.Hostname(), ".atlassian.net") || u.Host != u.Hostname() || u.Path != "/wiki" {
				return errors.New("provide a Confluence Cloud site for OAuth")
			}
			if c.OAuth == nil {
				return errors.New("Confluence OAuth settings are incomplete")
			}
			if err := c.OAuth.validate(c.ServerURL, "confluence"); err != nil {
				return err
			}
		} else if c.CredentialType == "api-token" {
			if !strings.HasSuffix(u.Hostname(), ".atlassian.net") || u.Host != u.Hostname() || u.Path != "/wiki" || (c.CloudID != "" && !cloudIDPattern.MatchString(c.CloudID)) {
				return errors.New("provide a Confluence Cloud page link from your atlassian.net site")
			}
		} else {
			return errors.New("invalid Confluence Cloud connection")
		}
	} else if u.Hostname() == "atlassian.net" || strings.HasSuffix(u.Hostname(), ".atlassian.net") {
		return errors.New("Confluence Cloud requires an Atlassian email and API token, or Atlassian sign-in")
	} else if c.CredentialType != "" {
		return errors.New("invalid Confluence Data Center credential type")
	}
	if c.CredentialType != "oauth-mcp" && c.OAuth != nil {
		return errors.New("OAuth settings require an OAuth connection")
	}
	if c.Name == "" || len(c.Name) > 180 {
		return errors.New("invalid Confluence connection name")
	}
	return nil
}

func (s *DocumentConnectionStore) Get(id string) (DocumentConnection, error) {
	var c DocumentConnection
	if !connectionIDPattern.MatchString(id) {
		return c, setupFailure("needs_connection", "invalid document connection ID")
	}
	b, err := readConnectionMetadata(s.Root, id+".json")
	if err != nil || json.Unmarshal(b, &c) != nil || c.ID != id || validateDocumentConnection(c) != nil {
		return DocumentConnection{}, setupFailure("needs_connection", "Confluence connection is unavailable; connect again")
	}
	return c, nil
}

func (s *DocumentConnectionStore) List() ([]DocumentConnection, error) {
	result := []DocumentConnection{}
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return nil, errors.New("cannot read Confluence connections")
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if !connectionIDPattern.MatchString(id) {
			continue
		}
		c, err := s.Get(id)
		if err != nil {
			continue
		}
		result = append(result, c)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func (s *DocumentConnectionStore) Remove(id string) error {
	documentConnectionsMu.Lock()
	defer documentConnectionsMu.Unlock()
	c, err := s.Get(id)
	if err != nil {
		return err
	}
	file, err := lockOAuthCredential(context.Background(), s.Root, c.ID)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := s.Secrets.Delete(documentCredentialService, id); err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return errors.New("cannot remove the stored Confluence credential")
	}
	return os.Remove(filepath.Join(s.Root, id+".json"))
}

func documentID() (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}

func (s *DocumentConnectionStore) persist(c DocumentConnection, secret documentCredential) error {
	if err := validateDocumentConnection(c); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Root, 0700); err != nil {
		return errors.New("cannot save Confluence settings")
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	f, err := os.CreateTemp(s.Root, ".document-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Close()
	} else {
		_ = f.Close()
	}
	if err != nil {
		return errors.New("cannot save Confluence settings")
	}
	encoded, _ := json.Marshal(secret)
	destination := filepath.Join(s.Root, c.ID+".json")
	retained, err := retainNewConnection(f.Name(), destination)
	if err != nil {
		return errors.New("cannot save Confluence settings")
	}
	old, _ := s.Secrets.Get(documentCredentialService, c.ID)
	if err = s.Secrets.Set(documentCredentialService, c.ID, string(encoded)); err != nil {
		forgetUnwrittenConnection(destination, retained, err)
		return errors.New("cannot save Confluence credentials in the system credential store")
	}
	if !retained {
		if err = os.Rename(f.Name(), destination); err != nil {
			if old != "" {
				_ = s.Secrets.Set(documentCredentialService, c.ID, old)
			} else {
				_ = s.Secrets.Delete(documentCredentialService, c.ID)
			}
			return errors.New("cannot save Confluence settings")
		}
	}
	return nil
}

func (s *DocumentConnectionStore) ConnectPAT(ctx context.Context, link, token, id string) (DocumentConnection, SourceDocument, error) {
	documentConnectionsMu.Lock()
	defer documentConnectionsMu.Unlock()
	var c DocumentConnection
	server, _, err := confluencePage(link)
	if err != nil {
		return c, SourceDocument{}, err
	}
	token, err = cleanRulesToken(token)
	if err != nil {
		return c, SourceDocument{}, errors.New("provide a valid Confluence personal access token")
	}
	if id != "" {
		c, err = s.Get(id)
		if err != nil {
			return c, SourceDocument{}, err
		}
		if c.Provider != "confluence-datacenter" || c.ServerURL != server {
			return c, SourceDocument{}, errors.New("this connection belongs to another Confluence site")
		}
	}
	if c.ID == "" {
		c.ID, err = documentID()
		if err != nil {
			return c, SourceDocument{}, err
		}
		c.Provider = "confluence-datacenter"
		c.ServerURL = server
		c.Name = "Confluence · " + strings.TrimPrefix(strings.TrimPrefix(server, "https://"), "http://")
	}
	if err = validateDocumentConnection(c); err != nil {
		return c, SourceDocument{}, err
	}
	source, err := readConfluencePage(ctx, link, c, token)
	if err != nil {
		return c, SourceDocument{}, err
	}
	err = s.persist(c, documentCredential{AccessToken: token})
	return c, source, err
}

func validConfluenceEmail(email string) bool {
	address, err := mail.ParseAddress(email)
	return err == nil && address.Address == email && len(email) <= 320 && !strings.ContainsAny(email, ":\r\n")
}

func confluenceBasic(email, token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token))
}

func (s *DocumentConnectionStore) ConnectAPIToken(ctx context.Context, link, email, token, id string) (DocumentConnection, SourceDocument, error) {
	documentConnectionsMu.Lock()
	defer documentConnectionsMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var c DocumentConnection
	server, _, err := confluencePage(link)
	if err != nil {
		return c, SourceDocument{}, err
	}
	email = strings.TrimSpace(email)
	if !validConfluenceEmail(email) {
		return c, SourceDocument{}, errors.New("provide the Atlassian email used to create the API token")
	}
	token, err = cleanRulesToken(token)
	if err != nil {
		return c, SourceDocument{}, errors.New("provide a valid Confluence API token")
	}
	if id != "" {
		c, err = s.Get(id)
		if err != nil {
			return c, SourceDocument{}, err
		}
		if c.Provider != "confluence-cloud" || c.CredentialType != "api-token" || c.ServerURL != server {
			return c, SourceDocument{}, errors.New("this connection uses another Confluence site or sign-in method")
		}
	}
	if c.ID == "" {
		c.ID, err = documentID()
		if err != nil {
			return c, SourceDocument{}, err
		}
		c.Provider, c.CredentialType, c.ServerURL = "confluence-cloud", "api-token", server
		c.Name = "Confluence · " + strings.TrimPrefix(server, "https://")
	}
	if err = validateDocumentConnection(c); err != nil {
		return c, SourceDocument{}, err
	}
	// A replacement token may use a different endpoint from the previous token.
	c.CloudID = ""
	authorization := confluenceBasic(email, token)
	source, err := readConfluencePageAuthorized(ctx, link, c, authorization)
	var status *confluenceHTTPError
	if errors.As(err, &status) && (status.Status == 401 || status.Status == 403) {
		u, _ := url.Parse(server)
		u.Path = "/_edge/tenant_info"
		raw, discoveryErr := confluenceHTTP(ctx, http.MethodGet, u.String(), "", nil)
		if discoveryErr == nil {
			var tenant struct {
				CloudID string `json:"cloudId"`
			}
			if json.Unmarshal(raw, &tenant) == nil && cloudIDPattern.MatchString(tenant.CloudID) {
				c.CloudID = tenant.CloudID
				source, err = readConfluencePageAuthorized(ctx, link, c, authorization)
			}
		}
	}
	if err != nil {
		return c, SourceDocument{}, err
	}
	err = s.persist(c, documentCredential{AccessToken: token, Email: email})
	return c, source, err
}

func (s *DocumentConnectionStore) Read(ctx context.Context, link, id string) (SourceDocument, error) {
	documentConnectionsMu.Lock()
	defer documentConnectionsMu.Unlock()
	c, err := s.Get(id)
	if err != nil {
		return SourceDocument{}, err
	}
	server, _, err := confluencePage(link)
	if err != nil {
		return SourceDocument{}, err
	}
	if server != c.ServerURL {
		return SourceDocument{}, errors.New("this connection belongs to another Confluence site")
	}
	if c.CredentialType == "oauth-mcp" {
		file, err := lockOAuthCredential(ctx, s.Root, c.ID)
		if err != nil {
			return SourceDocument{}, err
		}
		defer file.Close()
		c, err = s.Get(id)
		if err != nil {
			return SourceDocument{}, err
		}
	}
	raw, err := s.Secrets.Get(documentCredentialService, id)
	var secret documentCredential
	if err != nil || json.Unmarshal([]byte(raw), &secret) != nil || secret.AccessToken == "" {
		return SourceDocument{}, setupFailure("needs_credential", "Confluence credential is unavailable; reconnect")
	}
	if c.CredentialType == "api-token" {
		if !validConfluenceEmail(secret.Email) {
			return SourceDocument{}, setupFailure("needs_credential", "Confluence email is unavailable; reconnect")
		}
		return readConfluencePageAuthorized(ctx, link, c, confluenceBasic(secret.Email, secret.AccessToken))
	}
	if c.CredentialType == "oauth-mcp" {
		current := rulesOAuthToken{AccessToken: secret.AccessToken, RefreshToken: secret.RefreshToken, ExpiresAt: secret.ExpiresAt, TokenType: "Bearer"}
		next, err := refreshRulesOAuth(ctx, s.HTTPClient, *c.OAuth, current, filepath.Dir(s.Root))
		if err != nil {
			return SourceDocument{}, err
		}
		if next != current {
			secret.AccessToken, secret.RefreshToken, secret.ExpiresAt = next.AccessToken, next.RefreshToken, next.ExpiresAt
			if err = s.persist(c, secret); err != nil {
				return SourceDocument{}, err
			}
		}
		return readOAuthConfluence(ctx, c, next.AccessToken, s.HTTPClient, link)
	}
	return readConfluencePage(ctx, link, c, secret.AccessToken)
}

type confluenceHTTPError struct{ Status int }

func (e *confluenceHTTPError) Error() string {
	switch e.Status {
	case 401:
		return "Confluence rejected this credential (HTTP 401); reconnect"
	case 403:
		return "Confluence denied access (HTTP 403); check page permissions"
	case 404:
		return "Confluence page was not found or is inaccessible (HTTP 404)"
	case 429:
		return "Confluence is rate limiting requests; try again later"
	default:
		return fmt.Sprintf("Confluence returned HTTP %d; try again", e.Status)
	}
}

func confluenceHTTP(ctx context.Context, method, location, token string, body io.Reader) ([]byte, error) {
	authorization := ""
	if token != "" {
		authorization = "Bearer " + token
	}
	return confluenceAuthorizedHTTP(ctx, method, location, authorization, body)
}

func confluenceAuthorizedHTTP(ctx context.Context, method, location, authorization string, body io.Reader) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, location, body)
	if err != nil {
		return nil, errors.New("invalid Confluence request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	// Confluence endpoints are exact; even same-origin redirects can escape a
	// Data Center installation path. Never forward document credentials on one.
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return nil, errors.New("cannot reach Confluence; check the server and network connection")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, &confluenceHTTPError{response.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(response.Body, MaxDocumentBytes*2+1))
	if err != nil || len(b) > MaxDocumentBytes*2 {
		return nil, errors.New("Confluence response is incomplete or exceeds 2 MiB")
	}
	return b, nil
}

func readConfluencePage(ctx context.Context, link string, c DocumentConnection, token string) (SourceDocument, error) {
	authorization := ""
	if token != "" {
		authorization = "Bearer " + token
	}
	return readConfluencePageAuthorized(ctx, link, c, authorization)
}

func readConfluencePageAuthorized(ctx context.Context, link string, c DocumentConnection, authorization string) (SourceDocument, error) {
	server, id, err := confluencePage(link)
	if err != nil {
		return SourceDocument{}, err
	}
	if server != c.ServerURL {
		return SourceDocument{}, errors.New("this connection belongs to another Confluence site")
	}
	endpoint := server + "/rest/api/content/" + id + "?expand=body.storage,version"
	if c.Provider == "confluence-public-cloud" || c.CredentialType == "api-token" {
		endpoint = server + "/api/v2/pages/" + id + "?body-format=storage"
	}
	if c.Provider == "confluence-cloud" && c.CloudID != "" {
		endpoint = "https://api.atlassian.com/ex/confluence/" + c.CloudID + "/wiki/api/v2/pages/" + id + "?body-format=storage"
	}
	raw, err := confluenceAuthorizedHTTP(ctx, http.MethodGet, endpoint, authorization, nil)
	if err != nil {
		return SourceDocument{}, err
	}
	var page struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
		Body struct {
			Storage struct {
				Value string `json:"value"`
			} `json:"storage"`
			ADF struct {
				Value string `json:"value"`
			} `json:"atlas_doc_format"`
		} `json:"body"`
	}
	if json.Unmarshal(raw, &page) != nil || page.ID != id || page.Title == "" || page.Version.Number < 1 {
		return SourceDocument{}, errors.New("Confluence returned an incomplete page; check the page link and access")
	}
	content, format := page.Body.Storage.Value, "html"
	if content == "" && page.Body.ADF.Value != "" {
		content = page.Body.ADF.Value
		format = "adf"
	}
	if strings.TrimSpace(content) == "" || len(content) > MaxDocumentBytes {
		return SourceDocument{}, errors.New("Confluence page is empty or exceeds 1 MiB; export a smaller document")
	}
	return SourceDocument{Name: page.Title, Format: format, Content: content, URL: link, Version: page.Version.Number, Issues: confluenceContentIssues(content, format)}, nil
}
