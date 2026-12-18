package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func TestConfluenceLoadRepairsMissingConnectionsAndCredentials(t *testing.T) {
	for _, missing := range []string{"metadata", "credential"} {
		t.Run(missing, func(t *testing.T) {
			workspace := NewWorkspace(t.TempDir())
			store := documentTestStore(t)
			workspace.DocumentConnections = store
			id := strings.Repeat("c", 32)
			connection := DocumentConnection{ID: id, Name: "Confluence", Provider: "confluence-datacenter", ServerURL: "https://docs.example.test"}
			if err := store.persist(connection, documentCredential{AccessToken: "token"}); err != nil {
				t.Fatal(err)
			}
			cfg := SourceConfig{Mode: "remote", Provider: "confluence", URL: "https://docs.example.test/pages/123", Connection: id}
			if err := workspace.SetSource(cfg); err != nil {
				t.Fatal(err)
			}
			want := "needs_credential"
			if missing == "metadata" {
				want = "needs_connection"
				if err := os.Remove(filepath.Join(store.Root, id+".json")); err != nil {
					t.Fatal(err)
				}
			} else if err := store.Secrets.Delete(documentCredentialService, id); err != nil {
				t.Fatal(err)
			}
			doc, err := workspace.Load(context.Background(), LoadRequest{Required: true}, "http://127.0.0.1:3000")
			if err == nil || doc.Setup.Status != want || !strings.Contains(doc.Setup.UIPath, "setup=connection") {
				t.Fatal("load did not direct the user to reconnect", doc.Setup, err)
			}
			stored, err := workspace.SourceConfig()
			if err != nil || stored != cfg {
				t.Fatal("connection repair changed the source", stored, err)
			}
		})
	}
}

func TestConfluenceLoadRepairsInvalidConnectionStore(t *testing.T) {
	workspace := NewWorkspace(t.TempDir())
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", "relative-connections")
	cfg := SourceConfig{Mode: "remote", Provider: "confluence", URL: "https://docs.example.test/pages/123", Connection: strings.Repeat("c", 32)}
	if err := workspace.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	doc, err := workspace.Load(context.Background(), LoadRequest{Required: true}, "http://127.0.0.1:3000")
	if err == nil || doc.Setup.Status != "needs_connection" || !strings.Contains(doc.Setup.UIPath, "setup=connection") {
		t.Fatal("invalid connection store did not offer setup", doc.Setup, err)
	}
	stored, err := workspace.SourceConfig()
	if err != nil || stored != cfg {
		t.Fatal("connection repair changed the source", stored, err)
	}
}

func TestConfluenceRulesYAMLLoadsWithoutAgent(t *testing.T) {
	adf, _ := json.Marshal(map[string]any{"type": "doc", "version": 1, "content": []any{map[string]any{"type": "codeBlock", "attrs": map[string]string{"language": "yaml"}, "content": []any{map[string]string{"type": "text", "text": sourceRulesA}}}}})
	for _, test := range []struct{ name, format, content string }{
		{"storage-code", "storage", `<ac:structured-macro ac:name="code"><ac:parameter ac:name="language">yaml</ac:parameter><ac:plain-text-body><![CDATA[` + sourceRulesA + `]]></ac:plain-text-body></ac:structured-macro>`},
		{"html-pre", "storage", "<pre>" + html.EscapeString(sourceRulesA) + "</pre>"},
		{"adf-code", "atlas_doc_format", string(adf)},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			content, version := test.content, 1
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				calls++
				_ = json.NewEncoder(rw).Encode(map[string]any{"id": "123", "title": "Organization rules", "version": map[string]int{"number": version}, "body": map[string]any{test.format: map[string]string{"value": content}}})
			}))
			defer server.Close()
			t.Setenv("OBSTUDIO_CONFLUENCE_SERVER_URL", server.URL)
			workspace := NewWorkspace(t.TempDir())
			local := strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie")
			if err := workspace.sourceWrite(ProjectPath, []byte(local)); err != nil {
				t.Fatal(err)
			}
			workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
				t.Fatal("rules YAML invoked the LLM")
				return Conversion{}, nil
			}
			cfg := SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123"}
			first, err := workspace.SelectSource(WithoutDocumentConversion(context.Background()), cfg, "")
			if err != nil || first.SourceError != "" || strings.TrimSpace(first.YAML) != strings.TrimSpace(sourceRulesA) || calls != 1 {
				t.Fatalf("direct load failed: %+v, calls=%d, err=%v", first, calls, err)
			}
			if first.RulesSource.DocumentVersion != 1 || first.RulesSource.DocumentHash == "" || first.RulesSource.ConversionVersion != 0 {
				t.Fatal("page metadata missing", first.RulesSource)
			}
			version = 2
			second, err := workspace.Load(WithoutDocumentConversion(context.Background()), LoadRequest{Required: true}, "")
			if err != nil || calls != 2 || second.RulesSource.DocumentVersion != 2 {
				t.Fatal("rules were not fetched once on the next run", calls, second, err)
			}
			content = strings.ReplaceAll(test.content, "scope: organization", "scope: service")
			failed, err := workspace.SelectSource(context.Background(), cfg, "")
			if err != nil || failed.Setup.Status != "invalid_rules" {
				t.Fatal("invalid YAML was converted or accepted", failed, err)
			}
			current, err := workspace.ReadStatus()
			if err != nil || current.Hash != second.Hash {
				t.Fatal("failed validation replaced active rules", current, err)
			}
			stored, err := workspace.Read()
			if err != nil || stored.YAML != local {
				t.Fatal("remote rules replaced the local file", stored, err)
			}
		})
	}
}

