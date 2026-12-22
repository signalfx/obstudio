// Package main implements the Splunk Observability Studio CLI entry point.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/signalfx/obstudio/observer/internal/api"
	"github.com/signalfx/obstudio/observer/internal/audit"
	"github.com/signalfx/obstudio/observer/internal/dashboards"
	"github.com/signalfx/obstudio/observer/internal/freeaccount"
	"github.com/signalfx/obstudio/observer/internal/localguard"
	"github.com/signalfx/obstudio/observer/internal/mcp"
	"github.com/signalfx/obstudio/observer/internal/organizationrules"
	"github.com/signalfx/obstudio/observer/internal/otlp"
	"github.com/signalfx/obstudio/observer/internal/store"
	"github.com/signalfx/obstudio/observer/internal/usage"
	"github.com/signalfx/obstudio/observer/internal/validator"
	"github.com/signalfx/obstudio/observer/internal/web"
)

var version = "dev"
var listenObserverHTTP = net.Listen

const (
	observerPublicMCPURLEnv                  = "OBSTUDIO_PUBLIC_MCP_URL"
	observerPublicMCPURLMaxLength            = 2048
	dockerRuntimeEvalMode                    = "docker-runtime-eval"
	dockerRuntimeEvalAllowNonLoopbackBindEnv = "OBSTUDIO_DOCKER_RUNTIME_EVAL_ALLOW_NON_LOOPBACK"

	// defaultObserverHTTPPort is the fixed default UI/REST/MCP-HTTP port. It is
	// deliberately uncommon: above typical dev-server defaults (3000/8080), below
	// the Linux ephemeral range floor (32768), and holds no IANA assignment, so a
	// bare 17900 is almost always free. The port is fixed (not auto-scanned) so
	// write-once consumers — MCP agent configs that pin an HTTP URL once — stay
	// valid across restarts. Override with --port or OBSTUDIO_PORT.
	defaultObserverHTTPPort = "17900"
	// observerPortEnv is the namespaced override for the UI/REST/MCP-HTTP port.
	// Bare PORT is intentionally NOT read: it is the var developers most often
	// already export (Heroku/foreman/PaaS lineage), which would silently bind the
	// wrong port. obstudio owns its port, so it namespaces it like OTLP_*/OBSTUDIO_*.
	observerPortEnv = "OBSTUDIO_PORT"

	// observerReadHeaderTimeout bounds how long a client may take to send request
	// headers, so a stalled connection cannot hold the listener open. It does not
	// limit WebSocket or streaming responses.
	observerReadHeaderTimeout = 10 * time.Second
)

type runConfig struct {
	host               string
	observerHTTPPort   string
	otlpGRPCHost       string
	otlpGRPCPort       string
	otlpHTTPPort       string
	envFile            string
	publicMCPURL       string
	connectionSettings *connectionPersistence
	// portExplicit is true when the UI port came from an explicit source
	// (--port flag or OBSTUDIO_PORT env) rather than the fixed default. It
	// governs the singleton behavior: an unpinned launch that collides with an
	// already-running obstudio defers (exit 0) as an attach signal, whereas an
	// explicitly pinned launch fails loud on any bind conflict.
	portExplicit bool
}

func main() {
	var config runConfig
	root := newRootCmd(&config)

	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd(config *runConfig) *cobra.Command {
	root := &cobra.Command{
		Use:     "obstudio",
		Short:   "Splunk Observability Studio -- local OTel collector, MCP server, and skill installer",
		Version: version,
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := loadConfiguredEnvFile(config.envFile); err != nil {
				return err
			}
			if err := applyEditorEnvironmentDefaults(); err != nil {
				return err
			}
			resolved := resolveRunConfig(*config)
			if err := validateRunConfig(resolved); err != nil {
				return err
			}
			return run(resolved)
		},
		SilenceUsage: true,
	}

	root.Flags().StringVar(&config.host, "host", "", "Bind address for Splunk Observability Studio UI, MCP HTTP endpoint, and OTLP/HTTP; also the OTLP/gRPC default")
	root.Flags().StringVar(&config.observerHTTPPort, "port", "", "Splunk Observability Studio web UI, REST API, and MCP HTTP port (default "+defaultObserverHTTPPort+"; last resort only — bundled skills pin the default, so free the port instead of moving it)")
	root.Flags().StringVar(&config.observerHTTPPort, "observer-http-port", "", "Splunk Observability Studio web UI, REST API, and MCP HTTP port")
	_ = root.Flags().MarkDeprecated("observer-http-port", "use --port instead")
	root.Flags().StringVar(&config.envFile, "env-file", "", "Load KEY=VALUE settings from an env file before startup")

	root.AddCommand(newInstallCmd())
	root.AddCommand(newRulesCmd(), newSkillsCmd())
	root.AddCommand(newLifecycleCommands()...)
	root.AddCommand(newTokenTelemetryCommand())
	root.AddCommand(newTelemetryCommand())
	return root
}

