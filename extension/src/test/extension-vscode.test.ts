import { logsMutationTimeoutMs } from '../../../shared/connection-limits.cjs';
import * as assert from 'node:assert/strict';
import * as cp from 'node:child_process';
import * as crypto from 'node:crypto';
import * as fs from 'node:fs';
import * as http from 'node:http';
import * as net from 'node:net';
import * as os from 'node:os';
import * as path from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import { suite, test } from 'mocha';
import * as vscode from 'vscode';
import {
	caseInsensitiveHeaderValue,
	getCodexObstudioAuthorization,
	getCodexObstudioSection,
} from '../agent-integration-config';

type RuntimeState = {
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

type SharedObserverHandle = {
	baseUrl: string;
	dispose: () => Promise<void>;
	statePath?: string;
};

type SharedObserverPorts = {
	grpc?: number;
	http?: number;
	ui?: number;
};

type ResolvedSharedObserverPorts = {
	grpc: number;
	http: number;
	ui: number;
};

type FileSnapshot = {
	content?: string;
	existed: boolean;
	filePath: string;
};

const sharedObserverStartupRetries = 5;

function setTestEnvironmentVariable(name: string, value: string): () => void {
	const original = process.env[name];
	process.env[name] = value;
	return () => {
		if (original === undefined) {
			delete process.env[name];
			return;
		}
		process.env[name] = original;
	};
}

async function waitFor<T>(load: () => Promise<T>, ready: (value: T) => boolean, timeoutMs: number): Promise<T> {
	const deadline = Date.now() + timeoutMs;
	let last: T | undefined;
	let lastError: unknown;
	while (Date.now() < deadline) {
		try {
			last = await load();
			if (ready(last)) {
				return last;
			}
			lastError = undefined;
		} catch (error) {
			lastError = error;
		}
		await new Promise((resolve) => setTimeout(resolve, 200));
	}
	if (lastError instanceof Error) {
		throw lastError;
	}
	let lastDescription: string;
	try {
		lastDescription = JSON.stringify(last);
	} catch {
		lastDescription = String(last);
	}
	throw new Error(`Timed out waiting for condition; last value: ${lastDescription}`);
}

async function getExtension() {
	const extension = vscode.extensions.all.find((item) => item.packageJSON.name === 'observability-studio');
	assert.ok(extension, 'observability-studio extension should be installed in the test host');
	if (!extension.isActive) {
		await extension.activate();
	}
	return extension;
}

async function setCloudTestURL(config: vscode.WorkspaceConfiguration, value: string | undefined): Promise<void> {
	const expected = value ?? config.inspect<string>('sharedObserverUrl')?.defaultValue;
	let listener: vscode.Disposable | undefined;
	let timer: ReturnType<typeof setTimeout> | undefined;
	const current = vscode.workspace.getConfiguration('observability-studio').get<string>('sharedObserverUrl');
	const changed = current === expected ? undefined : new Promise<void>((resolve) => {
		listener = vscode.workspace.onDidChangeConfiguration(event => {
			if (event.affectsConfiguration('observability-studio.sharedObserverUrl') && vscode.workspace.getConfiguration('observability-studio').get<string>('sharedObserverUrl') === expected) { resolve(); }
		});
	});
	try {
		await config.update('sharedObserverUrl', value, vscode.ConfigurationTarget.Global);
		if (changed) {
			await Promise.race([changed, new Promise<void>((_, reject) => {
				timer = setTimeout(() => reject(new Error('Cloud test configuration event was not delivered')), 5000);
			})]);
		}
		await vscode.commands.executeCommand('observability-studio.stopObserver');
	} finally {
		listener?.dispose();
		clearTimeout(timer);
	}
}

async function getAvailablePort(): Promise<number> {
	return new Promise((resolve, reject) => {
		const server = net.createServer();
		server.once('error', reject);
		server.listen(0, '127.0.0.1', () => {
			const address = server.address();
			if (address === null || typeof address === 'string') {
				server.close(() => reject(new Error('Unable to allocate a test port.')));
				return;
			}
			server.close((error) => {
				if (error) {
					reject(error);
					return;
				}
				resolve(address.port);
			});
		});
	});
}

async function resolveSharedObserverPorts(ports: SharedObserverPorts): Promise<ResolvedSharedObserverPorts> {
	const used = new Set<number>();
	const resolvePort = async (name: keyof SharedObserverPorts): Promise<number> => {
		const configured = ports[name];
		if (configured !== undefined) {
			if (used.has(configured)) {
				throw new Error(`Shared Splunk Observability Studio test port ${configured} is configured more than once.`);
			}
			used.add(configured);
			return configured;
		}
		for (let attempt = 0; attempt < 20; attempt += 1) {
			const candidate = await getAvailablePort();
			if (!used.has(candidate)) {
				used.add(candidate);
				return candidate;
			}
		}
		throw new Error(`Unable to allocate a distinct ${name} test port.`);
	};
	return {
		ui: await resolvePort('ui'),
		grpc: await resolvePort('grpc'),
		http: await resolvePort('http'),
	};
}

function isRetryableSharedObserverStartupFailure(stderr: string): boolean {
	return /\bEADDRINUSE\b/i.test(stderr) || /\baddress already in use\b/i.test(stderr);
}

async function terminateChild(child: cp.ChildProcess): Promise<void> {
	const exited = () => child.exitCode !== null || child.signalCode !== null;
	if (exited()) {
		return;
	}
	child.kill();
	try {
		await waitFor(async () => exited(), (value) => value, 2_000);
	} catch {
		child.kill('SIGKILL');
		await waitFor(async () => exited(), (value) => value, 5_000);
	}
}

async function waitForHttpOrExit(url: string, child: cp.ChildProcess, timeoutMs: number): Promise<void> {
	const deadline = Date.now() + timeoutMs;
	let lastError: unknown;

	while (Date.now() < deadline) {
		// child.killed only records that kill() successfully sent a signal; it is
		// true while a shutdown-gated fixture is deliberately still alive.
		if (child.exitCode !== null || child.signalCode !== null) {
			throw new Error(`Splunk Observability Studio exited before becoming ready at ${url}.`);
		}

		try {
			await new Promise<void>((resolve, reject) => {
				http.get(url, (response) => {
					response.resume();
					resolve();
				}).on('error', reject);
			});
			return;
		} catch (error) {
			lastError = error;
			await new Promise((resolve) => setTimeout(resolve, 200));
		}
	}

	if (child.exitCode !== null || child.killed) {
		throw new Error(`Splunk Observability Studio exited before becoming ready at ${url}.`);
	}
	if (lastError instanceof Error) {
		throw lastError;
	}
	throw new Error(`Timed out waiting for ${url}`);
}

async function startSharedObserver(
	binaryPath: string,
	envOverrides: Record<string, string> = {},
	ports: SharedObserverPorts = {},
): Promise<SharedObserverHandle> {
	let lastFailure: Error | undefined;
	const stateDirectory = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-shared-state-'));
	const statePath = path.join(stateDirectory, 'shared-observer.json');

	for (let attempt = 1; attempt <= sharedObserverStartupRetries; attempt += 1) {
		const resolvedPorts = await resolveSharedObserverPorts(ports);
		const port = resolvedPorts.ui;
		const grpcPort = resolvedPorts.grpc;
		const httpPort = resolvedPorts.http;
		const baseUrl = `http://127.0.0.1:${port}`;
		const child = cp.spawn(binaryPath, [], {
			env: {
				...process.env,
				...envOverrides,
				HOST: '127.0.0.1',
				OBSTUDIO_SHARED_OBSERVER_STATE_PATH: statePath,
				OBSTUDIO_PORT: String(port),
				OTLP_GRPC_PORT: String(grpcPort),
				OTLP_HTTP_PORT: String(httpPort),
			},
			stdio: 'pipe',
		});
		let stderr = '';
		child.stderr?.on('data', (chunk: Buffer | string) => {
			stderr += chunk.toString();
		});

		try {
			await waitForHttpOrExit(baseUrl, child, 10_000);
			return {
				baseUrl,
				dispose: async () => {
					await terminateChild(child);
					cleanupTempDir(stateDirectory);
				},
				statePath,
			};
		} catch (error) {
			await terminateChild(child);
			lastFailure = new Error(
				`shared observer failed to start: ${error instanceof Error ? error.message : String(error)}\n${stderr}`,
			);
			if (attempt < sharedObserverStartupRetries && isRetryableSharedObserverStartupFailure(stderr)) {
				continue;
			}
			cleanupTempDir(stateDirectory);
			throw lastFailure;
		}
	}

	cleanupTempDir(stateDirectory);
	throw lastFailure ?? new Error('shared observer failed to start');
}

async function startSlowSharedObserver(delayMs: number, version: string): Promise<SharedObserverHandle> {
	const port = await getAvailablePort();
	const baseUrl = `http://127.0.0.1:${port}`;
	let healthRequestCount = 0;
	const server = http.createServer(async (request, response) => {
		if (request.url === '/api/health') {
			healthRequestCount += 1;
			if (healthRequestCount === 1) {
				await new Promise((resolve) => setTimeout(resolve, delayMs));
			}
			response.setHeader('Content-Type', 'application/json');
			response.end(JSON.stringify({
				apiVersion: 'v1',
				kind: 'obstudio',
				version,
			}));
			return;
		}

		response.setHeader('Content-Type', 'text/html; charset=utf-8');
		response.end('<!doctype html><title>Splunk Observability Studio</title>');
	});

	await new Promise<void>((resolve, reject) => {
		server.once('error', reject);
		server.listen(port, '127.0.0.1', () => resolve());
	});

	return {
		baseUrl,
		dispose: async () => {
			await new Promise<void>((resolve, reject) => {
				server.close((error) => {
					if (error) {
						reject(error);
						return;
					}
					resolve();
				});
			});
		},
	};
}

async function startDiscoverableSharedObserver(
	firstHealthDelayMs: number,
	cloudAuthorizations?: string[],
	version?: string,
): Promise<SharedObserverHandle> {
	const port = await getAvailablePort();
	const baseUrl = 'http://127.0.0.1:' + port;
	const mcpUrl = baseUrl + '/mcp';
	let healthRequestCount = 0;
	const cloudStatus = {
		connected: false,
		enabled: false,
		metrics: { configured: false },
		traces: { configured: false },
		version: 'V'.repeat(43),
	};
	const server = http.createServer(async (request, response) => {
		const requestUrl = new URL(request.url ?? '/', baseUrl);
		if (requestUrl.pathname === '/api/health') {
			healthRequestCount += 1;
			if (healthRequestCount === 1) {
				await new Promise((resolve) => setTimeout(resolve, firstHealthDelayMs));
			}
			response.setHeader('Content-Type', 'application/json');
			response.end(JSON.stringify({
				apiVersion: 'v1',
				endpoints: {
					mcp: mcpUrl,
					otlpGrpc: '127.0.0.1:4317',
					otlpHttp: 'http://127.0.0.1:4318',
				},
				kind: 'obstudio',
				...(version === undefined ? {} : { version }),
			}));
			return;
		}
		if (requestUrl.pathname === '/api/splunk/export' && request.method === 'GET') {
			response.setHeader('Content-Type', 'application/json');
			response.end(JSON.stringify(cloudStatus));
			return;
		}
		if (requestUrl.pathname === '/api/splunk/export/refresh' && request.method === 'POST') {
			response.setHeader('Content-Type', 'application/json');
			response.end(JSON.stringify(cloudStatus));
			return;
		}
		if (requestUrl.pathname === '/api/splunk/export/realm' && cloudAuthorizations !== undefined) {
			cloudAuthorizations.push(request.headers.authorization ?? '');
			if (request.method !== 'POST' || request.headers.authorization !== undefined) {
				response.writeHead(400, { 'Content-Type': 'application/json' });
				response.end(JSON.stringify({ error: 'unexpected authorization' }));
				return;
			}
			response.setHeader('Content-Type', 'application/json');
			response.end(JSON.stringify({ realm: 'us1' }));
			return;
		}
		if (requestUrl.pathname === '/api/splunk/free-account' && cloudAuthorizations !== undefined) {
			cloudAuthorizations.push(request.headers.authorization ?? '');
			if (request.method !== 'POST' || request.headers.authorization !== undefined) {
				response.writeHead(400, { 'Content-Type': 'application/json' });
				response.end(JSON.stringify({ error: 'unexpected authorization' }));
				return;
			}
			response.setHeader('Content-Type', 'application/json');
			response.end(JSON.stringify({
				intakeAcknowledged: true,
				realm: 'us1',
				region: 'us',
			}));
			return;
		}

		response.setHeader('Content-Type', 'text/html; charset=utf-8');
		response.end('<!doctype html><title>Splunk Observability Studio</title>');
	});

	await new Promise<void>((resolve, reject) => {
		server.once('error', reject);
		server.listen(port, '127.0.0.1', () => resolve());
	});

	return {
		baseUrl,
		dispose: async () => {
			await new Promise<void>((resolve, reject) => {
				server.close((error) => {
					if (error) {
						reject(error);
						return;
					}
					resolve();
				});
			});
		},
	};
}

function writeObserverProcessFixture(
	binaryPath: string,
	version: string,
	options: { legacyBearerAuth: boolean; cloudStateFile?: string; cloudStorageTest?: { state: string; requests: string; failure: string } },
): void {
	const source = `#!/usr/bin/env node
const http = require('node:http');
const net = require('node:net');
const fs = require('node:fs');
const crypto = require('node:crypto');

const host = process.env.HOST || '127.0.0.1';
const port = Number(process.env.OBSTUDIO_PORT || process.env.PORT);
const otlpHttpPort = Number(process.env.OTLP_HTTP_PORT || '4318');
const otlpGrpcPort = Number(process.env.OTLP_GRPC_PORT || '4317');
const baseUrl = 'http://' + host + ':' + port;
const mcpUrl = baseUrl + '/mcp';
const controlToken = process.env.OBSTUDIO_CONTROL_TOKEN || '';
let status = {
  storageManaged: false,
  connected: false,
  enabled: false,
  metrics: { configured: false },
  traces: { configured: false },
  version: 'VVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVV',
};
const cloudStateFile = ${JSON.stringify(options.cloudStateFile ?? '')};

const migration = ${JSON.stringify(options.cloudStorageTest)};
if (migration && fs.existsSync(migration.state)) Object.assign(status, JSON.parse(fs.readFileSync(migration.state, 'utf8')));

function sendJson(response, statusCode, value) {
  response.writeHead(statusCode, { 'Content-Type': 'application/json' });
  response.end(JSON.stringify(value));
}

const server = http.createServer((request, response) => {
  const requestUrl = new URL(request.url || '/', baseUrl);
  if (cloudStateFile && fs.existsSync(cloudStateFile)) {
    status = JSON.parse(fs.readFileSync(cloudStateFile, 'utf8'));
  }
  if (requestUrl.pathname === '/api/health') {
    const health = {
      apiVersion: 'v1',
      endpoints: {
        mcp: mcpUrl,
        otlpGrpc: '127.0.0.1:' + otlpGrpcPort,
        otlpHttp: 'http://127.0.0.1:' + otlpHttpPort,
      },
      kind: 'obstudio',
      mode: process.env.OBSTUDIO_MODE || 'standalone',
      owner: process.env.OBSTUDIO_OWNER || 'cli',
      version: ${JSON.stringify(version)},
    };
    sendJson(response, 200, health);
    return;
  }

  const authorized = request.headers.authorization === 'Bearer ' + controlToken;
  if (requestUrl.pathname === '/api/splunk/export' && request.method === 'GET') {
    if (migration && fs.existsSync(migration.failure) && fs.readFileSync(migration.failure, 'utf8') === 'forget-unknown') {
      request.socket.destroy(); return;
    }
    sendJson(response, 200, status);
    return;
  }
  if (${JSON.stringify(options.legacyBearerAuth)} && !authorized) {
    sendJson(response, 401, { error: 'unauthorized' });
    return;
  }
  if (!${JSON.stringify(options.legacyBearerAuth)} && request.headers.authorization !== undefined) {
    sendJson(response, 400, { error: 'unexpected authorization' });
    return;
  }
  if (migration && request.method === 'POST' && (requestUrl.pathname === '/api/splunk/export' || requestUrl.pathname === '/api/splunk/export/forget')) {
    let body = '';
    request.on('data', chunk => { body += chunk; });
    request.on('end', () => {
      fs.appendFileSync(migration.requests, JSON.stringify({ path: requestUrl.pathname, body: JSON.parse(body) }) + '\\n');
      const failure = fs.existsSync(migration.failure) ? fs.readFileSync(migration.failure, 'utf8') : '';
      if (failure && failure !== 'forget-unknown' && failure !== 'save-reply-lost') {
        sendJson(response, Number(failure), { error: 'secure storage unavailable' });
        return;
      }
      const configured = requestUrl.pathname === '/api/splunk/export';
      const value = JSON.parse(body);
      Object.assign(status, { connected: configured, realm: configured ? value.realm : undefined, enabled: configured && value.enabled === true, storageManaged: true,
        metrics: { configured }, traces: { configured } });
      status.version = crypto.randomBytes(32).toString('base64url');
      fs.writeFileSync(migration.state, JSON.stringify(status));
      if (failure === 'save-reply-lost') { fs.unlinkSync(migration.failure); request.socket.destroy(); return; }
      if (failure === 'forget-unknown') { request.socket.destroy(); return; }
      sendJson(response, 200, status);
    });
    return;
  }
  if (requestUrl.pathname === '/api/splunk/export/refresh') {
    sendJson(response, 200, status);
    return;
  }
  if (cloudStateFile && requestUrl.pathname === '/api/splunk/export' && request.method === 'POST') {
    let body = '';
    request.on('data', (chunk) => { body += chunk; });
    request.on('end', () => {
      const connection = JSON.parse(body);
      if ((!connection.accessToken && connection.reuseSavedToken !== true) || connection.accessToken === 'rejected-cloud-token') {
        sendJson(response, 401, { error: 'access token rejected' });
        return;
      }
      status = {
        ...status, connected: true, storageManaged: true, realm: connection.realm,
        enabled: connection.preserveEnabled ? status.enabled : connection.enabled === true,
        metrics: { configured: true, enabled: connection.preserveEnabled ? status.enabled : true },
        traces: { configured: true, enabled: connection.preserveEnabled ? status.enabled : true },
      };
      fs.writeFileSync(cloudStateFile, JSON.stringify(status));
      sendJson(response, 200, status);
    });
    return;
  }
  if (cloudStateFile && requestUrl.pathname === '/api/splunk/export/enabled') {
    let body = '';
    request.on('data', (chunk) => { body += chunk; });
    request.on('end', () => {
      const { enabled } = JSON.parse(body);
      status = { ...status, enabled, metrics: { ...status.metrics, enabled }, traces: { ...status.traces, enabled } };
      fs.writeFileSync(cloudStateFile, JSON.stringify(status));
      sendJson(response, 200, status);
    });
    return;
  }
  if (cloudStateFile && requestUrl.pathname === '/api/splunk/export/forget') {
    status = { ...status, connected: false, enabled: false, realm: '', metrics: { configured: false }, traces: { configured: false } };
    fs.writeFileSync(cloudStateFile, JSON.stringify(status));
    sendJson(response, 200, status);
    return;
  }
  if (requestUrl.pathname === '/api/splunk/free-account') {
    sendJson(response, 200, { intakeAcknowledged: true, realm: 'us1', region: 'us' });
    return;
  }
  sendJson(response, 404, { error: 'not found' });
});

const otlpHttpServer = http.createServer((_request, response) => {
  response.writeHead(204);
  response.end();
});
const otlpGrpcServer = net.createServer((socket) => socket.end());
let readyReceivers = 0;
function receiverReady() {
  readyReceivers += 1;
  if (readyReceivers === 2) {
    server.listen(port, host);
  }
}
otlpHttpServer.listen(otlpHttpPort, host, receiverReady);
otlpGrpcServer.listen(otlpGrpcPort, host, receiverReady);

let stopping = false;
for (const signal of ['SIGINT', 'SIGTERM']) {
  process.on(signal, () => {
    if (stopping) return;
    stopping = true;
    let openServers = 3;
    const closed = () => {
      openServers -= 1;
      if (openServers === 0) process.exit(0);
    };
    server.close(closed);
    otlpHttpServer.close(closed);
    otlpGrpcServer.close(closed);
  });
}
`;
	fs.mkdirSync(path.dirname(binaryPath), { recursive: true });
	fs.writeFileSync(binaryPath, source, { mode: 0o755 });
	fs.chmodSync(binaryPath, 0o755);
}

function writeNativeLegacyObserverProcessFixture(
	binaryPath: string,
	version: string,
	options: {
		currentBackend?: boolean;
		healthFailureGatePath?: string;
		postOtlpShutdownGatePath?: string;
		shutdownDelayMs?: number;
		shutdownStartGatePath?: string;
		vacateWhenFileExists?: string;
	} = {},
): void {
	const sourcePath = `${binaryPath}.go`;
	const source = `package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func sendJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func main() {
	host := env("HOST", "127.0.0.1")
	port := env("OBSTUDIO_PORT", env("PORT", "3000"))
	otlpHTTPPort := env("OTLP_HTTP_PORT", "4318")
	otlpGRPCPort := env("OTLP_GRPC_PORT", "4317")
	controlToken := os.Getenv("OBSTUDIO_CONTROL_TOKEN")
	currentBackend := ${options.currentBackend === true}
	baseURL := "http://" + host + ":" + port
	freeAccountStatus := http.StatusMethodNotAllowed
	freeAccountError := "method not allowed"
	if ${JSON.stringify(version)} == "0.0.20" {
		freeAccountStatus = http.StatusUnauthorized
		freeAccountError = "unauthorized"
	}
	status := map[string]any{
		"connected": false,
		"enabled": false,
		"metrics": map[string]any{"configured": false},
		"traces": map[string]any{"configured": false},
		"version": "VVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVVV",
	}
	var observerListener net.Listener
	var otlpHTTPListener net.Listener
	var otlpGRPCListener net.Listener
	vacatePath := ${JSON.stringify(options.vacateWhenFileExists ?? '')}
	healthFailureGatePath := ${JSON.stringify(options.healthFailureGatePath ?? '')}
	shutdownStartGatePath := ${JSON.stringify(options.shutdownStartGatePath ?? '')}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(response http.ResponseWriter, request *http.Request) {
		switch {
		case request.URL.Path == "/api/health":
			if healthFailureGatePath != "" {
				if _, statErr := os.Stat(healthFailureGatePath); statErr == nil {
					sendJSON(response, http.StatusServiceUnavailable, map[string]string{"error": "temporarily unavailable"})
					return
				}
			}
			if vacatePath != "" {
				if _, statErr := os.Stat(vacatePath); statErr == nil {
					_ = observerListener.Close()
					_ = otlpHTTPListener.Close()
					_ = otlpGRPCListener.Close()
					vacatePath = ""
				}
			}
			sendJSON(response, http.StatusOK, map[string]any{
				"apiVersion": "v1",
				"endpoints": map[string]string{
					"mcp": baseURL + "/mcp",
					"otlpGrpc": host + ":" + otlpGRPCPort,
					"otlpHttp": "http://" + host + ":" + otlpHTTPPort,
				},
				"kind": "obstudio",
				"testFixture": ${JSON.stringify(options.currentBackend ? "current-native-observer-process" : "legacy-native-observer-process")},
				"mode": env("OBSTUDIO_MODE", "standalone"),
				"owner": env("OBSTUDIO_OWNER", "cli"),
				"version": ${JSON.stringify(version)},
			})
		case request.URL.Path == "/api/splunk/export" && request.Method == http.MethodGet:
			sendJSON(response, http.StatusOK, status)
		case currentBackend && request.Header.Get("Authorization") != "":
			sendJSON(response, http.StatusBadRequest, map[string]string{"error": "unexpected authorization"})
		case currentBackend && request.URL.Path == "/api/splunk/export/refresh" && request.Method == http.MethodPost:
			sendJSON(response, http.StatusOK, status)
		case request.URL.Path == "/api/splunk/free-account" && request.Method == http.MethodPost:
			if currentBackend {
				sendJSON(response, http.StatusOK, map[string]any{"intakeAcknowledged": true, "realm": "us1", "region": "us"})
			} else {
				sendJSON(response, freeAccountStatus, map[string]string{"error": freeAccountError})
			}
		case request.Header.Get("Authorization") != "Bearer "+controlToken:
			sendJSON(response, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		default:
			sendJSON(response, http.StatusNotFound, map[string]string{"error": "not found"})
		}
	})

	var err error
	observerListener, err = net.Listen("tcp", host+":"+port)
	if err != nil {
		panic(err)
	}
	otlpHTTPListener, err = net.Listen("tcp", host+":"+otlpHTTPPort)
	if err != nil {
		panic(err)
	}
	otlpGRPCListener, err = net.Listen("tcp", host+":"+otlpGRPCPort)
	if err != nil {
		panic(err)
	}

	observerServer := &http.Server{Handler: mux}
	otlpHTTPServer := &http.Server{Handler: http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = observerServer.Serve(observerListener) }()
	go func() { _ = otlpHTTPServer.Serve(otlpHTTPListener) }()
	go func() {
		for {
			connection, acceptErr := otlpGRPCListener.Accept()
			if acceptErr != nil {
				return
			}
			_ = connection.Close()
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	if shutdownStartGatePath != "" {
		for {
			if _, statErr := os.Stat(shutdownStartGatePath); statErr == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	_ = observerServer.Close()
	time.Sleep(time.Duration(${options.shutdownDelayMs ?? 0}) * time.Millisecond)
	_ = otlpHTTPServer.Close()
	_ = otlpGRPCListener.Close()
	if gate := ${JSON.stringify(options.postOtlpShutdownGatePath ?? '')}; gate != "" {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(gate); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}
`;
	fs.mkdirSync(path.dirname(binaryPath), { recursive: true });
	fs.writeFileSync(sourcePath, source, { mode: 0o600 });
	try {
		cp.execFileSync('go', ['build', '-o', binaryPath, sourcePath], {
			env: {
				...process.env,
				CGO_ENABLED: '0',
				GOCACHE: process.env.GOCACHE ?? path.join(os.tmpdir(), 'obstudio-vscode-host-go-cache'),
			},
			stdio: 'pipe',
		});
	} finally {
		fs.rmSync(sourcePath, { force: true });
	}
	fs.chmodSync(binaryPath, 0o755);
}

async function startConflictingHttpService(port: number): Promise<SharedObserverHandle> {
	const server = http.createServer((_request, response) => {
		response.setHeader('Content-Type', 'text/plain; charset=utf-8');
		response.end('not-obstudio');
	});

	await new Promise<void>((resolve, reject) => {
		server.once('error', reject);
		server.listen(port, '127.0.0.1', () => resolve());
	});

	return {
		baseUrl: `http://127.0.0.1:${port}`,
		dispose: async () => {
			await new Promise<void>((resolve, reject) => {
				server.close((error) => {
					if (error) {
						reject(error);
						return;
					}
					resolve();
				});
			});
		},
	};
}

async function startUnresponsiveHttpService(port: number): Promise<SharedObserverHandle> {
	const sockets = new Set<net.Socket>();
	const server = net.createServer((socket) => {
		sockets.add(socket);
		socket.once('close', () => sockets.delete(socket));
	});

	await new Promise<void>((resolve, reject) => {
		server.once('error', reject);
		server.listen(port, '127.0.0.1', () => resolve());
	});

	return {
		baseUrl: `http://127.0.0.1:${port}`,
		dispose: async () => {
			for (const socket of sockets) {
				socket.destroy();
			}
			await new Promise<void>((resolve, reject) => {
				server.close((error) => {
					if (error) {
						reject(error);
						return;
					}
					resolve();
				});
			});
		},
	};
}

function readText(filePath: string): string {
	return fs.readFileSync(filePath, 'utf8');
}

async function waitForFileText(filePath: string): Promise<string> {
	return waitFor(
		async () => {
			if (!fs.existsSync(filePath)) {
				throw new Error(`Missing file ${filePath}`);
			}
			return readText(filePath);
		},
		(content) => content.length > 0,
		20_000,
	);
}

async function fetchJson(url: string): Promise<any> {
	return requestJson(url, 'GET');
}

async function assertCodexConfigured(filePaths: string[], mcpUrl: string): Promise<void> {
	for (const filePath of filePaths) {
		try {
			const content = await waitForFileText(filePath);
			assert.ok(content.includes('[mcp_servers.obstudio]'));
			assert.ok(content.includes(`url = "${mcpUrl}"`));
			return;
		} catch {
			// Try the next candidate path.
		}
	}

	throw new Error(`Missing Codex config in any expected path: ${filePaths.join(', ')}`);
}

async function assertCodexPreservesExistingConfig(filePaths: string[], mcpUrl: string): Promise<void> {
	for (const filePath of filePaths) {
		try {
			const content = await waitForFileText(filePath);
			assert.ok(content.includes(`url = "${mcpUrl}"`));
			assert.ok(content.includes(`model = "gpt-5.4"`));
			assert.ok(content.includes(`[mcp_servers.other]`));
			assert.ok(content.includes(`url = "http://example.com/mcp"`));
			assert.ok(content.includes(`[projects."/tmp/demo"]`));
			assert.ok(content.includes(`trust_level = "trusted"`));
			assert.equal((content.match(/\[mcp_servers\.obstudio\]/g) ?? []).length, 1);
			return;
		} catch {
			// Try the next candidate path.
		}
	}

	throw new Error(`Missing preserved Codex config in any expected path: ${filePaths.join(', ')}`);
}

async function assertJSONMCPConfigured(
	filePaths: string[],
	serverName: string,
	mcpUrl: string,
	includeRemoteType = true,
): Promise<void> {
	for (const filePath of filePaths) {
		try {
			const raw = JSON.parse(await waitForFileText(filePath));
			assert.equal(raw?.mcpServers?.[serverName]?.type, includeRemoteType ? 'http' : undefined);
			assert.equal(raw?.mcpServers?.[serverName]?.url, mcpUrl);
			return;
		} catch {
			// Try the next candidate path.
		}
	}

	throw new Error(`Missing JSON MCP config in any expected path: ${filePaths.join(', ')}`);
}

function readCodexObstudioAuthorization(filePath: string): string | undefined {
	const section = getCodexObstudioSection(fs.readFileSync(filePath, 'utf8'));
	return section === undefined ? undefined : getCodexObstudioAuthorization(section);
}

function readJSONObstudioAuthorization(filePath: string): unknown {
	const config = JSON.parse(fs.readFileSync(filePath, 'utf8')) as {
		mcpServers?: { obstudio?: { headers?: Record<string, unknown> } };
	};
	return caseInsensitiveHeaderValue(config.mcpServers?.obstudio?.headers, 'Authorization');
}

async function assertJSONMCPPreservesExistingServer(
	filePaths: string[],
	serverName: string,
	command: string,
	rootKey: string,
	rootValue: string,
): Promise<void> {
	for (const filePath of filePaths) {
		try {
			const raw = JSON.parse(await waitForFileText(filePath));
			assert.equal(raw?.mcpServers?.[serverName]?.command, command);
			assert.equal(raw?.[rootKey], rootValue);
			return;
		} catch {
			// Try the next candidate path.
		}
	}

	throw new Error(`Missing preserved JSON MCP config in any expected path: ${filePaths.join(', ')}`);
}

async function assertKiroMCPPolicyPreserved(
	filePaths: string[],
	expectedHeaders?: Record<string, string>,
): Promise<void> {
	for (const filePath of filePaths) {
		try {
			const raw = JSON.parse(await waitForFileText(filePath));
			assert.deepEqual(raw?.mcpServers?.obstudio?.autoApprove, ['observer_status']);
			assert.equal(raw?.mcpServers?.obstudio?.disabled, true);
			assert.deepEqual(raw?.mcpServers?.obstudio?.disabledTools, ['observer_clear']);
			assert.equal(raw?.mcpServers?.obstudio?.command, undefined);
			assert.equal(raw?.mcpServers?.obstudio?.args, undefined);
			assert.deepEqual(raw?.mcpServers?.obstudio?.headers, expectedHeaders);
			return;
		} catch {
			// Try the next candidate path.
		}
	}

	throw new Error(`Missing preserved Kiro MCP policy in any expected path: ${filePaths.join(', ')}`);
}

function snapshotFile(filePath: string): FileSnapshot {
	if (!filePath || !fs.existsSync(filePath)) {
		return { existed: false, filePath };
	}

	return {
		content: readText(filePath),
		existed: true,
		filePath,
	};
}

function restoreSnapshot(snapshot: FileSnapshot): void {
	if (!snapshot.filePath) {
		return;
	}

	if (snapshot.existed) {
		fs.mkdirSync(path.dirname(snapshot.filePath), { recursive: true });
		fs.writeFileSync(snapshot.filePath, snapshot.content ?? '', 'utf8');
		return;
	}

	fs.rmSync(snapshot.filePath, { force: true });
}

function cleanupTempDir(dirPath: string): void {
	const retryableCodes = new Set(['EBUSY', 'ENOTEMPTY', 'EPERM', 'EEXIST']);
	const sleep = (ms: number) => {
		Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
	};

	for (let attempt = 0; attempt < 8; attempt += 1) {
		try {
			fs.rmSync(dirPath, {
				force: true,
				maxRetries: 10,
				recursive: true,
				retryDelay: 100,
			});
			return;
		} catch (error) {
			const code = (error as NodeJS.ErrnoException | undefined)?.code;
			if (!code || !retryableCodes.has(code)) {
				throw error;
			}
			sleep(100 * (attempt + 1));
		}
	}

	try {
		fs.rmSync(dirPath, {
			force: true,
			maxRetries: 20,
			recursive: true,
			retryDelay: 150,
		});
		return;
	} catch {}

	if (process.platform !== 'win32') {
		try {
			cp.execFileSync('rm', ['-rf', dirPath], { stdio: 'ignore' });
		} catch {}
	}
}

async function postJson(url: string): Promise<any> {
	return requestJson(url, 'POST');
}

async function requestStatus(url: string, method: 'GET' | 'POST', payload?: Record<string, unknown>): Promise<number> {
	return new Promise((resolve, reject) => {
		const request = http.request(url, {
			method,
			...(payload ? { headers: { 'Content-Type': 'application/json' } } : {}),
		}, (response) => {
			response.resume();
			resolve(response.statusCode ?? 0);
		});
		if (payload) {
			request.setTimeout(15_000, () => request.destroy(new Error(`Timed out posting to ${url}`)));
		}
		request.on('error', reject);
		request.end(payload ? JSON.stringify(payload) : undefined);
	});
}

async function requestJson(url: string, method: 'GET' | 'POST', payload?: Record<string, unknown>): Promise<any> {
	return new Promise((resolve, reject) => {
		const request = http.request(url, { method, ...(payload ? { headers: { 'Content-Type': 'application/json' } } : {}) }, (response) => {
			let body = '';
			response.setEncoding('utf8');
			response.on('data', (chunk) => {
				body += chunk;
			});
			response.on('end', () => {
				try {
					resolve(JSON.parse(body));
				} catch (error) {
					reject(error);
				}
			});
		});
		request.setTimeout(15_000, () => request.destroy(new Error(`Timed out requesting ${url}`)));
		request.on('error', reject);
		request.end(payload ? JSON.stringify(payload) : undefined);
	});
}

function requestObserverHostForTest<T>(request: unknown) {
	return vscode.commands.executeCommand<T>('observability-studio.internal.hostRequestForTest', { type: 'obstudio.host.request', requestId: 'host-test-request', request });
}

suite('VS Code Host', () => {
	test('Copilot-capable hosts discover the bundled skills through the native contribution point', async function () {
		const [major, minor] = vscode.version.split('.').map(Number);
		if (major === 1 && minor < 109) {
			this.skip();
		}
		// This VS Code internal command is not a stable API. Skip with a clear
		// reason if a future host version removes or renames it.
		const commands = await vscode.commands.getCommands(true);
		if (!commands.includes('_listExtensionPromptFiles')) {
			console.warn('Skipping Copilot prompt discovery assertion: VS Code does not register _listExtensionPromptFiles.');
			this.skip();
		}
		const extension = await getExtension();
		const files = await vscode.commands.executeCommand<Array<{ uri: Parameters<typeof vscode.Uri.from>[0]; type: string }>>(
			'_listExtensionPromptFiles',
		);
		assert.ok(files, 'the host must expose extension-contributed prompt discovery');
		const skills = files.filter((file) => file.type === 'skill')
			.map((file) => vscode.Uri.from(file.uri).toString());
		const contributions = extension.packageJSON.contributes.chatSkills as Array<{ path: string }>;
		assert.equal(contributions.length, 10);
		assert.ok(contributions.some((entry) => entry.path === './dist/copilot-skills/organization-rules/SKILL.md'));
		for (const contribution of contributions) {
			const uri = vscode.Uri.joinPath(extension.extensionUri, contribution.path);
			assert.ok(skills.includes(uri.toString()), `host did not discover ${contribution.path}`);
			assert.ok((await vscode.workspace.fs.readFile(uri)).length > 0);
		}
	});

	test('shared observer startup retries port collisions', () => {
		assert.equal(
			isRetryableSharedObserverStartupFailure(
				'failed to start OTLP receiver: listen tcp 127.0.0.1:45621: bind: address already in use',
			),
			true,
		);
		assert.equal(
			isRetryableSharedObserverStartupFailure('spawn failed: EADDRINUSE'),
			true,
		);
		assert.equal(
			isRetryableSharedObserverStartupFailure('shared observer failed to start: connect ECONNREFUSED 127.0.0.1:36715'),
			false,
		);
	});

	test('shared observer startup allocates distinct configured and dynamic ports', async () => {
		const ui = await getAvailablePort();
		const resolved = await resolveSharedObserverPorts({ ui });
		assert.equal(resolved.ui, ui);
		assert.equal(new Set([resolved.ui, resolved.grpc, resolved.http]).size, 3);
		await assert.rejects(
			resolveSharedObserverPorts({ ui, grpc: ui }),
			/configured more than once/,
		);
	});

	test('fixture cleanup waits for exit after a shutdown signal was already sent', async function () {
		this.timeout(10_000);
		if (process.platform === 'win32') {
			this.skip();
		}
		const child = cp.spawn(process.execPath, ['-e', `
			process.on('SIGTERM', () => {});
			process.send('ready');
			setInterval(() => {}, 1_000);
		`], {
			env: { ...process.env, ELECTRON_RUN_AS_NODE: '1' },
			stdio: ['ignore', 'ignore', 'pipe', 'ipc'],
		});
		let ready = false;
		child.once('message', () => { ready = true; });
		try {
			await waitFor(async () => ready, (value) => value, 5_000);
			child.kill('SIGTERM');
			assert.equal(child.killed, true, 'the shutdown signal has been sent');
			await terminateChild(child);
			assert.equal(child.signalCode, 'SIGKILL', 'cleanup must wait for forced process exit');
		} finally {
			if (child.exitCode === null && child.signalCode === null) {
				child.kill('SIGKILL');
				await waitFor(async () => child.signalCode !== null, (value) => value, 5_000);
			}
		}
	});

	test('fresh activation shows the Splunk Observability Studio status bar item and wires it to the status menu', async function () {
		this.timeout(30_000);

		await getExtension();

		const state = await waitFor(
			() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
			(value) => Boolean(
				value
				&& value.statusBarPresent
				&& value.statusBarCommand === 'observability-studio.statusMenu'
				&& value.statusBarText?.includes('Splunk Observability Studio'),
			),
			20_000,
		);

		assert.equal(state.statusBarPresent, true);
		assert.equal(state.statusBarCommand, 'observability-studio.statusMenu');
		assert.match(state.statusBarText ?? '', /Splunk Observability Studio/);
	});

	test(process.env.OBSTUDIO_TEST_SYSTEM_KEYRING === '1'
		? 'managed collector preserves credentials and local ingestion with OS storage'
		: 'managed collector keeps ingestion local when OS storage is unavailable', async function () {
		this.timeout(60_000);
		const useSystemCredentialStore = process.env.OBSTUDIO_TEST_SYSTEM_KEYRING === '1';
		if (!useSystemCredentialStore && process.platform !== 'linux') {
			this.skip();
		}
		await getExtension();
		await vscode.commands.executeCommand('observability-studio.stopObserver');
		const config = vscode.workspace.getConfiguration('observability-studio');
		const originalSharedURL = config.get<string>('sharedObserverUrl');
		const profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-system-storage-'));
		const settingsFile = path.join(profileDir, '.obstudio', 'connections.json');
		const keychain = useSystemCredentialStore && process.platform === 'darwin' ? path.join(profileDir, 'test.keychain-db') : undefined;
		const originalKeychain = keychain ? cp.execFileSync('/usr/bin/security', ['default-keychain', '-d', 'user'], { encoding: 'utf8' }).trim().replace(/^"|"$/g, '') : undefined;
		let keychainSelected = false;
		const restoreEnvironment = [
			setTestEnvironmentVariable('HOME', profileDir),
			setTestEnvironmentVariable('USERPROFILE', profileDir),
			setTestEnvironmentVariable('OBSTUDIO_SHARED_OBSERVER_STATE_PATH', path.join(profileDir, 'shared-observer.json')),
			...(!useSystemCredentialStore ? [setTestEnvironmentVariable('DBUS_SESSION_BUS_ADDRESS', `unix:path=${path.join(profileDir, 'credential-bus')}`)] : []),
		];
		const ports = await resolveSharedObserverPorts({});
		const baseURL = `http://127.0.0.1:${ports.ui}`;
		const token = 'synthetic-system-storage-token';
		const hec = http.createServer((request, response) => {
			assert.equal(request.headers.authorization, `Splunk ${token}`);
			request.resume();
			request.on('end', () => {
				response.writeHead(200, { 'Content-Type': 'application/json' });
				response.end('{"text":"Success","code":0}');
			});
		});
		try {
			if (keychain) {
				fs.mkdirSync(path.join(profileDir, 'Library', 'Preferences'), { recursive: true });
				cp.execFileSync('/usr/bin/security', ['create-keychain', '-p', 'obstudio-test-only', keychain]);
				keychainSelected = true;
				cp.execFileSync('/usr/bin/security', ['default-keychain', '-d', 'user', '-s', keychain]);
			}
			await new Promise<void>((resolve) => hec.listen(0, '127.0.0.1', resolve));
			const address = hec.address();
			assert.ok(address && typeof address !== 'string');
			const endpoint = `http://127.0.0.1:${address.port}/services/collector`;
			if (config.get<string>('sharedObserverUrl')) {
				await setCloudTestURL(config, '');
			}
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', ports.ui);
			await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest', { grpc: ports.grpc, http: ports.http });
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await waitFor(() => fetchJson(`${baseURL}/api/health`), (value) => value.kind === 'obstudio', 20_000);
			const status = await fetchJson(`${baseURL}/api/splunk/logs`);
			const response = await requestJson(`${baseURL}/api/splunk/logs`, 'POST', {
				endpoint, token,
				index: 'studio', verifyConnection: true, enabled: false, expectedVersion: status.version,
			});
			const localBefore = (await fetchJson(`${baseURL}/api/query/stats`)).logCount;
			assert.equal(await requestStatus(`http://127.0.0.1:${ports.http}/v1/logs`, 'POST', {
				resourceLogs: [{ scopeLogs: [{ logRecords: [{ body: { stringValue: 'local log with OS credential storage' } }] }] }],
			}), 200);
			assert.equal((await fetchJson(`${baseURL}/api/query/stats`)).logCount, localBefore + 1);
			if (!useSystemCredentialStore) {
				assert.equal(response.code, 'credential_storage_unavailable');
				assert.equal(response.platform, 'linux');
				assert.equal(response.retrySafe, true);
				const unavailable = await fetchJson(`${baseURL}/api/splunk/logs`);
				assert.equal(unavailable.connected, false);
				assert.equal(unavailable.tokenConfigured, false);
				assert.equal(unavailable.cleanupPending, false);
				assert.equal(unavailable.canDisconnect, false);
				assert.equal(fs.existsSync(settingsFile), false, 'failed secure save must not publish connection settings');
				const session = await requestJson(`${baseURL}/api/splunk/logs`, 'POST', {
					endpoint, token, index: 'studio', verifyConnection: true, enabled: false,
					expectedVersion: unavailable.version, sessionOnly: true,
				});
				assert.equal(session.sessionOnly, true);
				assert.equal(session.connected, true);
				assert.equal(fs.existsSync(settingsFile), false, 'session connection must stay in memory');
				assert.equal((await fetchJson(`${baseURL}/api/health`)).kind, 'obstudio');
				return;
			}
			assert.equal(response.error, undefined, 'secure connection save should succeed');
			assert.equal((await fetchJson(`${baseURL}/api/splunk/logs`)).connected, true);
			const saved = fs.readFileSync(settingsFile, 'utf8');
			assert.ok(!saved.includes(token), 'connection settings must keep the token in secure storage');
			const reference = JSON.parse(saved).logsTokenRef;
			assert.ok(reference, 'saved settings must identify the secure credential');
			await vscode.commands.executeCommand('observability-studio.restartObserver');
			const restored = await waitFor(() => fetchJson(`${baseURL}/api/splunk/logs`), (value) => value.connected === true, 20_000);
			assert.equal(restored.tokenConfigured, true);
			assert.equal(restored.canDisconnect, true);
			assert.equal(restored.enabled, false);
			const reloaded = await vscode.commands.executeCommand<{ status: number; body: string }>('observability-studio.internal.hostRequestForTest', {
			    type: 'obstudio.host.request', requestId: 'logs-storage-refresh', request: { kind: 'http', method: 'POST', path: '/api/splunk/logs/refresh', body: '{}' },
			});
			assert.equal(reloaded?.status, 200);
			const refreshed = JSON.parse(reloaded!.body);
			assert.equal(refreshed.connected, true);
			assert.equal(refreshed.enabled, false);
			assert.equal(refreshed.cleanupPending, false);
			assert.equal(refreshed.exportedRecords, restored.exportedRecords);
			const disconnected = await requestStatus(`${baseURL}/api/splunk/logs/disconnect`, 'POST', {
				expectedVersion: restored.version,
			});
			assert.equal(disconnected, 200);
			assert.equal((await fetchJson(`${baseURL}/api/splunk/logs`)).tokenConfigured, false);
			assert.equal(JSON.parse(fs.readFileSync(settingsFile, 'utf8')).logsTokenRef, undefined, 'Disconnect must remove the saved credential reference');
			await vscode.commands.executeCommand('observability-studio.restartObserver');
			const forgotten = await waitFor(() => fetchJson(`${baseURL}/api/splunk/logs`), () => true, 20_000);
			assert.equal(forgotten.connected, false);
			assert.equal(forgotten.tokenConfigured, false);
			assert.equal(forgotten.canDisconnect, false);
			assert.equal(JSON.parse(fs.readFileSync(settingsFile, 'utf8')).logsTokenRef, undefined, 'restart must preserve the disconnected settings');
			const reconnect = await requestStatus(`${baseURL}/api/splunk/logs`, 'POST', {
				endpoint, token: '',
				index: 'studio', verifyConnection: true, enabled: false, expectedVersion: forgotten.version,
			});
			assert.equal(reconnect, 400, 'reconnecting must require a HEC token after Disconnect');
		} finally {
			try {
				const current = await fetchJson(`${baseURL}/api/splunk/logs`);
				if (current.tokenConfigured) {
					await requestStatus(`${baseURL}/api/splunk/logs/disconnect`, 'POST', { expectedVersion: current.version });
				}
			} catch { /* Startup failures may leave no collector to clean up. */ }
			try {
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest');
			} finally {
				try {
					if (keychainSelected && originalKeychain) {
						cp.execFileSync('/usr/bin/security', ['default-keychain', '-d', 'user', '-s', originalKeychain]);
						keychainSelected = false;
					}
					if (keychain && fs.existsSync(keychain)) { cp.execFileSync('/usr/bin/security', ['delete-keychain', keychain]); }
				} finally {
					for (const restore of restoreEnvironment) { restore(); }
					await setCloudTestURL(config, originalSharedURL);
					await new Promise<void>((resolve) => hec.close(() => resolve()));
					if (!keychainSelected) { cleanupTempDir(profileDir); }
				}
			}
		}
	});

	test('Cloud initialization preserves a collector-side Disconnect', async function () {
		this.timeout(60_000);
		if (process.platform === 'win32') { this.skip(); }
		const extension = await getExtension();
		await vscode.commands.executeCommand('observability-studio.stopObserver');
		const config = vscode.workspace.getConfiguration('observability-studio');
		const originalSharedURL = config.get<string>('sharedObserverUrl');
		const binaryPath = path.join(extension.extensionPath, 'dist', 'observer', 'obstudio');
		const binary = fs.readFileSync(binaryPath);
		const mode = fs.statSync(binaryPath).mode;
		const profileDir = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-cloud-state-'));
		const cloudStateFile = path.join(profileDir, 'cloud.json');
		const envFile = path.join(profileDir, 'env');
		fs.writeFileSync(envFile, '', { mode: 0o600 });
		const restoreEnvironment = [
			setTestEnvironmentVariable('OBSTUDIO_ENV_FILE', envFile),
			setTestEnvironmentVariable('OBSTUDIO_SHARED_OBSERVER_STATE_PATH', path.join(profileDir, 'shared-observer.json')),
			setTestEnvironmentVariable('OBSTUDIO_REGISTRATION_AND_AUTH_PROTOCOL', 'NONE'),
		];
		const ports = await resolveSharedObserverPorts({});
		const baseURL = `http://127.0.0.1:${ports.ui}`;
		const action = (name: string, payload?: Record<string, unknown>) => vscode.commands.executeCommand<{ status: { connected: boolean; enabled: boolean; version: string } }>(
			'observability-studio.internal.hostRequestForTest', { type: 'obstudio.host.request', requestId: `cloud-${name}`, request: { kind: 'cloud', action: name, payload } },
		);
		try {
			writeObserverProcessFixture(binaryPath, String(extension.packageJSON.version), { legacyBearerAuth: false, cloudStateFile });
			await setCloudTestURL(config, '');
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', ports.ui);
			await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest', { grpc: ports.grpc, http: ports.http });
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await waitFor(() => fetchJson(`${baseURL}/api/health`), (value) => value.kind === 'obstudio', 20_000);
			const initial = await fetchJson(`${baseURL}/api/splunk/export`);
			const connection = await action('connect', { realm: 'us1', accessToken: 'synthetic-cloud-token', enabled: true, expectedVersion: initial.version });
			assert.equal(connection?.status.connected, true);
			assert.equal(connection?.status.enabled, true);
			const paused = await action('set-enabled', { enabled: false, expectedVersion: connection?.status.version });
			assert.equal(paused?.status.enabled, false);
			const edited = await action('connect', { realm: 'us1', accessToken: '', enabled: true, reuseSavedToken: true, preserveEnabled: true, expectedVersion: paused?.status.version });
			assert.equal(edited?.status.connected, true);
			assert.equal(edited?.status.enabled, false);
			await assert.rejects(async () => action('connect', { realm: 'us2', accessToken: 'rejected-cloud-token', expectedVersion: edited?.status.version }), /access token rejected/);
			assert.equal((await action('initialize'))?.status.enabled, false);
			// Another local client disconnects through the collector's public API.
			assert.equal(await requestStatus(`${baseURL}/api/splunk/export/forget`, 'POST', { expectedVersion: connection?.status.version }), 200);
			assert.equal((await action('initialize'))?.status.connected, false);
			await vscode.commands.executeCommand('observability-studio.restartObserver');
			await waitFor(() => fetchJson(`${baseURL}/api/health`), (value) => value.kind === 'obstudio', 20_000);
			assert.equal((await action('initialize'))?.status.connected, false);
			assert.equal((await fetchJson(`${baseURL}/api/splunk/export`)).connected, false);
		} finally {
			try { await action('forget'); } catch { /* Startup can fail before Cloud controls become available. */ }
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest');
			fs.writeFileSync(binaryPath, binary, { mode });
			fs.chmodSync(binaryPath, mode);
			for (const restore of restoreEnvironment) { restore(); }
			await setCloudTestURL(config, originalSharedURL);
			cleanupTempDir(profileDir);
		}
	});

	test('managed observer uses the configured port across restarts', async function () {
		this.timeout(30_000);
		if (process.platform === 'darwin') {
			this.skip();
		}

		await getExtension();
		const managedPort = await getAvailablePort();
		const config = vscode.workspace.getConfiguration('observability-studio');

		try {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', managedPort);
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			await vscode.commands.executeCommand('observability-studio.startObserver');
			const firstState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value?.observerUrl === `http://127.0.0.1:${managedPort}`),
				20_000,
			);
			assert.equal(firstState.observerUrl, `http://127.0.0.1:${managedPort}`);
			const firstHealth = await fetchJson(`${firstState.observerUrl}/api/health`);
			assert.equal(firstHealth.kind, 'obstudio');

			await vscode.commands.executeCommand('observability-studio.restartObserver');
			const secondState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value?.observerUrl === `http://127.0.0.1:${managedPort}`),
				20_000,
			);
			assert.equal(secondState.observerUrl, `http://127.0.0.1:${managedPort}`);
			const secondHealth = await fetchJson(`${secondState.observerUrl}/api/health`);
			assert.equal(secondHealth.kind, 'obstudio');
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
		}
	});

	test('stop wins when it joins a restart shutdown already in progress', async function () {
		this.timeout(45_000);
		if (process.platform === 'win32') {
			this.skip();
		}

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');

		const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', 'obstudio');
		const currentBackendContents = fs.readFileSync(currentBackendPath);
		const currentBackendMode = fs.statSync(currentBackendPath).mode;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-restart-stop-home-'));
		const statePath = path.join(tempHome, '.obstudio', 'shared-observer.json');
		const shutdownGatePath = path.join(tempHome, 'allow-observer-shutdown');
		const observerPorts = await resolveSharedObserverPorts({});
		const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		let restartOperation: Thenable<unknown> | undefined;
		let stopOperation: Thenable<unknown> | undefined;

		try {
			process.env.HOME = tempHome;
			process.env.USERPROFILE = tempHome;
			process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
			await vscode.commands.executeCommand(
				'observability-studio.internal.setObserverOtlpPortsForTest',
				{ grpc: observerPorts.grpc, http: observerPorts.http },
			);
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);
			// Let configuration-driven lifecycle work finish before replacing the
			// bundled process with the shutdown-gated fixture under test.
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			writeNativeLegacyObserverProcessFixture(
				currentBackendPath,
				String(extension.packageJSON.version),
				{ shutdownStartGatePath: shutdownGatePath },
			);
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await waitFor(
				() => requestStatus(`${baseUrl}/api/health`, 'GET'),
				(status) => status === 200,
				10_000,
			);

			const activeRestartOperation = vscode.commands.executeCommand('observability-studio.restartObserver');
			restartOperation = activeRestartOperation;
			await waitFor(
				async () => {
					const state = await vscode.commands.executeCommand<RuntimeState>(
						'observability-studio.internal.getRuntimeState',
					);
					const oldProcessStillServing = await requestStatus(`${baseUrl}/api/health`, 'GET').then(
						(status) => status === 200,
						() => false,
					);
					return state.observerUrl === undefined
						&& state.observerPort === undefined
						&& oldProcessStillServing;
				},
				(value) => value,
				5_000,
			);

			let stopSettled = false;
			const activeStopOperation = vscode.commands.executeCommand('observability-studio.stopObserver').then(() => {
				stopSettled = true;
			});
			stopOperation = activeStopOperation;
			await new Promise<void>((resolve) => setImmediate(resolve));
			assert.equal(stopSettled, false, 'Stop must join the gated shutdown instead of returning early');

			fs.writeFileSync(shutdownGatePath, '', { mode: 0o600 });
			await Promise.all([activeRestartOperation, activeStopOperation]);

			const stoppedState = await vscode.commands.executeCommand<RuntimeState>(
				'observability-studio.internal.getRuntimeState',
			);
			assert.equal(stoppedState.observerUrl, undefined);
			assert.equal(stoppedState.observerPort, undefined);
			assert.equal(stoppedState.sharedMode, false);
			await assert.rejects(fetchJson(`${baseUrl}/api/health`));
		} finally {
			fs.writeFileSync(shutdownGatePath, '', { mode: 0o600 });
			await Promise.allSettled([restartOperation, stopOperation].filter(
				(operation): operation is Thenable<unknown> => operation !== undefined,
			));
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
			fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
			fs.chmodSync(currentBackendPath, currentBackendMode);
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			cleanupTempDir(tempHome);
		}
	});

	test('extension reuses the healthy observer recorded in shared state', async function () {
		this.timeout(30_000);

		const extension = await getExtension();
		const sharedObserver = await startDiscoverableSharedObserver(
			750,
			undefined,
			String(extension.packageJSON.version),
		);
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const config = vscode.workspace.getConfiguration('observability-studio');

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;
		process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
		fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
		fs.writeFileSync(
			statePath,
			JSON.stringify({
				baseUrl: sharedObserver.baseUrl,
				healthUrl: `${sharedObserver.baseUrl}/api/health`,
				mcpUrl: `${sharedObserver.baseUrl}/mcp`,
				updatedAt: new Date().toISOString(),
			}),
			{ mode: 0o600 },
		);

		try {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');

			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(
					value
					&& value.sharedMode
					&& value.observerUrl === sharedObserver.baseUrl,
				),
				20_000,
			);
			assert.equal(state.sharedMode, true);
			assert.equal(state.observerUrl, sharedObserver.baseUrl);

			await vscode.commands.executeCommand('observability-studio.stopObserver');
			const health = await fetchJson(`${sharedObserver.baseUrl}/api/health`);
			assert.equal(health.kind, 'obstudio', 'stopping the extension must not terminate a discovered observer');
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			cleanupTempDir(tempHome);
			await sharedObserver.dispose();
		}
	});

	test('extension reuses a CLI-managed Splunk Observability Studio without control credentials', async function () {
		this.timeout(45_000);

		const extension = await getExtension();
		const cloudAuthorizations: string[] = [];
		const managedObserver = await startDiscoverableSharedObserver(
			0,
			cloudAuthorizations,
			String(extension.packageJSON.version),
		);
		const managedPort = Number(new URL(managedObserver.baseUrl).port);
		const managedMCPUrl = managedObserver.baseUrl + '/mcp';
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const stateDir = path.join(tempHome, '.obstudio');
		const managedStatePath = path.join(stateDir, 'managed-control.json');
		const codexConfigPath = path.join(tempHome, '.codex', 'config.toml');
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		const config = vscode.workspace.getConfiguration('observability-studio');

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;
		delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
		fs.writeFileSync(managedStatePath, JSON.stringify({
			baseUrl: managedObserver.baseUrl,
			healthUrl: managedObserver.baseUrl + '/api/health',
			mcpUrl: managedMCPUrl,
			pid: process.pid,
			updatedAt: new Date().toISOString(),
		}), { mode: 0o600 });

		try {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', managedPort);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');

			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value?.sharedMode && value.observerUrl === managedObserver.baseUrl),
				20_000,
			);
			assert.equal(state.sharedMode, true);
			await vscode.commands.executeCommand('observability-studio.configureCodexMCP');
			await assertCodexConfigured([codexConfigPath], managedMCPUrl);
			assert.equal(readCodexObstudioAuthorization(codexConfigPath), undefined);

			const realm = await vscode.commands.executeCommand<{ realm?: string }>(
				'observability-studio.internal.resolveCloudRealmForTest',
			);
			assert.equal(realm?.realm, 'us1');
			assert.deepEqual(cloudAuthorizations, ['']);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			cleanupTempDir(tempHome);
			await managedObserver.dispose();
		}
	});

	test('Free Edition signup works through CLI-managed Splunk Observability Studio state without credentials', async function () {
		this.timeout(45_000);

		const extension = await getExtension();
		const cloudAuthorizations: string[] = [];
		const managedObserver = await startDiscoverableSharedObserver(
			0,
			cloudAuthorizations,
			String(extension.packageJSON.version),
		);
		const managedPort = Number(new URL(managedObserver.baseUrl).port);
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const stateDir = path.join(tempHome, '.obstudio');
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		const config = vscode.workspace.getConfiguration('observability-studio');

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;
		delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
		fs.writeFileSync(
			path.join(stateDir, 'managed-control.json'),
			JSON.stringify({
				baseUrl: managedObserver.baseUrl,
				healthUrl: `${managedObserver.baseUrl}/api/health`,
				mcpUrl: `${managedObserver.baseUrl}/mcp`,
				pid: process.pid,
				updatedAt: new Date().toISOString(),
			}),
			{ mode: 0o600 },
		);

		try {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', managedPort);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');

			const response = await vscode.commands.executeCommand<{
				freeAccount?: { intakeAcknowledged?: boolean };
			}>('observability-studio.internal.createFreeAccountForTest');
			assert.equal(response?.freeAccount?.intakeAcknowledged, true);
			assert.deepEqual(cloudAuthorizations, ['']);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			cleanupTempDir(tempHome);
			await managedObserver.dispose();
		}
	});

	for (const enabled of [false, true]) {
		test(`Cloud initialization preserves ${enabled ? "enabled" : "paused"} export through migration failures`, async function() {
			this.timeout(90_000);
			if (process.platform === 'win32') { this.skip(); }
			const extension = await getExtension();
			await vscode.commands.executeCommand('workbench.action.closeAllEditors');
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			const binary = path.join(extension.extensionPath, 'dist', 'observer', 'obstudio');
			const contents = fs.readFileSync(binary);
			const mode = fs.statSync(binary).mode;
			const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-migration-'));
			const config = vscode.workspace.getConfiguration('observability-studio');
			const restoreHome = setTestEnvironmentVariable('HOME', temp);
			const restoreProfile = setTestEnvironmentVariable('USERPROFILE', temp);
			const restoreState = setTestEnvironmentVariable('OBSTUDIO_SHARED_OBSERVER_STATE_PATH', path.join(temp, 'shared.json'));
			const ports = await resolveSharedObserverPorts({});
			const fixture = { state: path.join(temp, 'state.json'), requests: path.join(temp, 'requests.jsonl'), failure: path.join(temp, 'failure') };
			const setFailure = (value: string) => {
				const next = fixture.failure + '.next';
				fs.writeFileSync(next, value);
				fs.renameSync(next, fixture.failure);
			};
			const connection = { realm: 'us1', accessToken: 'migration-synthetic-token' };
			const migrationState = async () => {
				const state = await vscode.commands.executeCommand<{ hasToken: boolean; enabled?: boolean; complete: boolean; forgetPending?: boolean }>('observability-studio.internal.cloudMigrationStateForTest');
				return state && { ...state, enabled: state.enabled === true };
			};
			const waitForMigrationState = async (expected: { hasToken: boolean; enabled: boolean; complete: boolean; forgetPending?: boolean }): Promise<void> => {
				// VS Code can replay an older storage notification after update resolves.
				// Observe settled state before the test starts its next mutation.
				let matches = 0;
				await waitFor(migrationState, state => {
					matches = isDeepStrictEqual(state, expected) ? matches + 1 : 0;
					return matches === 2;
				}, 5_000);
			};
			const initialize = async () => vscode.commands.executeCommand<{ status: Record<string, unknown>; warning?: string }>('observability-studio.internal.cloudActionForTest', 'initialize');
			const seed = async (enabled: boolean) => {
				await vscode.commands.executeCommand('observability-studio.internal.seedCloudMigrationForTest', JSON.stringify(connection), enabled);
				await waitForMigrationState({ hasToken: true, enabled, complete: false });
			};
			try {
				await vscode.commands.executeCommand('observability-studio.internal.isolateCloudMigrationStateForTest', true);
				writeObserverProcessFixture(binary, String(extension.packageJSON.version), { legacyBearerAuth: false, cloudStorageTest: fixture });
				await setCloudTestURL(config, '');
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', ports.ui);
				await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest', { grpc: ports.grpc, http: ports.http });
				setFailure('500');
				await seed(enabled);
				assert.deepEqual(await migrationState(), { hasToken: true, enabled, complete: false });
				await vscode.commands.executeCommand('observability-studio.startObserver');
				const runtime = await vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState');
				assert.equal(runtime?.observerUrl, `http://127.0.0.1:${ports.ui}`);
				for (const status of [500, 401]) {
					setFailure(String(status));
					const failed = await initialize();
					assert.match(failed.warning ?? '', /secure storage unavailable/);
					assert.equal(failed.status.connected, false);
					assert.deepEqual(await migrationState(), { hasToken: true, enabled, complete: false });
					const lastRequest = JSON.parse(fs.readFileSync(fixture.requests, 'utf8').trim().split('\n').at(-1)!);
					assert.equal(lastRequest.body.enabled, enabled);
				}
				setFailure('save-reply-lost');
				await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', true);
				const connectionResult = await initialize();
				await waitForMigrationState({ hasToken: true, enabled, complete: true });
				const { status: connected } = connectionResult;
				assert.equal(connected?.connected, true);
				assert.equal(connected?.enabled, enabled);
				assert.equal((await migrationState())?.hasToken, true);
				assert.equal((await migrationState())?.complete, true, JSON.stringify({ warning: connectionResult.warning, migration: await migrationState() }));
				await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', false);
				const requests = fs.readFileSync(fixture.requests, 'utf8').trim().split('\n').map(line => JSON.parse(line) as { body: Record<string, unknown> });
				assert.deepEqual(requests.at(-1)?.body, { ...connection, enabled, expectedVersion: 'V'.repeat(43) });
				const count = requests.length;
				await initialize();
				await waitForMigrationState({ hasToken: false, enabled, complete: true });
				assert.equal((await migrationState())?.hasToken, false);
				assert.equal((await migrationState())?.complete, true);
				assert.equal(fs.readFileSync(fixture.requests, 'utf8').trim().split('\n').length, count, 'initialization must import once');
				await vscode.commands.executeCommand('observability-studio.internal.cloudActionForTest', 'forget');
				// A leftover source credential cannot revive a completed disconnect.
				await seed(enabled);
				await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', false, true);
				const { status: disconnected } = await initialize();
				await waitForMigrationState({ hasToken: false, enabled, complete: false });
				assert.equal(disconnected?.connected, false);
				assert.equal((await migrationState())?.hasToken, false);
				assert.equal((await migrationState())?.complete, false);
				assert.equal(await vscode.commands.executeCommand('observability-studio.internal.cloudCleanupPendingForTest'), true, 'editor-state failure must retain its durable cleanup intent');
				const poll = await vscode.commands.executeCommand<{status:number; body:string}>('observability-studio.internal.hostRequestForTest', {
					type:'obstudio.host.request', requestId:'migration-state-recovery-poll', request:{kind:'http',method:'GET',path:'/api/splunk/export'},
				});
				assert.equal(poll?.status, 200);
				assert.equal(JSON.parse(poll!.body).cleanupPending, true, 'polling must expose unfinished editor-state cleanup');
				await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', false);
				const recovery = await initialize();
				await waitForMigrationState({ hasToken: false, enabled, complete: true });
				const recovered = await migrationState();
				assert.equal(recovered?.hasToken, false);
				assert.equal(recovered?.complete, true, JSON.stringify({ warning: recovery.warning, status: recovery.status, migration: recovered }));
				assert.equal(await vscode.commands.executeCommand('observability-studio.internal.cloudCleanupPendingForTest'), false);
				await seed(enabled);
				setFailure('forget-unknown');
				await assert.rejects(Promise.resolve(vscode.commands.executeCommand('observability-studio.internal.cloudActionForTest', 'forget')), /outcome is unknown/);
				await waitForMigrationState({ hasToken: true, enabled, complete: false, forgetPending: true });
				const pendingForget = await migrationState();
				assert.equal(pendingForget?.hasToken, true);
				assert.equal(pendingForget?.forgetPending, true, 'Forget intent must survive losing both replies');
				const imports = () => fs.readFileSync(fixture.requests, 'utf8').trim().split('\n')
					.map(line => JSON.parse(line) as { path: string }).filter(request => request.path === '/api/splunk/export').length;
				const importsBeforeRestart = imports();
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				fs.writeFileSync(fixture.state, JSON.stringify({ connected: false, enabled: false, storageManaged: false,
					metrics: { configured: false }, traces: { configured: false }, version: 'V'.repeat(43) }));
				fs.unlinkSync(fixture.failure);
				await vscode.commands.executeCommand('observability-studio.startObserver');
				assert.equal((await initialize()).status.connected, false);
				await waitForMigrationState({ hasToken: false, enabled, complete: true });
				assert.equal(imports(), importsBeforeRestart, 'an unresolved Forget must block importing the legacy IDE token');
				assert.equal((await migrationState())?.hasToken, false);
				assert.equal((await migrationState())?.forgetPending, undefined);

			} finally {
				await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', false);
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				await vscode.commands.executeCommand('observability-studio.internal.isolateCloudMigrationStateForTest', false);
				await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest');
				fs.writeFileSync(binary, contents, { mode });
				fs.chmodSync(binary, mode);
				restoreHome(); restoreProfile(); restoreState();
				cleanupTempDir(temp);
			}
		});
	}


 for (const platform of ['darwin', 'windows', 'linux']) {
 test(`session-only Cloud actions preserve the IDE source credential (${platform})`,async function(){
  this.timeout(30_000);
  const extension=await getExtension();
  await vscode.commands.executeCommand('workbench.action.closeAllEditors');
  await vscode.commands.executeCommand('observability-studio.stopObserver');
  const config=vscode.workspace.getConfiguration('observability-studio');
  const originalURL=config.get<string>('sharedObserverUrl');
  let connected=false,enabled=false,sessionOnly=false,revision=1;
  const server=http.createServer(async(request,response)=>{
   response.setHeader('Content-Type','application/json');response.setHeader('Connection','close');
   if(request.url==='/api/health'){response.end(JSON.stringify({kind:'obstudio',apiVersion:'v1',version:String(extension.packageJSON.version)}));return;}
   if(request.method==='POST'){
    const chunks:Buffer[]=[];for await(const chunk of request){chunks.push(Buffer.from(chunk));}
    const body=JSON.parse(Buffer.concat(chunks).toString()||'{}') as {sessionOnly?:boolean;enabled?:boolean};
    if(request.url==='/api/splunk/export'&&!body.sessionOnly){response.writeHead(503);response.end(JSON.stringify({error:'Secure storage is unavailable',code:'credential_storage_unavailable',retrySafe:true,platform}));return;}
    revision++;
    if(request.url==='/api/splunk/export'){sessionOnly=true;connected=true;enabled=true;}
    else if(request.url?.endsWith('/forget')){connected=false;enabled=false;}
    else if(request.url?.endsWith('/enabled')){enabled=body.enabled===true;}
   }
   response.end(JSON.stringify({connected,enabled,sessionOnly,realm:'us1',storageManaged:true,version:String(revision).padStart(43,'V'),metrics:{configured:connected,enabled},traces:{configured:connected,enabled}}));
  });
  await new Promise<void>(resolve=>server.listen(0,'127.0.0.1',resolve));
  const address=server.address() as net.AddressInfo;
  const action=(action:string,payload?:Record<string,unknown>)=>vscode.commands.executeCommand<{status:{sessionOnly?:boolean;connected:boolean}}>('observability-studio.internal.hostRequestForTest',{type:'obstudio.host.request',requestId:'session-'+action,request:{kind:'cloud',action,payload:action==='forget'&&sessionOnly?{...payload,sessionOnly:true}:payload}});
  const state=()=>vscode.commands.executeCommand<{hasToken:boolean;complete:boolean}>('observability-studio.internal.cloudMigrationStateForTest');
  try{
   await setCloudTestURL(config,`http://127.0.0.1:${address.port}`);
   await vscode.commands.executeCommand('observability-studio.startObserver');
   await vscode.commands.executeCommand('observability-studio.internal.seedCloudMigrationForTest',JSON.stringify({realm:'us1',accessToken:'source-token'}),false);
   await assert.rejects(Promise.resolve(action('connect',{realm:'us1',accessToken:'session-token'})), (error: unknown) => error instanceof Error && (error as {code?:string}).code === 'credential_storage_unavailable' && (error as {platform?:string}).platform === platform);
   const result=await action('connect',{realm:'us1',accessToken:'session-token',sessionOnly:true});
   assert.equal(result?.status.sessionOnly,true);
   for(const operation of ['set-enabled','refresh','initialize','forget','initialize']){
    await action(operation,operation==='set-enabled'?{enabled:false}:undefined);
    const actual=await state();assert.equal(actual?.hasToken,true,operation+' must retain the source token');assert.equal(actual?.complete,false,operation+' must not mark migration complete');
   }
   assert.equal(connected,false);
  }finally{
   sessionOnly=false;
   try { await action('forget'); } catch { /* The collector may not have started. */ }
   await vscode.commands.executeCommand('observability-studio.stopObserver');
   await config.update('sharedObserverUrl',originalURL,vscode.ConfigurationTarget.Global);
   await new Promise<void>(resolve=>server.close(()=>resolve()));
  }
 });
 }

	test('shared Cloud requires secure storage confirmation and retries editor cleanup', async function() {
		this.timeout(30_000);
		const extension = await getExtension();
		await vscode.commands.executeCommand('workbench.action.closeAllEditors');
		await vscode.commands.executeCommand('observability-studio.stopObserver');
		const config = vscode.workspace.getConfiguration('observability-studio');
		const originalURL = config.get<string>('sharedObserverUrl');
		let storageSupported = false;
		let connected = false;
		let mutations = 0;
		let refreshes = 0;
		let nativeCleanupPending = false;
		let storageManaged = false;
		let removeFailure: 'before' | 'after' | undefined;
		let realm = 'us1';
		let enabled = false;
		let revision = 1;
		let cloudRevision = 1;
		let mutationFailure: { endpoint: string; phase: 'before' | 'after'; lost?: boolean; restarted?: boolean; logsChanged?: boolean } | undefined;
		const server = http.createServer(async (request, response) => {
			response.setHeader('Content-Type', 'application/json');
			response.setHeader('Connection', 'close');
			if (request.url === '/api/health') {
				response.end(JSON.stringify({ kind: 'obstudio', apiVersion: 'v1', version: String(extension.packageJSON.version) }));
				return;
			}
			if (request.method === 'POST') {
				const chunks: Buffer[] = [];
				for await (const chunk of request) {chunks.push(Buffer.from(chunk));}
				const body = JSON.parse(Buffer.concat(chunks).toString() || '{}') as { realm?: string; enabled?: boolean };
				const failure = mutationFailure?.endpoint === request.url ? mutationFailure : undefined;
				if (failure?.phase === 'before' || request.url === '/api/splunk/export/forget' && removeFailure === 'before') {
					if (failure?.restarted) { revision += 1; cloudRevision += 1; }
					if (failure?.logsChanged) { revision += 1; }
					if (failure?.lost) { request.socket.destroy(); return; }
					response.writeHead(500); response.end(JSON.stringify({ error: 'save failed before commit' })); return;
				}
				if (request.url === '/api/splunk/export/refresh') { refreshes += 1; nativeCleanupPending = false; }
				else {
					mutations += 1;
					storageManaged = true;
					revision += 1;
					cloudRevision += 1;
					if (request.url === '/api/splunk/export/forget') { connected = false; enabled = false; }
					else { connected = true; realm = body.realm ?? realm; enabled = body.enabled ?? enabled; }
				}
				if (failure?.phase === 'after') {
					if (failure.lost) {request.socket.destroy();}
					else { response.writeHead(500); response.end(JSON.stringify({ error: 'reply failed after commit' })); }
					return;
				}
				if (request.url === '/api/splunk/export/forget' && removeFailure === 'after') {
					nativeCleanupPending = true;
					response.writeHead(500); response.end(JSON.stringify({ error: 'credential cleanup is pending' })); return;
				}
			}
			response.end(JSON.stringify({
				connected, realm, cleanupPending: nativeCleanupPending, enabled,
				metrics: { configured: connected, enabled }, traces: { configured: connected, enabled },
				version: String(revision).padStart(43, 'V'), cloudVersion: String(cloudRevision).padStart(43, 'C'), ...(storageSupported ? { storageManaged } : {}),
			}));
		});
		await new Promise<void>(resolve => server.listen(0, '127.0.0.1', resolve));
		const address = server.address() as net.AddressInfo;
		const seed = () => vscode.commands.executeCommand('observability-studio.internal.seedCloudMigrationForTest', JSON.stringify({ realm: 'us1', accessToken: 'migration-test-token' }), false);
		const state = () => vscode.commands.executeCommand<{ hasToken: boolean; complete: boolean; enabled?: boolean; forgetPending?: boolean }>('observability-studio.internal.cloudMigrationStateForTest');
		const action = (action: string, payload?: Record<string, unknown>) => vscode.commands.executeCommand('observability-studio.internal.cloudActionForTest', action, payload);
		try {
			await setCloudTestURL(config, `http://127.0.0.1:${address.port}`);
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await seed();
			await assert.rejects(Promise.resolve(action('connect', { realm: 'us1', accessToken: 'test-token' })), /Update.*collector/);
			assert.equal(mutations, 0, 'unsupported collector must receive no connection mutation');
			assert.deepEqual(await state(), { hasToken: true, enabled: false, complete: false });
			storageSupported = true;
			await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', true, true);
			const saved = await action('connect', { realm: 'us1', accessToken: 'test-token' }) as { status: { cleanupPending?: boolean } };
			assert.equal(saved.status.cleanupPending, true);
			const pollStatus = async () => {
				const response = await vscode.commands.executeCommand<{ body: string }>('observability-studio.internal.hostRequestForTest', {
					type: 'obstudio.host.request', requestId: 'cleanup-status', request: { kind: 'http', method: 'GET', path: '/api/splunk/export' },
				});
				return JSON.parse(response!.body) as { cleanupPending?: boolean };
			};
			assert.equal((await pollStatus()).cleanupPending, true, 'polling must include editor-owned credential cleanup');
			assert.equal((await state())?.hasToken, true);
			assert.equal((await state())?.complete, false);
			assert.equal(await vscode.commands.executeCommand('observability-studio.internal.cloudCleanupPendingForTest'), true);
			await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', false);
			await action('initialize');
			assert.equal((await state())?.hasToken, false);
			assert.equal((await state())?.complete, true);
			assert.equal(await vscode.commands.executeCommand('observability-studio.internal.cloudCleanupPendingForTest'), false);
			assert.equal(mutations, 1, 'editor cleanup must not mutate the shared collector');
			assert.equal((await pollStatus()).cleanupPending, false);
			assert.equal(refreshes, 0, 'automatic shared initialization must stay read-only');
			nativeCleanupPending = true;
			await action('initialize');
			assert.equal((await pollStatus()).cleanupPending, true);
			assert.equal(refreshes, 0);
			await vscode.commands.executeCommand('observability-studio.internal.hostRequestForTest', {
				type: 'obstudio.host.request', requestId: 'cleanup-retry', request: { kind: 'cloud', action: 'refresh', payload: { expectedVersion: 'V'.repeat(43) } },
			});
			assert.equal(refreshes, 1, 'explicit retry must call the shared collector refresh endpoint');
			assert.equal((await pollStatus()).cleanupPending, false);
            await seed();
            removeFailure = 'before';
            await assert.rejects(Promise.resolve(action('forget')), /save failed before commit/);
            assert.equal((await state())?.hasToken, true, 'uncommitted removal must retain the IDE credential');
            assert.equal((await state())?.complete, false);
            removeFailure = 'after';
            const removed = await action('forget') as {status: {connected: boolean; cleanupPending: boolean}};
            assert.equal(removed.status.connected, false);
            assert.equal(removed.status.cleanupPending, true);
            assert.equal((await state())?.hasToken, false, 'confirmed removal must forget the IDE credential even while native cleanup is pending');
            assert.equal((await state())?.complete, true, 'changing collectors must not import a removed connection');

			removeFailure = undefined;
			for (const operation of ['connect', 'set-enabled', 'refresh'] as const) {
				const endpoint = operation === 'connect' ? '/api/splunk/export' : `/api/splunk/export/${operation === 'set-enabled' ? 'enabled' : operation}`;
				for (const lost of [false, true]) {
					connected = operation !== 'connect';
					enabled = false;
					storageManaged = true;
					await seed();
					mutationFailure = { endpoint, phase: 'after', lost };
					if (operation === 'refresh') {
						await assert.rejects(Promise.resolve(action(operation)), /reply failed after commit|outcome is unknown/);
					} else {
						const result = await action(operation, { realm: 'us1', accessToken: 'test-token', enabled: true }) as { status: { connected: boolean } };
						assert.equal(result.status.connected, true, `${operation} must reconcile the committed connection`);
					}
					assert.equal((await state())?.hasToken, false, `${operation} must clean the editor credential after a ${lost ? 'lost response' : '500'}`);
					assert.equal((await state())?.complete, true);
				}
			}
			for (const operation of ['connect', 'set-enabled', 'refresh'] as const) {
				connected = operation !== 'connect';
				enabled = false;
				await seed();
				mutationFailure = { endpoint: operation === 'connect' ? '/api/splunk/export' : `/api/splunk/export/${operation === 'refresh' ? 'refresh' : 'enabled'}`, phase: 'before' };
				await assert.rejects(Promise.resolve(action(operation, { realm: 'us1', accessToken: 'test-token', enabled: true })), /save failed before commit/);
				assert.equal((await state())?.hasToken, operation !== 'refresh', `${operation} must preserve source ownership while reporting its failure`);
			}

			connected = true;
			realm = 'us1';
			storageManaged = true;
			await seed();
			mutationFailure = { endpoint: '/api/splunk/export', phase: 'before', lost: true, restarted: true };
			await assert.rejects(Promise.resolve(action('connect', { realm: 'us1', accessToken: 'replacement-token' })), /outcome is unknown/);
			assert.equal((await state())?.hasToken, true, 'a restarted collector cannot confirm an unacknowledged token replacement');
			assert.equal((await state())?.complete, false);
			await seed();
			mutationFailure = { endpoint: '/api/splunk/export', phase: 'before', logsChanged: true };
			await assert.rejects(Promise.resolve(action('connect', { realm: 'us1', accessToken: 'test-token' })), /save failed before commit/);
			assert.equal((await state())?.hasToken, true, 'a logs-only version change cannot confirm a Cloud credential save');
			mutationFailure = undefined;

			await seed();
			await new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve()));
			await assert.rejects(Promise.resolve(action('forget')), error => {
				assert.equal((error as { code?: string }).code, 'request_not_sent');
				return true;
			});
			assert.equal((await state())?.hasToken, true);
			assert.equal((await state())?.forgetPending, undefined, 'a refused connection must not retain Forget intent');
			await new Promise<void>(resolve => server.listen(address.port, '127.0.0.1', resolve));
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await seed();
			await assert.rejects(Promise.resolve(action('forget')), /is not running/);
			assert.equal((await state())?.hasToken, true);
			assert.equal((await state())?.forgetPending, undefined, 'a stopped observer must not retain Forget intent');

		} finally {
			await vscode.commands.executeCommand('observability-studio.internal.failCloudCleanupForTest', false);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await setCloudTestURL(config, originalURL);
			if (server.listening) {await new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve()));}
		}
	});

	test('logs mutations use the storage deadline and report unknown delivery without blocking reads', async function() {
		this.timeout(30_000);
		const extension = await getExtension();
		await vscode.commands.executeCommand('observability-studio.stopObserver');
		const config = vscode.workspace.getConfiguration('observability-studio');
		const originalURL = config.get<string>('sharedObserverUrl');
		const originalTimeout = http.ClientRequest.prototype.setTimeout;
		const deadlines: {path: string; timeout: number}[] = [];
		let mutations = 0;
		const server = http.createServer((request, response) => {
			response.setHeader('Content-Type', 'application/json');
			response.setHeader('Connection', 'close');
			if (request.url === '/api/health') {
				response.end(JSON.stringify({kind: 'obstudio', apiVersion: 'v1', version: String(extension.packageJSON.version)}));
			} else if (request.url === '/api/splunk/logs' && request.method === 'POST') {
				request.resume();
				request.on('end', () => {
					mutations += 1;
					if (mutations === 1) { response.end('{}'); }
					else { request.socket.destroy(); }
				});
			} else {
				response.end(JSON.stringify({connected: false, storageManaged: false, enabled: false, metrics: {configured: false}, traces: {configured: false}, version: 'V'.repeat(43)}));
			}
		});
		await new Promise<void>(resolve => server.listen(0, '127.0.0.1', resolve));
		const address = server.address() as net.AddressInfo;
		try {
			await setCloudTestURL(config, `http://127.0.0.1:${address.port}`);
			await vscode.commands.executeCommand('observability-studio.startObserver');
			http.ClientRequest.prototype.setTimeout = function(timeout: number, callback?: () => void): http.ClientRequest {
				if (this.path === '/api/splunk/logs' || this.path === '/api/query/stats') { deadlines.push({path: this.path, timeout}); }
				return originalTimeout.call(this, timeout, callback);
			};
			const request = (method: 'GET' | 'POST', path: string) => vscode.commands.executeCommand<{status: number}>('observability-studio.internal.hostRequestForTest', {
				type: 'obstudio.host.request', requestId: 'logs-deadline', request: {kind: 'http', method, path, ...(method === 'POST' ? {body: '{}'} : {})},
			});
			assert.equal((await request('POST', '/api/splunk/logs'))?.status, 200);
			await assert.rejects(Promise.resolve(request('POST', '/api/splunk/logs')), /logs request outcome is unknown/);
			assert.equal((await request('GET', '/api/query/stats'))?.status, 200);
			assert.deepEqual(deadlines, [{path: '/api/splunk/logs', timeout: logsMutationTimeoutMs}, {path: '/api/splunk/logs', timeout: logsMutationTimeoutMs}, {path: '/api/query/stats', timeout: 15_000}]);
			await new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve()));
			await assert.rejects(Promise.resolve(request('POST', '/api/splunk/logs')), error => {
				assert.equal((error as {code?: string}).code, 'request_not_sent');
				assert.equal((error as {retrySafe?: boolean}).retrySafe, true);
				return true;
			});
			assert.equal(mutations, 2, 'a refused connection must not reach the mutation handler');
			await new Promise<void>(resolve => server.listen(address.port, '127.0.0.1', resolve));
			assert.equal((await request('GET', '/api/query/stats'))?.status, 200);

		} finally {
			http.ClientRequest.prototype.setTimeout = originalTimeout;
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await setCloudTestURL(config, originalURL);
			if (server.listening) {await new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve()));}
		}
	});

	test('fresh install starts its bundled Splunk Observability Studio with credential-free Cloud controls', async function () {
		this.timeout(45_000);
		if (process.platform === 'win32') {
			this.skip();
		}

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');

		const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', 'obstudio');
		const currentBackendContents = fs.readFileSync(currentBackendPath);
		const currentBackendMode = fs.statSync(currentBackendPath).mode;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-fresh-home-'));
		const statePath = path.join(tempHome, '.obstudio', 'shared-observer.json');
		const observerPorts = await resolveSharedObserverPorts({});
		const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;

		try {
			process.env.HOME = tempHome;
			process.env.USERPROFILE = tempHome;
			process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
			await vscode.commands.executeCommand(
				'observability-studio.internal.setObserverOtlpPortsForTest',
				{ grpc: observerPorts.grpc, http: observerPorts.http },
			);
			writeObserverProcessFixture(
				currentBackendPath,
				String(extension.packageJSON.version),
				{ legacyBearerAuth: false },
			);
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);
			await vscode.commands.executeCommand('observability-studio.startObserver');

			const state = await vscode.commands.executeCommand<RuntimeState>(
				'observability-studio.internal.getRuntimeState',
			);
			assert.equal(state.sharedMode, false);
			assert.equal(state.observerUrl, baseUrl);
			const currentHealth = await fetchJson(`${baseUrl}/api/health`);
			assert.equal(currentHealth.owner, 'vscode-extension');
			assert.equal(currentHealth.mode, 'managed');
			const response = await vscode.commands.executeCommand<{
				freeAccount?: { intakeAcknowledged?: boolean };
			}>('observability-studio.internal.createFreeAccountForTest');
			assert.equal(response?.freeAccount?.intakeAcknowledged, true);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
			fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
			fs.chmodSync(currentBackendPath, currentBackendMode);
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			cleanupTempDir(tempHome);
		}
	});

	test('stale state with a dead Splunk Observability Studio PID does not block managed startup', async function () {
		this.timeout(45_000);
		if (process.platform === 'win32') {
			this.skip();
		}

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');

		const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', 'obstudio');
		const currentBackendContents = fs.readFileSync(currentBackendPath);
		const currentBackendMode = fs.statSync(currentBackendPath).mode;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-dead-pid-home-'));
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const observerPorts = await resolveSharedObserverPorts({});
		const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
		const stalePID = 2_147_483_647;
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;

		try {
			process.env.HOME = tempHome;
			process.env.USERPROFILE = tempHome;
			process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
			await vscode.commands.executeCommand(
				'observability-studio.internal.setObserverOtlpPortsForTest',
				{ grpc: observerPorts.grpc, http: observerPorts.http },
			);
			writeObserverProcessFixture(
				currentBackendPath,
				String(extension.packageJSON.version),
				{ legacyBearerAuth: false },
			);
			fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
			fs.writeFileSync(statePath, JSON.stringify({
				baseUrl,
				healthUrl: `${baseUrl}/api/health`,
				mcpUrl: `${baseUrl}/mcp`,
				pid: stalePID,
				updatedAt: new Date(0).toISOString(),
			}), { mode: 0o600 });
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);

			await vscode.commands.executeCommand('observability-studio.openObserver');
			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
					'observability-studio.internal.getRuntimeState',
				)),
				(value) => Boolean(value?.observerPort === observerPorts.ui && value.observerUrl === baseUrl),
				20_000,
			);
			assert.equal(state.sharedMode, false);
			const currentHealth = await fetchJson(`${baseUrl}/api/health`);
			assert.equal(currentHealth.version, String(extension.packageJSON.version));
			const response = await vscode.commands.executeCommand<{
				freeAccount?: { intakeAcknowledged?: boolean };
			}>('observability-studio.internal.createFreeAccountForTest');
			assert.equal(response?.freeAccount?.intakeAcknowledged, true);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
			fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
			fs.chmodSync(currentBackendPath, currentBackendMode);
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			cleanupTempDir(tempHome);
		}
	});

	test('reload survives half-closed, transient-health, and undiscoverable outgoing extension observers', async function () {
		this.timeout(45_000);
		if (process.platform === 'win32') {
			this.skip();
		}

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-reload-handoff-home-'));
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const readyHealthFailureGatePath = path.join(tempHome, 'fail-ready-observer-health');
		const readyShutdownGatePath = path.join(tempHome, 'allow-ready-observer-shutdown');
		const priorExitGatePath = path.join(tempHome, 'allow-prior-observer-exit');
		const observerPorts = await resolveSharedObserverPorts({});
		const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
		const priorBackendPath = path.join(tempHome, 'prior-extension', 'dist', 'observer', 'obstudio');
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		let priorProcess: cp.ChildProcess | undefined;

		try {
			process.env.HOME = tempHome;
			process.env.USERPROFILE = tempHome;
			process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
			await vscode.commands.executeCommand(
				'observability-studio.internal.setObserverOtlpPortsForTest',
				{ grpc: observerPorts.grpc, http: observerPorts.http },
			);
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);
			// Configuration updates restart the observer. Settle and stop that work before
			// constructing the prior-host shutdown window under test.
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			writeNativeLegacyObserverProcessFixture(
				priorBackendPath,
				String(extension.packageJSON.version),
				{ postOtlpShutdownGatePath: priorExitGatePath, shutdownDelayMs: 5_200 },
			);
			priorProcess = cp.spawn(priorBackendPath, [], {
				env: {
					...process.env,
					HOST: '127.0.0.1',
					OBSTUDIO_MODE: 'managed',
					OBSTUDIO_OWNER: 'vscode-extension',
					OTLP_GRPC_PORT: String(observerPorts.grpc),
					OTLP_HTTP_PORT: String(observerPorts.http),
					PORT: String(observerPorts.ui),
				},
				stdio: 'pipe',
			});
			await waitForHttpOrExit(`${baseUrl}/api/health`, priorProcess, 10_000);

			fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
			fs.writeFileSync(statePath, JSON.stringify({
				baseUrl,
				healthUrl: `${baseUrl}/api/health`,
				mcpUrl: `${baseUrl}/mcp`,
				pid: priorProcess.pid,
				// This is process-start time, not handoff time. A reload must still work
				// after the outgoing Observer has been running for a long time.
				updatedAt: new Date(0).toISOString(),
			}), { mode: 0o600 });

			assert.equal(priorProcess.kill('SIGTERM'), true);
			await waitFor(
				async () => {
					const uiUnavailable = await requestStatus(`${baseUrl}/api/health`, 'GET').then(
						() => false,
						() => true,
					);
					const otlpHttpAvailable = await requestStatus(
						`http://127.0.0.1:${observerPorts.http}`,
						'GET',
					).then(
						(status) => status === 204,
						() => false,
					);
					return uiUnavailable
						&& otlpHttpAvailable
						&& priorProcess?.exitCode === null
						&& priorProcess.signalCode === null;
				},
				(value) => value,
				5_000,
			);

			// One start must bridge the prior host's half-shutdown state. A second
			// command would mask the regression after the old process exits.
			await vscode.commands.executeCommand('observability-studio.startObserver');
			const state = await vscode.commands.executeCommand<RuntimeState>(
				'observability-studio.internal.getRuntimeState',
			);
			assert.equal(state.observerUrl, baseUrl, JSON.stringify(state));
			assert.equal(state.observerPort, observerPorts.ui);
			assert.equal(state.sharedMode, false);
			assert.doesNotMatch(state.statusBarText ?? '', /^\$\(error\)/);

			const currentHealth = await fetchJson(`${baseUrl}/api/health`);
			assert.equal(currentHealth.version, String(extension.packageJSON.version));
			assert.equal(currentHealth.owner, 'vscode-extension');
			assert.equal(currentHealth.mode, 'managed');
			assert.equal(priorProcess.exitCode, null, 'startup should proceed once ports are free, before old process exit');
			assert.equal(priorProcess.signalCode, null, 'the old PID must still be alive after releasing its listeners');
			fs.writeFileSync(priorExitGatePath, '', { mode: 0o600 });

			await waitFor(
				() => Promise.resolve(
					priorProcess !== undefined
					&& (priorProcess.exitCode !== null || priorProcess.signalCode !== null),
				),
				(value) => value,
				7_000,
			);
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			const readyPriorBackendPath = path.join(tempHome, 'ready-prior-extension', 'dist', 'observer', 'obstudio');
			writeNativeLegacyObserverProcessFixture(
				readyPriorBackendPath,
				String(extension.packageJSON.version),
				{
					healthFailureGatePath: readyHealthFailureGatePath,
					shutdownDelayMs: 1_200,
					shutdownStartGatePath: readyShutdownGatePath,
				},
			);
			priorProcess = cp.spawn(readyPriorBackendPath, [], {
				env: {
					...process.env,
					HOST: '127.0.0.1',
					OBSTUDIO_MODE: 'managed',
					OBSTUDIO_OWNER: 'vscode-extension',
					OTLP_GRPC_PORT: String(observerPorts.grpc),
					OTLP_HTTP_PORT: String(observerPorts.http),
					PORT: String(observerPorts.ui),
				},
				stdio: 'pipe',
			});
			await waitForHttpOrExit(`${baseUrl}/api/health`, priorProcess, 10_000);
			// Shared-state publication is intentionally non-fatal in the Observer.
			// The incoming host must still recognize a live extension-owned service,
			// survive transient health failures, and recover after it shuts down.
			fs.rmSync(statePath, { force: true });
			assert.equal(priorProcess.kill('SIGTERM'), true);
			fs.writeFileSync(readyHealthFailureGatePath, '', { mode: 0o600 });
			const restoreReadyHealth = setTimeout(
				() => fs.rmSync(readyHealthFailureGatePath, { force: true }),
				1_200,
			);
			try {
				await vscode.commands.executeCommand('observability-studio.startObserver');
			} finally {
				clearTimeout(restoreReadyHealth);
				fs.rmSync(readyHealthFailureGatePath, { force: true });
			}
			const provisionalState = await vscode.commands.executeCommand<RuntimeState>(
				'observability-studio.internal.getRuntimeState',
			);
			assert.equal(provisionalState.sharedMode, true, 'the first ready probe should reuse the outgoing process provisionally');
			assert.equal(priorProcess.exitCode, null);
			assert.equal(priorProcess.signalCode, null);

			fs.writeFileSync(readyHealthFailureGatePath, '', { mode: 0o600 });
			await new Promise<void>((resolve) => setTimeout(resolve, 1_200));
			const transientFailureState = await vscode.commands.executeCommand<RuntimeState>(
				'observability-studio.internal.getRuntimeState',
			);
			assert.equal(transientFailureState.sharedMode, true, 'health failures alone must not trigger replacement');
			assert.doesNotMatch(transientFailureState.statusBarText ?? '', /^\$\(error\)/);
			assert.equal(priorProcess.exitCode, null);
			assert.equal(priorProcess.signalCode, null);
			fs.rmSync(readyHealthFailureGatePath, { force: true });
			await waitForHttpOrExit(`${baseUrl}/api/health`, priorProcess, 2_000);
			await vscode.commands.executeCommand(
				'observability-studio.internal.holdCloudLifecycleForHandoffTest',
			);
			const shutdownReleasedAt = Date.now();
			fs.writeFileSync(readyShutdownGatePath, '', { mode: 0o600 });

			const recoveredState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
					'observability-studio.internal.getRuntimeState',
				)),
				(value) => Boolean(
					value
					&& value.observerPort === observerPorts.ui
					&& value.observerUrl === baseUrl
					&& !value.sharedMode,
				),
				15_000,
			);
			assert.ok(
				Date.now() - shutdownReleasedAt >= 6_500,
				'recovery must wait for the queued Cloud operation beyond the original handoff deadline',
			);
			assert.equal(recoveredState.observerPort, observerPorts.ui);
			const recoveredHealth = await fetchJson(`${baseUrl}/api/health`);
			assert.equal(recoveredHealth.version, String(extension.packageJSON.version));
			assert.equal(recoveredHealth.owner, 'vscode-extension');
			assert.equal(recoveredHealth.mode, 'managed');
		} finally {
			if (
				priorProcess !== undefined
				&& priorProcess.exitCode === null
				&& priorProcess.signalCode === null
			) {
				const priorExit = new Promise<void>((resolve) => priorProcess?.once('exit', () => resolve()));
				priorProcess.kill('SIGKILL');
				await Promise.race([
					priorExit,
					new Promise<void>((resolve) => setTimeout(resolve, 2_000)),
				]);
			}
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			cleanupTempDir(tempHome);
		}
	});

	for (const legacyVersion of ['0.0.18', '0.0.20'] as const) {
		test(`upgrade automatically replaces a pre-marker v${legacyVersion} extension Splunk Observability Studio`, async function () {
			this.timeout(45_000);

			const extension = await getExtension();
			const config = vscode.workspace.getConfiguration('observability-studio');
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			const observerBinaryName = process.platform === 'win32' ? 'obstudio.exe' : 'obstudio';
			const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', observerBinaryName);
			const currentBackendContents = fs.readFileSync(currentBackendPath);
			const currentBackendMode = fs.statSync(currentBackendPath).mode;
			const legacyExtensionPath = path.join(
				path.dirname(extension.extensionPath),
				`splunk.observability-studio-${legacyVersion}`,
			);
			const legacyBackendPath = path.join(legacyExtensionPath, 'dist', 'observer', observerBinaryName);
			const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-upgrade-home-'));
			const legacyHome = fs.mkdtempSync(path.join(os.tmpdir(), `obstudio-v${legacyVersion.replaceAll('.', '')}-home-`));
			const stateDir = path.join(tempHome, '.obstudio');
			const statePath = path.join(stateDir, 'shared-observer.json');
			const controlToken = crypto.randomBytes(32).toString('base64url');
			const observerPorts = await resolveSharedObserverPorts({});
			const managedPort = observerPorts.ui;
			const baseUrl = `http://127.0.0.1:${managedPort}`;
			const originalHome = process.env.HOME;
			const originalUserProfile = process.env.USERPROFILE;
			const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			const unrelatedObserver = await startDiscoverableSharedObserver(0);
			let legacyProcess: cp.ChildProcess | undefined;

			try {
				await waitFor(
					async () => {
						try {
							await vscode.commands.executeCommand(
								'observability-studio.internal.setObserverOtlpPortsForTest',
								{ grpc: observerPorts.grpc, http: observerPorts.http },
							);
							return true;
						} catch {
							await vscode.commands.executeCommand('observability-studio.stopObserver');
							return false;
						}
					},
					(value) => value,
					10_000,
				);
				assert.equal(fs.existsSync(legacyExtensionPath), false, 'legacy fixture path should be unused');
				writeObserverProcessFixture(
					currentBackendPath,
					String(extension.packageJSON.version),
					{ legacyBearerAuth: false },
				);
				const exactLegacyBinary = process.env[
					legacyVersion === '0.0.18' ? 'OBSTUDIO_V018_BINARY_PATH' : 'OBSTUDIO_V020_BINARY_PATH'
				]?.trim();
				if (process.env.CI) {
					assert.ok(exactLegacyBinary, `CI must provide the exact v${legacyVersion} Splunk Observability Studio binary`);
				}
				if (exactLegacyBinary) {
					fs.mkdirSync(path.dirname(legacyBackendPath), { recursive: true });
					fs.copyFileSync(exactLegacyBinary, legacyBackendPath);
					fs.chmodSync(legacyBackendPath, 0o755);
				} else {
					writeNativeLegacyObserverProcessFixture(legacyBackendPath, legacyVersion);
				}
				fs.writeFileSync(path.join(legacyExtensionPath, 'package.json'), JSON.stringify({
					name: 'observability-studio',
					publisher: 'Splunk',
					version: legacyVersion,
				}));

				legacyProcess = cp.spawn(legacyBackendPath, [], {
					env: {
						...process.env,
						HOME: legacyHome,
						HOST: '127.0.0.1',
						OBSTUDIO_CONTROL_TOKEN: controlToken,
						OTLP_GRPC_PORT: String(observerPorts.grpc),
						OTLP_HTTP_PORT: String(observerPorts.http),
						PORT: String(managedPort),
						USERPROFILE: legacyHome,
					},
					stdio: 'pipe',
				});
				await waitForHttpOrExit(`${baseUrl}/api/health`, legacyProcess, 10_000);
				const legacyHealth = await fetchJson(`${baseUrl}/api/health`);
				assert.equal(legacyHealth.version, legacyVersion);
				assert.equal(legacyHealth.owner, 'cli');
				assert.equal(legacyHealth.mode, 'standalone');
				assert.equal(
					await requestStatus(`${baseUrl}/api/splunk/export/refresh`, 'POST'),
					401,
					`v${legacyVersion} reproduces the protected Cloud refresh`,
				);
				assert.equal(
					await requestStatus(`${baseUrl}/api/splunk/free-account`, 'POST'),
					legacyVersion === '0.0.18' ? 405 : 401,
					legacyVersion === '0.0.18'
						? 'v0.0.18 reproduces the missing Free Edition signup endpoint'
						: 'v0.0.20 reproduces the protected Free Edition signup endpoint',
				);

				process.env.HOME = tempHome;
				process.env.USERPROFILE = tempHome;
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
				fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
				fs.writeFileSync(statePath, JSON.stringify({
					baseUrl,
					controlToken,
					healthUrl: `${baseUrl}/api/health`,
					mcpUrl: `${baseUrl}/mcp`,
					...(legacyVersion === '0.0.20' ? { pid: legacyProcess.pid } : {}),
					updatedAt: new Date(0).toISOString(),
				}), { mode: 0o600 });

				await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', managedPort);
				await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
				await vscode.commands.executeCommand('observability-studio.openObserver');

				const upgradedState = await waitFor(
					() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
						'observability-studio.internal.getRuntimeState',
					)),
					(value) => Boolean(
						value
							&& value.observerPort === managedPort
							&& value.observerUrl === baseUrl
							&& !value.sharedMode,
					),
					20_000,
				);
				assert.equal(upgradedState.sharedMode, false);
				await waitFor(
					() => Promise.resolve(legacyProcess?.exitCode),
					(exitCode) => exitCode !== null && exitCode !== undefined,
					5_000,
				);
				legacyProcess = undefined;
				const unrelatedHealth = await fetchJson(`${unrelatedObserver.baseUrl}/api/health`);
				assert.equal(unrelatedHealth.kind, 'obstudio', 'a Splunk Observability Studio instance on another port must remain running');

				const currentHealth = await fetchJson(`${baseUrl}/api/health`);
				assert.equal(currentHealth.version, String(extension.packageJSON.version));
				assert.equal(currentHealth.owner, 'vscode-extension');
				assert.equal(currentHealth.mode, 'managed');

				const response = await vscode.commands.executeCommand<{
					freeAccount?: { intakeAcknowledged?: boolean };
				}>('observability-studio.internal.createFreeAccountForTest');
				assert.equal(response?.freeAccount?.intakeAcknowledged, true);
			} finally {
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				await waitFor(
					async () => {
						try {
							await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
							return true;
						} catch {
							await vscode.commands.executeCommand('observability-studio.stopObserver');
							return false;
						}
					},
					(value) => value,
					10_000,
				);
				if (legacyProcess !== undefined) {
					await terminateChild(legacyProcess);
				}
				fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
				fs.chmodSync(currentBackendPath, currentBackendMode);
				process.env.HOME = originalHome;
				process.env.USERPROFILE = originalUserProfile;
				if (originalSharedObserverStatePath === undefined) {
					delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
				} else {
					process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
				}
				await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
				cleanupTempDir(legacyExtensionPath);
				cleanupTempDir(tempHome);
				cleanupTempDir(legacyHome);
				await unrelatedObserver.dispose();
			}
		});

		test(`upgrade automatically replaces a CLI-started v${legacyVersion} Splunk Observability Studio on the managed port`, async function () {
			this.timeout(45_000);

			const extension = await getExtension();
			const config = vscode.workspace.getConfiguration('observability-studio');
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			const observerBinaryName = process.platform === 'win32' ? 'obstudio.exe' : 'obstudio';
			const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', observerBinaryName);
			const currentBackendContents = fs.readFileSync(currentBackendPath);
			const currentBackendMode = fs.statSync(currentBackendPath).mode;
			const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-cli-upgrade-home-'));
			const legacyHome = fs.mkdtempSync(path.join(os.tmpdir(), `obstudio-cli-v${legacyVersion.replaceAll('.', '')}-home-`));
			const legacyBackendPath = path.join(tempHome, 'cli', observerBinaryName);
			const stateDir = path.join(tempHome, '.obstudio');
			const statePath = path.join(stateDir, 'shared-observer.json');
			const observerPorts = await resolveSharedObserverPorts({});
			const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
			const originalHome = process.env.HOME;
			const originalUserProfile = process.env.USERPROFILE;
			const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			let legacyProcess: cp.ChildProcess | undefined;

			try {
				await waitFor(
					async () => {
						try {
							await vscode.commands.executeCommand(
								'observability-studio.internal.setObserverOtlpPortsForTest',
								{ grpc: observerPorts.grpc, http: observerPorts.http },
							);
							return true;
						} catch {
							await vscode.commands.executeCommand('observability-studio.stopObserver');
							return false;
						}
					},
					(value) => value,
					10_000,
				);
				writeObserverProcessFixture(
					currentBackendPath,
					String(extension.packageJSON.version),
					{ legacyBearerAuth: false },
				);
				const exactLegacyBinary = process.env[
					legacyVersion === '0.0.18' ? 'OBSTUDIO_V018_BINARY_PATH' : 'OBSTUDIO_V020_BINARY_PATH'
				]?.trim();
				if (process.env.CI) {
					assert.ok(exactLegacyBinary, `CI must provide the exact v${legacyVersion} Splunk Observability Studio binary`);
				}
				if (exactLegacyBinary) {
					fs.mkdirSync(path.dirname(legacyBackendPath), { recursive: true });
					fs.copyFileSync(exactLegacyBinary, legacyBackendPath);
					fs.chmodSync(legacyBackendPath, 0o755);
				} else {
					writeNativeLegacyObserverProcessFixture(legacyBackendPath, legacyVersion);
				}

				legacyProcess = cp.spawn(legacyBackendPath, [], {
					env: {
						...process.env,
						HOME: legacyHome,
						HOST: '127.0.0.1',
						OBSTUDIO_CONTROL_TOKEN: crypto.randomBytes(32).toString('base64url'),
						OTLP_GRPC_PORT: String(observerPorts.grpc),
						OTLP_HTTP_PORT: String(observerPorts.http),
						PORT: String(observerPorts.ui),
						USERPROFILE: legacyHome,
					},
					stdio: 'pipe',
				});
				await waitForHttpOrExit(`${baseUrl}/api/health`, legacyProcess, 10_000);
				const legacyHealth = await fetchJson(`${baseUrl}/api/health`);
				assert.equal(legacyHealth.version, legacyVersion);
				assert.equal(await requestStatus(`${baseUrl}/api/splunk/export/refresh`, 'POST'), 401);
				assert.equal(
					await requestStatus(`${baseUrl}/api/splunk/free-account`, 'POST'),
					legacyVersion === '0.0.18' ? 405 : 401,
				);

				process.env.HOME = tempHome;
				process.env.USERPROFILE = tempHome;
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
				fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
				fs.writeFileSync(statePath, JSON.stringify({
					baseUrl,
					healthUrl: `${baseUrl}/api/health`,
					mcpUrl: `${baseUrl}/mcp`,
					pid: legacyProcess.pid,
					updatedAt: new Date().toISOString(),
				}), { mode: 0o600 });

				await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);
				await vscode.commands.executeCommand('observability-studio.openObserver');

				const upgradedState = await waitFor(
					() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
						'observability-studio.internal.getRuntimeState',
					)),
					(value) => Boolean(
						value
							&& value.observerPort === observerPorts.ui
							&& value.observerUrl === baseUrl
							&& !value.sharedMode,
					),
					20_000,
				);
				assert.equal(upgradedState.sharedMode, false);
				await waitFor(
					() => Promise.resolve(legacyProcess?.exitCode),
					(exitCode) => exitCode !== null && exitCode !== undefined,
					5_000,
				);
				legacyProcess = undefined;
				const currentHealth = await fetchJson(`${baseUrl}/api/health`);
				assert.equal(currentHealth.version, String(extension.packageJSON.version));
				assert.equal(currentHealth.owner, 'vscode-extension');
				assert.equal(currentHealth.mode, 'managed');
				const response = await vscode.commands.executeCommand<{
					freeAccount?: { intakeAcknowledged?: boolean };
				}>('observability-studio.internal.createFreeAccountForTest');
				assert.equal(response?.freeAccount?.intakeAcknowledged, true);
			} finally {
				if (legacyProcess !== undefined) {
					await terminateChild(legacyProcess);
				}
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				await waitFor(
					async () => {
						try {
							await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
							return true;
						} catch {
							await vscode.commands.executeCommand('observability-studio.stopObserver');
							return false;
						}
					},
					(value) => value,
					10_000,
				);
				fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
				fs.chmodSync(currentBackendPath, currentBackendMode);
				process.env.HOME = originalHome;
				process.env.USERPROFILE = originalUserProfile;
				if (originalSharedObserverStatePath === undefined) {
					delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
				} else {
					process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
				}
				await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
				cleanupTempDir(tempHome);
				cleanupTempDir(legacyHome);
			}
		});
	}

	test('upgrade continues when a verified legacy Splunk Observability Studio vacates the managed port during retirement', async function () {
		this.timeout(45_000);

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');

		const observerPorts = await resolveSharedObserverPorts({});
		const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-vacated-port-home-'));
		const legacyHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-vacated-port-legacy-home-'));
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const vacatePath = path.join(tempHome, 'vacate-observer');
		const observerBinaryName = process.platform === 'win32' ? 'obstudio.exe' : 'obstudio';
		const legacyBackendPath = path.join(tempHome, 'legacy-observer', observerBinaryName);
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		let legacyProcess: cp.ChildProcess | undefined;

		try {
			await waitFor(
				async () => {
					try {
						await vscode.commands.executeCommand(
							'observability-studio.internal.setObserverOtlpPortsForTest',
							{ grpc: observerPorts.grpc, http: observerPorts.http },
						);
						return true;
					} catch {
						await vscode.commands.executeCommand('observability-studio.stopObserver');
						return false;
					}
				},
				(value) => value,
				10_000,
			);
			writeNativeLegacyObserverProcessFixture(
				legacyBackendPath,
				'0.0.20',
				{ vacateWhenFileExists: vacatePath },
			);
			legacyProcess = cp.spawn(legacyBackendPath, [], {
				env: {
					...process.env,
					HOME: legacyHome,
					HOST: '127.0.0.1',
					OTLP_GRPC_PORT: String(observerPorts.grpc),
					OTLP_HTTP_PORT: String(observerPorts.http),
					PORT: String(observerPorts.ui),
					USERPROFILE: legacyHome,
				},
				stdio: 'pipe',
			});
			await waitForHttpOrExit(`${baseUrl}/api/health`, legacyProcess, 10_000);
			fs.writeFileSync(vacatePath, 'vacate', { mode: 0o600 });

			process.env.HOME = tempHome;
			process.env.USERPROFILE = tempHome;
			process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
			fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
			fs.writeFileSync(statePath, JSON.stringify({
				baseUrl,
				healthUrl: `${baseUrl}/api/health`,
				mcpUrl: `${baseUrl}/mcp`,
				pid: legacyProcess.pid,
				updatedAt: new Date().toISOString(),
			}), { mode: 0o600 });
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);
			await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
			await vscode.commands.executeCommand('observability-studio.openObserver');

			const upgradedState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
					'observability-studio.internal.getRuntimeState',
				)),
				(value) => Boolean(
					value
						&& value.observerPort === observerPorts.ui
						&& value.observerUrl === baseUrl
						&& !value.sharedMode,
				),
				20_000,
			);
			assert.equal(upgradedState.sharedMode, false);
			const legacyPid = legacyProcess.pid;
			assert.ok(legacyPid !== undefined, 'the legacy Splunk Observability Studio should have a process ID');
			assert.equal(
				legacyProcess.exitCode,
				null,
				'the extension should continue once the legacy process no longer owns any managed ports',
			);
			assert.equal(
				legacyProcess.signalCode,
				null,
				'the extension must not terminate the legacy process after it vacates the managed ports',
			);
			assert.doesNotThrow(
				() => process.kill(legacyPid, 0),
				'the legacy process should remain alive after relinquishing the managed ports',
			);
			const currentHealth = await fetchJson(`${baseUrl}/api/health`);
			assert.equal(currentHealth.version, String(extension.packageJSON.version));
			assert.equal(currentHealth.owner, 'vscode-extension');
			assert.equal(currentHealth.mode, 'managed');
		} finally {
			if (legacyProcess !== undefined) {
				await terminateChild(legacyProcess);
			}
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await waitFor(
				async () => {
					try {
						await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
						return true;
					} catch {
						await vscode.commands.executeCommand('observability-studio.stopObserver');
						return false;
					}
				},
				(value) => value,
				10_000,
			);
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			cleanupTempDir(tempHome);
			cleanupTempDir(legacyHome);
		}
	});

	test('upgrade ignores an outdated CLI Splunk Observability Studio on another port and enables Cloud on the managed port', async function () {
		this.timeout(45_000);

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');

		const observerBinaryName = process.platform === 'win32' ? 'obstudio.exe' : 'obstudio';
		const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', observerBinaryName);
		const currentBackendContents = fs.readFileSync(currentBackendPath);
		const currentBackendMode = fs.statSync(currentBackendPath).mode;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-other-port-upgrade-home-'));
		const legacyHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-other-port-v020-home-'));
		const legacyBackendPath = path.join(tempHome, 'cli', observerBinaryName);
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const legacyPorts = await resolveSharedObserverPorts({});
		const legacyBaseUrl = `http://127.0.0.1:${legacyPorts.ui}`;
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		let legacyProcess: cp.ChildProcess | undefined;

		try {
			writeNativeLegacyObserverProcessFixture(
				currentBackendPath,
				String(extension.packageJSON.version),
				{ currentBackend: true },
			);
			const exactLegacyBinary = process.env.OBSTUDIO_V020_BINARY_PATH?.trim();
			if (process.env.CI) {
				assert.ok(exactLegacyBinary, 'CI must provide the exact v0.0.20 Splunk Observability Studio binary');
			}
			if (exactLegacyBinary) {
				fs.mkdirSync(path.dirname(legacyBackendPath), { recursive: true });
				fs.copyFileSync(exactLegacyBinary, legacyBackendPath);
				fs.chmodSync(legacyBackendPath, 0o755);
			} else {
				writeNativeLegacyObserverProcessFixture(legacyBackendPath, '0.0.20');
			}

			legacyProcess = cp.spawn(legacyBackendPath, [], {
				env: {
					...process.env,
					HOME: legacyHome,
					HOST: '127.0.0.1',
					OBSTUDIO_CONTROL_TOKEN: crypto.randomBytes(32).toString('base64url'),
					OBSTUDIO_HEALTH_PROOF_SECRET: crypto.randomBytes(32).toString('base64url'),
					OTLP_GRPC_PORT: String(legacyPorts.grpc),
					OTLP_HTTP_PORT: String(legacyPorts.http),
					PORT: String(legacyPorts.ui),
					USERPROFILE: legacyHome,
				},
				stdio: 'pipe',
			});
			await waitForHttpOrExit(`${legacyBaseUrl}/api/health`, legacyProcess, 10_000);
			assert.equal(await requestStatus(`${legacyBaseUrl}/api/splunk/export/refresh`, 'POST'), 401);
			const managedPorts = await resolveSharedObserverPorts({});
			await waitFor(
				async () => {
					try {
						await vscode.commands.executeCommand(
							'observability-studio.internal.setObserverOtlpPortsForTest',
							{ grpc: managedPorts.grpc, http: managedPorts.http },
						);
						return true;
					} catch {
						await vscode.commands.executeCommand('observability-studio.stopObserver');
						return false;
					}
				},
				(value) => value,
				10_000,
			);

			process.env.HOME = tempHome;
			process.env.USERPROFILE = tempHome;
			process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
			fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
			fs.writeFileSync(statePath, JSON.stringify({
				baseUrl: legacyBaseUrl,
				healthUrl: `${legacyBaseUrl}/api/health`,
				mcpUrl: `${legacyBaseUrl}/mcp`,
				pid: legacyProcess.pid,
				updatedAt: new Date().toISOString(),
			}), { mode: 0o600 });

			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', managedPorts.ui);
			await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
			await vscode.commands.executeCommand('observability-studio.openObserver');

			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
					'observability-studio.internal.getRuntimeState',
				)),
				(value) => Boolean(
					value
					&& value.observerPort === managedPorts.ui
					&& value.observerUrl === `http://127.0.0.1:${managedPorts.ui}`
					&& !value.sharedMode,
				),
				20_000,
			);
			assert.equal(state.sharedMode, false);
			assert.equal(legacyProcess.exitCode, null, 'a Splunk Observability Studio instance on another port must not be terminated');
			const currentHealth = await fetchJson(`${state.observerUrl}/api/health`);
			assert.equal(currentHealth.testFixture, 'current-native-observer-process', 'signup must use the isolated test backend');
			const response = await vscode.commands.executeCommand<{
				freeAccount?: { intakeAcknowledged?: boolean };
			}>('observability-studio.internal.createFreeAccountForTest');
			assert.equal(response?.freeAccount?.intakeAcknowledged, true);
		} finally {
			try {
				if (legacyProcess !== undefined) {
					await terminateChild(legacyProcess);
				}
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				await waitFor(
					async () => {
						try {
							await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
							return true;
						} catch {
							await vscode.commands.executeCommand('observability-studio.stopObserver');
							return false;
						}
					},
					(value) => value,
					10_000,
				);
			} finally {
				fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
				fs.chmodSync(currentBackendPath, currentBackendMode);
				process.env.HOME = originalHome;
				process.env.USERPROFILE = originalUserProfile;
				if (originalSharedObserverStatePath === undefined) {
					delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
				} else {
					process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
				}
				await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
				cleanupTempDir(tempHome);
				cleanupTempDir(legacyHome);
			}
		}
	});


	test('upgrade blocks Cloud controls when the managed-port listener is not a Splunk Observability Studio executable', async function () {
		this.timeout(45_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-restart-required-home-'));
		const legacyHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-restart-required-legacy-home-'));
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const observerPorts = await resolveSharedObserverPorts({});
		const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;
		process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');
		await waitFor(
			async () => {
				try {
					await vscode.commands.executeCommand(
						'observability-studio.internal.setObserverOtlpPortsForTest',
						{ grpc: observerPorts.grpc, http: observerPorts.http },
					);
					return true;
				} catch {
					await vscode.commands.executeCommand('observability-studio.stopObserver');
					return false;
				}
			},
			(value) => value,
			10_000,
		);

		const observerBinaryName = process.platform === 'win32' ? 'obstudio.exe' : 'obstudio';
		const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', observerBinaryName);
		const currentBackendContents = fs.readFileSync(currentBackendPath);
		const currentBackendMode = fs.statSync(currentBackendPath).mode;
		const legacyExtensionPath = path.join(
			path.dirname(extension.extensionPath),
			'splunk.observability-studio-stale-fixture',
		);
		const legacyBackendPath = path.join(legacyExtensionPath, 'dist', 'observer', 'observer-proxy');
		let legacyProcess: cp.ChildProcess | undefined;

		try {
			writeObserverProcessFixture(
				currentBackendPath,
				String(extension.packageJSON.version),
				{ legacyBearerAuth: false },
			);
			writeNativeLegacyObserverProcessFixture(legacyBackendPath, 'stale-fixture');

			legacyProcess = cp.spawn(legacyBackendPath, [], {
				env: {
					...process.env,
					HOME: legacyHome,
					HOST: '127.0.0.1',
					OTLP_GRPC_PORT: String(observerPorts.grpc),
					OTLP_HTTP_PORT: String(observerPorts.http),
					PORT: String(observerPorts.ui),
					USERPROFILE: legacyHome,
				},
				stdio: 'pipe',
			});
			await waitForHttpOrExit(`${baseUrl}/api/health`, legacyProcess, 10_000);

			fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
			fs.writeFileSync(statePath, JSON.stringify({
				baseUrl,
				healthUrl: `${baseUrl}/api/health`,
				mcpUrl: `${baseUrl}/mcp`,
				pid: legacyProcess.pid,
				updatedAt: new Date().toISOString(),
			}), { mode: 0o600 });
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);
			await vscode.commands.executeCommand('observability-studio.openObserver');

			const failedState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
					'observability-studio.internal.getRuntimeState',
				)),
				(value) => Boolean(
					value
					&& value.observerPort === undefined
					&& value.observerUrl === undefined
					&& value.panelHtml?.includes('<h2>Restart required</h2>')
					&& value.panelHtml.includes(`localhost port ${observerPorts.ui}`)
					&& value.panelHtml.includes(`PID ${legacyProcess?.pid}`)
					&& value.panelHtml.includes('Only one Splunk Observability Studio instance can run at a time'),
				),
				20_000,
			);
			assert.equal(failedState.sharedMode, false);
			assert.equal(legacyProcess.exitCode, null, 'a non-Splunk Observability Studio executable must not be terminated');
		} finally {
			if (legacyProcess !== undefined) {
				await terminateChild(legacyProcess);
			}
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await waitFor(
				async () => {
					try {
						await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
						return true;
					} catch {
						await vscode.commands.executeCommand('observability-studio.stopObserver');
						return false;
					}
				},
				(value) => value,
				10_000,
			);
			fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
			fs.chmodSync(currentBackendPath, currentBackendMode);
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			cleanupTempDir(legacyExtensionPath);
			cleanupTempDir(tempHome);
			cleanupTempDir(legacyHome);
		}
	});

	test('upgrade resolves a missing PID and force-stops a slow standalone Splunk Observability Studio on the managed port', async function () {
		this.timeout(45_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-missing-pid-home-'));
		const legacyHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-missing-pid-legacy-home-'));
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const observerPorts = await resolveSharedObserverPorts({});
		const baseUrl = `http://127.0.0.1:${observerPorts.ui}`;
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		const legacyBackendPath = path.join(tempHome, 'legacy-observer', process.platform === 'win32' ? 'obstudio.exe' : 'obstudio');
		let legacyProcess: cp.ChildProcess | undefined;

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;
		process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;

		const extension = await getExtension();
		const config = vscode.workspace.getConfiguration('observability-studio');
		await vscode.commands.executeCommand('observability-studio.stopObserver');

		const currentBackendPath = path.join(extension.extensionPath, 'dist', 'observer', process.platform === 'win32' ? 'obstudio.exe' : 'obstudio');
		const currentBackendContents = fs.readFileSync(currentBackendPath);
		const currentBackendMode = fs.statSync(currentBackendPath).mode;
		await waitFor(
			async () => {
				try {
					await vscode.commands.executeCommand(
						'observability-studio.internal.setObserverOtlpPortsForTest',
						{ grpc: observerPorts.grpc, http: observerPorts.http },
					);
					return true;
				} catch {
					await vscode.commands.executeCommand('observability-studio.stopObserver');
					return false;
				}
			},
			(value) => value,
			10_000,
		);

		try {
			writeNativeLegacyObserverProcessFixture(
				currentBackendPath,
				String(extension.packageJSON.version),
				{ currentBackend: true },
			);
			writeNativeLegacyObserverProcessFixture(
				legacyBackendPath,
				'0.0.18',
				{ shutdownDelayMs: 7_000 },
			);
			legacyProcess = cp.spawn(legacyBackendPath, [], {
				env: {
					...process.env,
					HOME: legacyHome,
					HOST: '127.0.0.1',
					OBSTUDIO_CONTROL_TOKEN: crypto.randomBytes(32).toString('base64url'),
					OTLP_GRPC_PORT: String(observerPorts.grpc),
					OTLP_HTTP_PORT: String(observerPorts.http),
					PORT: String(observerPorts.ui),
					USERPROFILE: legacyHome,
				},
				stdio: 'pipe',
			});
			await waitForHttpOrExit(`${baseUrl}/api/health`, legacyProcess, 10_000);
			assert.equal(await requestStatus(`${baseUrl}/api/splunk/export/refresh`, 'POST'), 401);
			assert.equal(await requestStatus(`${baseUrl}/api/splunk/free-account`, 'POST'), 405);

			fs.mkdirSync(stateDir, { recursive: true, mode: 0o700 });
			fs.writeFileSync(statePath, JSON.stringify({
				baseUrl,
				healthUrl: `${baseUrl}/api/health`,
				mcpUrl: `${baseUrl}/mcp`,
				updatedAt: new Date().toISOString(),
			}), { mode: 0o600 });

			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', observerPorts.ui);
			await vscode.commands.executeCommand('observability-studio.openObserver');

			const upgradedState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>(
					'observability-studio.internal.getRuntimeState',
				)),
				(value) => Boolean(
					value
						&& value.observerPort === observerPorts.ui
						&& value.observerUrl === baseUrl
						&& !value.sharedMode,
				),
				20_000,
			);
			assert.equal(upgradedState.sharedMode, false);
			await waitFor(
				() => Promise.resolve(Boolean(
					legacyProcess
					&& (legacyProcess.exitCode !== null || legacyProcess.signalCode !== null),
				)),
				(exited) => exited,
				5_000,
			);
			if (process.platform !== 'win32') {
				assert.equal(legacyProcess.signalCode, 'SIGKILL');
			}
			legacyProcess = undefined;
			const currentHealth = await fetchJson(`${baseUrl}/api/health`);
			assert.equal(currentHealth.owner, 'vscode-extension');
			assert.equal(currentHealth.mode, 'managed');
			assert.equal(currentHealth.testFixture, 'current-native-observer-process', 'signup must use the isolated test backend');
			const response = await vscode.commands.executeCommand<{
				freeAccount?: { intakeAcknowledged?: boolean };
			}>('observability-studio.internal.createFreeAccountForTest');
			assert.equal(response?.freeAccount?.intakeAcknowledged, true);
		} finally {
			try {
				if (legacyProcess !== undefined) {
					await terminateChild(legacyProcess);
				}
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				await waitFor(
					async () => {
						try {
							await vscode.commands.executeCommand('observability-studio.internal.setObserverOtlpPortsForTest');
							return true;
						} catch {
							await vscode.commands.executeCommand('observability-studio.stopObserver');
							return false;
						}
					},
					(value) => value,
					10_000,
				);
			} finally {
				fs.writeFileSync(currentBackendPath, currentBackendContents, { mode: currentBackendMode });
				fs.chmodSync(currentBackendPath, currentBackendMode);
				process.env.HOME = originalHome;
				process.env.USERPROFILE = originalUserProfile;
				if (originalSharedObserverStatePath === undefined) {
					delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
				} else {
					process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
				}
				await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
				await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
				cleanupTempDir(tempHome);
				cleanupTempDir(legacyHome);
			}
		}
	});


	test('extension ignores mismatched shared state and continues with the managed observer', async function () {
		this.timeout(30_000);

		const extension = await getExtension();
		const mismatchedObserver = await startConflictingHttpService(await getAvailablePort());
		const managedObserver = await startDiscoverableSharedObserver(
			0,
			undefined,
			String(extension.packageJSON.version),
		);
		const managedPort = Number(new URL(managedObserver.baseUrl).port);
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		const stateDir = path.join(tempHome, '.obstudio');
		const statePath = path.join(stateDir, 'shared-observer.json');
		const config = vscode.workspace.getConfiguration('observability-studio');

		process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;
		fs.mkdirSync(stateDir, { recursive: true });
		fs.writeFileSync(
			statePath,
			JSON.stringify({
				baseUrl: mismatchedObserver.baseUrl,
				healthUrl: `${mismatchedObserver.baseUrl}/api/health`,
				mcpUrl: `${mismatchedObserver.baseUrl}/mcp`,
				updatedAt: new Date().toISOString(),
			}),
		);

		try {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', managedPort);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');

			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(
					value
					&& value.sharedMode
					&& value.observerUrl === managedObserver.baseUrl,
				),
				20_000,
			);
			assert.equal(state.sharedMode, true);
			assert.equal(state.observerUrl, managedObserver.baseUrl);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			cleanupTempDir(tempHome);
			await mismatchedObserver.dispose();
			await managedObserver.dispose();
		}
	});

	test('changing shared observer URL re-prompts detected agents to update their MCP endpoint', async function () {
		this.timeout(30_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const extension = await getExtension();
		const firstSharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const secondSharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const firstSharedMcpUrl = `${firstSharedObserver.baseUrl}/mcp`;
		const secondSharedMcpUrl = `${secondSharedObserver.baseUrl}/mcp`;
		const codexConfigPath = path.join(tempHome, '.codex', 'config.toml');

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			await config.update('sharedObserverUrl', firstSharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === firstSharedObserver.baseUrl),
				20_000,
			);

			fs.mkdirSync(path.join(tempHome, '.codex'), { recursive: true });
			await vscode.commands.executeCommand('observability-studio.configureCodexMCP');
			await assertCodexConfigured([codexConfigPath], firstSharedMcpUrl);

			await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
			await config.update('sharedObserverUrl', secondSharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === secondSharedObserver.baseUrl),
				20_000,
			);

			const prompts = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<Array<{ message: string }>>(
					'observability-studio.internal.getAgentIntegrationPrompts',
				)),
				(value) => Array.isArray(value) && value.some((item) =>
					item.message.includes('Update the Codex integration for Splunk Observability Studio?')
				),
				20_000,
			);

			// The second-URL config was already confirmed applied via getRuntimeState
			// above, so a fresh Update prompt after the reset is the signal.
			const prompt = prompts.find((item) => item.message.includes('Update the Codex integration for Splunk Observability Studio?'));
			assert.ok(prompt, 'expected the Codex integration prompt after changing the shared Splunk Observability Studio URL');
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await firstSharedObserver.dispose();
			await secondSharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			cleanupTempDir(tempHome);
		}
	});

	test('managed observer does not fall back when the configured port is occupied', async function () {
		this.timeout(30_000);

		await getExtension();
		const conflictPort = await getAvailablePort();
		const conflictService = await startConflictingHttpService(conflictPort);
		const config = vscode.workspace.getConfiguration('observability-studio');

		try {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', conflictPort);
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			await vscode.commands.executeCommand('observability-studio.openObserver');
			const failedState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => {
					if (!value || value.observerPort !== undefined || value.observerUrl !== undefined) {
						return false;
					}
					return typeof value.panelHtml === 'string'
						&& value.panelHtml.includes('Splunk Observability Studio could not start')
						&& value.panelHtml.includes(`http://127.0.0.1:${conflictPort}`)
						&& value.panelHtml.includes(`Splunk Observability Studio UI port ${conflictPort}`)
						&& value.panelHtml.includes('is already in use')
						&& !value.panelHtml.includes('/api/health')
						&& value.panelHtml.includes('after freeing the conflicting port');
				},
				20_000,
			);
			assert.equal(failedState.sharedMode, false);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			await conflictService.dispose();
		}
	});

	test('managed observer reports an occupied port when its health endpoint cannot respond', async function () {
		this.timeout(30_000);

		await getExtension();
		const conflictPort = await getAvailablePort();
		const conflictService = await startUnresponsiveHttpService(conflictPort);
		const config = vscode.workspace.getConfiguration('observability-studio');

		try {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', conflictPort);
			await vscode.commands.executeCommand('observability-studio.stopObserver');

			await vscode.commands.executeCommand('observability-studio.openObserver');
			const failedState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(
					value
					&& value.observerPort === undefined
					&& value.observerUrl === undefined
					&& typeof value.panelHtml === 'string'
					&& value.panelHtml.includes(`Splunk Observability Studio UI port ${conflictPort}`)
					&& value.panelHtml.includes('is already in use')
					&& value.panelHtml.includes('after freeing the conflicting port')
				),
				20_000,
			);
			assert.equal(failedState.sharedMode, false);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.setManagedObserverPortForTest', undefined);
			await conflictService.dispose();
		}
	});

	test('configured shared service hides raw health probe details when it is unreachable', async function () {
		this.timeout(45_000);

		await getExtension();
		const unreachablePort = await getAvailablePort();
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `http://127.0.0.1:${unreachablePort}/mcp`;

		try {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);

			await vscode.commands.executeCommand('observability-studio.openObserver');
			const failedState = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => {
					if (!value || value.observerPort !== undefined || value.observerUrl !== undefined) {
						return false;
					}
					return typeof value.panelHtml === 'string'
						&& value.panelHtml.includes('Splunk Observability Studio could not start')
						&& value.panelHtml.includes(`http://127.0.0.1:${unreachablePort}`)
						&& value.panelHtml.includes('could not reach the configured shared service')
						&& value.panelHtml.includes('observability-studio.sharedObserverUrl')
						&& !value.panelHtml.includes('/api/health')
						&& !value.panelHtml.includes('ECONNREFUSED');
				},
				30_000,
			);
			assert.equal(failedState.sharedMode, false);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
		}
	});

	test('openObserver reuses configured shared backend and configures MCP targets', async function () {
		this.timeout(30_000);

		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const codexConfigPath = path.join(tempHome, '.codex', 'config.toml');
		const claudeConfigPath = path.join(tempHome, '.claude.json');
		const cursorConfigPath = path.join(tempHome, '.cursor', 'mcp.json');
		const kiroConfigPath = path.join(tempHome, '.kiro', 'settings', 'mcp.json');
		const originalCodexConfigPath = originalHome ? path.join(originalHome, '.codex', 'config.toml') : '';
		const originalClaudeConfigPath = originalHome ? path.join(originalHome, '.claude.json') : '';
		const originalCursorConfigPath = originalHome ? path.join(originalHome, '.cursor', 'mcp.json') : '';
		const originalKiroConfigPath = originalHome ? path.join(originalHome, '.kiro', 'settings', 'mcp.json') : '';
		const originalSnapshots = [
			snapshotFile(originalCodexConfigPath),
			snapshotFile(originalClaudeConfigPath),
			snapshotFile(originalCursorConfigPath),
			snapshotFile(originalKiroConfigPath),
		];

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);

			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => {
					if (!value) {
						return false;
					}
					return value.sharedMode && value.observerUrl === sharedObserver.baseUrl;
				},
				20_000,
			);

			await vscode.commands.executeCommand('observability-studio.openObserver');

			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => {
					if (!value) {
						return false;
					}
					return value.panelVisible
						&& value.sharedMode
						&& value.observerUrl === sharedObserver.baseUrl
						&& value.panelTitle === 'Splunk Observability Studio – Telemetry Explorer'
						&& typeof value.panelHtml === 'string'
						&& value.panelHtml.includes('main.js');
				},
				20_000,
			);

			assert.equal(state.panelVisible, true);
			assert.equal(state.panelTitle, 'Splunk Observability Studio – Telemetry Explorer');
			assert.equal(state.sharedMode, true);
			assert.equal(state.observerUrl, sharedObserver.baseUrl);
			assert.equal(state.panelHtml?.includes('<iframe '), false, 'observer UI should be the top-level webview');
			assert.ok(
				state.panelHtml?.includes('<div id="root"></div>') && state.panelHtml.includes('main.js'),
				'observer panel should load the bundled React client directly',
			);
			assert.equal(state.panelHtml?.includes(sharedObserver.baseUrl), false,
				'the shared backend URL should stay in the extension host transport');
			assert.equal(
				state.panelHtml?.includes('allow="clipboard-read; clipboard-write"'),
				false,
				'native paste should not require privileged clipboard permissions',
			);

			await vscode.commands.executeCommand('observability-studio.configureCodexMCP');
			await vscode.commands.executeCommand('observability-studio.configureClaudeCodeMCP');
			await vscode.commands.executeCommand('observability-studio.configureCursorMCP');
			await vscode.commands.executeCommand('observability-studio.configureKiroMCP');

			await assertCodexConfigured([codexConfigPath, originalCodexConfigPath], sharedMcpUrl);
			await assertJSONMCPConfigured([claudeConfigPath, originalClaudeConfigPath], 'obstudio', sharedMcpUrl);
			await assertJSONMCPConfigured([cursorConfigPath, originalCursorConfigPath], 'obstudio', sharedMcpUrl);
			await assertJSONMCPConfigured([kiroConfigPath, originalKiroConfigPath], 'obstudio', sharedMcpUrl, false);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			for (const snapshot of originalSnapshots) {
				restoreSnapshot(snapshot);
			}
			cleanupTempDir(tempHome);
		}
	});

	test('saved connection controls round-trip through the IDE transport', async function () {
		this.timeout(30_000);
		const extension = await getExtension();
		const records = new Map(['github', 'gitlab', 'confluence-cloud', 'confluence-datacenter'].map((provider, index) => [String(index + 1).repeat(32), {
			id: String(index + 1).repeat(32), name: provider, provider, serverUrl: 'https://provider.example.test', credentialType: 'oauth', status: 'connected',
		}]));
		const server = http.createServer(async (incoming, response) => {
			const url = new URL(incoming.url ?? '/', 'http://fixture.invalid');
			response.setHeader('Content-Type', 'application/json');
			if (url.pathname === '/api/health') {
				response.end(JSON.stringify({ apiVersion: 'v1', kind: 'obstudio', version: String(extension.packageJSON.version) })); return;
			}
			if (incoming.method === 'GET' && url.pathname === '/api/organization/rules/connections/status') {
				const record = records.get(url.searchParams.get('id') ?? '');
				response.statusCode = record ? 200 : 422; response.end(JSON.stringify(record ?? { error: 'Unknown connection' })); return;
			}
			if (incoming.method === 'POST' && url.pathname === '/api/organization/rules/connections/disconnect') {
				let body = ''; for await (const chunk of incoming) body += String(chunk);
				const record = records.get(JSON.parse(body).id);
				if (record) record.status = 'disconnected';
				response.statusCode = record ? 200 : 422; response.end(JSON.stringify(record ?? { error: 'Unknown connection' })); return;
			}
			response.statusCode = 404; response.end(JSON.stringify({ error: 'Unsupported fixture route' }));
		});
		await new Promise<void>(resolve => server.listen(0, '127.0.0.1', resolve));
		const address = server.address(); assert.ok(address && typeof address !== 'string');
		const baseUrl = `http://127.0.0.1:${address.port}`;
		const config = vscode.workspace.getConfiguration('observability-studio');
		const original = config.get<string>('sharedObserverUrl');
		const request = async (method: 'GET' | 'POST', pathname: string, body?: unknown) => {
			const result = await requestObserverHostForTest<{ status: number; body: string }>({
				kind: 'http', method, path: pathname, ...(body === undefined ? {} : { body: JSON.stringify(body) }),
			});
			assert.ok(result); return { status: result.status, data: JSON.parse(result.body) };
		};
		try {
			await config.update('sharedObserverUrl', baseUrl, vscode.ConfigurationTarget.Global);
			await waitFor(() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')), value => value?.sharedMode === true && value.observerUrl === baseUrl, 20_000);
			await vscode.commands.executeCommand('observability-studio.openObserver');
			await waitFor(async () => { try { return (await request('GET', '/api/health')).status; } catch { return 0; } }, status => status === 200, 5000);
			for (const [id, record] of records) {
				const connected = await request('GET', `/api/organization/rules/connections/status?id=${id}`);
				assert.equal(connected.status, 200); assert.equal(connected.data.status, 'connected'); assert.equal(connected.data.provider, record.provider);
				const disconnected = await request('POST', '/api/organization/rules/connections/disconnect', { id });
				assert.equal(disconnected.status, 200); assert.equal(disconnected.data.status, 'disconnected');
				assert.equal((await request('GET', `/api/organization/rules/connections/status?id=${id}`)).data.status, 'disconnected');
			}
			assert.equal((await request('GET', '/api/organization/rules/connections/status?id=missing')).status, 422);
			assert.equal((await request('POST', '/api/organization/rules/connections/disconnect', { id: 'missing' })).status, 422);
			assert.equal((await request('GET', '/api/health')).status, 200);
		} finally {
			await config.update('sharedObserverUrl', original, vscode.ConfigurationTarget.Global);
			server.closeAllConnections(); await new Promise<void>(resolve => server.close(() => resolve()));
		}
	});

	test('organization rules YAML survives the IDE transport with validation and conflicts', async function () {
		this.timeout(30_000);
		const extension = await getExtension();
		const workspaceRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-rules-host-'));
		const shared = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
			{ OBSTUDIO_WORKSPACE_ROOT: workspaceRoot },
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const original = config.get<string>('sharedObserverUrl');
		const request = async (method: 'GET' | 'POST', pathname: string, payload?: unknown) => {
			const response = await requestObserverHostForTest<{ status: number; body: string }>(
				{ kind: 'http', method, path: pathname, body: payload === undefined ? undefined : JSON.stringify(payload) },
			);
			assert.ok(response);
			return { status: response.status, data: JSON.parse(response.body) };
		};
		const stateKey = 'organization-rules-draft';
		const previousDraft = await requestObserverHostForTest({kind: 'view-state', key: stateKey});
		try {
			await config.update('sharedObserverUrl', shared.baseUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value?.sharedMode && value.observerUrl === shared.baseUrl),
				20_000,
			);
			await vscode.commands.executeCommand('observability-studio.openObserver');
			await vscode.commands.executeCommand('workbench.action.closeActiveEditor');
			await waitFor(() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')), value => !value?.panelVisible, 5000);
			const draft = {version: 1, yaml: '# recovered draft', saved: '', savedHash: '', reviewDocument: true};
			await requestObserverHostForTest({kind: 'view-state', key: stateKey, state: {
				...draft,
				source: {format: 'pdf', data: 'private-file-bytes'},
				conversion: {original: 'private document text'},
			}});
			await vscode.commands.executeCommand('observability-studio.openObserver');
			assert.deepStrictEqual(await requestObserverHostForTest({kind: 'view-state', key: stateKey}), draft);
			await vscode.commands.executeCommand('workbench.action.closeActiveEditor');
			await vscode.commands.executeCommand('observability-studio.openObserver');
			assert.deepStrictEqual(await requestObserverHostForTest({kind: 'view-state', key: stateKey}), draft);
			await assert.rejects(async () => requestObserverHostForTest({kind: 'view-state', key: 'other-plugin', state: {}}), /Invalid host request envelope/);
			const opened = await request('GET', '/api/organization/rules');
			assert.equal(opened.data.exists, false);
			const documentConnections = await request('GET', '/api/organization/rules/documents/connections');
			assert.equal(documentConnections.status, 200);
			assert.ok(Array.isArray(documentConnections.data.connections));
			const invalidDocumentConnection = await request('POST', '/api/organization/rules/documents/connect', {url: 'https://example.atlassian.net/wiki/pages/123', token: ''});
			assert.equal(invalidDocumentConnection.status, 422);
			assert.equal((await request('GET', '/api/health')).status, 200);
			const invalid = await request('POST', '/api/organization/rules/validate', { yaml: 'rules: [' });
			assert.ok(invalid.data.diagnostics.length > 0);
			const yaml = '# Keep this author comment\napiVersion: obstudio.rules/v1alpha3\nscope: organization\nrules:\n  - id: HTTP-SPAN\n    description: Every route emits an entry span\n    appliesTo: all_http_routes\n    cases: [success]\n    check:\n      type: span.required\n      select: {role: entry}\n      kind: SERVER\n';
			const saved = await request('POST', '/api/organization/rules/save', { yaml, expectedHash: '' });
			assert.equal(saved.status, 200);
			assert.equal((await request('GET', '/api/organization/rules')).data.yaml, yaml);
			assert.equal(fs.readFileSync(path.join(workspaceRoot, '.obstudio', 'rules.yaml'), 'utf8'), yaml);
			const conflict = await request('POST', '/api/organization/rules/save', { yaml: yaml + '# stale\n', expectedHash: '' });
			assert.equal(conflict.status, 409);
			const repository = path.join(workspaceRoot, 'approved-rules');
			fs.mkdirSync(repository);
			cp.execFileSync('git', ['init', '-b', 'approved', repository]);
			const remoteYaml = '# Remote rules\n' + yaml;
			fs.writeFileSync(path.join(repository, 'rules.yaml'), remoteYaml);
			cp.execFileSync('git', ['-C', repository, 'add', 'rules.yaml']);
			cp.execFileSync('git', ['-C', repository, '-c', 'user.name=Studio test', '-c', 'user.email=studio@example.invalid', 'commit', '-m', 'Add approved rules']);
			const remote = await request('POST', '/api/organization/rules/source', { mode: 'remote', repository, branch: 'approved', path: 'rules.yaml' });
			assert.equal(remote.status, 200);
			assert.equal(remote.data.yaml, remoteYaml);
			assert.equal(remote.data.rulesSource.mode, 'remote');
			assert.match(remote.data.rulesSource.rulesCommit, /^[0-9a-f]{40,64}$/);
			assert.equal(remote.data.localHash, saved.data.hash);
			const draftYaml = yaml + '# Local working draft\n';
			const savedDraft = await request('POST', '/api/organization/rules/save', { yaml: draftYaml, expectedHash: remote.data.localHash });
			assert.equal(savedDraft.status, 200);
			assert.equal((await request('GET', '/api/organization/rules')).data.yaml, remoteYaml);
			const unavailable = await request('POST', '/api/organization/rules/source', { mode: 'remote', repository, branch: 'missing', path: 'rules.yaml' });
			assert.equal(unavailable.status, 200);
			assert.ok(unavailable.data.sourceError);
			const local = await request('POST', '/api/organization/rules/source', { mode: 'local' });
			assert.equal(local.status, 200);
			assert.equal(local.data.yaml, draftYaml);
			assert.equal((await request('GET', '/api/health')).status, 200);
			await assert.rejects(() => request('POST', '/api/organization/rules/edit', {}), /Invalid host request envelope/);
		} finally {
			await requestObserverHostForTest({kind: 'view-state', key: stateKey, state: previousDraft ?? null});
			await config.update('sharedObserverUrl', original, vscode.ConfigurationTarget.Global);
			await shared.dispose();
			cleanupTempDir(workspaceRoot);
		}
	});

	test('configuring JSON MCP targets appends obstudio without overwriting existing servers', async function () {
		this.timeout(30_000);

		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const claudeConfigPath = path.join(tempHome, '.claude.json');
		const cursorConfigPath = path.join(tempHome, '.cursor', 'mcp.json');
		const kiroConfigPath = path.join(tempHome, '.kiro', 'settings', 'mcp.json');
		const originalClaudeConfigPath = originalHome ? path.join(originalHome, '.claude.json') : '';
		const originalCursorConfigPath = originalHome ? path.join(originalHome, '.cursor', 'mcp.json') : '';
		const originalKiroConfigPath = originalHome ? path.join(originalHome, '.kiro', 'settings', 'mcp.json') : '';
		const originalSnapshots = [
			snapshotFile(originalClaudeConfigPath),
			snapshotFile(originalCursorConfigPath),
			snapshotFile(originalKiroConfigPath),
		];

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			fs.mkdirSync(path.dirname(cursorConfigPath), { recursive: true });
			fs.mkdirSync(path.dirname(kiroConfigPath), { recursive: true });
			fs.writeFileSync(
				claudeConfigPath,
				JSON.stringify({
					editor: 'claude',
					mcpServers: {
						obstudio: {
							type: 'http',
							url: 'http://127.0.0.1:3999/mcp',
						},
						existingClaude: {
							command: 'existing-claude',
							args: ['--serve'],
						},
					},
				}, null, 2),
			);
			fs.writeFileSync(
				cursorConfigPath,
				JSON.stringify({
					theme: 'dark',
					mcpServers: {
						obstudio: {
							type: 'http',
							url: 'http://127.0.0.1:4999/mcp',
						},
						existingCursor: {
							command: 'existing-cursor',
							args: ['--serve'],
						},
					},
				}, null, 2),
			);
			fs.writeFileSync(
				kiroConfigPath,
				JSON.stringify({
					kiroSetting: 'preserved',
					mcpServers: {
						obstudio: {
							url: 'http://127.0.0.1:5999/mcp',
							headers: { Authorization: 'stale' },
							autoApprove: ['observer_status'],
							disabled: true,
							disabledTools: ['observer_clear'],
						},
						existingKiro: {
							command: 'existing-kiro',
							args: ['--serve'],
						},
					},
				}, null, 2),
			);

			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === sharedObserver.baseUrl),
				20_000,
			);

			await vscode.commands.executeCommand('observability-studio.configureClaudeCodeMCP');
			await vscode.commands.executeCommand('observability-studio.configureCursorMCP');
			await vscode.commands.executeCommand('observability-studio.configureKiroMCP');

			await assertJSONMCPConfigured([claudeConfigPath, originalClaudeConfigPath], 'obstudio', sharedMcpUrl);
			await assertJSONMCPConfigured([cursorConfigPath, originalCursorConfigPath], 'obstudio', sharedMcpUrl);
			await assertJSONMCPConfigured([kiroConfigPath, originalKiroConfigPath], 'obstudio', sharedMcpUrl, false);
			await assertKiroMCPPolicyPreserved([kiroConfigPath, originalKiroConfigPath]);
			await assertJSONMCPPreservesExistingServer(
				[claudeConfigPath, originalClaudeConfigPath],
				'existingClaude',
				'existing-claude',
				'editor',
				'claude',
			);
			await assertJSONMCPPreservesExistingServer(
				[cursorConfigPath, originalCursorConfigPath],
				'existingCursor',
				'existing-cursor',
				'theme',
				'dark',
			);
			await assertJSONMCPPreservesExistingServer(
				[kiroConfigPath, originalKiroConfigPath],
				'existingKiro',
				'existing-kiro',
				'kiroSetting',
				'preserved',
			);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			for (const snapshot of originalSnapshots) {
				restoreSnapshot(snapshot);
			}
			cleanupTempDir(tempHome);
		}
	});

	test('detected agent integration preserves dummy MCP config across Codex, Claude, and Cursor', async function () {
		this.timeout(30_000);

		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const codexConfigPath = path.join(tempHome, '.codex', 'config.toml');
		const claudeConfigPath = path.join(tempHome, '.claude.json');
		const cursorConfigPath = path.join(tempHome, '.cursor', 'mcp.json');
		const originalCodexConfigPath = originalHome ? path.join(originalHome, '.codex', 'config.toml') : '';
		const originalClaudeConfigPath = originalHome ? path.join(originalHome, '.claude.json') : '';
		const originalCursorConfigPath = originalHome ? path.join(originalHome, '.cursor', 'mcp.json') : '';
		const originalSnapshots = [
			snapshotFile(originalCodexConfigPath),
			snapshotFile(originalClaudeConfigPath),
			snapshotFile(originalCursorConfigPath),
		];

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			fs.mkdirSync(path.join(tempHome, '.codex'), { recursive: true });
			fs.mkdirSync(path.join(tempHome, '.cursor'), { recursive: true });
			fs.writeFileSync(
				codexConfigPath,
				[
					`model = "gpt-5.4"`,
					``,
					`[mcp_servers.obstudio]`,
					`url = "http://127.0.0.1:3999/mcp"`,
					``,
					`[mcp_servers.other]`,
					`url = "http://example.com/mcp"`,
					``,
					`[projects."/tmp/demo"]`,
					`trust_level = "trusted"`,
					``,
				].join('\n'),
				'utf8',
			);
			fs.writeFileSync(
				claudeConfigPath,
				JSON.stringify({
					editor: 'claude',
					mcpServers: {
						obstudio: {
							type: 'http',
							url: 'http://127.0.0.1:3999/mcp',
						},
						existingClaude: {
							command: 'existing-claude',
							args: ['--serve'],
						},
					},
				}, null, 2),
			);
			fs.writeFileSync(
				cursorConfigPath,
				JSON.stringify({
					theme: 'dark',
					mcpServers: {
						obstudio: {
							type: 'http',
							url: 'http://127.0.0.1:4999/mcp',
						},
						existingCursor: {
							command: 'existing-cursor',
							args: ['--serve'],
						},
					},
				}, null, 2),
			);

			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === sharedObserver.baseUrl),
				20_000,
			);

			const configured = await vscode.commands.executeCommand<string[]>(
				'observability-studio.internal.configureDetectedAgentIntegrations',
			);
			assert.deepEqual(configured, ['Codex', 'Claude Code', 'Cursor']);

			await assertCodexPreservesExistingConfig([codexConfigPath, originalCodexConfigPath], sharedMcpUrl);
			await assertJSONMCPConfigured([claudeConfigPath, originalClaudeConfigPath], 'obstudio', sharedMcpUrl);
			await assertJSONMCPConfigured([cursorConfigPath, originalCursorConfigPath], 'obstudio', sharedMcpUrl);
			await assertJSONMCPPreservesExistingServer(
				[claudeConfigPath, originalClaudeConfigPath],
				'existingClaude',
				'existing-claude',
				'editor',
				'claude',
			);
			await assertJSONMCPPreservesExistingServer(
				[cursorConfigPath, originalCursorConfigPath],
				'existingCursor',
				'existing-cursor',
				'theme',
				'dark',
			);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			for (const snapshot of originalSnapshots) {
				restoreSnapshot(snapshot);
			}
			cleanupTempDir(tempHome);
		}
	});

	test('detected agent installs can be enabled together through the automatic integration path', async function () {
		this.timeout(30_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const codexConfigPath = path.join(tempHome, '.codex', 'config.toml');
		const codexSkillsDir = path.join(tempHome, '.codex', 'skills');
		const cursorConfigPath = path.join(tempHome, '.cursor', 'mcp.json');
		const cursorSkillsDir = path.join(tempHome, '.cursor', 'skills');
		const originalCodexConfigPath = originalHome ? path.join(originalHome, '.codex', 'config.toml') : '';
		const originalCursorConfigPath = originalHome ? path.join(originalHome, '.cursor', 'mcp.json') : '';
		const originalSnapshots = [
			snapshotFile(originalCodexConfigPath),
			snapshotFile(originalCursorConfigPath),
		];

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'));
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;

		try {
			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === sharedObserver.baseUrl),
				20_000,
			);

			fs.mkdirSync(path.join(tempHome, '.codex'), { recursive: true });
			fs.mkdirSync(path.join(tempHome, '.cursor'), { recursive: true });
			fs.writeFileSync(
				cursorConfigPath,
				JSON.stringify({
					mcpServers: {
						obstudio: {
							type: 'http',
							url: 'http://127.0.0.1:4999/mcp',
						},
					},
				}, null, 2),
			);
			const configured = await vscode.commands.executeCommand<string[]>(
				'observability-studio.internal.configureDetectedAgentIntegrations',
			);
			assert.deepEqual(configured, ['Codex', 'Cursor']);

			await assertCodexConfigured([codexConfigPath, originalCodexConfigPath], sharedMcpUrl);
			await assertJSONMCPConfigured([cursorConfigPath, originalCursorConfigPath], 'obstudio', sharedMcpUrl);
			assert.equal(fs.existsSync(path.join(codexSkillsDir, 'obstudio', 'obstudio')), true);
			assert.equal(fs.existsSync(path.join(codexSkillsDir, 'obstudio', 'otel-audit', 'SKILL.md')), true);
			assert.equal(fs.existsSync(path.join(codexSkillsDir, 'otel-audit', 'SKILL.md')), true);
			assert.equal(fs.existsSync(path.join(cursorSkillsDir, 'obstudio', 'obstudio')), true);
			assert.equal(fs.existsSync(path.join(cursorSkillsDir, 'obstudio', 'otel-audit', 'SKILL.md')), true);
			assert.equal(fs.existsSync(path.join(cursorSkillsDir, 'otel-audit', 'SKILL.md')), true);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			for (const snapshot of originalSnapshots) {
				restoreSnapshot(snapshot);
			}
			cleanupTempDir(tempHome);
		}
	});

	test('detected Codex installs show a VS Code enable integration prompt', async function () {
		this.timeout(30_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'));
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			fs.mkdirSync(path.join(tempHome, '.codex'), { recursive: true });
			await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');
			const prompts = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<Array<{ message: string }>>(
					'observability-studio.internal.getAgentIntegrationPrompts',
				)),
				(value) => Array.isArray(value) && value.some((item) => item.message.includes('Enable the Codex integration for Splunk Observability Studio?')),
				20_000,
			);

			// Prompts no longer carry a `detail` field (dead on a non-modal toast); the
			// Enable message appearing is the signal that the integration prompt fired.
			const prompt = prompts.find((item) => item.message.includes('Enable the Codex integration for Splunk Observability Studio?'));
			assert.ok(prompt, 'expected the Codex integration prompt to be shown');
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			cleanupTempDir(tempHome);
		}
	});

	test('unowned stale authorization prompts before removal from every agent config format', async function () {
		this.timeout(60_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const originalSharedObserverStatePath = process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;
		const statePath = path.join(tempHome, '.obstudio', 'shared-observer.json');
		const codexConfigPath = path.join(tempHome, '.codex', 'config.toml');
		const claudeConfigPath = path.join(tempHome, '.claude.json');
		const cursorConfigPath = path.join(tempHome, '.cursor', 'mcp.json');
		const kiroConfigPath = path.join(tempHome, '.kiro', 'settings', 'mcp.json');
		const config = vscode.workspace.getConfiguration('observability-studio');
		const staleAuthorization = 'Bearer prior-extension-activation-token';

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;
		process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = statePath;

		try {
			fs.mkdirSync(path.dirname(statePath), { recursive: true, mode: 0o700 });
			fs.writeFileSync(
				statePath,
				JSON.stringify({
					baseUrl: sharedObserver.baseUrl,
					healthUrl: `${sharedObserver.baseUrl}/api/health`,
					mcpUrl: sharedMcpUrl,
					updatedAt: new Date().toISOString(),
				}),
				{ encoding: 'utf8', mode: 0o600 },
			);
			for (const agentDir of ['.codex', '.claude', '.cursor', '.kiro']) {
				const skillsRoot = path.join(tempHome, agentDir, 'skills');
				const bundledSkillDir = path.join(skillsRoot, 'obstudio', 'otel-instrument');
				fs.mkdirSync(bundledSkillDir, { recursive: true });
				fs.writeFileSync(path.join(bundledSkillDir, 'SKILL.md'), '# Installed skill\n', 'utf8');
				fs.symlinkSync(path.join('obstudio', 'otel-instrument'), path.join(skillsRoot, 'otel-instrument'));
			}
			fs.mkdirSync(path.dirname(kiroConfigPath), { recursive: true });
			fs.writeFileSync(
				codexConfigPath,
				[
					'model = "gpt-5.4"',
					'',
					'[mcp_servers.obstudio]',
					'enabled = true',
					`url = "${sharedMcpUrl}"`,
					`http_headers = { authorization = "${staleAuthorization}", "X-Observer-Test" = "preserved" }`,
					'',
				].join('\n'),
				'utf8',
			);
			fs.writeFileSync(
				claudeConfigPath,
				JSON.stringify({
					mcpServers: {
						obstudio: {
							headers: {
								authorization: staleAuthorization,
								'X-Observer-Test': 'preserved',
							},
							type: 'http',
							url: sharedMcpUrl,
						},
					},
				}, null, 2),
				'utf8',
			);
			fs.writeFileSync(
				cursorConfigPath,
				JSON.stringify({
					mcpServers: {
						obstudio: {
							headers: {
								authorization: staleAuthorization,
								'X-Observer-Test': 'preserved',
							},
							type: 'http',
							url: sharedMcpUrl,
						},
					},
				}, null, 2),
				'utf8',
			);
			fs.writeFileSync(
				kiroConfigPath,
				JSON.stringify({
					mcpServers: {
						obstudio: {
							headers: {
								Authorization: staleAuthorization,
								'X-Observer-Test': 'preserved',
							},
							url: sharedMcpUrl,
						},
					},
				}, null, 2),
				'utf8',
			);

			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === sharedObserver.baseUrl),
				20_000,
			);

			const prompts = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<Array<{ message: string }>>(
					'observability-studio.internal.getAgentIntegrationPrompts',
				)),
				(value) => Array.isArray(value) && value.some((item) =>
					item.message.includes('Update detected agent integrations for Splunk Observability Studio?'),
				),
				20_000,
			);
			const promptText = JSON.stringify(prompts);
			assert.equal(promptText.includes(staleAuthorization), false);
			assert.equal(readCodexObstudioAuthorization(codexConfigPath), staleAuthorization);
			for (const configPath of [claudeConfigPath, cursorConfigPath, kiroConfigPath]) {
				assert.equal(readJSONObstudioAuthorization(configPath), staleAuthorization);
			}

			const configured = await vscode.commands.executeCommand<string[]>(
				'observability-studio.internal.configureDetectedAgentIntegrations',
			);
			assert.deepEqual(configured, ['Codex', 'Claude Code', 'Cursor', 'Kiro']);

			const codexConfig = await waitForFileText(codexConfigPath);
			assert.equal(codexConfig.includes(`"X-Observer-Test" = "preserved"`), true);
			assert.equal((codexConfig.match(/authorization/gi) ?? []).length, 0);
			for (const configPath of [claudeConfigPath, cursorConfigPath, kiroConfigPath]) {
				const agentConfig = JSON.parse(await waitForFileText(configPath));
				const headers = agentConfig.mcpServers.obstudio.headers as Record<string, string>;
				const authorizationHeaders = Object.entries(headers).filter(([name]) => name.toLowerCase() === 'authorization');
				assert.deepEqual(authorizationHeaders, []);
				assert.equal(headers['X-Observer-Test'], 'preserved');
			}

			for (const [agentDir, target] of [
				['.codex', 'codex'],
				['.claude', 'claude-code'],
				['.cursor', 'cursor'],
				['.kiro', 'kiro'],
			]) {
				for (const skill of ['otel-audit', 'otel-instrument', 'otel-verify', 'organization-rules']) {
					assert.ok(fs.existsSync(path.join(tempHome, agentDir, 'skills', skill, 'SKILL.md')),
						`${agentDir} should expose ${skill} after installation`);
				}
				assert.equal(
					await vscode.commands.executeCommand('observability-studio.internal.agentSkillsBundleVersionForTest', target),
					extension.packageJSON.version,
					`${target} should retain its recorded version after the bulk install`,
				);
			}
			const alreadyCurrent = await vscode.commands.executeCommand<string[]>(
				'observability-studio.internal.configureDetectedAgentIntegrations',
			);
			assert.deepEqual(alreadyCurrent, []);
		} finally {
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			if (originalSharedObserverStatePath === undefined) {
				delete process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH;
			} else {
				process.env.OBSTUDIO_SHARED_OBSERVER_STATE_PATH = originalSharedObserverStatePath;
			}
			cleanupTempDir(tempHome);
		}
	});

	test('complete unowned matching integrations do not prompt for an unknown bundle version', async function () {
		this.timeout(30_000);
		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-unowned-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const extension = await getExtension();
		const binary = path.join(extension.extensionPath, 'dist', 'observer', 'obstudio');
		const sharedObserver = await startSharedObserver(binary, { HOME: tempHome, USERPROFILE: tempHome });
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;
		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;
		try {
			cp.execFileSync(binary, ['install', '--target', 'codex', '--shared-url', sharedMcpUrl], {
				env: { ...process.env, HOME: tempHome, USERPROFILE: tempHome }, encoding: 'utf8',
			});
			const configPath = path.join(tempHome, '.codex', 'config.toml');
			const before = fs.readFileSync(configPath, 'utf8');
			for (const name of ['otel-audit', 'otel-instrument', 'otel-verify', 'organization-rules']) {
				assert.equal(fs.existsSync(path.join(tempHome, '.codex', 'skills', name, 'SKILL.md')), true);
			}
			await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			for (let attempt = 0; attempt < 2; attempt += 1) {
				await vscode.commands.executeCommand('observability-studio.stopObserver');
				await vscode.commands.executeCommand('observability-studio.internal.clearAgentIntegrationPrompts');
				await vscode.commands.executeCommand('observability-studio.startObserver');
				await vscode.commands.executeCommand('observability-studio.internal.waitForAgentIntegrationRefresh');
				await new Promise((resolve) => setTimeout(resolve, 1_000));
				const prompts = await vscode.commands.executeCommand<Array<{ message: string }>>(
					'observability-studio.internal.getAgentIntegrationPrompts',
				);
				assert.ok(Array.isArray(prompts));
				assert.equal(prompts.some((prompt) => prompt.message.includes('Update') && prompt.message.includes('Codex')), false,
					'complete CLI-installed skills with matching configuration should not require an update: ' + JSON.stringify({
						attempt, prompts, expectedURL: sharedMcpUrl, config: fs.readFileSync(configPath, 'utf8'),
						version: await vscode.commands.executeCommand('observability-studio.internal.agentSkillsBundleVersionForTest', 'codex'),
					}));
				assert.equal(fs.readFileSync(configPath, 'utf8'), before);
			}
			assert.equal(await vscode.commands.executeCommand(
				'observability-studio.internal.agentSkillsBundleVersionForTest', 'codex',
			), extension.packageJSON.version, 'first activation should establish the update baseline');
			await vscode.commands.executeCommand(
				'observability-studio.internal.agentSkillsBundleVersionForTest', 'codex', 'previous-bundle',
			);
			await vscode.commands.executeCommand('observability-studio.internal.clearAgentIntegrationPrompts');
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await vscode.commands.executeCommand('observability-studio.internal.waitForAgentIntegrationRefresh');
			await waitFor(async () => vscode.commands.executeCommand<Array<{ message: string }>>(
				'observability-studio.internal.getAgentIntegrationPrompts',
			), (prompts) => prompts?.some((prompt) => prompt.message.includes('Update') && prompt.message.includes('Codex')) === true, 15_000);
			const upgradePrompts = await vscode.commands.executeCommand<Array<{ message: string }>>(
				'observability-studio.internal.getAgentIntegrationPrompts',
			);
			assert.equal(upgradePrompts?.filter((prompt) => prompt.message.includes('Update') && prompt.message.includes('Codex')).length, 1);
			assert.equal(fs.readFileSync(configPath, 'utf8'), before, 'update prompt must not replace user configuration');
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			cleanupTempDir(tempHome);
		}
	});

	test('owned matching integrations refresh missing bundled skills and outdated recorded versions', async function () {
		this.timeout(50_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'));
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			fs.mkdirSync(path.join(tempHome, '.codex', 'skills', 'obstudio', 'otel-instrument'), { recursive: true });
			fs.mkdirSync(path.join(tempHome, '.claude', 'skills', 'obstudio', 'otel-instrument'), { recursive: true });
			fs.mkdirSync(path.join(tempHome, '.cursor', 'skills', 'obstudio', 'otel-instrument'), { recursive: true });
			fs.mkdirSync(path.join(tempHome, '.kiro', 'skills', 'obstudio', 'otel-instrument'), { recursive: true });
			fs.mkdirSync(path.join(tempHome, '.kiro', 'settings'), { recursive: true });
			fs.writeFileSync(path.join(tempHome, '.codex', 'skills', 'obstudio', 'otel-instrument', 'SKILL.md'), '# Codex skill\n', 'utf8');
			fs.writeFileSync(path.join(tempHome, '.claude', 'skills', 'obstudio', 'otel-instrument', 'SKILL.md'), '# Claude skill\n', 'utf8');
			fs.writeFileSync(path.join(tempHome, '.cursor', 'skills', 'obstudio', 'otel-instrument', 'SKILL.md'), '# Cursor skill\n', 'utf8');
			fs.writeFileSync(path.join(tempHome, '.kiro', 'skills', 'obstudio', 'otel-instrument', 'SKILL.md'), '# Kiro skill\n', 'utf8');
			fs.symlinkSync(path.join('obstudio', 'otel-instrument'), path.join(tempHome, '.codex', 'skills', 'otel-instrument'));
			fs.symlinkSync(path.join('obstudio', 'otel-instrument'), path.join(tempHome, '.claude', 'skills', 'otel-instrument'));
			fs.mkdirSync(path.join(tempHome, '.cursor'), { recursive: true });
			fs.symlinkSync(path.join('obstudio', 'otel-instrument'), path.join(tempHome, '.cursor', 'skills', 'otel-instrument'));
			fs.symlinkSync(path.join('obstudio', 'otel-instrument'), path.join(tempHome, '.kiro', 'skills', 'otel-instrument'));
			fs.writeFileSync(path.join(tempHome, '.codex', 'config.toml'), `model = "gpt-5.4"\n\n[mcp_servers.obstudio]\nurl = "${sharedMcpUrl}"\n`, 'utf8');
			fs.writeFileSync(
				path.join(tempHome, '.claude.json'),
				JSON.stringify({
					mcpServers: {
						obstudio: { type: 'http', url: sharedMcpUrl },
					},
				}, null, 2),
				'utf8',
			);
			fs.writeFileSync(
				path.join(tempHome, '.cursor', 'mcp.json'),
				JSON.stringify({
					mcpServers: {
						obstudio: { type: 'http', url: sharedMcpUrl },
					},
				}, null, 2),
				'utf8',
			);
			fs.writeFileSync(
				path.join(tempHome, '.kiro', 'settings', 'mcp.json'),
				JSON.stringify({
					mcpServers: {
						obstudio: {
							url: sharedMcpUrl,
							headers: { 'X-Observer-Test': 'preserved' },
						},
					},
				}, null, 2),
				'utf8',
			);

			await vscode.commands.executeCommand('observability-studio.internal.resetAgentIntegrationPromptState');
			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await new Promise((resolve) => setTimeout(resolve, 1_000));
			const refresh = 'observability-studio.internal.refreshOwnedAgentIntegrationsForTest';
			const bundleVersion = 'observability-studio.internal.agentSkillsBundleVersionForTest';
			await vscode.commands.executeCommand('observability-studio.internal.configureDetectedAgentIntegrations');
			await vscode.commands.executeCommand('observability-studio.internal.clearAgentIntegrationPrompts');
			for (const target of ['codex', 'claude-code', 'cursor', 'kiro']) {
				assert.equal(await vscode.commands.executeCommand(bundleVersion, target), extension.packageJSON.version,
					`${target} should retain its recorded version after initial setup`);
			}
			assert.deepEqual(await vscode.commands.executeCommand(refresh), [], 'complete bundles should skip refresh');
			const configureSkill = path.join(tempHome, '.codex', 'skills', 'splunk-configure', 'SKILL.md');
			const packagedSkill = fs.readFileSync(path.join(extension.extensionPath, 'dist', 'skills', 'splunk-configure', 'SKILL.md'), 'utf8');
			assert.equal(fs.readFileSync(configureSkill, 'utf8'), packagedSkill);
			fs.unlinkSync(configureSkill);
			const userNotes = path.join(tempHome, '.codex', 'skills', 'obstudio', 'user-notes.txt');
			fs.writeFileSync(userNotes, 'preserve during automatic refresh', 'utf8');
			assert.deepEqual(await vscode.commands.executeCommand(refresh), ['Codex']);
			assert.equal(fs.readFileSync(configureSkill, 'utf8'), packagedSkill);
			assert.equal(fs.readFileSync(userNotes, 'utf8'), 'preserve during automatic refresh');

			// A change in shared VS Code state must affect the next refresh.
			await vscode.commands.executeCommand(bundleVersion, 'codex', 'previous-bundle');
			assert.deepEqual(await vscode.commands.executeCommand(refresh), ['Codex']);
			assert.equal(await vscode.commands.executeCommand(bundleVersion, 'codex'), extension.packageJSON.version);
			assert.deepEqual(await vscode.commands.executeCommand(refresh), []);

			const codexSkills = path.join(tempHome, '.codex', 'skills');
			const configurePath = path.dirname(configureSkill);
			const backup = path.join(codexSkills, '.obstudio-skill-backups', 'splunk-configure');
			const bundleBackups = path.join(tempHome, '.codex', '.obstudio-skill-backups');
			fs.unlinkSync(configurePath);
			fs.mkdirSync(configurePath);
			fs.mkdirSync(backup, { recursive: true });
			fs.writeFileSync(path.join(configurePath, 'notes.txt'), 'keep the user directory', 'utf8');
			const backupsBefore = fs.readdirSync(bundleBackups).sort();
			assert.deepEqual(await vscode.commands.executeCommand(refresh), [], 'preserved paths should not trigger futile automatic reinstalls');
			assert.deepEqual(fs.readdirSync(bundleBackups).sort(), backupsBefore);

			const auditSkill = path.join(codexSkills, 'otel-audit', 'SKILL.md');
			fs.unlinkSync(auditSkill);
			assert.deepEqual(await vscode.commands.executeCommand(refresh), ['Codex'], 'a preserved path must not prevent other repairs');
			assert.ok(fs.statSync(auditSkill).isFile());
			assert.equal(await vscode.commands.executeCommand(bundleVersion, 'codex'), extension.packageJSON.version);
			assert.deepEqual(await vscode.commands.executeCommand(refresh), []);
			assert.equal(fs.readFileSync(path.join(configurePath, 'notes.txt'), 'utf8'), 'keep the user directory');
			assert.ok(fs.statSync(backup).isDirectory());

			fs.rmSync(configurePath, { recursive: true });
			fs.symlinkSync(path.join('obstudio', 'splunk-configure'), configurePath, 'dir');

			// A blocked middle target must leave earlier and later targets usable.
			const blockedSkills = path.join(tempHome, '.claude', 'skills');
			fs.rmSync(blockedSkills, { recursive: true });
			fs.writeFileSync(blockedSkills, 'user-owned file', 'utf8');
			const remainingAudits = ['.codex', '.cursor', '.kiro'].map((agent) => (
				path.join(tempHome, agent, 'skills', 'obstudio', 'otel-audit', 'SKILL.md')
			));
			for (const entrypoint of remainingAudits) {
				fs.unlinkSync(entrypoint);
			}
			await vscode.commands.executeCommand('observability-studio.stopObserver');
			await vscode.commands.executeCommand('observability-studio.startObserver');
			await vscode.commands.executeCommand('observability-studio.internal.waitForAgentIntegrationRefresh');
			for (const entrypoint of remainingAudits) {
				assert.match(fs.readFileSync(entrypoint, 'utf8'), /organization-rules-preflight/);
			}
			assert.equal(fs.readFileSync(blockedSkills, 'utf8'), 'user-owned file');
			assert.equal(fs.readFileSync(userNotes, 'utf8'), 'preserve during automatic refresh');

			const prompts = await vscode.commands.executeCommand<Array<{ detail?: string; message: string }>>(
				'observability-studio.internal.getAgentIntegrationPrompts',
			);
			assert.ok(Array.isArray(prompts), 'expected prompt history to be available');
			assert.equal(
				prompts.some((item) => item.message.includes('Enable detected agent integrations for Splunk Observability Studio?')),
				false,
			);
			const kiroConfig = JSON.parse(fs.readFileSync(path.join(tempHome, '.kiro', 'settings', 'mcp.json'), 'utf8'));
			assert.deepEqual(kiroConfig.mcpServers.obstudio.headers, { 'X-Observer-Test': 'preserved' });

			await vscode.commands.executeCommand(bundleVersion, 'codex', '99.0.0');
			fs.unlinkSync(path.join(tempHome, '.cursor', 'skills', 'otel-audit', 'SKILL.md'));
			assert.deepEqual(await vscode.commands.executeCommand(refresh), ['Cursor'], 'a newer bundle should stay installed while another agent refreshes');
			assert.equal(await vscode.commands.executeCommand(bundleVersion, 'codex'), '99.0.0');
			await vscode.commands.executeCommand(bundleVersion, 'codex', extension.packageJSON.version);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			cleanupTempDir(tempHome);
		}
	});

	test('automatic Kiro integration repairs stale stdio fields without losing policy', async function () {
		this.timeout(30_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const kiroConfigPath = path.join(tempHome, '.kiro', 'settings', 'mcp.json');
		const originalKiroConfigPath = originalHome ? path.join(originalHome, '.kiro', 'settings', 'mcp.json') : '';
		const originalSnapshot = snapshotFile(originalKiroConfigPath);
		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			const managedSkillDir = path.join(tempHome, '.kiro', 'skills', 'obstudio', 'otel-instrument');
			fs.mkdirSync(managedSkillDir, { recursive: true });
			fs.mkdirSync(path.dirname(kiroConfigPath), { recursive: true });
			fs.writeFileSync(path.join(managedSkillDir, 'SKILL.md'), '# Kiro skill\n', 'utf8');
			fs.symlinkSync(
				path.join('obstudio', 'otel-instrument'),
				path.join(tempHome, '.kiro', 'skills', 'otel-instrument'),
			);
			fs.writeFileSync(
				kiroConfigPath,
				JSON.stringify({
					kiroSetting: 'preserved',
					mcpServers: {
						obstudio: {
							url: sharedMcpUrl,
							command: '/tmp/stale-obstudio',
							args: ['--stale'],
							headers: { 'X-Observer-Test': 'preserved' },
							env: { OBSERVER_MODE: 'preserved' },
							oauth: { clientId: 'preserved' },
							oauthScopes: ['observer.read'],
							autoApprove: ['observer_status'],
							disabled: true,
							disabledTools: ['observer_clear'],
						},
						existingKiro: {
							command: 'existing-kiro',
							args: ['--serve'],
						},
					},
				}, null, 2),
				'utf8',
			);

			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === sharedObserver.baseUrl),
				20_000,
			);

			const configured = await vscode.commands.executeCommand<string[]>(
				'observability-studio.internal.configureDetectedAgentIntegrations',
			);
			assert.deepEqual(configured, ['Kiro']);

			await assertJSONMCPConfigured([kiroConfigPath], 'obstudio', sharedMcpUrl, false);
			await assertKiroMCPPolicyPreserved(
				[kiroConfigPath],
				{
					'X-Observer-Test': 'preserved',
				},
			);
			const repairedKiroConfig = JSON.parse(await waitForFileText(kiroConfigPath));
			assert.deepEqual(repairedKiroConfig.mcpServers.obstudio.env, { OBSERVER_MODE: 'preserved' });
			assert.deepEqual(repairedKiroConfig.mcpServers.obstudio.oauth, { clientId: 'preserved' });
			assert.deepEqual(repairedKiroConfig.mcpServers.obstudio.oauthScopes, ['observer.read']);
			await assertJSONMCPPreservesExistingServer(
				[kiroConfigPath],
				'existingKiro',
				'existing-kiro',
				'kiroSetting',
				'preserved',
			);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			restoreSnapshot(originalSnapshot);
			cleanupTempDir(tempHome);
		}
	});

	test('automatic Kiro integration preserves repeated conflicts and isolates failures', async function () {
		this.timeout(30_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const kiroConfigPath = path.join(tempHome, '.kiro', 'settings', 'mcp.json');
		const originalKiroConfigPath = originalHome ? path.join(originalHome, '.kiro', 'settings', 'mcp.json') : '';
		const originalSnapshot = snapshotFile(originalKiroConfigPath);
		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;
		const skillsRoot = path.join(tempHome, '.kiro', 'skills');
		const backupSkill = path.join(skillsRoot, '.obstudio-skill-backups', 'otel-audit');
		const conflictingSkill = path.join(skillsRoot, 'otel-audit');

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			fs.mkdirSync(backupSkill, { recursive: true });
			fs.mkdirSync(conflictingSkill, { recursive: true });
			fs.mkdirSync(path.dirname(kiroConfigPath), { recursive: true });
			fs.writeFileSync(path.join(backupSkill, 'first.txt'), 'first', 'utf8');
			fs.writeFileSync(path.join(conflictingSkill, 'second.txt'), 'second', 'utf8');

			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === sharedObserver.baseUrl),
				20_000,
			);

			const configured = await vscode.commands.executeCommand<string[]>(
				'observability-studio.internal.configureDetectedAgentIntegrations',
			);
			assert.deepEqual(configured, ['Kiro']);

			assert.equal(fs.readFileSync(path.join(backupSkill, 'first.txt'), 'utf8'), 'first');
			assert.equal(fs.readFileSync(path.join(conflictingSkill, 'second.txt'), 'utf8'), 'second');
			assert.equal(
				fs.existsSync(path.join(skillsRoot, 'obstudio', 'otel-audit', 'SKILL.md')),
				true,
			);
			await assertJSONMCPConfigured([kiroConfigPath], 'obstudio', sharedMcpUrl, false);

			fs.rmSync(kiroConfigPath);
			fs.mkdirSync(kiroConfigPath);
			const skipped = await vscode.commands.executeCommand<string[]>(
				'observability-studio.internal.configureDetectedAgentIntegrations',
			);
			assert.deepEqual(skipped, []);
			const runtimeState = await vscode.commands.executeCommand<RuntimeState>(
				'observability-studio.internal.getRuntimeState',
			);
			assert.equal(runtimeState.observerUrl, sharedObserver.baseUrl);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			restoreSnapshot(originalSnapshot);
			cleanupTempDir(tempHome);
		}
	});

	test('re-enabling integrations rewrites obstudio without duplicating MCP entries', async function () {
		this.timeout(30_000);

		const tempHome = fs.mkdtempSync(path.join(os.tmpdir(), 'obstudio-home-'));
		const originalHome = process.env.HOME;
		const originalUserProfile = process.env.USERPROFILE;
		const codexConfigPath = path.join(tempHome, '.codex', 'config.toml');
		const cursorConfigPath = path.join(tempHome, '.cursor', 'mcp.json');
		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(
			path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;

		process.env.HOME = tempHome;
		process.env.USERPROFILE = tempHome;

		try {
			fs.mkdirSync(path.join(tempHome, '.codex'), { recursive: true });
			fs.mkdirSync(path.join(tempHome, '.cursor'), { recursive: true });

			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => Boolean(value && value.sharedMode && value.observerUrl === sharedObserver.baseUrl),
				20_000,
			);

			await vscode.commands.executeCommand('observability-studio.configureCodexMCP');
			await vscode.commands.executeCommand('observability-studio.configureCursorMCP');
			await vscode.commands.executeCommand('observability-studio.configureCodexMCP');
			await vscode.commands.executeCommand('observability-studio.configureCursorMCP');

			const codexConfig = await waitForFileText(codexConfigPath);
			assert.equal((codexConfig.match(/\[mcp_servers\.obstudio\]/g) ?? []).length, 1);
			assert.equal((codexConfig.match(/# BEGIN OBSTUDIO MCP CONFIG/g) ?? []).length, 1);
			assert.ok(codexConfig.includes(`url = "${sharedMcpUrl}"`));

			const cursorConfig = JSON.parse(await waitForFileText(cursorConfigPath));
			assert.equal(Object.keys(cursorConfig.mcpServers).filter((name) => name === 'obstudio').length, 1);
			assert.equal(cursorConfig.mcpServers.obstudio.type, 'http');
			assert.equal(cursorConfig.mcpServers.obstudio.url, sharedMcpUrl);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
			process.env.HOME = originalHome;
			process.env.USERPROFILE = originalUserProfile;
			cleanupTempDir(tempHome);
		}
	});

	test('openObserver exposes validator summary for a shared backend', async function () {
		this.timeout(30_000);

		const extension = await getExtension();
		const sharedObserver = await startSharedObserver(path.join(extension.extensionPath, 'dist', 'observer', 'obstudio'));
		const config = vscode.workspace.getConfiguration('observability-studio');

		try {
			await config.update('sharedObserverUrl', `${sharedObserver.baseUrl}/mcp`, vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.openObserver');

			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => {
					if (!value) {
						return false;
					}
					return value.panelVisible
						&& value.sharedMode
						&& value.observerUrl === sharedObserver.baseUrl
						&& typeof value.panelHtml === 'string'
						&& value.panelHtml.includes('main.js')
						&& typeof value.validatorSummaryUrl === 'string';
				},
				20_000,
			);

			assert.equal(state.panelHtml?.includes('<iframe '), false, 'observer UI should be the top-level webview');
			assert.ok(state.panelHtml?.includes('<div id="root"></div>') && state.panelHtml.includes('main.js'));

			const idleSummary = await waitFor(
				() => fetchJson(state.validatorSummaryUrl!),
				(value) => value?.enabled === true && value?.status === 'idle',
				20_000,
			);
			assert.equal(idleSummary.enabled, true);
			assert.equal(idleSummary.hasResult, false);

			const runUrl = state.validatorSummaryUrl!.replace('/api/query/validation/summary', '/api/validation/run');
			const runSummary = await postJson(runUrl);
			assert.equal(runSummary.enabled, true);

			const readySummary = await waitFor(
				() => fetchJson(state.validatorSummaryUrl!),
				(value) => value?.enabled === true && value?.hasResult === true,
				20_000,
			);
			assert.equal(readySummary.enabled, true);
			assert.equal(readySummary.hasResult, true);
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
		}
	});

	test('openObserver retries when the shared backend health check times out once', async function () {
		this.timeout(30_000);

		const extension = await getExtension();
		const sharedObserver = await startSlowSharedObserver(
			750,
			String(extension.packageJSON.version),
		);
		const config = vscode.workspace.getConfiguration('observability-studio');
		const sharedMcpUrl = `${sharedObserver.baseUrl}/mcp`;

		try {
			await config.update('sharedObserverUrl', sharedMcpUrl, vscode.ConfigurationTarget.Global);
			await vscode.commands.executeCommand('observability-studio.openObserver');

			const state = await waitFor(
				() => Promise.resolve(vscode.commands.executeCommand<RuntimeState>('observability-studio.internal.getRuntimeState')),
				(value) => {
					if (!value) {
						return false;
					}
					return value.panelVisible
						&& value.sharedMode
						&& value.observerUrl === sharedObserver.baseUrl
						&& typeof value.panelHtml === 'string'
						&& value.panelHtml.includes('main.js');
				},
				20_000,
			);

			assert.equal(state.sharedMode, true);
			assert.equal(state.observerUrl, sharedObserver.baseUrl);
			assert.equal(state.panelHtml?.includes('<iframe '), false);
			assert.ok(state.panelHtml?.includes('main.js'),
				'observer panel should load the bundled client after retrying a timeout');
		} finally {
			await config.update('sharedObserverUrl', '', vscode.ConfigurationTarget.Global);
			await sharedObserver.dispose();
		}
	});
});
