package organizationrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodeIdentityTracksUncommittedChangesAndIgnoresReports(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	first, commit, err := CodeIdentity(context.Background(), root)
	if err != nil || commit == "" {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	second, _, err := CodeIdentity(context.Background(), root)
	if err != nil || first == second {
		t.Fatal("untracked source not bound", err)
	}
	if err := MergeSection(filepath.Join(root, ".observe/otel-verify.json"), "test", fmt.Sprint(time.Now())); err != nil {
		t.Fatal(err)
	}
	third, _, err := CodeIdentity(context.Background(), root)
	if err != nil || second != third {
		t.Fatal("report invalidated code identity", err)
	}
}

func TestCodeIdentityBindsSymlinkContentsAndRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "target.go"), []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.go", filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	first, _, err := CodeIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(root, "target.go"), []byte("second"), 0600)
	second, _, err := CodeIdentity(context.Background(), root)
	if err != nil || first == second {
		t.Fatal("symlink target was not bound", err)
	}
	_ = os.Remove(filepath.Join(root, "linked.go"))
	outside := filepath.Join(t.TempDir(), "source.go")
	_ = os.WriteFile(outside, []byte("outside"), 0600)
	if err := os.Symlink(outside, filepath.Join(root, "linked.go")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CodeIdentity(context.Background(), root); err == nil {
		t.Fatal("unbound external source was accepted")
	}
}

func TestRuntimeCapturesFailuresAndRepair(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	bindings = runtimeSourceBindings(t, "../..", bindings)
	inventory.CodeHash = bindings.Code
	for _, broken := range []string{"", "resource", "span", "metric", "log"} {
		t.Run("broken_"+broken, func(t *testing.T) {
			plan := Plan(file, inventory, bindings)
			inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {GoPackage: "./internal/organizationrules/testdata/rawapp", Env: map[string]string{"OBSTUDIO_RULES_TEST_APP": "1", "BROKEN": broken}, ShutdownPath: "/shutdown"}}}
			for _, target := range []string{"app", "get-orders"} {
				inputs.Requests = append(inputs.Requests, RequestInput{Target: target, Case: "success", Method: "GET", Path: "/orders", ExpectedStatus: 200}, RequestInput{Target: target, Case: "server_error", Method: "GET", Path: "/orders?error=1", ExpectedStatus: 500})
			}
			path := filepath.Join(t.TempDir(), "otel-verify.json")
			persist := func(r Verification) error { return MergeSection(path, "organization_rules", r) }
			if err := RunChecks(context.Background(), "../..", &plan, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, persist); err != nil {
				t.Fatal(err)
			}
			plan.Finish(bindings)
			if broken == "" && plan.Status != "PASS" {
				t.Fatalf("correct application: %+v", plan)
			}
			if broken != "" && plan.Status != "FAIL" {
				t.Fatalf("broken %s: %+v", broken, plan)
			}
			for _, check := range plan.Checks {
				attempt := check.Attempts[0]
				if attempt.Capture == nil || !attempt.Capture.Complete {
					t.Fatalf("capture incomplete: %+v", attempt)
				}
				if len(attempt.Capture.Observations) != 3 {
					t.Fatal("lost raw signal evidence")
				}
				if attempt.Capture.Observations[0].AttributeTypes["http.response.status_code"] != "Int" || attempt.Capture.Observations[0].ResourceTypes["service.name"] != "Str" || attempt.Capture.Observations[2].BodyType != "Str" {
					t.Fatal("raw OTLP types were not preserved")
				}
			}
			// Repair a broken application and resume its existing check history.
			if broken != "" {
				inputs.Applications["app"] = ApplicationInput{GoPackage: "./internal/organizationrules/testdata/rawapp", Env: map[string]string{"OBSTUDIO_RULES_TEST_APP": "1"}, ShutdownPath: "/shutdown"}
				if err := RunChecks(context.Background(), "../..", &plan, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, persist); err != nil {
					t.Fatal(err)
				}
				plan.Finish(bindings)
				if plan.Status != "PASS" {
					t.Fatalf("repair did not close %s: %+v", broken, plan)
				}
				for _, c := range plan.Checks {
					if len(c.Attempts) != 2 {
						t.Fatal("resume lost attempt history")
					}
				}
			}
		})
	}
}

func TestRuntimeBlocksMissingInputsAndInterruption(t *testing.T) {
	f, i, b, _ := verificationFixture(t)
	b = runtimeSourceBindings(t, ".", b)
	i.CodeHash = b.Code
	plan := Plan(f, i, b)
	if err := RunChecks(context.Background(), ".", &plan, TestInputs{}, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1}, nil); err != nil {
		t.Fatal(err)
	}
	plan.Finish(b)
	if plan.Status != "BLOCKED" {
		t.Fatal("missing inputs passed")
	}
	for _, c := range plan.Checks {
		if c.Attempts[0].Reason == "" {
			t.Fatal("blocked without reason")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := captureRequest(ctx, ".", ApplicationInput{Command: []string{"missing-app"}, ShutdownPath: "/shutdown"}, RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: 200}, i.Routes[0], &i, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1})
	if err == nil {
		t.Fatal("interrupted capture succeeded")
	}
}

