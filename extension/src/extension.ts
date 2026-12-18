import { recoverableRulesDraft } from '../../shared/rules-draft.cjs';
import { cloudMutationTimeoutMs, logsMutationTimeoutMs } from '../../shared/connection-limits.cjs';
import * as cp from 'node:child_process';
import * as crypto from 'node:crypto';
import * as fs from 'node:fs';
import * as http from 'node:http';
import * as https from 'node:https';
import * as net from 'node:net';
import * as os from 'node:os';
import * as path from 'node:path';
import { performance } from 'node:perf_hooks';
import * as vscode from 'vscode';
import { credentialStorageHelp } from '../../shared/credential-storage-help.cjs';
import { hecEndpointHelpURL, hecTokenHelpURL } from '../../shared/hec-help.cjs';
import {
	agentSkillsBundleNeedsUpdate,
	createAgentIntegrationConfigFingerprint,
	codexObstudioHasNoAuthorization,
	getCodexObstudioSection,
	getCodexObstudioUrl,
	hasNoAuthorizationHeader,
	hasPreservedAgentSkillPath,
	isNewerAgentSkillsBundle,
	missingAgentSkills,
	readAgentSkillsManifest,
	shouldRefreshOwnedAgentIntegrationConfig,
	type AgentIntegrationConfigFingerprint,
	type AgentIntegrationManagedConfig,
} from './agent-integration-config';
import {
	buildObserverHealthUrl,
	buildObserverValidatorSummaryUrl,
	isLoopbackObserverHost,
	type ObserverHealth,
	type SharedObserverDiscovery,
	normalizeObserverBaseUrl,
	normalizeSharedObserverBaseUrl,
	normalizeSharedObserverHealthUrl,
	normalizeSharedObserverMCPUrl,
	observerPortFromUrl,
	observerBackendEnvironment,
	readSharedObserverDiscovery,
	resolveBackend,
	resolveEditorAgentExecutables,
} from './backend';
import {
	AsyncOperationQueue,
	AsyncSingleFlight,
	assertObserverRunCurrent,
	beginObserverStart,
	completeObserverStart,
	createObserverLifecycleState,
	failObserverStart,
	finishObserverRun,
	isObserverLifecycleCancelled,
	isObserverRunCurrent,
	operationCompletesWithin,
	stopObserverRun,
} from './observer-lifecycle';
import {
	createTrailingDebounce,
	loopbackPortsAreSimultaneouslyAvailable,
	registerObserverWorkspace,
	uniqueLoopbackPorts,
} from './observer-port-handoff';
import {
	getObserverErrorWebviewHtml,
	getObserverLoadingWebviewHtml,
	getObserverStoppedWebviewHtml,
	getObserverWebviewHtml,
	getStatusBarUpdate,
	getErrorMessage,
} from './webview-html';
import {
	describeObserverStartupFailure,
	formatObserverProbeMismatchMessage,
	formatObserverProbeUnavailableMessage,
	formatPortConflictMessage,
	getObserverProbeMismatchHint,
	getObserverProbeUnavailableHint,
	getObserverStartupHint,
	type ObserverPortRole,
} from './startup-errors';
import {
	auditReportUrl,
	cloudBridgeActionRequiresLifecycleSerialization,
	cloudStatusConnected,
	cloudStatusHasNoConfiguration,
	cloudStatusVersion,
	freeAccountSubmissionFailureIsOutcomeUnknown,
	initializeCloudBridgeState,
	initializeSplunkCloudStatus,
	isSupportedFreeAccountRegion,
	maxCloudDestinationBytes,
	observerCloudResponseError,
	parseFreeAccountSubmissionResult,
	parseObserverCloudResponseBody,
	parseStoredSplunkCloudConnection,
	skillDocsUrl,
	ObserverCloudResponseError,
	splunkCloudConnectionSecretKey,
	splunkSearchURLFromStatus,
	waitForO11yOAuthLoginOutcome,
	type CloudBridgeAction,
	type RegistrationAndAuthProtocol,
	type StoredSplunkCloudConnection,
} from './cloud-bridge';
import {
	collectObserverHostHTTPResponse,
	isLogsMutation,
	isObserverHostCancelEnvelope,
	isObserverHostRequestEnvelope,
	isObserverHostTelemetryEnvelope,
	observerHostResponseByteLimit,
	observerHostHTTPTimeoutMs,
	saveObserverHostFile,
	type ObserverHostCloudPayload,
	type ObserverHostRequest,
	type ObserverHostResponseEnvelope,
} from './observer-webview-host';
import { AttachedObserverStopNotifier } from './observer-stop-prompt';
import { ObserverWebviewTelemetry } from './observer-webview-telemetry';
import {
	forceTerminateProcess,
	gracefullyTerminateProcess,
	inspectListeningProcess,
	isObserverExecutablePath,
	processIsRunning,
	processExecutablePathsEqual,
	readListeningProcess,
	readProcessExecutablePath,
} from './process-control';
import {
	authorizeWithSISCIMD,
	computeSISCIMDSessionStatus,
	deleteSISCIMDOAuthSession,
	loadStoredSISCIMDOAuthSession,
	registerClientWithSIS,
	resolveSISCIMDOAuthScope,
	sisCIMDOAuthRedirectUri,
	storeSISCIMDOAuthSession,
	type SISCIMDOAuthConfiguration,
	type SISCIMDOAuthSession,
	type SISCIMDSessionStatus,
} from './sis-cimd-oauth';

// Extension-global observer state. The extension hosts one local observer process
// and optionally one WebView panel that embeds its UI.
let observerProcess: cp.ChildProcess | undefined;
let observerOutputChannel: vscode.OutputChannel | undefined;
let observerPanel: vscode.WebviewPanel | undefined;
let observerEndpoints: ObserverEndpointRoles | undefined;
let observerBaseUrl: string | undefined;
let editorCloudCleanupPending = false;
let observerStartupPromise: Promise<void> | undefined;
let observerConfigurationRestartOperation: Promise<void> | undefined;
const observerStopOperation = new AsyncSingleFlight();
const observerCloudLifecycleOperations = new AsyncOperationQueue();
let observerStatusBarItem: vscode.StatusBarItem | undefined;
let observerUsesSharedServer = false;
let observerWebviewRootUri: vscode.Uri | undefined;
let observerPanelTelemetry: ObserverWebviewTelemetry | undefined;
let observerDeactivationStarted = false;
// A plugin-started runtime stops itself when idle and the extension has no
// process to watch for it, so a failed request or a dropped telemetry socket
// asks once whether to restart. The user's answer is the only thing that starts it.
const attachedObserverStopNotifier = new AttachedObserverStopNotifier({
	isAttachedToExternalRuntime: () => observerUsesSharedServer
		&& observerEndpoints !== undefined
		&& observerExplicitStopIntentCount === 0
		&& !observerDeactivationStarted,
	isRuntimeUnreachable: async () => {
		const endpoints = observerEndpoints;
		return endpoints !== undefined
			&& (await probeObserver(endpoints, 500, { requireStableOtlp: false })).status === 'unavailable';
	},
	askToRestart: async () => await vscode.window.showInformationMessage(
		'Splunk Observability Studio stopped, probably after sitting idle. Restart it?',
		'Restart',
		'Not Now',
	) === 'Restart',
	restart: () => vscode.commands.executeCommand('observability-studio.restartObserver'),
	log: (message) => logObserverLifecycle(message),
});
let observerExplicitStopIntentCount = 0;
const observerHostRequestCancellations = new Map<string, () => void>();
let sisCIMDOAuthFlowPromise: Promise<boolean> | undefined;
let sisCIMDOAuthAbortController: AbortController | undefined;
let agentIntegrationPromptPromise: Promise<void> | undefined;
let agentIntegrationPromptGeneration = 0;
const agentIntegrationPromptInstallOperations = new Set<Promise<string[]>>();
const agentIntegrationConfigurationQueue = new AsyncOperationQueue();
const agentIntegrationConfigurationOperations = new Set<Promise<unknown>>();
const agentIntegrationConfigFingerprints = new Map<AgentIntegrationTarget, AgentIntegrationConfigFingerprint>();
let agentIntegrationPromptMcpUrl: string | undefined;
let agentIntegrationRefreshOperation: { key: string; promise: Promise<string[]> } | undefined;
let recentAgentIntegrationPrompts: Array<{ message: string }> = [];
const observerLifecycleState = createObserverLifecycleState();
let lastObserverPanelRenderKey: string | undefined;

const observerPanelViewType = 'observabilityStudioObserver';
const observerPanelTitle = 'Splunk Observability Studio – Telemetry Explorer';
const sharedObserverUrlSetting = 'sharedObserverUrl';
const sisCimdOAuthIssuerSetting = 'sisCimdOAuthIssuer';
const sisCimdOAuthClientIdSetting = 'sisCimdOAuthClientId';
const sisCimdOAuthRedirectUriSetting = 'sisCimdOAuthRedirectUri';
const sisCimdOAuthScopeSetting = 'sisCimdOAuthScope';
const sisCimdOAuthDevelopmentCaBundlePathSetting = 'sisCimdOAuthDevelopmentCaBundlePath';
// TODO(CIMD PoC): This is a single hardcoded default issuer/client-id pair, good enough for
// one local SIS instance and one demo tenant. Evaluate whether we need a real discovery step
// (realm/tenant selection, geo-IP-based realm resolution per the PRD) before this goes beyond PoC.
const sisCimdOAuthDefaultIssuer = 'https://127.0.0.1:9090/test-tenant/sis/v1/rg/cimd-demo';
const sisCimdOAuthDefaultClientId = 'https://127.0.0.1:9192/oauth/client-metadata.json';
const managedObserverHost = '127.0.0.1';
// The managed UI/REST/MCP-HTTP port is FIXED at 17900 to match the binary's
// own default (observer/cmd/obstudio: defaultObserverHTTPPort). It is no longer
// a user setting: obstudio is editor-agnostic, so a VS Code setting could never
// stay in sync with CLI/other-editor launches, and a fixed known port keeps
// write-once MCP agent configs valid. The extension does NOT pass this port to
// the spawned binary — the binary resolves 17900 itself — so an already-running
// obstudio can defer-and-attach rather than being told to fail loud. The
// mutable var exists solely so host tests can isolate onto a free port via the
// internal test command below.
const defaultManagedObserverPort = 17900;
let managedObserverPort = defaultManagedObserverPort;
const managedObserverStateFileName = 'managed-control.json';
const observerKind = 'obstudio';
const observerAPIVersion = 'v1';
const extensionManagedObserverOwner = 'vscode-extension';
const extensionManagedObserverMode = 'managed';
const sharedObserverStartupWindowMs = 15_000;
const workspaceFocusDebounceMs = 250;
const observerCloudRequestTimeoutMs = 15_000;
const observerShutdownTerminationTimeoutMs = 2_000;
const observerShutdownPostExitDelayMs = 300;
const observerExtensionUnloadDeadlineMs = 4_500;
const observerExtensionHandoffWindowMs = 6_500;
const observerExtensionHandoffMonitorIntervalMs = 250;
const observerExtensionHandoffPortCheckMs = 1_000;
const outdatedManagedObserverShutdownTimeoutMs = 5_000;
const outdatedManagedObserverForceShutdownTimeoutMs = 2_000;
const agentIntegrationPromptDismissedPrefix = 'agentIntegrationPromptDismissed.';
const agentSkillsBundleVersionPrefix = 'agentSkillsBundleVersion.';
const agentIntegrationConfigFingerprintPrefix = 'agentIntegrationConfigFingerprint.v1.';
const splunkCloudExportEnabledStateKey = 'splunkCloudExportEnabled.v1';
const splunkCloudCleanupPendingSecretKey = 'splunkCloudCleanupPending.v1';
const splunkCloudForgetPendingStateKey = 'splunkCloudForgetPending.v1';
const freeAccountRequestTimeoutMs = 30_000;

// The extension exposes a stable OTLP endpoint so instrumented apps can target a
// predictable localhost port.
const defaultObserverOtlpHttpPort = 4318;
const defaultObserverOtlpGrpcPort = 4317;
let observerOtlpHttpPort = defaultObserverOtlpHttpPort;
let observerOtlpGrpcPort = defaultObserverOtlpGrpcPort;
let observerOtlpHttpEndpoint = `http://${managedObserverHost}:${observerOtlpHttpPort}`;
let observerOtlpGrpcEndpoint = `${managedObserverHost}:${observerOtlpGrpcPort}`;
const splunkFreeEditionUrl = 'https://www.splunk.com/en_us/download/observability-cloud-free-edition.html';
const splunkFreeEditionTermsUrl = 'https://www.splunk.com/en_us/legal/splunk-observability-free-edition-terms.html';
const splunkRealmHelpUrl = 'https://help.splunk.com/en/splunk-observability-cloud/administer/org-reference-info/view-your-realm-api-endpoints-and-organization';
const splunkIngestTokenHelpUrl = 'https://help.splunk.com/en/splunk-observability-cloud/administer/authentication-and-security/authentication-tokens/org-access-tokens';
const splunkObservabilityDocsUrl = 'https://docs.splunk.com/Observability/get-started/welcome.html#nav-Welcome-to-Splunk-Observability-Cloud';
const splunkObservabilityCloudDemoUrl = 'https://www.splunk.com/en_us/resources/videos/watch-splunks-observability-cloud-demo.html';
const splunkObservabilityDataCourseUrl = 'https://education.splunk.com/elearning/getting-data-into-splunk-observability-cloud-elearning';

type InternalRuntimeState = {
	observerPort?: number;
	observerUrl?: string;
	panelHtml?: string;
	panelTitle?: string;
	panelVisible: boolean;
	sharedMode: boolean;
	statusBarCommand?: string;
	statusBarPresent: boolean;
	statusBarText?: string;
	validatorSummaryUrl?: string;
};

type AgentIntegrationTarget = 'claude-code' | 'codex' | 'cursor' | 'kiro';

type AgentIntegrationConfigFormat = 'json' | 'toml';

type AgentIntegrationSpec = {
	configFormat: AgentIntegrationConfigFormat;
	configPath: (home: string) => string;
	detectPaths: (home: string) => string[];
	jsonRemoteIncompatibleFields?: ReadonlyArray<'args' | 'command'>;
	jsonRemoteType?: 'http';
	label: string;
	skillsRoot: (home: string) => string;
	target: AgentIntegrationTarget;
};

type AgentIntegrationConfigState = 'different' | 'matching' | 'missing';

type ObserverEndpointRoles = {
	healthUrl: string;
	mcpUrl: string;
	restBaseUrl: string;
};

function observerEndpointRolesForBase(baseUrl: string): ObserverEndpointRoles {
	const restBaseUrl = normalizeSharedObserverBaseUrl(baseUrl);
	return {
		restBaseUrl,
		healthUrl: normalizeSharedObserverHealthUrl(buildObserverHealthUrl(restBaseUrl)),
		mcpUrl: normalizeSharedObserverMCPUrl(`${restBaseUrl}/mcp`),
	};
}

function observerEndpointRolesForDiscovery(
	discovery: SharedObserverDiscovery,
	restBaseUrl = discovery.baseUrl,
): ObserverEndpointRoles {
	const defaults = observerEndpointRolesForBase(restBaseUrl);
	return {
		...defaults,
		...(discovery.healthUrl === undefined ? {} : { healthUrl: discovery.healthUrl }),
		...(discovery.mcpUrl === undefined ? {} : { mcpUrl: discovery.mcpUrl }),
	};
}

function sharedDiscoveryMatchesRestBase(
	discovery: SharedObserverDiscovery,
	restBaseUrl: string,
): boolean {
	const discoveredBaseUrl = normalizeSharedObserverBaseUrl(discovery.baseUrl);
	const intendedBaseUrl = normalizeSharedObserverBaseUrl(restBaseUrl);
	if (discoveredBaseUrl === intendedBaseUrl) {
		return true;
	}
	const discovered = new URL(discoveredBaseUrl);
	const intended = new URL(intendedBaseUrl);
	const localAlias = (hostname: string) => hostname === 'localhost' || hostname === '127.0.0.1';
	const effectivePort = (value: URL) => value.port || (value.protocol === 'https:' ? '443' : '80');
	return localAlias(discovered.hostname)
		&& localAlias(intended.hostname)
		&& discovered.protocol === intended.protocol
		&& effectivePort(discovered) === effectivePort(intended)
		&& discovered.pathname === intended.pathname;
}

function readManagedObserverDiscovery(): SharedObserverDiscovery | undefined {
	const homeDir = os.homedir();
	return readSharedObserverDiscovery(
		homeDir,
		path.join(homeDir, '.obstudio', managedObserverStateFileName),
	);
}

function preferredObserverDiscoveryForBase(
	restBaseUrl: string,
	...discoveries: Array<SharedObserverDiscovery | undefined>
): SharedObserverDiscovery | undefined {
	const matching = discoveries.filter(
		(discovery): discovery is SharedObserverDiscovery => discovery !== undefined
			&& sharedDiscoveryMatchesRestBase(discovery, restBaseUrl),
	);
	return matching[0];
}

function setObserverEndpoints(endpoints: ObserverEndpointRoles | undefined): void {
	observerEndpoints = endpoints;
	observerBaseUrl = endpoints?.restBaseUrl;
	if (endpoints !== undefined) {
		attachedObserverStopNotifier.reset();
	}
}

type ObserverProbeOptions = {
	requireStableOtlp: boolean;
};

type ObserverProbeResult =
	| {
		health: ObserverHealth;
		status: 'ready';
	}
	| { error: Error; status: 'unavailable' }
	| { reason: string; retryable?: boolean; status: 'mismatch' };

function observerProbeMayRecover(result: ObserverProbeResult): boolean {
	return result.status === 'unavailable'
		|| (result.status === 'mismatch' && result.retryable === true);
}

type PortReservation = {
	port: number;
	role: ObserverPortRole;
	settingName?: string;
};

type StartupHintCarrier = {
	startupHint?: string;
	startupTitle?: string;
};

type ManagedPortObserverRetirement =
	| { status: 'ignored' }
	| { status: 'not-applicable' }
	| { pid?: number; port?: number; status: 'restart-required'; version?: string }
	| { status: 'retired' };

function observerRestartRequiredError(
	retirement: Extract<ManagedPortObserverRetirement, { status: 'restart-required' }>,
	bundleVersion: string,
): Error {
	const portLabel = retirement.port === undefined
		? 'an unknown localhost port'
		: `localhost port ${retirement.port}`;
	const pidLabel = retirement.pid === undefined
		? 'PID unavailable'
		: `PID ${retirement.pid}`;
	// The conflicting instance may be a CLI, another editor, or a terminal — not a
	// VS Code window — so restarting VS Code won't necessarily clear it. Direct the
	// user to terminate the process by PID (or by port when the PID is unknown).
	const terminateAction = retirement.pid === undefined
		? `Terminate the other Splunk Observability Studio instance on ${portLabel}, then run Splunk Observability Studio: Start or reload the window.`
		: `Terminate the process (${pidLabel}), then run Splunk Observability Studio: Start or reload the window.`;
	const identityClause = retirement.version === undefined
		? `Splunk Observability Studio on ${portLabel} (${pidLabel}) could not be verified as bundled version ${bundleVersion}.`
		: `Splunk Observability Studio ${retirement.version} on ${portLabel} (${pidLabel}) does not match bundled version ${bundleVersion}.`;
	const restartMessage = `${identityClause} Only one Splunk Observability Studio instance can run at a time. ${terminateAction}`;
	const restartError = new Error(restartMessage);
	Object.assign(restartError, {
		startupHint: terminateAction,
		startupTitle: 'Restart required',
	});
	return restartError;
}

const agentIntegrationSpecs: AgentIntegrationSpec[] = [
	{
		target: 'codex',
		label: 'Codex',
		configFormat: 'toml',
		configPath: (home) => path.join(home, '.codex', 'config.toml'),
		detectPaths: (home) => [path.join(home, '.codex')],
		skillsRoot: (home) => path.join(home, '.codex', 'skills'),
	},
	{
		target: 'claude-code',
		label: 'Claude Code',
		configFormat: 'json',
		configPath: (home) => path.join(home, '.claude.json'),
		detectPaths: (home) => [path.join(home, '.claude'), path.join(home, '.claude.json')],
		jsonRemoteType: 'http',
		skillsRoot: (home) => path.join(home, '.claude', 'skills'),
	},
	{
		target: 'cursor',
		label: 'Cursor',
		configFormat: 'json',
		configPath: (home) => path.join(home, '.cursor', 'mcp.json'),
		detectPaths: (home) => [path.join(home, '.cursor')],
		jsonRemoteType: 'http',
		skillsRoot: (home) => path.join(home, '.cursor', 'skills'),
	},
	{
		target: 'kiro',
		label: 'Kiro',
		configFormat: 'json',
		configPath: (home) => path.join(home, '.kiro', 'settings', 'mcp.json'),
		detectPaths: (home) => [path.join(home, '.kiro')],
		jsonRemoteIncompatibleFields: ['command', 'args'],
		skillsRoot: (home) => path.join(home, '.kiro', 'skills'),
	},
];

