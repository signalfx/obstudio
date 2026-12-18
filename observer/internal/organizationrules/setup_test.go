package organizationrules

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func TestRulesSetupOptionalRequiredAndLocal(t *testing.T) {
	w := NewWorkspace(t.TempDir())
	status := w.SetupStatus("http://127.0.0.1:43210")
	if status.Status != "not_configured" || status.StudioFolder != w.Root || !strings.Contains(status.UIURL, "setup=source&studio="+status.StudioID) {
		t.Fatal(status)
	}
	if _, err := os.Stat(w.RootPath(".obstudio/rules-runs")); !os.IsNotExist(err) {
		t.Fatal("status created a run")
	}
	optional, err := w.Load(context.Background(), LoadRequest{}, "")
	if err != nil || optional.Exists || optional.Setup.Status != "not_configured" {
		t.Fatal(optional, err)
	}
	required, err := w.Load(context.Background(), LoadRequest{Required: true}, "")
	if err == nil || required.Setup.Status != "not_configured" {
		t.Fatal(required, err)
	}
	if err := w.sourceWrite(ProjectPath, []byte(sourceRulesA)); err != nil {
		t.Fatal(err)
	}
	loaded, err := w.Load(context.Background(), LoadRequest{Required: true, ExpectedStudioID: status.StudioID}, "http://127.0.0.1:43210")
	if err != nil || !loaded.Exists || loaded.Setup.Status != "ready" || loaded.Path == w.RootPath(ProjectPath) {
		t.Fatal(loaded, err)
	}
	if err := w.sourceWrite(ProjectPath, []byte("rules: invalid")); err != nil {
		t.Fatal(err)
	}
	bad, err := w.Load(context.Background(), LoadRequest{}, "")
	if err == nil || bad.Setup.Status != "invalid_rules" || bad.Setup.UIPath != "" {
		t.Fatal(bad, err)
	}
	if err := w.sourceWrite(SourceConfigPath, []byte("{broken")); err != nil {
		t.Fatal(err)
	}
	bad, err = w.Load(context.Background(), LoadRequest{}, "")
	if err == nil || bad.Setup.Status != "invalid_source" {
		t.Fatal(bad, err)
	}
}

func TestRulesSetupDistinguishesInstancesSharingAFolder(t *testing.T) {
	root := t.TempDir()
	a, b := NewWorkspace(root), NewWorkspace(root)
	if a.SetupStatus("").StudioID != b.SetupStatus("").StudioID {
		t.Fatal("local command folder identity was not stable")
	}
	if a.SetupStatus("http://localhost:43210").StudioID == b.SetupStatus("http://localhost:43211").StudioID {
		t.Fatal("separate running Studios share an identity")
	}
	if a.SetupStatus("http://localhost:43210").StudioID != a.SetupStatus("http://127.0.0.1:43210").StudioID {
		t.Fatal("an address alias changed the running instance identity")
	}
}

func TestRulesSetupCommandIdentitySupportsFolderAliases(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "studio-alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skip("directory symlinks unavailable:", err)
	}
	a, b := NewWorkspace(root).SetupStatus(""), NewWorkspace(alias).SetupStatus("")
	if a.StudioID != b.StudioID || b.StudioFolder != alias || a.UIPath != "" || b.UIURL != "" {
		t.Fatal(a, b)
	}
}

