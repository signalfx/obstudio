package organizationrules

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func TestRulesSourceURLRunBoundaries(t *testing.T) {
	var calls atomic.Int32
	var content atomic.Value
	content.Store(sourceRulesA)
	var status atomic.Int32
	status.Store(http.StatusOK)
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/rules.yaml" {
			t.Error(r.URL.Path)
		}
		w.Header().Set("ETag", `"revision-one"`)
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(content.Load().(string)))
	}))
	defer server.Close()
	workspace := NewWorkspace(t.TempDir())
	_ = workspace.sourceWrite(ProjectPath, []byte(sourceRulesA))
	cfg := SourceConfig{Mode: "remote", URL: server.URL + "/rules.yaml"}
	if err := workspace.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	first, err := workspace.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.RulesSource.URL != cfg.URL || first.RulesSource.ETag != `"revision-one"` || first.RulesSource.RulesCommit != "" {
		t.Fatal(first.RulesSource)
	}
	content.Store(strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie"))
	raw, _ := os.ReadFile(first.Path)
	if string(raw) != sourceRulesA {
		t.Fatal("running copy changed")
	}
	statusDoc, err := workspace.ReadStatus()
	if err != nil || statusDoc.Hash != first.Hash || calls.Load() != 1 {
		t.Fatal("display fetched new rules", err, calls.Load())
	}
	second, err := workspace.Resolve(context.Background())
	if err != nil || second.Hash == first.Hash || calls.Load() != 2 {
		t.Fatal("next run missed new rules", err)
	}
	status.Store(http.StatusServiceUnavailable)
	if _, err = workspace.Resolve(context.Background()); err == nil || calls.Load() != 3 {
		t.Fatal("failed link used cached rules")
	}
	statusDoc, err = workspace.ReadStatus()
	if err != nil || statusDoc.Hash != second.Hash || statusDoc.SourceError == "" || calls.Load() != 3 {
		t.Fatal("failed fetch lost preview or triggered another fetch", err)
	}
	_ = workspace.SetSource(SourceConfig{Mode: "local"})
	local, err := workspace.Resolve(context.Background())
	if err != nil || local.YAML != sourceRulesA {
		t.Fatal("remote mode changed local file", err)
	}
}
func TestRulesSourceURLInvalidResponses(t *testing.T) {
	for _, content := range []string{"<html>Please sign in</html>", strings.Repeat("x", MaxBytes+1)} {
		t.Run(content[:8], func(t *testing.T) {
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(content)) }))
			defer server.Close()
			workspace := NewWorkspace(t.TempDir())
			_ = workspace.SetSource(SourceConfig{Mode: "remote", URL: server.URL + "/rules.yaml"})
			if _, err := workspace.Resolve(context.Background()); err == nil {
				t.Fatal("invalid file accepted")
			}
		})
	}
}

func remoteSourceSizeCases() []struct {
	name, content string
	wantError     bool
} {
	return []struct {
		name, content string
		wantError     bool
	}{
		{"document_above_rules_limit", "# Adopted telemetry contract\n" + strings.Repeat("x", 300*1024), false},
		{"document_at_limit", "#\n" + strings.Repeat("x", MaxDocumentBytes-2), false},
		{"document_above_limit", "#\n" + strings.Repeat("x", MaxDocumentBytes-1), true},
		{"rules_above_schema_limit", sourceRulesA + "\n#" + strings.Repeat("x", MaxBytes), true},
	}
}

