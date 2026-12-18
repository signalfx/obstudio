package organizationrules

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

type rulesHTTPError struct {
	Status int
	Code   string
}

func (e *rulesHTTPError) Error() string {
	switch e.Code {
	case "rate_limited":
		return "The server's request limit was reached. Wait before trying again."
	case "sso_required":
		return "Authorize this token for your organization's SSO, then try again."
	}
	switch e.Status {
	case 401:
		return "This file needs sign-in (HTTP 401). Connect or reconnect to continue."
	case 403:
		return "repository denied access (HTTP 403); check token permissions and organization access"
	case 404:
		return "File not found, or access is restricted (HTTP 404). Check the link or connect to check access."
	default:
		return fmt.Sprintf("rules download returned HTTP %d", e.Status)
	}
}

var rulesMetadataAddresses = map[netip.Addr]struct{}{
	netip.MustParseAddr("100.100.100.200"): {},
	netip.MustParseAddr("fd00:ec2::254"):   {},
	netip.MustParseAddr("fd20:ce::254"):    {},
}

func validateRulesDownloadURL(location *url.URL) error {
	if location.Scheme != "https" || location.Hostname() == "" || location.User != nil {
		return setupFailure("invalid_source", "Use an HTTPS rules link and keep credentials outside the URL.")
	}
	host := strings.TrimSuffix(strings.ToLower(location.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || host == "metadata.google.internal" {
		return blockedRulesDownloadAddress()
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return validateRulesDownloadAddress(addr)
	}
	return nil
}

func blockedRulesDownloadAddress() error {
	return setupFailure("invalid_source", "Rules downloads cannot use loopback, link-local, or cloud metadata addresses.")
}

func validateRulesDownloadAddress(addr netip.Addr) error {
	addr = addr.Unmap()
	if _, metadata := rulesMetadataAddresses[addr]; metadata || !addr.IsGlobalUnicast() || addr.Zone() != "" {
		return blockedRulesDownloadAddress()
	}
	return nil
}

func rulesDownloadAddresses(ctx context.Context, host string) ([]netip.Addr, error) {
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, addr := range addresses {
		if err := validateRulesDownloadAddress(addr); err != nil {
			return nil, err
		}
	}
	return addresses, nil
}

type rulesDownloadTransport struct {
	direct, configured *http.Transport
}

func newRulesDownloadTransport(configured *http.Transport) *rulesDownloadTransport {
	direct := configured.Clone()
	direct.Proxy = nil
	dial := direct.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	direct.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
		defer cancel()
		addresses, err := rulesDownloadAddresses(ctx, host)
		if err != nil {
			return nil, err
		}
		// Use the checked address for the socket, while retaining the URL host for TLS.
		deadline, _ := ctx.Deadline()
		for i, addr := range addresses {
			// Leave time to try a reachable address if an earlier one stalls.
			attempt, stop := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(addresses)-i))
			conn, dialErr := dial(attempt, network, net.JoinHostPort(addr.Unmap().String(), port))
			stop()
			if dialErr == nil {
				return conn, nil
			}
			err = dialErr
		}
		if err == nil {
			err = errors.New("rules host has no addresses")
		}
		return nil, err
	}
	return &rulesDownloadTransport{direct: direct, configured: configured}
}

func (t *rulesDownloadTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.configured.Proxy != nil {
		proxy, err := t.configured.Proxy(req)
		if err != nil {
			return nil, err
		}
		if proxy != nil {
			// A configured proxy may resolve private names itself. If local DNS
			// answers, apply the same address restrictions before handing off.
			_, err := rulesDownloadAddresses(req.Context(), req.URL.Hostname())
			if err != nil {
				var dnsErr *net.DNSError
				if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
					return nil, err
				}
			}
			return t.configured.RoundTrip(req)
		}
	}
	return t.direct.RoundTrip(req)
}

