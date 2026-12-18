package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/signalfx/obstudio/observer/internal/api"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/ruletest"
)

func rulesSetupFixture(t *testing.T) (*organizationrules.Workspace, *httptest.Server, organizationrules.Document) {
	t.Helper()
	w := organizationrules.NewWorkspace(t.TempDir())
	mux := http.NewServeMux()
	api.Register(mux, nil, w)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	failed, err := w.Load(context.Background(), organizationrules.LoadRequest{Required: true}, "")
	if err == nil {
		t.Fatal("fixture should need rules setup")
	}
	return w, server, failed
}

func saveRulesSetupFixture(t *testing.T, root string) {
	t.Helper()
	raw, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".obstudio"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, organizationrules.ProjectPath), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRulesSetupStartsOpensAndResumesSameStudio(t *testing.T) {
	w, server, failed := rulesSetupFixture(t)
	var starts, opens, polls, resolves int
	var opened string
	services := rulesSetupServices{
		ensureStudio: func(_ context.Context, root string) (string, error) {
			starts++
			if root != w.Root {
				t.Fatal(root)
			}
			return server.URL, nil
		},
		request: func(ctx context.Context, base, action string, input, result any) error {
			if action == "status" {
				polls++
				if polls == 3 {
					saveRulesSetupFixture(t, w.Root)
				}
			} else {
				resolves++
				if input.(organizationrules.LoadRequest).ExpectedStudioID != w.SetupStatus(server.URL).StudioID {
					t.Fatal("retry used the folder ID instead of the selected running instance")
				}
			}
			return requestRulesStudio(ctx, base, action, input, result)
		},
		open: func(target string) error { opens++; opened = target; return nil }, pollDelay: time.Millisecond,
	}
	var output bytes.Buffer
	doc, err := resolveRulesWithSetup(context.Background(), w.Root, "", organizationrules.LoadRequest{Required: true}, failed, rulesSetupOptions{timeout: time.Second, output: &output}, services)
	if err != nil || !doc.Exists || doc.Setup.Status != "ready" || starts != 1 || opens != 1 || resolves != 1 {
		t.Fatal(err, doc.Setup, starts, opens, resolves)
	}
	if !strings.HasPrefix(opened, server.URL+"/?tab=rules&setup=source&studio=") || !strings.Contains(output.String(), "Resuming") {
		t.Fatal(opened, output.String())
	}
	if _, err := os.Stat(doc.Path); err != nil {
		t.Fatal("no execution copy", err)
	}
}

func TestRulesSetupExistingStudioAndBrowserFallback(t *testing.T) {
	for _, noBrowser := range []bool{false, true} {
		t.Run(map[bool]string{true: "link-only", false: "browser-unavailable"}[noBrowser], func(t *testing.T) {
			w, server, failed := rulesSetupFixture(t)
			services := defaultRulesSetupServices()
			services.pollDelay = time.Millisecond
			services.ensureStudio = func(context.Context, string) (string, error) { t.Fatal("restarted explicit Studio"); return "", nil }
			opens, polls := 0, 0
			services.open = func(string) error { opens++; return errors.New("no browser") }
			services.request = func(ctx context.Context, base, action string, input, result any) error {
				polls++
				if polls == 2 {
					saveRulesSetupFixture(t, w.Root)
				}
				return requestRulesStudio(ctx, base, action, input, result)
			}
			var output bytes.Buffer
			doc, err := resolveRulesWithSetup(context.Background(), w.Root, server.URL, organizationrules.LoadRequest{Required: true, ExpectedStudioID: w.SetupStatus(server.URL).StudioID}, failed, rulesSetupOptions{timeout: time.Second, noBrowser: noBrowser, output: &output}, services)
			if err != nil || !doc.Exists || opens != map[bool]int{true: 0, false: 1}[noBrowser] || !strings.Contains(output.String(), server.URL) {
				t.Fatal(doc, err, opens, output.String())
			}
		})
	}
}

