package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/confluenceauth"
)

const confluenceBody = `<h1>Telemetry</h1><table><tr><th>Attribute</th><th>Value</th></tr><tr><td>deployment.environment.name</td><td>production</td></tr></table><ul><li>Never log credentials</li></ul><p>Follow <a href="https://docs.example.test/privacy">privacy rules</a>.</p>`

func writePage(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "123", "title": "Organization telemetry", "version": map[string]int{"number": 7}, "body": map[string]any{"storage": map[string]string{"value": confluenceBody}}})
}
func documentTestStore(t *testing.T) *DocumentConnectionStore {
	return &DocumentConnectionStore{Root: t.TempDir(), Secrets: &testCredentials{values: map[string]string{}}}
}

func TestConfluenceAPITokensVerifySaveAndReadWithoutOAuth(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("scoped=%v", scoped), func(t *testing.T) {
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			reads, discoveries := 0, 0
			deny := false
			http.DefaultTransport = confluenceRoundTrip(func(r *http.Request) (*http.Response, error) {
				status, body := 200, ""
				if r.URL.Host == "org.atlassian.net" && r.URL.Path == "/_edge/tenant_info" {
					discoveries++
					if r.Header.Get("Authorization") != "" {
						t.Fatal("discovery received credentials")
					}
					body = `{"cloudId":"site-id"}`
				} else {
					reads++
					site := r.URL.Host == "org.atlassian.net" && r.URL.Path == "/wiki/api/v2/pages/123"
					gateway := r.URL.Host == "api.atlassian.com" && r.URL.Path == "/ex/confluence/site-id/wiki/api/v2/pages/123"
					if !site && !gateway {
						t.Fatalf("unexpected request %s", r.URL)
					}
					email, token, ok := r.BasicAuth()
					if !ok || email != "reader@example.com" {
						t.Fatal("API request did not use email and Basic authentication")
					}
					if deny || token != "api-token-canary" || scoped && site {
						status, body = 401, "api-token-canary"
					} else {
						if r.URL.Query().Get("body-format") != "storage" {
							t.Fatal(r.URL)
						}
						body = `{"id":"123","title":"Telemetry","version":{"number":7},"body":{"storage":{"value":"<p>Use JSON logs.</p>"}}}`
					}
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}, nil
			})
			store := documentTestStore(t)
			link := "https://org.atlassian.net/wiki/spaces/S/pages/123/Page"
			connection, source, err := store.ConnectAPIToken(context.Background(), link, " reader@example.com ", "api-token-canary", "")
			if err != nil || source.Version != 7 || connection.CredentialType != "api-token" {
				t.Fatalf("%+v %v", connection, err)
			}
			if (connection.CloudID != "") != scoped || connection.OAuthService != "" {
				t.Fatal(connection)
			}
			metadata, _ := os.ReadFile(filepath.Join(store.Root, connection.ID+".json"))
			if strings.Contains(string(metadata), "api-token-canary") || strings.Contains(string(metadata), "reader@example.com") {
				t.Fatal("credentials written to settings")
			}
			prior, _ := store.Secrets.Get(documentCredentialService, connection.ID)
			if _, err = store.Read(context.Background(), link, connection.ID); err != nil {
				t.Fatal(err)
			}
			wantDiscoveries, wantReads := 0, 2
			if scoped {
				wantDiscoveries, wantReads = 1, 3
			}
			if discoveries != wantDiscoveries || reads != wantReads {
				t.Fatal("verified endpoint was not reused", discoveries, reads)
			}
			deny = true
			if _, err = store.Read(context.Background(), link, connection.ID); err == nil || strings.Contains(err.Error(), "api-token-canary") {
				t.Fatal("credential rejection was not preserved", err)
			}
			if _, _, err = store.ConnectAPIToken(context.Background(), link, "reader@example.com", "replacement", connection.ID); err == nil {
				t.Fatal("saved a rejected replacement")
			}
			after, _ := store.Secrets.Get(documentCredentialService, connection.ID)
			if after != prior {
				t.Fatal("failed update replaced a working credential")
			}
			if _, err = store.Read(context.Background(), "https://other.atlassian.net/wiki/spaces/S/pages/123", connection.ID); err == nil {
				t.Fatal("credential used for another site")
			}
		})
	}
}