func TestDocumentRulesYAMLDoesNotDiscardOtherRequirements(t *testing.T) {
	block := "```yaml\n" + sourceRulesA + "\n```"
	for _, source := range []SourceDocument{
		{Format: "md", Content: "Also redact request bodies.\n\n" + block},
		{Format: "md", Content: block + "\n\nExcept for health routes, record request duration."},
		{Format: "md", Content: block + "\n\n" + block},
		{Format: "html", Content: "<pre>" + html.EscapeString(sourceRulesA) + "</pre><p>Never log request bodies.</p>"},
		{Format: "html", Content: "<pre>" + html.EscapeString(sourceRulesA) + "</pre><table><tr><td>Request duration</td><td>Record in seconds</td></tr></table>"},
		{Format: "html", Content: "<pre>" + html.EscapeString(sourceRulesA) + `</pre><a href="https://docs.example.test/required-attributes">Required attributes</a>`},
		{Format: "text", Content: sourceRulesA, Issues: []ConversionIssue{{Kind: "unreadable", Source: "linked requirement"}}},
		{Format: "html", Content: "<pre>" + html.EscapeString(sourceRulesA) + `</pre><img src="extra-requirements.png">`},
		{Format: "html", Content: "<pre>" + html.EscapeString(sourceRulesA) + `</pre><iframe src="/extra-requirements"></iframe>`},
		{Format: "adf", Content: `{"type":"doc","version":1,"content":[{"type":"codeBlock","content":[{"type":"text","text":` + mustJSON(sourceRulesA) + `}]},{"type":"mediaSingle","content":[{"type":"media","attrs":{"id":"requirements-image"}}]}]}`},
		{Format: "adf", Content: `{"type":"doc","version":1,"content":[{"type":"codeBlock","content":[{"type":"text","text":` + mustJSON(sourceRulesA) + `}]},{"type":"extension","attrs":{"extensionKey":"extra-requirements"}}]}`},
		{Format: "html", Content: "<p>apiVersion: obstudio.rules/v1alpha4</p><p>Record request durations in seconds.</p>"},
		{Format: "html", Content: "<h1>All services must set service.name</h1><p>" + html.EscapeString(sourceRulesA) + "</p>"},
		{Format: "html", Content: "<p># Keep credentials out of logs</p><p>" + html.EscapeString(sourceRulesA) + "</p>"},
		{Format: "adf", Content: `{"type":"doc","version":1,"content":[{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"All services must set service.name"}]},{"type":"paragraph","content":[{"type":"text","text":` + mustJSON(sourceRulesA) + `}]}]}`},
	} {
		if _, ok := documentRulesYAML(source); ok {
			t.Fatalf("document content was silently discarded: %+v", source)
		}
		workspace := NewWorkspace(t.TempDir())
		_, err := workspace.convertRemoteDocument(context.Background(), SourceConfig{}, source, RulesSource{Provider: "confluence"})
		if failureCode(err) != "needs_conversion" {
			t.Fatalf("document did not request conversion: %v", err)
		}
	}
}