func rulesHTTPGet(ctx context.Context, location, accept, header, token string) ([]byte, *http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, nil, errors.New("invalid rules download address")
	}
	if err := validateRulesDownloadURL(request.URL); err != nil {
		return nil, nil, err
	}
	request.Header.Set("Accept", accept)
	request.Header.Set("Cache-Control", "no-cache")
	if token != "" {
		if header == "Authorization" {
			token = "Bearer " + token
		}
		request.Header.Set(header, token)
	}
	configured, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, nil, errors.New("rules downloads require an HTTP transport")
	}
	transport := newRulesDownloadTransport(configured)
	defer transport.direct.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: sourceTimeout, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return setupFailure("invalid_source", "Too many redirects while downloading rules.")
		}
		if err := validateRulesDownloadURL(next.URL); err != nil {
			return err
		}
		if !sameRulesOrigin(next.URL, via[0].URL) {
			next.Header.Del(header)
		}
		return nil
	}}
	response, err := client.Do(request)
	if err != nil {
		var failure *setupError
		if errors.As(err, &failure) {
			return nil, nil, failure
		}
		return nil, nil, errors.New("cannot download remote rules; check the server and network connection")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		code := ""
		if response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusForbidden && (response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "") {
			code = "rate_limited"
		}
		if response.StatusCode == http.StatusForbidden && strings.HasPrefix(response.Header.Get("X-GitHub-SSO"), "required") {
			code = "sso_required"
		}
		return nil, response, &rulesHTTPError{Status: response.StatusCode, Code: code}
	}
	if response.Request != nil && response.Request.URL != nil && strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/html") {
		finalPath := strings.TrimRight(response.Request.URL.Path, "/")
		if response.Request.URL.String() != request.URL.String() && (strings.HasSuffix(finalPath, "/users/sign_in") || strings.HasSuffix(finalPath, "/login")) {
			return nil, response, setupFailure("needs_connection", "This link opens a sign-in page. Connect to the repository before loading the file.")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, MaxDocumentBytes+1))
	if err != nil {
		return nil, response, errors.New("cannot read the complete rules file")
	}
	if len(raw) > MaxDocumentBytes {
		return nil, response, setupFailure("invalid_rules", "remote file exceeds the 1 MiB size limit")
	}
	return raw, response, nil
}

func downloadConnectedRules(ctx context.Context, rawURL string, c Connection, token string) ([]byte, RulesSource, error) {
	return downloadConnectedRulesWithClient(ctx, rawURL, c, token, nil)
}

func downloadConnectedRulesWithClient(ctx context.Context, rawURL string, c Connection, token string, client *http.Client) ([]byte, RulesSource, error) {
	if c.CredentialType == "oauth" {
		return readOAuthRepository(ctx, c, token, client, rawURL)
	}
	locations, err := connectedRulesURLs(ctx, rawURL, c, token)
	if err != nil {
		return nil, RulesSource{}, err
	}
	accept := "application/octet-stream"
	if c.Provider == "github" {
		accept = "application/vnd.github.raw+json"
	}
	var raw []byte
	var response *http.Response
	var location string
	for _, candidate := range locations {
		body, result, err := rulesHTTPGet(ctx, candidate, accept, connectionHeader(c), token)
		if err != nil {
			var status *rulesHTTPError
			if errors.As(err, &status) && status.Status == 404 {
				continue
			}
			return nil, RulesSource{}, err
		}
		if response != nil {
			return nil, RulesSource{}, errors.New("this browser link matches more than one repository ref; use a file API link with an explicit ref query")
		}
		raw, response, location = body, result, candidate
	}
	if response == nil {
		return nil, RulesSource{}, &rulesHTTPError{Status: 404}
	}
	u, _ := url.Parse(location)
	source := RulesSource{Mode: "remote", URL: rawURL, Path: u.Path, ETag: response.Header.Get("ETag"), LastModified: response.Header.Get("Last-Modified"), FetchedAt: time.Now().UTC()}
	if c.Provider == "gitlab" {
		source.RulesCommit = response.Header.Get("X-Gitlab-Commit-Id")
	}
	source = source.withHTTPResponse(response)
	return raw, source, nil
}

// Browser links and provider file API links share the same one-link setup.
func connectedRulesURL(_ context.Context, raw string, c Connection, _ string) (string, error) {
	location, _, err := connectedRulesLocation(raw, c)
	return location, err
}

