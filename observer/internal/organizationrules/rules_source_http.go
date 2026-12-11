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
	if inspected := Inspect(raw); len(inspected.Diagnostics) == 0 || looksLikeRulesFile(raw) {
		return w.activateSource(ctx, cfg, raw, origin)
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
	return w.convertRemoteDocument(ctx, cfg, SourceDocument{Name: name, Format: format, Content: string(raw)}, origin)
}

func looksLikeRulesFile(raw []byte) bool {
	var document yaml.Node
	if decodeRulesHeader(raw, &document) == nil {
		return rulesNodeHasAPIVersion(&document)
	}
	text := strings.TrimPrefix(string(raw), "\ufeff")
	firstNode := true
	remainingBytes := 16 * MaxBytes
	parsePrefix := func(input string) (yaml.Node, bool) {
		var node yaml.Node
		if len(input) > remainingBytes {
			remainingBytes = 0
			return node, false
		}
		remainingBytes -= len(input)
		err := decodeRulesHeader([]byte(input), &node)
		return node, err == nil
	}
	offset := 0
	for _, line := range strings.Split(text, "\n") {
		lineStart := offset
		offset += len(line) + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" || strings.HasPrefix(trimmed, "--- #") || strings.HasPrefix(trimmed, "%YAML ") || strings.HasPrefix(trimmed, "%TAG ") {
			continue
		}
		if firstNode && strings.HasPrefix(trimmed, "{") {
			return rulesFlowHasAPIVersion(text[lineStart+strings.Index(line, "{")+1:])
		}
		firstNode = false
		key, _, _ := strings.Cut(trimmed, ":")
		key = strings.Trim(strings.TrimSpace(strings.TrimPrefix(key, "?")), "\"'")
		if key != "apiVersion" && !strings.Contains(trimmed, "obstudio.rules/") {
			continue
		}
		if rulesVersionDeclaration(trimmed) && remainingBytes > 0 {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			// Check the key's YAML context; the original value is validated separately.
			prefix := text[:lineStart] + indent + "apiVersion: obstudio.rules/detection\n"
			if node, ok := parsePrefix(prefix); ok && rulesNodeHasAPIVersion(&node) {
				return true
			}
		}
		// Parse complete prefixes so quoted examples and root properties retain their context.
		for end := min(offset, len(text)); remainingBytes > 0; {
			if prefix, ok := parsePrefix(text[:end]); ok {
				if rulesNodeHasAPIVersion(&prefix) {
					return true
				}
				break
			}
			if end == len(text) {
				break
			}
			next := strings.IndexByte(text[end:], '\n')
			if next < 0 {
				end = len(text)
			} else {
				end += next + 1
			}
		}
		if remainingBytes == 0 {
			return false
		}
	}
	return false
}

// Parse complete root entries independently when a later value is malformed.
func rulesFlowHasAPIVersion(text string) bool {
	start, depth := 0, 0
	var quote byte
	comment := false
	for i := 0; i < len(text); i++ {
		char := text[i]
		if comment {
			comment = char != '\n'
			continue
		}
		if quote != 0 {
			if quote == '"' && char == '\\' {
				i++
			} else if char == quote {
				if quote == '\'' && i+1 < len(text) && text[i+1] == '\'' {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		switch char {
		case '\'', '"':
			if i == 0 || strings.ContainsRune(" \t\r\n,:{[", rune(text[i-1])) {
				quote = char
			}
		case '#':
			comment = i == 0 || strings.ContainsRune(" \t\r\n", rune(text[i-1]))
		case '{', '[':
			depth++
		case '}', ']':
			if depth > 0 {
				depth--
				continue
			}
			if char == '}' {
				return flowEntryHasRulesAPIVersion(text[start:i])
			}
		case ',':
			if depth == 0 {
				if flowEntryHasRulesAPIVersion(text[start:i]) {
					return true
				}
				start = i + 1
			}
		}
	}
	return flowEntryHasRulesAPIVersion(text[start:])
}

func hasRulesAPIVersion(raw []byte) bool {
	var node yaml.Node
	return decodeRulesHeader(raw, &node) == nil && rulesNodeHasAPIVersion(&node)
}

func decodeRulesHeader(raw []byte, node *yaml.Node) error {
	if normalized, err := rulesYAMLInput(raw); err == nil {
		raw = normalized
	}
	return yaml.Unmarshal(raw, node)
}

func rulesNodeHasAPIVersion(node *yaml.Node) bool {
	if len(node.Content) != 1 || node.Content[0].Kind != yaml.MappingNode {
		return false
	}
	mapping := node.Content[0].Content
	for index := 0; index+1 < len(mapping); index += 2 {
		var key, version string
		if mapping[index].Decode(&key) == nil && key == "apiVersion" &&
			mapping[index+1].Decode(&version) == nil && strings.HasPrefix(version, "obstudio.rules/") {
			return true
		}
	}
	return false
}

func rulesVersionDeclaration(line string) bool {
	key, value, ok := strings.Cut(line, ":")
	return ok && strings.Trim(strings.TrimSpace(key), "\"'") == "apiVersion" && strings.HasPrefix(strings.TrimLeft(strings.TrimSpace(value), "\"'"), "obstudio.rules/")
}

func flowEntryHasRulesAPIVersion(entry string) bool {
	for _, line := range strings.Split(entry, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if rulesVersionDeclaration(trimmed) {
			return true
		}
		break
	}
	return hasRulesAPIVersion([]byte("{" + entry + "\n}"))
}