func TestRulesSetupInvalidEnvironmentAndCredentialCategories(t *testing.T) {
	w := NewWorkspace(t.TempDir())
	cfg := SourceConfig{Mode: "remote", URL: "https://gitlab.example/org/policy/-/blob/main/rules.yaml"}
	if err := w.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "invalid-provider")
	if status := w.SetupStatus(""); status.Status != "invalid_source" {
		t.Fatal(status)
	}
	if doc, err := w.Load(context.Background(), LoadRequest{}, ""); err == nil || doc.Setup.Status != "invalid_source" {
		t.Fatal(doc, err)
	}
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "")
	t.Setenv("OBSTUDIO_RULES_CONNECTIONS_DIR", "relative")
	cfg.Connection = strings.Repeat("b", 32)
	if err := w.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	if doc, err := w.Load(context.Background(), LoadRequest{}, ""); err == nil || doc.Setup.Status != "needs_connection" {
		t.Fatal(doc, err)
	}
	store := connectionTestStore(t)
	c := Connection{ID: cfg.Connection, TokenEnv: "SETUP_BAD_TOKEN"}
	t.Setenv(c.TokenEnv, "invalid\ntoken")
	if _, err := store.credential(c); err == nil || failureCode(err) != "needs_credential" {
		t.Fatal(err)
	}
}

func TestRulesSetupRemoteRetryAndIdentity(t *testing.T) {
	var calls atomic.Int32
	var code atomic.Int32
	code.Store(401)
	server := ruletest.NewServer(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		rw.WriteHeader(int(code.Load()))
		_, _ = rw.Write([]byte(sourceRulesA))
	}))
	defer server.Close()
	w := NewWorkspace(t.TempDir())
	if err := w.SetSource(SourceConfig{Mode: "remote", URL: server.URL + "/rules.yaml"}); err != nil {
		t.Fatal(err)
	}
	status := w.SetupStatus(server.URL)
	if status.Status != "configured" || calls.Load() != 0 {
		t.Fatal(status, calls.Load())
	}
	wrong, err := w.Load(context.Background(), LoadRequest{ExpectedStudioID: NewWorkspace(t.TempDir()).SetupStatus("").StudioID}, server.URL)
	if err == nil || wrong.Setup.Status != "studio_mismatch" || calls.Load() != 0 {
		t.Fatal(wrong, err, calls.Load())
	}
	for _, test := range []struct {
		http  int32
		state string
	}{{401, "access_denied"}, {403, "access_denied"}, {404, "not_found_or_denied"}, {503, "unavailable"}} {
		code.Store(test.http)
		doc, err := w.Load(context.Background(), LoadRequest{Required: true, ExpectedStudioID: status.StudioID}, server.URL)
		if err == nil || doc.Setup.Status != test.state {
			t.Fatal(test, doc, err)
		}
		status := w.SetupStatus(server.URL)
		if status.Status != "configured" || status.LastFailure == nil || status.LastFailure.Code != test.state {
			t.Fatal("failure state was lost")
		}
	}
	if _, err := os.Stat(w.RootPath(".obstudio/rules-runs")); !os.IsNotExist(err) {
		t.Fatal("failed attempts created run snapshots")
	}
	code.Store(200)
	loaded, err := w.Load(context.Background(), LoadRequest{Required: true, ExpectedStudioID: status.StudioID}, server.URL)
	if err != nil || loaded.Setup.Status != "ready" || loaded.Setup.LastFailure != nil || calls.Load() != 5 {
		t.Fatal(loaded, err, calls.Load())
	}
	code.Store(503)
	if raw, err := os.ReadFile(loaded.Path); err != nil || string(raw) != sourceRulesA || calls.Load() != 5 {
		t.Fatal("running snapshot changed or fetched again", err)
	}
	if _, err := w.Load(context.Background(), LoadRequest{Required: true}, server.URL); err == nil {
		t.Fatal("new failed run fell back to cache")
	}
	if strings.HasPrefix(w.SetupStatus("https://unrelated.example").UIURL, "https://unrelated.example") {
		t.Fatal("created nonlocal credential handoff")
	}
}

