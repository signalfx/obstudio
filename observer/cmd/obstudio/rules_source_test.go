package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/signalfx/obstudio/observer/internal/api"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func sourceCommandGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Rules test", "GIT_AUTHOR_EMAIL=rules@localhost", "GIT_COMMITTER_NAME=Rules test", "GIT_COMMITTER_EMAIL=rules@localhost")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(raw))
	}
	return string(bytes.TrimSpace(raw))
}

func TestRulesSetupCommandsUseSelectedStudio(t *testing.T) {
	w := organizationrules.NewWorkspace(t.TempDir())
	mux := http.NewServeMux()
	api.Register(mux, nil, w)
	server := httptest.NewServer(mux)
	defer server.Close()
	status, err := runRulesCommand(t, "rules", "status", "--studio-url", server.URL)
	if err != nil || status["status"] != "not_configured" || status["studioFolder"] != w.Root {
		t.Fatal(status, err)
	}
	id := status["studioId"].(string)
	if _, err := runRulesCommand(t, "rules", "resolve", "--studio-url", server.URL, "--required", "--expected-studio", id); err == nil {
		t.Fatal("required rules passed without setup")
	}
	data, _ := os.ReadFile(commandRulesFixture(t))
	if err := os.MkdirAll(filepath.Join(w.Root, ".obstudio"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Root, organizationrules.ProjectPath), data, 0600); err != nil {
		t.Fatal(err)
	}
	doc, err := runRulesCommand(t, "rules", "resolve", "--studio-url", server.URL, "--required", "--expected-studio", id)
	if err != nil || doc["yaml"] != string(data) || doc["setup"].(map[string]any)["status"] != "ready" {
		t.Fatal(doc, err)
	}
	if _, err := runRulesCommand(t, "rules", "resolve", "--studio-url", server.URL, "--expected-studio", "wrong"); err == nil {
		t.Fatal("accepted different Studio")
	}
	if _, err := runRulesCommand(t, "rules", "status", "--studio-url", server.URL, "--project", t.TempDir()); err == nil {
		t.Fatal("accepted ambiguous Studio selection")
	}
	if _, err := runRulesCommand(t, "rules", "status", "--studio-url", "https://remote.example"); err == nil {
		t.Fatal("accepted nonlocal credential handoff")
	}
}

func TestRulesModelFlagsAndSourcePersistence(t *testing.T) {
	project := t.TempDir()
	args := []string{"rules", "source", "--project", project, "--mode", "remote", "--provider", "confluence", "--url", "https://docs.example.test/pages/123", "--agent", "claude-code", "--model", "chosen", "--effort", "high"}
	if result, err := runRulesCommand(t, args...); err != nil || (result["model"] != "chosen" || result["effort"] != "high") {
		t.Fatal(result, err)
	}
	if result, err := runRulesCommand(t, "rules", "source", "--project", project); err != nil || (result["model"] != "chosen" || result["effort"] != "high") {
		t.Fatal(result, err)
	}
	args = args[:len(args)-4]
	if result, err := runRulesCommand(t, args...); err != nil || (result["model"] != nil || result["effort"] != nil) {
		t.Fatal("default was not restored", result, err)
	}
	if _, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "local", "--model", "chosen"); err == nil {
		t.Fatal("local file accepted a conversion model")
	}
	if _, err := runRulesCommand(t, "rules", "models", "--agent", "unsupported"); err == nil {
		t.Fatal("unknown model provider accepted")
	}
	if _, err := runRulesCommand(t, "rules", "convert", "missing-file", "--agent", "codex", "--model=--unsafe"); err == nil || err.Error() != "choose a valid coding-agent model" {
		t.Fatal("model not validated before document access", err)
	}
}

