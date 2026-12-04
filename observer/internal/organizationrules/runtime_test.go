package organizationrules

import (
	"context"
	"fmt"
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
	for _, broken := range []string{"", "resource", "span", "metric", "log"} {
		t.Run("broken_"+broken, func(t *testing.T) {
			plan := Plan(file, inventory, bindings)
			inputs := TestInputs{Applications: map[string]ApplicationInput{"app": {GoPackage: "./internal/organizationrules/testdata/rawapp", Env: map[string]string{"OBSTUDIO_RULES_TEST_APP": "1", "BROKEN": broken}, ReadyPath: "/ready", ShutdownPath: "/shutdown"}}}
			for _, target := range []string{"app", "get-orders"} {
				inputs.Requests = append(inputs.Requests, RequestInput{Target: target, Case: "success", Method: "GET", Path: "/orders", ExpectedStatus: 200}, RequestInput{Target: target, Case: "server_error", Method: "GET", Path: "/orders?error=1", ExpectedStatus: 500})
			}
			path := filepath.Join(t.TempDir(), "otel-verify.json")
			persist := func(r Verification) error { return MergeSection(path, "organization_rules", r) }
			if err := Run(context.Background(), "../..", &plan, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, persist); err != nil {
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
				inputs.Applications["app"] = ApplicationInput{GoPackage: "./internal/organizationrules/testdata/rawapp", Env: map[string]string{"OBSTUDIO_RULES_TEST_APP": "1"}, ReadyPath: "/ready", ShutdownPath: "/shutdown"}
				if err := Run(context.Background(), "../..", &plan, inputs, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 30, GoBinary: filepath.Join(runtime.GOROOT(), "bin", "go")}, persist); err != nil {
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
	plan := Plan(f, i, b)
	if err := Run(context.Background(), ".", &plan, TestInputs{}, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1}, nil); err != nil {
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
	_, err := captureRequest(ctx, ".", ApplicationInput{Command: []string{"missing-app"}, ReadyPath: "/ready", ShutdownPath: "/shutdown"}, RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: 200}, i.Routes[0], RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1})
	if err == nil {
		t.Fatal("interrupted capture succeeded")
	}
}

func TestContainerBuildOutputKeepsApplicationIsolation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test Docker launcher uses a POSIX shell")
	}
	bin := t.TempDir()
	arguments := filepath.Join(t.TempDir(), "docker-arguments")
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$DOCKER_ARGUMENTS\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_ARGUMENTS", arguments)
	_, err := captureRequest(context.Background(), t.TempDir(), ApplicationInput{Image: "sha256:" + strings.Repeat("a", 64), Command: []string{"/opt/start-application"}}, RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: 200}, Target{Service: "orders"}, RuntimeConfig{Isolation: "container", Sampling: "always_on", TimeoutSeconds: 1})
	if err == nil {
		t.Fatal("failed container launcher reported a successful capture")
	}
	data, err := os.ReadFile(arguments)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"--read-only\n", "--cap-drop=ALL\n", "--security-opt=no-new-privileges\n", "--user=65534:65534\n",
		"--tmpfs=/tmp:rw,noexec,nosuid,size=536870912\n",
		"--tmpfs=/obstudio-build:rw,exec,nosuid,nodev,size=134217728,uid=65534,gid=65534,mode=0700\n",
		",target=/candidate,readonly\n",
	} {
		if !strings.Contains(string(data), required) {
			t.Fatalf("missing isolation argument %q", required)
		}
	}
}

func TestTypedRuntimeKeepsWrittenRulesUnassessed(t *testing.T) {
	file := &File{Guidance: []Guidance{{ID: "G-REVIEW", Text: "Never disclose credentials", Review: "agent"}}}
	bindings := Bindings{Code: "code", Rules: "rules"}
	report := Plan(file, Inventory{Complete: true, CodeHash: "code"}, bindings)
	if err := Run(context.Background(), t.TempDir(), &report, TestInputs{}, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 1, ReviewAgent: "codex"}, nil); err != nil {
		t.Fatal(err)
	}
	report.Finish(bindings)
	if report.Status != "BLOCKED" || len(report.Guidance) != 1 || report.Guidance[0].Status != "not_assessed" {
		t.Fatal("typed runtime supplied a written-rule review", report)
	}
}