export async function activate(context: vscode.ExtensionContext) {
	observerDeactivationStarted = false;
	observerOutputChannel = vscode.window.createOutputChannel('Splunk Observability Studio');
	context.subscriptions.push(observerOutputChannel);
	logObserverLifecycle(`Extension ${getBundleVersion(context)} activated.`);

	context.subscriptions.push(
		vscode.window.registerWebviewPanelSerializer(observerPanelViewType, {
			async deserializeWebviewPanel(webviewPanel: vscode.WebviewPanel) {
				observerPanel = webviewPanel;
				configureObserverPanel(webviewPanel, context);
				logObserverLifecycle('Restored Splunk Observability Studio webview panel.');
				webviewPanel.webview.html = getObserverLoadingWebviewHtml();
				try {
					await ensureObserverRunning(context);
					refreshObserverPanel();
					void maybeOfferDetectedAgentIntegrations(context);
				} catch {
					refreshObserverPanel();
				}
			},
		}),
	);
	context.subscriptions.push(vscode.workspace.onDidChangeConfiguration((event) => {
		if (!event.affectsConfiguration(`observability-studio.${sharedObserverUrlSetting}`)) {
			return;
		}
		void enqueueObserverConfigurationRestart(context).catch((error) => {
			logObserverLifecycle(`Splunk Observability Studio configuration restart failed: ${getErrorMessage(error)}`);
		});
	}));
	// The observer is one shared instance with a single active workspace, so the
	// window the user settles on decides which repo's .observe artifacts every
	// Explorer reads. Losing focus cancels a pending registration, so quick
	// window switching registers only the window that kept focus.
	const focusRegistration = createTrailingDebounce(registerWindowWorkspaceWithObserver, workspaceFocusDebounceMs);
	context.subscriptions.push(
		vscode.window.onDidChangeWindowState((state) => {
			if (state.focused) {
				focusRegistration.schedule();
			} else {
				focusRegistration.cancel();
			}
		}),
		{ dispose: () => focusRegistration.cancel() },
	);

	// Status bar item reflects observer state and opens the observer menu.
	observerStatusBarItem = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Right, 100);
	updateStatusBar('starting');
	observerStatusBarItem.show();
	logObserverLifecycle('Status bar item created.');

	// Start the packaged observer as soon as the extension activates so the UI
	// and OTLP receiver are ready before the user opens the panel.
	void ensureObserverRunning(context).catch((error) => {
		if (isObserverLifecycleCancelled(error)) {
			return;
		}
		const message = getErrorMessage(error);
		appendObserverOutputLine(`Splunk Observability Studio startup failed: ${message}`);
		void vscode.window.showErrorMessage(`Splunk Observability Studio could not start: ${message}`);
	});
	void ensureObserverRunning(context)
		.then(() => maybeOfferDetectedAgentIntegrations(context))
		.catch((error) => {
			if (isObserverLifecycleCancelled(error)) {
				return;
			}
			logObserverLifecycle(`Skipping automatic agent integration prompt: ${getErrorMessage(error)}`);
		});

	const openObserverDisposable = vscode.commands.registerCommand('observability-studio.openObserver', async () => {
		await settleObserverConfigurationRestart();
		await openObserverPanel(context);
	});

	const statusMenuDisposable = vscode.commands.registerCommand('observability-studio.statusMenu', async () => {
		if (observerLifecycleState.status === 'running') {
			const pick = await vscode.window.showQuickPick(
				[
					{ label: '$(window) Open', id: 'open' },
					{ label: '$(debug-restart) Restart', id: 'restart' },
					{ label: '$(debug-stop) Stop', id: 'stop' },
					{ label: '$(output) Show Output Log', id: 'log' },
				],
				{
					placeHolder: observerUsesSharedServer
						? `Splunk Observability Studio is reusing ${observerBaseUrl ?? 'a shared backend'}`
						: `Splunk Observability Studio is running at ${observerBaseUrl ?? `http://${managedObserverHost}:${observerLifecycleState.port ?? '?'}`}`,
				},
			);
			if (pick?.id === 'open') {
				void vscode.commands.executeCommand('observability-studio.openObserver');
			} else if (pick?.id === 'restart') {
				void vscode.commands.executeCommand('observability-studio.restartObserver');
			} else if (pick?.id === 'stop') {
				void vscode.commands.executeCommand('observability-studio.stopObserver');
			} else if (pick?.id === 'log') {
				observerOutputChannel?.show();
			}
		} else if (observerLifecycleState.status === 'starting') {
			const pick = await vscode.window.showQuickPick(
				[
					{ label: '$(debug-stop) Stop', id: 'stop' },
					{ label: '$(debug-restart) Restart', id: 'restart' },
					{ label: '$(output) Show Output Log', id: 'log' },
				],
				{ placeHolder: 'Splunk Observability Studio is starting...' },
			);
			if (pick?.id === 'stop') {
				void vscode.commands.executeCommand('observability-studio.stopObserver');
			} else if (pick?.id === 'restart') {
				void vscode.commands.executeCommand('observability-studio.restartObserver');
			} else if (pick?.id === 'log') {
				observerOutputChannel?.show();
			}
		} else {
			const pick = await vscode.window.showQuickPick(
				[
					{ label: '$(play) Start', id: 'start' },
					{ label: '$(output) Show Output Log', id: 'log' },
				],
				{
					placeHolder: observerLifecycleState.startupError
						? `Splunk Observability Studio failed: ${observerLifecycleState.startupError}`
						: 'Splunk Observability Studio is stopped',
				},
			);
			if (pick?.id === 'start') {
				void vscode.commands.executeCommand('observability-studio.startObserver');
			} else if (pick?.id === 'log') {
				observerOutputChannel?.show();
			}
		}
	});

	const startDisposable = vscode.commands.registerCommand('observability-studio.startObserver', async () => {
		await settleObserverConfigurationRestart();
		if (observerLifecycleState.status === 'running') {
			void vscode.window.showInformationMessage('Splunk Observability Studio is already running.');
		}
		if (observerLifecycleState.status === 'starting') {
			void vscode.window.showInformationMessage('Splunk Observability Studio is already starting.');
		}
		try {
			await ensureObserverRunning(context);
			refreshObserverPanel();
			void maybeOfferDetectedAgentIntegrations(context);
		} catch (error) {
			if (isObserverLifecycleCancelled(error)) {
				refreshObserverPanel();
				return;
			}
			const message = getErrorMessage(error);
			void vscode.window.showErrorMessage(`Splunk Observability Studio could not start: ${message}`);
			refreshObserverPanel();
		}
	});

	const stopDisposable = vscode.commands.registerCommand('observability-studio.stopObserver', async () => {
		observerExplicitStopIntentCount += 1;
		try {
			await settleObserverConfigurationRestart();
			const wasIdle = observerProcess === undefined
				&& observerStartupPromise === undefined
				&& observerBaseUrl === undefined
				&& observerLifecycleState.status === 'stopped';
			await stopObserver();
			void vscode.window.showInformationMessage(
				wasIdle
					? 'Splunk Observability Studio is not running.'
					: 'Splunk Observability Studio stopped.',
			);
		} finally {
			observerExplicitStopIntentCount -= 1;
		}
	});

	const restartDisposable = vscode.commands.registerCommand('observability-studio.restartObserver', async () => {
		let restartGeneration: number;
		observerExplicitStopIntentCount += 1;
		try {
			await settleObserverConfigurationRestart();
			await stopObserver();
			restartGeneration = observerLifecycleState.currentRunId;
		} finally {
			observerExplicitStopIntentCount -= 1;
		}
		try {
			await ensureObserverRunning(context, restartGeneration);
			refreshObserverPanel();
			void maybeOfferDetectedAgentIntegrations(context);
		} catch (error) {
			if (isObserverLifecycleCancelled(error)) {
				refreshObserverPanel();
				return;
			}
			const message = getErrorMessage(error);
			void vscode.window.showErrorMessage(`Splunk Observability Studio could not start: ${message}`);
			refreshObserverPanel();
		}
	});

	const signInToSISWithCIMDDisposable = vscode.commands.registerCommand(
		'observability-studio.signInToSISWithCIMD',
		() => runSISCIMDOAuthCommand(context),
	);

	const clearSISSessionDisposable = vscode.commands.registerCommand(
		'observability-studio.clearSISSession',
		() => clearSISSession(context),
	);

	const configureCodexDisposable = vscode.commands.registerCommand(
		'observability-studio.configureCodexMCP',
		() => configureAgentMCP(context, 'codex', 'Codex'),
	);
	const configureClaudeDisposable = vscode.commands.registerCommand(
		'observability-studio.configureClaudeCodeMCP',
		() => configureAgentMCP(context, 'claude-code', 'Claude Code'),
	);
	const configureCursorDisposable = vscode.commands.registerCommand(
		'observability-studio.configureCursorMCP',
		() => configureAgentMCP(context, 'cursor', 'Cursor'),
	);
	const configureKiroDisposable = vscode.commands.registerCommand(
		'observability-studio.configureKiroMCP',
		() => configureAgentMCP(context, 'kiro', 'Kiro'),
	);
	const internalConfigureDetectedAgentsDisposable = vscode.commands.registerCommand(
		'observability-studio.internal.configureDetectedAgentIntegrations',
		() => configureDetectedAgentIntegrations(context),
	);
	const internalGetAgentIntegrationPromptsDisposable = vscode.commands.registerCommand(
		'observability-studio.internal.getAgentIntegrationPrompts',
		() => recentAgentIntegrationPrompts.map((item) => ({ ...item })),
	);
	const internalClearAgentIntegrationPromptsDisposable = vscode.commands.registerCommand(
		'observability-studio.internal.clearAgentIntegrationPrompts',
		() => {
			recentAgentIntegrationPrompts = [];
		},
	);
	const internalResetAgentIntegrationPromptStateDisposable = vscode.commands.registerCommand(
		'observability-studio.internal.resetAgentIntegrationPromptState',
		async () => {
			agentIntegrationPromptGeneration += 1;
			while (agentIntegrationPromptInstallOperations.size > 0) {
				await Promise.allSettled([...agentIntegrationPromptInstallOperations]);
			}
			await waitForAgentIntegrationConfigurationCompletion();
			await waitForObserverConfigurationRestartCompletion().catch(() => undefined);
			agentIntegrationPromptGeneration += 1;
			while (agentIntegrationPromptInstallOperations.size > 0) {
				await Promise.allSettled([...agentIntegrationPromptInstallOperations]);
			}
			await waitForAgentIntegrationConfigurationCompletion();
			await waitForAgentIntegrationRefreshCompletion().catch(() => undefined);
			await waitForAgentIntegrationConfigurationCompletion();
			agentIntegrationPromptPromise = undefined;
			agentIntegrationPromptMcpUrl = undefined;
			recentAgentIntegrationPrompts = [];
			agentIntegrationConfigFingerprints.clear();
			await Promise.all(agentIntegrationSpecs.flatMap(({ target }) => [
				context.globalState.update(integrationPromptDismissalKey(target), undefined),
				context.globalState.update(`${agentSkillsBundleVersionPrefix}${target}`, undefined),
				context.globalState.update(agentIntegrationConfigFingerprintKey(target), undefined),
			]));
		},
	);
	const internalWaitForAgentIntegrationRefreshDisposable = vscode.commands.registerCommand(
		'observability-studio.internal.waitForAgentIntegrationRefresh',
		async () => {
			await waitForAgentIntegrationRefreshCompletion();
		},
	);
	const internalStateDisposable = vscode.commands.registerCommand(
		'observability-studio.internal.getRuntimeState',
		(): InternalRuntimeState => ({
			observerPort: observerLifecycleState.port,
			observerUrl: observerBaseUrl,
			panelHtml: observerPanel?.webview.html,
			panelTitle: observerPanel?.title,
			panelVisible: observerPanel !== undefined,
			sharedMode: observerUsesSharedServer,
			statusBarCommand: getStatusBarCommandId(observerStatusBarItem),
			statusBarPresent: observerStatusBarItem !== undefined,
			statusBarText: observerStatusBarItem?.text,
			validatorSummaryUrl: observerBaseUrl === undefined
				? undefined
				: buildObserverValidatorSummaryUrl(observerBaseUrl),
		}),
	);
	const deleteSecretForTest = context.secrets.delete.bind(context.secrets);
	let updateStateForTest = context.globalState.update.bind(context.globalState);
	let restoreCloudMigrationStateForTest: (() => void) | undefined;
	const internalTestDisposables = context.extensionMode === vscode.ExtensionMode.Test
		? [
			vscode.commands.registerCommand('observability-studio.internal.agentSkillsBundleVersionForTest', async (target: AgentIntegrationTarget, version?: string) => {
				if (!agentIntegrationSpecs.some((spec) => spec.target === target)) { throw new Error('Unknown integration'); }
				if (version !== undefined) {
					// Simulate a version update from another extension host.
					await context.globalState.update(`${agentSkillsBundleVersionPrefix}${target}`, version);
				}
				return getStoredSkillsBundleVersion(context, target);
			}),
			vscode.commands.registerCommand('observability-studio.internal.refreshOwnedAgentIntegrationsForTest', () => {
				if (observerEndpoints === undefined) { throw new Error('Studio is not running'); }
				return refreshOwnedAgentIntegrationConfig(
					context, getDetectedAgentIntegrations(), observerEndpoints.mcpUrl, getBundledAgentSkills(context),
				);
			}),
			vscode.commands.registerCommand('observability-studio.internal.isolateCloudMigrationStateForTest', (enabled: boolean) => observerCloudLifecycleOperations.run(async () => {
				restoreCloudMigrationStateForTest?.();
				restoreCloudMigrationStateForTest = undefined;
				if (!enabled) { return; }
				const values = new Map<string, unknown>();
				const keys = new Set([splunkCloudExportEnabledStateKey, 'splunkCloudStorageMigrated.v1', splunkCloudForgetPendingStateKey]);
				const get = context.globalState.get.bind(context.globalState);
				const update = updateStateForTest;
				context.globalState.get = ((key: string, fallback?: unknown) => {
					if (!keys.has(key)) { return get(key, fallback); }
					return values.has(key) ? values.get(key) : fallback;
				}) as typeof context.globalState.get;
				updateStateForTest = async (key, value) => {
					if (!keys.has(key)) { return update(key, value); }
					if (value === undefined) { values.delete(key); } else { values.set(key, value); }
				};
				context.globalState.update = updateStateForTest;
				restoreCloudMigrationStateForTest = () => {
					context.globalState.get = get;
					context.globalState.update = update;
					updateStateForTest = update;
				};
			})),
			vscode.commands.registerCommand('observability-studio.internal.seedCloudMigrationForTest', (value: string, enabled: boolean) => observerCloudLifecycleOperations.run(async () => {
				editorCloudCleanupPending = false;
				await context.globalState.update(splunkCloudExportEnabledStateKey, enabled);
				await context.globalState.update('splunkCloudStorageMigrated.v1', undefined);
				await context.globalState.update(splunkCloudForgetPendingStateKey, undefined);
				await context.secrets.delete(splunkCloudCleanupPendingSecretKey);
				await context.secrets.store(splunkCloudConnectionSecretKey, value);
			})),
			vscode.commands.registerCommand('observability-studio.internal.cloudMigrationStateForTest', () => observerCloudLifecycleOperations.run(async () => ({
				hasToken: (await context.secrets.get(splunkCloudConnectionSecretKey))!==undefined,
				enabled: context.globalState.get<boolean>(splunkCloudExportEnabledStateKey),
				complete: context.globalState.get<boolean>('splunkCloudStorageMigrated.v1')===true,
				...(context.globalState.get<boolean>(splunkCloudForgetPendingStateKey) === true ? { forgetPending: true } : {}),
			}))),
			vscode.commands.registerCommand('observability-studio.internal.cloudCleanupPendingForTest', async () => (await context.secrets.get(splunkCloudCleanupPendingSecretKey)) === '1'),
			vscode.commands.registerCommand('observability-studio.internal.failCloudCleanupForTest', (fail: boolean, failMarker = false) => {
				context.globalState.update = (key, value) => failMarker && key === 'splunkCloudStorageMigrated.v1' ? Promise.reject(new Error('editor state unavailable')) : updateStateForTest(key, value);
				context.secrets.delete = async (key: string) => {
					if (fail && key === splunkCloudConnectionSecretKey) {
						throw new Error('editor provider unavailable');
					}
					await deleteSecretForTest(key);
				};
			}),
			vscode.commands.registerCommand('observability-studio.internal.hostRequestForTest', (message: unknown) => {
				if (!isObserverHostRequestEnvelope(message)) { throw new Error('Invalid host request envelope'); }
				return performObserverHostRequest(context, message.request, new AbortController().signal);
			}),

			vscode.commands.registerCommand(
				'observability-studio.internal.cloudActionForTest',
				(action: CloudBridgeAction, payload?: ObserverHostCloudPayload) => performCloudBridgeAction(context, { action, payload }),
			),
			vscode.commands.registerCommand(
				'observability-studio.internal.createFreeAccountForTest',
				() => performCloudBridgeAction(context, {
					action: 'create-free-account',
					payload: {
						email: 'ada@example.com',
						firstName: 'Ada',
						lastName: 'Lovelace',
						region: 'us',
						termsAccepted: true,
					},
				}),
			),
			vscode.commands.registerCommand(
				'observability-studio.internal.resolveCloudRealmForTest',
				() => performCloudBridgeAction(context, {
					action: 'resolve-realm',
					payload: { destination: 'https://app.us1.signalfx.com' },
				}),
			),
			vscode.commands.registerCommand(
				'observability-studio.internal.setObserverOtlpPortsForTest',
				(value?: { grpc?: unknown; http?: unknown }) => {
					if (observerLifecycleState.status !== 'stopped' || observerStartupPromise !== undefined) {
						throw new Error(
							'Splunk Observability Studio must be stopped before changing test OTLP ports '
							+ `(status=${observerLifecycleState.status}, startup=${observerStartupPromise === undefined ? 'idle' : 'active'}).`,
						);
					}
					const nextHttpPort = parseInternalTestPort(value?.http, defaultObserverOtlpHttpPort);
					const nextGrpcPort = parseInternalTestPort(value?.grpc, defaultObserverOtlpGrpcPort);
					if (nextHttpPort === nextGrpcPort) {
						throw new Error('Splunk Observability Studio test OTLP ports must be distinct.');
					}
					observerOtlpHttpPort = nextHttpPort;
					observerOtlpGrpcPort = nextGrpcPort;
					observerOtlpHttpEndpoint = `http://${managedObserverHost}:${observerOtlpHttpPort}`;
					observerOtlpGrpcEndpoint = `${managedObserverHost}:${observerOtlpGrpcPort}`;
				},
			),
			vscode.commands.registerCommand(
				'observability-studio.internal.setManagedObserverPortForTest',
				(value?: unknown) => {
					// The UI port is read only at the next managed start, so this
					// may be set at any lifecycle point (unlike the OTLP ports,
					// which are bound live). Tests set it before stopping/starting.
					if (value === undefined) {
						managedObserverPort = defaultManagedObserverPort;
						return;
					}
					managedObserverPort = parseInternalTestPort(value, defaultManagedObserverPort);
				},
			),
			vscode.commands.registerCommand(
				'observability-studio.internal.holdCloudLifecycleForHandoffTest',
				async () => {
					let markStarted!: () => void;
					const started = new Promise<void>((resolve) => { markStarted = resolve; });
					const hold = observerCloudLifecycleOperations.run(async () => {
						markStarted();
						await delay(observerExtensionHandoffWindowMs + 500);
					});
					void hold.catch((error) => {
						logObserverLifecycle(`Cloud lifecycle test hold failed: ${getErrorMessage(error)}`);
					});
					await started;
				},
			),
		]
		: [];

	context.subscriptions.push(openObserverDisposable);
	context.subscriptions.push(statusMenuDisposable);
	context.subscriptions.push(startDisposable);
	context.subscriptions.push(stopDisposable);
	context.subscriptions.push(restartDisposable);
	context.subscriptions.push(signInToSISWithCIMDDisposable);
	context.subscriptions.push(clearSISSessionDisposable);
	context.subscriptions.push(configureCodexDisposable);
	context.subscriptions.push(configureClaudeDisposable);
	context.subscriptions.push(configureCursorDisposable);
	context.subscriptions.push(configureKiroDisposable);
	context.subscriptions.push(internalConfigureDetectedAgentsDisposable);
	context.subscriptions.push(internalGetAgentIntegrationPromptsDisposable);
	context.subscriptions.push(internalClearAgentIntegrationPromptsDisposable);
	context.subscriptions.push(internalResetAgentIntegrationPromptStateDisposable);
	context.subscriptions.push(internalWaitForAgentIntegrationRefreshDisposable);
	context.subscriptions.push(internalStateDisposable);
	context.subscriptions.push(...internalTestDisposables);
	context.subscriptions.push(observerStatusBarItem);
	context.subscriptions.push({
		dispose: () => {
			sisCIMDOAuthAbortController?.abort();
			disposeObserverForExtensionUnload('Extension disposed');
		},
	});
}

export async function deactivate(): Promise<void> {
	observerDeactivationStarted = true;
	sisCIMDOAuthAbortController?.abort();
	await shutdownObserverForExtensionUnload('Extension deactivated');
}

// Single source of truth shared with the Go backend's own OBSTUDIO_REGISTRATION_AND_AUTH_PROTOCOL
// read (observer/internal/api/splunk_export.go) -- the extension reads the same process env var
// directly rather than keeping an independent VS Code setting in sync with it. See
// docs/o11y-oauth-mcp-gateway-impact.md §5.
function getRegistrationAndAuthProtocol(): RegistrationAndAuthProtocol {
	const raw = (process.env.OBSTUDIO_REGISTRATION_AND_AUTH_PROTOCOL ?? '').trim().toUpperCase();
	return raw === 'CIMD' || raw === 'O11Y_OAUTH' ? raw : 'NONE';
}