func run(config runConfig) error {
	managedLaunchAuthorized := consumeManagedLaunchCapability()
	configureManagedLogging()

	s := store.New()
	v := validator.NewStore()
	validatorManager := validator.NewManager(v, s)
	s.SetInvalidateCallback(validatorManager.Reset)
	s.SetChangeCallback(validatorManager.MarkTelemetryChanged)
	startedAt := time.Now().UTC()

	host := config.host
	port := config.observerHTTPPort
	otlpHTTPPort := config.otlpHTTPPort
	otlpGRPCHost := config.otlpGRPCHost
	otlpGRPCPort := config.otlpGRPCPort

	mainAddr := net.JoinHostPort(host, port)
	otlpHTTPAddr := net.JoinHostPort(host, otlpHTTPPort)
	otlpGRPCAddr := net.JoinHostPort(otlpGRPCHost, otlpGRPCPort)

	s.SetEndpoints(store.Endpoints{
		OTLPHTTP: "http://" + otlpHTTPAddr,
		OTLPgRPC: otlpGRPCAddr,
		REST:     "http://" + mainAddr,
	})
	publicMCPURL := ""
	if strings.TrimSpace(config.publicMCPURL) != "" {
		var err error
		publicMCPURL, err = normalizePublicMCPURL(config.publicMCPURL)
		if err != nil {
			fatalStart(usage.ErrConfigInvalid, "configure public MCP URL: %v", err)
		}
	}
	observerState := buildSharedObserverState(host, port, publicMCPURL)

	ctx := context.Background()
	if err := validatorManager.Start(ctx); err != nil {
		log.Printf("validator startup failed: %v", err)
	}

	splunkConfig := otlp.SplunkMetricsExporterConfig{}
	splunkTracesConfig := otlp.SplunkTracesExporterConfig{}
	connectionSettings := config.connectionSettings
	if connectionSettings == nil {
		connectionSettings = newConnectionPersistence("", nil)
	}
	logsConfig := otlp.SplunkHECLogsExporterConfig{}
	// Retired credentials are handled by Refresh/Retry cleanup after startup.
	cloudSecretsErr, logsSecretsErr := connectionSettings.restoreConnections(&splunkConfig, &splunkTracesConfig, &logsConfig, false)
	if cloudSecretsErr != nil {
		log.Printf("[splunk-export] restore saved cloud connection: %v", cloudSecretsErr)
	}
	if logsSecretsErr != nil {
		log.Printf("[splunk-logs] restore saved HEC connection: %v", logsSecretsErr)
	}
	splunkExportController, err := otlp.NewSplunkMetricsExportController(splunkConfig)
	if err != nil {
		fatalStart(usage.ErrConfigInvalid, "configure Splunk metrics export: %v", err)
	}
	if splunkStatus := splunkExportController.Status(); splunkStatus.Configured {
		log.Printf(
			"[splunk-export] metrics forwarding enabled: endpoints=%s",
			strings.Join(splunkStatus.Endpoints, ","),
		)
	}

	splunkTracesController, err := otlp.NewSplunkTracesExportController(splunkTracesConfig)
	if err != nil {
		fatalStart(usage.ErrConfigInvalid, "configure Splunk traces export: %v", err)
	}
	if tracesStatus := splunkTracesController.Status(); tracesStatus.Configured {
		log.Printf(
			"[splunk-traces] traces forwarding enabled: endpoints=%s",
			strings.Join(tracesStatus.Endpoints, ","),
		)
	}

	// Log forwarding is optional: a bad or incomplete configuration disables it
	// and leaves the receiver, UI, and other exporters running.
	logsController := otlp.NewSplunkHECLogsExportController(logsConfig)
	defer func() {
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		logsController.Shutdown(shutdownContext)
	}()
	receiverOptions := []otlp.ReceiverOption{
		otlp.WithMetricsExporter(splunkExportController),
		otlp.WithTracesExporter(splunkTracesController),
		otlp.WithLogsExporter(logsController),
	}
	// A runtime started for an agent session (by `obstudio start` or by a
	// plugin bootstrap) stops itself after a period with no agent activity, so
	// it does not outlive the sessions that asked for it. Standalone runs and
	// IDE-extension-owned runs are never stopped this way.
	var idle *idleTracker
	var idleTimeout time.Duration
	if idleTimeoutApplies(managedLaunchAuthorized, envOr("OBSTUDIO_OWNER", "cli"), envOr("OBSTUDIO_MODE", "standalone")) {
		timeout, err := parseIdleTimeout(os.Getenv(idleTimeoutEnv))
		if err != nil {
			log.Printf("%v; using the default %s", err, defaultIdleTimeout)
			timeout = defaultIdleTimeout
		}
		if timeout > 0 {
			idle, idleTimeout = newIdleTracker(nil), timeout
			receiverOptions = append(receiverOptions, otlp.WithActivityCallback(idle.Touch))
		}
	}
	rcv, err := otlp.StartReceiver(ctx, s, otlpGRPCAddr, otlpHTTPAddr, receiverOptions...)
	if err != nil {
		// The OTLP ports (4317/4318) are the singleton lock: they are fixed and
		// shared across the one obstudio instance. If they are already bound and
		// the UI port was NOT explicitly pinned, another obstudio already owns
		// the singleton — defer to it with an attach signal (exit 0), never
		// crash. The extension decodes exit-0 as "attach to the running one".
		if !config.portExplicit && isAddrInUseError(err) {
			fmt.Fprintln(os.Stderr, "obstudio already running (OTLP ports already in use); deferring to the existing instance")
			if err := registerWorkspaceWithRunningObserver(observerState.BaseURL); err != nil {
				fmt.Fprintf(os.Stderr, "could not point the running obstudio at this workspace: %v\n", err)
			}
			return nil
		}
		fatalStart(usage.ClassifyStartError(err), "failed to start OTLP receiver: %v", err)
	}

	// Logged only once the receiver owns the OTLP ports: a deferred start
	// forwards nothing, so announcing it earlier would be misleading.
	if logsStatus := logsController.Status(); logsStatus.Enabled {
		log.Printf("[splunk-logs] logs forwarding enabled: endpoint=%s index=%s channel=%s", logsStatus.Endpoint, logsStatus.Index, logsController.Config().Channel)
	} else if logsStatus.LastExportError != "" {
		log.Printf("[splunk-logs] logs forwarding disabled: %s", logsStatus.LastExportError)
	}

	observerOwner := envOr("OBSTUDIO_OWNER", "cli")
	observerMode := envOr("OBSTUDIO_MODE", "standalone")
	if observerMode == managedObserverMode && !managedLaunchAuthorized {
		observerMode = "standalone"
	}
	userConfig := openUserConfig()
	if userConfig.manager != nil {
		// Deferred so it runs after srv.Shutdown has drained the handlers.
		defer userConfig.manager.Close()
	}
	usageReporter := newUsageReporter(userConfig.manager, observerOwner)
	stopManaged := make(chan struct{}, 1)
	freeAccountSubmitter := freeaccount.New(freeaccount.Config{})
	mux := http.NewServeMux()
	rulesWorkspace := organizationrules.NewWorkspace(envOr("OBSTUDIO_RULES_WORKSPACE_ROOT", envOr("OBSTUDIO_WORKSPACE_ROOT", "")))
	var rulesActivity api.RulesActivity
	if idle != nil {
		rulesActivity = idle.begin
	}
	api.Register(mux, s, v, validatorManager, api.ServerInfo{
		Kind:          "obstudio",
		APIVersion:    "v1",
		Version:       version,
		Owner:         observerOwner,
		Mode:          observerMode,
		StartedAt:     startedAt,
		Exporters:     exporterInfo(splunkExportController, splunkTracesController),
		ConfigManager: userConfig.manager != nil,
	}, dashboards.Config{
		WorkspaceRoot: envOr("OBSTUDIO_WORKSPACE_ROOT", ""),
		SpecPath:      envOr("OBSTUDIO_DASHBOARDS_PREVIEW", ""),
	}, audit.Config{
		WorkspaceRoot: envOr("OBSTUDIO_WORKSPACE_ROOT", ""),
		ReportPath:    envOr("OBSTUDIO_AUDIT_REPORT", ""),
	}, api.EndpointConfig{
		MCPURL: observerState.MCPURL,
	}, splunkExportController, splunkTracesController,
		newSplunkExportConfigurationRefresher(splunkExportController, splunkTracesController, connectionSettings),
		freeAccountSubmitter, rulesWorkspace, rulesActivity, userConfig.api, userConfig.status, api.SplunkCloudSettingsSaver(connectionSettings.SaveCloud), api.SplunkCloudPreferencesSaver(connectionSettings.SaveCloudPreferences), api.SplunkCloudStorageManaged(connectionSettings.CloudStorageManaged), api.SplunkCloudCleanupPending(connectionSettings.CloudCleanupPending),
		api.SplunkLogsSettings{Controller: logsController, Save: connectionSettings.SaveLogs, SavePreferences: connectionSettings.SaveLogsPreferences, HasCredential: connectionSettings.HasLogsCredential, CleanupPending: connectionSettings.LogsCleanupPending, Refresh: func() error { return connectionSettings.RefreshLogs(logsController) }})
	mux.Handle("POST /otel/v1/traces", rcv.HTTPHandler())
	mux.Handle("POST /v2/trace/otlp", rcv.HTTPHandler())
	if managedLaunchAuthorized && observerOwner == "cli" && observerMode == managedObserverMode {
		registerManagedStop(mux, stopManaged)
	}
	repositoryCorrelationModeResolver := mcp.RepositoryCorrelationModeResolver(func(provider string) string {
		return providerRepositoryCorrelationMode(tokenTelemetryStatePath(), provider)
	})
	// One parameter list for both MCP transports, so HTTP and stdio expose the
	// same tools and status. When the Config Manager could not be built userConfig.status is a nil
	// *configstatus.Builder, which NewDispatcher ignores.
	mcpParams := []any{
		v,
		validatorManager,
		splunkExportController,
		splunkTracesController,
		repositoryCorrelationModeResolver,
		freeAccountSubmitter,
		userConfig.status,
		rulesWorkspace,
		usageReporter,
	}
	mcp.Register(mux, s, mcpParams...)
	webCleanup := web.Register(mux, s, v)

	// The Host and Origin guard stays outermost, so a rejected request never
	// counts as agent activity.
	var handler http.Handler = mux
	if idle != nil {
		handler = idle.Middleware(mux)
	}
	srv := &http.Server{Addr: mainAddr, Handler: localguard.Middleware(localguard.Options{AllowAnyHost: !isLoopbackBindHost(host)}, handler), ConnContext: rcv.HTTPConnContext, ReadHeaderTimeout: observerReadHeaderTimeout}
	mainListener, err := listenObserverHTTP("tcp", mainAddr)
	if err != nil {
		reportStartFailure(usage.ClassifyStartError(err))
		// We reached here having bound the OTLP ports, so this process owns the
		// singleton — a UI-port conflict is therefore a FOREIGN process holding
		// the port, not another obstudio (that case was handled at the OTLP
		// bind above). Fail loud with actionable guidance rather than scanning
		// for an alternate port; a moving UI port silently invalidates the
		// write-once MCP agent configs that pin it.
		if isAddrInUseError(err) {
			rcv.Shutdown(ctx)
			splunkExportController.Shutdown(ctx)
			splunkTracesController.Shutdown(ctx)
			validatorManager.Shutdown(ctx)
			webCleanup()
			log.Fatalf(
				"port %s is already in use by another process. Free that port so obstudio can use its default — the bundled skills all expect %s. "+
					"Only as a last resort, change obstudio's port (this breaks every bundled skill, which pin the default): set %s=<port> in %s or pass --port=<port>.",
				port, port, observerPortEnv, defaultEnvFilePath(),
			)
		}
		log.Fatalf("failed to start HTTP server: %v", err)
	}

	observerStatePath := sharedObserverStatePath()
	if err := writeSharedObserverState(observerStatePath, observerState); err != nil {
		log.Printf("failed to write shared service state: %v", err)
	} else {
		defer func() {
			if err := clearSharedObserverStateIfOwned(observerStatePath, observerState); err != nil {
				log.Printf("failed to clear shared service state: %v", err)
			}
		}()
	}
	if managedLaunchAuthorized && observerOwner == "cli" && observerMode == managedObserverMode {
		managedPath := managedControlStatePath()
		if err := writeSharedObserverState(managedPath, observerState); err != nil {
			log.Printf("failed to write managed Splunk Observability Studio state: %v", err)
			_ = mainListener.Close()
			webCleanup()
			validatorManager.Shutdown(ctx)
			rcv.Shutdown(ctx)
			splunkExportController.Shutdown(ctx)
			splunkTracesController.Shutdown(ctx)
			return fmt.Errorf("write managed Splunk Observability Studio state: %w", err)
		} else {
			defer func() {
				if err := clearSharedObserverStateIfOwned(managedPath, observerState); err != nil {
					log.Printf("failed to clear managed Splunk Observability Studio state: %v", err)
				}
			}()
		}
	}

	serveErrors := make(chan error, 1)
	go func() {
		if err := srv.Serve(mainListener); err != nil && err != http.ErrServerClosed {
			serveErrors <- err
		}
	}()

	fmt.Fprint(os.Stderr, renderStartupBanner(mainAddr, otlpHTTPAddr, otlpGRPCAddr, usageBannerStatus(usageReporter, userConfig.manager)))
	warnStaleMCPPortConfigs(os.Stderr, port)
	usageReporter.ObserverStarted()

	go mcp.RunStdio(s, os.Stdin, os.Stdout, mcpParams...)

	if idle != nil {
		watchCtx, stopWatching := context.WithCancel(context.Background())
		defer stopWatching()
		ticker := time.NewTicker(idleCheckEvery(idleTimeout))
		defer ticker.Stop()
		go watchIdle(watchCtx, idle, idleTimeout, ticker.C, stopManaged)
		log.Printf("managed runtime will stop after %s without agent activity (%s=off disables)", idleTimeout, idleTimeoutEnv)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	var runErr error
	stopReason := usage.StopSignal
	select {
	case <-sig:
	case <-stopManaged:
	case err := <-serveErrors:
		stopReason = usage.StopCrash
		runErr = fmt.Errorf("HTTP server failed: %w", err)
		log.Printf("%v", runErr)
	}
	fmt.Fprintf(os.Stderr, "\nShutting down...\n")
	usageReporter.ObserverStopped(stopReason)

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shutCtx)
	webCleanup()
	validatorManager.Shutdown(shutCtx)
	rcv.Shutdown(shutCtx)
	logsController.Shutdown(shutCtx)
	splunkExportController.Shutdown(shutCtx)
	splunkTracesController.Shutdown(shutCtx)
	// Last, and on its own deadline, so a slow proxy cannot delay the shutdown
	// above and the pending stop count still gets its own chance to be sent.
	usageCtx, usageCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer usageCancel()
	if err := usageReporter.Shutdown(usageCtx); err != nil {
		log.Printf("[usage] final export failed: %v", err)
	}
	return runErr
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}

