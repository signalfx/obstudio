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
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// CodeIdentity hashes the source adapter's inventory and returns its revision.
// Git includes uncommitted and untracked nonignored files. Reports and active
// rules have separate bindings and do not invalidate the source identity.
func CodeIdentity(ctx context.Context, directory string) (string, string, error) {
	_, code, commit, err := sourceIdentity(ctx, directory, nil)
	return code, commit, err
}

func sourceIdentity(ctx context.Context, directory string, digests sourceDigests) ([]EvidenceFile, string, string, error) {
	commit, err := sourceAdapter(ctx).Revision(ctx, directory)
	if err != nil {
		return nil, "", "", err
	}
	if commit == "" {
		return nil, "", "", errors.New("source adapter returned an empty revision")
	}
	files, code, err := evidenceSource(ctx, directory, digests)
	return files, code, commit, err
}

// Directory links bind their link text; the adapter inventories actual files.
// Following them again would include ignored output and permit recursive walks.
func digestLinkedSource(root *os.Root, name string, digests sourceDigests) (string, error) {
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
	return digests.read(root, name, info)
}

// SourceFileInfo resolves inside root and identifies generated metadata targets.
func SourceFileInfo(root *os.Root, name string) (os.FileInfo, bool, error) {
	info, _, excluded, err := sourceFileInfo(root, name)
	return info, excluded, err
}

func sourceFileInfo(root *os.Root, name string) (os.FileInfo, string, bool, error) {
	info, err := root.Stat(name)
	if err != nil {
		return nil, "", false, err
	}
	base, err := filepath.EvalSymlinks(root.Name())
	if err != nil {
		return nil, "", false, err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil {
		return nil, "", false, err
	}
	relative, err := filepath.Rel(base, target)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, "", false, errors.New("linked source escapes application directory")
	}
	relative = filepath.ToSlash(relative)
	if excludedSourcePath(relative) {
		return info, relative, true, nil
	}
	component, _, nested := strings.Cut(relative, "/")
	ancestor := info
	if nested {
		ancestor, err = root.Stat(filepath.FromSlash(component))
		if err != nil {
			return nil, "", false, err
		}
	}
	// Case aliases may name the same metadata directory on one filesystem and
	// distinct application source on another. Compare the objects themselves.
	for _, metadata := range []string{".observe", ".obstudio", ".git"} {
		entry, err := root.Lstat(metadata)
		if err == nil && entry.Mode()&os.ModeSymlink == 0 && os.SameFile(ancestor, entry) {
			return info, relative, true, nil
		}
	}
	return info, relative, false, nil
}

func excludedSourcePath(name string) bool {
	for _, directory := range []string{".observe", ".obstudio", ".git"} {
		if name == directory || strings.HasPrefix(name, directory+"/") {
			return true
		}
	}
	return false
}

func MergeSection(path, section string, value any, roots ...string) error {
	return MergeSections(path, map[string]any{section: value}, roots...)
}

// MergeSections publishes related sections through one pinned report directory.
func MergeSections(path string, sections map[string]any, roots ...string) error {
	report, err := openReportPath(path, true, roots...)
	if err != nil {
		return err
	}
	defer report.directory.Close()
	data, err := report.read()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	document := map[string]json.RawMessage{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("read existing report: %w", err)
		}
	}
	if document == nil {
		return errors.New("report must contain a JSON object")
	}
	for section, value := range sections {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		document[section] = encoded
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	return report.write(append(encoded, '\n'), false)
}

// ReportRoot keeps application report paths inside the configured project.
// Explicit report locations outside that project use their selected directory.
func ReportRoot(project, path string) string {
	projectRoot, err := filepath.Abs(project)
	if err != nil {
		return project
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return projectRoot
	}
	relative, err := filepath.Rel(projectRoot, absolute)
	if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return projectRoot
	}
	if projectInfo, err := os.Stat(projectRoot); err == nil {
		volumeRoot := filepath.VolumeName(absolute) + string(filepath.Separator)
		ancestor := volumeRoot
		directory := strings.TrimPrefix(filepath.Dir(absolute), volumeRoot)
		// Match directory identity before inspecting application-owned children.
		for _, part := range strings.Split(directory, string(filepath.Separator)) {
			ancestor = filepath.Join(ancestor, part)
			if info, err := os.Stat(ancestor); err == nil && os.SameFile(projectInfo, info) {
				return ancestor
			}
		}
	}
	return filepath.Dir(absolute)
}