func TestTypedRuntimeKeepsWrittenRulesUnassessed(t *testing.T) {
	file := &File{Guidance: []Guidance{{ID: "G-REVIEW", Text: "Never disclose credentials", Review: "agent"}}}
	bindings := Bindings{Code: "code", Rules: "rules"}
	report := Plan(file, Inventory{Complete: true, CodeHash: "code"}, bindings)
	if err := RunChecks(context.Background(), t.TempDir(), &report, TestInputs{}, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1}, nil); err != nil {
		t.Fatal(err)
	}
	report.Finish(bindings)
	if report.Status != "BLOCKED" || len(report.Guidance) != 1 || report.Guidance[0].Status != "not_assessed" {
		t.Fatal("typed runtime supplied a written-rule review", report)
	}
}

func TestRuntimeLifecycleHelper(t *testing.T) {
	mode := os.Getenv("OBSTUDIO_RUNTIME_LIFECYCLE_HELPER")
	if mode == "" {
		return
	}
	if path := os.Getenv("ENVIRONMENT_FILE"); path != "" {
		data, err := json.Marshal(os.Environ())
		if err != nil || os.WriteFile(path, data, 0600) != nil {
			os.Exit(8)
		}
	}
	if path := os.Getenv("STARTED_FILE"); path != "" {
		if err := os.WriteFile(path, []byte("started"), 0600); err != nil {
			os.Exit(8)
		}
	}
	if mode == "exit-before-ready" {
		os.Exit(7)
	}
	if mode == "child" {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(8)
		}
		if err := os.WriteFile(os.Getenv("CHILD_ADDRESS_FILE"), []byte(listener.Addr().String()), 0600); err != nil {
			os.Exit(8)
		}
		_ = http.Serve(listener, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { os.Exit(0) }))
		os.Exit(0)
	}
	if mode == "child-holds-stdio" {
		child := exec.Command(os.Args[0], "-test.run=^TestRuntimeLifecycleHelper$")
		child.Env = append(os.Environ(), "OBSTUDIO_RUNTIME_LIFECYCLE_HELPER=child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			os.Exit(8)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/orders", func(w http.ResponseWriter, _ *http.Request) {
		if mode == "stalled-export" {
			endpoint := strings.TrimPrefix(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"), "http://")
			connection, err := net.Dial("tcp", endpoint)
			if err != nil {
				os.Exit(8)
			}
			_, _ = fmt.Fprintf(connection, "POST /v1/traces HTTP/1.1\r\nHost: localhost\r\nContent-Length: 10000\r\nContent-Type: application/json\r\n\r\n{")
			// Keep the exporter body unfinished until the verifier stops this process.
			go func() { _, _ = connection.Read(make([]byte, 1)); _ = connection.Close() }()
		}
		if mode == "wrong-status" {
			w.WriteHeader(418)
			return
		}
		if mode == "truncated-response" {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("short"))
			return
		}
		if mode == "delayed-accept" {
			w.Header().Set("Connection", "close")
		}
		w.WriteHeader(200)
	})
	mux.HandleFunc("/shutdown", func(w http.ResponseWriter, _ *http.Request) {
		if mode == "reject-flush" {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
		if mode == "success" || mode == "nonzero-exit" || mode == "delayed-accept" || mode == "retry-collector" {
			go func() {
				time.Sleep(20 * time.Millisecond)
				if mode == "nonzero-exit" {
					os.Exit(7)
				}
				os.Exit(0)
			}()
		}
	})
	address := "127.0.0.1:" + os.Getenv("PORT")
	listener, err := net.Listen("tcp", address)
	if err != nil {
		if mode == "retry-collector" {
			client := &http.Client{Timeout: 2 * time.Second}
			endpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") + "/v1/traces"
			response, err := client.Post(endpoint, "application/json", strings.NewReader("{"))
			if err == nil {
				response.Body.Close()
				if response.StatusCode == http.StatusBadRequest {
					_ = os.WriteFile(os.Getenv("REJECTED_FILE"), []byte("rejected"), 0600)
				}
			}
		}
		os.Exit(8)
	}
	if mode == "delayed-accept" {
		time.Sleep(1300 * time.Millisecond)
	}
	if err := http.Serve(listener, mux); err != nil {
		os.Exit(8)
	}
	os.Exit(0)
}

func TestRuntimeRejectsProtectedEnvironmentOverrides(t *testing.T) {
	for _, key := range []string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "otel_exporter_otlp_traces_endpoint", "Otel_Exporter_Otlp_Traces_Protocol", "otel_traces_sampler", "PORT", "port"} {
		t.Run(key, func(t *testing.T) {
			started := filepath.Join(t.TempDir(), "started")
			app := ApplicationInput{
				Command: []string{os.Args[0], "-test.run=^TestRuntimeLifecycleHelper$"}, ShutdownPath: "/shutdown",
				Env: map[string]string{"OBSTUDIO_RUNTIME_LIFECYCLE_HELPER": "success", "STARTED_FILE": started, "GORACE": "atexit_sleep_ms=0", key: "unexpected"},
			}
			_, err := captureRequest(context.Background(), t.TempDir(), app, RequestInput{Method: "GET", Path: "/orders", ExpectedStatus: 200}, Target{}, nil, RuntimeConfig{TimeoutSeconds: 2})
			if err == nil || !strings.Contains(err.Error(), "cannot override verifier telemetry settings or PORT") {
				t.Fatalf("protected setting reached application launch: %v", err)
			}
			if _, err := os.Stat(started); !os.IsNotExist(err) {
				t.Fatal("application started with a protected setting", err)
			}
		})
	}
}

