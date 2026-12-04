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
	_, err := captureRequest(ctx, ".", ApplicationInput{Command: []string{"missing-app"}, ShutdownPath: "/shutdown"}, RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: 200}, i.Routes[0], RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1})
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
		w.WriteHeader(200)
	})
	mux.HandleFunc("/shutdown", func(w http.ResponseWriter, _ *http.Request) {
		if mode == "reject-flush" {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
		if mode == "success" || mode == "nonzero-exit" {
			go func() {
				time.Sleep(20 * time.Millisecond)
				if mode == "nonzero-exit" {
					os.Exit(7)
				}
				os.Exit(0)
			}()
		}
	})
	if err := http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), mux); err != nil {
		os.Exit(8)
	}
	os.Exit(0)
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
				capture, err := captureRequest(context.Background(), directory, app, RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: 200}, Target{Service: "orders"}, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1})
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
				connection, err := net.DialTimeout("tcp", string(data), 200*time.Millisecond)
				if err == nil {
					connection.Close()
					t.Fatal("application descendant survived verifier cleanup")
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
	report := Plan(file, inventory, bindings)
	if err := RunChecks(context.Background(), t.TempDir(), &report, TestInputs{Applications: map[string]ApplicationInput{"app": {Command: []string{"unrelated-prebuilt-binary"}}}}, RuntimeConfig{Isolation: "container", Sampling: "always_on", TimeoutSeconds: 1}, nil); err != nil {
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
	root := runtimeSDKFixture(t)
	file, inventory, bindings, _ := verificationFixture(t)
	inventory.Routes[0].Route = "/orders/{id}"
	bindings = runtimeSourceBindings(t, root, bindings)
	inventory.CodeHash = bindings.Code
	report := Plan(file, inventory, bindings)
	for index := range report.Checks {
		check := &report.Checks[index]
		check.Attempts = []Attempt{{Bindings: bindings, Rule: check.Rule, Target: check.Target, Status: "PASS", Reason: "prior attempt"}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	persisted := 0
	err := RunChecks(ctx, root, &report, runtimeSDKInputs(nil), RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 60, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, func(Verification) error { persisted++; cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation did not reach caller", err)
	}
	report.Finish(bindings)
	if report.Status != "BLOCKED" || persisted == 0 {
		t.Fatal("interrupted verification reused prior PASS", report.Status)
	}
	for index, check := range report.Checks {
		if len(check.Attempts) != 2 || check.Attempts[0].Reason != "prior attempt" {
			t.Fatal("lost prior attempt history", check.ID)
		}
		if index == 0 && check.Attempts[1].Status != "PASS" {
			t.Fatal("completed runtime attempt lost its PASS", check.ID)
		}
		if index > 0 && !strings.Contains(check.Attempts[1].Reason, "interrupted") {
			t.Fatal("remaining check did not stay unfinished", check.ID)
		}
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