func TestRemoteSourceSizeLimitsForURLAndPAT(t *testing.T) {
	for _, mode := range []string{"url", "pat"} {
		for _, test := range remoteSourceSizeCases() {
			t.Run(mode+"/"+test.name, func(t *testing.T) {
				content := sourceRulesA
				server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if mode == "pat" && r.Header.Get("PRIVATE-TOKEN") != "read-credential" {
						t.Error("repository request lost its credential")
					}
					if strings.HasSuffix(r.URL.Path, "/user") {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					_, _ = w.Write([]byte(content))
				}))
				defer server.Close()
				workspace := NewWorkspace(t.TempDir())
				cfg := SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/README.md", Agent: "codex"}
				if mode == "pat" {
					store := connectionTestStore(t)
					workspace.RepositoryConnections = store
					cfg.Provider, cfg.URL = "gitlab", server.URL+"/org/policy/-/blob/main/README.md"
					saved, err := store.Save(context.Background(), ConnectionInput{Connection: Connection{Name: "Policy", Provider: "gitlab", ServerURL: server.URL}, Token: "read-credential"}, cfg.URL)
					if err != nil {
						t.Fatal(err)
					}
					cfg.Connection = saved.ID
				}
				content = test.content
				conversions := 0
				workspace.RemoteDocumentConverter = func(_ context.Context, _ string, source SourceDocument) (Conversion, error) {
					conversions++
					if source.Content != test.content || source.Format != "md" {
						t.Fatal("conversion did not receive the complete Markdown document")
					}
					return Conversion{YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
				}
				if err := workspace.SetSource(cfg); err != nil {
					t.Fatal(err)
				}
				doc, err := workspace.Resolve(context.Background())
				if test.wantError {
					if err == nil || conversions != 0 {
						t.Fatal("oversized input reached conversion or activation", err, conversions)
					}
					return
				}
				if err != nil || conversions != 1 || doc.YAML != sourceRulesA || doc.RulesSource.DocumentHash == "" {
					t.Fatal("supported document did not activate converted rules", err, conversions)
				}
			})
		}
	}
}

func TestRulesSourceURLAuthenticationAndRedirect(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_TOKEN", "test-token")
	destination := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Error("credential forwarded to another origin")
		}
		_, _ = w.Write([]byte(sourceRulesA))
	}))
	defer destination.Close()
	origin := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "test-token" {
			t.Error("missing source credential")
		}
		http.Redirect(w, r, destination.URL+"/rules.yaml", http.StatusFound)
	}))
	defer origin.Close()
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "gitlab")
	t.Setenv("OBSTUDIO_RULES_SERVER_URL", origin.URL)
	workspace := NewWorkspace(t.TempDir())
	if err := workspace.SetSource(SourceConfig{Mode: "remote", Provider: "gitlab", URL: origin.URL + "/org/policy/-/blob/main/rules.yaml"}); err != nil {
		t.Fatal(err)
	}
	doc, err := workspace.Resolve(context.Background())
	if err != nil || doc.YAML != sourceRulesA {
		t.Fatal(err)
	}
}
func TestRulesDownloadLinks(t *testing.T) {
	for input, want := range map[string]string{
		"https://github.com/org/repo/blob/main/policy/rules.yaml":                                     "https://raw.githubusercontent.com/org/repo/main/policy/rules.yaml",
		"https://git.example.org/group/repo/-/blob/approved/rules.yaml":                               "https://git.example.org/group/repo/-/raw/approved/rules.yaml",
		"https://git.example.org/api/v4/projects/1/repository/files/policy%2Frules.yaml/raw?ref=main": "https://git.example.org/api/v4/projects/1/repository/files/policy%2Frules.yaml/raw?ref=main",
	} {
		u, err := rulesDownloadURL(input)
		if err != nil || u.String() != want {
			t.Fatalf("%s: %v %v", input, u, err)
		}
	}
	for _, input := range []string{"file:///etc/rules.yaml", "https://user:secret@example.org/rules.yaml", "https://example.org/rules.yaml?private_token=secret"} {
		if _, err := rulesDownloadURL(input); err == nil {
			t.Fatal("invalid link accepted")
		}
	}
	if err := ValidateSourceConfig(SourceConfig{Mode: "remote", URL: "https://example.org/rules.yaml", Branch: "main"}); err == nil {
		t.Fatal("mixed source settings accepted")
	}
}

func TestPlainURLSourceNeverUsesRepositoryCredentials(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_TOKEN", "repository-secret")
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "gitlab")
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Error("plain URL received repository credentials")
		}
		if r.URL.Path == "/missing.yaml" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(sourceRulesA))
	}))
	defer server.Close()
	workspace := NewWorkspace(t.TempDir())
	cfg := SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/rules.yaml"}
	if err := workspace.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	doc, err := workspace.Resolve(context.Background())
	if err != nil || doc.YAML != sourceRulesA || doc.RulesSource.Provider != "url" {
		t.Fatal(doc, err)
	}
	cfg.URL = server.URL + "/missing.yaml"
	if err := workspace.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Resolve(context.Background()); err == nil || !strings.Contains(err.Error(), "File not found, or access is restricted (HTTP 404)") || strings.Contains(err.Error(), "credential") {
		t.Fatalf("plain URL error implies credentials were used: %v", err)
	}
	cfg.Connection = strings.Repeat("a", 32)
	if ValidateSourceConfig(cfg) == nil {
		t.Fatal("plain URL accepted a repository connection")
	}
}

