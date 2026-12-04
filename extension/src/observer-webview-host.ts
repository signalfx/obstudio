import type { IncomingMessage } from 'node:http';
import {
	cloudBridgeActions,
	isSkillDocsId,
	isSupportedFreeAccountRegion,
	maxCloudAccessTokenBytes,
	maxCloudDestinationBytes,
	maxFreeAccountEmailLength,
	maxFreeAccountFirstNameLength,
	maxFreeAccountLastNameLength,
	type CloudBridgeAction,
	type SkillDocsId,
} from './cloud-bridge';
import { isLoopbackObserverHost } from './backend';

export type ObserverHostCloudPayload = {
	sessionOnly?: boolean;
	platform?: string;
	accessToken?: string;
	reuseSavedToken?: boolean;
	preserveEnabled?: boolean;
	adminToken?: string;
	clientId?: string;
	clientSecret?: string;
	destination?: string;
	email?: string;
	enabled?: boolean;
	expectedVersion?: string;
	firstName?: string;
	lastName?: string;
	orgId?: string;
	realm?: string;
	region?: string;
	skill?: SkillDocsId;
	termsAccepted?: boolean;
	workspace?: string;
};

export type ObserverHostRequest =
  | { kind: 'view-state'; key: 'organization-rules-draft'; state?: unknown }
  | { kind: 'save-file'; fileName: string; content: string }
	| {
		body?: string;
		kind: 'http';
		method: 'GET' | 'POST';
		path: string;
	}
	| {
		action: CloudBridgeAction;
		kind: 'cloud';
		payload?: ObserverHostCloudPayload;
	};

export function isLogsMutation(request: ObserverHostRequest): boolean {
	return request.kind === 'http' && request.method === 'POST'
		&& (request.path === '/api/splunk/logs' || request.path.startsWith('/api/splunk/logs/'));
}

export type ObserverHostRequestEnvelope = {
	request: ObserverHostRequest;
	requestId: string;
	type: 'obstudio.host.request';
};

export type ObserverHostCancelEnvelope = {
	requestId: string;
	type: 'obstudio.host.cancel';
};

export type ObserverHostResponseEnvelope = {
	code?: string;
	platform?: string;
	error?: string;
	ok: boolean;
	requestId: string;
	result?: unknown;
	retrySafe?: boolean;
	type: 'obstudio.host.response';
};

export type ObserverHostTelemetryEnvelope = {
	command: 'pause' | 'resume' | 'subscribe' | 'unsubscribe';
	type: 'obstudio.host.telemetry';
};

const maxHostRequestBodyBytes = 1 << 20;
export const maxRemoteObserverHostResponseBytes = 16 << 20;
export const maxLocalObserverHostResponseBytes = 64 << 20;
const maxHostRequestPathLength = 4096;
const requestIdPattern = /^[A-Za-z0-9_-]{8,128}$/;
const observerStateVersionPattern = /^[A-Za-z0-9_-]{43}$/;
const traceDetailPathPattern = /^\/api\/query\/traces\/[0-9a-fA-F]{32}$/;
const allowedGetPaths = new Set([
	'/api/artifacts',
	'/api/organization/rules/jobs',
	'/api/organization/rules/connections',
	'/api/organization/rules/connections/status',
	'/api/organization/rules/documents/connections',
	'/api/organization/rules',
	'/api/organization/rules/schema',
	'/api/organization/rules/conversion',
	'/api/audit/score',
	'/api/config',
	'/api/config/definitions',
	'/api/config/status',
	'/api/dashboards/preview',
	'/api/health',
	'/api/query/logs',
	'/api/query/logs/filter-values',
	'/api/query/metrics',
	'/api/query/metrics/filter-values',
	'/api/query/stats',
	'/api/query/stats/services',
	'/api/query/traces',
	'/api/query/traces/filter-values',
	'/api/query/validation/latest',
	'/api/query/validation/summary',
	'/api/splunk/export',
	'/api/splunk/logs',
	'/api/workspace',
	'/api/workspaces',
]);
const allowedPostPaths = new Set([
	'/api/config', '/api/splunk/logs', '/api/splunk/logs/enabled', '/api/splunk/logs/disconnect', '/api/splunk/logs/refresh',
	'/api/organization/rules/jobs',
	'/api/organization/rules/jobs/cancel',
	...['load', 'connect', 'signin', 'poll', 'cancel'].map(action => `/api/organization/rules/documents/${action}`),
	'/api/organization/rules/connections/save',
	'/api/organization/rules/connections/test',
	'/api/organization/rules/connections/remove',
	'/api/organization/rules/connections/disconnect',
	...['discover', 'start', 'poll', 'cancel'].map(action => `/api/organization/rules/connections/oauth/${action}`),
	'/api/validation/run',
	'/api/organization/rules/validate',
	'/api/organization/rules/save',
	'/api/organization/rules/convert',
	'/api/organization/rules/models',
	'/api/organization/rules/source',
]);

