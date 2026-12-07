package organizationrules

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func confluenceOAuthTestClient(t *testing.T, tool string, body any, htmlOnly ...bool) *http.Client {
	t.Helper()
	return &http.Client{Transport: confluenceRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != confluenceMCPResource || r.Header.Get("Authorization") != "Bearer test-access" {
			t.Fatal("OAuth credential sent to unexpected destination", r.URL)
		}
		var rpc struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		var result any
		switch rpc.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-11-25"}
		case "notifications/initialized":
			return &http.Response{StatusCode: 202, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		case "tools/list":
			reader := map[string]any{"name": tool}
			if len(htmlOnly) > 0 && htmlOnly[0] {
				reader["inputSchema"] = map[string]any{"properties": map[string]any{"content_format": map[string]any{"enum": []string{"html", "markdown"}}}}
			}
			result = map[string]any{"tools": []any{reader}}
		case "tools/call":
			if rpc.Params["name"] != tool {
				t.Fatal("called another tool", rpc.Params)
			}
			args := rpc.Params["arguments"].(map[string]any)
			if args["cloudId"] != "https://org.atlassian.net" {
				t.Fatal("wrong site", args)
			}
			if tool == "getConfluenceContent" {
				format := "adf"
				if len(htmlOnly) > 0 && htmlOnly[0] {
					format = "html"
				}
				if args["detail"] != "full" || args["content_id"] != "123" || args["content_format"] != format {
					t.Fatal("read would return a summary or another page", args)
				}
			} else if args["pageId"] != "123" || args["contentFormat"] != "adf" {
				t.Fatal(args)
			}
			page := map[string]any{"id": "123", "title": "Telemetry", "version": map[string]int{"number": 7}, "body": body}
			var output any = page
			if tool == "getConfluenceContent" {
				delete(page, "version")
				page["detail"] = "full"
				page["metadata"] = map[string]any{"version": map[string]int{"number": 7}}
				output = map[string]any{"data": page}
			}
			result = map[string]any{"structuredContent": output}
		default:
			t.Fatal("unexpected method", rpc.Method)
		}
		encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
		// Exercise SSE framing and request ID matching as well as JSON payloads.
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("event: message\ndata: " + string(encoded) + "\n\n"))}, nil
	})}
}

func TestOAuthMCPReadsResponseBeforeSSEConnectionCloses(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\",\"params\":{}}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"complete\":true}}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m := &rulesMCP{endpoint: server.URL, token: "test-access"}
	result, err := m.request(ctx, "tools/list", map[string]any{}, false)
	if err != nil || string(result) != `{"complete":true}` || ctx.Err() != nil {
		t.Fatal(string(result), err, ctx.Err())
	}
}