func TestRemoteRulesAreRecognizedByContentRegardlessOfFilename(t *testing.T) {
	for _, name := range []string{"README.md", "telemetry-standards", "policy.txt", "custom.yaml"} {
		t.Run(name, func(t *testing.T) {
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(sourceRulesA)) }))
			defer server.Close()
			workspace := NewWorkspace(t.TempDir())
			workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
				t.Fatal("valid rules were sent to an LLM")
				return Conversion{}, nil
			}
			cfg := SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/" + name, Agent: "codex"}
			if err := workspace.SetSource(cfg); err != nil {
				t.Fatal(err)
			}
			doc, err := workspace.Resolve(context.Background())
			if err != nil || doc.YAML != sourceRulesA || doc.RulesSource.DocumentHash != "" {
				t.Fatal(doc, err)
			}
		})
	}
}

func TestRemoteMarkdownRulesBlockLoadsWithoutAgent(t *testing.T) {
	calls := 0
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte("```yaml\n" + sourceRulesA + "\n```"))
	}))
	defer server.Close()
	workspace := NewWorkspace(t.TempDir())
	workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
		t.Fatal("rules block invoked LLM")
		return Conversion{}, nil
	}
	cfg := SourceConfig{Mode: "remote", Provider: "gitlab", URL: server.URL + "/group/project/-/blob/main/README.md"}
	if err := workspace.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	doc, err := workspace.Resolve(WithoutDocumentConversion(context.Background()))
	if err != nil || calls != 1 || strings.TrimSpace(doc.YAML) != strings.TrimSpace(sourceRulesA) {
		t.Fatal(doc, calls, err)
	}
}

func TestRemoteDocumentConversionFetchesOncePerRunAndUsesSelectedAgent(t *testing.T) {
	for _, agent := range []string{"codex", "claude-code"} {
		t.Run(agent, func(t *testing.T) {
			calls, conversions := 0, 0
			content := "# Organization requirements\n\nNever log credentials."
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/group/project/-/raw/main/README.md" || r.URL.Query().Get("ref_type") != "heads" {
					t.Error(r.URL)
				}
				_, _ = w.Write([]byte(content))
			}))
			defer server.Close()
			workspace := NewWorkspace(t.TempDir())
			workspace.RemoteDocumentConverter = func(ctx context.Context, got string, source SourceDocument) (Conversion, error) {
				conversions++
				if got != agent || ConversionModel(ctx) != "selected-model" || source.Format != "md" || source.Name != "README.md" || source.Content != content {
					t.Fatal(got, source, ConversionModel(ctx))
				}
				return Conversion{Status: "needs_review", YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
			}
			cfg := SourceConfig{Mode: "remote", Provider: "gitlab", URL: server.URL + "/group/project/-/blob/main/README.md?ref_type=heads", Agent: agent, Model: "selected-model"}
			if err := workspace.SetSource(cfg); err != nil {
				t.Fatal(err)
			}
			first, err := workspace.Resolve(context.Background())
			if err != nil || calls != 1 || conversions != 1 || first.RulesSource.DocumentHash == "" {
				t.Fatal(first, calls, conversions, err)
			}
			if _, err = workspace.Resolve(WithoutDocumentConversion(context.Background())); err != nil || calls != 2 || conversions != 1 {
				t.Fatal(calls, conversions, err)
			}
			content += "\nNever log request bodies."
			if _, err = workspace.Resolve(WithoutDocumentConversion(context.Background())); err == nil || calls != 3 || conversions != 1 {
				t.Fatal("report-only CI converted changed content", calls, conversions, err)
			}
			if _, err = workspace.Resolve(context.Background()); err != nil || calls != 4 || conversions != 2 {
				t.Fatal(calls, conversions, err)
			}
		})
	}
}

