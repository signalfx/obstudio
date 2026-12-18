package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

type testCredentials struct {
	mu     sync.Mutex
	values map[string]string
	fail   bool
}

func (s *testCredentials) Get(_, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.values[id]; v != "" {
		return v, nil
	}
	return "", errors.New("not found")
}
func (s *testCredentials) Set(_, id, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("locked")
	}
	s.values[id] = value
	return nil
}
func (s *testCredentials) Delete(_, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, id)
	return nil
}
func connectionTestStore(t *testing.T) *ConnectionStore {
	t.Helper()
	return &ConnectionStore{Root: t.TempDir(), Secrets: &testCredentials{values: map[string]string{}}}
}

func TestPrivateRulesConnections(t *testing.T) {
	for _, mode := range []struct{ provider, kind, header string }{{"github", "bearer", "Authorization"}, {"gitlab", "private-token", "PRIVATE-TOKEN"}, {"gitlab", "bearer", "Authorization"}, {"gitlab", "job-token", "JOB-TOKEN"}} {
		t.Run(mode.provider+"/"+mode.kind, func(t *testing.T) {
			var count atomic.Int32
			var denied atomic.Bool
			var contents atomic.Value
			contents.Store(sourceRulesA)
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expected := "private-test-token"
				if mode.header == "Authorization" {
					expected = "Bearer " + expected
				}
				if r.Header.Get(mode.header) != expected || denied.Load() {
					w.WriteHeader(401)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/user") {
					http.Error(w, "profile access is optional", 403)
					return
				}
				if r.URL.Query().Get("ref") != "main" {
					w.WriteHeader(404)
					return
				}
				if mode.provider == "github" {
					if r.URL.Path != "/api/v3/repos/org/policy/contents/folder/rules.yaml" {
						w.WriteHeader(404)
						return
					}
					if r.Header.Get("Accept") != "application/vnd.github.raw+json" {
						t.Error("expected raw file response")
					}
				} else if r.URL.EscapedPath() != "/api/v4/projects/org%2Fpolicy/repository/files/folder%2Frules.yaml/raw" {
					w.WriteHeader(404)
					return
				}
				count.Add(1)
				w.Header().Set("X-Gitlab-Commit-Id", strings.Repeat("a", 40))
				_, _ = w.Write([]byte(contents.Load().(string)))
			}))
			defer server.Close()
			store := connectionTestStore(t)
			link := server.URL + "/org/policy/blob/main/folder/rules.yaml"
			if mode.provider == "gitlab" {
				link = server.URL + "/org/policy/-/blob/main/folder/rules.yaml"
			}
			var c Connection
			if mode.provider == "gitlab" && mode.kind != "private-token" {
				c = Connection{ID: strings.Repeat("b", 32), Name: "Repository", Provider: mode.provider, ServerURL: server.URL, CredentialType: mode.kind}
				raw, _ := json.Marshal(c)
				if err := os.WriteFile(filepath.Join(store.Root, c.ID+".json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
				_ = store.Secrets.Set(rulesCredentialService, c.ID, "private-test-token")
			} else {
				var err error
				c, err = store.Save(context.Background(), ConnectionInput{Connection: Connection{Name: "Repository", Provider: mode.provider, ServerURL: server.URL}, Token: "private-test-token"}, link)
				if err != nil || c.CredentialType != mode.kind {
					t.Fatal(c, err)
				}
			}
			if c.Account != "" {
				t.Fatal("invented an account identity")
			}
			raw, _ := os.ReadFile(filepath.Join(store.Root, c.ID+".json"))
			if strings.Contains(string(raw), "private-test-token") {
				t.Fatal("token in metadata")
			}
			list, err := store.List()
			if err != nil || len(list) != 1 {
				t.Fatal(list, err)
			}
			workspace := NewWorkspace(t.TempDir())
			workspace.RepositoryConnections = store
			if err := workspace.SetSource(SourceConfig{Mode: "remote", URL: link, Connection: c.ID}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("OBSTUDIO_RULES_TOKEN", "unrelated-legacy-token")
			before := count.Load()
			first, err := workspace.Resolve(context.Background())
			if err != nil || count.Load() != before+1 {
				t.Fatal(err, count.Load(), before)
			}
			contents.Store(strings.ReplaceAll(sourceRulesA, "Authorization", "Cookie"))
			original, _ := os.ReadFile(first.Path)
			if string(original) != sourceRulesA {
				t.Fatal("run copy changed")
			}
			next, err := workspace.Resolve(context.Background())
			if err != nil || next.Hash == first.Hash {
				t.Fatal(err, "missed update")
			}
			denied.Store(true)
			if _, err := workspace.Resolve(context.Background()); err == nil {
				t.Fatal("invalid credential accepted")
			}
			status, err := workspace.ReadStatus()
			if err != nil || status.Hash != next.Hash || status.SourceError == "" {
				t.Fatal("last valid cache lost", status, err)
			}
			input := ConnectionInput{Connection: c, Token: "invalid-token"}
			if _, err := store.Save(context.Background(), input, link); err == nil {
				t.Fatal("failed replacement saved")
			}
			saved, _ := store.credential(c)
			if saved != "private-test-token" {
				t.Fatal("old credential lost")
			}
			if _, err := store.Test(context.Background(), c.ID, "http://localhost:9/other"); err == nil {
				t.Fatal("another host accepted")
			}
			if err := store.Remove(c.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Get(c.ID); err == nil {
				t.Fatal("connection retained")
			}
		})
	}
}

func TestRulesConnectionEnvironmentAndStoreFailure(t *testing.T) {
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("JOB-TOKEN") != "job-secret" && r.Header.Get("PRIVATE-TOKEN") != "job-secret" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(sourceRulesA))
	}))
	defer server.Close()
	link := server.URL + "/api/v4/projects/21/repository/files/rules.yaml/raw?ref=main"
	t.Setenv("RULES_TEST_JOB_TOKEN", "job-secret")
	store := connectionTestStore(t)
	c := Connection{ID: strings.Repeat("c", 32), Name: "CI", Provider: "gitlab", ServerURL: server.URL, CredentialType: "job-token", TokenEnv: "RULES_TEST_JOB_TOKEN"}
	raw, _ := json.Marshal(c)
	if err := os.WriteFile(filepath.Join(store.Root, c.ID+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if len(store.Secrets.(*testCredentials).values) != 0 {
		t.Fatal("environment credential persisted")
	}
	if _, err := store.Test(context.Background(), c.ID, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "gitlab")
	t.Setenv("OBSTUDIO_RULES_SERVER_URL", server.URL)
	t.Setenv("OBSTUDIO_RULES_TOKEN", "job-secret")
	t.Setenv("OBSTUDIO_RULES_TOKEN_TYPE", "job-token")
	w := NewWorkspace(t.TempDir())
	_ = w.SetSource(SourceConfig{Mode: "remote", URL: link})
	if _, err := w.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	store.Secrets.(*testCredentials).fail = true
	if _, err := store.Save(context.Background(), ConnectionInput{Connection: Connection{Name: "Stored", Provider: "gitlab", ServerURL: server.URL}, Token: "job-secret"}, link); err == nil || strings.Contains(err.Error(), "job-secret") {
		t.Fatal("keychain error not isolated", err)
	}
	list, _ := store.List()
	if len(list) != 1 {
		t.Fatal("failed connection metadata saved")
	}
}

func TestConnectedFileLinks(t *testing.T) {
	for _, test := range []struct{ provider, server, link, want string }{
		{"github", "https://github.com", "https://github.com/org/policy/blob/main/rules.yaml", "https://api.github.com/repos/org/policy/contents/rules.yaml?ref=main"},
		{"github", "https://ghe.test", "https://ghe.test/org/policy/blob/release%2Fnext/rules.yaml", "https://ghe.test/api/v3/repos/org/policy/contents/rules.yaml?ref=release%2Fnext"},
		{"gitlab", "https://gitlab.test/git", "https://gitlab.test/git/org/sub/policy/-/blob/main/folder/rules.yaml", "https://gitlab.test/git/api/v4/projects/org%2Fsub%2Fpolicy/repository/files/folder%2Frules.yaml/raw?ref=main"},
	} {
		c := Connection{Provider: test.provider, ServerURL: test.server}
		got, err := connectedRulesURL(context.Background(), test.link, c, "")
		if err != nil || got != test.want {
			t.Errorf("%s: %s %v", test.link, got, err)
		}
	}
	c := Connection{Name: "Private", Provider: "gitlab", ServerURL: "https://gitlab.test"}
	for _, link := range []string{"https://other.test/o/p/-/blob/main/rules.yaml", "https://gitlab.test/api/v4/user", "https://gitlab.test/o/p/-/blob/main/rules.yaml?private_token=hidden", "https://user:secret@gitlab.test/o/p/-/blob/main/rules.yaml"} {
		if _, err := connectedRulesURL(context.Background(), link, c, ""); err == nil {
			t.Error("accepted", link)
		}
	}
	if err := validateConnection(&Connection{Name: "Private", Provider: "gitlab", ServerURL: "http://gitlab.test"}); err == nil {
		t.Fatal("unencrypted non-local credential accepted")
	}
}

func TestRulesRedirectDropsOnlyTheForwardedCredential(t *testing.T) {
	for _, header := range []string{"Authorization", "PRIVATE-TOKEN", "JOB-TOKEN", "X-Test-Credential"} {
		t.Run(header, func(t *testing.T) {
			target := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(header) != "" {
					t.Error("credential forwarded to a different origin")
				}
				_, _ = w.Write([]byte(sourceRulesA))
			}))
			origin := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(header) == "" {
					t.Error("the same origin did not receive its credential")
				}
				if r.URL.Path == "/same" {
					http.Redirect(w, r, target.URL, http.StatusFound)
				} else {
					http.Redirect(w, r, "/same", http.StatusFound)
				}
			}))
			if _, _, err := rulesHTTPGet(context.Background(), origin.URL, "text/plain", header, "test-token"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRulesDownloadsRequireAllowedHTTPSDestinations(t *testing.T) {
	for _, address := range []string{
		"http://rules.example.test/policy",
		"https://localhost/policy",
		"https://127.0.0.1/policy",
		"https://[::ffff:127.0.0.1]/policy",
		"https://169.254.1.1/policy",
		"https://[fe80::1]/policy",
		"https://100.100.100.200/policy",
		"https://[fd00:ec2::254]/policy",
		"https://metadata.google.internal/policy",
	} {
		t.Run(address, func(t *testing.T) {
			if _, _, err := rulesHTTPGet(context.Background(), address, "text/plain", "", ""); failureCode(err) != "invalid_source" {
				t.Fatalf("expected destination restriction; got %v", err)
			}
			origin := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, address, http.StatusFound)
			}))
			if _, _, err := rulesHTTPGet(context.Background(), origin.URL, "text/plain", "", ""); failureCode(err) != "invalid_source" {
				t.Fatalf("expected redirect restriction; got %v", err)
			}
		})
	}
	for _, host := range []string{"10.14.0.7", "192.168.40.19", "fd00:1234::10", "192.0.2.1"} {
		if addresses, err := rulesDownloadAddresses(context.Background(), host); err != nil || len(addresses) != 1 {
			t.Fatalf("valid private or public rule server address %s was denied: %v", host, err)
		}
	}
	if _, err := rulesDownloadAddresses(context.Background(), "localhost"); failureCode(err) != "invalid_source" {
		t.Fatalf("the resolved loopback address must be blocked: %v", err)
	}
}