function getSISCIMDOAuthConfiguration(): SISCIMDOAuthConfiguration {
	const configuration = vscode.workspace.getConfiguration('observability-studio');
	const issuer = configuration.get<string>(sisCimdOAuthIssuerSetting)?.trim() || sisCimdOAuthDefaultIssuer;
	const clientId = configuration.get<string>(sisCimdOAuthClientIdSetting)?.trim() || sisCimdOAuthDefaultClientId;
	const scope = resolveSISCIMDOAuthScope(configuration.get<string>(sisCimdOAuthScopeSetting));
	const redirectUri = configuration.get<string>(sisCimdOAuthRedirectUriSetting)?.trim()
		|| sisCIMDOAuthRedirectUri;
	const developmentCaBundlePath = configuration
		.get<string>(sisCimdOAuthDevelopmentCaBundlePathSetting)?.trim() || undefined;

	if (scope === '') {
		throw new Error('Set observability-studio.sisCimdOAuthScope to at least one SIS-supported scope.');
	}
	if (redirectUri !== sisCIMDOAuthRedirectUri) {
		throw new Error(`CIMD requires the fixed callback ${sisCIMDOAuthRedirectUri}.`);
	}

	return {
		clientId,
		developmentCaBundlePath,
		issuer,
		redirectUri,
		scope,
	};
}

// Thin delegators to sis-cimd-oauth.ts's vscode-independent session-storage functions,
// supplying the pieces only the extension host has (context.secrets, the configured
// SIS endpoints, whether a sign-in is currently pending) -- see that module for the
// actual storage/restore/redaction logic and its tests.
async function loadCurrentSISCIMDOAuthSession(
	context: vscode.ExtensionContext,
): Promise<SISCIMDOAuthSession | undefined> {
	return loadStoredSISCIMDOAuthSession(context.secrets, getSISCIMDOAuthConfiguration());
}

async function hasCurrentSISSession(context: vscode.ExtensionContext): Promise<boolean> {
	return await loadCurrentSISCIMDOAuthSession(context) !== undefined;
}

async function currentSISCIMDSessionStatus(context: vscode.ExtensionContext): Promise<SISCIMDSessionStatus> {
	return computeSISCIMDSessionStatus(
		context.secrets,
		getSISCIMDOAuthConfiguration(),
		sisCIMDOAuthFlowPromise !== undefined,
	);
}

async function signInToSISWithCIMD(context: vscode.ExtensionContext): Promise<boolean> {
	if (sisCIMDOAuthFlowPromise !== undefined) {
		return sisCIMDOAuthFlowPromise;
	}

	const abortController = new AbortController();
	sisCIMDOAuthAbortController = abortController;
	sisCIMDOAuthFlowPromise = performSISCIMDOAuthSignIn(context, abortController);
	try {
		return await sisCIMDOAuthFlowPromise;
	} finally {
		abortController.abort();
		if (sisCIMDOAuthAbortController === abortController) {
			sisCIMDOAuthAbortController = undefined;
		}
		sisCIMDOAuthFlowPromise = undefined;
	}
}

async function performSISCIMDOAuthSignIn(
	context: vscode.ExtensionContext,
	abortController: AbortController,
): Promise<boolean> {
	if (await hasCurrentSISSession(context)) {
		return true;
	}

	const session = await vscode.window.withProgress(
		{
			cancellable: true,
			location: vscode.ProgressLocation.Notification,
			title: 'Setting up SIS sign-in with CIMD',
		},
		async (progress, cancellationToken) => {
			const cancellationDisposable = cancellationToken.onCancellationRequested(() => abortController.abort());
			progress.report({ message: 'Validating client metadata and SIS discovery...' });
			try {
				return await authorizeWithSISCIMD(getSISCIMDOAuthConfiguration(), async (authorizationUrl) => {
					progress.report({ message: 'Complete authorization in your browser...' });
					return vscode.env.openExternal(vscode.Uri.parse(authorizationUrl.toString()));
				}, abortController.signal);
			} finally {
				cancellationDisposable.dispose();
			}
		},
	);
	if (abortController.signal.aborted) {
		throw new Error('CIMD setup was cancelled.');
	}

	await storeSISCIMDOAuthSession(context.secrets, session);
	return true;
}

function o11yOAuthSessionStatusFromResponse(value: unknown): O11yOAuthSessionStatus {
	const record = typeof value === 'object' && value !== null ? value as Record<string, unknown> : undefined;
	const phase = record?.phase;
	if (phase !== 'connected' && phase !== 'disconnected' && phase !== 'error' && phase !== 'pending') {
		throw new Error('Splunk Observability Studio returned an invalid O11y OAuth session response.');
	}
	const optionalString = (field: string): string | undefined => {
		const fieldValue = record?.[field];
		return typeof fieldValue === 'string' ? fieldValue : undefined;
	};
	return {
		connectedAt: optionalString('connectedAt'),
		error: optionalString('error'),
		expiresAt: optionalString('expiresAt'),
		issuer: optionalString('issuer'),
		orgId: optionalString('orgId'),
		phase,
		realm: optionalString('realm'),
	};
}

function o11yOAuthLoginStartResultFromResponse(value: unknown): { authorizationUrl: string } {
	const authorizationUrl = typeof value === 'object' && value !== null
		? (value as Record<string, unknown>).authorizationUrl
		: undefined;
	if (typeof authorizationUrl !== 'string' || authorizationUrl === '') {
		throw new Error('Splunk Observability Studio returned an invalid O11y OAuth authorization URL.');
	}
	return { authorizationUrl };
}

async function currentO11yOAuthSessionStatus(): Promise<O11yOAuthSessionStatus> {
	return o11yOAuthSessionStatusFromResponse(await getObserverCloudJSON('/api/splunk/o11y-oauth/session'));
}

function waitForO11yOAuthSessionOutcome(isCancelled: () => boolean): Promise<O11yOAuthSessionStatus> {
	return waitForO11yOAuthLoginOutcome({
		delay,
		intervalMs: o11yOAuthSessionPollIntervalMs,
		isCancelled,
		readSession: currentO11yOAuthSessionStatus,
	});
}

// Unlike signInToSISWithCIMD (a fully extension-native PKCE/callback implementation),
// the actual authorization-code and token-exchange flow here runs in the Go backend
// (o11y_oauth_login.go); this just starts it, opens the resulting URL in the system
// browser, and polls the backend's session status until it reaches a terminal phase.
async function signInWithO11yOAuth(
	realm: string,
	orgId: string,
	clientId: string,
	clientSecret: string,
): Promise<O11yOAuthSessionStatus> {
	const start = o11yOAuthLoginStartResultFromResponse(
		await postObserverCloudJSON('/api/splunk/o11y-oauth/login', { clientId, clientSecret, orgId, realm }),
	);

	return vscode.window.withProgress(
		{
			cancellable: true,
			location: vscode.ProgressLocation.Notification,
			title: 'Signing in with O11y OAuth',
		},
		async (progress, cancellationToken) => {
			progress.report({ message: 'Complete authorization in your browser...' });
			let cancelled = false;
			const cancellationDisposable = cancellationToken.onCancellationRequested(() => {
				cancelled = true;
				void postObserverCloudJSON('/api/splunk/o11y-oauth/session/disconnect', {}).catch(() => undefined);
			});
			try {
				let opened = false;
				try {
					opened = await vscode.env.openExternal(vscode.Uri.parse(start.authorizationUrl));
				} catch {
					opened = false;
				}
				if (!opened) {
					// Without the browser page nothing can complete this attempt; release the
					// pending backend attempt now so an immediate retry isn't rejected with 409.
					await postObserverCloudJSON('/api/splunk/o11y-oauth/session/disconnect', {}).catch(() => undefined);
					throw new Error('Could not open the browser to complete O11y OAuth sign-in. Try again.');
				}
				const status = await waitForO11yOAuthSessionOutcome(() => cancelled);
				if (cancelled) {
					throw new Error('O11y OAuth sign-in was cancelled.');
				}
				return status;
			} finally {
				cancellationDisposable.dispose();
			}
		},
	);
}

async function runSISCIMDOAuthCommand(context: vscode.ExtensionContext): Promise<boolean> {
	try {
		const ready = await signInToSISWithCIMD(context);
		if (ready) {
			refreshObserverPanel();
			void vscode.window.showInformationMessage(
				'CIMD SIS session ready. Splunk Observability Cloud export remains disconnected.',
			);
		}
		return ready;
	} catch (error) {
		void vscode.window.showErrorMessage(`CIMD setup failed: ${getErrorMessage(error)}`);
		return false;
	}
}

async function clearSISSession(context: vscode.ExtensionContext): Promise<boolean> {
	if (sisCIMDOAuthFlowPromise !== undefined) {
		void vscode.window.showWarningMessage('Finish or cancel the current CIMD setup before clearing its session.');
		return false;
	}

	await deleteSISCIMDOAuthSession(context.secrets);
	refreshObserverPanel();
	void vscode.window.showInformationMessage(
		'Local CIMD SIS session cleared. Splunk Observability Cloud export is unchanged.',
	);
	return true;
}

// ---------------------------------------------------------------------------
// Splunk Observability Studio process lifecycle
// ---------------------------------------------------------------------------

async function ensureObserverRunning(
	context: vscode.ExtensionContext,
	expectedLifecycleGeneration?: number,
): Promise<void> {
	if (
		observerDeactivationStarted
		|| (expectedLifecycleGeneration !== undefined && observerExplicitStopIntentCount > 0)
		|| (expectedLifecycleGeneration !== undefined
			&& observerLifecycleState.currentRunId !== expectedLifecycleGeneration)
	) {
		return;
	}
	if (observerStartupPromise !== undefined) {
		logObserverLifecycle('Start requested while startup is already in progress; waiting for existing startup.');
		return observerStartupPromise;
	}
	if (observerStopOperation.current !== undefined) {
		if (expectedLifecycleGeneration !== undefined) {
			return;
		}
		logObserverLifecycle('Start requested while stop is in progress; waiting for Splunk Observability Studio shutdown.');
		await observerStopOperation.current;
	}
	if (
		observerDeactivationStarted
		|| (expectedLifecycleGeneration !== undefined && observerExplicitStopIntentCount > 0)
		|| (expectedLifecycleGeneration !== undefined
			&& observerLifecycleState.currentRunId !== expectedLifecycleGeneration)
	) {
		return;
	}
	if (observerLifecycleState.status === 'running' && observerBaseUrl !== undefined) {
		logObserverLifecycle(`Start requested while Splunk Observability Studio is already running at ${observerBaseUrl}.`);
		return;
	}

	if (observerOutputChannel === undefined) {
		throw new Error('Splunk Observability Studio output channel is not initialized.');
	}

	await startObserver(context);
	registerWindowWorkspaceWithObserver();
}

function registerWindowWorkspaceWithObserver(): void {
	if (observerLifecycleState.status !== 'running') {
		return;
	}
	const folder = vscode.workspace.workspaceFolders?.[0];
	const root = folder?.uri.scheme === 'file' ? folder.uri.fsPath : undefined;
	void registerObserverWorkspace(observerBaseUrl, root).then((result) => {
		if (result.status === 'registered') {
			logObserverLifecycle(`Splunk Observability Studio is reading workspace artifacts from ${result.name}.`);
		} else if (result.status === 'failed') {
			appendObserverOutputLine(`Could not point Splunk Observability Studio at this workspace: ${result.reason}`);
		}
	});
}