func TestRemoteDocumentSetupDoesNotReplaceRulesBeforeConversion(t *testing.T) {
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("# Telemetry policy\nNever log credentials."))
	}))
	defer server.Close()
	workspace := NewWorkspace(t.TempDir())
	if err := workspace.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
		t.Fatal(err)
	}
	cfg := SourceConfig{Mode: "remote", URL: server.URL + "/README.md"}
	doc, err := workspace.SelectSource(context.Background(), cfg, "")
	if err != nil || doc.Setup.Status != "needs_conversion" || !strings.Contains(doc.SourceError, "Choose a coding agent") {
		t.Fatal(doc, err)
	}
	if selected, _ := workspace.SourceConfig(); selected.Mode != "local" {
		t.Fatal("document changed the active source", selected)
	}
	started := make(chan struct{})
	workspace.RemoteDocumentConverter = func(ctx context.Context, _ string, _ SourceDocument) (Conversion, error) {
		close(started)
		<-ctx.Done()
		return Conversion{}, ctx.Err()
	}
	cfg.Agent = "codex"
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _, _ = workspace.SelectSource(ctx, cfg, "") }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("conversion did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("conversion did not cancel")
	}
	if selected, _ := workspace.SourceConfig(); selected.Mode != "local" {
		t.Fatal(selected)
	}
	if current, err := workspace.Read(); err != nil || current.YAML != sourceRulesA {
		t.Fatal(current, err)
	}
}

func TestMalformedRemoteRulesAreNotRewrittenAsDocuments(t *testing.T) {
	longGuidance := "scope: organization\nguidance:\n"
	for index := 1; index <= 32; index++ {
		longGuidance += fmt.Sprintf("  - id: G-%d\n    text: Explain apiVersion compatibility %d.\n", index, index)
	}
	longGuidance += "apiVersion: " + CurrentAPIVersion + "\nrules: "
	if _, err := Validate([]byte(longGuidance + "[]\n")); err != nil {
		t.Fatal("valid later-header control failed", err)
	}
	for index, raw := range []string{longGuidance + "[broken",
		sourceRulesA + "\n---\n```text\nAdditional notes\n```",
		"apiVersion:\n  obstudio.rules/v1alpha5\nguidance: [{id: R1, text: 'Keep `service.name` stable.'}]\nrules: [broken",
		"scope: organization\napiVersion: obstudio.rules/v1alpha5\nrules: [broken\n\n```text\nAdditional notes\n```",
		"# YAML comments are allowed\n\napiVersion: obstudio.rules/v1alpha5\nrules: [broken",
		"apiVersion: obstudio.rules/v1alpha5\nrules: [\n\n    unexpected indentation", "# Format: obstudio.rules/v1alpha5\n# Preamble\n# Preamble\n# Preamble\n# Preamble\n# Preamble\n# Preamble\n# Preamble\n# Preamble\n# Preamble\n# Preamble\napiVersion: \"\\\nobstudio.rules/v1alpha5\"\nrules: [broken", "version: &v obstudio.rules/v1alpha5\napiVersion: *v\nrules: [broken", "apiVersion: obstudio.rules/v1alpha5\nscope: organization\nscope: organization\nrules: []", "&policy\napiVersion: obstudio.rules/v1alpha5\nrules: [broken", "!!map\napiVersion: obstudio.rules/v1alpha5\nrules: [broken", "apiVersion: \"\\\nobstudio.rules/v1alpha5\"\nrules: [broken", "?\n  apiVersion\n: obstudio.rules/v1alpha5\nrules: [broken", "? apiVersion\n: obstudio.rules/v1alpha5\nrules: [broken", "? \"apiVersion\"\n: >-\n  obstudio.rules/v1alpha5\nrules: [broken", "apiVersion:\n  obstudio.rules/v1alpha5\nrules: [broken", "\"apiVersion\":\n  \"obstudio.rules/v1alpha5\"\nrules: [broken", "apiVersion: >-\n  obstudio.rules/v1alpha5\nrules: [broken", "{description: owner's guide, apiVersion: obstudio.rules/v1alpha4, rules: [broken", "apiVersion: 'obstudio.rules/v1alpha4\nrules: [broken", `{scope: organization, apiVersion: "obstudio.rules/v1alpha4`, "  scope: organization\n  apiVersion: obstudio.rules/v1alpha4\n  rules: [broken", "# { example marker\n{scope: organization, apiVersion: obstudio.rules/v1alpha4, rules: [broken", "description: |\n  Organization policy\napiVersion: obstudio.rules/v1alpha4\nrules: [broken", "{scope: organization, apiVersion: obstudio.rules/v1alpha4, rules: [broken", strings.Replace(sourceRulesA, "v1alpha4", "v999", 1), "apiVersion: obstudio.rules/v1alpha5\nrules: [broken", "scope: organization\napiVersion: obstudio.rules/v1alpha4\nrules: [broken", `{"scope":"organization","apiVersion":"obstudio.rules/v1alpha4","rules":[broken`, "# Policy\napiVersion: obstudio.rules/v1alpha4\nrules: [broken", "---\n# Policy\napiVersion: 'obstudio.rules/v1alpha5'\nrules: [broken", "\ufeff%YAML 1.2\n--- # Policy\napiVersion: obstudio.rules/v1alpha5\nrules: [broken"} {
		t.Run(fmt.Sprintf("case-%d", index), func(t *testing.T) {
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(raw)) }))
			workspace := NewWorkspace(t.TempDir())
			workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
				t.Fatalf("invalid rules were rewritten: %q", raw)
				return Conversion{}, nil
			}
			if err := workspace.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
				t.Fatal(err)
			}
			cfg := SourceConfig{Mode: "remote", URL: server.URL + "/README.md", Agent: "codex"}
			doc, err := workspace.SelectSource(context.Background(), cfg, "")
			if err != nil || doc.Setup.Status != "invalid_rules" || doc.YAML != sourceRulesA {
				t.Fatal(doc, err)
			}
			if _, parseErr := decodeRulesDocument([]byte(raw)); parseErr != nil && !strings.Contains(doc.SourceError, parseErr.Error()) {
				t.Fatalf("parser error was omitted: %s", doc.SourceError)
			}
		})
	}
}