func TestConnectedSlashRefsAndAmbiguity(t *testing.T) {
	for _, provider := range []string{"github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			ambiguous := false
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ref := r.URL.Query().Get("ref")
				if ref != "feature/x" && !(ambiguous && ref == "feature") {
					w.WriteHeader(404)
					return
				}
				if provider == "github" && ref == "feature/x" && !strings.HasSuffix(r.URL.Path, "/contents/folder/rules.yaml") {
					t.Error(r.URL.String())
				}
				if provider == "gitlab" && ref == "feature/x" && !strings.Contains(r.URL.EscapedPath(), "/files/folder%2Frules.yaml/raw") {
					t.Error(r.URL.String())
				}
				_, _ = w.Write([]byte(sourceRulesA))
			}))
			defer server.Close()
			connection := Connection{Provider: provider, ServerURL: server.URL, CredentialType: "bearer"}
			marker := "/org/policy/blob/"
			if provider == "gitlab" {
				marker = "/org/policy/-/blob/"
			}
			link := server.URL + marker + "feature/x/folder/rules.yaml"
			if _, _, err := downloadConnectedRules(context.Background(), link, connection, "token"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := downloadConnectedRules(context.Background(), link+"?ref=feature%2Fx", connection, "token"); err != nil {
				t.Fatal(err)
			}
			ambiguous = true
			if _, _, err := downloadConnectedRules(context.Background(), link, connection, "token"); err == nil || !strings.Contains(err.Error(), "more than one") {
				t.Fatal("ambiguous source accepted", err)
			}
		})
	}
}

