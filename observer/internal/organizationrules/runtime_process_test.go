//go:build linux || darwin || windows

package organizationrules

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimeOwnedPortConflictAndCleanup(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	other := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusTeapot)
	})}
	go func() { _ = other.Serve(occupied) }()
	t.Cleanup(func() { _ = other.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	choices := 0
	pick := func() (int, error) {
		choices++
		if choices == 1 {
			return occupied.Addr().(*net.TCPAddr).Port, nil
		}
		return chooseRuntimePort()
	}
	app := ApplicationInput{Command: []string{executable, "-test.run=^TestRuntimeLifecycleHelper$"}}
	process, conn, err := startRuntimeApplication(ctx, t.TempDir(), app, func() ([]string, error) {
		return []string{"OBSTUDIO_RUNTIME_LIFECYCLE_HELPER=success"}, nil
	}, pick)
	if err != nil {
		t.Fatal(err)
	}
	defer process.stop()
	defer conn.Close()
	if choices != 2 {
		t.Fatalf("picked %d ports, want 2", choices)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+process.address+"/orders", nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("application response status = %d, read error = %v", response.StatusCode, err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("other local service received %d HTTP requests", got)
	}

	cancel()
	if err := process.stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-process.done:
	default:
		t.Fatal("stop returned before the application exited")
	}
	dialer := net.Dialer{Timeout: time.Second}
	if conn, err := dialer.Dial("tcp4", process.address); err == nil {
		conn.Close()
		t.Fatalf("test server still accepts connections at %s", process.address)
	}
}

func TestRuntimeOwnedPortWaitsForAcceptAndReconnects(t *testing.T) {
	app := ApplicationInput{
		Command:      []string{os.Args[0], "-test.run=^TestRuntimeLifecycleHelper$"},
		ShutdownPath: "/shutdown",
		Env:          map[string]string{"OBSTUDIO_RUNTIME_LIFECYCLE_HELPER": "delayed-accept", "GORACE": "atexit_sleep_ms=0"},
	}
	request := RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: http.StatusOK}
	capture, err := captureRequest(context.Background(), t.TempDir(), app, request, Target{Service: "orders"}, nil, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 8})
	if err != nil || !capture.Complete {
		t.Fatalf("verification and flush should finish over owned connections: capture complete=%v, %v", capture.Complete, err)
	}
}

func TestRuntimeOwnedPortRetrySeparatesTelemetry(t *testing.T) {
	occupied, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	directory := t.TempDir()
	rejected := filepath.Join(directory, "rejected")
	app := ApplicationInput{
		Command:      []string{os.Args[0], "-test.run=^TestRuntimeLifecycleHelper$"},
		ShutdownPath: "/shutdown",
		Env:          map[string]string{"OBSTUDIO_RUNTIME_LIFECYCLE_HELPER": "retry-collector", "REJECTED_FILE": rejected, "GORACE": "atexit_sleep_ms=0"},
	}
	choices := 0
	pick := func() (int, error) {
		choices++
		if choices == 1 {
			return occupied.Addr().(*net.TCPAddr).Port, nil
		}
		return chooseRuntimePort()
	}
	request := RequestInput{Method: "GET", Path: "/orders", Case: "success", ExpectedStatus: http.StatusOK}
	capture, err := captureRequestWithPort(context.Background(), directory, app, request, Target{Service: "orders"}, nil, RuntimeConfig{Sampling: "always_on", TimeoutSeconds: 8}, pick)
	if _, statErr := os.Stat(rejected); statErr != nil {
		t.Fatalf("first process did not send a rejected OTLP payload: %v", statErr)
	}
	if err != nil || choices != 2 || !capture.Complete || capture.Rejected != 0 {
		t.Fatalf("port retry reused failed startup telemetry: attempts=%d, complete=%v, rejected=%d, error=%v", choices, capture.Complete, capture.Rejected, err)
	}
}