func TestRemoteMalformedDeclaredYAMLOrJSONReportsSyntaxError(t *testing.T) {
	for _, test := range []struct{ name, mediaType, content string }{
		{"rules.json", "text/plain", `{"apiVersion":"obstudio.rules/v1alpha5","description":"Keep ` + "`service.name`" + ` stable","rules":[`},
		{"rules", "application/yaml", "guidance: [{id: R1, text: 'Keep `service.name` stable.'}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", test.mediaType)
				_, _ = w.Write([]byte(test.content))
			}))
			workspace := NewWorkspace(t.TempDir())
			workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
				t.Fatal("an invalid YAML or JSON file reached conversion")
				return Conversion{}, nil
			}
			cfg := SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/" + test.name, Agent: "codex"}
			doc, err := workspace.SelectSource(context.Background(), cfg, "")
			if err != nil || doc.Setup.Status != "invalid_rules" || !strings.Contains(doc.SourceError, "parse rules:") {
				t.Fatal(doc, err)
			}
		})
	}
}

func TestRemoteDocumentFormatsAndIllustrativeYAML(t *testing.T) {
	for _, test := range []struct{ name, format, content string }{
		{"policy.txt", "text", "The following settings apply:\n\nEvery service must emit traces."},
		{"policy.md", "md", "# Telemetry policy\n\nReview these requirements before release.\n\n- Metrics: record request duration."},
		{"schema-overview.md", "md", "# Telemetry policy\n\nStudio uses the `obstudio.rules/v1alpha5` schema.\n\n- Metrics: record request duration."},
		{"policy.html", "html", "<h1>Organization policy</h1><p>Never log credentials.</p>"},
		{"README.md", "md", "# Rules format reference\n\n```yaml\n" + sourceRulesA + "```\n\nNever log credential values."},
		{"nested.txt", "text", "example:\n  apiVersion: obstudio.rules/v1alpha4\n  rules: []"},
		{"quoted.txt", "text", "description: \"Example: apiVersion: obstudio.rules/v1alpha4\""},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := NewWorkspace(t.TempDir())
			workspace.RemoteDocumentConverter = func(_ context.Context, _ string, source SourceDocument) (Conversion, error) {
				if source.Format != test.format || source.Content != test.content {
					t.Fatal(source)
				}
				return Conversion{Status: "no_requirements", Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
			}
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(test.content)) }))
			defer server.Close()
			_ = workspace.SetSource(SourceConfig{Mode: "remote", URL: server.URL + "/" + test.name, Agent: "codex"})
			if _, err := workspace.Resolve(context.Background()); err == nil || !strings.Contains(err.Error(), "no adopted telemetry requirements") {
				t.Fatal(err)
			}
		})
	}
}

