package organizationrules

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type rulesMCP struct {
	endpoint, token, session, protocol string
	client                             *http.Client
	sequence                           int
}

type rulesMCPEnvelope struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type rulesMCPFileError struct {
	message  string
	notFound bool
}

func (e *rulesMCPFileError) Error() string { return e.message }

func (m *rulesMCP) request(ctx context.Context, method string, params any, notification bool) (json.RawMessage, error) {
	m.sequence++
	input := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if !notification {
		input["id"] = m.sequence
	}
	encoded, _ := json.Marshal(input)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, errors.New("invalid provider connection endpoint")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Authorization", "Bearer "+m.token)
	if m.session != "" {
		request.Header.Set("Mcp-Session-Id", m.session)
	}
	if m.protocol != "" {
		request.Header.Set("MCP-Protocol-Version", m.protocol)
	}
	response, err := rulesOAuthHTTP(m.client).Do(request)
	if err != nil {
		return nil, errors.New("cannot reach the provider's file reader")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("provider file reader returned HTTP %d; check access or reconnect", response.StatusCode)
	}
	if session := response.Header.Get("Mcp-Session-Id"); session != "" {
		m.session = session
	}
	if notification {
		return nil, nil
	}
	decode := func(data []byte) (json.RawMessage, bool, error) {
		var envelope rulesMCPEnvelope
		if json.Unmarshal(data, &envelope) != nil {
			return nil, false, nil
		}
		var id int
		if json.Unmarshal(envelope.ID, &id) != nil || id != m.sequence {
			return nil, false, nil
		}
		if len(envelope.Error) > 0 && string(envelope.Error) != "null" {
			var problem struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(envelope.Error, &problem)
			return nil, true, m.readError(problem.Message)
		}
		return envelope.Result, len(envelope.Result) > 0, nil
	}
	if strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(io.LimitReader(response.Body, 2*MaxDocumentBytes+1))
		scanner.Buffer(make([]byte, 4096), 2*MaxDocumentBytes)
		var data []string
		bytesRead := 0
		for scanner.Scan() {
			line := scanner.Text()
			bytesRead += len(line) + 1
			if bytesRead > 2*MaxDocumentBytes {
				return nil, errors.New("provider file response exceeds the supported size")
			}
			if line == "" {
				if result, matched, err := decode([]byte(strings.Join(data, "\n"))); matched {
					return result, err
				}
				data = nil
			} else if strings.HasPrefix(line, "data:") {
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		if scanner.Err() != nil {
			return nil, errors.New("provider sent an incomplete response")
		}
		if result, matched, err := decode([]byte(strings.Join(data, "\n"))); matched {
			return result, err
		}
	} else {
		raw, err := io.ReadAll(io.LimitReader(response.Body, 2*MaxDocumentBytes+1))
		if err != nil || len(raw) > 2*MaxDocumentBytes {
			return nil, errors.New("provider file response exceeds the supported size")
		}
		if result, matched, err := decode(raw); matched {
			return result, err
		}
	}
	return nil, errors.New("provider returned an incomplete file response")
}

func openRulesMCP(ctx context.Context, c RulesOAuthClient, token string, client *http.Client) (*rulesMCP, error) {
	m := &rulesMCP{endpoint: c.Resource, token: token, client: client}
	raw, err := m.request(ctx, "initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "Splunk Observability Studio", "version": "1"}}, false)
	if err != nil {
		return nil, err
	}
	var result struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(raw, &result) != nil || result.ProtocolVersion == "" {
		return nil, errors.New("provider did not confirm the file-reader protocol")
	}
	m.protocol = result.ProtocolVersion
	if _, err = m.request(ctx, "notifications/initialized", map[string]any{}, true); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *rulesMCP) tool(ctx context.Context, name string, arguments any) (json.RawMessage, error) {
	raw, err := m.request(ctx, "tools/call", map[string]any{"name": name, "arguments": arguments}, false)
	if err != nil {
		return nil, err
	}
	var result struct {
		IsError    bool            `json:"isError"`
		Structured json.RawMessage `json:"structuredContent"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil, m.readError("")
	}
	if result.IsError {
		for _, item := range result.Content {
			if item.Type == "text" {
				return nil, m.readError(item.Text)
			}
		}
		return nil, m.readError("")
	}
	if len(result.Structured) > 0 && string(result.Structured) != "null" {
		return result.Structured, nil
	}
	for _, item := range result.Content {
		if item.Type == "text" && json.Valid([]byte(item.Text)) {
			return json.RawMessage(item.Text), nil
		}
	}
	return nil, errors.New("provider did not return structured file content; use a token connection")
}

func (m *rulesMCP) readError(message string) error {
	if m.token != "" {
		message = strings.ReplaceAll(message, m.token, "[credential]")
	}
	message = strings.TrimSpace(message)
	if len(message) > 800 {
		message = string([]rune(message)[:min(200, len([]rune(message)))]) + "…"
	}
	if message == "" {
		return errors.New("provider could not read the selected file or page; check access")
	}
	return &rulesMCPFileError{message: "provider could not read the selected file or page: " + message, notFound: oauthHTTPNotFound.MatchString(message)}
}

type rulesMCPTool struct {
	Name        string `json:"name"`
	InputSchema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	} `json:"inputSchema"`
}

func (m *rulesMCP) findTool(ctx context.Context, names ...string) (rulesMCPTool, error) {
	cursor := ""
	for page := 0; page < 8; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := m.request(ctx, "tools/list", params, false)
		if err != nil {
			return rulesMCPTool{}, err
		}
		var result struct {
			Tools []rulesMCPTool `json:"tools"`
			Next  string         `json:"nextCursor"`
		}
		if json.Unmarshal(raw, &result) != nil {
			return rulesMCPTool{}, errors.New("provider returned an invalid list of file readers")
		}
		for _, tool := range result.Tools {
			for _, name := range names {
				if tool.Name == name {
					return tool, nil
				}
			}
		}
		if result.Next == "" {
			break
		}
		if result.Next == cursor {
			return rulesMCPTool{}, errors.New("provider repeated its file-reader cursor")
		}
		cursor = result.Next
	}
	return rulesMCPTool{}, errors.New("this server does not offer the required file-reading tool; use a token connection")
}

var oauthNextOffset = regexp.MustCompile(`\boffset["']?\s*(?::|=|to|of)?\s*([0-9]+)`)
var oauthNextByte = regexp.MustCompile(`\bline_byte_offset["']?\s*(?::|=|to|of)?\s*([0-9]+)`)
var oauthHTTPNotFound = regexp.MustCompile(`\b404\b`)

func readOAuthRepository(ctx context.Context, c Connection, token string, client *http.Client, link string) ([]byte, RulesSource, error) {
	location, err := rulesDownloadURL(link)
	if err != nil {
		return nil, RulesSource{}, err
	}
	if err := validateRulesDownloadURL(location); err != nil {
		return nil, RulesSource{}, err
	}
	if c.OAuth == nil {
		return nil, RulesSource{}, errors.New("OAuth settings are missing; reconnect")
	}
	if !rulesLinkMatchesConnection(link, c) {
		return nil, RulesSource{}, errors.New("rules URL does not belong to the selected connection")
	}
	inputs := []map[string]any{{"url": link, "limit": 2000}}
	if c.Provider == "github" {
		locations, err := connectedRulesURLs(ctx, link, c, token)
		if err != nil {
			return nil, RulesSource{}, err
		}
		inputs = nil
		for _, location := range locations {
			u, err := url.Parse(location)
			if err != nil {
				return nil, RulesSource{}, errors.New("provide a GitHub file link")
			}
			parts := strings.SplitN(strings.TrimPrefix(u.Path, "/repos/"), "/", 4)
			if len(parts) != 4 || parts[2] != "contents" || parts[3] == "" {
				return nil, RulesSource{}, errors.New("provide a GitHub file link")
			}
			args := map[string]any{"owner": parts[0], "repo": parts[1], "path": parts[3]}
			if ref := u.Query().Get("ref"); ref != "" {
				args["ref"] = ref
			}
			inputs = append(inputs, args)
		}
	}
	m, err := openRulesMCP(ctx, *c.OAuth, token, client)
	if err != nil {
		return nil, RulesSource{}, err
	}
	name := "get_repository_file"
	if c.Provider == "github" {
		name = "get_file_contents"
	}
	if _, err = m.findTool(ctx, name); err != nil {
		return nil, RulesSource{}, err
	}
	var selected []byte
	for _, args := range inputs {
		raw, err := readOAuthRepositoryContent(ctx, m, name, args)
		if err != nil {
			var fileError *rulesMCPFileError
			if c.Provider == "github" && errors.As(err, &fileError) && fileError.notFound {
				continue
			}
			return nil, RulesSource{}, err
		}
		if selected != nil {
			return nil, RulesSource{}, errors.New("this browser link matches more than one repository ref; use a file API link with an explicit ref query")
		}
		selected = raw
	}
	if selected == nil {
		return nil, RulesSource{}, &rulesHTTPError{Status: http.StatusNotFound}
	}
	return selected, RulesSource{Mode: "remote", Provider: c.Provider, URL: link, Path: link, FetchedAt: time.Now().UTC()}, nil
}

func readOAuthRepositoryContent(ctx context.Context, m *rulesMCP, name string, args map[string]any) ([]byte, error) {
	var body bytes.Buffer
	offset, byteOffset := 0, 0
	size := 0
	for page := 0; page < 64; page++ {
		if name == "get_repository_file" {
			args["offset"] = offset
			args["line_byte_offset"] = byteOffset
		}
		raw, err := m.tool(ctx, name, args)
		if err != nil {
			return nil, err
		}
		var file struct {
			Content     string `json:"content"`
			Encoding    string `json:"encoding"`
			Instruction string `json:"system_instruction"`
			Size        int    `json:"size"`
			Metadata    struct {
				Truncated bool `json:"truncated"`
				Size      int  `json:"size_bytes"`
			} `json:"metadata"`
		}
		if json.Unmarshal(raw, &file) != nil {
			return nil, errors.New("provider did not return a rules file")
		}
		content := []byte(file.Content)
		if file.Encoding == "base64" {
			content, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
			if err != nil {
				return nil, errors.New("provider returned invalid file encoding")
			}
		}
		if len(content) == 0 || body.Len()+len(content) > MaxDocumentBytes || !utf8.Valid(content) {
			return nil, errors.New("provider returned an empty, invalid, or oversized file")
		}
		_, _ = body.Write(content)
		if file.Metadata.Size > 0 {
			size = file.Metadata.Size
		} else if file.Size > 0 {
			size = file.Size
		}
		if !file.Metadata.Truncated {
			if size > 0 && body.Len() != size {
				return nil, errors.New("provider returned only part of the rules file")
			}
			return body.Bytes(), nil
		}
		if name == "get_file_contents" {
			return nil, errors.New("provider returned a partial GitHub rules file; use a token connection")
		}
		next := oauthNextOffset.FindStringSubmatch(file.Instruction)
		if len(next) != 2 {
			return nil, errors.New("provider truncated the file without a continuation offset")
		}
		nextOffset, _ := strconv.Atoi(next[1])
		nextByte := 0
		if match := oauthNextByte.FindStringSubmatch(file.Instruction); len(match) == 2 {
			nextByte, _ = strconv.Atoi(match[1])
		}
		if nextOffset < offset || nextOffset == offset && nextByte <= byteOffset {
			return nil, errors.New("provider did not advance through the rules file")
		}
		offset, byteOffset = nextOffset, nextByte
	}
	return nil, errors.New("provider file pagination did not finish")
}

func readOAuthConfluence(ctx context.Context, c DocumentConnection, token string, client *http.Client, link string) (SourceDocument, error) {
	if c.OAuth == nil {
		return SourceDocument{}, errors.New("OAuth settings are missing; reconnect")
	}
	server, id, err := confluencePage(link)
	if err != nil || server != c.ServerURL {
		return SourceDocument{}, errors.New("page URL does not belong to the selected Confluence connection")
	}
	m, err := openRulesMCP(ctx, *c.OAuth, token, client)
	if err != nil {
		return SourceDocument{}, err
	}
	tool, err := m.findTool(ctx, "getConfluenceContent", "getConfluencePage")
	if err != nil {
		return SourceDocument{}, err
	}
	site, _ := url.Parse(server)
	cloudID := c.CloudID
	if cloudID == "" {
		cloudID = site.Scheme + "://" + site.Host
	}
	args := map[string]any{"cloudId": cloudID, "pageId": id, "contentFormat": "adf"}
	if tool.Name == "getConfluenceContent" {
		args = map[string]any{"cloudId": cloudID, "content_id": id, "content_format": "adf", "detail": "full"}
		// Use the advertised contract when a provider version changes field spelling.
		if _, ok := tool.InputSchema.Properties["contentId"]; ok {
			delete(args, "content_id")
			args["contentId"] = id
		}
	}
	formatKey, requestedFormat := "contentFormat", "adf"
	if tool.Name == "getConfluenceContent" {
		formatKey = "content_format"
	}
	if _, ok := tool.InputSchema.Properties["contentFormat"]; ok && tool.Name == "getConfluenceContent" {
		delete(args, formatKey)
		formatKey = "contentFormat"
	}
	var supported struct {
		Enum []string `json:"enum"`
	}
	_ = json.Unmarshal(tool.InputSchema.Properties[formatKey], &supported)
	if len(supported.Enum) > 0 {
		adf, html := false, false
		for _, value := range supported.Enum {
			adf = adf || value == "adf"
			html = html || value == "html"
		}
		if !adf {
			if !html {
				return SourceDocument{}, errors.New("provider cannot return the full document structure; use a token connection")
			}
			requestedFormat = "html"
		}
	}
	args[formatKey] = requestedFormat
	raw, err := m.tool(ctx, tool.Name, args)
	if err != nil {
		return SourceDocument{}, err
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) == nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		raw = envelope.Data
	}
	var page struct {
		ID      string          `json:"id"`
		Title   string          `json:"title"`
		Body    json.RawMessage `json:"body"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
		Detail   string `json:"detail"`
		Metadata struct {
			Version struct {
				Number int `json:"number"`
			} `json:"version"`
		} `json:"metadata"`
	}
	if json.Unmarshal(raw, &page) != nil || page.ID != "" && page.ID != id || page.Detail == "summary" {
		return SourceDocument{}, errors.New("provider returned a different Confluence page")
	}
	if page.Version.Number == 0 {
		page.Version.Number = page.Metadata.Version.Number
	}
	var body any
	if json.Unmarshal(page.Body, &body) != nil {
		return SourceDocument{}, errors.New("provider did not return a complete Confluence page body")
	}
	format := requestedFormat
	content := ""
	if text, ok := body.(string); ok {
		content = text
	} else if object, ok := body.(map[string]any); ok {
		if object["type"] == "doc" {
			data, _ := json.Marshal(object)
			content = string(data)
		} else if value, ok := object["value"].(string); ok {
			content = value
			if object["format"] == "html" || object["representation"] == "storage" {
				format = "html"
			}
		} else if value, ok := object["value"].(map[string]any); ok && value["type"] == "doc" {
			data, _ := json.Marshal(value)
			content = string(data)
		} else {
			for _, kind := range []string{"atlas_doc_format", "adf", "storage"} {
				if repr, ok := object[kind].(map[string]any); ok {
					if value, ok := repr["value"].(string); ok {
						content = value
						if kind == "storage" {
							format = "html"
						}
						break
					}
				}
			}
		}
	}
	if strings.TrimSpace(content) == "" || len(content) > MaxDocumentBytes {
		return SourceDocument{}, errors.New("provider returned an empty or oversized Confluence page")
	}
	if format == "adf" {
		var doc map[string]any
		if json.Unmarshal([]byte(content), &doc) != nil || doc["type"] != "doc" {
			return SourceDocument{}, errors.New("provider did not return the requested Confluence document structure")
		}
	}
	title := page.Title
	if title == "" {
		title = "Confluence page " + id
	}
	return SourceDocument{Name: title, URL: link, Version: page.Version.Number, Format: format, Content: content, Issues: confluenceContentIssues(content, format)}, nil
}
