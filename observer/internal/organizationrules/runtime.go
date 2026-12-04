package organizationrules

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type ApplicationInput struct {
	Service      string `json:"service,omitempty"`
	Image        string `json:"image,omitempty"`
	GoPackage    string `json:"goPackage,omitempty"`
	artifact     string
	Command      []string          `json:"command"`
	Env          map[string]string `json:"env"`
	ReadyPath    string            `json:"readyPath"`
	ShutdownPath string            `json:"shutdownPath"`
}

type RequestInput struct {
	Target         string            `json:"target"`
	Case           string            `json:"case"`
	Method         string            `json:"method"`
	Path           string            `json:"path"`
	Body           string            `json:"body,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	ExpectedStatus int               `json:"expectedStatus"`
}

type TestInputs struct {
	Applications map[string]ApplicationInput `json:"applications"`
	Requests     []RequestInput              `json:"requests"`
}

type RuntimeConfig struct {
	SkillCommand          []string `json:"skillCommand,omitempty"`
	CIMode                string   `json:"ciMode,omitempty"`
	ReviewCommand         []string `json:"reviewCommand,omitempty"`
	Isolation             string   `json:"isolation"`
	GoBinary              string   `json:"goBinary,omitempty"`
	Sampling              string   `json:"sampling"`
	TimeoutSeconds        int      `json:"timeoutSeconds"`
	ReviewedRemovedRoutes []string `json:"reviewedRemovedRoutes,omitempty"`
	ReviewAgent           string   `json:"reviewAgent,omitempty"`
}

// CodeIdentity hashes the source adapter's inventory and returns its revision.
// Git includes uncommitted and untracked nonignored files. Reports and active
// rules have separate bindings and do not invalidate the source identity.
func CodeIdentity(ctx context.Context, directory string) (string, string, error) {
	commit, err := sourceAdapter(ctx).Revision(ctx, directory)
	if err != nil {
		return "", "", err
	}
	if commit == "" {
		return "", "", errors.New("source adapter returned an empty revision")
	}
	_, code, err := EvidenceSource(ctx, directory)
	return code, commit, err
}

func digestLinkedSource(root *os.Root, name string, depth int) (string, error) {
	if depth > 32 {
		return "", errors.New("source symlink nesting exceeds 32 levels")
	}
	info, err := root.Stat(name)
	if err != nil {
		return "", err
	}
	if info.Mode().IsRegular() {
		if info.Size() > 64<<20 {
			return "", errors.New("linked source file exceeds 64 MiB")
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return "", err
		}
		return Digest(data), nil
	}
	if !info.IsDir() {
		return "", errors.New("linked source is not a regular file or directory")
	}
	dir, err := root.Open(name)
	if err != nil {
		return "", err
	}
	children, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return "", err
	}
	if len(children) > 10000 {
		return "", errors.New("linked source directory exceeds entry limit")
	}
	contents := map[string]string{}
	for _, child := range children {
		value, err := digestLinkedSource(root, filepath.Join(name, child.Name()), depth+1)
		if err != nil {
			return "", err
		}
		contents[child.Name()] = value
	}
	encoded, _ := json.Marshal(contents)
	return Digest(encoded), nil
}

// Run executes each unique test in a fresh application process. It always
// collects new evidence; history never authorizes skipping a required check.
// The caller persists progress in the existing verification report.
func Run(ctx context.Context, directory string, report *Verification, inputs TestInputs, config RuntimeConfig, persist func(Verification) error) error {
	return runRuntime(ctx, directory, report, inputs, config, persist, true)
}

// RunChecks collects runtime evidence before the CI controller adds review.
func RunChecks(ctx context.Context, directory string, report *Verification, inputs TestInputs, config RuntimeConfig, persist func(Verification) error) error {
	return runRuntime(ctx, directory, report, inputs, config, persist, false)
}

func runRuntime(ctx context.Context, directory string, report *Verification, inputs TestInputs, config RuntimeConfig, persist func(Verification) error, review bool) error {
	if config.TimeoutSeconds <= 0 || config.TimeoutSeconds > 120 {
		return errors.New("timeoutSeconds must be between 1 and 120")
	}
	if review && len(report.Guidance) > 0 {
		report.Guidance = ReviewGuidance(ctx, directory, report.Guidance, report.Bindings, config.ReviewAgent, nil)
		if persist != nil {
			if err := persist(*report); err != nil {
				return err
			}
		}
	}
	history := map[string][]Attempt{}
	prepared := map[string]ApplicationInput{}
	buildErrors := map[string]error{}
	var cleanups []func()
	defer func() {
		for _, cleanup := range cleanups {
			cleanup()
		}
	}()
	for _, check := range report.Checks {
		history[check.ID] = check.Attempts
	}
	for index := range report.Checks {
		check := &report.Checks[index]
		attempt := Attempt{Bindings: report.Bindings, Rule: check.Rule, Target: check.Target, At: time.Now().UTC(), Status: "BLOCKED", Reason: check.Blocked}
		if check.Blocked == "" {
			var request *RequestInput
			for i := range inputs.Requests {
				candidate := &inputs.Requests[i]
				if candidate.Target == check.Target.ID && candidate.Case == check.Case {
					if request != nil {
						attempt.Reason = "duplicate test inputs for target and case"
						request = nil
						break
					}
					request = candidate
				}
			}
			appID := check.Target.ServiceID
			if appID == "" {
				appID = check.Target.ID
			}
			app, found := inputs.Applications[appID]
			if found && config.Isolation != "container" {
				if ready, ok := prepared[appID]; ok {
					app = ready
				} else if _, attempted := buildErrors[appID]; !attempted {
					built, cleanup, err := prepareGoApplication(ctx, directory, app, config)
					buildErrors[appID] = err
					if err == nil {
						app = built
						prepared[appID] = built
						cleanups = append(cleanups, cleanup)
					}
				}
			}
			if attempt.Reason != "" {
			} else if !found || request == nil {
				attempt.Reason = "test inputs unavailable for audited target and case"
			} else if err := buildErrors[appID]; err != nil {
				attempt.Reason = err.Error()
			} else if config.Sampling != "always_on" {
				attempt.Reason = "application sampling configuration must be always_on"
			} else {
				capture, err := captureRequest(ctx, directory, app, *request, check.Target, config)
				attempt.Capture = &capture
				if err != nil {
					attempt.Reason = err.Error()
				} else {
					attempt.Status, attempt.Reason = Evaluate(*check, capture)
				}
			}
		}
		check.Attempts = append(history[check.ID], attempt)
		report.Status = "BLOCKED"
		if persist != nil {
			if err := persist(*report); err != nil {
				return err
			}
		}
	}
	return nil
}

func captureRequest(parent context.Context, directory string, app ApplicationInput, request RequestInput, target Target, config RuntimeConfig) (Capture, error) {
	if app.Service != "" && app.Service != target.Service {
		return Capture{}, errors.New("configured application service differs from audited service")
	}
	if len(app.Command) == 0 || app.ShutdownPath != "" && !localPath(app.ShutdownPath) || !localPath(request.Path) {
		return Capture{}, errors.New("application command and a local request path are required; shutdownPath must be local when provided")
	}
	if request.ExpectedStatus < 200 || request.ExpectedStatus > 599 || request.Case == "success" && request.ExpectedStatus >= 400 || request.Case == "server_error" && request.ExpectedStatus < 500 {
		return Capture{}, errors.New("test response status does not establish the required case")
	}
	if target.Method != "" && request.Method != target.Method {
		return Capture{}, errors.New("test method differs from audited route")
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(config.TimeoutSeconds)*time.Second)
	defer cancel()
	artifact := app.artifact
	if config.Isolation == "container" {
		artifact = app.Image
	}
	data := Capture{Artifact: artifact, Sampling: config.Sampling, Isolated: true, Started: uint64(time.Now().UnixNano()), TraceID: randomHex(16), ParentID: randomHex(8), Observations: []Observation{}}
	collector := NewRawCapture(data)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return data, err
	}
	server := &http.Server{Handler: collector, ReadHeaderTimeout: 5 * time.Second}
	defer server.Close()
	go func() { _ = server.Serve(listener) }()
	portListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return data, err
	}
	port := portListener.Addr().(*net.TCPAddr).Port
	_ = portListener.Close()
	cmd := exec.CommandContext(ctx, app.Command[0], app.Command[1:]...)
	cmd.Dir = directory
	// Provider and CI credentials do not enter the application process.
	for _, key := range []string{"PATH", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	for key, value := range app.Env {
		if strings.ContainsAny(key, "=\x00") || strings.HasPrefix(key, "OTEL_") || key == "PORT" {
			return data, errors.New("application env cannot override verifier telemetry settings or PORT")
		}
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Env = append(cmd.Env, fmt.Sprintf("PORT=%d", port), "OTEL_EXPORTER_OTLP_ENDPOINT=http://"+listener.Addr().String(), "OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf", "OTEL_TRACES_SAMPLER=always_on", "OTEL_SERVICE_NAME="+target.Service)
	if config.Isolation == "container" {
		if !regexp.MustCompile(`^(?:[^\s]+@)?sha256:[0-9a-f]{64}$`).MatchString(app.Image) {
			return data, errors.New("CI application image must be pinned by SHA-256 digest")
		}
		absolute, err := filepath.Abs(directory)
		if err != nil {
			return data, err
		}
		if strings.Contains(absolute, ",") {
			return data, errors.New("container candidate path cannot contain commas")
		}
		containerDir, err := os.MkdirTemp("", "obstudio-application-container-*")
		if err != nil {
			return data, err
		}
		defer os.RemoveAll(containerDir)
		cidfile := filepath.Join(containerDir, "id")
		defer func() {
			if id, err := os.ReadFile(cidfile); err == nil {
				cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
				defer stop()
				_ = exec.CommandContext(cleanup, "docker", "rm", "--force", strings.TrimSpace(string(id))).Run()
			}
		}()
		args := []string{"run", "--interactive", "--rm", "--cidfile", cidfile, "--network", "host", "--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--pids-limit=128", "--user=65534:65534", "--tmpfs=/tmp:rw,noexec,nosuid,size=536870912", "--tmpfs=/obstudio-build:rw,exec,nosuid,nodev,size=134217728,uid=65534,gid=65534,mode=0700", "--tmpfs=/candidate/.git:ro,noexec,nosuid,size=4096,mode=000", "--mount", "type=bind,source=" + absolute + ",target=/candidate,readonly", "--workdir=/candidate"}
		for _, setting := range cmd.Env {
			key, _, _ := strings.Cut(setting, "=")
			if key == "PORT" || strings.HasPrefix(key, "OTEL_") {
				args = append(args, "--env", setting)
			}
		}
		for key, value := range app.Env {
			args = append(args, "--env", key+"="+value)
		}
		args = append(args, app.Image)
		args = append(args, app.Command...)
		cmd = exec.CommandContext(ctx, "docker", args...)
	} else if config.Isolation != "" && config.Isolation != "process" {
		return data, errors.New("isolation must be process or container")
	}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return data, err
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		return data, fmt.Errorf("start isolated application: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			<-done
		}
	}()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		// TCP readiness sends no HTTP traffic that could pre-populate a route
		// metric and accidentally satisfy the subsequent case.
		dialer := net.Dialer{Timeout: time.Second}
		connection, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			connection.Close()
			break
		}
		select {
		case err := <-done:
			waited = true
			return collector.Snapshot(false), fmt.Errorf("application exited before ready: %v", err)
		case <-ctx.Done():
			return collector.Snapshot(false), errors.New("application readiness timed out or was interrupted")
		case <-ticker.C:
		}
	}
	requestStarted := uint64(time.Now().UnixNano())
	collector.mu.Lock()
	collector.data.RequestStarted = requestStarted
	collector.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, request.Method, base+request.Path, strings.NewReader(request.Body))
	if err != nil {
		return collector.Snapshot(false), err
	}
	for key, value := range request.Headers {
		if strings.EqualFold(key, "traceparent") || strings.EqualFold(key, "tracestate") || strings.EqualFold(key, "host") {
			return collector.Snapshot(false), errors.New("test headers cannot replace verifier trace context or host")
		}
		req.Header.Set(key, value)
	}
	req.Header.Set("traceparent", "00-"+data.TraceID+"-"+data.ParentID+"-01")
	response, err := client.Do(req)
	if err != nil {
		return collector.Snapshot(false), fmt.Errorf("test request: %w", err)
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	response.Body.Close()
	if readErr != nil || response.StatusCode != request.ExpectedStatus {
		return collector.Snapshot(false), fmt.Errorf("test request returned %d; expected %d", response.StatusCode, request.ExpectedStatus)
	}
	if app.ShutdownPath != "" {
		shutdown, _ := http.NewRequestWithContext(ctx, "POST", base+app.ShutdownPath, bytes.NewReader(nil))
		response, err = client.Do(shutdown)
		if err != nil {
			return collector.Snapshot(false), errors.New("application shutdown/flush request failed")
		}
		response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return collector.Snapshot(false), errors.New("application did not accept shutdown/flush")
		}
	} else {
		if _, err := io.WriteString(stdin, "obstudio:flush-and-stop\n"); err != nil {
			return collector.Snapshot(false), errors.New("application did not accept shutdown/flush control")
		}
		stdin.Close()
	}
	select {
	case err := <-done:
		waited = true
		if err != nil {
			return collector.Snapshot(false), errors.New("application exited without successful telemetry flush")
		}
	case <-ctx.Done():
		return collector.Snapshot(false), errors.New("application flush timed out or was interrupted")
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return collector.Snapshot(false), errors.New("OTLP capture did not finish")
	}
	return collector.Snapshot(true), nil
}

func localPath(path string) bool {
	return strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") && !strings.ContainsAny(path, "\\\r\n#")
}
func randomHex(size int) string {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// MergeSection keeps unrelated report fields and writes atomically. Reports
// remain ordinary files and can be read after interruption.
func MergeSection(path, section string, value any) error {
	data, err := ReadReport(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	document := map[string]json.RawMessage{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("read existing report: %w", err)
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	document[section] = encoded
	encoded, err = json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".organization-report-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(append(encoded, '\n')); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// Reports may contain earlier evidence, but application-owned links must not
// make a report update read private files or write outside its report directory.
func ReadReport(path string) ([]byte, error) {
	if info, err := os.Lstat(filepath.Dir(path)); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("report directory must not be a symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("report must be a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return os.ReadFile(path)
}