export function observerHostHTTPTimeoutMs(pathname: string): number {
	if (pathname === '/api/organization/rules/connections/oauth/discover') return 25_000;
	if (pathname === '/api/organization/rules/connections/oauth/start') return 40_000;
	if (pathname === '/api/organization/rules/connections/oauth/poll') return 60_000;
	if (pathname === '/api/organization/rules/models') return 30_000;
	return pathname === '/api/organization/rules/source' || pathname === '/api/organization/rules/resolve' ? 600_000 : pathname === '/api/organization/rules/convert' ? 500_000 : pathname === '/api/organization/rules/source' || pathname.startsWith('/api/organization/rules/connections/') || pathname.startsWith('/api/organization/rules/documents/') ? 60_000 : 15_000;
}

export function observerHostHTTPBodyLimit(pathname: string): number {
	return ['/api/organization/rules/convert', '/api/organization/rules/jobs'].includes(pathname.split('?')[0]) ? 2 << 20 : maxHostRequestBodyBytes;
}

export function observerHostResponseByteLimit(url: URL): number {
	return isLoopbackObserverHost(url.hostname)
		? maxLocalObserverHostResponseBytes
		: maxRemoteObserverHostResponseBytes;
}

export type ObserverHostHTTPResponse = {
	body: string;
	headers?: Record<string, string>;
	status: number;
	statusText: string;
};

export function collectObserverHostHTTPResponse(
	response: IncomingMessage,
	request: { destroy(error?: Error): void },
	responseByteLimit: number,
): Promise<ObserverHostHTTPResponse> {
	return new Promise((resolve, reject) => {
		const chunks: Buffer[] = [];
		let settled = false;
		let size = 0;
		const cleanup = () => {
			response.removeListener('data', onData);
			response.removeListener('end', onEnd);
			response.removeListener('aborted', onAborted);
			response.removeListener('close', onClose);
			// ClientRequest.destroy() can trigger a delayed response error after
			// another event settled this promise. Retain the one-shot listener so
			// that late stream failure cannot become an uncaught extension error.
		};
		const finish = (callback: () => void) => {
			if (settled) {
				return;
			}
			settled = true;
			cleanup();
			callback();
		};
		const fail = (error: Error) => finish(() => reject(error));
		const onData = (chunk: Buffer | string) => {
			const buffer = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
			size += buffer.length;
			if (size > responseByteLimit) {
				const error = new Error(
					`Splunk Observability Studio response exceeded ${responseByteLimit / (1 << 20)} MiB.`,
				);
				request.destroy(error);
				fail(error);
				return;
			}
			chunks.push(buffer);
		};
		const onEnd = () => {
			if (!response.complete) {
				fail(new Error('Splunk Observability Studio response ended before the message was complete.'));
				return;
			}
			const contentType = response.headers['content-type'];
			const responseHeaders = typeof contentType === 'string'
				? { 'content-type': contentType }
				: undefined;
			finish(() => resolve({
				body: Buffer.concat(chunks).toString('utf8'),
				headers: responseHeaders,
				status: response.statusCode ?? 0,
				statusText: response.statusMessage ?? '',
			}));
		};
		const onError = (error: Error) => fail(error);
		const onAborted = () => fail(new Error('Splunk Observability Studio response was aborted before completion.'));
		const onClose = () => fail(new Error('Splunk Observability Studio response closed before completion.'));

		response.on('data', onData);
		response.once('end', onEnd);
		response.once('error', onError);
		response.once('aborted', onAborted);
		response.once('close', onClose);
	});
}

export function isObserverHostRequestEnvelope(value: unknown): value is ObserverHostRequestEnvelope {
	if (typeof value !== 'object' || value === null) {
		return false;
	}
	const envelope = value as Record<string, unknown>;
	return envelope.type === 'obstudio.host.request'
		&& isHostRequestId(envelope.requestId)
		&& isObserverHostRequest(envelope.request);
}