func connectedRulesLocation(raw string, c Connection) (string, string, error) {
	if _, err := rulesDownloadURL(raw); err != nil {
		return "", "", err
	}
	u, _ := url.Parse(raw)
	server, _ := url.Parse(c.ServerURL)
	api, _ := url.Parse(connectionAPI(c))
	if sameRulesOrigin(u, api) && strings.HasPrefix(u.Path, api.Path+"/") {
		rest := strings.TrimPrefix(u.Path, api.Path)
		if (c.Provider == "github" && strings.HasPrefix(rest, "/repos/") && strings.Contains(rest, "/contents/")) ||
			(c.Provider == "gitlab" && strings.HasPrefix(rest, "/projects/") && strings.Contains(rest, "/repository/files/") && strings.HasSuffix(rest, "/raw")) {
			return u.String(), "", nil
		}
	}
	path := u.EscapedPath()
	if c.Provider == "github" && c.ServerURL == "https://github.com" && u.Host == "raw.githubusercontent.com" && u.Scheme == "https" {
		parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
		if len(parts) != 3 {
			return "", "", errors.New("provide a GitHub file link")
		}
		path = "/" + parts[0] + "/" + parts[1] + "/blob/" + parts[2]
	} else {
		if !sameRulesOrigin(u, server) || (server.Path != "" && !strings.HasPrefix(u.Path, server.Path+"/")) {
			return "", "", setupFailure("needs_connection", "the rules link belongs to another server; select its connection")
		}
		path = strings.TrimPrefix(path, server.EscapedPath())
	}
	var project, tail string
	if c.Provider == "github" {
		parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 4)
		if len(parts) != 4 || (parts[2] != "blob" && parts[2] != "raw") {
			return "", "", errors.New("provide a GitHub file link or Contents API link")
		}
		project = parts[0] + "/" + parts[1]
		tail = parts[3]
	} else {
		var ok bool
		project, tail, ok = strings.Cut(strings.TrimPrefix(path, "/"), "/-/blob/")
		if !ok {
			project, tail, ok = strings.Cut(strings.TrimPrefix(path, "/"), "/-/raw/")
		}
		if !ok || project == "" {
			return "", "", errors.New("provide a GitLab file link or raw Repository Files API link")
		}
	}
	ref, file, ok := strings.Cut(tail, "/")
	if !ok || ref == "" || file == "" {
		return "", "", errors.New("the rules link must identify a file")
	}
	ref, _ = url.PathUnescape(ref)
	file, _ = url.PathUnescape(file)
	project, _ = url.PathUnescape(project)
	// Explicit ref query parameters preserve refs containing slashes in API links.
	if selected := u.Query().Get("ref"); selected != "" {
		ref = selected
		decoded, _ := url.PathUnescape(tail)
		if !strings.HasPrefix(decoded, selected+"/") {
			return "", "", errors.New("the ref query must match the ref in the browser file link")
		}
		file = strings.TrimPrefix(decoded, selected+"/")
	}
	if c.Provider == "github" {
		return connectionAPI(c) + "/repos/" + project + "/contents/" + escapeRulesPath(file) + "?ref=" + url.QueryEscape(ref), tail, nil
	}
	return connectionAPI(c) + "/projects/" + url.PathEscape(project) + "/repository/files/" + url.PathEscape(file) + "/raw?ref=" + url.QueryEscape(ref), tail, nil
}

func connectedRulesURLs(ctx context.Context, raw string, c Connection, token string) ([]string, error) {
	first, tail, err := connectedRulesLocation(raw, c)
	if err != nil {
		return nil, err
	}
	locations := []string{first}
	u, _ := url.Parse(raw)
	if tail == "" || u.Query().Get("ref") != "" {
		return locations, nil
	}
	parts := strings.Split(tail, "/")
	if len(parts) > 8 {
		return nil, errors.New("use a provider file API link with an explicit ref for this deeply nested path")
	}
	if len(parts) < 3 || strings.Contains(strings.ToLower(parts[0]), "%2f") {
		return locations, nil
	}
	for i := 2; i < len(parts); i++ {
		ref, _ := url.PathUnescape(strings.Join(parts[:i], "/"))
		query := u.Query()
		query.Set("ref", ref)
		u.RawQuery = query.Encode()
		candidate, err := connectedRulesURL(ctx, u.String(), c, token)
		if err != nil {
			return nil, err
		}
		locations = append(locations, candidate)
	}
	return locations, nil
}

func escapeRulesPath(path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// Environment configuration gives disposable CI jobs a connection without an
// OS credential store. Stored connection selection always takes precedence.
func environmentRulesConnection() (*Connection, error) {
	provider := os.Getenv("OBSTUDIO_RULES_PROVIDER")
	server := os.Getenv("OBSTUDIO_RULES_SERVER_URL")
	if provider == "" && server == "" {
		return nil, nil
	}
	c := Connection{Name: "CI rules", Provider: provider, ServerURL: server, CredentialType: os.Getenv("OBSTUDIO_RULES_TOKEN_TYPE"), TokenEnv: "OBSTUDIO_RULES_TOKEN"}
	if err := validateConnection(&c); err != nil {
		return nil, err
	}
	return &c, nil
}

func rulesLinkMatchesConnection(raw string, c Connection) bool {
	link, err := url.Parse(raw)
	if err != nil {
		return false
	}
	server, _ := url.Parse(c.ServerURL)
	api, _ := url.Parse(connectionAPI(c))
	return sameRulesOrigin(link, server) || sameRulesOrigin(link, api) ||
		(c.Provider == "github" && c.ServerURL == "https://github.com" && link.Scheme == "https" && link.Host == "raw.githubusercontent.com")
}

func (source RulesSource) withHTTPResponse(response *http.Response) RulesSource {
	source.mediaType, _, _ = mime.ParseMediaType(response.Header.Get("Content-Type"))
	if response.Request != nil && response.Request.URL != nil {
		source.downloadPath = response.Request.URL.Path
	}
	return source
}
