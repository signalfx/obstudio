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
	"strings"
	"time"
)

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

// Directory links bind their link text; the adapter inventories actual files.
// Following them again would include ignored output and permit recursive walks.
func digestLinkedSource(root *os.Root, name string) (string, error) {
	info, excluded, err := SourceFileInfo(root, name)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.IsDir() || excluded {
		return "", nil
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return "", errors.New("linked source must be a regular file of at most 64 MiB")
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return "", err
	}
	return Digest(data), nil
}

// SourceFileInfo resolves inside root and identifies generated metadata targets.
func SourceFileInfo(root *os.Root, name string) (os.FileInfo, bool, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, false, err
	}
	base, err := filepath.EvalSymlinks(root.Name())
	if err != nil {
		return nil, false, err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil {
		return nil, false, err
	}
	relative, err := filepath.Rel(base, target)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, false, errors.New("linked source escapes application directory")
	}
	relative = filepath.ToSlash(relative)
	if excludedSourcePath(relative) {
		return info, true, nil
	}
	component, _, nested := strings.Cut(relative, "/")
	ancestor := info
	if nested {
		ancestor, err = root.Stat(filepath.FromSlash(component))
		if err != nil {
			return nil, false, err
		}
	}
	// Case aliases may name the same metadata directory on one filesystem and
	// distinct application source on another. Compare the objects themselves.
	for _, metadata := range []string{".observe", ".obstudio", ".git"} {
		entry, err := root.Lstat(metadata)
		if err == nil && entry.Mode()&os.ModeSymlink == 0 && os.SameFile(ancestor, entry) {
			return info, true, nil
		}
	}
	return info, false, nil
}

func excludedSourcePath(name string) bool {
	for _, directory := range []string{".observe", ".obstudio", ".git"} {
		if name == directory || strings.HasPrefix(name, directory+"/") {
			return true
		}
	}
	return false
}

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

type ApplicationInput struct {
	Service      string `json:"service,omitempty"`
	GoPackage    string `json:"goPackage,omitempty"`
	artifact     string
	Command      []string          `json:"command"`
	Env          map[string]string `json:"env"`
	ShutdownPath string            `json:"shutdownPath"`
}

type RequestInput struct {
	Target           string                   `json:"target"`
	Case             string                   `json:"case"`
	Method           string                   `json:"method"`
	Path             string                   `json:"path"`
	Body             string                   `json:"body,omitempty"`
	Headers          map[string]string        `json:"headers,omitempty"`
	ExpectedStatus   int                      `json:"expectedStatus,omitempty"`
	ExpectedResponse *HTTPResponseExpectation `json:"expectedResponse,omitempty"`
}

// HTTPResponseExpectation gives a test case an inclusive HTTP status range.
type HTTPResponseExpectation struct {
	MinStatus int `json:"minStatus"`
	MaxStatus int `json:"maxStatus"`
}

func (r RequestInput) responseExpectation() (HTTPResponseExpectation, error) {
	expected := HTTPResponseExpectation{MinStatus: r.ExpectedStatus, MaxStatus: r.ExpectedStatus}
	if r.ExpectedResponse != nil {
		if r.ExpectedStatus != 0 {
			return expected, errors.New("test request must use either expectedStatus or expectedResponse")
		}
		expected = *r.ExpectedResponse
	}
	if expected.MinStatus < 200 || expected.MaxStatus > 599 || expected.MinStatus > expected.MaxStatus ||
		r.Case == "success" && expected.MaxStatus >= 400 || r.Case == "server_error" && expected.MinStatus < 500 {
		return expected, errors.New("test response status does not establish the required case")
	}
	return expected, nil
}

func (e HTTPResponseExpectation) check(status int) error {
	if status >= e.MinStatus && status <= e.MaxStatus {
		return nil
	}
	if e.MinStatus == e.MaxStatus {
		return fmt.Errorf("test request returned %d; expected %d", status, e.MinStatus)
	}
	return fmt.Errorf("test request returned %d; expected HTTP status %d through %d", status, e.MinStatus, e.MaxStatus)
}

type TestInputs struct {
	Applications map[string]ApplicationInput `json:"applications"`
	Requests     []RequestInput              `json:"requests"`
}