async function startObserver(context: vscode.ExtensionContext): Promise<void> {
	if (observerStartupPromise !== undefined) {
		return observerStartupPromise;
	}
	if (observerLifecycleState.status === 'running' && observerProcess !== undefined) {
		return;
	}

	const runId = beginObserverStart(observerLifecycleState);
	let startedProcess: cp.ChildProcess | undefined;

	logObserverLifecycle(`Starting Splunk Observability Studio run ${runId}.`);
	syncObserverUi();

	const startupPromise = (async () => {
		if (observerOutputChannel === undefined) {
			throw new Error('Splunk Observability Studio output channel is not initialized.');
		}
		const bundleVersion = getBundleVersion(context);
		const discoveredState = readSharedObserverDiscovery(
			os.homedir(),
			process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH,
		);
		const managedState = readManagedObserverDiscovery();

		const sharedObserverUrl = getConfiguredSharedObserverUrl();
		if (sharedObserverUrl !== undefined) {
			observerUsesSharedServer = true;
			appendObserverOutputLine(`Using configured shared Splunk Observability Studio service at ${sharedObserverUrl}`);
			const configuredDiscovery = preferredObserverDiscoveryForBase(
				sharedObserverUrl,
				discoveredState,
				managedState,
			);
			const configuredEndpoints = configuredDiscovery === undefined
				? observerEndpointRolesForBase(sharedObserverUrl)
				: observerEndpointRolesForDiscovery(configuredDiscovery, sharedObserverUrl);
			setObserverEndpoints(configuredEndpoints);
			syncObserverUi();
			const configuredProbe = await waitForObserverReady(
				configuredEndpoints,
				{ requireStableOtlp: false },
				runId,
			);
			const sharedPort = observerPortFromUrl(configuredEndpoints.restBaseUrl);
			if (sharedPort === undefined) {
				throw new Error(`Splunk Observability Studio URL does not resolve to a usable port: ${sharedObserverUrl}`);
			}
			if (configuredProbe.health.version !== bundleVersion) {
				throw observerRestartRequiredError({
					pid: configuredDiscovery?.pid,
					port: sharedPort,
					status: 'restart-required',
					version: configuredProbe.health.version,
				}, bundleVersion);
			}
			if (completeObserverStart(observerLifecycleState, runId, sharedPort)) {
				syncObserverUi();
			}
			return;
		}

		const managedPort = getConfiguredManagedObserverPort();
		const managedObserverBaseUrl = buildManagedObserverBaseUrl(managedPort);
		const managedEndpoints = observerEndpointRolesForBase(managedObserverBaseUrl);
		const observerHandoffDeadline = performance.now() + observerExtensionHandoffWindowMs;
		const managedHandoffDiscovery = discoveredState !== undefined
			&& sharedDiscoveryMatchesRestBase(discoveredState, managedObserverBaseUrl);
		const discoveredObserver = discoveredState === undefined
			? undefined
			: preferredObserverDiscoveryForBase(
				discoveredState.baseUrl,
				discoveredState,
				managedState,
			);
		if (discoveredObserver !== undefined) {
			const discoveredEndpoints = observerEndpointRolesForDiscovery(discoveredObserver);
			let discoveryProbe = await probeObserver(
				discoveredEndpoints,
				500,
				{ requireStableOtlp: true },
			);
			assertObserverRunCurrent(observerLifecycleState, runId);
			const discoveryStateAgeMs = discoveredObserver.updatedAtMs === undefined
				? undefined
				: Date.now() - discoveredObserver.updatedAtMs;
			const discoveryStartupDeadline = discoveryStateAgeMs !== undefined
				&& discoveryStateAgeMs >= 0
				&& discoveryStateAgeMs < sharedObserverStartupWindowMs
				? performance.now() + sharedObserverStartupWindowMs - discoveryStateAgeMs
				: undefined;
			const retryDiscoveryProbe = async () => {
				if (discoveryStartupDeadline === undefined) {
					return;
				}
				const remainingMs = discoveryStartupDeadline - performance.now();
				if (remainingMs <= 0) {
					return;
				}
				await delay(Math.min(100, remainingMs));
				assertObserverRunCurrent(observerLifecycleState, runId);
				discoveryProbe = await probeObserver(
					discoveredEndpoints,
					500,
					{ requireStableOtlp: true },
				);
				assertObserverRunCurrent(observerLifecycleState, runId);
			};
			while (
				observerProbeMayRecover(discoveryProbe)
				&& discoveryStartupDeadline !== undefined
				&& performance.now() < discoveryStartupDeadline
			) {
				// Observer writes this fresh discovery only after its UI and both OTLP
				// listeners are bound. If every required port is now free, the recorded
				// process exited during hot-install handoff rather than still starting.
				if (
					managedHandoffDiscovery
					&& await loopbackPortsAreSimultaneouslyAvailable(
						[observerOtlpGrpcPort, observerOtlpHttpPort, managedPort],
						discoveryStartupDeadline,
					)
				) {
					assertObserverRunCurrent(observerLifecycleState, runId);
					logObserverLifecycle(
						`Run ${runId}: fresh discovery became unavailable and all prior Observer ports were released.`,
					);
					break;
				}
				assertObserverRunCurrent(observerLifecycleState, runId);
				await retryDiscoveryProbe();
			}
			const retirement = await retireMismatchedManagedPortObserver(
				discoveredObserver,
				discoveryProbe.status === 'ready' ? discoveryProbe.health : undefined,
				getConfiguredManagedObserverPort(),
				bundleVersion,
			);
			assertObserverRunCurrent(observerLifecycleState, runId);
			if (retirement.status === 'restart-required') {
				throw observerRestartRequiredError(retirement, bundleVersion);
			}
			let discoveryDetail: string;
			if (retirement.status === 'retired') {
				discoveryDetail = 'the mismatched Splunk Observability Studio service on the managed port was stopped';
			} else if (retirement.status === 'ignored') {
				discoveryDetail = `Splunk Observability Studio ${discoveryProbe.status === 'ready'
					? discoveryProbe.health.version || '(unversioned)'
					: '(unversioned)'} does not match bundled version ${bundleVersion}`;
			} else if (discoveryProbe.status === 'ready') {
				setObserverEndpoints(discoveredEndpoints);
				const discoveredPort = observerPortFromUrl(discoveredEndpoints.restBaseUrl);
				if (discoveredPort !== undefined) {
					observerUsesSharedServer = true;
					appendObserverOutputLine(`Reusing discovered shared Splunk Observability Studio service at ${discoveredObserver.baseUrl}`);
					if (completeObserverStart(observerLifecycleState, runId, discoveredPort)) {
						syncObserverUi();
						monitorExtensionObserverHandoff(
							context,
							discoveredEndpoints,
							discoveryProbe.health,
							bundleVersion,
							runId,
						);
					}
					return;
				}
				discoveryDetail = 'the discovered URL did not contain a usable port';
			} else if (discoveryProbe.status === 'mismatch') {
				discoveryDetail = discoveryProbe.reason;
			} else {
				discoveryDetail = getErrorMessage(discoveryProbe.error);
			}
			appendObserverOutputLine(
				`Ignoring stale or incompatible shared Splunk Observability Studio state for ${discoveredObserver.baseUrl}: ${discoveryDetail}`,
			);
		}

		const managedDiscovery = managedState;
		if (
			managedDiscovery !== undefined
			&& sharedDiscoveryMatchesRestBase(managedDiscovery, managedObserverBaseUrl)
		) {
			const managedObserverEndpoints = observerEndpointRolesForDiscovery(
				managedDiscovery,
				managedObserverBaseUrl,
			);
			const managedProbe = await probeObserver(
				managedObserverEndpoints,
				500,
				{ requireStableOtlp: true },
			);
			assertObserverRunCurrent(observerLifecycleState, runId);
			if (managedProbe.status === 'ready') {
				const retirement = await retireMismatchedManagedPortObserver(
					managedDiscovery,
					managedProbe.health,
					managedPort,
					bundleVersion,
				);
				assertObserverRunCurrent(observerLifecycleState, runId);
				if (retirement.status === 'restart-required') {
					throw observerRestartRequiredError(retirement, bundleVersion);
				}
				if (retirement.status === 'not-applicable') {
					setObserverEndpoints(managedObserverEndpoints);
					observerUsesSharedServer = true;
					appendObserverOutputLine(
						`Reusing Splunk Observability Studio at ${managedObserverEndpoints.restBaseUrl}`,
					);
					if (completeObserverStart(observerLifecycleState, runId, managedPort)) {
						syncObserverUi();
					}
					return;
				}
				appendObserverOutputLine(
					`The previous Splunk Observability Studio service at ${managedObserverEndpoints.restBaseUrl} was stopped before managed startup.`,
				);
			} else {
				const managedDetail = managedProbe.status === 'mismatch'
					? managedProbe.reason
					: getErrorMessage(managedProbe.error);
				appendObserverOutputLine(
					`Ignoring stale or incompatible Splunk Observability Studio state for ${managedObserverBaseUrl}: ${managedDetail}`,
				);
			}
		}
		let existingObserver = await probeObserver(managedEndpoints, 500, { requireStableOtlp: true });
		assertObserverRunCurrent(observerLifecycleState, runId);
		if (observerProbeMayRecover(existingObserver)) {
			await waitForObserverPortHandoff(
				[observerOtlpGrpcPort, observerOtlpHttpPort, managedPort],
				observerHandoffDeadline,
				runId,
			);
			existingObserver = await probeObserver(managedEndpoints, 500, { requireStableOtlp: true });
			assertObserverRunCurrent(observerLifecycleState, runId);
		}

		if (existingObserver.status === 'ready') {
			if (existingObserver.health.version === bundleVersion) {
				observerUsesSharedServer = true;
				setObserverEndpoints(managedEndpoints);
				appendObserverOutputLine(`Reusing shared Splunk Observability Studio service at ${managedObserverBaseUrl}`);
				if (completeObserverStart(observerLifecycleState, runId, managedPort)) {
					syncObserverUi();
					monitorExtensionObserverHandoff(
						context,
						managedEndpoints,
						existingObserver.health,
						bundleVersion,
						runId,
					);
				}
				return;
			}
			const retirement = await retireMismatchedManagedPortObserver(
				{
					baseUrl: managedObserverBaseUrl,
					healthUrl: managedEndpoints.healthUrl,
					mcpUrl: managedEndpoints.mcpUrl,
				},
				existingObserver.health,
				managedPort,
				bundleVersion,
			);
			assertObserverRunCurrent(observerLifecycleState, runId);
			if (retirement.status === 'restart-required') {
				throw observerRestartRequiredError(retirement, bundleVersion);
			}
			if (retirement.status === 'not-applicable') {
				observerUsesSharedServer = true;
				setObserverEndpoints(managedEndpoints);
				appendObserverOutputLine(`Reusing Splunk Observability Studio at ${managedObserverBaseUrl}`);
				if (completeObserverStart(observerLifecycleState, runId, managedPort)) {
					syncObserverUi();
				}
				return;
			}
			if (retirement.status !== 'retired') {
				throw observerRestartRequiredError({
					port: managedPort,
					status: 'restart-required',
					version: existingObserver.health.version,
				}, bundleVersion);
			}
			appendObserverOutputLine(
				`The previous Splunk Observability Studio service at ${managedObserverBaseUrl} was stopped before managed startup.`,
			);
		}

		if (existingObserver.status === 'mismatch') {
			appendObserverOutputLine(`Splunk Observability Studio health probe mismatch at ${managedObserverBaseUrl}: ${existingObserver.reason}`);
			logObserverLifecycle(`Run ${runId}: existing service on ${managedObserverBaseUrl} did not match Splunk Observability Studio health: ${existingObserver.reason}`);
			logObserverLifecycle(`Run ${runId}: checking whether managed port ${managedPort} remains occupied.`);
		}

		const backend = resolveBackend(context.extensionPath);
		let observerPort: number;
		try {
			observerPort = await ensurePortAvailable({
				port: managedPort,
				role: 'Splunk Observability Studio UI',
			});
		} catch (error) {
			const wrappedError = new Error(
				`Cannot use ${managedObserverBaseUrl}: ${getErrorMessage(error)} ` +
				`Free port ${managedPort}, or set observability-studio.${sharedObserverUrlSetting} ` +
				`to reuse an existing Splunk Observability Studio.`,
			);
			if (typeof error === 'object' && error !== null && typeof (error as StartupHintCarrier).startupHint === 'string') {
				Object.assign(wrappedError, { startupHint: (error as StartupHintCarrier).startupHint });
			}
			throw wrappedError;
		}
		logObserverLifecycle(`Run ${runId}: reserved UI port ${observerPort}.`);
		assertObserverRunCurrent(observerLifecycleState, runId);

		const otlpHttpPort = await ensurePortAvailable({
			port: observerOtlpHttpPort,
			role: 'OTLP/HTTP',
		});
		assertObserverRunCurrent(observerLifecycleState, runId);
		const otlpGrpcPort = await ensurePortAvailable({
			port: observerOtlpGrpcPort,
			role: 'OTLP/gRPC',
		});
		assertObserverRunCurrent(observerLifecycleState, runId);
		logObserverLifecycle(`Run ${runId}: OTLP ports ready (HTTP ${otlpHttpPort}, gRPC ${otlpGrpcPort}).`);
		observerUsesSharedServer = false;
		setObserverEndpoints(managedEndpoints);

		appendObserverOutputLine(`Starting ${backend.label} on ${managedObserverBaseUrl}`);
		appendObserverOutputLine(`OTLP/HTTP receiver listening on ${observerOtlpHttpEndpoint}`);
		appendObserverOutputLine(`OTLP/gRPC receiver listening on ${observerOtlpGrpcEndpoint}`);
		const managedObserverEnvironment = observerBackendEnvironment({
			...process.env,
			...backend.env,
			HOST: managedObserverHost,
			OTLP_HOST: managedObserverHost,
			OTLP_PORT: String(otlpHttpPort),
			OTLP_HTTP_PORT: String(otlpHttpPort),
			OTLP_GRPC_PORT: String(otlpGrpcPort),
			OBSTUDIO_OWNER: extensionManagedObserverOwner,
			OBSTUDIO_MODE: extensionManagedObserverMode,
		}, vscode.workspace.workspaceFolders?.[0]?.uri.fsPath, resolveEditorAgentExecutables({
			codex: vscode.extensions.getExtension('openai.chatgpt')?.extensionPath,
			claude: vscode.extensions.getExtension('anthropic.claude-code')?.extensionPath,
		}, {
			codex: vscode.workspace.getConfiguration('chatgpt').inspect<string | null>('cliExecutable')?.globalValue,
			claudeWrapper: vscode.workspace.getConfiguration('claudeCode').inspect<string>('claudeProcessWrapper')?.globalValue,
		}));
		// The binary defaults the UI port to the fixed 17900 on its own. In
		// production we deliberately do NOT pin OBSTUDIO_PORT: an unpinned binary
		// that finds the OTLP ports already bound defers (exit 0) so a running
		// obstudio can be reused, whereas a pinned port makes it fail loud. We
		// drop any inherited OBSTUDIO_PORT for the same reason. Only when a host
		// test has isolated onto a non-default free port do we pin it, so the
		// spawned binary binds the exact port the extension reserved.
		delete managedObserverEnvironment.OBSTUDIO_PORT;
		delete managedObserverEnvironment.PORT;
		if (observerPort !== defaultManagedObserverPort) {
			managedObserverEnvironment.OBSTUDIO_PORT = String(observerPort);
		}
		try {
			startedProcess = cp.spawn(backend.command, backend.args, {
				cwd: backend.cwd,
				env: managedObserverEnvironment,
				stdio: ['ignore', 'pipe', 'pipe'],
			});
		} catch (error) {
			const startupFailure = describeObserverStartupFailure(error as NodeJS.ErrnoException, {
				arch: process.arch,
				binaryPath: backend.command,
				platform: process.platform,
			});
			const wrappedError = new Error(startupFailure.message);
			Object.assign(wrappedError, { startupHint: startupFailure.hint });
			throw wrappedError;
		}
		assertObserverRunCurrent(observerLifecycleState, runId);
		logObserverLifecycle(`Run ${runId}: spawned Splunk Observability Studio PID ${startedProcess.pid ?? 'unknown'}.`);

		observerProcess = startedProcess;

		startedProcess.stdout?.on('data', (chunk: Buffer | string) => {
			appendObserverOutput(chunk.toString());
		});

		startedProcess.stderr?.on('data', (chunk: Buffer | string) => {
			appendObserverOutput(chunk.toString());
		});

		startedProcess.on('exit', (code, signal) => {
			appendObserverOutputLine(`Splunk Observability Studio exited with code=${code ?? 'null'} signal=${signal ?? 'null'}`);
			logObserverLifecycle(`Run ${runId}: Splunk Observability Studio process exited with code=${code ?? 'null'} signal=${signal ?? 'null'}.`);
			if (observerProcess === startedProcess) {
				observerProcess = undefined;
			}
			if (finishObserverRun(observerLifecycleState, runId)) {
				setObserverEndpoints(undefined);
				observerUsesSharedServer = false;
				syncObserverUi();
			}
		});

		startedProcess.on('error', (error) => {
			const startupFailure = describeObserverStartupFailure(error, {
				arch: process.arch,
				binaryPath: backend.command,
				platform: process.platform,
			});
			const startupMessage = startupFailure.message;
			appendObserverOutputLine(`Failed to start Splunk Observability Studio: ${startupMessage}`);
			logObserverLifecycle(`Run ${runId}: Splunk Observability Studio process error: ${startupMessage}`);
			if (observerProcess === startedProcess) {
				observerProcess = undefined;
			}
			if (failObserverStart(observerLifecycleState, runId, startupMessage, startupFailure.hint)) {
				setObserverEndpoints(undefined);
				observerUsesSharedServer = false;
				syncObserverUi();
				void vscode.window.showErrorMessage(`Splunk Observability Studio could not start: ${startupMessage}`);
			}
		});

		const startedProbe = await waitForObserverReady(managedEndpoints, { requireStableOtlp: true }, runId);
		if (startedProbe.health.version !== bundleVersion) {
			throw new Error(
				`Bundled Splunk Observability Studio reported version ${String(startedProbe.health.version)}, `
				+ `expected ${bundleVersion}.`,
			);
		}
		logObserverLifecycle(`Run ${runId}: Splunk Observability Studio is accepting connections at ${managedObserverBaseUrl}.`);
		const startupCompleted = await observerCloudLifecycleOperations.run(async () => {
			if (!completeObserverStart(observerLifecycleState, runId, observerPort)) {
				if (observerProcess === startedProcess) {
					observerProcess = undefined;
				}
				logObserverLifecycle(`Run ${runId}: startup completed after the run was superseded; terminating stale process.`);
				terminateObserverProcess(startedProcess, 'SIGTERM');
				return false;
			}

			await restoreManagedObserverCloudConnection(context);
			return true;
		});
		if (!startupCompleted) {
			return;
		}
		syncObserverUi();
	})().catch((error) => {
		if (isObserverLifecycleCancelled(error)) {
			logObserverLifecycle(`Run ${runId}: startup cancelled because lifecycle state changed.`);
			if (observerProcess === startedProcess) {
				observerProcess = undefined;
			}
			terminateObserverProcess(startedProcess, 'SIGTERM');
			return;
		}

		if (observerProcess === startedProcess) {
			observerProcess = undefined;
		}
		terminateObserverProcess(startedProcess, 'SIGTERM');
		const startupMessage = getErrorMessage(error);
		const startupHint = typeof error === 'object'
			&& error !== null
			&& 'startupHint' in error
			&& typeof (error as { startupHint?: unknown }).startupHint === 'string'
			? (error as { startupHint: string }).startupHint
			: getObserverStartupHint('generic');
		const startupTitle = typeof error === 'object'
			&& error !== null
			&& 'startupTitle' in error
			&& typeof (error as { startupTitle?: unknown }).startupTitle === 'string'
			? (error as { startupTitle: string }).startupTitle
			: undefined;
		if (failObserverStart(observerLifecycleState, runId, startupMessage, startupHint, startupTitle)) {
			setObserverEndpoints(undefined);
			observerUsesSharedServer = false;
			logObserverLifecycle(`Run ${runId}: startup failed: ${startupMessage}`);
			syncObserverUi();
		}
		throw error;
	}).finally(() => {
		if (observerStartupPromise === startupPromise) {
			observerStartupPromise = undefined;
		}
	});

	observerStartupPromise = startupPromise;
	return observerStartupPromise;
}

async function waitForObserverPortHandoff(
	ports: readonly number[],
	deadline: number,
	runId: number,
): Promise<void> {
	const uniquePorts = uniqueLoopbackPorts(ports);
	if (await loopbackPortsAreSimultaneouslyAvailable(ports, deadline)) {
		assertObserverRunCurrent(observerLifecycleState, runId);
		return;
	}
	assertObserverRunCurrent(observerLifecycleState, runId);
	logObserverLifecycle(
		`Run ${runId}: waiting for unavailable Splunk Observability Studio ports ${uniquePorts.join(', ')} `
		+ 'to finish an extension-host handoff.',
	);
	while (performance.now() < deadline) {
		if (await loopbackPortsAreSimultaneouslyAvailable(uniquePorts, deadline)) {
			assertObserverRunCurrent(observerLifecycleState, runId);
			logObserverLifecycle(`Run ${runId}: prior Splunk Observability Studio ports were released together.`);
			return;
		}
		assertObserverRunCurrent(observerLifecycleState, runId);
		const remainingMs = deadline - performance.now();
		if (remainingMs <= 0) {
			break;
		}
		await delay(Math.min(100, remainingMs));
		assertObserverRunCurrent(observerLifecycleState, runId);
	}
	logObserverLifecycle(`Run ${runId}: extension-host port handoff window expired.`);
}

function monitorExtensionObserverHandoff(
	context: vscode.ExtensionContext,
	endpoints: ObserverEndpointRoles,
	health: ObserverHealth,
	bundleVersion: string,
	runId: number,
): void {
	if (
		health.owner !== extensionManagedObserverOwner
		|| health.mode !== extensionManagedObserverMode
		|| health.version !== bundleVersion
	) {
		return;
	}
	const restPort = observerPortFromUrl(endpoints.restBaseUrl);
	if (restPort === undefined) {
		return;
	}
	const ports = uniqueLoopbackPorts([
		observerOtlpGrpcPort,
		observerOtlpHttpPort,
		restPort,
	]);

	void (async () => {
		const deadline = performance.now() + observerExtensionHandoffWindowMs;
		while (performance.now() < deadline) {
			await delay(observerExtensionHandoffMonitorIntervalMs);
			if (
				observerDeactivationStarted
				|| observerExplicitStopIntentCount > 0
				|| !isObserverRunCurrent(observerLifecycleState, runId)
				|| observerProcess !== undefined
				|| observerBaseUrl !== endpoints.restBaseUrl
			) {
				return;
			}
			const probe = await probeObserver(endpoints, 500, { requireStableOtlp: true });
			if (!isObserverRunCurrent(observerLifecycleState, runId)) {
				return;
			}
			if (probe.status === 'ready') {
				continue;
			}
			if (!(await loopbackPortsAreSimultaneouslyAvailable(
				ports,
				performance.now() + observerExtensionHandoffPortCheckMs,
			))) {
				continue;
			}
			if (
				observerDeactivationStarted
				|| observerExplicitStopIntentCount > 0
				|| !isObserverRunCurrent(observerLifecycleState, runId)
				|| observerProcess !== undefined
				|| observerBaseUrl !== endpoints.restBaseUrl
			) {
				return;
			}
			const recoveryGeneration = await observerCloudLifecycleOperations.run(async () => {
				if (
					observerDeactivationStarted
					|| observerExplicitStopIntentCount > 0
					|| observerStopOperation.current !== undefined
					|| !isObserverRunCurrent(observerLifecycleState, runId)
					|| observerProcess !== undefined
					|| observerBaseUrl !== endpoints.restBaseUrl
				) {
					return undefined;
				}
				if (!(await loopbackPortsAreSimultaneouslyAvailable(
					ports,
					performance.now() + observerExtensionHandoffPortCheckMs,
				))) {
					return undefined;
				}
				if (
					observerDeactivationStarted
					|| observerExplicitStopIntentCount > 0
					|| observerStopOperation.current !== undefined
					|| !isObserverRunCurrent(observerLifecycleState, runId)
					|| observerProcess !== undefined
					|| observerBaseUrl !== endpoints.restBaseUrl
				) {
					return undefined;
				}
				logObserverLifecycle(
					`Run ${runId}: reused extension-owned Splunk Observability Studio released all ports during host handoff; recovering.`,
				);
				stopObserverRun(observerLifecycleState);
				setObserverEndpoints(undefined);
				observerUsesSharedServer = false;
				syncObserverUi();
				return observerLifecycleState.currentRunId;
			});
			if (recoveryGeneration === undefined) {
				continue;
			}
			try {
				await ensureObserverRunning(context, recoveryGeneration);
			} catch (error) {
				if (!isObserverLifecycleCancelled(error)) {
					logObserverLifecycle(`Automatic host-handoff recovery failed: ${getErrorMessage(error)}`);
				}
			}
			return;
		}
	})().catch((error) => {
		logObserverLifecycle(`Extension-host handoff monitor failed: ${getErrorMessage(error)}`);
	});
}

async function retireMismatchedManagedPortObserver(
	discovery: SharedObserverDiscovery,
	observerHealth: ObserverHealth | undefined,
	managedPort: number,
	bundleVersion: string,
): Promise<ManagedPortObserverRetirement> {
	const discoveryPort = observerPortFromUrl(discovery.baseUrl);
	const observerHealthVerified = observerHealth !== undefined;
	let observerVersion = observerHealth?.version;
	if (observerHealthVerified && observerVersion === bundleVersion) {
		return { status: 'not-applicable' };
	}
	if (discoveryPort !== managedPort) {
		if (!observerHealthVerified) {
			return { status: 'not-applicable' };
		}
		appendObserverOutputLine(
			`Splunk Observability Studio ${observerVersion ?? '(unversioned)'} at ${discovery.baseUrl} does not match `
			+ `bundled version ${bundleVersion}; leaving the other port untouched.`,
		);
		return {
			status: 'ignored',
		};
	}
	if (!observerHealthVerified) {
		return { status: 'not-applicable' };
	}
	const listenerInspection = await inspectListeningProcess(managedPort);
	if (listenerInspection.status === 'none') {
		return { status: 'retired' };
	}
	if (listenerInspection.status !== 'unique') {
		appendObserverOutputLine(
			`Splunk Observability Studio at ${discovery.baseUrl} has no unique inspectable listener; refusing to stop it automatically.`,
		);
		return {
			pid: discovery.pid,
			port: discoveryPort,
			status: 'restart-required',
			version: observerVersion,
		};
	}
	const listener = listenerInspection.process;
	const { executablePath: processExecutablePath, pid } = listener;
	if (discovery.pid !== undefined && discovery.pid !== pid) {
		appendObserverOutputLine(
			`Ignoring stale Splunk Observability Studio PID ${discovery.pid}; localhost port ${managedPort} belongs to PID ${pid}.`,
		);
	}
	if (pid === process.pid) {
		return { pid, port: discoveryPort, status: 'restart-required', version: observerVersion };
	}
	if (!processIsRunning(pid)) {
		return { status: 'retired' };
	}
	if (processExecutablePath === undefined) {
		if (!processIsRunning(pid)) {
			return { status: 'retired' };
		}
		appendObserverOutputLine(
			`Splunk Observability Studio PID ${pid} could not be inspected; refusing to stop it automatically.`,
		);
		return {
			pid,
			port: observerPortFromUrl(discovery.baseUrl),
			status: 'restart-required',
			version: observerVersion,
		};
	}
	if (!isObserverExecutablePath(processExecutablePath)) {
		appendObserverOutputLine(
			`Splunk Observability Studio health was returned from ${discovery.baseUrl}, but localhost port ${managedPort} `
			+ `belongs to ${processExecutablePath}; refusing to stop PID ${pid} automatically.`,
		);
		return {
			pid,
			port: discoveryPort,
			status: 'restart-required',
			version: observerVersion,
		};
	}
	const restartRequired = (): ManagedPortObserverRetirement => ({
		pid,
		port: discoveryPort,
		status: 'restart-required',
		version: observerVersion,
	});

	const preStopInspection = await inspectListeningProcess(managedPort);
	if (preStopInspection.status === 'none') {
		return { status: 'retired' };
	}
	if (preStopInspection.status !== 'unique') {
		appendObserverOutputLine(
			`Could not reverify Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on localhost port ${managedPort}; `
			+ `refusing to stop PID ${pid}.`,
		);
		return restartRequired();
	}
	const preStopListener = preStopInspection.process;
	if (
		preStopListener.pid !== pid
		|| preStopListener.executablePath === undefined
		|| !isObserverExecutablePath(preStopListener.executablePath)
		|| !processExecutablePathsEqual(preStopListener.executablePath, processExecutablePath)
	) {
		appendObserverOutputLine(
			`Could not reverify Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on localhost port ${managedPort}; `
			+ `refusing to stop PID ${pid}.`,
		);
		return restartRequired();
	}
	const replacementProbe = await probeObserver(
		observerEndpointRolesForBase(buildManagedObserverBaseUrl(managedPort)),
		500,
		{ requireStableOtlp: false },
	);
	if (replacementProbe.status !== 'ready') {
		const replacementProbeInspection = await inspectListeningProcess(managedPort);
		if (replacementProbeInspection.status === 'none') {
			return { status: 'retired' };
		}
		appendObserverOutputLine(
			`Could not refresh Splunk Observability Studio identity on localhost port ${managedPort}; refusing to stop PID ${pid}.`,
		);
		return restartRequired();
	}
	if (replacementProbe.health.version === bundleVersion) {
		appendObserverOutputLine(
			`Splunk Observability Studio on managed port ${managedPort} already reports bundled version ${bundleVersion}; reusing it.`,
		);
		return { status: 'not-applicable' };
	}
	observerVersion = replacementProbe.health.version;
	const confirmedInspection = await inspectListeningProcess(managedPort);
	if (confirmedInspection.status === 'none') {
		return { status: 'retired' };
	}
	if (confirmedInspection.status !== 'unique') {
		appendObserverOutputLine(
			`Splunk Observability Studio ownership changed while verifying localhost port ${managedPort}; refusing to stop PID ${pid}.`,
		);
		return restartRequired();
	}
	const confirmedListener = confirmedInspection.process;
	if (
		confirmedListener.pid !== pid
		|| confirmedListener.executablePath === undefined
		|| !isObserverExecutablePath(confirmedListener.executablePath)
		|| !processExecutablePathsEqual(confirmedListener.executablePath, processExecutablePath)
	) {
		appendObserverOutputLine(
			`Splunk Observability Studio ownership changed while verifying localhost port ${managedPort}; refusing to stop PID ${pid}.`,
		);
		return restartRequired();
	}

	appendObserverOutputLine(
		`Replacing Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on managed port ${managedPort} (PID ${pid}) `
		+ `with bundled version ${bundleVersion}.`,
	);
	let gracefulTerminationRequested = false;
	try {
		await gracefullyTerminateProcess(pid);
		gracefulTerminationRequested = true;
	} catch (error) {
		if (!processIsRunning(pid)) {
			return { status: 'retired' };
		}
		appendObserverOutputLine(
			`Could not request a graceful stop for Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on managed port `
			+ `${managedPort}: ${getErrorMessage(error)}. Proceeding to the verified forced-stop fallback.`,
		);
	}

	if (gracefulTerminationRequested) {
		if (await waitForProcessExit(
			pid,
			outdatedManagedObserverShutdownTimeoutMs,
		)) {
			appendObserverOutputLine(
				`Stopped Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on managed port ${managedPort}.`,
			);
			return { status: 'retired' };
		}
		appendObserverOutputLine(
			`Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on managed port ${managedPort} did not stop after `
			+ `${outdatedManagedObserverShutdownTimeoutMs}ms; forcing it to stop.`,
		);
	}
	const forceStopInspection = await inspectListeningProcess(managedPort);
	if (
		forceStopInspection.status === 'ambiguous'
		|| forceStopInspection.status === 'unavailable'
	) {
		appendObserverOutputLine(
			`Could not determine the owner of managed port ${managedPort}; refusing to force-stop Splunk Observability Studio PID ${pid}.`,
		);
		return restartRequired();
	}
	if (
		forceStopInspection.status === 'unique'
		&& (
			forceStopInspection.process.pid !== pid
			|| (forceStopInspection.process.executablePath !== undefined
				&& (!isObserverExecutablePath(forceStopInspection.process.executablePath)
					|| !processExecutablePathsEqual(
						forceStopInspection.process.executablePath,
						processExecutablePath,
					)))
		)
	) {
		appendObserverOutputLine(
			`A different process now owns managed port ${managedPort}; refusing to force-stop Splunk Observability Studio PID ${pid}.`,
		);
		return restartRequired();
	}
	const currentProcessExecutablePath = await readProcessExecutablePath(pid);
	if (
		currentProcessExecutablePath === undefined
		|| !isObserverExecutablePath(currentProcessExecutablePath)
		|| !processExecutablePathsEqual(currentProcessExecutablePath, processExecutablePath)
	) {
		if (!processIsRunning(pid)) {
			return { status: 'retired' };
		}
		appendObserverOutputLine(
			`Could not reverify Splunk Observability Studio ${observerVersion ?? '(unversioned)'} PID ${pid}; refusing a forced stop.`,
		);
		return restartRequired();
	}
	try {
		await forceTerminateProcess(pid);
	} catch (error) {
		if (!processIsRunning(pid)) {
			return { status: 'retired' };
		}
		appendObserverOutputLine(
			`Could not force-stop Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on managed port `
			+ `${managedPort}: ${getErrorMessage(error)}`,
		);
		return restartRequired();
	}
	if (await waitForProcessExit(
		pid,
		outdatedManagedObserverForceShutdownTimeoutMs,
	)) {
		appendObserverOutputLine(
			`Force-stopped Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on managed port ${managedPort}.`,
		);
		return { status: 'retired' };
	}
	appendObserverOutputLine(
		`Splunk Observability Studio ${observerVersion ?? '(unversioned)'} on managed port ${managedPort} is still running after a forced stop.`,
	);
	return restartRequired();
}