func TestRuntimePreservesAllowedApplicationEnvironment(t *testing.T) {
	environment := filepath.Join(t.TempDir(), "environment.json")
	app := ApplicationInput{
		Command: []string{os.Args[0], "-test.run=^TestRuntimeLifecycleHelper$"}, ShutdownPath: "/shutdown",
		Env: map[string]string{"OBSTUDIO_RUNTIME_LIFECYCLE_HELPER": "success", "ENVIRONMENT_FILE": environment, "GORACE": "atexit_sleep_ms=0", "app_hint": "retained", "OTEL_SERVICE_NAME": "configured-service", "OTEL_RESOURCE_ATTRIBUTES": "deployment.environment.name=test"},
	}
	capture, err := captureRequest(context.Background(), t.TempDir(), app, RequestInput{Method: "GET", Path: "/orders", ExpectedStatus: 200}, Target{}, nil, RuntimeConfig{TimeoutSeconds: 2})
	if err != nil || !capture.Complete {
		t.Fatal("allowed application settings prevented capture", err)
	}
	data, err := os.ReadFile(environment)
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	actual := map[string]string{}
	for _, entry := range entries {
		key, value, _ := strings.Cut(entry, "=")
		actual[key] = value
	}
	for _, key := range []string{"app_hint", "OTEL_SERVICE_NAME", "OTEL_RESOURCE_ATTRIBUTES"} {
		if actual[key] != app.Env[key] {
			t.Fatalf("application setting %s changed: %q", key, actual[key])
		}
	}
	if !strings.HasPrefix(actual["OTEL_EXPORTER_OTLP_ENDPOINT"], "http://127.0.0.1:") || actual["OTEL_EXPORTER_OTLP_PROTOCOL"] != "http/protobuf" || actual["OTEL_TRACES_SAMPLER"] != "always_on" || actual["PORT"] == "" {
		t.Fatal("child did not receive verifier-owned telemetry settings", actual)
	}
}

func TestRuntimeLifecycleFailuresRemainIncompleteAndBounded(t *testing.T) {
	for _, mode := range []string{"success", "exit-before-ready", "wrong-status", "truncated-response", "reject-flush", "nonzero-exit", "stalled-export", "child-holds-stdio"} {
		t.Run(mode, func(t *testing.T) {
			childAddress := filepath.Join(t.TempDir(), "child-address")
			app := ApplicationInput{Command: []string{os.Args[0], "-test.run=^TestRuntimeLifecycleHelper$"}, ShutdownPath: "/shutdown", Env: map[string]string{"OBSTUDIO_RUNTIME_LIFECYCLE_HELPER": mode, "CHILD_ADDRESS_FILE": childAddress, "GORACE": "atexit_sleep_ms=0"}}
			type outcome struct {
				capture Capture
				err     error
			}
			done := make(chan outcome, 1)
			directory := t.TempDir()
			go func() {
				capture, err := captureRequest(context.Background(), directory, app, RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: 200}, Target{Service: "orders"}, nil, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1})
				done <- outcome{capture, err}
			}()
			var result outcome
			select {
			case result = <-done:
			case <-time.After(5 * time.Second):
				if data, err := os.ReadFile(childAddress); err == nil {
					client := &http.Client{Timeout: time.Second}
					if response, err := client.Get("http://" + string(data)); err == nil {
						response.Body.Close()
					}
				}
				t.Fatal("verifier waited past the configured run and cleanup deadline")
			}
			if mode == "success" {
				if result.err != nil || !result.capture.Complete {
					t.Fatal("successful flush did not complete", result)
				}
			} else if result.err == nil || result.capture.Complete {
				t.Fatal("incomplete lifecycle produced complete evidence", result)
			}
			wantReason := map[string]string{
				"exit-before-ready":  "exited before ready",
				"wrong-status":       "returned 418",
				"truncated-response": "read test response",
				"reject-flush":       "did not accept shutdown/flush",
				"nonzero-exit":       "without successful telemetry flush",
				"stalled-export":     "flush timed out",
				"child-holds-stdio":  "flush timed out",
			}[mode]
			if wantReason != "" && !strings.Contains(result.err.Error(), wantReason) {
				t.Fatalf("wrong lifecycle failure: %v, want %s", result.err, wantReason)
			}
			if mode == "child-holds-stdio" {
				data, err := os.ReadFile(childAddress)
				if err != nil {
					t.Fatal("child did not start", err)
				}
				deadline := time.Now().Add(time.Second)
				for {
					connection, err := net.DialTimeout("tcp", string(data), 200*time.Millisecond)
					if err != nil {
						break
					}
					connection.Close()
					if time.Now().After(deadline) {
						t.Fatal("application descendant survived verifier cleanup")
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
		})
	}
}

func runtimeSDKFixture(t *testing.T) string {
	t.Helper()
	files := map[string]string{}
	for _, name := range []string{"main.go", "go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join("testdata", "chi", name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(data)
	}
	return runtimeBuildFixture(t, files)
}

func runtimeSDKInputs(env map[string]string) TestInputs {
	inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {GoPackage: ".", Env: env}}}
	for _, target := range []string{"app", "get-orders"} {
		inputs.Requests = append(inputs.Requests, RequestInput{Target: target, Case: "success", Method: "GET", Path: "/orders/42", ExpectedStatus: 200}, RequestInput{Target: target, Case: "server_error", Method: "GET", Path: "/orders/42?error=1", ExpectedStatus: 500})
	}
	return inputs
}

