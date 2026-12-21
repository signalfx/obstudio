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

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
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
		if connection == nil || !rulesLinkMatchesConnection(cfg.URL, *connection) {
			connection, token = nil, ""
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
	raw, response, err := rulesHTTPGet(ctx, location.String(), "application/yaml, text/yaml, text/plain, application/json, text/markdown, text/html", "Authorization", token)
	if err != nil {
		return Document{}, err
	}
	source := RulesSource{Mode: "remote", Provider: cfg.Provider, URL: cfg.URL, Path: location.Path, ETag: response.Header.Get("ETag"), LastModified: response.Header.Get("Last-Modified"), FetchedAt: time.Now().UTC()}
	return w.resolveRemoteFile(ctx, cfg, raw, source.withHTTPResponse(response))
}

// Rules are identified by content, independently of their URL or file name.
func (w *Workspace) resolveRemoteFile(ctx context.Context, cfg SourceConfig, raw []byte, origin RulesSource) (Document, error) {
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
	if ext := strings.ToLower(path.Ext(origin.downloadPath)); ext == ".md" || ext == ".markdown" || ext == ".html" || ext == ".htm" {
		location = origin.downloadPath
	}
	name := path.Base(strings.TrimSuffix(location, "/raw"))
	format := "text"
	switch strings.ToLower(path.Ext(name)) {
	case ".md", ".markdown":
		format = "md"
	case ".html", ".htm":
		format = "html"
	}
	switch origin.mediaType {
	case "text/html", "application/xhtml+xml":
		format = "html"
	case "text/markdown":
		format = "md"
	}
	source := SourceDocument{Name: name, Format: format, Content: string(raw)}
	parsed, parseErr := decodeRulesDocument(raw)
	if rulesNodeHasAPIVersion(&parsed) {
		return w.activateInspectedSource(ctx, cfg, inspectDecodedRules(raw, &parsed, parseErr), origin)
	}
	if parseErr != nil && (rulesFileFormat(name, origin.mediaType) ||
		bytes.Contains(raw, []byte("obstudio.rules/")) && !hasRemoteDocumentStructure(raw)) {
		return Document{}, setupFailure("invalid_rules", "Remote rules could not be loaded. "+parseErr.Error())
	}
	return w.convertRemoteDocument(ctx, cfg, source, origin)
}

// Use the declared format for syntax errors only. A successful parse is
// classified by its contents regardless of the filename or media type.
func rulesFileFormat(name, mediaType string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".yaml", ".yml", ".json":
		return true
	}
	switch mediaType {
	case "application/yaml", "application/x-yaml", "text/yaml", "text/x-yaml", "application/json":
		return true
	}
	return false
}

func hasRemoteDocumentStructure(raw []byte) bool {
	doc := goldmark.New(goldmark.WithExtensions(extension.Table)).Parser().Parse(text.NewReader(raw))
	hasMarkup := false
	for block := doc.FirstChild(); block != nil; block = block.NextSibling() {
		switch block.(type) {
		case *ast.FencedCodeBlock, *ast.HTMLBlock, *ast.Blockquote, *gast.Table:
			hasMarkup = true
		case *ast.Paragraph:
			for i := 0; i < block.Lines().Len(); i++ {
				line := block.Lines().At(i)
				key, _, mapping := bytes.Cut(line.Value(raw), []byte(":"))
				// A bare declaration can put its value on a later YAML line.
				if mapping && bytes.Equal(bytes.Trim(bytes.TrimSpace(key), "\"'"), []byte("apiVersion")) {
					return false
				}
			}
			for inline := block.FirstChild(); inline != nil; inline = inline.NextSibling() {
				if inline.Kind() == ast.KindCodeSpan {
					hasMarkup = true
				}
			}
		}
	}
	return hasMarkup
}

func rulesNodeHasAPIVersion(node *yaml.Node) bool {
	if len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return false
	}
	mapping := node.Content[0].Content
	for index := 0; index+1 < len(mapping); index += 2 {
		key, value := mapping[index], mapping[index+1]
		if key.Kind == yaml.ScalarNode && key.Value == "apiVersion" {
			if value.Kind == yaml.AliasNode && value.Alias != nil {
				value = value.Alias
			}
			if value.Kind == yaml.ScalarNode && strings.HasPrefix(value.Value, "obstudio.rules/") {
				return true
			}
		}
	}
	return false
}