// ReadReport accepts a configured root for application-owned paths. The
// single-path compatibility form treats its parent as an explicit report directory.
func ReadReport(path string, roots ...string) ([]byte, error) {
	report, err := openReportPath(path, false, roots...)
	if err != nil {
		return nil, err
	}
	defer report.directory.Close()
	return report.read()
}

func ReadReportBounded(path, root string, limit int64) ([]byte, error) {
	report, err := openReportPath(path, false, root)
	if err != nil {
		return nil, err
	}
	defer report.directory.Close()
	return report.read(limit)
}

type reportPath struct {
	directory        *os.Root
	root, path, name string
}

func openReportPath(path string, create bool, roots ...string) (*reportPath, error) {
	root := filepath.Dir(path)
	if len(roots) > 0 {
		root = roots[0]
	} else if err := checkReportDirectory(path); err != nil {
		return nil, err
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(root, filepath.Dir(path))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, errors.New("report path must stay inside its configured root")
	}
	if create {
		if err := os.MkdirAll(root, 0755); err != nil {
			return nil, err
		}
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		if component == "." || component == "" {
			continue
		}
		info, err := directory.Lstat(component)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = directory.Mkdir(component, 0755); err != nil && !errors.Is(err, os.ErrExist) {
				directory.Close()
				return nil, err
			}
			info, err = directory.Lstat(component)
		}
		if err != nil {
			directory.Close()
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			directory.Close()
			return nil, errors.New("report directories must be real directories inside the configured root")
		}
		next, err := directory.OpenRoot(component)
		if err != nil {
			directory.Close()
			return nil, err
		}
		opened, err := next.Stat(".")
		directory.Close()
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			return nil, errors.New("report directory changed while opening it")
		}
		directory = next
	}
	return &reportPath{directory: directory, root: root, path: path, name: filepath.Base(path)}, nil
}

func (report *reportPath) read(limits ...int64) ([]byte, error) {
	info, err := report.directory.Lstat(report.name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("report must be a regular file")
	}
	file, err := openReadOnlyFile(report.directory, report.name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("report changed while opening it")
	}
	var reader io.Reader = file
	if len(limits) > 0 {
		reader = io.LimitReader(file, limits[0]+1)
	}
	data, err := io.ReadAll(reader)
	if err == nil && len(limits) > 0 && int64(len(data)) > limits[0] {
		return nil, errors.New("report exceeds the supported size")
	}
	return data, err
}

func (report *reportPath) write(data []byte, preserveMode bool) error {
	mode := os.FileMode(0600)
	info, err := report.directory.Lstat(report.name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("report must be a regular file")
		}
		if preserveMode {
			mode = info.Mode().Perm()
		}
	}
	temporary := ".organization-report-" + rand.Text()
	file, err := report.directory.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer report.directory.Remove(temporary)
	if err := file.Chmod(mode); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	current, err := openReportPath(report.path, false, report.root)
	if err != nil {
		return err
	}
	defer current.directory.Close()
	expected, err := report.directory.Stat(".")
	if err != nil {
		return err
	}
	actual, err := current.directory.Stat(".")
	if err != nil || !os.SameFile(expected, actual) {
		return errors.New("report directory changed before saving")
	}
	return report.directory.Rename(temporary, report.name)
}