func TestRulesSetupReturnsResolveFailureWithoutSetup(t *testing.T) {
	for _, initiallyConfigured := range []bool{true, false} {
		for _, transportFailure := range []bool{true, false} {
			name := fmt.Sprintf("configured=%t/transport=%t", initiallyConfigured, transportFailure)
			t.Run(name, func(t *testing.T) {
				w, server, failed := rulesSetupFixture(t)
				polls, resolves, opens := 0, 0, 0
				resolveErr := errors.New("rules service unavailable")
				services := rulesSetupServices{
					pollDelay: time.Millisecond,
					open:      func(string) error { opens++; return nil },
					request: func(_ context.Context, _, action string, _, result any) error {
						if action == "status" {
							polls++
							if polls > 2 || (initiallyConfigured && polls > 1) {
								t.Fatal("kept polling after a terminal resolve failure")
							}
							status := w.SetupStatus(server.URL)
							if initiallyConfigured || polls == 2 {
								status.Status = "configured"
								status.LastFailure = nil
							}
							*result.(*organizationrules.Setup) = status
							return nil
						}
						resolves++
						if transportFailure {
							return resolveErr
						}
						return nil // No rules or setup information in the response.
					},
				}
				_, err := resolveRulesWithSetup(context.Background(), w.Root, server.URL, organizationrules.LoadRequest{Required: true}, failed, rulesSetupOptions{timeout: time.Second, output: &bytes.Buffer{}}, services)
				if transportFailure {
					if !errors.Is(err, resolveErr) {
						t.Fatalf("lost resolve error: %v", err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "no completed rules setup") {
					t.Fatalf("accepted incomplete response: %v", err)
				}
				wantOpens := 1
				if initiallyConfigured {
					wantOpens = 0
				}
				if resolves != 1 || opens != wantOpens {
					t.Fatal("unexpected retry or browser open", resolves, opens)
				}
			})
		}
	}
}

func TestRulesSetupRemoteAccessRepairDoesNotRefetchWhileWaiting(t *testing.T) {
	w, server, _ := rulesSetupFixture(t)
	raw, err := os.ReadFile(commandRulesFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	var allowed atomic.Bool
	var requests atomic.Int32
	remote := ruletest.NewServer(t, http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		if !allowed.Load() {
			out.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = out.Write(raw)
	}))
	defer remote.Close()
	cfg := organizationrules.SourceConfig{Mode: "remote", URL: remote.URL + "/rules.yaml"}
	if err := w.SetSource(cfg); err != nil {
		t.Fatal(err)
	}
	failed, err := w.Load(context.Background(), organizationrules.LoadRequest{Required: true}, "")
	if err == nil || requests.Load() != 1 {
		t.Fatal(err, requests.Load())
	}
	services := defaultRulesSetupServices()
	services.pollDelay = time.Millisecond
	opens, polls := 0, 0
	services.open = func(target string) error {
		opens++
		if !strings.Contains(target, "setup=connection") {
			t.Fatal(target)
		}
		return nil
	}
	services.request = func(ctx context.Context, base, action string, input, result any) error {
		if action == "status" {
			polls++
			if polls < 4 && requests.Load() != 1 {
				t.Fatal("polling fetched remote rules", requests.Load())
			}
			if polls == 4 {
				allowed.Store(true)
				if _, err := w.SelectSource(ctx, cfg, server.URL); err != nil {
					t.Fatal(err)
				}
			}
		}
		return requestRulesStudio(ctx, base, action, input, result)
	}
	doc, err := resolveRulesWithSetup(context.Background(), w.Root, server.URL, organizationrules.LoadRequest{Required: true}, failed, rulesSetupOptions{timeout: time.Second, output: &bytes.Buffer{}}, services)
	if err != nil || !doc.Exists || opens != 1 || requests.Load() != 3 {
		t.Fatal(err, doc.Setup, opens, requests.Load())
	}
}

func TestRulesSetupRejectsOtherFoldersAndChangedInstances(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{true: "instance-changed", false: "wrong-folder"}[changed], func(t *testing.T) {
			w, server, failed := rulesSetupFixture(t)
			services := defaultRulesSetupServices()
			services.ensureStudio = func(context.Context, string) (string, error) { return server.URL, nil }
			services.open = func(string) error {
				if !changed {
					t.Fatal("opened wrong Studio")
				}
				return nil
			}
			polls := 0
			services.pollDelay = time.Millisecond
			services.request = func(ctx context.Context, base, action string, input, result any) error {
				if action != "status" {
					t.Fatal("resolved rules from changed Studio")
				}
				err := requestRulesStudio(ctx, base, action, input, result)
				polls++
				if changed && polls > 1 {
					result.(*organizationrules.Setup).StudioID = "replacement"
				}
				return err
			}
			root := t.TempDir()
			if changed {
				root = w.Root
			}
			_, err := resolveRulesWithSetup(context.Background(), root, "", organizationrules.LoadRequest{Required: true}, failed, rulesSetupOptions{timeout: time.Second, output: &bytes.Buffer{}}, services)
			if err == nil {
				t.Fatal("accepted unrelated Studio")
			}
		})
	}
}