async function waitForProcessExit(pid: number, timeoutMs: number): Promise<boolean> {
	const deadline = Date.now() + timeoutMs;
	while (Date.now() < deadline) {
		if (!processIsRunning(pid)) {
			return true;
		}
		await delay(50);
	}
	return !processIsRunning(pid);
}

async function stopObserver(): Promise<void> {
	if (observerStopOperation.current !== undefined) {
		logObserverLifecycle('Stop requested while shutdown is already in progress; waiting for existing shutdown.');
		return observerStopOperation.current;
	}

	const queuedStop = observerCloudLifecycleOperations.run(async () => {
		const proc = observerProcess;
		if (proc === undefined && observerStartupPromise === undefined && observerBaseUrl === undefined) {
			// Even an apparently idle explicit stop advances the generation. A
			// handoff monitor may have cleared its old run immediately before this
			// queued operation and must not revive that stale recovery generation.
			stopObserverRun(observerLifecycleState);
			observerUsesSharedServer = false;
			syncObserverUi();
			logObserverLifecycle('Stop requested but Splunk Observability Studio is already idle.');
			return;
		}
		logObserverLifecycle(
			`Stopping Splunk Observability Studio (status=${observerLifecycleState.status}, pid=${proc?.pid ?? 'none'}, port=${observerLifecycleState.port ?? 'none'}, url=${observerBaseUrl ?? 'none'}).`,
		);
		stopObserverRun(observerLifecycleState);
		observerProcess = undefined;
		observerStartupPromise = undefined;
		setObserverEndpoints(undefined);
		observerUsesSharedServer = false;
		syncObserverUi();

		if (proc === undefined) {
			logObserverLifecycle('No Splunk Observability Studio process existed; shutdown completed after clearing in-flight startup state.');
			return;
		}

		const exitPromise = new Promise<void>((resolve) => {
			const timeout = setTimeout(() => {
				terminateObserverProcess(proc, 'SIGKILL');
				resolve();
			}, observerShutdownTerminationTimeoutMs);
			proc.once('exit', () => {
				clearTimeout(timeout);
				resolve();
			});
		});

		terminateObserverProcess(proc, 'SIGTERM');
		await exitPromise;
		await delay(observerShutdownPostExitDelayMs);
	});
	return observerStopOperation.run(() => queuedStop);
}

async function shutdownObserverForExtensionUnload(
	reason: string,
): Promise<void> {
	logObserverLifecycle(`${reason}; stopping Splunk Observability Studio process.`);
	try {
		const stopped = await operationCompletesWithin(
			stopObserver(),
			observerExtensionUnloadDeadlineMs,
		);
		if (!stopped) {
			forceDisposeObserverForExtensionUnload(`${reason}; shutdown deadline exceeded`, 'SIGKILL');
		}
	} catch (error) {
		logObserverLifecycle(`${reason}; Splunk Observability Studio shutdown failed: ${getErrorMessage(error)}`);
		forceDisposeObserverForExtensionUnload(`${reason}; shutdown failed`, 'SIGKILL');
	}
}

function disposeObserverForExtensionUnload(reason: string): void {
	if (observerDeactivationStarted) {
		logObserverLifecycle(`${reason}; asynchronous deactivation already owns Splunk Observability Studio shutdown.`);
		return;
	}
	forceDisposeObserverForExtensionUnload(reason);
}

function forceDisposeObserverForExtensionUnload(
	reason: string,
	signal: NodeJS.Signals = 'SIGTERM',
): void {
	logObserverLifecycle(`${reason}; terminating Splunk Observability Studio process.`);
	const proc = observerProcess;
	stopObserverRun(observerLifecycleState);
	observerProcess = undefined;
	observerStartupPromise = undefined;
	observerStopOperation.clear();
	setObserverEndpoints(undefined);
	observerUsesSharedServer = false;
	syncObserverUi();
	terminateObserverProcess(proc, signal);
}

function syncObserverUi(): void {
	updateStatusBar(observerLifecycleState.status);
	refreshObserverPanel();
}

function terminateObserverProcess(
	proc: cp.ChildProcess | undefined,
	signal: NodeJS.Signals,
): void {
	if (proc === undefined || proc.exitCode !== null || proc.signalCode !== null) {
		return;
	}

	proc.kill(signal);
}

// ---------------------------------------------------------------------------
// WebView panel
// ---------------------------------------------------------------------------

async function openObserverPanel(context: vscode.ExtensionContext): Promise<void> {
	if (observerPanel === undefined) {
		logObserverLifecycle('Creating Splunk Observability Studio webview panel.');
		lastObserverPanelRenderKey = undefined;
		observerPanel = vscode.window.createWebviewPanel(
			observerPanelViewType,
			observerPanelTitle,
			vscode.ViewColumn.One,
			{
				enableScripts: true,
				retainContextWhenHidden: true,
			},
		);
		configureObserverPanel(observerPanel, context);
	}
	applyObserverPanelPresentation(observerPanel, context);

	logObserverLifecycle('Revealing Splunk Observability Studio webview panel.');
	observerPanel.reveal(vscode.ViewColumn.One);

	// If already running, show the UI immediately.
	if (observerLifecycleState.status === 'running' && observerBaseUrl !== undefined) {
		refreshObserverPanel();
		return;
	}

	// Not running — show loading, auto-start, then show result.
	observerPanel.webview.html = getObserverLoadingWebviewHtml();
	try {
		await ensureObserverRunning(context);
		refreshObserverPanel();
		void maybeOfferDetectedAgentIntegrations(context);
	} catch {
		refreshObserverPanel();
	}
}

function configureObserverPanel(panel: vscode.WebviewPanel, context: vscode.ExtensionContext): void {
	const webviewRoot = vscode.Uri.joinPath(context.extensionUri, 'dist', 'webview');
	observerWebviewRootUri = webviewRoot;
	panel.webview.options = {
		enableScripts: true,
		localResourceRoots: [webviewRoot],
	};
	applyObserverPanelPresentation(panel, context);
	panel.webview.onDidReceiveMessage((message: unknown) => {
		void handleObserverWebviewMessage(panel, context, message);
	}, undefined, context.subscriptions);
	panel.onDidDispose(() => {
		if (observerPanel === panel) {
			logObserverLifecycle('Splunk Observability Studio webview panel disposed.');
			lastObserverPanelRenderKey = undefined;
			disposeObserverPanelRuntime();
			observerPanel = undefined;
		}
	}, undefined, context.subscriptions);
}

function applyObserverPanelPresentation(panel: vscode.WebviewPanel, context: vscode.ExtensionContext): void {
	const iconUri = vscode.Uri.joinPath(context.extensionUri, 'assets', 'observer-icon.png');
	panel.title = observerPanelTitle;
	panel.iconPath = {
		light: iconUri,
		dark: iconUri,
	};
}

function refreshObserverPanel(): void {
	if (observerPanel === undefined) {
		return;
	}

	const renderKey = `${observerLifecycleState.status}:${observerLifecycleState.port ?? 'none'}:${observerLifecycleState.startupError ?? 'none'}:${observerLifecycleState.startupHint ?? 'none'}:${observerLifecycleState.startupTitle ?? 'none'}:${observerBaseUrl ?? 'none'}:${observerUsesSharedServer ? 'shared' : 'local'}`;
	if (renderKey === lastObserverPanelRenderKey) {
		return;
	}
	logObserverLifecycle(`Rendering Splunk Observability Studio panel state ${renderKey}.`);
	lastObserverPanelRenderKey = renderKey;
	disposeObserverPanelRuntime();

	switch (observerLifecycleState.status) {
		case 'running':
			if (observerLifecycleState.port === undefined || observerBaseUrl === undefined) {
				observerPanel.webview.html = getObserverLoadingWebviewHtml();
			} else {
				const panel = observerPanel;
				observerPanelTelemetry = new ObserverWebviewTelemetry(
					observerBaseUrl,
					(message) => panel === observerPanel
						? panel.webview.postMessage(message)
						: Promise.resolve(false),
					(message) => appendObserverOutputLine(`[webview] ${message}`),
					undefined,
					() => {
						void attachedObserverStopNotifier.notifyPossibleStop();
					},
				);
				panel.webview.html = getObserverWebviewHtmlForPanel(panel);
			}
			return;
		case 'error':
			observerPanel.webview.html = getObserverErrorWebviewHtml(
				observerLifecycleState.startupError ?? 'Splunk Observability Studio could not start.',
				observerLifecycleState.startupHint ?? getObserverStartupHint('generic'),
				observerLifecycleState.startupTitle ?? 'Splunk Observability Studio could not start',
			);
			return;
		case 'starting':
			observerPanel.webview.html = getObserverLoadingWebviewHtml();
			return;
		case 'stopped':
			observerPanel.webview.html = getObserverStoppedWebviewHtml();
			return;
	}
}

type CloudActionResult = {
	cimdRegistrationVerified?: boolean;
	cimdSession?: SISCIMDSessionStatus;
	freeAccount?: unknown;
	message?: string;
	o11yOAuthClientCreated?: boolean;
	o11yOAuthClientId?: string;
	o11yOAuthClientSecret?: string;
	o11yOAuthSession?: O11yOAuthSessionStatus;
	realm?: string;
	region?: string;
	registrationAndAuthProtocol?: RegistrationAndAuthProtocol;
	status?: unknown;
	warning?: string;
	warningCode?: string;
};

// O11y OAuth Step 2's session lives in the Go backend's own in-memory state
// (o11y_oauth_login.go), not in context.secrets like CIMD's -- this type and the
// functions below just describe/proxy that backend's HTTP responses.
type O11yOAuthSessionStatus = {
	connectedAt?: string;
	error?: string;
	expiresAt?: string;
	issuer?: string;
	orgId?: string;
	phase: 'connected' | 'disconnected' | 'error' | 'pending';
	realm?: string;
};

const o11yOAuthSessionPollIntervalMs = 1_500;

class ObserverCloudRequestError extends Error {
	constructor(
		message: string,
		readonly code?: string,
		readonly retrySafe?: boolean,
	) {
		super(message);
		this.name = 'ObserverCloudRequestError';
	}
}

async function handleObserverWebviewMessage(
	panel: vscode.WebviewPanel,
	context: vscode.ExtensionContext,
	message: unknown,
): Promise<void> {
	if (panel !== observerPanel) {
		return;
	}
	if (isObserverHostTelemetryEnvelope(message)) {
		observerPanelTelemetry?.handle(message.command);
		return;
	}
	if (isObserverHostCancelEnvelope(message)) {
		observerHostRequestCancellations.get(message.requestId)?.();
		return;
	}
	if (!isObserverHostRequestEnvelope(message)) {
		return;
	}
	if (observerHostRequestCancellations.has(message.requestId)) {
		await postObserverHostResponse(panel, message.requestId, false, undefined, 'Duplicate IDE request id.');
		return;
	}

	const freeAccountSignup = isFreeAccountSignupRequest(message.request);
	const controller = new AbortController();
	let cancelled = false;
	observerHostRequestCancellations.set(message.requestId, () => {
		cancelled = true;
		// Editor-bound HTTP work is canceled with the panel. Cloud mutations deliberately
		// finish after the panel closes; lifecycle transitions share their queue so
		// Splunk Observability Studio state and IDE secure storage remain on the same committed version.
		if ((message.request.kind === 'http' && !isLogsMutation(message.request)) || message.request.kind === 'save-file') {
			controller.abort();
		}
	});
	try {
		const result = await performObserverHostRequest(context, message.request, controller.signal);
		let delivered = false;
		if (!cancelled && panel === observerPanel) {
			delivered = await postObserverHostResponse(panel, message.requestId, true, result).catch(() => false);
		}
		if (!delivered && !observerDeactivationStarted && freeAccountSignup) {
			void vscode.window.showInformationMessage(freeAccountSetupIsPending(result)
				? 'Splunk received your Free Edition request but needs extra time to finish setting up the account. ' +
					'If a confirmation email does not arrive within 24 hours, contact Splunk Support.'
				: 'Thank you for registering. Your free edition account is on its way. ' +
					'You will receive an email within 10 minutes; check your spam folder if it does not arrive.');
		}
	} catch (error) {
		if (!cancelled) {
			void attachedObserverStopNotifier.notifyPossibleStop();
		}
		let delivered = false;
		if (!cancelled && panel === observerPanel) {
			delivered = await postObserverHostResponse(
				panel,
				message.requestId,
				false,
				undefined,
				getErrorMessage(error),
				cloudBridgeErrorMetadata(error),
			).catch(() => false);
		}
		if (!delivered && !observerDeactivationStarted && freeAccountSignup) {
			const metadata = cloudBridgeErrorMetadata(error);
			if (metadata.code === 'outcome_unknown' || metadata.retrySafe === false) {
				void vscode.window.showWarningMessage(getErrorMessage(error));
			} else {
				void vscode.window.showErrorMessage(`Free Edition signup failed: ${getErrorMessage(error)}`);
			}
		}
	} finally {
		observerHostRequestCancellations.delete(message.requestId);
	}
}

function isFreeAccountSignupRequest(request: ObserverHostRequest): boolean {
	return request.kind === 'cloud' && request.action === 'create-free-account';
}

function freeAccountSetupIsPending(value: unknown): boolean {
	if (typeof value !== 'object' || value === null) {
		return false;
	}
	const freeAccount = (value as { freeAccount?: unknown }).freeAccount;
	return typeof freeAccount === 'object'
		&& freeAccount !== null
		&& (freeAccount as { accountSetupPending?: unknown }).accountSetupPending === true;
}

async function performObserverHostRequest(
	context: vscode.ExtensionContext,
	request: ObserverHostRequest,
	signal: AbortSignal,
): Promise<unknown> {
	if (request.kind === 'view-state') {
		const key = 'obstudio.ui.' + request.key;
		if (Object.prototype.hasOwnProperty.call(request, 'state')) {
			await context.workspaceState.update(key, recoverableRulesDraft(request.state) ?? undefined);
			return null;
		}
		const previous = context.workspaceState.get(key) ?? null;
		const draft = recoverableRulesDraft(previous);
		if (JSON.stringify(previous) !== JSON.stringify(draft)) {
			await context.workspaceState.update(key, draft ?? undefined);
		}
		return draft;
	}
	if (request.kind === 'save-file') {
		return saveObserverHostFile(request, {
			choose: (name) => Promise.resolve(vscode.window.showSaveDialog({
				defaultUri: vscode.Uri.file(path.join(os.homedir(), name)),
				saveLabel: 'Download',
			})),
			write: (destination, bytes) => Promise.resolve(vscode.workspace.fs.writeFile(destination, bytes)),
		}, signal);
	}
	if (request.kind === 'http') {
		return requestObserverHostHTTP(request.method, request.path, request.body, signal);
	}
	return performCloudBridgeAction(context, request);
}

async function postObserverHostResponse(
	panel: vscode.WebviewPanel,
	requestId: string,
	ok: boolean,
	result?: unknown,
	error?: string,
	errorMetadata: { code?: string; retrySafe?: boolean; platform?: string } = {},
): Promise<boolean> {
	return panel.webview.postMessage({
		...errorMetadata,
		error,
		ok,
		requestId,
		result,
		type: 'obstudio.host.response',
	} satisfies ObserverHostResponseEnvelope);
}

async function performCloudBridgeAction(
	context: vscode.ExtensionContext,
	request: { action: CloudBridgeAction; payload?: ObserverHostCloudPayload },
): Promise<CloudActionResult> {
	const operation = () => performCloudBridgeActionExclusive(context, request);
	const result = await (cloudBridgeActionRequiresLifecycleSerialization(request.action)
		? observerCloudLifecycleOperations.run(operation)
		: operation());
	return result.status === undefined ? result : { ...result, status: withEditorCloudCleanupStatus(result.status) };

}