func TestConfluenceAPITokenRejectsInvalidDestinationsAndInputs(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = confluenceRoundTrip(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("invalid input reached %s", r.URL)
		return nil, errors.New("unexpected request")
	})
	for _, link := range []string{"http://org.atlassian.net/wiki/pages/123", "https://org.atlassian.net.evil.test/wiki/pages/123", "https://org.atlassian.net:8443/wiki/pages/123", "https://org.atlassian.net/other/pages/123", "https://docs.example.test/pages/123"} {
		if _, _, err := documentTestStore(t).ConnectAPIToken(context.Background(), link, "reader@example.com", "token", ""); err == nil {
			t.Fatal("accepted", link)
		}
	}
	for _, input := range []struct{ email, token string }{{"", "token"}, {"Display <reader@example.com>", "token"}, {"reader@example.com\r\nHeader: value", "token"}, {"reader@example.com", ""}, {"reader@example.com", "token\nvalue"}} {
		if _, _, err := documentTestStore(t).ConnectAPIToken(context.Background(), "https://org.atlassian.net/wiki/pages/123", input.email, input.token, ""); err == nil {
			t.Fatal("accepted invalid credentials")
		}
	}
}
func TestConfluencePageLinks(t *testing.T) {
	for _, suffix := range []string{"/spaces/ORG/pages/123/Telemetry", "/pages/viewpage.action?pageId=123", "/pages/123"} {
		server, id, err := confluencePage("https://docs.example.test/confluence" + suffix)
		if err != nil || server != "https://docs.example.test/confluence" || id != "123" {
			t.Fatalf("%s: %s %s %v", suffix, server, id, err)
		}
	}
	for _, link := range []string{"https://user:secret@docs.example.test/pages/123", "http://docs.example.test/pages/123", "https://docs.example.test/x/short", "https://docs.example.test/pages/../secret", "https://docs.example.test/pages/viewpage.action?pageId=x"} {
		if _, _, err := confluencePage(link); err == nil {
			t.Fatal(link)
		}
	}
}
func TestConfluencePATReadAndIsolation(t *testing.T) {
	calls := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer confluence-secret" {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path != "/confluence/rest/api/content/123" || r.URL.Query().Get("expand") != "body.storage,version" {
			t.Errorf("unexpected page request %s", r.URL)
		}
		writePage(w)
	}))
	defer provider.Close()
	store := documentTestStore(t)
	link := provider.URL + "/confluence/pages/viewpage.action?pageId=123"
	c, source, err := store.ConnectPAT(context.Background(), link, "confluence-secret", "")
	if err != nil {
		t.Fatal(err)
	}
	if source.Version != 7 || source.URL != link || source.Content != confluenceBody || source.Format != "html" {
		t.Fatal(source)
	}
	text, err := sourceText(source)
	if err != nil || !strings.Contains(text, "production") || !strings.Contains(text, "https://docs.example.test/privacy") {
		t.Fatal(text, err)
	}
	saved, _ := os.ReadFile(filepath.Join(store.Root, c.ID+".json"))
	if strings.Contains(string(saved), "confluence-secret") {
		t.Fatal("token in settings")
	}
	if _, err = store.Read(context.Background(), link, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Read(context.Background(), strings.Replace(link, "/confluence/", "/other/", 1), c.ID); err == nil {
		t.Fatal("cross-installation read accepted")
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	if _, _, err = store.ConnectPAT(context.Background(), link, "bad", c.ID); err == nil {
		t.Fatal("bad token accepted")
	}
	if _, err = store.Read(context.Background(), link, c.ID); err != nil {
		t.Fatal("failed update destroyed working token", err)
	}
	// A pre-existing repository client ignores the new subdirectory.
	parent := connectionTestStore(t)
	store.Root = filepath.Join(parent.Root, "documents")
	if err = store.persist(c, documentCredential{AccessToken: "confluence-secret"}); err != nil {
		t.Fatal(err)
	}
	if connections, err := parent.List(); err != nil || len(connections) != 0 {
		t.Fatal(connections, err)
	}
}
func TestConfluenceErrorsDoNotSaveCredentials(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 500, 302} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			destinationCalls := 0
			destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				destinationCalls++
				t.Error("followed credential redirect")
			}))
			defer destination.Close()
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", destination.URL)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "credential=confluence-secret")
			}))
			defer provider.Close()
			store := documentTestStore(t)
			_, _, err := store.ConnectPAT(context.Background(), provider.URL+"/pages/123", "confluence-secret", "")
			if err == nil || strings.Contains(err.Error(), "confluence-secret") || destinationCalls != 0 {
				t.Fatal(err)
			}
			connections, _ := store.List()
			if len(connections) != 0 {
				t.Fatal(connections)
			}
		})
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "<html>Sign in</html>") }))
	defer provider.Close()
	if _, _, err := documentTestStore(t).ConnectPAT(context.Background(), provider.URL+"/pages/123", "token", ""); err == nil {
		t.Fatal("converted login page")
	}
	if _, _, err := documentTestStore(t).ConnectPAT(context.Background(), "https://org.atlassian.net/wiki/spaces/S/pages/123", "token", ""); err == nil {
		t.Fatal("Cloud PAT accepted")
	}
}