func runtimeSourceBindings(t *testing.T, root string, bindings Bindings) Bindings {
	t.Helper()
	code, revision, err := CodeIdentity(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	bindings.Code, bindings.Commit = code, revision
	t.Logf("actual source root=%s codeHash=%s revision=%s", root, code, revision)
	return bindings
}

func TestTypedRuntimeBlocksSourceChangedSincePlanning(t *testing.T) {
	root := runtimeSDKFixture(t)
	file, inventory, bindings, _ := verificationFixture(t)
	inventory.Routes[0].Route = "/orders/{id}"
	bindings = runtimeSourceBindings(t, root, bindings)
	inventory.CodeHash = bindings.Code
	report := Plan(file, inventory, bindings)
	f := filepath.Join(root, "main.go")
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f, append(data, []byte("\n// changed after audit\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := RunChecks(context.Background(), root, &report, runtimeSDKInputs(nil), RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, nil); err != nil {
		t.Fatal(err)
	}
	report.Finish(bindings)
	if report.Status != "BLOCKED" {
		t.Fatalf("stale source produced %s", report.Status)
	}
	for _, check := range report.Checks {
		if len(check.Attempts) == 0 || !strings.Contains(check.Attempts[len(check.Attempts)-1].Reason, "changed since planning") {
			t.Fatal("source mismatch was not recorded", check)
		}
	}
}

func TestRuntimeResourceIdentityRequiresApplicationConfiguration(t *testing.T) {
	for _, test := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing_identity", map[string]string{"SOURCE_RESOURCE_MODE": "default_service"}, "FAIL"},
		{"declared_identity", map[string]string{"SOURCE_RESOURCE_MODE": "declared_resource", "OTEL_SERVICE_NAME": "orders", "OTEL_RESOURCE_ATTRIBUTES": "deployment.environment.name=test"}, "PASS"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := runtimeSDKFixture(t)
			file, inventory, bindings, _ := verificationFixture(t)
			inventory.Routes[0].Route = "/orders/{id}"
			bindings = runtimeSourceBindings(t, root, bindings)
			inventory.CodeHash = bindings.Code
			report := Plan(file, inventory, bindings)
			if err := RunChecks(context.Background(), root, &report, runtimeSDKInputs(test.env), RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, nil); err != nil {
				t.Fatal(err)
			}
			report.Finish(bindings)
			if report.Status != test.want {
				t.Fatalf("got %s, want %s", report.Status, test.want)
			}
		})
	}
}

func TestTypedRuntimeBlocksUnprovenContainerEvidence(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	root := runtimeBuildFixture(t, map[string]string{"go.mod": "module prebuilt-control\n\ngo 1.22.0\n", "main.go": "package main\nfunc main(){}\n"})
	bindings = runtimeSourceBindings(t, root, bindings)
	inventory.CodeHash = bindings.Code
	report := Plan(file, inventory, bindings)
	if err := RunChecks(context.Background(), root, &report, TestInputs{Applications: map[string]ApplicationInput{"app": {Command: []string{"unrelated-prebuilt-binary"}}}, Requests: []RequestInput{{Target: "app", Case: "success"}, {Target: "get-orders", Case: "success"}, {Target: "get-orders", Case: "server_error"}}}, RuntimeConfig{Isolation: "container", Sampling: "always_on", TimeoutSeconds: 1}, nil); err != nil {
		t.Fatal(err)
	}
	report.Finish(bindings)
	if report.Status != "BLOCKED" {
		t.Fatal("container prebuilt command produced proof", report.Status)
	}
	for _, check := range report.Checks {
		if len(check.Attempts) != 1 || check.Attempts[0].Capture != nil || !strings.Contains(check.Attempts[0].Reason, "verifier-owned source build") {
			t.Fatal("unproven container path was not explicitly blocked", check.ID)
		}
	}
}

