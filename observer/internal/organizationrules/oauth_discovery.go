package organizationrules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const confluenceMCPResource = "https://mcp.atlassian.com/v2/mcp"

type RulesOAuthCapabilities struct {
	Available              bool   `json:"available"`
	CIMD                   bool   `json:"cimd"`
	DCR                    bool   `json:"dcr"`
	Registration           string `json:"registration,omitempty"`
	NeedsClientMetadataURL bool   `json:"needsClientMetadataUrl,omitempty"`
}

type rulesOAuthHTTPError struct {
	status int
	code   string
}

func (e *rulesOAuthHTTPError) Error() string {
	return fmt.Sprintf("sign-in service returned HTTP %d", e.status)
}

type RulesOAuthInput struct {
	Provider          string `json:"provider"`
	URL               string `json:"url"`
	Connection        string `json:"connection,omitempty"`
	ServerURL         string `json:"serverUrl,omitempty"`
	ClientMetadataURL string `json:"clientMetadataUrl,omitempty"`
}

type rulesOAuthMetadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint,omitempty"`
	CIMD                  bool     `json:"client_id_metadata_document_supported"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
}

type RulesOAuthClient struct {
	Issuer        string `json:"issuer"`
	ClientID      string `json:"clientId"`
	TokenEndpoint string `json:"tokenEndpoint"`
	Resource      string `json:"resource"`
	Registration  string `json:"registration"`
}

type rulesOAuthDiscovery struct {
	Capabilities RulesOAuthCapabilities
	Metadata     rulesOAuthMetadata
	Resource     string
	Server       string
	Scope        string
	MetadataURL  string
}

func rulesOAuthHTTP(client *http.Client) *http.Client {
	if client != nil {
		return client
	}
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func rulesOAuthRequest(ctx context.Context, client *http.Client, method, address, contentType, token string, body []byte) ([]byte, http.Header, error) {
	target, err := confluenceURL(address)
	if err != nil {
		return nil, nil, errors.New("OAuth returned an invalid endpoint")
	}
	request, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, errors.New("cannot prepare OAuth request")
	}
	request.Header.Set("Accept", "application/json, text/event-stream")
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := rulesOAuthHTTP(client).Do(request)
	if err != nil {
		return nil, nil, errors.New("cannot reach the sign-in service; check the network and retry")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure struct {
			Code string `json:"error"`
		}
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
		code := ""
		if readErr == nil && len(raw) <= 4096 && json.Unmarshal(raw, &failure) == nil && rejectedRulesOAuthClient(failure.Code) {
			code = failure.Code
		}
		return nil, response.Header, &rulesOAuthHTTPError{status: response.StatusCode, code: code}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2*MaxDocumentBytes+1))
	if err != nil || len(raw) > 2*MaxDocumentBytes {
		return nil, nil, errors.New("sign-in service response could not be read completely")
	}
	return raw, response.Header, nil
}

func oauthSameOrigin(left, right string) bool {
	a, ea := url.Parse(left)
	b, eb := url.Parse(right)
	return ea == nil && eb == nil && sameRulesOrigin(a, b)
}

func discoverRulesOAuth(ctx context.Context, input RulesOAuthInput, client *http.Client) (rulesOAuthDiscovery, error) {
	var found rulesOAuthDiscovery
	var metadataURL, expectedIssuer string
	switch input.Provider {
	case "confluence":
		server, _, err := confluencePage(input.URL)
		if err != nil {
			return found, err
		}
		found.Server = server
		site, _ := url.Parse(server)
		if !strings.HasSuffix(site.Hostname(), ".atlassian.net") {
			return found, nil
		}
		raw, _, err := rulesOAuthRequest(ctx, client, http.MethodGet, "https://mcp.atlassian.com/.well-known/oauth-protected-resource/v2/mcp", "", "", nil)
		if err != nil {
			return found, err
		}
		var resource struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
		}
		if json.Unmarshal(raw, &resource) != nil || resource.Resource != confluenceMCPResource || len(resource.AuthorizationServers) != 1 {
			return found, errors.New("Atlassian returned invalid sign-in discovery information")
		}
		issuer, err := confluenceURL(resource.AuthorizationServers[0])
		if err != nil || issuer.Host != "auth.atlassian.com" || issuer.RawQuery != "" {
			return found, errors.New("Atlassian returned an unexpected authorization server")
		}
		expectedIssuer = issuer.String()
		metadataURL = issuer.Scheme + "://" + issuer.Host + "/.well-known/oauth-authorization-server" + strings.TrimRight(issuer.Path, "/")
		found.Resource = resource.Resource
		found.Scope = "read:me read:account offline_access read:confluence:agent-interface"
	case "github", "gitlab":
		c := Connection{Name: "OAuth", Provider: input.Provider, ServerURL: input.ServerURL}
		if c.ServerURL == "" {
			u, err := rulesDownloadURL(input.URL)
			if err != nil {
				return found, err
			}
			c.ServerURL = u.Scheme + "://" + u.Host
		}
		if err := validateConnection(&c); err != nil {
			return found, err
		}
		if !rulesLinkMatchesConnection(input.URL, c) {
			return found, errors.New("the rules link must belong to the selected server")
		}
		found.Server = c.ServerURL
		expectedIssuer = c.ServerURL
		if input.Provider == "github" {
			if c.ServerURL != "https://github.com" {
				return found, nil
			}
			expectedIssuer += "/login/oauth"
			found.Resource = "https://api.githubcopilot.com/mcp/"
			found.Scope = "offline_access"
		} else {
			found.Resource = c.ServerURL + "/api/v4/mcp"
			found.Scope = "mcp"
		}
		issuer, _ := url.Parse(expectedIssuer)
		metadataURL = issuer.Scheme + "://" + issuer.Host + "/.well-known/oauth-authorization-server" + strings.TrimRight(issuer.Path, "/")
	default:
		return found, errors.New("choose GitHub, GitLab, or Confluence for OAuth")
	}
	raw, _, err := rulesOAuthRequest(ctx, client, http.MethodGet, metadataURL, "", "", nil)
	if err != nil {
		return found, err
	}
	if json.Unmarshal(raw, &found.Metadata) != nil || strings.TrimRight(found.Metadata.Issuer, "/") != strings.TrimRight(expectedIssuer, "/") {
		return found, errors.New("the authorization server did not match the selected provider")
	}
	found.Metadata.Issuer = strings.TrimRight(found.Metadata.Issuer, "/")
	meta := found.Metadata
	for _, endpoint := range []string{meta.AuthorizationEndpoint, meta.TokenEndpoint, meta.RegistrationEndpoint} {
		if endpoint == "" {
			continue
		}
		u, err := confluenceURL(endpoint)
		if err != nil || !oauthSameOrigin(endpoint, meta.Issuer) || u.RawQuery != "" {
			return found, errors.New("OAuth discovery contains an unexpected endpoint")
		}
	}
	if meta.AuthorizationEndpoint == "" || meta.TokenEndpoint == "" {
		return found, errors.New("OAuth discovery is missing its authorization or token endpoint")
	}
	pkce := false
	for _, method := range meta.CodeChallengeMethods {
		pkce = pkce || method == "S256"
	}
	found.Capabilities = RulesOAuthCapabilities{CIMD: meta.CIMD, DCR: meta.RegistrationEndpoint != ""}
	if !pkce {
		return found, nil
	}
	found.MetadataURL = strings.TrimSpace(input.ClientMetadataURL)
	if found.MetadataURL == "" {
		found.MetadataURL = strings.TrimSpace(os.Getenv("OBSTUDIO_OAUTH_CLIENT_METADATA_URL"))
	}
	switch {
	case meta.CIMD && found.MetadataURL != "":
		found.Capabilities.Registration = "cimd"
	case meta.RegistrationEndpoint != "":
		found.Capabilities.Registration = "dcr"
	case meta.CIMD:
		found.Capabilities.Registration = "cimd"
		found.Capabilities.NeedsClientMetadataURL = true
	}
	found.Capabilities.Available = found.Capabilities.Registration != "" && !found.Capabilities.NeedsClientMetadataURL
	if found.Capabilities.Available && input.Provider == "gitlab" {
		found.Capabilities.Available = false
		server, _ := url.Parse(found.Server)
		address := server.Scheme + "://" + server.Host + "/.well-known/oauth-protected-resource" + strings.TrimRight(server.Path, "/") + "/api/v4/mcp"
		raw, _, err := rulesOAuthRequest(ctx, client, http.MethodGet, address, "", "", nil)
		if err != nil {
			return found, err
		}
		var resource struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
		}
		if json.Unmarshal(raw, &resource) != nil || resource.Resource != found.Resource {
			return found, errors.New("GitLab returned invalid file-reader discovery information")
		}
		for _, issuer := range resource.AuthorizationServers {
			if strings.TrimRight(issuer, "/") == expectedIssuer {
				found.Capabilities.Available = true
			}
		}
		if !found.Capabilities.Available {
			return found, errors.New("GitLab's file reader did not confirm the selected authorization server")
		}
	}
	return found, nil
}

func (c RulesOAuthClient) validate(server, provider string) error {
	if c.ClientID == "" || c.Resource == "" || c.Issuer == "" || c.Registration != "cimd" && c.Registration != "dcr" {
		return errors.New("OAuth connection settings are incomplete; reconnect")
	}
	if _, err := confluenceURL(c.TokenEndpoint); err != nil || !oauthSameOrigin(c.TokenEndpoint, c.Issuer) {
		return errors.New("OAuth token endpoint does not match its issuer")
	}
	switch provider {
	case "confluence":
		issuer, err := confluenceURL(c.Issuer)
		if err != nil || issuer.Scheme != "https" || issuer.Host != "auth.atlassian.com" || issuer.RawQuery != "" || c.Resource != confluenceMCPResource {
			return errors.New("invalid Atlassian OAuth connection")
		}
	case "gitlab":
		if c.Issuer != server || c.Resource != server+"/api/v4/mcp" {
			return errors.New("invalid GitLab OAuth connection")
		}
	case "github":
		if server != "https://github.com" || c.Issuer != server+"/login/oauth" || c.Resource != "https://api.githubcopilot.com/mcp/" {
			return errors.New("invalid GitHub OAuth connection")
		}
	default:
		return errors.New("unsupported OAuth provider")
	}
	return nil
}