type confluenceRoundTrip func(*http.Request) (*http.Response, error)

func (f confluenceRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func routeConfluenceCloud(t *testing.T, fn func(*http.Request) (int, string)) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = confluenceRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.atlassian.com" {
			code, body := fn(r)
			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: r}, nil
		}
		return original.RoundTrip(r)
	})
}
func TestConfluenceCloudSignInRefreshAndCancellation(t *testing.T) {
	var brokerID, challenge string
	polls, refreshes, reads := 0, 0, 0
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input map[string]string
		_ = json.NewDecoder(r.Body).Decode(&input)
		switch r.URL.Path {
		case "/start":
			brokerID = "broker-session"
			challenge = input["challenge"]
			_ = json.NewEncoder(w).Encode(map[string]string{"id": brokerID, "authorizationUrl": "https://auth.atlassian.com/authorize?state=broker-session"})
		case "/poll":
			if input["id"] != brokerID || confluenceauth.Challenge(input["verifier"]) != challenge {
				t.Error("poll proof mismatch")
			}
			polls++
			if polls == 1 {
				_, _ = io.WriteString(w, `{"status":"pending"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "complete", "token": confluenceauth.Token{AccessToken: "cloud-access", RefreshToken: "refresh-one", ExpiresIn: 3600, TokenType: "Bearer"}})
		case "/refresh":
			refreshes++
			if input["refresh_token"] != "refresh-one" {
				t.Error(input)
			}
			_ = json.NewEncoder(w).Encode(confluenceauth.Token{AccessToken: "new-access", RefreshToken: "refresh-two", ExpiresIn: 3600, TokenType: "Bearer"})
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer broker.Close()
	t.Setenv("OBSTUDIO_CONFLUENCE_OAUTH_URL", broker.URL)
	routeConfluenceCloud(t, func(r *http.Request) (int, string) {
		if r.URL.Path == "/oauth/token/accessible-resources" {
			return 200, `[{"id":"cloud-id","url":"https://org.atlassian.net","scopes":["read:page:confluence"]}]`
		}
		if r.URL.Path != "/ex/confluence/cloud-id/wiki/api/v2/pages/123" || r.URL.Query().Get("body-format") != "storage" {
			t.Error(r.URL)
		}
		reads++
		if reads > 1 && r.Header.Get("Authorization") != "Bearer new-access" {
			return 401, ""
		}
		page, _ := json.Marshal(map[string]any{"id": "123", "title": "Telemetry", "version": map[string]int{"number": 7}, "body": map[string]any{"storage": map[string]string{"value": confluenceBody}}})
		return 200, string(page)
	})
	sessions := &ConfluenceSignIns{}
	store := documentTestStore(t)
	ctx := context.Background()
	link := "https://org.atlassian.net/wiki/spaces/O/pages/123/Telemetry"
	start, err := sessions.Start(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := sessions.Poll(ctx, start.ID, store)
	if err != nil || pending.Status != "pending" {
		t.Fatal(pending, err)
	}
	complete, err := sessions.Poll(ctx, start.ID, store)
	if err != nil || complete.Status != "complete" || complete.Connection == nil {
		t.Fatal(complete, err)
	}
	if _, err = store.Read(ctx, link, complete.Connection.ID); err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 || reads != 3 {
		t.Fatal(refreshes, reads)
	}
	raw, _ := store.Secrets.Get(documentCredentialService, complete.Connection.ID)
	if !strings.Contains(raw, "refresh-two") {
		t.Fatal("refresh rotation not saved")
	}
	if _, err = sessions.Poll(ctx, start.ID, store); err == nil {
		t.Fatal("session reused")
	}
	start, err = sessions.Start(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	sessions.Cancel(start.ID)
	if _, err = sessions.Poll(ctx, start.ID, store); err == nil {
		t.Fatal("cancel ignored")
	}
}
func TestConfluenceRefreshFailureAndKeyringFailure(t *testing.T) {
	store := documentTestStore(t)
	store.Secrets = &testCredentials{values: map[string]string{}, fail: true}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writePage(w) }))
	defer provider.Close()
	if _, _, err := store.ConnectPAT(context.Background(), provider.URL+"/pages/123", "token", ""); err == nil {
		t.Fatal("keyring failure hidden")
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Fatal(list)
	}
	c := DocumentConnection{ID: strings.Repeat("a", 32), Provider: "confluence-cloud", Name: "Cloud", ServerURL: "https://org.atlassian.net/wiki", CloudID: "cloud-id", OAuthService: provider.URL}
	if _, err := refreshConfluence(context.Background(), c, documentCredential{AccessToken: "access", ExpiresAt: time.Now()}); err == nil {
		t.Fatal("refresh without grant accepted")
	}
	_, _, err := confluencePage("invalid")
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestConfluenceStorageReferencesStayUnfinished(t *testing.T) {
	issues := confluenceContentIssues(`<ac:structured-macro ac:name="include"><ac:parameter><ri:page ri:content-title="Privacy" /></ac:parameter></ac:structured-macro><ac:image><ri:attachment ri:filename="rules.png" /></ac:image>`, "html")
	if len(issues) < 3 {
		t.Fatal("missed included page or attachment", issues)
	}
	if issues := confluenceContentIssues(`<ac:structured-macro ac:name="expand"><ac:rich-text-body><p>Use JSON logs</p></ac:rich-text-body></ac:structured-macro>`, "html"); len(issues) != 0 {
		t.Fatal("readable macro incorrectly blocked", issues)
	}
}

func TestConfluenceCancelDuringSiteLookupPreventsCredentialSave(t *testing.T) {
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			_, _ = io.WriteString(w, `{"id":"remote-session","authorizationUrl":"https://auth.atlassian.com/authorize"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "complete", "token": confluenceauth.Token{AccessToken: "access", RefreshToken: "refresh", ExpiresIn: 3600, TokenType: "Bearer"}})
	}))
	defer broker.Close()
	t.Setenv("OBSTUDIO_CONFLUENCE_OAUTH_URL", broker.URL)
	entered, release := make(chan struct{}), make(chan struct{})
	routeConfluenceCloud(t, func(r *http.Request) (int, string) {
		if r.URL.Path == "/oauth/token/accessible-resources" {
			close(entered)
			<-release
			return 200, `[{"id":"cloud-id","url":"https://org.atlassian.net","scopes":["read:page:confluence"]}]`
		}
		return 200, `{"id":"123","title":"Telemetry","version":{"number":1},"body":{"storage":{"value":"<p>Use JSON logs</p>"}}}`
	})
	sessions := &ConfluenceSignIns{}
	store := documentTestStore(t)
	start, err := sessions.Start(context.Background(), "https://org.atlassian.net/wiki/spaces/O/pages/123/Page")
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { _, err := sessions.Poll(context.Background(), start.ID, store); result <- err }()
	<-entered
	cancelled := make(chan struct{})
	go func() { sessions.Cancel(start.ID); close(cancelled) }()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("cancel blocked on provider request")
	}
	close(release)
	if err = <-result; err == nil {
		t.Fatal("cancelled sign-in reported success")
	}
	if connections, _ := store.List(); len(connections) != 0 {
		t.Fatal("cancelled connection was persisted")
	}
}