func TestTypedRuntimeCancellationPreservesHistoryAndUnfinishedChecks(t *testing.T) {
	for _, test := range []struct {
		name        string
		env         map[string]string
		lastCheck   bool
		wantCheck   string
		wantSummary string
	}{
		{name: "completed_pass", wantCheck: "PASS", wantSummary: "BLOCKED"},
		{name: "completed_failure", env: map[string]string{"SOURCE_RESOURCE_MODE": "default_service"}, wantCheck: "FAIL", wantSummary: "FAIL"},
		{name: "final capture before input recheck", lastCheck: true, wantCheck: "PASS", wantSummary: "BLOCKED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := runtimeSDKFixture(t)
			file, inventory, bindings, _ := verificationFixture(t)
			inventory.Routes[0].Route = "/orders/{id}"
			bindings = runtimeSourceBindings(t, root, bindings)
			inventory.CodeHash = bindings.Code
			report := Plan(file, inventory, bindings)
			if test.lastCheck {
				report.Checks = report.Checks[:1]
			}
			for index := range report.Checks {
				check := &report.Checks[index]
				check.Attempts = []Attempt{{Bindings: bindings, Rule: check.Rule, Target: check.Target, Status: "PASS", Reason: "prior attempt"}}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var saved Verification
			writes := 0
			persist := func(value Verification) error {
				saved = value
				writes++
				if writes == 1 {
					cancel()
				}
				return nil
			}
			config := RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}
			err := RunChecks(ctx, root, &report, runtimeSDKInputs(test.env), config, persist)
			if !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation did not reach caller", err)
			}
			if writes != 2 || saved.Status != test.wantSummary {
				t.Fatalf("saved summary = %q in %d writes, want %q in 2 writes", saved.Status, writes, test.wantSummary)
			}
			if saved.ChecksStatus != test.wantSummary || !strings.Contains(saved.ChecksReason, "interrupted") {
				t.Fatalf("saved checks = %s (%s), want %s and interruption reason", saved.ChecksStatus, saved.ChecksReason, test.wantSummary)
			}
			for index, check := range saved.Checks {
				if len(check.Attempts) != 2 || check.Attempts[0].Reason != "prior attempt" {
					t.Fatal("lost prior attempt history", check.ID)
				}
				attempt := check.Attempts[1]
				if index == 0 {
					if attempt.Status != test.wantCheck || attempt.Capture == nil || !attempt.Capture.Complete {
						t.Fatalf("completed check status = %q, want %q with a complete capture: %s", attempt.Status, test.wantCheck, attempt.Reason)
					}
				} else if attempt.Status != "BLOCKED" || !strings.Contains(attempt.Reason, "interrupted") {
					t.Fatalf("unfinished check status = %q, want BLOCKED with interruption reason: %s", attempt.Status, attempt.Reason)
				}
			}
		})
	}
}

func TestTypedRuntimeCanceledRetryPreservesCurrentFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Bindings)
		want string
	}{
		{name: "same inputs", edit: func(*Bindings) {}, want: "FAIL"},
		{name: "changed test inputs", edit: func(b *Bindings) { b.TestInputs = "old" }, want: "BLOCKED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, inventory, bindings, _ := verificationFixture(t)
			report := Plan(file, inventory, bindings)
			failed := &report.Checks[0]
			previous := bindings
			tc.edit(&previous)
			failed.Attempts = []Attempt{{Bindings: previous, Rule: failed.Rule, Target: failed.Target, Status: "FAIL", Reason: "required attribute missing"}}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var saved Verification
			err := RunChecks(ctx, t.TempDir(), &report, TestInputs{}, RuntimeConfig{TimeoutSeconds: 1}, func(value Verification) error {
				saved = value
				return nil
			})
			if !errors.Is(err, context.Canceled) || saved.Status != tc.want {
				t.Fatalf("saved status = %q, error = %v, want %s and cancellation", saved.Status, err, tc.want)
			}
			if status, reason := saved.Checks[0].result(bindings); status != tc.want || (status == "FAIL" && reason != "required attribute missing") {
				t.Fatalf("retried check = %s (%s), want %s", status, reason, tc.want)
			}
			for _, check := range saved.Checks[1:] {
				if status, reason := check.result(bindings); status != "BLOCKED" || !strings.Contains(reason, "interrupted") {
					t.Fatalf("unfinished check %s = %s (%s)", check.ID, status, reason)
				}
			}
		})
	}
}