func TestGitLabOAuthResetsByteOffsetWhenAdvancingLines(t *testing.T) {
	for _, includeSize := range []bool{false, true} {
		t.Run(fmt.Sprintf("size=%v", includeSize), func(t *testing.T) {
			lines := []string{"first requirement\n", "second requirement\n"}
			want := strings.Join(lines, "")
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var rpc struct {
					ID     int `json:"id"`
					Params struct {
						Arguments map[string]int `json:"arguments"`
					} `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
					t.Error(err)
					return
				}
				offset, byteOffset := rpc.Params.Arguments["offset"], rpc.Params.Arguments["line_byte_offset"]
				if offset < 0 || offset >= len(lines) || byteOffset < 0 || byteOffset >= len(lines[offset]) {
					t.Error("invalid continuation", rpc.Params.Arguments)
					w.WriteHeader(400)
					return
				}
				content := lines[offset][byteOffset:]
				file := map[string]any{"metadata": map[string]any{"truncated": calls < 2}}
				if includeSize {
					file["size"] = len(want)
				}
				if calls == 0 {
					content = content[:5]
					file["system_instruction"] = "Continue with offset=0 line_byte_offset=5"
				} else if calls == 1 {
					file["system_instruction"] = "Continue with offset=1"
				}
				file["content"] = content
				calls++
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{"structuredContent": file}})
			}))
			defer server.Close()
			reader := &rulesMCP{endpoint: server.URL, token: "test-access"}
			actual, err := readOAuthRepositoryContent(context.Background(), reader, "get_repository_file", map[string]any{})
			if err != nil || string(actual) != want || calls != 3 {
				t.Fatalf("file lost content across pages: %q, %v, calls=%d", actual, err, calls)
			}
		})
	}
}

func TestConfluenceOAuthRejectedClientClearsOnlyItsRegistration(t *testing.T) {
	for _, code := range []string{"invalid_client", "invalid_grant"} {
		t.Run(code, func(t *testing.T) {
			workspace := oauthTestWorkspace(t)
			repositories, _ := workspace.Connections()
			store, _ := workspace.Documents()
			client := RulesOAuthClient{Issuer: "https://auth.atlassian.com", TokenEndpoint: "https://auth.atlassian.com/oauth/token", ClientID: "public", Resource: confluenceMCPResource, Registration: "dcr"}
			connection := DocumentConnection{ID: strings.Repeat("a", 32), Name: "Confluence", Provider: "confluence-cloud", ServerURL: "https://org.atlassian.net/wiki", CredentialType: "oauth-mcp", OAuth: &client}
			if err := store.persist(connection, documentCredential{AccessToken: "expired", RefreshToken: "refresh", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(repositories.Root, "oauth-clients")
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
			cached := filepath.Join(directory, "registered.json")
			other := filepath.Join(directory, "other.json")
			raw, _ := json.Marshal(client)
			if err := os.WriteFile(cached, raw, 0600); err != nil {
				t.Fatal(err)
			}
			unrelated := client
			unrelated.ClientID = "unrelated"
			raw, _ = json.Marshal(unrelated)
			if err := os.WriteFile(other, raw, 0600); err != nil {
				t.Fatal(err)
			}
			before, _ := store.Secrets.Get(documentCredentialService, connection.ID)
			store.HTTPClient = &http.Client{Transport: confluenceRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != client.TokenEndpoint {
					t.Fatal("unexpected provider request", r.URL)
				}
				return &http.Response{StatusCode: 400, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"` + code + `","error_description":"response-canary"}`))}, nil
			})}
			_, err := store.Read(context.Background(), "https://org.atlassian.net/wiki/pages/123", connection.ID)
			if err == nil || strings.Contains(err.Error(), "response-canary") {
				t.Fatal("refresh did not return a safe failure", err)
			}
			_, statErr := os.Stat(cached)
			if code == "invalid_client" && !os.IsNotExist(statErr) || code != "invalid_client" && statErr != nil {
				t.Fatal("wrong registration invalidation", code, statErr)
			}
			if _, err := os.Stat(other); err != nil {
				t.Fatal("unrelated registration was removed", err)
			}
			after, _ := store.Secrets.Get(documentCredentialService, connection.ID)
			if after != before {
				t.Fatal("failed refresh changed saved credentials")
			}
		})
	}
}