func TestRulesSetupEnvironmentRepairDoesNotPretendToRetestAccess(t *testing.T) {
	t.Setenv("OBSTUDIO_RULES_PROVIDER", "gitlab")
	t.Setenv("OBSTUDIO_RULES_TOKEN", "")
	server := ruletest.NewServer(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(403) }))
	defer server.Close()
	t.Setenv("OBSTUDIO_RULES_SERVER_URL", server.URL)
	w := NewWorkspace(t.TempDir())
	if err := w.SetSource(SourceConfig{Mode: "remote", URL: server.URL + "/api/v4/projects/1/repository/files/rules.yaml/raw?ref=main"}); err != nil {
		t.Fatal(err)
	}
	doc, err := w.Load(context.Background(), LoadRequest{}, "")
	if err == nil || doc.Setup.Status != "needs_credential" || doc.Setup.CredentialEnvironment != "OBSTUDIO_RULES_TOKEN" {
		t.Fatal(doc, err)
	}
	t.Setenv("OBSTUDIO_RULES_TOKEN", "fixture-token")
	status := w.SetupStatus("")
	if status.Status != "configured" || status.LastFailure == nil || status.LastFailure.Code != "needs_credential" {
		t.Fatal(status)
	}
	doc, err = w.Load(context.Background(), LoadRequest{}, "")
	if err == nil || doc.Setup.Status != "access_denied" {
		t.Fatal(doc, err)
	}
}

func TestRulesSourceFailedSelectionRestoresMissingSettings(t *testing.T) {
	w := NewWorkspace(t.TempDir())
	server := ruletest.NewServer(t, http.NotFoundHandler())
	defer server.Close()
	doc, err := w.SelectSource(context.Background(), SourceConfig{Mode: "remote", URL: server.URL + "/rules.yaml"}, server.URL)
	if err != nil || doc.SourceError == "" || doc.Diagnostics == nil {
		t.Fatal(doc, err)
	}
	if _, err := os.Stat(w.RootPath(SourceConfigPath)); !os.IsNotExist(err) {
		t.Fatal("failed selection created settings", err)
	}
}

func TestRulesSetupConnectionRepair(t *testing.T) {
	store := connectionTestStore(t)
	w := NewWorkspace(t.TempDir())
	w.RepositoryConnections = store
	id := strings.Repeat("a", 32)
	cfg := SourceConfig{Mode: "remote", URL: "https://gitlab.example/org/policy/-/blob/main/rules.yaml", Connection: id}
	if err := w.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	if got := w.SetupStatus(""); got.Status != "needs_connection" {
		t.Fatal(got)
	}
	c := Connection{ID: id, Name: "Rules", Provider: "gitlab", ServerURL: "https://gitlab.example", CredentialType: "private-token"}
	if err := os.MkdirAll(store.Root, 0700); err != nil {
		t.Fatal(err)
	}
	write := func() {
		raw, _ := json.Marshal(c)
		if err := os.WriteFile(filepath.Join(store.Root, id+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	doc, err := w.Load(context.Background(), LoadRequest{}, "")
	if err == nil || doc.Setup.Status != "needs_credential" || doc.Setup.UIPath != "" {
		t.Fatal(doc, err)
	}
	c.TokenEnv = "STUDIO_SETUP_TEST_TOKEN"
	t.Setenv(c.TokenEnv, "")
	write()
	status := w.SetupStatus("")
	if status.Status != "needs_credential" || status.CredentialEnvironment != c.TokenEnv {
		t.Fatal(status)
	}
	raw, _ := json.Marshal(status)
	if strings.Contains(string(raw), "secret-value") {
		t.Fatal("credential in setup response")
	}
}

func TestPlainURLStatusIgnoresRepositoryCredentials(t *testing.T) {
	for _, provider := range []string{"unsupported-provider", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("OBSTUDIO_RULES_PROVIDER", provider)
			t.Setenv("OBSTUDIO_RULES_SERVER_URL", "https://standards.example")
			t.Setenv("OBSTUDIO_RULES_TOKEN", "")
			workspace := NewWorkspace(t.TempDir())
			if err := workspace.SetSource(SourceConfig{Mode: "remote", Provider: "url", URL: "https://standards.example/rules.yaml"}); err != nil {
				t.Fatal(err)
			}
			status := workspace.SetupStatus("")
			if status.Status != "configured" || status.CredentialEnvironment != "" {
				t.Fatalf("anonymous URL required repository setup: %+v", status)
			}
		})
	}
}