func checkReportDirectory(path string) error {
	if info, err := os.Lstat(filepath.Dir(path)); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("report directory must not be a symlink")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

type ApplicationInput struct {
	Service      string `json:"service,omitempty"`
	Image        string `json:"image,omitempty"`
	GoPackage    string `json:"goPackage,omitempty"`
	artifact     string
	container    *containerApplication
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
	Isolation             string   `json:"isolation"`
	GoBinary              string   `json:"goBinary,omitempty"`
	Sampling              string   `json:"sampling"`
	TimeoutSeconds        int      `json:"timeoutSeconds"`
	RuntimeBudgetSeconds  int      `json:"runtimeBudgetSeconds,omitempty"`
	ReviewedRemovedRoutes []string `json:"reviewedRemovedRoutes,omitempty"`
	ReviewAgent           string   `json:"reviewAgent,omitempty"`
	CIMode                string   `json:"ciMode,omitempty"`
	CIGate                string   `json:"ciGate,omitempty"`
	ReviewCommand         []string `json:"reviewCommand,omitempty"`
	SkillCommand          []string `json:"skillCommand,omitempty"`
}

// Run reviews written requirements through the selected agent before typed checks.
func Run(ctx context.Context, directory string, report *Verification, inputs TestInputs, config RuntimeConfig, persist func(Verification) error) error {
	if config.TimeoutSeconds <= 0 || config.TimeoutSeconds > 120 {
		return errors.New("timeoutSeconds must be between 1 and 120")
	}
	if len(report.Guidance) > 0 {
		report.Guidance = ReviewGuidance(ctx, directory, report.Guidance, report.Bindings, config.ReviewAgent, nil)
		if persist != nil {
			if err := persist(*report); err != nil {
				return err
			}
		}
	}
	return RunChecks(ctx, directory, report, inputs, config, persist)
}

func RunChecks(ctx context.Context, directory string, report *Verification, inputs TestInputs, config RuntimeConfig, persist func(Verification) error) error {
	if config.TimeoutSeconds <= 0 || config.TimeoutSeconds > 120 {
		return errors.New("timeoutSeconds must be between 1 and 120")
	}
	digests := make(sourceDigests)
	var sourceFiles []EvidenceFile
	sourceReason := ""
	sourceChanged := false
	if config.Isolation != "" && config.Isolation != "process" && config.Isolation != "container" {
		sourceReason = "isolation must be process or container"
	}
	if sourceReason == "" && len(report.Checks) > 0 {
		sourceFiles, sourceReason, sourceChanged = runtimeSourceReason(ctx, directory, report.Bindings, digests)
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
			return persistInterruptedChecks(report, index, sourceChanged, err, persist)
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
					built, cleanup, err := prepareGoApplicationWithInventory(ctx, directory, app, config, sourceFiles)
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
				if _, changed, mismatch := runtimeSourceReason(ctx, directory, report.Bindings, digests); changed != "" {
					sourceReason = changed
					sourceChanged = mismatch
					attempt.Reason = changed
				} else {
					capture, err := captureRequest(ctx, directory, app, *request, check.Target, report.routeInventory, config)
					attempt.Capture = &capture
					if err != nil {
						attempt.Reason = err.Error()
					} else {
						if _, changed, mismatch := runtimeSourceReason(ctx, directory, report.Bindings, digests); changed != "" {
							sourceReason = changed
							sourceChanged = mismatch
							attempt.Reason = changed
						} else {
							attempt.Status, attempt.Reason = Evaluate(*check, capture)
						}
					}
				}
			}
		}
		if err := ctx.Err(); err != nil && attempt.Status == "BLOCKED" {
			return persistInterruptedChecks(report, index, sourceChanged, err, persist)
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
	if err := ctx.Err(); err != nil && len(report.Checks) > 0 {
		return persistInterruptedChecks(report, len(report.Checks), sourceChanged, err, persist)
	}
	return ctx.Err()
}

const runtimeSourceChangedReason = "audited source changed since planning; refresh audit and verification inputs"

func persistInterruptedChecks(report *Verification, start int, sourceChanged bool, interrupted error, persist func(Verification) error) error {
	reason := "verification interrupted before this check completed"
	if sourceChanged {
		report.Status = "BLOCKED"
		start = 0
		reason = runtimeSourceChangedReason
	}
	for index := start; index < len(report.Checks); index++ {
		check := &report.Checks[index]
		if status, _ := check.result(report.Bindings); !sourceChanged && status == "FAIL" {
			report.Status = "FAIL"
			continue
		}
		check.Attempts = append(check.Attempts, Attempt{Bindings: report.Bindings, Rule: check.Rule, Target: check.Target, At: time.Now().UTC(), Status: "BLOCKED", Reason: reason})
	}
	report.ChecksStatus = report.Status
	report.ChecksReason = "verification interrupted before finalizing results"
	if report.Status == "BLOCKED" {
		report.Reason = report.ChecksReason
	}
	if persist != nil {
		if err := persist(*report); err != nil {
			return errors.Join(interrupted, err)
		}
	}
	return interrupted
}

func runtimeSourceReason(ctx context.Context, directory string, bindings Bindings, digests sourceDigests) ([]EvidenceFile, string, bool) {
	files, code, revision, err := sourceIdentity(ctx, directory, digests)
	if revision != "" && revision != bindings.Commit {
		return nil, runtimeSourceChangedReason, true
	}
	if err != nil {
		return nil, "audited source identity is unavailable: " + err.Error(), false
	}
	if code != bindings.Code {
		return nil, runtimeSourceChangedReason, true
	}
	return files, "", false
}

func captureRequest(parent context.Context, directory string, app ApplicationInput, request RequestInput, target Target, inventory *Inventory, config RuntimeConfig) (Capture, error) {
	return captureRequestWithPort(parent, directory, app, request, target, inventory, config, chooseRuntimePort)
}

func captureRequestWithPort(parent context.Context, directory string, app ApplicationInput, request RequestInput, target Target, inventory *Inventory, config RuntimeConfig, choosePort func() (int, error)) (result Capture, resultErr error) {
	if config.Isolation != "" && config.Isolation != "process" && config.Isolation != "container" {
		return Capture{}, errors.New("isolation must be process or container")
	}
	if config.Isolation == "container" && app.container == nil {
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
	data := Capture{Artifact: app.artifact, Sampling: config.Sampling, Isolated: true, Observations: []Observation{}}
	var environment []string
	// Provider and CI credentials do not enter the application process.
	for _, key := range []string{"PATH", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			environment = append(environment, key+"="+value)
		}
	}
	for key, value := range app.Env {
		name := strings.ToUpper(key)
		if strings.ContainsAny(key, "=\x00") || (strings.HasPrefix(name, "OTEL_") && name != "OTEL_SERVICE_NAME" && name != "OTEL_RESOURCE_ATTRIBUTES") || name == "PORT" {
			return data, errors.New("application env cannot override verifier telemetry settings or PORT")
		}
		environment = append(environment, key+"="+value)
	}
	var collector *RawCapture
	var server *http.Server
	var relay *containerRuntimeNetwork
	complete := false
	defer func() {
		if server != nil {
			_ = server.Close()
			result = collector.Snapshot(complete)
		}
		if relay != nil {
			relay.close()
		}
	}()
	serveCapture := func(listener net.Listener) {
		if server != nil {
			_ = server.Close()
		}
		data.Started = uint64(time.Now().UnixNano())
		data.TraceID, data.ParentID = randomHex(16), randomHex(8)
		collector = NewRawCapture(data)
		attemptServer := &http.Server{Handler: collector, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: time.Duration(config.TimeoutSeconds) * time.Second}
		server = attemptServer
		go func() { _ = attemptServer.Serve(listener) }()
	}
	captureEnvironment := func(address string) []string {
		env := append([]string(nil), environment...)
		return append(env, "OTEL_EXPORTER_OTLP_ENDPOINT=http://"+address, "OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf", "OTEL_TRACES_SAMPLER=always_on")
	}

	var process *runtimeProcess
	var readyConnection net.Conn
	if config.Isolation == "container" {
		relay, err = newContainerRuntimeNetwork(ctx, app.container)
		if err != nil {
			return data, err
		}
		listener, err := relay.listen()
		if err != nil {
			return data, err
		}
		serveCapture(listener)
		if err := relay.start(ctx); err != nil {
			return data, err
		}
		_, port, err := net.SplitHostPort(containerApplicationAddress)
		if err != nil {
			return data, err
		}
		env := append(captureEnvironment(containerOTLPAddress), "PORT="+port)
		cmd, cleanup, err := app.container.command(ctx, app, env, "container:"+relay.name)
		if err != nil {
			return data, err
		}
		defer cleanup()
		process, err = launchRuntimeProcess(cmd, containerApplicationAddress)
		if err != nil {
			return data, err
		}
	} else {
		environmentForAttempt := func() ([]string, error) {
			// Each startup attempt gets a fresh collector. Bind its port
			// before selecting the application port.
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return nil, err
			}
			serveCapture(listener)
			return captureEnvironment(listener.Addr().String()), nil
		}
		process, readyConnection, err = startRuntimeApplication(ctx, directory, app, environmentForAttempt, choosePort)
		if err != nil {
			return data, err
		}
	}
	defer func() {
		if err := process.stop(); err != nil {
			complete = false
			resultErr = errors.Join(resultErr, err)
		}
	}()

	var dial func(context.Context, string, string) (net.Conn, error)
	if relay != nil {
		if err := relay.waitForApplication(ctx, process); err != nil {
			return data, err
		}
		dial = relay.dial
	} else {
		defer readyConnection.Close()
		var useReady sync.Once
		dial = func(_ context.Context, _, address string) (net.Conn, error) {
			if address != process.address {
				return nil, errors.New("test request address differs from the verification application")
			}
			var connection net.Conn
			useReady.Do(func() { connection = readyConnection })
			if connection != nil {
				return connection, nil
			}
			return process.waitForConnection(ctx)
		}
	}
	client := &http.Client{Timeout: time.Duration(config.TimeoutSeconds) * time.Second, Transport: &http.Transport{DialContext: dial}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	base := "http://" + process.address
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
		if _, err := io.WriteString(process.stdin, "obstudio:flush-and-stop\n"); err != nil {
			return data, errors.New("application did not accept shutdown/flush control")
		}
		process.stdin.Close()
	}
	select {
	case <-process.done:
		if process.exitErr != nil {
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
	if relay != nil {
		if err := relay.checkCapture(); err != nil {
			return data, err
		}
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