export function isObserverHostCancelEnvelope(value: unknown): value is ObserverHostCancelEnvelope {
	if (typeof value !== 'object' || value === null) {
		return false;
	}
	const envelope = value as Record<string, unknown>;
	return envelope.type === 'obstudio.host.cancel' && isHostRequestId(envelope.requestId);
}

export function isObserverHostTelemetryEnvelope(value: unknown): value is ObserverHostTelemetryEnvelope {
	if (typeof value !== 'object' || value === null) {
		return false;
	}
	const envelope = value as Record<string, unknown>;
	return envelope.type === 'obstudio.host.telemetry'
		&& typeof envelope.command === 'string'
		&& ['pause', 'resume', 'subscribe', 'unsubscribe'].includes(envelope.command);
}

export function isAllowedObserverHostHTTPPath(method: 'GET' | 'POST', value: string): boolean {
	if (value.length === 0 || value.length > maxHostRequestPathLength || value.includes('#')) {
		return false;
	}
	let parsed: URL;
	try {
		parsed = new URL(value, 'http://observer.invalid');
	} catch {
		return false;
	}
	if (parsed.origin !== 'http://observer.invalid' || `${parsed.pathname}${parsed.search}` !== value) {
		return false;
	}
	if (method === 'GET') {
		return allowedGetPaths.has(parsed.pathname) || traceDetailPathPattern.test(parsed.pathname);
	}
	return allowedPostPaths.has(parsed.pathname);
}

function isObserverHostRequest(value: unknown): value is ObserverHostRequest {
	if (typeof value !== 'object' || value === null) {
		return false;
	}
	const request = value as Record<string, unknown>;
	if (request.kind === 'view-state') {
		if (request.key !== 'organization-rules-draft') { return false; }
		if (!Object.prototype.hasOwnProperty.call(request, 'state') || request.state === null) { return true; }
		if (typeof request.state !== 'object' || Array.isArray(request.state)) { return false; }
		try { return Buffer.byteLength(JSON.stringify(request.state), 'utf8') <= 3 * 1024 * 1024; } catch { return false; }
	}
	if (request.kind === 'save-file') {
		return typeof request.fileName === 'string'
			&& /^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$/.test(request.fileName)
			&& typeof request.content === 'string'
			&& Buffer.byteLength(request.content, 'utf8') <= maxHostRequestBodyBytes;
	}
	if (request.kind === 'http') {
		return (request.method === 'GET' || request.method === 'POST')
			&& typeof request.path === 'string'
			&& isAllowedObserverHostHTTPPath(request.method, request.path)
			&& (request.body === undefined
				|| (typeof request.body === 'string'
					&& Buffer.byteLength(request.body, 'utf8') <= observerHostHTTPBodyLimit(request.path)))
			&& (request.method === 'POST' || request.body === undefined);
	}
	if (request.kind !== 'cloud' || !isCloudAction(request.action)) {
		return false;
	}
	return isObserverHostCloudRequestPayload(request.action, request.payload);
}

export async function saveObserverHostFile<T>(
	request: Extract<ObserverHostRequest, { kind: 'save-file' }>,
	files: { choose(name: string): Promise<T | undefined>; write(destination: T, bytes: Uint8Array): Promise<void> },
	signal: AbortSignal,
): Promise<{ saved: boolean }> {
	if (signal.aborted) {
		return { saved: false };
	}
	const destination = await files.choose(request.fileName);
	if (destination === undefined || signal.aborted) {
		return { saved: false };
	}
	await files.write(destination, Buffer.from(request.content, 'utf8'));
	return { saved: true };
}