func defaultEnvFilePath() string {
	return userHome() + "/.obstudio/env"
}

// explicitEnvFilePath returns the env file named by flagValue, else by
// OBSTUDIO_ENV_FILE, else "". It never exits.
func explicitEnvFilePath(flagValue string) string {
	if value := strings.TrimSpace(flagValue); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv("OBSTUDIO_ENV_FILE"))
}

func configuredEnvFilePath(flagValue string) (string, bool) {
	if path := explicitEnvFilePath(flagValue); path != "" {
		return path, true
	}
	return defaultEnvFilePath(), false
}

func loadConfiguredEnvFile(flagValue string) error {
	path, explicit := configuredEnvFilePath(flagValue)
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) && !explicit {
			return nil
		}
		return fmt.Errorf("load env file %q: %w", path, err)
	}
	if err := loadEnvFile(path); err != nil {
		return err
	}
	log.Printf("loaded env file: %s", path)
	return nil
}

// Editor discoveries are fallbacks: explicit shell and env-file settings win.
func applyEditorEnvironmentDefaults() error {
	if strings.TrimSpace(os.Getenv("OBSTUDIO_RULES_WORKSPACE_ROOT")) == "" {
		if root := os.Getenv("OBSTUDIO_WORKSPACE_ROOT"); strings.TrimSpace(root) != "" {
			if err := os.Setenv("OBSTUDIO_RULES_WORKSPACE_ROOT", root); err != nil {
				return err
			}
		}
	}
	for _, suffix := range []string{"RULES_WORKSPACE_ROOT", "CODEX_PATH", "CLAUDE_PATH"} {
		key := "OBSTUDIO_" + suffix
		if value := os.Getenv("OBSTUDIO_EDITOR_DEFAULT_" + suffix); strings.TrimSpace(os.Getenv(key)) == "" && value != "" {
			if err := os.Setenv(key, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func loadEnvFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open env file %q: %w", path, err)
	}
	defer file.Close()

	preExistingEnv := existingEnvKeys()
	seenFileKeys := map[string]struct{}{}
	scanner := bufio.NewScanner(file)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		key, value, ok, err := parseEnvLine(scanner.Text())
		if err != nil {
			return fmt.Errorf("parse env file %q line %d: %w", path, lineNo, err)
		}
		if !ok {
			continue
		}
		if _, seen := seenFileKeys[key]; seen {
			continue
		}
		seenFileKeys[key] = struct{}{}
		if _, preExisting := preExistingEnv[key]; preExisting {
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return fmt.Errorf("set env %q from %q line %d: %w", key, path, lineNo, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read env file %q: %w", path, err)
	}
	return nil
}

func existingEnvKeys() map[string]struct{} {
	keys := map[string]struct{}{}
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			keys[key] = struct{}{}
		}
	}
	return keys
}

func parseEnvLine(line string) (string, string, bool, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false, nil
	}
	if strings.HasPrefix(trimmed, "export ") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "export "))
	}
	key, value, ok := strings.Cut(trimmed, "=")
	if !ok {
		return "", "", false, fmt.Errorf("expected KEY=VALUE")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", "", false, fmt.Errorf("missing key")
	}
	for _, r := range key {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			continue
		}
		return "", "", false, fmt.Errorf("invalid key %q", key)
	}
	value = strings.TrimSpace(value)
	if len(value) >= 2 {
		quote := value[0]
		// Strip matching outer quotes. Escape sequences are not processed —
		// values are taken verbatim (consistent with Docker .env semantics).
		if (quote == '"' || quote == '\'') && value[len(value)-1] == quote {
			value = value[1 : len(value)-1]
		}
	}
	return key, value, true, nil
}