async function performCloudBridgeActionExclusive(
	context: vscode.ExtensionContext,
	request: { action: CloudBridgeAction; payload?: ObserverHostCloudPayload },
): Promise<CloudActionResult> {
	switch (request.action) {
		case 'initialize': {
			// Registration (registerClientWithSIS) is a stateless probe with nothing
			// persisted to restore, unlike a login session -- cimdRegistrationVerified
			// only ever becomes true as the direct result of a 'setup-cimd' response
			// within this webview session. The login session itself persists in
			// context.secrets and is restored here whenever CIMD is enabled.
			return initializeCloudBridgeState({
				readCimdSession: () => currentSISCIMDSessionStatus(context),
				readO11yOAuthSession: () => currentO11yOAuthSessionStatus(),
				readStatus: () => getObserverCloudJSON('/api/splunk/export'),
				refreshStatus: () => migrateStoredCloudConnection(context),
				registrationAndAuthProtocol: getRegistrationAndAuthProtocol(),
			});
		}
		case 'open-free-edition':
			await openCloudExternalUrl(splunkFreeEditionUrl);
			return {};
		case 'open-free-edition-terms':
			await openCloudExternalUrl(splunkFreeEditionTermsUrl);
			return {};
		case 'open-credential-storage-help':
			await openCloudExternalUrl(credentialStorageHelp(request.payload?.platform).url);
			return {};
		case 'open-ingest-token-help':
			await openCloudExternalUrl(splunkIngestTokenHelpUrl);
			return {};
		case 'open-splunk-platform-trial':
			await openCloudExternalUrl('https://www.splunk.com/en_us/download/splunk-cloud.html');
			return {};
		case 'open-hec-endpoint-help':
			await openCloudExternalUrl(hecEndpointHelpURL);
			return {};
		case 'open-hec-token-help':
			await openCloudExternalUrl(hecTokenHelpURL);
			return {};
		case 'open-observability-cloud':
		case 'open-observability-metrics':
		case 'open-observability-traces': {
			const realm = splunkRealmFromResponse(await getObserverCloudJSON('/api/splunk/export'));
			const path = request.action === 'open-observability-metrics' ? '#/metric-explorer'
				: request.action === 'open-observability-traces' ? '#/apm/traces' : '';
			await openCloudExternalUrl(`https://app.${realm}.observability.splunkcloud.com/${path}`);
			return {};
		}
		case 'open-splunk-search': {
			const searchURL = splunkSearchURLFromStatus(await getObserverCloudJSON('/api/splunk/logs'));
			if (!searchURL) { throw new Error('Splunk Web URL is unavailable for this logs destination.'); }
			await openCloudExternalUrl(searchURL);
			return {};
		}
		case 'open-realm-help':
			await openCloudExternalUrl(splunkRealmHelpUrl);
			return {};
		case 'open-observability-cloud-demo':
			await openCloudExternalUrl(splunkObservabilityCloudDemoUrl);
			return {};
		case 'open-observability-data-course':
			await openCloudExternalUrl(splunkObservabilityDataCourseUrl);
			return {};
		case 'open-observability-docs':
			await openCloudExternalUrl(splunkObservabilityDocsUrl);
			return {};
		case 'detect-free-account-region':
			return {
				region: freeAccountRegionFromResponse(
					await requestObserverFreeAccountJSON(
						'/api/splunk/free-account/region',
						undefined,
						observerCloudRequestTimeoutMs,
					),
				),
			};
		case 'create-free-account': {
			const payload = request.payload;
			if (
				payload === undefined
				|| typeof payload.firstName !== 'string'
				|| typeof payload.lastName !== 'string'
				|| typeof payload.email !== 'string'
				|| typeof payload.region !== 'string'
				|| !isSupportedFreeAccountRegion(payload.region)
				|| payload.termsAccepted !== true
			) {
				throw new ObserverCloudRequestError(
					'Free Edition signup details are missing.',
					'validation',
					true,
				);
			}
			const freeAccount = parseFreeAccountSubmissionResult(
				await requestObserverFreeAccountJSON(
					'/api/splunk/free-account',
					{
						email: payload.email,
						firstName: payload.firstName,
						lastName: payload.lastName,
						region: payload.region,
						termsAccepted: true,
					},
					freeAccountRequestTimeoutMs,
				),
			);
			if (freeAccount === undefined) {
				throw new ObserverCloudRequestError(
					'The signup outcome is unknown. Check your email before trying again.',
					'outcome_unknown',
					false,
				);
			}
			if (!freeAccount.intakeAcknowledged) {
				throw new ObserverCloudRequestError(
					'Splunk did not acknowledge the Free Edition signup intake.',
					'signup_not_acknowledged',
					true,
				);
			}
			return { freeAccount };
		}
		case 'open-skill-docs': {
			const url = skillDocsUrl(request.payload?.skill);
			if (url === undefined) {
				throw new Error('Unknown skill documentation request.');
			}
			await openCloudExternalUrl(url);
			return {};
		}
		case 'open-audit-report': {
			// Keep external navigation in the host so the Splunk Observability Studio webview remains
			// open and cannot choose an arbitrary destination.
			const url = auditReportUrl(observerBaseUrl, request.payload?.workspace);
			if (url === undefined) {
				throw new Error('Splunk Observability Studio is not running, so the audit report cannot be opened.');
			}
			await openCloudExternalUrl(url);
			return {};
		}
		case 'resolve-realm': {
			const destination = request.payload?.destination?.trim() ?? '';
			if (destination === '' || Buffer.byteLength(destination, 'utf8') > maxCloudDestinationBytes) {
				throw new Error('Enter a valid Splunk Observability Cloud URL.');
			}
			return {
				realm: splunkRealmFromResponse(
					await postObserverCloudJSON('/api/splunk/export/realm', { destination }),
				),
			};
		}
		case 'register-o11y-oauth': {
			const realm = request.payload?.realm?.trim() ?? '';
			const adminToken = request.payload?.adminToken?.trim() ?? '';
			if (realm === '') {
				throw new Error('Enter a valid Splunk Observability Cloud realm.');
			}
			if (adminToken === '') {
				throw new Error('Paste the admin X-SF-TOKEN.');
			}
			const result = o11yOAuthRegistrationResultFromResponse(
				await postObserverCloudJSON('/api/splunk/o11y-oauth/register', { adminToken, realm }),
			);
			return {
				o11yOAuthClientCreated: result.created,
				o11yOAuthClientId: result.clientId,
				o11yOAuthClientSecret: result.clientSecret,
			};
		}
		case 'setup-cimd': {
			const setupConfig = getSISCIMDOAuthConfiguration();
			appendObserverOutputLine(
				`[sis-cimd] registering with issuer=${setupConfig.issuer} clientId=${setupConfig.clientId} `
					+ `caBundle=${setupConfig.developmentCaBundlePath ?? '(none)'}`,
			);
			let registration;
			try {
				registration = await registerClientWithSIS(setupConfig);
			} catch (error) {
				const err = error as NodeJS.ErrnoException;
				appendObserverOutputLine(
					`[sis-cimd] registration failed: ${err?.message} `
						+ `(code=${err?.code ?? 'none'}, cause=${String((err as { cause?: unknown })?.cause ?? 'none')})`,
				);
				throw error;
			}
			appendObserverOutputLine(
				`[sis-cimd] registration verified: SIS redirected to ${registration.location} `
					+ `(session cookie max-age ${registration.cookieMaxAgeSeconds}s).`,
			);
			return {
				cimdRegistrationVerified: true,
				message: 'CIMD client registration verified with SIS. Splunk Observability Cloud export remains disconnected.',
			};
		}
		case 'login-cimd': {
			await signInToSISWithCIMD(context);
			return { cimdSession: await currentSISCIMDSessionStatus(context) };
		}
		case 'disconnect-cimd': {
			await clearSISSession(context);
			return { cimdSession: await currentSISCIMDSessionStatus(context) };
		}
		case 'refresh': {
			const status = await refreshCloudConnection(context);
			if (cloudSessionOnly(status)) { return { status }; }
			if (cloudStorageManaged(status) || editorCloudCleanupPending
				|| context.globalState.get<boolean>('splunkCloudStorageMigrated.v1') === true
				|| await context.secrets.get(splunkCloudCleanupPendingSecretKey) === '1') {
				await completeCloudStorageMigration(context);
			}
			return { status };
		}
		case 'login-o11y-oauth': {
			const realm = request.payload?.realm?.trim() ?? '';
			const orgId = request.payload?.orgId?.trim() ?? '';
			const clientId = request.payload?.clientId?.trim() ?? '';
			const clientSecret = request.payload?.clientSecret?.trim() ?? '';
			if (realm === '') {
				throw new Error('Enter a valid Splunk Observability Cloud realm.');
			}
			if (orgId === '') {
				throw new Error('Enter the O11y organization ID.');
			}
			if (clientId === '') {
				throw new Error('Paste the client ID.');
			}
			if (clientSecret === '') {
				throw new Error('Paste the client secret.');
			}
			return { o11yOAuthSession: await signInWithO11yOAuth(realm, orgId, clientId, clientSecret) };
		}
		case 'get-o11y-oauth-session': {
			return { o11yOAuthSession: await currentO11yOAuthSessionStatus() };
		}
		case 'disconnect-o11y-oauth': {
			await postObserverCloudJSON('/api/splunk/o11y-oauth/session/disconnect', {});
			return { o11yOAuthSession: await currentO11yOAuthSessionStatus() };
		}
		case 'connect': {
			const reuseSavedToken = request.payload?.reuseSavedToken === true;
			const requestedRealm = request.payload?.realm?.trim().toLowerCase() ?? '';
			if (reuseSavedToken && (request.payload?.accessToken !== '' || !/^[a-z]{2,12}[0-9]+$/.test(requestedRealm))) {
				throw new Error('Enter a valid saved connection realm.');
			}
			const connection = reuseSavedToken ? { realm: requestedRealm, accessToken: '' } : cloudConnectionFromRequest(request);
			const expectedVersion = cloudExpectedVersionFromRequest(request);
			const current = await getObserverCloudJSON('/api/splunk/export');
			if (typeof current !== 'object' || current === null
				|| typeof (current as { storageManaged?: boolean }).storageManaged !== 'boolean') {
				throw new Error('Update the connected Splunk Observability Studio collector to save connections securely.');
			}
			const status = await reconcileCloudMutation('/api/splunk/export', {
				...connection, expectedVersion,
				...(request.payload?.sessionOnly === true ? { sessionOnly: true } : {}),
				enabled: request.payload?.enabled ?? true,
				...(reuseSavedToken ? { reuseSavedToken: true } : {}),
				...(request.payload?.preserveEnabled ? { preserveEnabled: true } : {}),
			}, saved => confirmedCloudConnection(saved, current, connection.realm));
			if (request.payload?.sessionOnly === true && cloudSessionOnly(status) && cloudStatusConnected(status)) { return { status }; }
			if (!cloudStorageManaged(status)) {
				throw new Error('The collector did not confirm secure connection storage. Update the collector and retry.');
			}
			await completeCloudStorageMigration(context);
			return { status };
		}
		case 'set-enabled': {
			if (typeof request.payload?.enabled !== 'boolean') {
				throw new Error('Remote export state is missing.');
			}
			const expectedVersion = cloudExpectedVersionFromRequest(request);
			const previous = await getObserverCloudJSON('/api/splunk/export');
			const enabled = request.payload.enabled;
			const status = await reconcileCloudMutation('/api/splunk/export/enabled', { enabled, expectedVersion }, saved =>
				(cloudStorageManaged(saved) || cloudSessionOnly(saved)) && cloudStatusConnected(saved) && (saved as {enabled?: boolean}).enabled === enabled
				&& cloudStatusVersion(saved) !== undefined && cloudStatusVersion(saved) !== cloudStatusVersion(previous));
			if (cloudStorageManaged(status)) { await completeCloudStorageMigration(context); }
			return { status };
		}
		case 'forget': {
			if (request.payload?.sessionOnly === true) {
				const status = await reconcileCloudMutation('/api/splunk/export/forget', { expectedVersion: cloudExpectedVersionFromRequest(request) }, saved => cloudSessionOnly(saved) && cloudStatusHasNoConfiguration(saved) && !cloudStatusConnected(saved));
				return { status };
			}
			await context.globalState.update(splunkCloudForgetPendingStateKey, true);
			try {
				const status = await reconcileCloudMutation('/api/splunk/export/forget', {
					expectedVersion: cloudExpectedVersionFromRequest(request),
				}, saved => cloudStorageManaged(saved) && cloudStatusHasNoConfiguration(saved) && !cloudStatusConnected(saved));
				await completeCloudStorageMigration(context);
				return { status };
			} catch (error) {
				if (!(error instanceof ObserverCloudRequestError && error.code === 'outcome_unknown')) {
					await context.globalState.update(splunkCloudForgetPendingStateKey, undefined);
				}
				throw error;
			}
		}

	}
}

function confirmedCloudConnection(saved: unknown, previous: unknown, realm: string): boolean {
	const version = cloudStatusVersion(saved);
	// A new version cannot confirm replacement of an existing, masked token.
	return cloudStatusHasNoConfiguration(previous)
		&& version !== undefined && cloudStorageManaged(saved) && cloudStatusConnected(saved)
		&& (saved as {realm?: string}).realm === realm
		&& version !== cloudStatusVersion(previous);
}

async function refreshCloudConnection(context: vscode.ExtensionContext): Promise<unknown> {
	let observed: unknown;
	try {
		return await reconcileCloudMutation('/api/splunk/export/refresh', {}, saved => {
			observed = saved;
			return false;
		});
	} catch (error) {
		if (cloudStorageManaged(observed) && (cloudStatusConnected(observed) || cloudStatusHasNoConfiguration(observed))) {
			await completeCloudStorageMigration(context);
		}
		throw error;
	}
}

async function reconcileCloudMutation(path: string, body: Record<string, unknown>, committed: (status: unknown) => boolean): Promise<unknown> {
	try {
		return await postObserverCloudJSON(path, body);
	} catch (error) {
		let observed = false;
		try {
			const saved = await getObserverCloudJSON('/api/splunk/export');
			observed = true;
			const rejectedBeforeCommit = error instanceof ObserverCloudResponseError && [401, 403, 409].includes(error.statusCode);
			if (!rejectedBeforeCommit && committed(saved)) { return saved; }
		} catch { /* Retain the source credential until saved state can be confirmed. */ }
		if (error instanceof ObserverCloudResponseError && error.code === 'credential_storage_unavailable') { throw error; }
		if (!observed && error instanceof ObserverCloudResponseError && error.statusCode >= 500) {
			throw new ObserverCloudRequestError('The Cloud connection request outcome is unknown. Reload saved connection before trying again.', 'outcome_unknown', false);
		}
		throw error;
	}
}

async function openCloudExternalUrl(url: string): Promise<void> {
	const opened = await vscode.env.openExternal(vscode.Uri.parse(url));
	if (!opened) {
		throw new Error('VS Code could not open the external page.');
	}
}

function cloudConnectionFromRequest(
	request: { action: CloudBridgeAction; payload?: ObserverHostCloudPayload },
): StoredSplunkCloudConnection {
	const accessToken = request.payload?.accessToken?.trim() ?? '';
	const realm = request.payload?.realm?.trim().toLowerCase() ?? '';
	const parsed = parseStoredSplunkCloudConnection(JSON.stringify({ accessToken, realm }));
	if (parsed === undefined) {
		throw new Error('Enter a valid Splunk Observability Cloud realm and access token.');
	}
	return parsed;
}

function cloudExpectedVersionFromRequest(
	request: { action: CloudBridgeAction; payload?: ObserverHostCloudPayload },
): string | undefined {
	const expectedVersion = request.payload?.expectedVersion;
	return typeof expectedVersion === 'string' ? expectedVersion : undefined;
}

function cloudSessionOnly(status: unknown): boolean {
 return typeof status === 'object' && status !== null && (status as { sessionOnly?: boolean }).sessionOnly === true;
}

function cloudStorageManaged(status: unknown): boolean {
	return typeof status === 'object' && status !== null
		&& (status as { storageManaged?: boolean }).storageManaged === true && !cloudSessionOnly(status);
}

function withEditorCloudCleanupStatus(status: unknown): unknown {
	return editorCloudCleanupPending && typeof status === 'object' && status !== null
		? { ...status, cleanupPending: true }
		: status;
}

async function completeCloudStorageMigration(context: vscode.ExtensionContext): Promise<void> {
	editorCloudCleanupPending = true;
	let completed = false;
	try {
		await context.globalState.update('splunkCloudStorageMigrated.v1', true);
		completed = true;
	} catch {
		try {
			await context.secrets.store(splunkCloudCleanupPendingSecretKey, '1');
			if (await context.secrets.get(splunkCloudCleanupPendingSecretKey) !== '1') { throw new Error('cleanup intent was not saved'); }
		} catch {
			appendObserverOutputLine('[splunk-export] Connection saved. Could not record editor credential cleanup; retry Connect or Disconnect after editor storage recovers.');
			return;
		}
	}
	try {
		await context.secrets.delete(splunkCloudConnectionSecretKey);
		if (await context.secrets.get(splunkCloudConnectionSecretKey) !== undefined) { throw new Error('editor credential remains stored'); }
		if (completed) {
			await context.secrets.delete(splunkCloudCleanupPendingSecretKey);
			if (await context.secrets.get(splunkCloudCleanupPendingSecretKey) !== undefined) { throw new Error('cleanup intent remains stored'); }
		}
		await context.globalState.update(splunkCloudForgetPendingStateKey, undefined);
		editorCloudCleanupPending = !completed;
	} catch {
		appendObserverOutputLine('[splunk-export] Connection saved. Old editor credential cleanup will retry when Cloud opens.');
	}
}

async function migrateStoredCloudConnection(context: vscode.ExtensionContext): Promise<unknown> {
	const status = await initializeSplunkCloudStatus({
		isManagedObserver: !observerUsesSharedServer,
		readStatus: () => getObserverCloudJSON('/api/splunk/export'),
		refreshManagedStatus: () => refreshCloudConnection(context),
	});
	if (cloudSessionOnly(status)) { return status; }
	if (context.globalState.get<boolean>(splunkCloudForgetPendingStateKey) === true
		|| context.globalState.get<boolean>('splunkCloudStorageMigrated.v1') === true
		|| await context.secrets.get(splunkCloudCleanupPendingSecretKey) === '1') {
		await completeCloudStorageMigration(context);
		return status;
	}
	if (observerUsesSharedServer) { return status; }
	if (cloudStorageManaged(status)) {
		if (cloudStatusConnected(status) || cloudStatusHasNoConfiguration(status)) {
			await completeCloudStorageMigration(context);
		}
		return status;
	}
	if (!cloudStatusHasNoConfiguration(status)) { return status; }
	const stored = parseStoredSplunkCloudConnection(await context.secrets.get(splunkCloudConnectionSecretKey));
	if (stored === undefined) { return status; }
	const result = await reconcileCloudMutation('/api/splunk/export', {
		...stored,
		enabled: context.globalState.get<boolean>(splunkCloudExportEnabledStateKey) === true,
		expectedVersion: cloudStatusVersion(status),
	}, saved => confirmedCloudConnection(saved, status, stored.realm));
	if (!cloudStorageManaged(result)) {
		throw new Error('The collector did not confirm secure connection storage. Update the collector and retry.');
	}
	await completeCloudStorageMigration(context);
	return result;
}

async function restoreManagedObserverCloudConnection(context: vscode.ExtensionContext): Promise<void> {
	try {
		const status = await migrateStoredCloudConnection(context);
		if (cloudStatusConnected(status)) {
			appendObserverOutputLine('[splunk-export] restored cloud connection.');
		}
	} catch (error) {
		appendObserverOutputLine(
			`[splunk-export] could not restore cloud connection: ${getErrorMessage(error)}`,
		);
	}
}

async function requestObserverHostHTTP(
	method: 'GET' | 'POST',
	pathname: string,
	body: string | undefined,
	signal: AbortSignal,
): Promise<{
	body: string;
	headers?: Record<string, string>;
	status: number;
	statusText: string;
}> {
	const mutation = isLogsMutation({ kind: 'http', method, path: pathname.split('?')[0] });
	const notSent = (error: Error) => mutation
		? new ObserverCloudRequestError(error.message, 'request_not_sent', true)
		: error;
	if (observerBaseUrl === undefined || observerLifecycleState.status !== 'running') {
		throw notSent(new Error('Splunk Observability Studio is not running.'));
	}
	if (signal.aborted) {
		throw notSent(new Error('Splunk Observability Studio request was cancelled.'));
	}

	const url = buildObserverApiUrl(pathname);
	if (url.protocol !== 'http:' && url.protocol !== 'https:') {
		throw notSent(new Error('Splunk Observability Studio requests require HTTP or HTTPS.'));
	}
	if (!isLoopbackObserverHost(url.hostname)) {
		throw notSent(new Error('Splunk Observability Studio requests require a loopback service.'));
	}

	const payload = body === undefined ? undefined : Buffer.from(body, 'utf8');
	const responseByteLimit = observerHostResponseByteLimit(url);
	const headers: http.OutgoingHttpHeaders = { Accept: 'application/json' };
	if (payload !== undefined) {
		headers['Content-Length'] = String(payload.length);
		headers['Content-Type'] = 'application/json';
	}
	const transport = url.protocol === 'https:' ? https : http;
	return new Promise((resolve, reject) => {
		let settled = false;
		let sent = false;
		let timedOut = false;
		const finish = (callback: () => void) => {
			if (settled) {
				return;
			}
			settled = true;
			signal.removeEventListener('abort', onAbort);
			callback();
		};
		const fail = (error: Error) => finish(() => {
			if (mutation && (sent || timedOut)) {
				reject(new ObserverCloudRequestError('The logs request outcome is unknown. Reload saved logs settings before trying again.', 'outcome_unknown', false));
			} else {
				reject(notSent(error));
			}
		});
		const request = transport.request(url, { headers, method }, (response) => {
			void collectObserverHostHTTPResponse(response, request, responseByteLimit).then(
				(result) => finish(() => {
					if (method === 'GET' && url.pathname === '/api/splunk/export' && result.status >= 200 && result.status < 300) {
						try { result.body = JSON.stringify(withEditorCloudCleanupStatus(JSON.parse(result.body))); }
						catch { /* Preserve malformed responses for the caller's normal error handling. */ }
					}
					resolve(result);
				}),
				fail,
			);
		});
		const onAbort = () => request.destroy(new Error('Splunk Observability Studio request was cancelled.'));
		signal.addEventListener('abort', onAbort, { once: true });
		request.once('finish', () => { sent = true; });
		request.setTimeout(mutation ? logsMutationTimeoutMs : observerHostHTTPTimeoutMs(pathname), () => {
			timedOut = true;
			request.destroy(new Error('Splunk Observability Studio request timed out.'));
		});
		request.once('error', fail);
		request.end(payload);
	});
}

async function getObserverCloudJSON(
	pathname: string,
	timeoutMs = observerCloudRequestTimeoutMs,
): Promise<unknown> {
	if (observerBaseUrl === undefined || observerLifecycleState.status !== 'running') {
		throw new Error('Splunk Observability Studio is not running.');
	}

	const url = buildObserverApiUrl(pathname);
	if (!isLoopbackObserverHost(url.hostname)) {
		throw new Error('Splunk Observability Studio cloud requests require a loopback service.');
	}

	const response = await requestObserverCloudJSON(url, undefined, timeoutMs);
	if (response.statusCode >= 200 && response.statusCode < 300) {
		return response.body;
	}
	throw observerCloudResponseError(response.statusCode, response.body);
}

async function requestObserverFreeAccountJSON(
	pathname: string,
	body: Record<string, unknown> | undefined,
	timeoutMs: number,
): Promise<unknown> {
	if (observerBaseUrl === undefined || observerLifecycleState.status !== 'running') {
		throw new ObserverCloudRequestError(
			'Splunk Observability Studio is not running.',
			'observer_unavailable',
			true,
		);
	}
	const url = buildObserverApiUrl(pathname);
	if (!isLoopbackObserverHost(url.hostname)) {
		throw new ObserverCloudRequestError(
			'Free Edition signup requires a loopback Splunk Observability Studio service.',
			'insecure_observer',
			true,
		);
	}

	try {
		const response = await requestObserverCloudJSON(url, body, timeoutMs);
		if (response.statusCode >= 200 && response.statusCode < 300) {
			return response.body;
		}
		throw observerCloudResponseError(response.statusCode, response.body);
	} catch (error) {
		if (error instanceof ObserverCloudRequestError) {
			throw error;
		}
		if (error instanceof ObserverCloudResponseError) {
			if (body === undefined || !freeAccountSubmissionFailureIsOutcomeUnknown(error)) {
				throw error;
			}
			throw new ObserverCloudRequestError(
				'The signup outcome is unknown. Check your email before trying again.',
				'outcome_unknown',
				false,
			);
		}
		throw new ObserverCloudRequestError(
			body === undefined
				? getErrorMessage(error)
				: 'The signup outcome is unknown. Check your inbox before submitting again.',
			body === undefined ? 'region_detection_failed' : 'outcome_unknown',
			body === undefined,
		);
	}
}