type RuntimeConfig struct {
	Isolation      string `json:"isolation"`
	GoBinary       string `json:"goBinary,omitempty"`
	Sampling       string `json:"sampling"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
}

func RunChecks(ctx context.Context, directory string, report *Verification, inputs TestInputs, config RuntimeConfig, persist func(Verification) error) error {
	if config.TimeoutSeconds <= 0 || config.TimeoutSeconds > 120 {
		return errors.New("timeoutSeconds must be between 1 and 120")
	}
	sourceReason := ""
	if config.Isolation != "" && config.Isolation != "process" {
		sourceReason = "container verification requires a verifier-owned source build; prebuilt image commands cannot prove the audited application"
	}
	if sourceReason == "" && len(report.Checks) > 0 {
		sourceReason = runtimeSourceReason(ctx, directory, report.Bindings)
	}
	if report.routeInventory != nil && report.routeInventory.CodeHash != report.Bindings.Code {
		sourceReason = "audit route inventory describes different code; refresh audit"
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
	// A run can record failures before the final input check can confirm a pass.
	report.Status = "BLOCKED"
	for index := range report.Checks {
		if err := ctx.Err(); err != nil {
			for remaining := index; remaining < len(report.Checks); remaining++ {
				check := &report.Checks[remaining]
				check.Attempts = append(check.Attempts, Attempt{Bindings: report.Bindings, Rule: check.Rule, Target: check.Target, At: time.Now().UTC(), Status: "BLOCKED", Reason: "verification interrupted before this check completed"})
			}
			if persist != nil {
				if persistErr := persist(*report); persistErr != nil {
					return errors.Join(err, persistErr)
				}
			}
			return err
		}
		check := &report.Checks[index]
		attempt := Attempt{Bindings: report.Bindings, Rule: check.Rule, Target: check.Target, At: time.Now().UTC(), Status: "BLOCKED", Reason: check.Blocked}
		if sourceReason != "" {
			attempt.Reason = sourceReason
		}
		if attempt.Reason == "" {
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
			if found {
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
				if changed := runtimeSourceReason(ctx, directory, report.Bindings); changed != "" {
					attempt.Reason = changed
				} else {
					capture, err := captureRequest(ctx, directory, app, *request, check.Target, report.routeInventory, config)
					attempt.Capture = &capture
					if err != nil {
						attempt.Reason = err.Error()
					} else {
						if changed := runtimeSourceReason(ctx, directory, report.Bindings); changed != "" {
							attempt.Reason = changed
						} else {
							attempt.Status, attempt.Reason = Evaluate(*check, capture)
						}
					}
				}
			}
		}
		check.Attempts = append(history[check.ID], attempt)
		if attempt.Status == "FAIL" {
			report.Status = "FAIL"
		}
		if persist != nil {
			if err := persist(*report); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func runtimeSourceReason(ctx context.Context, directory string, bindings Bindings) string {
	code, revision, err := CodeIdentity(ctx, directory)
	if err != nil {
		return "audited source identity is unavailable: " + err.Error()
	}
	if code != bindings.Code || revision != bindings.Commit {
		return "audited source changed since planning; refresh audit and verification inputs"
	}
	return ""
}

func captureRequest(parent context.Context, directory string, app ApplicationInput, request RequestInput, target Target, inventory *Inventory, config RuntimeConfig) (result Capture, resultErr error) {
	if config.Isolation != "" && config.Isolation != "process" {
		return Capture{}, errors.New("container verification requires a verifier-owned source build; prebuilt image commands cannot prove the audited application")
	}
	if app.Service != "" && app.Service != target.Service {
		return Capture{}, errors.New("configured application service differs from audited service")
	}
	if len(app.Command) == 0 {
		return Capture{}, errors.New("application command is required")
	}
	requestURI, err := parseLocalRequestURI(request.Path)
	if err != nil {
		return Capture{}, fmt.Errorf("test request path: %w", err)
	}
	if app.ShutdownPath != "" {
		if _, err := parseLocalRequestURI(app.ShutdownPath); err != nil {
			return Capture{}, fmt.Errorf("application shutdown path: %w", err)
		}
	}
	expectedResponse, err := request.responseExpectation()
	if err != nil {
		return Capture{}, err
	}
	if target.Method != "" && request.Method != target.Method {
		return Capture{}, errors.New("test method differs from audited route")
	}
	if err := matchGoChiRequestRoute(request.Method, target, inventory, requestURI); err != nil {
		return Capture{}, err
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(config.TimeoutSeconds)*time.Second)
	defer cancel()
	artifact := app.artifact
	data := Capture{Artifact: artifact, Sampling: config.Sampling, Isolated: true, Started: uint64(time.Now().UnixNano()), TraceID: randomHex(16), ParentID: randomHex(8), Observations: []Observation{}}
	collector := NewRawCapture(data)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return data, err
	}
	server := &http.Server{Handler: collector, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: time.Duration(config.TimeoutSeconds) * time.Second}
	complete := false
	defer func() {
		_ = server.Close()
		result = collector.Snapshot(complete)
	}()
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
		name := strings.ToUpper(key)
		if strings.ContainsAny(key, "=\x00") || (strings.HasPrefix(name, "OTEL_") && name != "OTEL_SERVICE_NAME" && name != "OTEL_RESOURCE_ATTRIBUTES") || name == "PORT" {
			return data, errors.New("application env cannot override verifier telemetry settings or PORT")
		}
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Env = append(cmd.Env, fmt.Sprintf("PORT=%d", port), "OTEL_EXPORTER_OTLP_ENDPOINT=http://"+listener.Addr().String(), "OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf", "OTEL_TRACES_SAMPLER=always_on")
	boundConversionProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return data, err
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		return data, fmt.Errorf("start verification application: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waited := false
	defer func() {
		_ = stdin.Close()
		_ = cmd.Cancel()
		if !waited {
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				complete = false
				if resultErr == nil {
					resultErr = errors.New("application cleanup did not finish")
				}
			}
		}
	}()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: time.Duration(config.TimeoutSeconds) * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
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
			return data, fmt.Errorf("application exited before ready: %v", err)
		case <-ctx.Done():
			return data, errors.New("application readiness timed out or was interrupted")
		case <-ticker.C:
		}
	}
	requestStarted := uint64(time.Now().UnixNano())
	collector.mu.Lock()
	collector.data.RequestStarted = requestStarted
	collector.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, request.Method, base+request.Path, strings.NewReader(request.Body))
	if err != nil {
		return data, err
	}
	for key, value := range request.Headers {
		if strings.EqualFold(key, "traceparent") || strings.EqualFold(key, "tracestate") || strings.EqualFold(key, "host") {
			return data, errors.New("test headers cannot replace verifier trace context or host")
		}
		req.Header.Set(key, value)
	}
	req.Header.Set("traceparent", "00-"+data.TraceID+"-"+data.ParentID+"-01")
	response, err := client.Do(req)
	if err != nil {
		return data, fmt.Errorf("test request: %w", err)
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	response.Body.Close()
	if readErr != nil {
		return data, fmt.Errorf("read test response: %w", readErr)
	}
	if err := expectedResponse.check(response.StatusCode); err != nil {
		return data, err
	}
	if app.ShutdownPath != "" {
		shutdown, err := http.NewRequestWithContext(ctx, "POST", base+app.ShutdownPath, bytes.NewReader(nil))
		if err != nil {
			return data, fmt.Errorf("application shutdown request: %w", err)
		}
		response, err = client.Do(shutdown)
		if err != nil {
			return data, errors.New("application shutdown/flush request failed")
		}
		response.Body.Close()
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return data, errors.New("application did not accept shutdown/flush")
		}
	} else {
		if _, err := io.WriteString(stdin, "obstudio:flush-and-stop\n"); err != nil {
			return data, errors.New("application did not accept shutdown/flush control")
		}
		stdin.Close()
	}
	select {
	case err := <-done:
		waited = true
		if err != nil {
			return data, errors.New("application exited without successful telemetry flush")
		}
	case <-ctx.Done():
		return data, errors.New("application flush timed out or was interrupted")
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return data, errors.New("OTLP capture did not finish")
	}
	complete = true
	return data, nil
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