func resolveRunConfig(config runConfig) runConfig {
	host := valueOrEnv(config.host, "HOST", "127.0.0.1")
	portExplicit := config.observerHTTPPort != "" || os.Getenv(observerPortEnv) != ""
	return runConfig{
		host:             host,
		observerHTTPPort: valueOrEnv(config.observerHTTPPort, observerPortEnv, defaultObserverHTTPPort),
		otlpHTTPPort:     valueOrEnv(config.otlpHTTPPort, "OTLP_HTTP_PORT", envOr("OTLP_PORT", "4318")),
		otlpGRPCHost:     valueOrEnv(config.otlpGRPCHost, "OTLP_GRPC_HOST", host),
		otlpGRPCPort:     valueOrEnv(config.otlpGRPCPort, "OTLP_GRPC_PORT", "4317"),
		envFile:          config.envFile,
		publicMCPURL:     valueOrEnv(config.publicMCPURL, observerPublicMCPURLEnv, ""),
		portExplicit:     portExplicit,
	}
}

type splunkMetricsExportConfigurator interface {
	Config() otlp.SplunkMetricsExporterConfig
	ConfigureKeepingActivity(otlp.SplunkMetricsExporterConfig) error
}

type splunkTracesExportConfigurator interface {
	Config() otlp.SplunkTracesExporterConfig
	ConfigureKeepingActivity(otlp.SplunkTracesExporterConfig) error
}