func TestDocumentRulesYAMLKeepsIndentedLiteralFences(t *testing.T) {
	for _, fence := range []string{"```", "~~~"} {
		raw := strings.ReplaceAll(sourceRulesA, "text: Never log Authorization values.", "text: |-\n        Example:\n        "+fence)
		content := fence + "yaml\n" + strings.TrimSpace(raw) + "\n" + fence
		got, ok := documentRulesYAML(SourceDocument{Format: "md", Content: content})
		if !ok || strings.TrimSpace(got.YAML) != strings.TrimSpace(raw) {
			t.Fatal("indented YAML literal was treated as a closing fence", fence, ok, got.YAML)
		}
	}
}

func TestRemoteMarkdownFenceBoundariesPreserveRequirements(t *testing.T) {
	for _, fence := range []string{"```", "~~~"} {
		for _, test := range []struct {
			name, firstClose, finalClose string
			document                     bool
		}{
			{"single", fence, fence, false},
			{"single-long-close", fence + fence[:1], fence + fence[:1], false},
			{"two-examples", fence, fence, true},
			{"long-first-close", fence + fence[:1], fence, true},
			{"long-both-closes", fence + fence[:1], fence + fence[:1], true},
		} {
			t.Run(fence+"/"+test.name, func(t *testing.T) {
				content := fence + "yaml\n" + strings.TrimSpace(sourceRulesA) + "\n" + test.firstClose
				if test.document {
					content += "\n\nRequest logs must omit credentials.\n\n" + fence + "yaml\n" + strings.TrimSpace(sourceRulesA) + "\n" + test.finalClose
				}
				server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/markdown")
					_, _ = w.Write([]byte(content))
				}))
				defer server.Close()
				workspace := NewWorkspace(t.TempDir())
				conversions := 0
				converted := strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie")
				workspace.RemoteDocumentConverter = func(_ context.Context, _ string, source SourceDocument) (Conversion, error) {
					conversions++
					if !test.document || source.Content != content {
						t.Error("rules were reconverted or document text was lost", source)
					}
					return Conversion{Status: "needs_review", YAML: converted, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
				}
				doc, err := workspace.SelectSource(context.Background(), SourceConfig{Mode: "remote", URL: server.URL + "/policy.md", Agent: "codex"}, "")
				want, wantCalls := sourceRulesA, 0
				if test.document {
					want, wantCalls = converted, 1
				}
				if err != nil || doc.SourceError != "" || strings.TrimSpace(doc.YAML) != strings.TrimSpace(want) || conversions != wantCalls {
					t.Fatalf("wrong load/conversion path: calls=%d want=%d doc=%+v err=%v", conversions, wantCalls, doc, err)
				}
			})
		}
	}
}