function isObserverHostCloudRequestPayload(action: CloudBridgeAction, value: unknown): boolean {
	switch (action) {
		case 'connect':
			return isObserverHostCloudPayload(value)
				&& hasOnlyCloudPayloadKeys(value, ['sessionOnly', 'accessToken', 'enabled', 'expectedVersion', 'realm', 'reuseSavedToken', 'preserveEnabled'])
				&& typeof value.accessToken === 'string'
				&& typeof value.realm === 'string';
		case 'resolve-realm':
			return isObserverHostCloudPayload(value)
				&& hasOnlyCloudPayloadKeys(value, ['destination'])
				&& typeof value.destination === 'string'
				&& value.destination.trim().length > 0
				&& Buffer.byteLength(value.destination, 'utf8') <= maxCloudDestinationBytes;
		case 'register-o11y-oauth':
			// expectedVersion is carried opportunistically by runAction's generic
			// versioning wrapper, same as setup-cimd/login-cimd/disconnect-cimd below --
			// registration itself does not use it.
			return isObserverHostCloudPayload(value)
				&& hasOnlyCloudPayloadKeys(value, ['adminToken', 'expectedVersion', 'realm'])
				&& typeof value.adminToken === 'string'
				&& value.adminToken.trim().length > 0
				&& typeof value.realm === 'string'
				&& value.realm.trim().length > 0;
		case 'login-o11y-oauth':
			// expectedVersion is carried opportunistically, same rationale as
			// register-o11y-oauth above.
			return isObserverHostCloudPayload(value)
				&& hasOnlyCloudPayloadKeys(value, ['clientId', 'clientSecret', 'expectedVersion', 'orgId', 'realm'])
				&& typeof value.clientId === 'string'
				&& value.clientId.trim().length > 0
				&& typeof value.clientSecret === 'string'
				&& value.clientSecret.trim().length > 0
				&& typeof value.orgId === 'string'
				&& value.orgId.trim().length > 0
				&& typeof value.realm === 'string'
				&& value.realm.trim().length > 0;
		case 'get-o11y-oauth-session':
		case 'disconnect-o11y-oauth':
			// Carries no payload, same as disconnect-cimd below.
			return value === undefined
				|| (isObserverHostCloudPayload(value)
					&& hasOnlyCloudPayloadKeys(value, ['expectedVersion']));
		case 'create-free-account':
			return isObserverHostCloudPayload(value)
				&& hasOnlyCloudPayloadKeys(value, [
					'email',
					'firstName',
					'lastName',
					'region',
					'termsAccepted',
				])
				&& typeof value.firstName === 'string'
				&& value.firstName.length > 0
				&& value.firstName.length <= maxFreeAccountFirstNameLength
				&& typeof value.lastName === 'string'
				&& value.lastName.length > 0
				&& value.lastName.length <= maxFreeAccountLastNameLength
				&& typeof value.email === 'string'
				&& value.email.length > 0
				&& value.email.length <= maxFreeAccountEmailLength
				&& typeof value.region === 'string'
				&& isSupportedFreeAccountRegion(value.region)
				&& value.termsAccepted === true;
		case 'set-enabled':
			return isObserverHostCloudPayload(value)
				&& hasOnlyCloudPayloadKeys(value, ['enabled', 'expectedVersion'])
				&& typeof value.enabled === 'boolean';
		case 'open-skill-docs':
			return isObserverHostCloudPayload(value)
				&& hasOnlyCloudPayloadKeys(value, ['skill'])
				&& isSkillDocsId(value.skill);
		case 'forget':
			return value === undefined || (isObserverHostCloudPayload(value) && hasOnlyCloudPayloadKeys(value, ['expectedVersion', 'sessionOnly']));
		case 'refresh':
			return value === undefined
				|| (isObserverHostCloudPayload(value)
					&& hasOnlyCloudPayloadKeys(value, ['expectedVersion']));
		case 'disconnect-cimd':
		case 'login-cimd':
		case 'setup-cimd':
			// These carry no CIMD-specific payload. A known Splunk Observability Studio state version is
			// included when available, but initialization failures must not block a
			// deliberate retry.
			return value === undefined
				|| (isObserverHostCloudPayload(value)
					&& hasOnlyCloudPayloadKeys(value, ['expectedVersion']));
		case 'open-credential-storage-help':
			return value === undefined || (isObserverHostCloudPayload(value) && hasOnlyCloudPayloadKeys(value, ['platform'])
				&& (value.platform === undefined || ['darwin', 'linux', 'windows'].includes(value.platform)));
		case 'open-audit-report':
			// The repo switcher may name which registered repo's report to open.
			return value === undefined
				|| (isObserverHostCloudPayload(value)
					&& hasOnlyCloudPayloadKeys(value, ['workspace'])
					&& isWorkspaceName(value.workspace));
		case 'detect-free-account-region':
		case 'initialize':
		case 'open-free-edition':
		case 'open-free-edition-terms':
		case 'open-ingest-token-help':
		case 'open-hec-endpoint-help':
		case 'open-hec-token-help':
		case 'open-splunk-platform-trial':
		case 'open-observability-cloud':
		case 'open-observability-metrics':
		case 'open-observability-traces':
		case 'open-splunk-search':
		case 'open-realm-help':
		case 'open-observability-cloud-demo':
		case 'open-observability-data-course':
		case 'open-observability-docs':
			return value === undefined;
	}
}

