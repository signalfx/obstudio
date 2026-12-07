package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestManagedIdleStopRealBinary starts the real managed runtime with a short
// idle timeout and proves three things: agent activity keeps it alive past the
// timeout, health probes alone do not, and it then stops by itself.
func TestManagedIdleStopRealBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the real binary")
	}
	moduleRoot := observerModuleRoot(t)
	home := t.TempDir()
	binary := filepath.Join(t.TempDir(), smokeBinaryName())
	build := exec.Command("go", "build", "-o", binary, "./cmd/obstudio")
	build.Dir = moduleRoot
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build idle binary: %v\n%s", err, output)
	}
	httpPort := pickSmokePort(t)
	otlpHTTPPort, otlpGRPCPort := pickSmokePort(t), pickSmokePort(t)
	baseEnv := append(os.Environ(), smokeHomeEnv(home)...)
	baseEnv = append(baseEnv, disableSharedObserverDetectionEnv+"=1")
	envFile := filepath.Join(t.TempDir(), "observer.env")
	if err := os.WriteFile(envFile, []byte(fmt.Sprintf("OTLP_HTTP_PORT=%d\nOTLP_GRPC_PORT=%d\n", otlpHTTPPort, otlpGRPCPort)), 0o600); err != nil {
		t.Fatal(err)
	}
	startEnv := append(append([]string{}, baseEnv...), "OBSTUDIO_ENV_FILE="+envFile, idleTimeoutEnv+"=3s")
	run := func(env []string, args ...string) (string, error) {
		command := exec.Command(binary, args...)
		command.Env = env
		output, err := command.CombinedOutput()
		return string(output), err
	}
	t.Cleanup(func() { _, _ = run(baseEnv, "stop") })

	if output, err := run(startEnv, "start", "--observer-http-port", strconv.Itoa(httpPort)); err != nil {
		t.Fatalf("start managed runtime: %v\n%s", err, output)
	}

	client := &http.Client{Timeout: time.Second}
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/api/health", httpPort)
	mcpURL := fmt.Sprintf("http://127.0.0.1:%d/mcp", httpPort)
	healthy := func() bool {
		response, err := client.Get(healthURL)
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	}
	if !healthy() {
		t.Fatal("runtime is not healthy right after start")
	}

	// Agent activity (an MCP request) keeps the runtime alive well past the 3s timeout.
	keepAliveUntil := time.Now().Add(7 * time.Second)
	for time.Now().Before(keepAliveUntil) {
		response, err := client.Post(mcpURL, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("MCP request during keep-alive: %v", err)
		}
		response.Body.Close()
		time.Sleep(500 * time.Millisecond)
		if !healthy() {
			t.Fatal("runtime stopped while an agent was still active")
		}
	}

	// Health probes every 300ms must not count as activity, so it stops on its own.
	stopBy := time.Now().Add(25 * time.Second)
	for time.Now().Before(stopBy) {
		if !healthy() {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("runtime did not stop after the idle timeout")
}

// startRuntimeLikeThePlugin launches the binary the way bootstrap_obstudio.py
// does: the binary directly, with the owner and OBSTUDIO_MODE=managed in its
// environment and no managed-launch capability. It returns the base URL and a
// channel that closes when the process exits.
func startRuntimeLikeThePlugin(t *testing.T, owner string, idleTimeout string) (string, <-chan struct{}) {
	t.Helper()
	moduleRoot := observerModuleRoot(t)
	home := t.TempDir()
	binary := filepath.Join(t.TempDir(), smokeBinaryName())
	build := exec.Command("go", "build", "-o", binary, "./cmd/obstudio")
	build.Dir = moduleRoot
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build binary: %v\n%s", err, output)
	}
	httpPort := pickSmokePort(t)
	env := append(os.Environ(), smokeHomeEnv(home)...)
	env = append(env,
		disableSharedObserverDetectionEnv+"=1",
		"HOST=127.0.0.1",
		observerPortEnv+"="+strconv.Itoa(httpPort),
		"OTLP_HTTP_PORT="+strconv.Itoa(pickSmokePort(t)),
		"OTLP_GRPC_PORT="+strconv.Itoa(pickSmokePort(t)),
		"OBSTUDIO_OWNER="+owner,
		"OBSTUDIO_MODE="+pluginManagedMode,
		idleTimeoutEnv+"="+idleTimeout,
	)
	command := exec.Command(binary)
	command.Env = env
	if err := command.Start(); err != nil {
		t.Fatalf("start binary: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = command.Process.Kill()
		<-exited
	})
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", httpPort)
	client := &http.Client{Timeout: time.Second}
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if response, err := client.Get(baseURL + "/api/health"); err == nil {
			response.Body.Close()
			return baseURL, exited
		}
	}
	t.Fatal("runtime did not become healthy")
	return "", nil
}

func TestPluginStartedRuntimeStopsItselfWhenIdle(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the real binary")
	}
	for _, owner := range []string{"claude-plugin", "codex-plugin"} {
		t.Run(owner, func(t *testing.T) {
			baseURL, exited := startRuntimeLikeThePlugin(t, owner, "3s")
			client := &http.Client{Timeout: time.Second}

			// Agent activity keeps it alive past the timeout.
			for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(500 * time.Millisecond) {
				response, err := client.Post(baseURL+"/mcp", "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Fatalf("MCP request during keep-alive: %v", err)
				}
				response.Body.Close()
				select {
				case <-exited:
					t.Fatal("runtime exited while an agent was still active")
				default:
				}
			}

			// Health probes alone do not count, so the process must exit by itself.
			stopBy := time.After(25 * time.Second)
			for {
				select {
				case <-exited:
					return
				case <-stopBy:
					t.Fatal("plugin-started runtime did not stop after the idle timeout")
				case <-time.After(300 * time.Millisecond):
					if response, err := client.Get(baseURL + "/api/health"); err == nil {
						response.Body.Close()
					}
				}
			}
		})
	}
}

func TestExtensionOwnedRuntimeIsNeverStoppedWhenIdle(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the real binary")
	}
	_, exited := startRuntimeLikeThePlugin(t, "vscode-extension", "2s")
	select {
	case <-exited:
		t.Fatal("an extension-owned runtime must not stop itself when idle")
	case <-time.After(7 * time.Second):
	}
}