func TestConfluenceOAuthRefreshPreservesRotatingToken(t *testing.T) {
	store := documentTestStore(t)
	adf := map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Redact credentials."}}}}}
	reader := confluenceOAuthTestClient(t, "getConfluenceContent", map[string]any{"format": "adf", "value": adf})
	refreshes := 0
	store.HTTPClient = &http.Client{Transport: confluenceRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == "https://auth.atlassian.com/oauth/token" {
			refreshes++
			_ = r.ParseForm()
			if r.Form.Get("refresh_token") != "previous-refresh" || r.Form.Get("grant_type") != "refresh_token" {
				t.Fatal("wrong refresh request")
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"access_token":"test-access","refresh_token":"next-refresh","token_type":"Bearer","expires_in":3600}`))}, nil
		}
		return reader.Transport.RoundTrip(r)
	})}
	c := DocumentConnection{ID: strings.Repeat("a", 32), Name: "Confluence", Provider: "confluence-cloud", ServerURL: "https://org.atlassian.net/wiki", CredentialType: "oauth-mcp", OAuth: &RulesOAuthClient{Issuer: "https://auth.atlassian.com", TokenEndpoint: "https://auth.atlassian.com/oauth/token", ClientID: "public", Resource: confluenceMCPResource, Registration: "dcr"}}
	if err := store.persist(c, documentCredential{AccessToken: "expired", RefreshToken: "previous-refresh", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := store.Read(context.Background(), "https://org.atlassian.net/wiki/pages/123", c.ID); err != nil {
			t.Fatal(err)
		}
	}
	if refreshes != 1 {
		t.Fatal("fresh token was not reused", refreshes)
	}
	secret, _ := store.Secrets.Get(documentCredentialService, c.ID)
	if !strings.Contains(secret, "next-refresh") {
		t.Fatal("rotating token lost")
	}
}

func TestOAuthConfluenceReadsFullStructuredDocument(t *testing.T) {
	adf := map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Never log credentials."}}}}}
	encoded, _ := json.Marshal(adf)
	connection := DocumentConnection{Provider: "confluence-cloud", ServerURL: "https://org.atlassian.net/wiki", OAuth: &RulesOAuthClient{Resource: confluenceMCPResource}}
	for _, tt := range []struct {
		name, tool string
		body       any
	}{
		{"v2-body", "getConfluenceContent", map[string]any{"format": "adf", "value": adf}},
		{"v2-string", "getConfluenceContent", map[string]any{"format": "adf", "value": string(encoded)}},
		{"v1-body", "getConfluencePage", adf},
		{"rest-wrapper", "getConfluencePage", map[string]any{"atlas_doc_format": map[string]any{"value": string(encoded)}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, err := readOAuthConfluence(context.Background(), connection, "test-access", confluenceOAuthTestClient(t, tt.tool, tt.body), "https://org.atlassian.net/wiki/spaces/S/pages/123/Page")
			if err != nil || source.Format != "adf" || source.Version != 7 || !strings.Contains(source.Content, "Never log credentials.") {
				t.Fatal(source, err)
			}
		})
	}
	if _, err := readOAuthConfluence(context.Background(), connection, "test-access", confluenceOAuthTestClient(t, "getConfluenceContent", "summary only"), "https://org.atlassian.net/wiki/spaces/S/pages/123/Page"); err == nil {
		t.Fatal("summary accepted as full document")
	}
	source, err := readOAuthConfluence(context.Background(), connection, "test-access", confluenceOAuthTestClient(t, "getConfluenceContent", map[string]any{"format": "html", "value": `<p>Use JSON logs.</p><div data-type="media" data-media-type="file"></div><div data-type="extension" data-extension-key="include"></div>`}, true), "https://org.atlassian.net/wiki/spaces/S/pages/123/Page")
	if err != nil || source.Format != "html" || len(source.Issues) != 2 {
		t.Fatal("embedded content disappeared", source, err)
	}
}

func TestGitHubOAuthFileLinkForms(t *testing.T) {
	for _, tc := range []struct{ name, link, ref, problem string }{
		{"browser", "https://github.com/org/policy/blob/main/folder/rules.yaml", "main", ""},
		{"raw", "https://raw.githubusercontent.com/org/policy/main/folder/rules.yaml", "main", ""},
		{"api", "https://api.github.com/repos/org/policy/contents/folder/rules.yaml?ref=release%2Fnext", "release/next", ""},
		{"default-ref", "https://api.github.com/repos/org/policy/contents/folder/rules.yaml", "", ""},
		{"slash-ref", "https://github.com/org/policy/blob/release/next/folder/rules.yaml", "release/next", ""},
		{"encoded-ref", "https://github.com/org/policy/blob/release%2Fnext/folder/rules.yaml", "release/next", ""},
		{"explicit-ref", "https://github.com/org/policy/blob/release/next/folder/rules.yaml?ref=release%2Fnext", "release/next", ""},
		{"ambiguous", "https://github.com/org/policy/blob/release/next/folder/rules.yaml", "release/next", "more than one"},
		{"partial", "https://github.com/org/policy/blob/main/rules.yaml", "main", "partial"},
		{"unavailable", "https://github.com/org/policy/blob/main/rules.yaml", "main", "503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var rpc struct {
					ID     int            `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
					t.Error(err)
					return
				}
				var result any
				switch rpc.Method {
				case "initialize":
					result = map[string]any{"protocolVersion": "2025-11-25"}
				case "notifications/initialized":
					w.WriteHeader(202)
					return
				case "tools/list":
					result = map[string]any{"tools": []any{map[string]any{"name": "get_file_contents"}}}
				case "tools/call":
					args := rpc.Params["arguments"].(map[string]any)
					ref, _ := args["ref"].(string)
					if rpc.Params["name"] != "get_file_contents" || args["owner"] != "org" || args["repo"] != "policy" {
						t.Errorf("wrong repository requested: %v", rpc.Params)
					}
					if tc.problem == "503" {
						result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "provider returned HTTP 503"}}}
					} else if tc.problem == "partial" {
						result = map[string]any{"structuredContent": map[string]any{"content": sourceRulesA, "metadata": map[string]any{"truncated": true}, "system_instruction": "Continue with offset=1"}}
					} else if tc.problem != "more than one" && (args["path"] != "folder/rules.yaml" || ref != tc.ref) {
						result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "repository returned HTTP 404 Not Found"}}}
					} else {
						result = map[string]any{"structuredContent": map[string]any{"content": sourceRulesA}}
					}
				default:
					t.Errorf("unexpected method %s", rpc.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": result})
			}))
			defer server.Close()
			c := Connection{Provider: "github", ServerURL: "https://github.com", CredentialType: "oauth", OAuth: &RulesOAuthClient{Resource: server.URL}}
			raw, _, err := downloadConnectedRulesWithClient(context.Background(), tc.link, c, "test-access", nil)
			if tc.problem != "" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) || raw != nil {
					t.Fatal("invalid or ambiguous content was accepted", err)
				}
				return
			}
			if err != nil || string(raw) != sourceRulesA {
				t.Fatal("could not load the selected rules file", err)
			}
		})
	}
}