func TestTypedRuntimeCanceledRetryRejectsFailureFromChangedSource(t *testing.T) {
	root := runtimeSDKFixture(t)
	file, inventory, bindings, _ := verificationFixture(t)
	report := Plan(file, inventory, bindings)
	failed := &report.Checks[1]
	failed.Attempts = []Attempt{{Bindings: bindings, Rule: failed.Rule, Target: failed.Target, Status: "FAIL"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var saved Verification
	err := RunChecks(ctx, root, &report, TestInputs{}, RuntimeConfig{TimeoutSeconds: 1}, func(value Verification) error {
		saved = value
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || saved.Status != "BLOCKED" {
		t.Fatalf("saved status = %q, error = %v, want BLOCKED and cancellation", saved.Status, err)
	}
	if _, reason := saved.Checks[0].result(bindings); !strings.Contains(reason, "source changed") {
		t.Fatalf("expected a detected source mismatch, got %q", reason)
	}
	if status, _ := saved.Checks[1].result(bindings); status != "BLOCKED" {
		t.Fatalf("prior failure status = %s, want BLOCKED after source changed", status)
	}
}

type interruptedRuntimeInventory struct {
	testSourceAdapter
	cancel context.CancelFunc
}

func (s interruptedRuntimeInventory) Files(ctx context.Context, _ string) ([]string, error) {
	s.cancel()
	return nil, ctx.Err()
}

func TestRuntimeCanceledSourceScanStillRecognizesChangedRevision(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = WithSourceAdapter(ctx, interruptedRuntimeInventory{
		testSourceAdapter: testSourceAdapter{revision: "new"},
		cancel:            cancel,
	})
	_, reason, changed := runtimeSourceReason(ctx, t.TempDir(), Bindings{Commit: "old"}, nil)
	if !changed || reason != runtimeSourceChangedReason || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("source scan = %q, changed = %v, context = %v", reason, changed, ctx.Err())
	}
}

func TestRuntimeCanceledWithoutTypedChecksLeavesWrittenReviewPending(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report := Verification{Status: "BLOCKED"}
	err := RunChecks(ctx, t.TempDir(), &report, TestInputs{}, RuntimeConfig{TimeoutSeconds: 1}, func(Verification) error {
		t.Fatal("no typed runtime checks to save")
		return nil
	})
	if !errors.Is(err, context.Canceled) || report.ChecksStatus != "" {
		t.Fatalf("checks = %q, error = %v, want no runtime result and cancellation", report.ChecksStatus, err)
	}
}

func TestRuntimePersistsNonfiniteCaptureAsBlockedAndKeepsEveryAttempt(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	bindings = runtimeSourceBindings(t, "../..", bindings)
	inventory.CodeHash = bindings.Code
	report := Plan(file, inventory, bindings)
	for index := range report.Checks {
		report.Checks[index].Attempts = []Attempt{{Status: "PASS", Bindings: bindings, Reason: "prior attempt"}}
	}
	inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {GoPackage: "./internal/organizationrules/testdata/rawapp", Env: map[string]string{"BROKEN": "nonfinite"}, ShutdownPath: "/shutdown"}}}
	for _, target := range []string{"app", "get-orders"} {
		inputs.Requests = append(inputs.Requests, RequestInput{Target: target, Case: "success", Method: "GET", Path: "/orders", ExpectedStatus: 200}, RequestInput{Target: target, Case: "server_error", Method: "GET", Path: "/orders?error=1", ExpectedStatus: 500})
	}
	path := filepath.Join(t.TempDir(), "otel-verify.json")
	persisted := 0
	persist := func(value Verification) error { persisted++; return MergeSection(path, "organization_rules", value) }
	if err := RunChecks(context.Background(), "../..", &report, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, persist); err != nil {
		t.Fatal("invalid telemetry prevented a blocked report from being persisted", err)
	}
	report.Finish(bindings)
	if err := persist(report); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Organization Verification `json:"organization_rules"`
	}
	data, err := ReadReport(path)
	if err != nil || json.Unmarshal(data, &stored) != nil || stored.Organization.Status != "BLOCKED" || persisted != len(report.Checks)+1 {
		t.Fatal("incomplete stream lost its report or remaining checks", err)
	}
	for _, check := range stored.Organization.Checks {
		if len(check.Attempts) != 2 || check.Attempts[0].Reason != "prior attempt" || check.Attempts[1].Status != "BLOCKED" || check.Attempts[1].Capture == nil || check.Attempts[1].Capture.Rejected != 1 {
			t.Fatal("invalid stream lost history or became proof", check.ID)
		}
	}
}

func TestRuntimeRejectsMalformedRequestURIsBeforeStarting(t *testing.T) {
	for _, test := range []struct {
		name, requestPath, shutdownPath string
	}{
		{"shutdown-percent-escape", "/orders", "/shutdown%zz"},
		{"request-percent-escape", "/orders%zz", "/shutdown"},
		{"request-absolute-url", "https://example.invalid/orders", "/shutdown"},
		{"shutdown-network-path", "/orders", "//example.invalid/shutdown"},
		{"request-fragment", "/orders/#42", "/shutdown"},
		{"shutdown-fragment", "/orders", "/shutdown#ignored"},
	} {
		t.Run(test.name, func(t *testing.T) {
			started := filepath.Join(t.TempDir(), "started")
			app := ApplicationInput{Command: []string{os.Args[0], "-test.run=^TestRuntimeLifecycleHelper$"}, ShutdownPath: test.shutdownPath, Env: map[string]string{"OBSTUDIO_RUNTIME_LIFECYCLE_HELPER": "success", "STARTED_FILE": started, "GORACE": "atexit_sleep_ms=0"}}
			var capture Capture
			var captureErr error
			func() {
				defer func() {
					if recovered := recover(); recovered != nil {
						t.Errorf("malformed request URI panicked: %v", recovered)
					}
				}()
				capture, captureErr = captureRequest(context.Background(), t.TempDir(), app, RequestInput{Method: "GET", Path: test.requestPath, Case: "success", ExpectedStatus: 200}, Target{Service: "orders"}, nil, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 2})
			}()
			if captureErr == nil || capture.Complete {
				t.Error("malformed request URI did not leave an incomplete result", captureErr, capture)
			}
			if _, err := os.Stat(started); !os.IsNotExist(err) {
				t.Error("malformed request URI started the application", err)
			}
		})
	}
}