func TestRulesSetupCancellationAndStartupFailure(t *testing.T) {
	w, server, failed := rulesSetupFixture(t)
	services := defaultRulesSetupServices()
	services.ensureStudio = func(context.Context, string) (string, error) { return "", errors.New("startup failed") }
	services.open = func(string) error { t.Fatal("opened after failed startup"); return nil }
	if _, err := resolveRulesWithSetup(context.Background(), w.Root, "", organizationrules.LoadRequest{Required: true}, failed, rulesSetupOptions{timeout: time.Second, output: &bytes.Buffer{}}, services); err == nil || !strings.Contains(err.Error(), "startup failed") {
		t.Fatal(err)
	}
	services.open = func(string) error { return nil }
	services.pollDelay = time.Millisecond
	_, err := resolveRulesWithSetup(context.Background(), w.Root, server.URL, organizationrules.LoadRequest{Required: true}, failed, rulesSetupOptions{timeout: 15 * time.Millisecond, output: &bytes.Buffer{}}, services)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = resolveRulesWithSetup(ctx, w.Root, server.URL, organizationrules.LoadRequest{Required: true}, failed, rulesSetupOptions{timeout: time.Second, output: &bytes.Buffer{}}, services)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRulesResolveSetupFlagsPreserveNoninteractivePaths(t *testing.T) {
	for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TF_BUILD", "JENKINS_URL", "BUILD_BUILDID"} {
		t.Setenv(key, "")
	}
	t.Setenv("CI", "true")
	if _, err := runRulesCommand(t, "rules", "resolve", "--setup", "--project", t.TempDir()); err == nil || !strings.Contains(err.Error(), "interactive") {
		t.Fatal(err)
	}
	if _, err := runRulesCommand(t, "rules", "resolve", "--required", "--project", t.TempDir()); err == nil {
		t.Fatal("required CI unexpectedly passed")
	}
	t.Setenv("CI", "false")
	if _, err := runRulesCommand(t, "rules", "resolve", "--no-browser"); err == nil {
		t.Fatal("accepted no-browser without setup")
	}
	project := t.TempDir()
	saveRulesSetupFixture(t, project)
	if doc, err := runRulesCommand(t, "rules", "resolve", "--required", "--setup", "--project", project); err != nil || doc["exists"] != true {
		t.Fatal(doc, err)
	}
	if doc, err := runRulesCommand(t, "rules", "resolve", "--setup", "--project", t.TempDir()); err != nil || doc["exists"] != false {
		t.Fatal(doc, err)
	}
}

func TestRulesResolveSetupRejectsEachCIEnvironment(t *testing.T) {
	keys := []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TF_BUILD", "JENKINS_URL", "BUILD_BUILDID"}
	for _, key := range keys {
		t.Setenv(key, "")
	}
	project := t.TempDir()
	saveRulesSetupFixture(t, project)
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "true")
			if _, err := runRulesCommand(t, "rules", "resolve", "--required", "--setup", "--project", project); err == nil || !strings.Contains(err.Error(), "interactive") {
				t.Fatal("accepted interactive setup in CI", err)
			}
			if doc, err := runRulesCommand(t, "rules", "resolve", "--required", "--project", project); err != nil || doc["exists"] != true {
				t.Fatal("CI could not resolve configured rules", doc, err)
			}
		})
	}
}
