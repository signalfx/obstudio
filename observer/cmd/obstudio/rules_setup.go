package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/signalfx/obstudio/observer/internal/organizationrules"
)

type rulesSetupOptions struct {
	timeout   time.Duration
	noBrowser bool
	output    io.Writer
}

type rulesSetupServices struct {
	ensureStudio func(context.Context, string) (string, error)
	request      func(context.Context, string, string, any, any) error
	open         func(string) error
	pollDelay    time.Duration
}

func defaultRulesSetupServices() rulesSetupServices {
	return rulesSetupServices{ensureStudio: ensureRulesSetupStudio, request: requestRulesStudio, open: openRulesSetupURL, pollDelay: time.Second}
}

func rulesSetupInCI() bool {
	for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TF_BUILD", "JENKINS_URL", "BUILD_BUILDID"} {
		if value := strings.ToLower(strings.TrimSpace(os.Getenv(key))); value != "" && value != "false" && value != "0" {
			return true
		}
	}
	return false
}

func resolveRulesWithSetup(ctx context.Context, project, studioURL string, input organizationrules.LoadRequest, failed organizationrules.Document, options rulesSetupOptions, services rulesSetupServices) (organizationrules.Document, error) {
	ctx, cancel := context.WithTimeout(ctx, options.timeout)
	defer cancel()
	commandFolder := studioURL == ""
	if commandFolder {
		var err error
		studioURL, err = services.ensureStudio(ctx, project)
		if err != nil {
			return failed, err
		}
	}
	var status organizationrules.Setup
	if err := services.request(ctx, studioURL, "status", nil, &status); err != nil {
		return failed, err
	}
	if commandFolder {
		if !sameRulesSetupFolder(project, status.StudioFolder) {
			return failed, errors.New("the running Studio uses a different rules folder; select its --studio-url explicitly or stop it from its owner before retrying")
		}
	} else if err := status.CheckStudio(input.ExpectedStudioID); err != nil {
		return failed, err
	}
	input.ExpectedStudioID = status.StudioID
	if status.UIURL == "" {
		return failed, errors.New("Studio returned no setup link; update Studio and retry")
	}
	lastState := rulesSetupState(status)
	// A successful setup may have happened while Studio was starting.
	if status.Status == "configured" && status.LastFailure == nil {
		var doc organizationrules.Document
		if err := services.request(ctx, studioURL, "resolve", input, &doc); err == nil && (doc.Exists || !input.Required) {
			return doc, nil
		} else if doc.Setup != nil {
			status, failed = *doc.Setup, doc
			lastState = rulesSetupState(status)
		} else if err != nil {
			return failed, err
		} else {
			return failed, errors.New("Studio returned no completed rules setup; update Studio and retry")
		}
	}
	fmt.Fprintf(options.output, "Finish organization rules setup in Studio:\n%s\nWaiting for setup. Press Ctrl+C to stop waiting.\n", status.UIURL)
	if !options.noBrowser {
		if err := services.open(status.UIURL); err != nil {
			fmt.Fprintln(options.output, "The browser could not be opened. Open the setup link above to continue.")
		}
	}
	ticker := time.NewTicker(services.pollDelay)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return failed, fmt.Errorf("organization rules setup is unfinished; retry when ready: %w", ctx.Err())
		case <-ticker.C:
		}
		var nextStatus organizationrules.Setup
		if err := services.request(ctx, studioURL, "status", nil, &nextStatus); err != nil {
			return failed, fmt.Errorf("cannot reach the selected Studio during setup; retry when it is available: %w", err)
		}
		status = nextStatus
		if err := status.CheckStudio(input.ExpectedStudioID); err != nil {
			return failed, err
		}
		state := rulesSetupState(status)
		if state == lastState || status.Status != "configured" || status.LastFailure != nil {
			continue
		}
		lastState = state
		var doc organizationrules.Document
		err := services.request(ctx, studioURL, "resolve", input, &doc)
		if err == nil && (doc.Exists || !input.Required) {
			fmt.Fprintln(options.output, "Organization rules loaded. Resuming the skill.")
			return doc, nil
		}
		if doc.Setup == nil {
			if err != nil {
				return failed, err
			}
			return failed, errors.New("Studio returned no completed rules setup; update Studio and retry")
		}
		failed = doc
		lastState = rulesSetupState(*doc.Setup)
		fmt.Fprintln(options.output, "Rules are not ready yet. Finish setup in the open Studio page.")
	}
}

func rulesSetupState(status organizationrules.Setup) string {
	raw, _ := json.Marshal(struct {
		Status      string
		Source      *organizationrules.SourceConfig
		LastFailure *organizationrules.SetupFailure
	}{status.Status, status.Source, status.LastFailure})
	return string(raw)
}

func sameRulesSetupFolder(left, right string) bool {
	canonical := func(path string) string {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return ""
		}
		if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
			return resolved
		}
		return absolute
	}
	return left != "" && right != "" && canonical(left) == canonical(right)
}

func ensureRulesSetupStudio(ctx context.Context, project string) (string, error) {
	release, err := acquireManagedLifecycleLock()
	if err != nil {
		return "", err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, state, err := managedObserverHealth(nil); err == nil {
		return state.BaseURL, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("managed Studio state is unavailable; check `obstudio status` before retrying: %w", err)
	}
	if os.Getenv(disableSharedObserverDetectionEnv) == "" {
		if detected, ok := detectConfiguredSharedObserverURL(nil); ok {
			return detected, nil
		}
	}
	// Use free loopback ports so setup cannot replace another local service.
	ports := make([]string, 3)
	listeners := make([]net.Listener, 0, len(ports))
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	for i := range ports {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		listeners = append(listeners, listener)
		ports[i] = fmt.Sprint(listener.Addr().(*net.TCPAddr).Port)
	}
	launch, err := prepareManagedLaunch(runConfig{host: "127.0.0.1", observerHTTPPort: ports[0], otlpGRPCHost: "127.0.0.1", otlpGRPCPort: ports[1], otlpHTTPPort: ports[2]}, false)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(project)
	if err != nil {
		return "", err
	}
	launch.workingDirectory = root
	launch.environment = mergeManagedEnvironment(launch.environment, []string{
		"OBSTUDIO_WORKSPACE_ROOT=" + root, "OBSTUDIO_RULES_WORKSPACE_ROOT=" + root,
		"OTLP_GRPC_HOST=127.0.0.1", "OTLP_GRPC_PORT=" + ports[1], "OTLP_HTTP_PORT=" + ports[2],
	})
	launch.state.WorkingDirectory = root
	launch.state.Env = mergeManagedEnvironment(launch.state.Env, launch.environment)
	for _, listener := range listeners {
		_ = listener.Close()
	}
	if err := launchManagedObserverWithOutput(launch, managedStartTimeout, io.Discard); err != nil {
		return "", err
	}
	return "http://127.0.0.1:" + ports[0], nil
}

func openRulesSetupURL(target string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.Command("open", target)
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		command = exec.Command("xdg-open", target)
	}
	return command.Run()
}