func TestTypedRuntimeBindsLogOnlyChecksToRequestedRoutes(t *testing.T) {
	root := runtimeSDKFixture(t)
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(runtimeRouteLogApplication), 0600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		id, route, path, want string
	}{
		{"static", "/health", "/health", "PASS"},
		{"dynamic", "/orders/{id}", "/orders/42?sort=asc", "PASS"},
		{"escaped-hash", "/encoded/{id}", "/encoded/%2342?sort=asc", "PASS"},
		{"escaped-path-separator", "/encoded-separator/{id}", "/encoded-separator/encoded%2Fvalue?sort=asc", "PASS"},
		{"fragment-route", "/fragment/{id}", "/fragment/#42", "BLOCKED"},
		{"wildcard", "/assets/*", "/assets/css/site.css?version=1", "PASS"},
		{"shadowed-wildcard", "/users/*", "/users/123/profile", "BLOCKED"},
		{"profile", "/users/{userID}/profile", "/users/123/profile", "PASS"},
		{"regex", "/codes/{id:[0-9]{2}}", "/codes/42?debug=1", "PASS"},
		{"suffix", "/files/{name}.json", "/files/status.json", "PASS"},
		{"wrong-route", "/orders", "/health", "BLOCKED"},
	}
	file := &File{Rules: []Rule{
		{ID: "ROUTE-LOG", AppliesTo: "all_http_routes", Cases: []string{"success"}, Check: map[string]any{"type": "log.required", "eventName": "route.completed"}},
		{ID: "APP-LOG", AppliesTo: "all_applications", Cases: []string{"success"}, Check: map[string]any{"type": "log.required", "eventName": "route.completed"}},
	}}
	bindings := runtimeSourceBindings(t, root, Bindings{})
	inventory := Inventory{Complete: true, CodeHash: bindings.Code, Applications: []Target{{ID: "app", Service: "orders", Code: []string{"main.go:1"}}}}
	inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {GoPackage: "."}}, Requests: []RequestInput{{Target: "app", Case: "success", Method: "GET", Path: "/health", ExpectedStatus: 200}}}
	want := map[string]string{"app": "PASS"}
	for _, test := range tests {
		inventory.Routes = append(inventory.Routes, Target{ID: test.id, ServiceID: "app", Service: "orders", Method: "GET", Route: test.route, Code: []string{"main.go:1"}})
		inputs.Requests = append(inputs.Requests, RequestInput{Target: test.id, Case: "success", Method: "GET", Path: test.path, ExpectedStatus: 200})
		want[test.id] = test.want
	}
	report := Plan(file, inventory, bindings)
	if err := RunChecks(context.Background(), root, &report, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, nil); err != nil {
		t.Fatal(err)
	}
	for _, check := range report.Checks {
		if len(check.Attempts) != 1 {
			t.Fatal("missing current attempt", check)
		}
		attempt := check.Attempts[0]
		if attempt.Status != want[check.Target.ID] {
			t.Errorf("%s: got %s, want %s: %s", check.Target.ID, attempt.Status, want[check.Target.ID], attempt.Reason)
		}
		if attempt.Status == "PASS" && (attempt.Capture == nil || !attempt.Capture.Complete || len(attempt.Capture.Observations) != 1 || attempt.Capture.Observations[0].Signal != "logs") {
			t.Error("positive route did not use actual completed log-only capture", check.Target.ID, attempt)
		}
		if want[check.Target.ID] == "BLOCKED" && attempt.Capture != nil && attempt.Capture.Complete {
			t.Error("wrong or malformed route credited completed telemetry", check.Target.ID, attempt)
		}
	}
	selected := Plan(file, inventory, bindings)
	selected.Checks = nil
	for _, check := range report.Checks {
		if check.Target.ID == "shadowed-wildcard" {
			check.Attempts = nil
			selected.Checks = append(selected.Checks, check)
		}
	}
	// Narrowing selected checks or editing the caller's inventory cannot remove
	// a competing route from the scope captured when this run was planned.
	inventory.Routes = nil
	for _, expected := range []string{"BLOCKED", "PASS"} {
		if expected == "PASS" {
			for i := range inputs.Requests {
				if inputs.Requests[i].Target == "shadowed-wildcard" {
					inputs.Requests[i].Path = "/users/123/other"
				}
			}
		}
		if err := RunChecks(context.Background(), root, &selected, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, nil); err != nil {
			t.Fatal(err)
		}
		attempts := selected.Checks[0].Attempts
		latest := attempts[len(attempts)-1]
		if latest.Status != expected || expected == "PASS" && (latest.Capture == nil || !latest.Capture.Complete) {
			t.Fatal("selected wildcard credited the wrong route or lost valid runtime proof", latest)
		}
	}
}

const runtimeRouteLogApplication = `package main

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
)

func main() {
	if err := run(); err != nil { panic(err) }
}

func run() error {
	ctx := context.Background()
	exporter, err := otlploghttp.New(ctx)
	if err != nil { return err }
	provider := sdklog.NewLoggerProvider(sdklog.WithResource(resource.NewWithAttributes("", attribute.String("service.name", "orders"))), sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter)))
	logger := provider.Logger("route-binding-fixture")
	router := chi.NewRouter()
	emit := func(w http.ResponseWriter, r *http.Request) {
		record := log.Record{}
		record.SetTimestamp(time.Now())
		record.SetEventName("route.completed")
		record.SetBody(log.StringValue(chi.RouteContext(r.Context()).RoutePattern()))
		logger.Emit(r.Context(), record)
		w.WriteHeader(200)
	}
	router.Get("/health", emit)
	router.Get("/orders", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	router.Get("/fragment/", emit)
	router.Get("/fragment/{id}", emit)
	router.Get("/encoded/{id}", emit)
	router.Get("/encoded-separator/{id}", emit)
	router.Get("/orders/{id}", emit)
	router.Get("/assets/*", emit)
	router.Get("/users/*", emit)
	router.Get("/users/{userID}/profile", emit)
	router.Get("/codes/{id:[0-9]{2}}", emit)
	router.Get("/files/{name}.json", emit)
	server := &http.Server{Addr: "127.0.0.1:" + os.Getenv("PORT"), Handler: router}
	done := make(chan struct{})
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			if scanner.Text() == "obstudio:flush-and-stop" {
				shutdown, stop := context.WithTimeout(ctx, 5*time.Second)
				_ = server.Shutdown(shutdown)
				stop()
				close(done)
				return
			}
		}
	}()
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) { return err }
	<-done
	shutdown, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	return provider.Shutdown(shutdown)
}
`