func TestConfluenceListIsolatesCorruptAndFutureConnections(t *testing.T) {
	store := documentTestStore(t)
	c := DocumentConnection{ID: strings.Repeat("a", 32), Name: "valid", Provider: "confluence-datacenter", ServerURL: "https://docs.example.test"}
	if err := store.persist(c, documentCredential{AccessToken: "token"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.Root, strings.Repeat("b", 32)+".json"), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	future := c
	future.ID = strings.Repeat("c", 32)
	future.Provider = "future-provider"
	raw, _ := json.Marshal(future)
	if err := os.WriteFile(filepath.Join(store.Root, future.ID+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].ID != c.ID {
		t.Fatal(list, err)
	}
}

func TestConfluenceCloudRejectsWrongSiteWithoutSaving(t *testing.T) {
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			_, _ = io.WriteString(w, `{"id":"remote-session","authorizationUrl":"https://auth.atlassian.com/authorize"}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "complete", "token": confluenceauth.Token{AccessToken: "access", RefreshToken: "refresh", ExpiresIn: 3600, TokenType: "Bearer"}})
	}))
	defer broker.Close()
	t.Setenv("OBSTUDIO_CONFLUENCE_OAUTH_URL", broker.URL)
	routeConfluenceCloud(t, func(r *http.Request) (int, string) {
		if r.URL.Path != "/oauth/token/accessible-resources" {
			t.Error("requested a page from an unapproved site")
		}
		return 200, `[{"id":"other-id","url":"https://other.atlassian.net","scopes":["read:page:confluence"]}]`
	})
	sessions := &ConfluenceSignIns{}
	store := documentTestStore(t)
	start, err := sessions.Start(context.Background(), "https://org.atlassian.net/wiki/spaces/O/pages/123/Page")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sessions.Poll(context.Background(), start.ID, store); err == nil || !strings.Contains(err.Error(), "selected site") {
		t.Fatal(err)
	}
	if list, _ := store.List(); len(list) != 0 {
		t.Fatal("saved wrong-site connection", list)
	}
}

func TestConfluenceCloudRefreshesOnlyOnce(t *testing.T) {
	refreshes := 0
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		refreshes++
		_ = json.NewEncoder(w).Encode(confluenceauth.Token{AccessToken: "new-access", RefreshToken: "rotated", ExpiresIn: 3600, TokenType: "Bearer"})
	}))
	defer broker.Close()
	store := documentTestStore(t)
	c := DocumentConnection{ID: strings.Repeat("d", 32), Name: "Cloud", Provider: "confluence-cloud", ServerURL: "https://org.atlassian.net/wiki", CloudID: "cloud-id", OAuthService: broker.URL}
	if err := store.persist(c, documentCredential{AccessToken: "old-access", RefreshToken: "old-refresh", ExpiresAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	reads := 0
	routeConfluenceCloud(t, func(r *http.Request) (int, string) { reads++; return 401, "" })
	if _, err := store.Read(context.Background(), "https://org.atlassian.net/wiki/pages/123", c.ID); err == nil {
		t.Fatal("credential rejection hidden")
	}
	if reads != 1 || refreshes != 1 {
		t.Fatal("repeated refresh", reads, refreshes)
	}
}