func TestRemoteLoginPageRequestsConnectionInsteadOfRuleConversion(t *testing.T) {
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/sign_in" {
			http.Redirect(w, r, "/users/sign_in", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!DOCTYPE html><form>Sign in</form>"))
	}))
	defer server.Close()
	workspace := NewWorkspace(t.TempDir())
	workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
		t.Fatal("sign-in page was sent to conversion")
		return Conversion{}, nil
	}
	_ = workspace.SetSource(SourceConfig{Mode: "remote", URL: server.URL + "/org/app/-/blob/main/README.md", Agent: "codex"})
	if _, err := workspace.Resolve(context.Background()); err == nil || failureCode(err) != "needs_connection" || !strings.Contains(err.Error(), "sign-in page") {
		t.Fatal(err)
	}
}

func TestRemoteAccessErrorsDistinguishSignInFromServiceFailures(t *testing.T) {
	for _, tt := range []struct {
		name    string
		status  int
		headers map[string]string
		code    string
	}{
		{"rejected", 401, nil, "access_denied"},
		{"forbidden", 403, nil, "access_denied"},
		{"private-or-missing", 404, nil, "not_found_or_denied"},
		{"rate-limit", 403, map[string]string{"X-RateLimit-Remaining": "0"}, "rate_limited"},
		{"retry-later", 429, map[string]string{"Retry-After": "10"}, "rate_limited"},
		{"sso", 403, map[string]string{"X-GitHub-SSO": "required; url=https://github.com/org/sso"}, "sso_required"},
		{"outage", 503, nil, "unavailable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for key, value := range tt.headers {
					w.Header().Set(key, value)
				}
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			_, _, err := rulesHTTPGet(context.Background(), server.URL, "text/plain", "Authorization", "")
			if err == nil || failureCode(err) != tt.code {
				t.Fatalf("code=%s error=%v", failureCode(err), err)
			}
			status := Setup{Status: tt.code, StudioID: "test"}
			status.setUI("http://127.0.0.1:3000")
			connection := strings.Contains(status.UIPath, "setup=connection")
			if connection != (tt.code == "access_denied" || tt.code == "not_found_or_denied") {
				t.Fatalf("wrong setup link: %s", status.UIPath)
			}
		})
	}
}

func TestRemoteHTMLDocumentRedirectRemainsConvertible(t *testing.T) {
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/document" {
			http.Redirect(w, r, "/documents/current.html", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<h1>Organization standards</h1><p>Never log access tokens.</p>"))
	}))
	defer server.Close()
	raw, _, err := rulesHTTPGet(context.Background(), server.URL+"/document", "text/html", "Authorization", "")
	if err != nil || !strings.Contains(string(raw), "Never log access tokens") {
		t.Fatal("document mistaken for sign-in", err)
	}
}

func TestRemoteRulesDoNotSendUnboundEnvironmentToken(t *testing.T) {
	for _, provider := range []string{"", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("OBSTUDIO_RULES_TOKEN", "private-rules-token")
			t.Setenv("OBSTUDIO_RULES_PROVIDER", provider)
			serverURL := ""
			if provider != "" {
				serverURL = "https://gitlab.com"
			}
			t.Setenv("OBSTUDIO_RULES_SERVER_URL", serverURL)
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, header := range []string{"Authorization", "PRIVATE-TOKEN", "JOB-TOKEN"} {
					if r.Header.Get(header) != "" {
						t.Errorf("unconfigured origin received %s", header)
					}
				}
				_, _ = w.Write([]byte(sourceRulesA))
			}))
			defer server.Close()
			workspace := NewWorkspace(t.TempDir())
			if err := workspace.SetSource(SourceConfig{Mode: "remote", Provider: provider, URL: server.URL + "/rules.yaml"}); err != nil {
				t.Fatal(err)
			}
			doc, err := workspace.Resolve(context.Background())
			if err != nil || doc.YAML != sourceRulesA {
				t.Fatalf("public rules without a bound credential did not load: %v", err)
			}
		})
	}
}