func TestMergeSectionsPublishesRelatedReferencesTogether(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.json")
	original := []byte(`{"keep":{"value":1},"organization_rules":{"old":true}}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := MergeSections(path, map[string]any{"organization_rules": map[string]any{"refs": []string{"check"}}, "verification": map[string]any{"scenarios": []string{"check"}}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if string(result["keep"]) == "" || string(result["verification"]) == "" || strings.Contains(string(result["organization_rules"]), "old") {
		t.Fatal(string(data))
	}
	if err := MergeSections(path, map[string]any{"organization_rules": "changed", "verification": make(chan int)}); err == nil {
		t.Fatal("accepted an unencodable section")
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(data) {
		t.Fatal("failed update left partial references")
	}
}

func TestMergeSectionsRejectsNonObjectWithoutChangingReport(t *testing.T) {
	for _, original := range []string{"null", "[]", `"text"`} {
		t.Run(original, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.json")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if err := MergeSections(path, map[string]any{"verification": map[string]any{}}); err == nil {
				t.Fatal("accepted a non-object report")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != original {
				t.Fatal("invalid report was changed", err)
			}
		})
	}
}

func TestRequestResponseExpectationsPreserveLegacyCases(t *testing.T) {
	for _, test := range []struct {
		name    string
		input   RequestInput
		invalid bool
	}{
		{"legacy success", RequestInput{Case: "success", ExpectedStatus: 204}, false},
		{"legacy server error", RequestInput{Case: "server_error", ExpectedStatus: 503}, false},
		{"invalid legacy success", RequestInput{Case: "success", ExpectedStatus: 404}, true},
		{"invalid legacy server error", RequestInput{Case: "server_error", ExpectedStatus: 409}, true},
		{"custom expected range", RequestInput{Case: "conflict_response", ExpectedResponse: &HTTPResponseExpectation{409, 412}}, false},
		{"range would accept a failed success", RequestInput{Case: "success", ExpectedResponse: &HTTPResponseExpectation{200, 499}}, true},
		{"range would accept a client error", RequestInput{Case: "server_error", ExpectedResponse: &HTTPResponseExpectation{400, 599}}, true},
		{"duplicate expectations", RequestInput{ExpectedStatus: 200, ExpectedResponse: &HTTPResponseExpectation{200, 299}}, true},
		{"reversed range", RequestInput{ExpectedResponse: &HTTPResponseExpectation{499, 400}}, true},
		{"missing expectation", RequestInput{}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			expectation, err := test.input.responseExpectation()
			if (err != nil) != test.invalid {
				t.Fatalf("unexpected validation result: %v", err)
			}
			if !test.invalid && (expectation.check(expectation.MinStatus) != nil ||
				expectation.check(expectation.MaxStatus) != nil || expectation.check(expectation.MaxStatus+1) == nil) {
				t.Fatalf("wrong response match for %+v", expectation)
			}
		})
	}
}

func TestRuntimeChecksNamedCaseResponseRange(t *testing.T) {
	file, inventory, bindings, _ := verificationFixture(t)
	bindings = runtimeSourceBindings(t, "../..", bindings)
	inventory.CodeHash = bindings.Code
	file.Rules = file.Rules[1:2]
	file.Rules[0].Cases = []string{"orders_unavailable"}

	for _, test := range []struct {
		name     string
		expected HTTPResponseExpectation
		want     string
	}{
		{"accepts observed 500", HTTPResponseExpectation{MinStatus: 500, MaxStatus: 599}, "PASS"},
		{"blocks response outside range", HTTPResponseExpectation{MinStatus: 400, MaxStatus: 499}, "BLOCKED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan := Plan(file, inventory, bindings)
			inputs := TestInputs{
				Applications: map[string]ApplicationInput{"app": {
					GoPackage:    "./internal/organizationrules/testdata/rawapp",
					Env:          map[string]string{"OBSTUDIO_RULES_TEST_APP": "1"},
					ShutdownPath: "/shutdown",
				}},
				Requests: []RequestInput{{Target: "get-orders", Case: "orders_unavailable", Method: "GET",
					Path: "/orders?error=1", ExpectedResponse: &test.expected}},
			}
			config := RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}
			if err := RunChecks(context.Background(), "../..", &plan, inputs, config, nil); err != nil {
				t.Fatal(err)
			}
			plan.Finish(bindings)
			if plan.Status != test.want {
				t.Fatalf("expected %s for %+v: %+v", test.want, test.expected, plan.Checks)
			}
		})
	}
}