func TestConfluenceRulesSourceConfigAllowsYAMLWithoutAgent(t *testing.T) {
	cfg := SourceConfig{Mode: "remote", Provider: "confluence", URL: "https://docs.example.test/wiki/pages/123"}
	if err := ValidateSourceConfig(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Model = "chosen-model"
	if err := ValidateSourceConfig(cfg); err == nil {
		t.Fatal("model accepted without an agent")
	}
	cfg.Agent = "codex"
	if err := ValidateSourceConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

func TestConfluenceSelectionKeepsPreviousSourceWhileConvertingAndOnCancel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "123", "title": "Policy", "version": map[string]int{"number": 1}, "body": map[string]any{"storage": map[string]string{"value": "<p>Never log credentials</p>"}}})
	}))
	defer server.Close()
	t.Setenv("OBSTUDIO_CONFLUENCE_SERVER_URL", server.URL)
	w := NewWorkspace(t.TempDir())
	if err := w.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
		t.Fatal(err)
	}
	if err := w.SetSource(SourceConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	w.RemoteDocumentConverter = func(ctx context.Context, _ string, _ SourceDocument) (Conversion, error) {
		close(started)
		<-ctx.Done()
		return Conversion{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = w.SelectSource(ctx, SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex"}, "")
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("conversion did not start")
	}
	if current, err := w.SourceConfig(); err != nil || current.Mode != "local" {
		t.Fatal("candidate replaced current source", current, err)
	}
	if current, err := w.ReadStatus(); err != nil || current.YAML != sourceRulesA {
		t.Fatal("previous rules unavailable during conversion", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("conversion did not stop")
	}
	if current, err := w.SourceConfig(); err != nil || current.Mode != "local" {
		t.Fatal(current, err)
	}
	if current, err := w.ReadStatus(); err != nil || current.YAML != sourceRulesA {
		t.Fatal("cancellation changed previous rules", err)
	}
}

func TestConfluenceRemoteFetchesEachRunAndReusesUnchangedConversion(t *testing.T) {
	calls, conversions, version := 0, 0, 1
	body := "Require duration metrics"
	denied := false
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls++
		if denied {
			rw.WriteHeader(503)
			return
		}
		if r.Header.Get("Authorization") != "Bearer ci-document-token" {
			t.Error("missing environment credential")
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"id": "123", "title": "Rules", "version": map[string]int{"number": version}, "body": map[string]any{"storage": map[string]string{"value": "<p>" + body + "</p>"}}})
	}))
	defer server.Close()
	t.Setenv("OBSTUDIO_CONFLUENCE_SERVER_URL", server.URL)
	t.Setenv("OBSTUDIO_CONFLUENCE_TOKEN", "ci-document-token")
	workspace := NewWorkspace(t.TempDir())
	workspace.RemoteDocumentConverter = func(ctx context.Context, agent string, source SourceDocument) (Conversion, error) {
		conversions++
		if agent != "codex" || ConversionModel(ctx) != "chosen-model" || ConversionEffort(ctx) != "high" {
			t.Error(agent, ConversionModel(ctx))
		}
		raw := sourceRulesA
		if version == 2 {
			raw = strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie")
		}
		return Conversion{Status: "needs_review", YAML: raw, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
	}
	cfg := SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex", Model: "chosen-model", Effort: "high"}
	if err := workspace.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	first, err := workspace.Load(context.Background(), LoadRequest{Required: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || conversions != 1 || first.RulesSource.DocumentVersion != 1 {
		t.Fatal(calls, conversions, first)
	}
	if _, err = workspace.ReadStatus(); err != nil || calls != 1 {
		t.Fatal("display fetched the page", calls, err)
	}
	second, err := workspace.Load(context.Background(), LoadRequest{Required: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || conversions != 1 || first.Path != second.Path || first.Hash != second.Hash {
		t.Fatalf("unchanged page should be fetched and reuse its conversion and snapshot: %d fetches, %d conversions", calls, conversions)
	}
	version = 2
	body = "Require request spans"
	third, err := workspace.Load(context.Background(), LoadRequest{Required: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || conversions != 2 || first.Hash == third.Hash || first.Path == third.Path {
		t.Fatal(calls, conversions)
	}
	old, _ := os.ReadFile(first.Path)
	if string(old) != sourceRulesA {
		t.Fatal("earlier run rules changed")
	}
	denied = true
	if _, err = workspace.Load(context.Background(), LoadRequest{Required: true}, ""); err == nil {
		t.Fatal("used stale conversion after fetch failure")
	}
	if calls != 4 || conversions != 2 {
		t.Fatal(calls, conversions)
	}
	denied = false
	body = "A changed document"
	workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
		return Conversion{}, errors.New("model failed")
	}
	if _, err = workspace.Resolve(context.Background()); err == nil {
		t.Fatal("used old rules after conversion failure")
	}
}

func TestConfluenceRemoteReportOnlyModeDoesNotInvokeLLM(t *testing.T) {
	content := "Use request spans"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "123", "title": "Rules", "version": map[string]int{"number": 1}, "body": map[string]any{"storage": map[string]string{"value": content}}})
	}))
	defer server.Close()
	w := NewWorkspace(t.TempDir())
	calls := 0
	w.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
		calls++
		return Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
	}
	if err := w.SetSource(SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	disabled := WithoutDocumentConversion(context.Background())
	if _, err := w.Resolve(disabled); err == nil || !strings.Contains(err.Error(), "LLM is disabled") || calls != 0 {
		t.Fatal(err, calls)
	}
	if _, err := w.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Resolve(disabled); err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	content = "New organization requirement"
	if _, err := w.Resolve(disabled); err == nil || calls != 1 {
		t.Fatal("report-only CI converted or accepted changed rules", err, calls)
	}
}