func TestConnectionSaveFailurePreservesCredential(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission failure requires an unprivileged user")
	}
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/user") {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write([]byte(sourceRulesA))
	}))
	defer server.Close()
	store := connectionTestStore(t)
	link := server.URL + "/org/policy/-/blob/main/rules.yaml"
	c, err := store.Save(context.Background(), ConnectionInput{Connection: Connection{Name: "Private", Provider: "gitlab", ServerURL: server.URL}, Token: "original"}, link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store.Root, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(store.Root, 0700)
	c.Name = "Replacement"
	if _, err := store.Save(context.Background(), ConnectionInput{Connection: c, Token: "replacement"}, link); err == nil {
		t.Fatal("write failure expected")
	}
	token, _ := store.credential(c)
	if token != "original" {
		t.Fatal("previous token replaced")
	}
	prior, _ := store.Get(c.ID)
	if prior.Name != "Private" {
		t.Fatal("previous metadata replaced")
	}
}

func TestConnectionCancellationDuringProfileLookupPreservesSavedConnection(t *testing.T) {
	for _, provider := range []string{"github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			var stall atomic.Bool
			profileStarted := make(chan struct{})
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/user") {
					if stall.Load() {
						close(profileStarted)
						<-r.Context().Done()
						return
					}
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_, _ = w.Write([]byte(sourceRulesA))
			}))
			defer server.Close()
			store := connectionTestStore(t)
			link := server.URL + "/org/policy/blob/main/rules.yaml"
			if provider == "gitlab" {
				link = server.URL + "/org/policy/-/blob/main/rules.yaml"
			}
			original, err := store.Save(context.Background(), ConnectionInput{Connection: Connection{Name: "Original", Provider: provider, ServerURL: server.URL}, Token: "original-token"}, link)
			if err != nil {
				t.Fatal("file-only token was rejected after profile denial", err)
			}
			replacement := original
			replacement.Name = "Replacement"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stall.Store(true)
			done := make(chan error, 1)
			go func() {
				_, err := store.Save(ctx, ConnectionInput{Connection: replacement, Token: "replacement-token"}, link)
				done <- err
			}()
			select {
			case <-profileStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("replacement never reached optional account lookup")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Error("canceled connection save succeeded", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("canceled connection save did not finish")
			}
			if current, err := store.Get(original.ID); err != nil || current != original {
				t.Error("canceled save changed connection metadata", current, err)
			}
			if token, err := store.credential(original); err != nil || token != "original-token" {
				t.Error("canceled save changed stored credential", err)
			}
			stall.Store(false)
			if _, err := store.Save(context.Background(), ConnectionInput{Connection: replacement, Token: "replacement-token"}, link); err != nil {
				t.Fatal("profile denial prevented a live replacement", err)
			}
		})
	}
}