func newSplunkExportConfigurationRefresher(metrics splunkMetricsExportConfigurator, traces splunkTracesExportConfigurator, settings *connectionPersistence) api.SplunkExportConfigurationRefresher {
	return func() error {
		return settings.withConnectionLock("cloud", func() error {
			var values map[string]string
			if err := settings.withSettingsLock(func() error {
				var err error
				values, err = settings.values()
				return err
			}); err != nil {
				return err
			}
			return settings.refreshCloud(values, metrics, traces)
		})
	}
}

func exporterInfo(metricsController *otlp.SplunkMetricsExportController, tracesController *otlp.SplunkTracesExportController) map[string]api.ExporterInfo {
	info := map[string]api.ExporterInfo{}
	if metricsController != nil {
		status := metricsController.Status()
		if status.Configured && len(status.Endpoints) > 0 {
			info["splunkMetrics"] = api.ExporterInfo{
				Enabled:  status.Enabled,
				Endpoint: status.Endpoints[0],
			}
		}
	}
	if tracesController != nil {
		status := tracesController.Status()
		if status.Configured && len(status.Endpoints) > 0 {
			info["splunkTraces"] = api.ExporterInfo{
				Enabled:  status.Enabled,
				Endpoint: status.Endpoints[0],
			}
		}
	}
	if len(info) == 0 {
		return nil
	}
	return info
}