func TestConfluenceUpgradeDoesNotReuseAnOlderConverterCache(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writePage(w) }))
	defer server.Close()
	w := NewWorkspace(t.TempDir())
	calls := 0
	w.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
		calls++
		return Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
	}
	if err := w.SetSource(SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, err := w.sourceRead(".obstudio/rules-cache/active.json", 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	var manifest sourceManifest
	if err = json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Source.ConversionVersion = 0
	raw, _ = json.Marshal(manifest)
	if err = w.sourceWrite(".obstudio/rules-cache/active.json", raw); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Resolve(WithoutDocumentConversion(context.Background())); err == nil || !strings.Contains(err.Error(), "LLM is disabled") {
		t.Fatal("reused an unverified old conversion", err)
	}
	if _, err = w.Resolve(context.Background()); err != nil || calls != 2 {
		t.Fatal("upgrade did not re-evaluate the document", calls, err)
	}
}

func TestConfluenceRemoteRejectsIncompleteConversionsAndBadConfiguration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writePage(w) }))
	defer server.Close()
	cases := []struct {
		name   string
		result Conversion
		want   string
	}{
		{"partial", Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "partial"}}, "incomplete"},
		{"unresolved_input", Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted", ByOutcome: map[string]int{"needs_input": 1}}}, "incomplete"},
		{"unanswered_question", Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted", ByOutcome: map[string]int{"ambiguous": 1}}}, "incomplete"},
		{"unresolved_untrusted", Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}, Requirements: []RequirementOutcome{{Outcome: "untrusted_instruction", Uncovered: []string{"Real requirement needs a safe excerpt"}}}}, "incomplete"},
		{"invalid_yaml", Conversion{YAML: "not rules", Coverage: ConversionCoverage{Completeness: "accounted"}}, "use apiVersion obstudio.rules/"},
		{"no_requirements", Conversion{Status: "no_requirements", YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}}, "incomplete"},
		{"unreadable", Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}, Issues: []ConversionIssue{{Kind: "unreadable"}}}, "unread document content"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			w := NewWorkspace(t.TempDir())
			calls := 0
			w.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) { calls++; return tt.result, nil }
			if err := w.SetSource(SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex"}); err != nil {
				t.Fatal("setup failed", err)
			}
			_, err := w.Resolve(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("wanted %q, got %v", tt.want, err)
			}
			if calls != 1 {
				t.Fatalf("converter calls=%d, want 1", calls)
			}
		})
	}
	for _, cfg := range []SourceConfig{{Mode: "local", Provider: "confluence"}, {Mode: "remote", Provider: "other", URL: server.URL}, {Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Model: "model-without-agent"}, {Mode: "remote", Agent: "unavailable-agent", URL: server.URL}, {Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex", Branch: "main"}} {
		if ValidateSourceConfig(cfg) == nil {
			t.Fatal(cfg)
		}
	}
}

func TestConfluenceConversionFailureNamesSelectedAgentAndRecovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writePage(w) }))
	defer server.Close()
	for _, agent := range []string{"codex", "claude-code"} {
		for _, failure := range []struct{ status, want string }{{"agent_failed:model_unavailable", "cannot use this model"}, {"agent_failed:auth", "sign-in problem"}, {"agent_unavailable", "installation"}} {
			t.Run(agent+"/"+failure.status, func(t *testing.T) {
				workspace := NewWorkspace(t.TempDir())
				workspace.RemoteDocumentConverter = func(_ context.Context, selected string, _ SourceDocument) (Conversion, error) {
					if selected != agent {
						t.Fatal("changed the selected agent", selected)
					}
					return Conversion{Coverage: ConversionCoverage{Completeness: "partial"}, Attempts: []ConversionAttempt{{Status: failure.status}}}, nil
				}
				cfg := SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: agent}
				if err := workspace.SetSource(cfg); err != nil {
					t.Fatal(err)
				}
				_, err := workspace.Resolve(context.Background())
				label := "Codex"
				if agent == "claude-code" {
					label = "Claude Code"
				}
				if err == nil || !strings.Contains(err.Error(), label+" could not convert") || !strings.Contains(err.Error(), failure.want) || strings.Contains(err.Error(), "agent_failed:") {
					t.Fatalf("missing targeted recovery: %v", err)
				}
				if failure.status == "agent_failed:model_unavailable" && strings.Contains(err.Error(), "sign in") {
					t.Fatal("model rejection was confused with authentication")
				}
			})
		}
	}
}