func TestExtensionlessHTMLUsesDocumentReader(t *testing.T) {
	for _, test := range []struct {
		name, content, redirect string
		direct                  bool
	}{
		{"unread image", "<h1>Requirements</h1><img src='/policy.png'>", "", false},
		{"unread frame", "<h1>Requirements</h1><iframe src='/policy'></iframe>", "", false},
		{"rules block", "<pre>" + sourceRulesA + "</pre>", "", true},
		{"redirect format", "<h1>Requirements</h1><img src='/policy.png'>", "/policy.html", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := NewWorkspace(t.TempDir())
			called := false
			workspace.RemoteDocumentConverter = func(_ context.Context, _ string, source SourceDocument) (Conversion, error) {
				called = true
				if source.Format != "html" {
					t.Fatalf("wrong reader: %+v", source)
				}
				issues, err := documentContentIssues(source)
				if err != nil || len(issues) == 0 {
					t.Fatalf("unread material was missed: %+v, %v", issues, err)
				}
				return Conversion{Status: "draft", Issues: issues, Coverage: ConversionCoverage{Completeness: "partial", Unreadable: len(issues)}}, nil
			}
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if !strings.Contains(req.Header.Get("Accept"), "text/html") {
					w.WriteHeader(http.StatusNotAcceptable)
					return
				}
				if test.redirect != "" && req.URL.Path == "/policy" {
					http.Redirect(w, req, test.redirect, http.StatusFound)
					return
				}
				if test.redirect == "" {
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
				} else {
					w.Header().Set("Content-Type", "application/octet-stream")
				}
				_, _ = w.Write([]byte(test.content))
			}))
			defer server.Close()
			doc, err := workspace.SelectSource(context.Background(), SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/policy", Agent: "codex"}, "")
			if test.direct {
				if err != nil || called || doc.File == nil {
					t.Fatalf("pure YAML required conversion: %+v, %v", doc, err)
				}
			} else if err != nil || !called || doc.Exists || doc.SourceError == "" || doc.Conversion == nil {
				t.Fatalf("unread content activated or draft lost: %+v, %v", doc, err)
			}
		})
	}
}

func TestSourceConversionCommitTracksTheStoredStudioDraft(t *testing.T) {
	for _, completeness := range []string{"accounted", "partial"} {
		t.Run(completeness, func(t *testing.T) {
			workspace := NewWorkspace(t.TempDir())
			workspace.SetConversion(Conversion{YAML: "previous draft"})
			if err := workspace.SetSource(SourceConfig{Mode: "local"}); err != nil {
				t.Fatal(err)
			}
			workspace.RemoteDocumentConverter = func(context.Context, string, SourceDocument) (Conversion, error) {
				return Conversion{YAML: sourceRulesA, Status: "needs_review", Coverage: ConversionCoverage{Completeness: completeness}}, nil
			}
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("Never log credentials.")) }))
			defer server.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			commits := 0
			ctx = WithConversionCommit(ctx, func() {
				commits++
				if actual := workspace.Conversion(); actual == nil || actual.YAML != sourceRulesA {
					t.Fatal("staging draft was reported as saved", actual)
				}
				cancel()
			})
			doc, err := workspace.SelectSource(ctx, SourceConfig{Mode: "remote", Provider: "url", URL: server.URL + "/policy.txt", Agent: "codex"}, "")
			if commits != 1 {
				t.Fatalf("saved draft notifications: %d", commits)
			}
			if err != nil || doc.Conversion == nil || doc.Conversion.YAML != sourceRulesA {
				t.Fatalf("stored draft missing from source response: %+v, %v", doc, err)
			}
			if selected, _ := workspace.SourceConfig(); selected.Mode != "local" {
				t.Fatal("canceled source setup changed the source", selected)
			}
		})
	}
}