async function postObserverCloudJSON(
	pathname: string,
	body: Record<string, unknown>,
): Promise<unknown> {
	if (observerBaseUrl === undefined || observerLifecycleState.status !== 'running') {
		throw new Error('Splunk Observability Studio is not running.');
	}

	const url = buildObserverApiUrl(pathname);
	if (!isLoopbackObserverHost(url.hostname)) {
		throw new Error('Cloud connection changes require a loopback Splunk Observability Studio service.');
	}
	let response: { body: unknown; statusCode: number };
	try {
		response = await requestObserverCloudJSON(url, body, cloudMutationTimeoutMs);
	} catch (error) {
		if (error instanceof ObserverCloudRequestError) { throw error; }
		if (["/api/splunk/export", "/api/splunk/export/forget", "/api/splunk/export/enabled", "/api/splunk/export/refresh"].includes(pathname)
			&& !(error instanceof ObserverCloudResponseError && error.statusCode >= 400)) {
			throw new ObserverCloudRequestError('The Cloud connection request outcome is unknown. Reload saved connection before trying again.', 'outcome_unknown', false);
		}
		throw error;
	}
	if (response.statusCode >= 200 && response.statusCode < 300) {
		return response.body;
	}
	throw observerCloudResponseError(response.statusCode, response.body);
}

async function requestObserverCloudJSON(
	url: URL,
	body: Record<string, unknown> | undefined,
	timeoutMs = observerCloudRequestTimeoutMs,
): Promise<{ body: unknown; statusCode: number }> {
	const payload = body === undefined ? undefined : Buffer.from(JSON.stringify(body), 'utf8');
	const headers: http.OutgoingHttpHeaders = {
		Accept: 'application/json',
	};
	if (payload !== undefined) {
		headers['Content-Length'] = String(payload.length);
		headers['Content-Type'] = 'application/json';
	}
	const transport = url.protocol === 'https:' ? https : http;
	return new Promise((resolve, reject) => {
		let settled = false;
		let sent = false;
		let timeout: NodeJS.Timeout | undefined;
		const finish = (callback: () => void) => {
			if (settled) {
				return;
			}
			settled = true;
			if (timeout !== undefined) {
				clearTimeout(timeout);
			}
			callback();
		};
		const request = transport.request(url, {
			headers,
			method: payload === undefined ? 'GET' : 'POST',
		}, (response) => {
			void collectObserverHostHTTPResponse(response, request, 1024 * 1024).then((result) => {
				try {
					const parsedBody = parseObserverCloudResponseBody(result.status, result.body);
					finish(() => resolve({ body: parsedBody, statusCode: result.status }));
				} catch (error) {
					finish(() => reject(error));
				}
			}, (error: Error) => finish(() => reject(error)));
		});
		timeout = setTimeout(() => {
			const error = new Error('Splunk Observability Studio cloud request timed out.');
			request.destroy(error);
			finish(() => reject(error));
		}, timeoutMs);
		request.once('finish', () => { sent = true; });
		request.once('error', (error) => finish(() => reject(payload !== undefined && !sent
			? new ObserverCloudRequestError(error.message, 'request_not_sent', true)
			: error)));
		request.end(payload);
	});
}

function freeAccountRegionFromResponse(value: unknown): string {
	const region = typeof value === 'object' && value !== null
		? (value as Record<string, unknown>).region
		: undefined;
	if (typeof region !== 'string' || !isSupportedFreeAccountRegion(region)) {
		throw new ObserverCloudRequestError(
			'Splunk Observability Studio returned an invalid Free Edition region.',
			'invalid_response',
			true,
		);
	}
	return region;
}

function splunkRealmFromResponse(value: unknown): string {
	const realm = typeof value === 'object' && value !== null
		? (value as Record<string, unknown>).realm
		: undefined;
	if (typeof realm !== 'string' || !/^[a-z]{2,12}[0-9]+$/.test(realm)) {
		throw new Error('Splunk Observability Studio returned an invalid Splunk Observability Cloud realm.');
	}
	return realm;
}

function o11yOAuthRegistrationResultFromResponse(
	value: unknown,
): { clientId: string; clientSecret?: string; created: boolean } {
	const record = typeof value === 'object' && value !== null ? value as Record<string, unknown> : undefined;
	const clientId = record?.clientId;
	const created = record?.created;
	const clientSecret = record?.clientSecret;
	if (
		typeof clientId !== 'string' || clientId === ''
		|| typeof created !== 'boolean'
		|| (clientSecret !== undefined && typeof clientSecret !== 'string')
	) {
		throw new Error('Splunk Observability Studio returned an invalid registration response.');
	}
	return { clientId, clientSecret, created };
}

function cloudBridgeErrorMetadata(error: unknown): { code?: string; retrySafe?: boolean; platform?: string } {
	if (error instanceof ObserverCloudRequestError || error instanceof ObserverCloudResponseError) {
		return { code: error.code ?? (error instanceof ObserverCloudResponseError && error.statusCode === 409 ? 'settings_changed' : undefined), retrySafe: error.retrySafe, ...(error instanceof ObserverCloudResponseError && error.platform ? { platform: error.platform } : {}) };
	}
	return {};
}

function buildObserverApiUrl(pathname: string): URL {
	if (observerBaseUrl === undefined) {
		throw new Error('Splunk Observability Studio is not running.');
	}
	const normalizedBase = `${normalizeObserverBaseUrl(observerBaseUrl)}/`;
	const relativePath = pathname.replace(/^\/+/, '');
	return new URL(relativePath, normalizedBase);
}

// ---------------------------------------------------------------------------
// Port helpers
// ---------------------------------------------------------------------------

async function ensurePortAvailable(reservation: PortReservation): Promise<number> {
	return new Promise((resolve, reject) => {
		const server = net.createServer();
		server.once('error', (error: NodeJS.ErrnoException) => {
			if (error.code === 'EADDRINUSE') {
				void identifyPortOwner(reservation.port).then((owner) => {
					const detail = formatPortConflictMessage({
						owner,
						port: reservation.port,
						role: reservation.role,
						settingName: reservation.settingName,
					});
					logObserverLifecycle(detail);
					const error = new Error(detail);
					Object.assign(error, { startupHint: getObserverStartupHint('port-conflict') });
					reject(error);
				});
				return;
			}
			logObserverLifecycle(`Port check failed for ${reservation.role} port ${reservation.port}: ${error.message}`);
			reject(error);
		});
		server.listen(reservation.port, '127.0.0.1', () => {
			server.close((error) => {
				if (error) { reject(error); return; }
				resolve(reservation.port);
			});
		});
	});
}

async function identifyPortOwner(port: number): Promise<string | undefined> {
	const listener = await readListeningProcess(port);
	if (listener === undefined) {
		return undefined;
	}
	const command = listener.executablePath === undefined
		? 'process'
		: path.basename(listener.executablePath);
	return `${command} (PID ${listener.pid})`;
}

async function waitForObserverReady(
	endpoints: ObserverEndpointRoles,
	options: ObserverProbeOptions,
	runId: number,
): Promise<Extract<ObserverProbeResult, { status: 'ready' }>> {
	const startupDeadline = Date.now() + 15_000;
	// A freshly-built, not-yet-scanned binary's very first connections can get an empty
	// response from local security/network-filtering software (observed with Cisco Secure
	// Endpoint's content filter) rather than from a genuinely different service. Two
	// closely-spaced retries were not enough to reliably outlast that window, so this
	// allows several, spaced further apart, while staying well inside startupDeadline.
	const maxMismatchAttempts = 6;
	const mismatchRetryDelayMs = 250;
	let lastError: Error | undefined;
	let mismatchAttempts = 0;

	while (Date.now() < startupDeadline) {
		assertObserverRunCurrent(observerLifecycleState, runId);

		const probe = await probeObserver(endpoints, 500, options);
		assertObserverRunCurrent(observerLifecycleState, runId);

		switch (probe.status) {
			case 'ready':
				return probe;
			case 'mismatch': {
				mismatchAttempts += 1;
				appendObserverOutputLine(`Splunk Observability Studio health probe mismatch at ${endpoints.healthUrl}: ${probe.reason}`);
				logObserverLifecycle(`Run ${runId}: Splunk Observability Studio health probe mismatch at ${endpoints.healthUrl}: ${probe.reason}`);
				if (mismatchAttempts < maxMismatchAttempts) {
					logObserverLifecycle(
						`Run ${runId}: retrying after mismatch (attempt ${mismatchAttempts} of ${maxMismatchAttempts}).`,
					);
					await delay(mismatchRetryDelayMs);
					break;
				}
				const mismatchContext = observerUsesSharedServer ? 'shared-reuse' : 'startup-reuse';
				const wrappedError = new Error(formatObserverProbeMismatchMessage(endpoints.restBaseUrl, mismatchContext));
				Object.assign(wrappedError, { startupHint: getObserverProbeMismatchHint(mismatchContext) });
				throw wrappedError;
			}
			case 'unavailable':
				lastError = probe.error;
				if (!observerUsesSharedServer && observerProcess === undefined) {
					break;
				}
				await delay(100);
		}
	}

	if (lastError !== undefined) {
		const rawProbeDetail = getErrorMessage(lastError);
		appendObserverOutputLine(`Splunk Observability Studio health probe unavailable at ${endpoints.healthUrl}: ${rawProbeDetail}`);
		logObserverLifecycle(`Run ${runId}: Splunk Observability Studio readiness failed for ${endpoints.healthUrl}: ${rawProbeDetail}`);
		const unavailableContext = observerUsesSharedServer ? 'shared-reuse' : 'startup';
		const wrappedError = new Error(formatObserverProbeUnavailableMessage(endpoints.restBaseUrl, unavailableContext));
		Object.assign(wrappedError, { startupHint: getObserverProbeUnavailableHint(unavailableContext) });
		throw wrappedError;
	}
	const unavailableContext = observerUsesSharedServer ? 'shared-reuse' : 'startup';
	logObserverLifecycle(`Run ${runId}: Splunk Observability Studio readiness ended without a probe result at ${endpoints.healthUrl}.`);
	const wrappedError = new Error(formatObserverProbeUnavailableMessage(endpoints.restBaseUrl, unavailableContext));
	Object.assign(wrappedError, { startupHint: getObserverProbeUnavailableHint(unavailableContext) });
	throw wrappedError;
}

async function probeObserver(
	endpoints: ObserverEndpointRoles,
	timeoutMs: number,
	options: ObserverProbeOptions,
): Promise<ObserverProbeResult> {
	return new Promise((resolve) => {
		const target = new URL(endpoints.healthUrl);
		const client = target.protocol === 'https:' ? https : http;
		let settled = false;

		const finish = (callback: () => void) => {
			if (settled) {
				return;
			}
			settled = true;
			callback();
		};

		const request = client.request(target, { method: 'GET' }, (response) => {
			void collectObserverHostHTTPResponse(
				response,
				request,
				observerHostResponseByteLimit(target),
			).then((result) => {
				if (result.status !== 200) {
					finish(() => resolve({
						status: 'mismatch',
						reason: `${target.toString()} returned status ${result.status}`,
						retryable: result.status >= 500,
					}));
					return;
				}

				let parsed: unknown;
				try {
					parsed = JSON.parse(result.body);
				} catch {
					const contentType = result.headers?.['content-type'] ?? '(none)';
					finish(() => resolve({
						status: 'mismatch',
						reason: `${target.toString()} returned invalid JSON `
							+ `(content-type: ${contentType}, length: ${result.body.length})`,
						retryable: true,
					}));
					return;
				}

				const reason = validateObserverHealth(parsed, options);
				if (reason !== undefined) {
					finish(() => resolve({ status: 'mismatch', reason }));
					return;
				}

				finish(() => resolve({ status: 'ready', health: parsed as ObserverHealth }));
			}, (error: Error) => finish(() => resolve({ status: 'unavailable', error })));
		});

		request.setTimeout(timeoutMs, () => {
			request.destroy();
			finish(() => resolve({
				status: 'unavailable',
				error: new Error(`Timed out waiting for Splunk Observability Studio health on ${target.toString()}`),
			}));
		});
		request.once('error', (error: NodeJS.ErrnoException) => {
			if (
				error.code === 'ECONNABORTED'
				|| error.code === 'ECONNREFUSED'
				|| error.code === 'ECONNRESET'
				|| error.code === 'EHOSTUNREACH'
				|| error.code === 'ENOTFOUND'
				|| error.code === 'EPIPE'
			) {
				finish(() => resolve({ status: 'unavailable', error }));
				return;
			}
			finish(() => resolve({
				status: 'mismatch',
				reason: `Failed to query ${target.toString()}: ${error.message}`,
			}));
		});
		request.end();
	});
}

function validateObserverHealth(raw: unknown, options: ObserverProbeOptions): string | undefined {
	if (raw === null || typeof raw !== 'object') {
		return 'health response was not a JSON object';
	}

	const health = raw as ObserverHealth;
	if (health.kind !== observerKind) {
		return `expected kind=${observerKind}, got ${String(health.kind)}`;
	}
	if (health.apiVersion !== observerAPIVersion) {
		return `expected apiVersion=${observerAPIVersion}, got ${String(health.apiVersion)}`;
	}
	if (!options.requireStableOtlp) {
		return undefined;
	}
	if (health.endpoints?.otlpHttp !== observerOtlpHttpEndpoint) {
		return `expected OTLP/HTTP endpoint ${observerOtlpHttpEndpoint}, got ${String(health.endpoints?.otlpHttp)}`;
	}
	if (health.endpoints?.otlpGrpc !== observerOtlpGrpcEndpoint) {
		return `expected OTLP/gRPC endpoint ${observerOtlpGrpcEndpoint}, got ${String(health.endpoints?.otlpGrpc)}`;
	}
	return undefined;
}

function enqueueObserverConfigurationRestart(context: vscode.ExtensionContext): Promise<void> {
	const previousRestart = observerConfigurationRestartOperation;
	let restartOperation: Promise<void>;
	restartOperation = (previousRestart === undefined
		? restartObserver(context)
		: previousRestart.catch(() => undefined).then(() => restartObserver(context))
	).finally(() => {
		if (observerConfigurationRestartOperation === restartOperation) {
			observerConfigurationRestartOperation = undefined;
		}
	});
	observerConfigurationRestartOperation = restartOperation;
	return restartOperation;
}

async function waitForObserverConfigurationRestartCompletion(): Promise<void> {
	let firstError: unknown;
	while (observerConfigurationRestartOperation !== undefined) {
		const operation = observerConfigurationRestartOperation;
		try {
			await operation;
		} catch (error) {
			firstError ??= error;
		}
		if (observerConfigurationRestartOperation === operation) {
			observerConfigurationRestartOperation = undefined;
		}
	}
	if (firstError !== undefined) {
		throw firstError;
	}
}

async function settleObserverConfigurationRestart(): Promise<void> {
	try {
		await waitForObserverConfigurationRestartCompletion();
	} catch (error) {
		logObserverLifecycle(`Prior Splunk Observability Studio configuration restart failed: ${getErrorMessage(error)}`);
	}
}

async function restartObserver(context: vscode.ExtensionContext): Promise<void> {
	await stopObserver();
	try {
		await ensureObserverRunning(context);
		refreshObserverPanel();
		void maybeOfferDetectedAgentIntegrations(context);
	} catch (error) {
		if (isObserverLifecycleCancelled(error)) {
			refreshObserverPanel();
			return;
		}
		const message = getErrorMessage(error);
		void vscode.window.showErrorMessage(`Splunk Observability Studio could not start: ${message}`);
		refreshObserverPanel();
	}
}

function getObserverWebviewHtmlForPanel(panel: vscode.WebviewPanel): string {
	if (observerWebviewRootUri === undefined) {
		throw new Error('Splunk Observability Studio webview assets are not configured.');
	}
	const scriptUri = panel.webview.asWebviewUri(
		vscode.Uri.joinPath(observerWebviewRootUri, 'main.js'),
	).toString();
	const styleUri = panel.webview.asWebviewUri(
		vscode.Uri.joinPath(observerWebviewRootUri, 'main.css'),
	).toString();
	return getObserverWebviewHtml(
		panel.webview.cspSource,
		scriptUri,
		styleUri,
	);
}

function disposeObserverPanelRuntime(): void {
	observerPanelTelemetry?.dispose();
	observerPanelTelemetry = undefined;
	for (const cancel of observerHostRequestCancellations.values()) {
		cancel();
	}
	observerHostRequestCancellations.clear();
}

function delay(ms: number): Promise<void> {
	return new Promise((resolve) => { setTimeout(resolve, ms); });
}

function buildManagedObserverBaseUrl(port: number): string {
	return `http://${managedObserverHost}:${port}`;
}

function parseInternalTestPort(value: unknown, fallback: number): number {
	if (value === undefined) {
		return fallback;
	}
	if (typeof value !== 'number' || !Number.isSafeInteger(value) || value <= 0 || value > 65_535) {
		throw new Error('Splunk Observability Studio test OTLP ports must be integers between 1 and 65535.');
	}
	return value;
}

function getConfiguredManagedObserverPort(): number {
	return managedObserverPort;
}

function appendObserverOutput(text: string): void {
	if (observerOutputChannel === undefined) {
		return;
	}

	try {
		observerOutputChannel.append(text);
	} catch {
		// VS Code can dispose the output channel during extension-host shutdown.
	}
}

function appendObserverOutputLine(text: string): void {
	appendObserverOutput(`${text}\n`);
}

function logObserverLifecycle(message: string): void {
	appendObserverOutputLine(`[extension] ${message}`);
}

function getConfiguredSharedObserverUrl(): string | undefined {
	const raw = vscode.workspace.getConfiguration('observability-studio').get<string>(sharedObserverUrlSetting);
	if (raw === undefined) {
		return undefined;
	}

	const trimmed = raw.trim();
	if (trimmed.length === 0) {
		return undefined;
	}
	return normalizeSharedObserverBaseUrl(trimmed);
}

function getDetectedAgentIntegrations(): AgentIntegrationSpec[] {
	const home = os.homedir();
	return agentIntegrationSpecs.filter((spec) => spec.detectPaths(home).some((candidate) => fs.existsSync(candidate)));
}

function integrationPromptDismissalKey(target: AgentIntegrationTarget): string {
	return `${agentIntegrationPromptDismissedPrefix}${target}`;
}

function agentIntegrationConfigFingerprintKey(target: AgentIntegrationTarget): string {
	return `${agentIntegrationConfigFingerprintPrefix}${target}`;
}

function formatAgentLabelList(labels: string[]): string {
	if (labels.length === 0) {
		return '';
	}
	if (labels.length === 1) {
		return labels[0];
	}
	if (labels.length === 2) {
		return `${labels[0]} and ${labels[1]}`;
	}
	return `${labels.slice(0, -1).join(', ')}, and ${labels[labels.length - 1]}`;
}

async function waitForAgentIntegrationRefreshCompletion(): Promise<void> {
	let firstError: unknown;
	while (agentIntegrationRefreshOperation !== undefined) {
		const operation = agentIntegrationRefreshOperation;
		try {
			await operation.promise;
		} catch (error) {
			firstError ??= error;
		}
		if (agentIntegrationRefreshOperation?.promise === operation.promise) {
			agentIntegrationRefreshOperation = undefined;
		}
	}
	if (firstError !== undefined) {
		throw firstError;
	}
}

async function waitForAgentIntegrationConfigurationCompletion(): Promise<void> {
	while (agentIntegrationConfigurationOperations.size > 0) {
		await Promise.allSettled([...agentIntegrationConfigurationOperations]);
	}
}

function getStoredAgentIntegrationConfigFingerprint(
	context: vscode.ExtensionContext,
	target: AgentIntegrationTarget,
): unknown {
	return agentIntegrationConfigFingerprints.get(target)
		?? context.globalState.get<unknown>(agentIntegrationConfigFingerprintKey(target));
}

function sortJSONValue(value: unknown): unknown {
	if (Array.isArray(value)) {
		return value.map(sortJSONValue);
	}
	if (typeof value !== 'object' || value === null) {
		return value;
	}
	return Object.fromEntries(
		Object.entries(value as Record<string, unknown>)
			.sort(([left], [right]) => left.localeCompare(right))
			.map(([key, child]) => [key, sortJSONValue(child)]),
	);
}

function readAgentIntegrationManagedConfig(spec: AgentIntegrationSpec): AgentIntegrationManagedConfig | undefined {
	const configPath = spec.configPath(os.homedir());
	if (!fs.existsSync(configPath)) {
		return undefined;
	}

	try {
		if (spec.configFormat === 'json') {
			const parsed: unknown = JSON.parse(fs.readFileSync(configPath, 'utf8'));
			if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
				return undefined;
			}
			const servers = (parsed as Record<string, unknown>).mcpServers;
			if (typeof servers !== 'object' || servers === null || Array.isArray(servers)) {
				return undefined;
			}
			const server = (servers as Record<string, unknown>).obstudio;
			if (typeof server !== 'object' || server === null || Array.isArray(server)) {
				return undefined;
			}
			const mcpUrl = (server as Record<string, unknown>).url;
			if (typeof mcpUrl !== 'string') {
				return undefined;
			}
			return {
				fingerprintMaterial: JSON.stringify(sortJSONValue(server)),
				mcpUrl,
			};
		}

		const section = getCodexObstudioSection(fs.readFileSync(configPath, 'utf8'));
		if (section === undefined) {
			return undefined;
		}
		const mcpUrl = getCodexObstudioUrl(section);
		if (mcpUrl === undefined) {
			return undefined;
		}
		return { fingerprintMaterial: section, mcpUrl };
	} catch {
		return undefined;
	}
}