func valueOrEnv(value, envKey, fallback string) string {
	if value != "" {
		return value
	}
	return envOr(envKey, fallback)
}

// isAddrInUseError reports whether err (or any error it wraps) indicates a TCP
// listener could not bind because the address is already in use. It is cross-OS:
// errors.Is matches the syscall errno on both Unix (EADDRINUSE) and Windows
// (WSAEADDRINUSE, which the syscall package exposes as EADDRINUSE). The
// shared-port bind that gates the singleton decision is a stdlib net.Listen in
// our own ConnTracker, wrapped only with %w, so the syscall errno is always
// preserved up the chain — no string-matching fallback is needed.
func isAddrInUseError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, syscall.EADDRINUSE)
}

func validateRunConfig(config runConfig) error {
	allowDockerRuntimeEvalNonLoopback := envOr("OBSTUDIO_MODE", "") == dockerRuntimeEvalMode &&
		envBool(dockerRuntimeEvalAllowNonLoopbackBindEnv)
	if !isLoopbackBindHost(config.host) && !allowDockerRuntimeEvalNonLoopback {
		return errors.New("Splunk Observability Studio UI, REST API, MCP, and OTLP/HTTP require a loopback --host")
	}
	if !isLoopbackBindHost(config.otlpGRPCHost) {
		return errors.New("Splunk Observability Studio OTLP/gRPC requires a loopback --otlp-grpc-host")
	}
	if publicMCPURL := strings.TrimSpace(config.publicMCPURL); publicMCPURL != "" {
		if len(publicMCPURL) > observerPublicMCPURLMaxLength {
			return fmt.Errorf("%s exceeds %d bytes", observerPublicMCPURLEnv, observerPublicMCPURLMaxLength)
		}
		if _, err := normalizePublicMCPURL(publicMCPURL); err != nil {
			return err
		}
	}
	ports := []struct {
		flagName string
		label    string
		value    string
	}{
		{flagName: "--observer-http-port", label: "Splunk Observability Studio UI, REST API, and MCP HTTP", value: config.observerHTTPPort},
		{flagName: "--otlp-http-port", label: "OTLP/HTTP", value: config.otlpHTTPPort},
		{flagName: "--otlp-grpc-port", label: "OTLP/gRPC", value: config.otlpGRPCPort},
	}

	seen := map[int]string{}
	seenFlags := map[int]string{}
	for _, port := range ports {
		parsed, err := strconv.Atoi(port.value)
		if err != nil || parsed < 1 || parsed > 65_535 {
			return fmt.Errorf("%s must be a valid TCP port between 1 and 65535, got %q", port.flagName, port.value)
		}
		if otherLabel, ok := seen[parsed]; ok {
			return fmt.Errorf(
				"%s cannot use port %d; %s already uses that port (%s)",
				port.flagName,
				parsed,
				otherLabel,
				seenFlags[parsed],
			)
		}
		seen[parsed] = port.label
		seenFlags[parsed] = port.flagName
	}

	return nil
}