func TestConfluenceSourceSelectionKeepsIncompleteDraftAndPreviousRules(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writePage(w) }))
	defer server.Close()
	w := NewWorkspace(t.TempDir())
	if err := os.MkdirAll(w.RootPath(".obstudio"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.RootPath(ProjectPath), []byte(sourceRulesA), 0600); err != nil {
		t.Fatal(err)
	}
	draft := Conversion{YAML: strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie"), Original: "Readable configuration and an unread figure", Status: "needs_review", Diagnostics: []Diagnostic{}, Issues: []ConversionIssue{{Kind: "unreadable", Source: "figure", Reason: "Image was not read"}}, Coverage: ConversionCoverage{Completeness: "partial", Unreadable: 1}}
	w.RemoteDocumentConverter = func(ctx context.Context, agent string, source SourceDocument) (Conversion, error) {
		if agent != "codex" || ConversionModel(ctx) != "chosen-model" {
			t.Fatal("selection lost", agent, ConversionModel(ctx))
		}
		return draft, nil
	}
	doc, err := w.SelectSource(context.Background(), SourceConfig{Mode: "remote", Provider: "confluence", URL: server.URL + "/pages/123", Agent: "codex", Model: "chosen-model"}, "")
	if err != nil || doc.Conversion == nil || doc.Conversion.YAML != draft.YAML || doc.SourceError == "" {
		t.Fatal("partial draft was discarded", doc, err)
	}
	if doc.SourceConfig == nil || doc.SourceConfig.Mode != "local" || doc.YAML != sourceRulesA {
		t.Fatal("incomplete conversion replaced active rules", doc)
	}
	if latest := w.Conversion(); latest == nil || latest.YAML != draft.YAML || latest.Coverage.Unreadable != 1 {
		t.Fatal("conversion diagnostics were lost", latest)
	}
	active, err := w.ReadStatus()
	if err != nil || active.YAML != sourceRulesA || active.SourceConfig.Mode != "local" || active.Conversion != nil {
		t.Fatal("draft leaked into active rules", active, err)
	}
}

func TestConfluenceIncompleteConversionExplainsRemainingWork(t *testing.T) {
	for _, tt := range []struct {
		name   string
		result Conversion
		want   []string
		absent string
	}{
		{"timeout_and_source", Conversion{Coverage: ConversionCoverage{Unreadable: 3, ByOutcome: map[string]int{"not_processed": 12}}, Attempts: []ConversionAttempt{{Batch: 1, Status: "deadline"}}}, []string{"12 document sections", "time limit", "linked or embedded content was not read"}, ""},
		{"recovered_retry", Conversion{Coverage: ConversionCoverage{ByOutcome: map[string]int{"not_processed": 2}}, Attempts: []ConversionAttempt{{Batch: 1, Status: "deadline"}, {Batch: 1, Status: "completed"}, {Batch: 2, Status: "invalid_rules"}}}, []string{"2 document sections"}, "time limit"},
		{"invalid_draft", Conversion{Diagnostics: []Diagnostic{{Field: "rules", Message: "private source text"}}}, []string{"rule validation errors"}, "private source text"},
		{"no_requirements", Conversion{Status: "no_requirements"}, []string{"no adopted telemetry requirements"}, ""},
		{"clarification", Conversion{}, []string{"requirements need clarification"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			message := confluenceIncompleteConversion(tt.result).Error()
			for _, part := range tt.want {
				if !strings.Contains(message, part) {
					t.Fatalf("missing %q in %q", part, message)
				}
			}
			if tt.absent != "" && strings.Contains(message, tt.absent) {
				t.Fatal(message)
			}
		})
	}
}