func TestConnectionLinkParsingKeepsRepositoryAndAPIPaths(t *testing.T) {
	c := Connection{Provider: "github", ServerURL: "https://github.com", CredentialType: "bearer"}
	cases := []struct {
		link string
		want []string
	}{
		{"https://github.com/o/raw/raw/main/a/rules.yaml", []string{"https://api.github.com/repos/o/raw/contents/a/rules.yaml?ref=main", "https://api.github.com/repos/o/raw/contents/rules.yaml?ref=main%2Fa"}},
		{"https://github.com/blob/r/blob/main/rules.yaml", []string{"https://api.github.com/repos/blob/r/contents/rules.yaml?ref=main"}},
		{"https://api.github.com/repos/o/r/contents/raw/a/b/rules.yaml", []string{"https://api.github.com/repos/o/r/contents/raw/a/b/rules.yaml"}},
	}
	for _, test := range cases {
		got, err := connectedRulesURLs(context.Background(), test.link, c, "")
		if err != nil || strings.Join(got, "\n") != strings.Join(test.want, "\n") {
			t.Fatalf("%s: %v %v", test.link, got, err)
		}
	}
}

func TestEnvironmentConnectionLeavesUnrelatedPublicLinkAnonymous(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "github")
	t.Setenv("OBSTUDIO_RULES_SERVER_URL", "https://github.com")
	t.Setenv("OBSTUDIO_RULES_TOKEN", "private-provider-token")
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("provider credential sent to unrelated file host")
		}
		_, _ = w.Write([]byte(sourceRulesA))
	}))
	defer server.Close()
	workspace := NewWorkspace(t.TempDir())
	if err := workspace.SetSource(SourceConfig{Mode: "remote", URL: server.URL + "/rules.yaml"}); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNewGitLabConnectionsRequirePAT(t *testing.T) {
	for _, kind := range []string{"bearer", "job-token"} {
		t.Run(kind, func(t *testing.T) {
			store := connectionTestStore(t)
			_, err := store.Save(context.Background(), ConnectionInput{Connection: Connection{
				Name: "Rules", Provider: "gitlab", ServerURL: "https://gitlab.example.test", CredentialType: kind,
			}, Token: "test-only-credential"}, "https://gitlab.example.test/org/policy/-/blob/main/rules.yaml")
			if err == nil || !strings.Contains(err.Error(), "personal access token") {
				t.Fatal(err)
			}
			items, err := store.List()
			if err != nil || len(items) != 0 || len(store.Secrets.(*testCredentials).values) != 0 {
				t.Fatal("rejected setup changed connections", items, err)
			}
		})
	}
}