func TestRulesLocalImportPreservesRulesWhenSourceLockFails(t *testing.T) {
	project := t.TempDir()
	fixture := commandRulesFixture(t)
	if _, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "local", "--file", fixture); err != nil {
		t.Fatal(err)
	}
	paths := []string{organizationrules.ProjectPath, ".obstudio/rules-origin.json", organizationrules.SourceConfigPath}
	before := map[string][]byte{}
	for _, name := range paths {
		data, err := os.ReadFile(filepath.Join(project, name))
		if err != nil {
			t.Fatal(err)
		}
		before[name] = data
	}
	lock := filepath.Join(project, ".obstudio", "rules-source.lock")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	updated := filepath.Join(t.TempDir(), "updated.yaml")
	if err := os.WriteFile(updated, append(append([]byte{}, before[organizationrules.ProjectPath]...), []byte("\n# Updated rules\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "local", "--file", updated); err == nil {
		t.Fatal("invalid source lock was accepted")
	}
	for _, name := range paths {
		data, err := os.ReadFile(filepath.Join(project, name))
		if err != nil || !bytes.Equal(data, before[name]) {
			t.Fatalf("failed source command changed %s: %s, %v", name, data, err)
		}
	}
}

func TestConfluenceRulesCommandsDoNotRequireAgent(t *testing.T) {
	data, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "123", "title": "Organization rules", "version": map[string]int{"number": 1}, "body": map[string]any{"storage": map[string]string{"value": "<ac:structured-macro ac:name=\"code\"><ac:plain-text-body><![CDATA[" + string(data) + "]]></ac:plain-text-body></ac:structured-macro>"}}})
	}))
	defer server.Close()
	t.Setenv("OBSTUDIO_CONFLUENCE_SERVER_URL", server.URL)
	project := t.TempDir()
	if _, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "remote", "--provider", "confluence", "--url", server.URL+"/pages/123"); err != nil {
		t.Fatal(err)
	}
	result, err := runRulesCommand(t, "rules", "resolve", "--project", project, "--required")
	if err != nil {
		t.Fatal(result, err)
	}
	yaml, ok := result["yaml"].(string)
	if !ok || !bytes.Equal(bytes.TrimSpace([]byte(yaml)), bytes.TrimSpace(data)) || reads.Load() != 1 {
		t.Fatal("rules command did not load YAML directly", result, reads.Load())
	}
}

func TestRulesStudioCommandPreservesServerErrors(t *testing.T) {
	for _, code := range []int{400, 403, 500} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(`{"error":"specific server failure"}`))
			}))
			defer server.Close()
			if _, err := runRulesCommand(t, "rules", "status", "--studio-url", server.URL); err == nil || err.Error() != "specific server failure" {
				t.Fatal(err)
			}
		})
	}
}

func TestRulesSourceCommandsLocalAndRemote(t *testing.T) {
	project := t.TempDir()
	fixture := commandRulesFixture(t)
	if _, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "local", "--file", fixture); err != nil {
		t.Fatal(err)
	}
	local, err := runRulesCommand(t, "rules", "resolve", "--project", project)
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	sourceCommandGit(t, repo, "init", "-q", "-b", "approved")
	data, _ := os.ReadFile(fixture)
	_ = os.WriteFile(filepath.Join(repo, "rules.yaml"), data, 0600)
	sourceCommandGit(t, repo, "add", "rules.yaml")
	sourceCommandGit(t, repo, "commit", "-qm", "Approved rules")
	if _, err = runRulesCommand(t, "rules", "source", "--project", project, "--mode", "remote", "--repository", repo, "--branch", "approved", "--path", "rules.yaml"); err != nil {
		t.Fatal(err)
	}
	remote, err := runRulesCommand(t, "rules", "resolve", "--project", project)
	if err != nil {
		t.Fatal(err)
	}
	if remote["hash"] != local["hash"] || remote["rulesSource"].(map[string]any)["rulesCommit"] != sourceCommandGit(t, repo, "rev-parse", "HEAD") {
		t.Fatal("source identity or content mismatch")
	}
	if remote["path"] == local["path"] {
		t.Fatal("commands reused an execution file")
	}
	updated := append(append([]byte{}, data...), []byte("\n# next approved revision\n")...)
	_ = os.WriteFile(filepath.Join(repo, "rules.yaml"), updated, 0600)
	sourceCommandGit(t, repo, "add", "rules.yaml")
	sourceCommandGit(t, repo, "commit", "-qm", "Update rules")
	if _, err = runRulesCommand(t, "rules", "validate", remote["path"].(string)); err != nil {
		t.Fatal("in-flight copy changed", err)
	}
	next, err := runRulesCommand(t, "rules", "resolve", "--project", project)
	if err != nil || next["hash"] == remote["hash"] {
		t.Fatal("new run missed approved update", err)
	}
	if _, err = runRulesCommand(t, "rules", "source", "--project", project, "--mode", "local"); err != nil {
		t.Fatal(err)
	}
	restored, err := runRulesCommand(t, "rules", "resolve", "--project", project)
	if err != nil || restored["hash"] != local["hash"] {
		t.Fatal("remote setup changed saved local file", err)
	}
}

