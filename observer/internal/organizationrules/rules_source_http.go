package organizationrules

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

func rulesDownloadURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("use an HTTP or HTTPS link to the rules file, with credentials kept outside the URL")
	}
	for key := range u.Query() {
		switch strings.ToLower(key) {
		case "token", "access_token", "private_token", "password":
			return nil, errors.New("keep rules access credentials outside the URL; use OBSTUDIO_RULES_TOKEN")
		}
	}
	// Browser file links resolve to their download endpoints without requiring a separate branch field.
	if strings.EqualFold(u.Hostname(), "github.com") {
		parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
		if len(parts) >= 5 && parts[2] == "blob" {
			u.Host = "raw.githubusercontent.com"
			u.Path = "/" + strings.Join(append(parts[:2], parts[3:]...), "/")
			u.RawPath = ""
		}
	} else if strings.Contains(u.Path, "/-/blob/") {
		u.Path = strings.Replace(u.Path, "/-/blob/", "/-/raw/", 1)
		u.RawPath = ""
	}
	return u, nil
}

func (w *Workspace) resolveRemoteURL(ctx context.Context, cfg SourceConfig) (Document, error) {
	var connection *Connection
	var connectionClient *http.Client
	var token string
	if cfg.Connection != "" {
		store, err := w.Connections()
		if err != nil {
			return Document{}, setupFailure("needs_connection", err.Error())
		}
		selected, err := store.Get(cfg.Connection)
		if err != nil {
			return Document{}, err
		}
		token, err = store.credentialContext(ctx, selected)
		if err != nil {
			return Document{}, err
		}
		connection = &selected
		connectionClient = store.HTTPClient
	} else if cfg.Provider != "url" {
		var err error
		connection, err = environmentRulesConnection()
		if err != nil {
			return Document{}, setupFailure("invalid_source", err.Error())
		}
		token = os.Getenv("OBSTUDIO_RULES_TOKEN")
		if connection != nil && !rulesLinkMatchesConnection(cfg.URL, *connection) {
			connection, token = nil, ""
		}
		if connection == nil {
			location, err := rulesDownloadURL(cfg.URL)
			if err != nil {
				return Document{}, err
			}
			if location.Scheme != "https" && !localRulesHost(location.Hostname()) {
				token = ""
			}
		}
		if connection != nil {
			token, err = cleanRulesToken(token)
			if err != nil {
				return Document{}, setupFailure("needs_credential", "set a valid OBSTUDIO_RULES_TOKEN in Studio's environment")
			}
		}
	}
	if connection != nil {
		raw, source, err := downloadConnectedRulesWithClient(ctx, cfg.URL, *connection, token, connectionClient)
		if err != nil {
			return Document{}, err
		}
		return w.resolveRemoteFile(ctx, cfg, raw, source)
	}
	location, err := rulesDownloadURL(cfg.URL)
	if err != nil {
		return Document{}, err
	}
	raw, response, err := rulesHTTPGet(ctx, location.String(), "application/yaml, text/yaml, text/plain, application/json", "Authorization", token)
	if err != nil {
		return Document{}, err
	}
	source := RulesSource{Mode: "remote", Provider: cfg.Provider, URL: cfg.URL, Path: location.Path, ETag: response.Header.Get("ETag"), LastModified: response.Header.Get("Last-Modified"), FetchedAt: time.Now().UTC()}
	return w.resolveRemoteFile(ctx, cfg, raw, source)
}

// Rules are identified by content, independently of their URL or file name.
func (w *Workspace) resolveRemoteFile(ctx context.Context, cfg SourceConfig, raw []byte, origin RulesSource) (Document, error) {
	if inspected := Inspect(raw); len(inspected.Diagnostics) == 0 || looksLikeRulesFile(raw) {
		return w.activateSource(cfg, raw, origin)
	}
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return Document{}, setupFailure("invalid_document", "This file is not readable text. Use a text, Markdown, or HTML document.")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return Document{}, setupFailure("invalid_document", "The remote document is empty.")
	}
	location := origin.Path
	if cfg.URL != "" {
		if parsed, err := url.Parse(cfg.URL); err == nil {
			location = parsed.Path
		}
	}
	name := path.Base(strings.TrimSuffix(location, "/raw"))
	format := "text"
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown":
		format = "md"
	case ".html", ".htm":
		format = "html"
	}
	return w.convertRemoteDocument(ctx, cfg, SourceDocument{Name: name, Format: format, Content: string(raw)}, origin)
}

func looksLikeRulesFile(raw []byte) bool {
	if hasRulesAPIVersion(raw) {
		return true
	}
	text := strings.TrimSpace(string(raw))
	return strings.HasPrefix(text, "apiVersion: obstudio.rules/") || strings.HasPrefix(text, `{"apiVersion":"obstudio.rules/`)
}

func hasRulesAPIVersion(raw []byte) bool {
	var node yaml.Node
	if yaml.Unmarshal(raw, &node) == nil && len(node.Content) == 1 && node.Content[0].Kind == yaml.MappingNode {
		mapping := node.Content[0].Content
		for index := 0; index+1 < len(mapping); index += 2 {
			if mapping[index].Value == "apiVersion" && strings.HasPrefix(mapping[index+1].Value, "obstudio.rules/") {
				return true
			}
		}
	}
	return false
}