func TestConnectionListIsolatesInvalidAndFutureRecords(t *testing.T) {
	store := connectionTestStore(t)
	c := Connection{ID: strings.Repeat("a", 32), Name: "Valid", Provider: "gitlab", ServerURL: "https://gitlab.example.test", CredentialType: "private-token"}
	data, _ := json.Marshal(c)
	if err := os.WriteFile(filepath.Join(store.Root, c.ID+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Root, strings.Repeat("b", 32)+".json"), []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	future := c
	future.ID = strings.Repeat("c", 32)
	future.CredentialType = "future-method"
	data, _ = json.Marshal(future)
	if err := os.WriteFile(filepath.Join(store.Root, future.ID+".json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	items, err := store.List()
	if err != nil || len(items) != 1 || items[0].ID != c.ID {
		t.Fatal("one invalid record hid valid connections", items, err)
	}
	if _, err := store.Get(future.ID); err == nil {
		t.Fatal("an explicitly selected unsupported connection was accepted")
	}
}

func TestConnectionDisplayNames(t *testing.T) {
	names := map[string]string{"first": "GitLab · gitlab.com", "second": "GitLab · gitlab.com 2"}
	if got := connectionDisplayName("GitLab · gitlab.com", "new", names); got != "GitLab · gitlab.com 3" {
		t.Fatal(got)
	}
	if got := connectionDisplayName("GitLab · gitlab.com", "second", names); got != names["second"] {
		t.Fatal("reconnect renamed a connection", got)
	}
	if got := connectionDisplayName(strings.Repeat("長", 60), "new", nil); len(got) > 120 || !json.Valid([]byte(`"`+got+`"`)) {
		t.Fatal("name exceeds the supported size or breaks UTF-8")
	}
}

func TestPrivateRepositoryDocumentsUseTheSavedConnection(t *testing.T) {
	for _, provider := range []string{"github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			header := "PRIVATE-TOKEN"
			value := "test-document-token"
			if provider == "github" {
				header, value = "Authorization", "Bearer "+value
			}
			server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(header) != value {
					w.WriteHeader(401)
					return
				}
				_, _ = w.Write([]byte("# Organization standard\nNever log credentials."))
			}))
			defer server.Close()
			link := server.URL + "/org/app/blob/main/README.md"
			if provider == "gitlab" {
				link = server.URL + "/org/app/-/blob/main/README.md?ref_type=heads"
			}
			store := connectionTestStore(t)
			saved, err := store.Save(context.Background(), ConnectionInput{Connection: Connection{Name: "Private repository", Provider: provider, ServerURL: server.URL}, Token: "test-document-token"}, link)
			if err != nil {
				t.Fatal(err)
			}
			workspace := NewWorkspace(t.TempDir())
			workspace.RepositoryConnections = store
			workspace.RemoteDocumentConverter = func(_ context.Context, _ string, source SourceDocument) (Conversion, error) {
				if source.Name != "README.md" || source.Format != "md" || strings.Contains(source.Content, "test-document-token") {
					t.Fatal(source)
				}
				return Conversion{Status: "needs_review", YAML: sourceRulesA, Coverage: ConversionCoverage{Completeness: "accounted"}}, nil
			}
			_ = workspace.SetSource(SourceConfig{Mode: "remote", URL: link, Connection: saved.ID, Agent: "codex"})
			doc, err := workspace.Resolve(context.Background())
			if err != nil || doc.YAML != sourceRulesA || doc.RulesSource.DocumentHash == "" {
				t.Fatal(doc, err)
			}
		})
	}
}