func TestRulesSourceURLCommand(t *testing.T) {
	raw, _ := os.ReadFile(commandRulesFixture(t))
	var calls atomic.Int32
	server := ruletest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); _, _ = w.Write(raw) }))
	defer server.Close()
	project := t.TempDir()
	if _, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "remote", "--url", server.URL+"/rules.yaml"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("source command fetched before a run")
	}
	doc, err := runRulesCommand(t, "rules", "resolve", "--project", project)
	if err != nil || calls.Load() != 1 || doc["rulesSource"].(map[string]any)["url"] != server.URL+"/rules.yaml" {
		t.Fatal("URL source command failed", err, calls.Load(), doc)
	}
}

func TestRepositoryDocumentSourceCommandsKeepURLAgentAndModel(t *testing.T) {
	for _, provider := range []string{"github", "gitlab", "url"} {
		project := t.TempDir()
		link := "https://git.example.test/org/app/-/blob/main/README.md?ref_type=heads"
		result, err := runRulesCommand(t, "rules", "source", "--project", project, "--mode", "remote", "--provider", provider, "--url", link, "--agent", "claude-code", "--model", "selected-model")
		if err != nil || result["agent"] != "claude-code" || result["model"] != "selected-model" || result["url"] != link {
			t.Fatal(result, err)
		}
		loaded, err := runRulesCommand(t, "rules", "source", "--project", project)
		if err != nil || loaded["agent"] != "claude-code" || loaded["url"] != link {
			t.Fatal(loaded, err)
		}
	}
}

func TestCIBothRulesSources(t *testing.T) {
	candidate, protected, revision := basicCIFixture(t)
	raw, _ := os.ReadFile(filepath.Join(protected, "rules.yaml"))
	repo := t.TempDir()
	sourceCommandGit(t, repo, "init", "-q", "-b", "approved")
	_ = os.WriteFile(filepath.Join(repo, "rules.yaml"), raw, 0600)
	sourceCommandGit(t, repo, "add", "rules.yaml")
	sourceCommandGit(t, repo, "commit", "-qm", "Approved rules")
	w := organizationrules.NewWorkspace(protected)
	cfg := organizationrules.SourceConfig{Mode: "remote", Repository: repo, Branch: "approved", Path: "rules.yaml"}
	if err := w.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		cmd := newRulesCICmd()
		cmd.SetArgs([]string{"--candidate", candidate, "--protected-root", protected, "--revision", revision})
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		return cmd.ExecuteContext(context.Background())
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(protected, "organization-rules-ci.json"))
	var report organizationrules.CIGateReport
	if err := json.Unmarshal(data, &report); err != nil || report.RulesSource == nil || report.RulesSource.Mode != "remote" || report.RulesSource.RulesCommit != sourceCommandGit(t, repo, "rev-parse", "HEAD") {
		t.Fatal("CI omitted resolved remote identity", err)
	}
	_ = os.WriteFile(filepath.Join(repo, "rules.yaml"), append(raw, []byte("\n# updated approved rules\n")...), 0600)
	sourceCommandGit(t, repo, "add", "rules.yaml")
	sourceCommandGit(t, repo, "commit", "-qm", "New rules")
	if err := run(); err == nil {
		t.Fatal("submitted old report passed new remote rules")
	}
	if err := w.SetSource(organizationrules.SourceConfig{Mode: "local"}); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal("local CI no longer works", err)
	}
}

func TestCIGateReportKeepsEarlierReportProvenance(t *testing.T) {
	dir := t.TempDir()
	siblings := map[string][]byte{
		"otel-audit.json":           []byte(`{"organization_rules":{"rulesSource":{"mode":"local","path":"earlier.yaml"}}}`),
		"otel-verify.json":          []byte(`{"unfinished":`),
		"otel-instrumentation.json": []byte(`{"organization_rules":{"rulesSource":{"mode":"local","path":"earlier.yaml"}}}`),
	}
	for name, data := range siblings {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := &organizationrules.RulesSource{Mode: "remote", URL: "https://standards.example.test/rules.yaml"}
	ctx := context.WithValue(context.Background(), ciSourceKey{}, ciSourceSnapshot{Source: source})
	path := filepath.Join(dir, "organization-rules-ci.json")
	report := organizationrules.CIGateReport{Mode: "basic", Status: "FAIL"}
	if err := writeCISourceReport(ctx, path, report); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var actual organizationrules.CIGateReport
	if err := json.Unmarshal(raw, &actual); err != nil || actual.Status != report.Status ||
		actual.RulesSource == nil || actual.RulesSource.URL != source.URL {
		t.Fatalf("current report lost its status or rules origin: %s (%v)", raw, err)
	}
	for name, expected := range siblings {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, expected) {
			t.Errorf("earlier report %s changed: %v", name, err)
		}
	}
}