func normalizePublicMCPURL(raw string) (string, error) {
	normalized, err := normalizeSharedURL(raw, observerPublicMCPURLEnv)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return "", fmt.Errorf("invalid %s: %w", observerPublicMCPURLEnv, err)
	}
	if parsed.RawQuery != "" || parsed.ForceQuery {
		return "", fmt.Errorf("invalid %s: URL must not include a query", observerPublicMCPURLEnv)
	}
	hostname := strings.ToLower(parsed.Hostname())
	if address := net.ParseIP(hostname); address != nil {
		hostname = address.String()
	} else if strings.HasSuffix(hostname, ".") && isLoopbackSharedObserverHost(hostname) {
		hostname = strings.TrimSuffix(hostname, ".")
	}
	port := parsed.Port()
	if (parsed.Scheme == "https" && port == "443") || (parsed.Scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		parsed.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		parsed.Host = "[" + hostname + "]"
	} else {
		parsed.Host = hostname
	}
	return parsed.String(), nil
}

// registerWorkspaceWithRunningObserver tells the singleton that owns the OTLP
// ports to read .observe artifacts from this launch's workspace. A plain CLI
// launch registers its working directory; a launcher-owned process (extension
// or agent plugin) registers only an explicit OBSTUDIO_WORKSPACE_ROOT, so it
// never repoints the instance at an install directory. Failure is reported but
// never changes the exit-0 attach contract.
func registerWorkspaceWithRunningObserver(baseURL string) error {
	root := strings.TrimSpace(os.Getenv("OBSTUDIO_WORKSPACE_ROOT"))
	if root == "" {
		if envOr("OBSTUDIO_OWNER", "cli") != "cli" {
			return nil
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		root = cwd
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{"root": root, "at": time.Now().UnixMilli()})
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Post(baseURL+api.WorkspacePath, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %s", api.WorkspacePath, resp.Status)
	}
	return nil
}

func buildSharedObserverState(host, port string, publicMCPURLs ...string) sharedObserverState {
	connectHost := host
	switch connectHost {
	case "", "0.0.0.0", "::", "[::]":
		connectHost = "127.0.0.1"
	}

	baseURL := fmt.Sprintf("http://%s", net.JoinHostPort(connectHost, port))
	mcpURL := baseURL + "/mcp"
	if len(publicMCPURLs) > 0 && strings.TrimSpace(publicMCPURLs[0]) != "" {
		mcpURL = strings.TrimSpace(publicMCPURLs[0])
	}
	return sharedObserverState{
		BaseURL:   baseURL,
		HealthURL: baseURL + "/api/health",
		MCPURL:    mcpURL,
		PID:       os.Getpid(),
		UpdatedAt: time.Now().UTC(),
	}
}

func enabledStringOrDisabled(oneOrZero string) string {
	if strings.TrimSpace(oneOrZero) == "1" {
		return "Enabled"
	}
	return "Disabled"
}

func renderStartupBanner(mainAddr, otlpHTTPAddr, otlpGRPCAddr, usageStatus string) string {
	return fmt.Sprintf(
		"\nSplunk Observability Studio (collector)\n"+
			"  Telemetry Explorer:  %s\n"+
			"  OTLP/HTTP receiver:  http://%s\n"+
			"  OTLP/gRPC receiver:  %s\n"+
			"  MCP endpoint:        http://%s/mcp\n"+
			"  A&U telemetry:       %s\n"+
			"  Agent setup:         obstudio install --target=<agent>[,<agent>...]\n"+
			"\nEnvironment Variables\n"+
			"  OBSTUDIO_REGISTRATION_AND_AUTH_PROTOCOL: %s\n"+
			"  OBSTUDIO_O11Y_OAUTH_REGISTRATION_URL: %s\n"+
			"  OBSTUDIO_O11Y_OAUTH_RANDOM_CLIENT_NAME: %s\n\n",
		observerBrowserURL(mainAddr),
		otlpHTTPAddr,
		otlpGRPCAddr,
		mainAddr,
		usageStatus,
		strings.TrimSpace(os.Getenv("OBSTUDIO_REGISTRATION_AND_AUTH_PROTOCOL")),
		strings.TrimSpace(os.Getenv("OBSTUDIO_O11Y_OAUTH_REGISTRATION_URL")),
		enabledStringOrDisabled(strings.TrimSpace(os.Getenv("OBSTUDIO_O11Y_OAUTH_RANDOM_CLIENT_NAME"))),
	)
}

func observerBrowserURL(mainAddr string) string {
	host, port, err := net.SplitHostPort(mainAddr)
	if err != nil {
		return "http://" + mainAddr
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::", "[::]":
		host = "::1"
	}
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(strings.Trim(host, "[]"))
		if ip == nil || !ip.IsLoopback() {
			return "http://" + mainAddr
		}
	}
	return "http://" + net.JoinHostPort(host, port)
}