function isObserverHostCloudPayload(value: unknown): value is ObserverHostCloudPayload {
	if (typeof value !== 'object' || value === null) {
		return false;
	}
	const payload = value as Record<string, unknown>;
	return Object.keys(payload).every((key) => [
		'sessionOnly',
		'platform',
		'accessToken',
		'reuseSavedToken',
		'preserveEnabled',
		'adminToken',
		'clientId',
		'clientSecret',
		'destination',
		'email',
		'enabled',
		'expectedVersion',
		'firstName',
		'lastName',
		'orgId',
		'realm',
		'region',
		'skill',
		'termsAccepted',
		'workspace',
	].includes(key))
		&& (payload.accessToken === undefined
			|| (typeof payload.accessToken === 'string'
				&& Buffer.byteLength(payload.accessToken, 'utf8') <= maxCloudAccessTokenBytes))
		&& (payload.adminToken === undefined
			|| (typeof payload.adminToken === 'string'
				&& Buffer.byteLength(payload.adminToken, 'utf8') <= maxCloudAccessTokenBytes))
		&& (payload.clientId === undefined
			|| (typeof payload.clientId === 'string'
				&& Buffer.byteLength(payload.clientId, 'utf8') <= maxCloudAccessTokenBytes))
		&& (payload.clientSecret === undefined
			|| (typeof payload.clientSecret === 'string'
				&& Buffer.byteLength(payload.clientSecret, 'utf8') <= maxCloudAccessTokenBytes))
		&& (payload.orgId === undefined
			|| (typeof payload.orgId === 'string' && payload.orgId.length <= 64))
		&& (payload.destination === undefined
			|| (typeof payload.destination === 'string'
				&& Buffer.byteLength(payload.destination, 'utf8') <= maxCloudDestinationBytes))
		&& (payload.email === undefined || typeof payload.email === 'string')
		&& (payload.platform === undefined || typeof payload.platform === 'string')
		&& (payload.sessionOnly === undefined || typeof payload.sessionOnly === 'boolean')
		&& (payload.enabled === undefined || typeof payload.enabled === 'boolean')
		&& (payload.reuseSavedToken === undefined || typeof payload.reuseSavedToken === 'boolean')
		&& (payload.preserveEnabled === undefined || typeof payload.preserveEnabled === 'boolean')
		&& (payload.expectedVersion === undefined
			|| (typeof payload.expectedVersion === 'string'
				&& observerStateVersionPattern.test(payload.expectedVersion)))
		&& (payload.firstName === undefined || typeof payload.firstName === 'string')
		&& (payload.lastName === undefined || typeof payload.lastName === 'string')
		&& (payload.realm === undefined
			|| (typeof payload.realm === 'string' && payload.realm.length <= 32))
		&& (payload.region === undefined || typeof payload.region === 'string')
		&& (payload.skill === undefined || isSkillDocsId(payload.skill))
		&& (payload.termsAccepted === undefined || typeof payload.termsAccepted === 'boolean')
		&& (payload.workspace === undefined || isWorkspaceName(payload.workspace));
}

const maxWorkspaceNameBytes = 256;

/**
 * A registered repo name as GET /api/workspaces reports it: a single folder
 * name, so it can only ever address one segment of the scoped report route.
 */
export function isWorkspaceName(value: unknown): value is string {
	return typeof value === 'string'
		&& value.trim() !== ''
		&& Buffer.byteLength(value, 'utf8') <= maxWorkspaceNameBytes
		&& value !== '.'
		&& value !== '..'
		&& !/[/\\\u0000-\u001f\u007f]/.test(value);
}

function hasOnlyCloudPayloadKeys(
	value: ObserverHostCloudPayload,
	allowed: readonly string[],
): boolean {
	return Object.keys(value).every((key) => allowed.includes(key));
}

function isCloudAction(value: unknown): value is CloudBridgeAction {
	return typeof value === 'string' && (cloudBridgeActions as readonly string[]).includes(value);
}

function isHostRequestId(value: unknown): value is string {
	return typeof value === 'string' && requestIdPattern.test(value);
}