function getAgentIntegrationConfigState(
	spec: AgentIntegrationSpec,
	mcpUrl: string,
): AgentIntegrationConfigState {
	const configPath = spec.configPath(os.homedir());
	if (!fs.existsSync(configPath)) {
		return 'missing';
	}

	try {
		if (spec.configFormat === 'json') {
			const config = JSON.parse(fs.readFileSync(configPath, 'utf8')) as {
				mcpServers?: Record<string, {
					args?: unknown;
					command?: unknown;
					headers?: Record<string, unknown>;
					type?: string;
					url?: string;
				}>;
			};
			const server = config.mcpServers?.obstudio;
			if (server === undefined) {
				return 'missing';
			}
			const remoteTypeMatches = spec.jsonRemoteType === undefined
				? server.type === undefined
				: server.type === spec.jsonRemoteType;
			const hasIncompatibleRemoteFields = spec.jsonRemoteIncompatibleFields?.some(
				(field) => server[field] !== undefined,
			) ?? false;
			return remoteTypeMatches
				&& server.url === mcpUrl
				&& !hasIncompatibleRemoteFields
				&& hasNoAuthorizationHeader(server.headers)
				? 'matching'
				: 'different';
		}

		const content = fs.readFileSync(configPath, 'utf8');
		const section = getCodexObstudioSection(content);
		if (section === undefined) {
			return 'missing';
		}
		return getCodexObstudioUrl(section) === mcpUrl
			&& codexObstudioHasNoAuthorization(section)
			? 'matching'
			: 'different';
	} catch {
		return 'different';
	}
}

function getBundledAgentSkills(context: vscode.ExtensionContext): string[] | undefined {
	try {
		return readAgentSkillsManifest(context.asAbsolutePath(path.join('dist', 'skills-manifest.json')));
	} catch (error) {
		appendObserverOutputLine(`Could not check bundled agent skills: ${getErrorMessage(error)}`);
		return undefined;
	}
}

function getBundleVersion(context: vscode.ExtensionContext): string {
	const v: unknown = context.extension.packageJSON.version;
	return typeof v === 'string' && v.length > 0 ? v : '0.0.0';
}

function getStoredSkillsBundleVersion(context: vscode.ExtensionContext, target: AgentIntegrationTarget): string | undefined {
	return context.globalState.get<string>(`${agentSkillsBundleVersionPrefix}${target}`);
}

async function recordSkillsBundleVersion(context: vscode.ExtensionContext, target: AgentIntegrationTarget): Promise<void> {
	const version = getBundleVersion(context);
	await context.globalState.update(`${agentSkillsBundleVersionPrefix}${target}`, version);
}

function needsAgentIntegrationUpdate(
	spec: AgentIntegrationSpec,
	mcpUrl: string,
	context: vscode.ExtensionContext,
	bundledSkills: readonly string[] | undefined,
): boolean {
	if (getAgentIntegrationConfigState(spec, mcpUrl) !== 'matching') {
		return true;
	}
	const installedVersion = getStoredSkillsBundleVersion(context, spec.target);
	const bundleVersion = getBundleVersion(context);
	if (isNewerAgentSkillsBundle(installedVersion, bundleVersion)) {
		return false;
	}
	const skillsRoot = spec.skillsRoot(os.homedir());
	const noRepairableSkillsMissing = bundledSkills === undefined
		? undefined
		: missingAgentSkills(skillsRoot, bundledSkills).every((name) => hasPreservedAgentSkillPath(skillsRoot, name));
	return agentSkillsBundleNeedsUpdate(installedVersion, bundleVersion, noRepairableSkillsMissing);
}

function verifyAgentIntegrationInstallation(
	spec: AgentIntegrationSpec,
	mcpUrl: string,
	expectedConfig: AgentIntegrationManagedConfig,
): AgentIntegrationConfigFingerprint {
	if (getAgentIntegrationConfigState(spec, mcpUrl) !== 'matching') {
		throw new Error(`${spec.label} MCP configuration could not be verified after installation.`);
	}
	const managedConfig = readAgentIntegrationManagedConfig(spec);
	if (managedConfig === undefined) {
		throw new Error(`${spec.label} MCP configuration could not be fingerprinted after installation.`);
	}
	if (managedConfig.mcpUrl !== expectedConfig.mcpUrl
		|| managedConfig.fingerprintMaterial !== expectedConfig.fingerprintMaterial) {
		throw new Error(`${spec.label} MCP configuration changed before installation could be recorded.`);
	}
	return createAgentIntegrationConfigFingerprint(managedConfig);
}

async function recordAgentIntegrationInstallations(
	context: vscode.ExtensionContext,
	installations: ReadonlyMap<AgentIntegrationTarget, AgentIntegrationConfigFingerprint>,
): Promise<void> {
	// Queue all successful targets together because VS Code stores the whole Memento at once.
	await Promise.all([...installations].flatMap(([target, fingerprint]) => [
		context.globalState.update(agentIntegrationConfigFingerprintKey(target), fingerprint),
		context.globalState.update(integrationPromptDismissalKey(target), undefined),
		recordSkillsBundleVersion(context, target),
	]));
	for (const [target, fingerprint] of installations) {
		agentIntegrationConfigFingerprints.set(target, fingerprint);
	}
}

function configureDetectedAgentIntegrations(
	context: vscode.ExtensionContext,
	specs = getDetectedAgentIntegrations(),
	showSuccessMessage = true,
	forceAll = false,
	shouldContinue: () => boolean = () => true,
	shouldConfigure: (spec: AgentIntegrationSpec) => boolean = () => true,
): Promise<string[]> {
	return queueAgentIntegrationConfiguration(async () => {
		if (!shouldContinue()) {
			return [];
		}
		await ensureObserverRunning(context);
		if (observerEndpoints === undefined) {
			throw new Error('Splunk Observability Studio MCP URL is not available.');
		}

		const mcpUrl = observerEndpoints.mcpUrl;
		const bundledSkills = forceAll ? undefined : getBundledAgentSkills(context);
		const configured: string[] = [];
		const installations = new Map<AgentIntegrationTarget, AgentIntegrationConfigFingerprint>();
		for (const spec of specs) {
			if (!shouldContinue()) {
				break;
			}
			if (!shouldConfigure(spec)) {
				continue;
			}
			if (!forceAll && !needsAgentIntegrationUpdate(spec, mcpUrl, context, bundledSkills)) {
				continue;
			}

			try {
				const completed = await configureAgentMCPNow(
					context,
					spec.target,
					spec.label,
					false,
					(fingerprint) => { installations.set(spec.target, fingerprint); },
					() => shouldContinue() && observerEndpoints?.mcpUrl === mcpUrl,
					() => shouldConfigure(spec),
				);
				if (completed) {
					configured.push(spec.label);
				}
			} catch {
				continue;
			}
		}

		await recordAgentIntegrationInstallations(context, installations);
		if (showSuccessMessage && configured.length > 0) {
			const labelList = formatAgentLabelList(configured);
			const noun = configured.length === 1 ? 'integration' : 'integrations';
			void vscode.window.showInformationMessage(
				`${labelList} ${noun} enabled. Restart ${labelList} to apply the changes.`,
			);
		}
		return configured;
	});
}

function refreshOwnedAgentIntegrationConfig(
	context: vscode.ExtensionContext,
	specs: AgentIntegrationSpec[],
	mcpUrl: string,
	bundledSkills: readonly string[] | undefined,
): Promise<string[]> {
	const operationKey = crypto.createHash('sha256')
		.update(`${mcpUrl}\0${specs.map((spec) => spec.target).join(',')}`)
		.digest('hex');
	if (agentIntegrationRefreshOperation !== undefined) {
		if (agentIntegrationRefreshOperation.key === operationKey) {
			return agentIntegrationRefreshOperation.promise;
		}
	}

	const previousRefresh = agentIntegrationRefreshOperation?.promise;
	const runRefresh = async (): Promise<string[]> => {
		if (observerEndpoints?.mcpUrl !== mcpUrl) {
			return [];
		}
		const shouldRefresh = (spec: AgentIntegrationSpec): boolean => (
			needsAgentIntegrationUpdate(spec, mcpUrl, context, bundledSkills)
			&& shouldRefreshOwnedAgentIntegrationConfig(
				getStoredAgentIntegrationConfigFingerprint(context, spec.target),
				readAgentIntegrationManagedConfig(spec),
			)
		);
		const refreshable = specs.filter(shouldRefresh);
		if (refreshable.length === 0) {
			return [];
		}

		const refreshed = await configureDetectedAgentIntegrations(
			context,
			refreshable,
			false,
			true,
			() => observerEndpoints?.mcpUrl === mcpUrl,
			shouldRefresh,
		);
		if (refreshed.length > 0) {
			const labelList = formatAgentLabelList(refreshed);
			void vscode.window.showInformationMessage(
				`Splunk Observability Studio configuration for ${labelList} refreshed. Restart ${labelList} before starting a new task.`,
			);
		}
		return refreshed;
	};
	let refreshPromise: Promise<string[]>;
	refreshPromise = (previousRefresh === undefined
		? runRefresh()
		: previousRefresh.catch(() => []).then(runRefresh)
	).finally(() => {
		if (agentIntegrationRefreshOperation?.promise === refreshPromise) {
			agentIntegrationRefreshOperation = undefined;
		}
	});

	agentIntegrationRefreshOperation = { key: operationKey, promise: refreshPromise };
	return refreshPromise;
}

async function maybeOfferDetectedAgentIntegrations(context: vscode.ExtensionContext): Promise<void> {
	if (observerEndpoints === undefined) {
		return;
	}

	const offerGeneration = agentIntegrationPromptGeneration;
	const mcpUrl = observerEndpoints.mcpUrl;
	const detectedSpecs = getDetectedAgentIntegrations();
	const bundledSkills = detectedSpecs.length > 0 ? getBundledAgentSkills(context) : undefined;
	try {
		await refreshOwnedAgentIntegrationConfig(context, detectedSpecs, mcpUrl, bundledSkills);
	} catch (error) {
		appendObserverOutputLine(`Automatic agent configuration refresh failed: ${getErrorMessage(error)}`);
	}
	if (
		offerGeneration !== agentIntegrationPromptGeneration
		|| observerEndpoints?.mcpUrl !== mcpUrl
	) {
		return;
	}
	if (agentIntegrationPromptPromise !== undefined) {
		if (agentIntegrationPromptMcpUrl === mcpUrl) {
			return agentIntegrationPromptPromise;
		}
		agentIntegrationPromptGeneration += 1;
		agentIntegrationPromptPromise = undefined;
		agentIntegrationPromptMcpUrl = undefined;
	}

	const promptGeneration = agentIntegrationPromptGeneration + 1;
	agentIntegrationPromptGeneration = promptGeneration;
	const promptPromise = (async () => {
		const versionWrites: Promise<void>[] = [];
		for (const spec of detectedSpecs) {
			if (bundledSkills !== undefined
				&& getStoredSkillsBundleVersion(context, spec.target) === undefined
				&& getAgentIntegrationConfigState(spec, mcpUrl) === 'matching'
				&& missingAgentSkills(spec.skillsRoot(os.homedir()), bundledSkills).length === 0
				&& !shouldRefreshOwnedAgentIntegrationConfig(
					getStoredAgentIntegrationConfigFingerprint(context, spec.target),
					readAgentIntegrationManagedConfig(spec),
				)) {
				versionWrites.push(recordSkillsBundleVersion(context, spec.target));
			}
		}
		await Promise.all(versionWrites);
		if (promptGeneration !== agentIntegrationPromptGeneration || observerEndpoints?.mcpUrl !== mcpUrl) {
			return;
		}
		const canOfferInstall = (spec: AgentIntegrationSpec): boolean => (
			getAgentIntegrationConfigState(spec, mcpUrl) !== 'matching'
			|| !isNewerAgentSkillsBundle(getStoredSkillsBundleVersion(context, spec.target), getBundleVersion(context))
		);
		const shownSpecs = detectedSpecs.filter((spec) => {
			if (!canOfferInstall(spec)) {
				return false;
			}
			const dismissed = context.globalState.get<boolean>(integrationPromptDismissalKey(spec.target)) === true;
			if (!dismissed) {
				return true;
			}
			return getAgentIntegrationConfigState(spec, mcpUrl) !== 'missing';
		});
		if (shownSpecs.length === 0) {
			return;
		}
		const needsUpdate = shownSpecs.some((spec) => needsAgentIntegrationUpdate(spec, mcpUrl, context, bundledSkills));
		if (!needsUpdate) {
			return;
		}

		const labels = shownSpecs.map((spec) => spec.label);
		const labelList = formatAgentLabelList(labels);
		// Two variants only. Owned configs (incl. a stale :3000 we wrote before the
		// move to the fixed :17900) migrate silently via refreshOwnedAgentIntegration-
		// Config above, so this visible prompt only fires for 'missing' specs (never
		// configured) or UNOWNED 'different' specs (user hand-edited). ENABLE covers
		// the all-missing case; everything else — including a mix of missing and
		// unowned-different — folds into UPDATE. The install action is monolithic
		// (full MCP-config write + skills reinstall) and does not vary by the detected
		// delta, so the wording describes the ACTION, not what changed.
		const states = shownSpecs.map((spec) => getAgentIntegrationConfigState(spec, mcpUrl));
		const allMissing = states.every((state) => state === 'missing');
		const actionWord = allMissing ? 'Enable' : 'Update';
		let promptMessage: string;
		// `detail` only renders in MODAL dialogs; this prompt is a non-modal toast,
		// so a detail sentence would be invisible to users. The informative text is
		// folded into `promptMessage` as a second sentence instead.
		if (allMissing) {
			promptMessage = shownSpecs.length === 1
				? `Enable the ${labels[0]} integration for Splunk Observability Studio? Installs the obstudio MCP server and bundled skills.`
				: `Enable detected agent integrations for Splunk Observability Studio? Installs the obstudio MCP server and bundled skills for ${labelList}.`;
		} else {
			promptMessage = shownSpecs.length === 1
				? `Update the ${labels[0]} integration for Splunk Observability Studio? Updates its obstudio MCP server and bundled skills.`
				: `Update detected agent integrations for Splunk Observability Studio? Updates the obstudio MCP server and bundled skills for ${labelList}.`;
		}
		recentAgentIntegrationPrompts = [...recentAgentIntegrationPrompts.slice(-9), {
			message: promptMessage,
		}];
		const choice = await vscode.window.showInformationMessage(
			promptMessage,
			actionWord,
			'Not Now',
		);
		if (
			promptGeneration !== agentIntegrationPromptGeneration
			|| observerEndpoints?.mcpUrl !== mcpUrl
		) {
			return;
		}
		if (choice === actionWord) {
			let promptInstall: Promise<string[]>;
			promptInstall = configureDetectedAgentIntegrations(
				context,
				shownSpecs,
				true,
				true,
				() => promptGeneration === agentIntegrationPromptGeneration
					&& observerEndpoints?.mcpUrl === mcpUrl,
				canOfferInstall,
			).finally(() => {
				agentIntegrationPromptInstallOperations.delete(promptInstall);
			});
			agentIntegrationPromptInstallOperations.add(promptInstall);
			await promptInstall;
			return;
		}
		if (choice === 'Not Now') {
			for (const spec of shownSpecs) {
				await context.globalState.update(integrationPromptDismissalKey(spec.target), true);
			}
			logObserverLifecycle(`${labelList} integration prompt dismissed.`);
		}
	})().catch((error) => {
		appendObserverOutputLine(`Automatic agent integration check failed: ${getErrorMessage(error)}`);
	}).finally(() => {
		if (agentIntegrationPromptPromise === promptPromise) {
			agentIntegrationPromptPromise = undefined;
			agentIntegrationPromptMcpUrl = undefined;
		}
	});

	agentIntegrationPromptPromise = promptPromise;
	agentIntegrationPromptMcpUrl = mcpUrl;
	return promptPromise;
}

async function queueAgentIntegrationConfiguration<T>(configure: () => Promise<T>): Promise<T> {
	const operation = agentIntegrationConfigurationQueue.run(configure);
	agentIntegrationConfigurationOperations.add(operation);
	try {
		return await operation;
	} finally {
		agentIntegrationConfigurationOperations.delete(operation);
	}
}

async function configureAgentMCP(
	context: vscode.ExtensionContext,
	target: AgentIntegrationTarget,
	label: string,
): Promise<boolean> {
	return queueAgentIntegrationConfiguration(() => configureAgentMCPNow(
		context,
		target,
		label,
		true,
		(fingerprint) => recordAgentIntegrationInstallations(context, new Map([[target, fingerprint]])),
	));
}

async function configureAgentMCPNow(
	context: vscode.ExtensionContext,
	target: AgentIntegrationTarget,
	label: string,
	showSuccessMessage: boolean,
	recordInstallation: (fingerprint: AgentIntegrationConfigFingerprint) => void | Promise<void>,
	shouldContinue: () => boolean = () => true,
	shouldConfigure: () => boolean = () => true,
): Promise<boolean> {
	const outputChannel = observerOutputChannel;
	if (outputChannel === undefined) {
		throw new Error('Splunk Observability Studio output channel is not initialized.');
	}

	try {
		await ensureObserverRunning(context);
		if (!shouldContinue() || !shouldConfigure()) {
			return false;
		}
		if (observerEndpoints === undefined) {
			throw new Error('Splunk Observability Studio MCP URL is not available.');
		}

		const spec = agentIntegrationSpecs.find((candidate) => candidate.target === target);
		if (spec === undefined) {
			throw new Error(`Unsupported agent integration target: ${target}`);
		}
		const backend = resolveBackend(context.extensionPath);
		if (!shouldContinue() || !shouldConfigure()) {
			return false;
		}
		const mcpUrl = observerEndpoints.mcpUrl;
		outputChannel.appendLine(`Enabling ${label} integration for ${mcpUrl}`);
		const installOutput = await execFile(
			backend.command,
			['install', '--target', target, '--shared-url', mcpUrl],
			backend.cwd,
			backend.env,
		);
		if (installOutput.length > 0) {
			outputChannel.append(installOutput);
			if (!installOutput.endsWith('\n')) {
				outputChannel.appendLine('');
			}
		}
		if (!shouldContinue() || observerEndpoints?.mcpUrl !== mcpUrl) {
			throw new Error('Splunk Observability Studio MCP endpoint changed during integration setup; retry with the active local service.');
		}
		if (getAgentIntegrationConfigState(spec, mcpUrl) !== 'matching') {
			throw new Error(`${spec.label} MCP configuration could not be verified after installation.`);
		}
		const installedConfig = readAgentIntegrationManagedConfig(spec);
		if (installedConfig === undefined) {
			throw new Error(`${spec.label} MCP configuration could not be fingerprinted after installation.`);
		}
		// The installed bundle can be current even if a user-owned discovery path hides a skill.
		await recordInstallation(verifyAgentIntegrationInstallation(spec, mcpUrl, installedConfig));
		outputChannel.appendLine(`${label} integration enabled for ${mcpUrl}`);
		const bundledSkills = getBundledAgentSkills(context);
		const missingSkills = bundledSkills === undefined ? [] : missingAgentSkills(spec.skillsRoot(os.homedir()), bundledSkills);
		if (missingSkills.length > 0) {
			const message = `${label} is connected. Bundled skills unavailable: ${missingSkills.join(', ')}.`;
			outputChannel.appendLine(message);
			void vscode.window.showWarningMessage(message);
		} else if (showSuccessMessage) {
			void vscode.window.showInformationMessage(
				`${label} integration enabled. Restart ${label} to load the bundled skills.`,
			);
		}
		return true;
	} catch (error) {
		const message = `${label} integration failed: ${getErrorMessage(error)}`;
		outputChannel.appendLine(message);
		if (showSuccessMessage) {
			void vscode.window.showErrorMessage(message);
		}
		throw error;
	}
}

function execFile(
	command: string,
	args: string[],
	cwd: string,
	envOverrides: NodeJS.ProcessEnv = {},
): Promise<string> {
	return new Promise((resolve, reject) => {
		cp.execFile(command, args, {
			cwd,
			encoding: 'utf8',
			env: { ...process.env, ...envOverrides },
		}, (error, stdout) => {
			if (error) {
				reject(error);
				return;
			}
			resolve(stdout);
		});
	});
}

// ---------------------------------------------------------------------------
// Status bar
// ---------------------------------------------------------------------------

function updateStatusBar(state: 'starting' | 'running' | 'stopped' | 'error'): void {
	if (observerStatusBarItem === undefined) {
		return;
	}
	const update = getStatusBarUpdate(state);
	observerStatusBarItem.text = update.text;
	observerStatusBarItem.tooltip = update.tooltip;
	observerStatusBarItem.command = update.command;
}

function getStatusBarCommandId(item: vscode.StatusBarItem | undefined): string | undefined {
	const command = item?.command;
	if (typeof command === 'string') {
		return command;
	}
	return command?.command;
}