func TestNativeConfluenceCancelWhileWaitingForStore(t *testing.T) {
	store := documentTestStore(t)
	workspace := NewWorkspace(t.TempDir())
	workspace.DocumentConnections = store
	body := map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Never log credentials."}}}}}
	reader := confluenceOAuthTestClient(t, "getConfluenceContent", map[string]any{"format": "adf", "value": body})
	read := make(chan struct{})
	var once sync.Once
	client := &http.Client{Transport: confluenceRoundTrip(func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		response, err := reader.Transport.RoundTrip(r)
		var request struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(raw, &request)
		if request.Method == "tools/call" {
			once.Do(func() { close(read) })
		}
		return response, err
	})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pending := &rulesOAuthPending{input: RulesOAuthInput{Provider: "confluence", URL: "https://org.atlassian.net/wiki/pages/123"}, discovery: rulesOAuthDiscovery{Server: "https://org.atlassian.net/wiki"}, client: RulesOAuthClient{Issuer: "https://auth.atlassian.com", TokenEndpoint: "https://auth.atlassian.com/oauth/token", ClientID: "public", Resource: confluenceMCPResource, Registration: "dcr"}, token: rulesOAuthToken{AccessToken: "test-access", TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}, created: time.Now(), ctx: ctx, cancel: cancel, timer: time.NewTimer(time.Hour), server: &http.Server{}, workspace: workspace.Root}
	sessions := &RulesOAuthSignIns{Client: client, pending: map[string]*rulesOAuthPending{"native": pending}}
	defer sessions.Cancel("native")
	documentConnectionsMu.Lock()
	locked := true
	defer func() {
		if locked {
			documentConnectionsMu.Unlock()
		}
	}()
	finished := make(chan error, 1)
	go func() { _, err := sessions.Poll(context.Background(), "native", workspace); finished <- err }()
	select {
	case <-read:
	case <-time.After(2 * time.Second):
		t.Fatal("native page reader did not run")
	}
	time.Sleep(20 * time.Millisecond)
	cancelled := make(chan struct{})
	go func() { sessions.Cancel("native"); close(cancelled) }()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Error("native cancellation waited behind unrelated document store work")
	}
	documentConnectionsMu.Unlock()
	locked = false
	select {
	case err := <-finished:
		if err == nil {
			t.Error("cancelled native sign-in saved a connection")
		}
	case <-time.After(time.Second):
		t.Fatal("native poll did not finish")
	}
	connections, err := store.List()
	if err != nil || len(connections) != 0 {
		t.Fatal("cancelled native connection persisted", connections, err)
	}
}
