# Splunk Observability Studio

Splunk Observability Studio is a local OpenTelemetry collector and explorer.
It receives OTLP traces, metrics, and logs, keeps them in bounded memory, and
makes the same evidence available through a browser UI, REST API, and MCP tools.

## Quick start

From the repository root or from `observer/`, run `make run`. The
`observer/Makefile` delegates to the root build, so the command behaves the
same in either directory. To run an extracted release instead, use:

```bash
./obstudio
```

Examples in this guide use the release binary. For a source build, run them
from the repository root and replace `./obstudio` with `./build/obstudio`.

Splunk Observability Studio starts these local endpoints:

| Service | Default endpoint |
|---|---|
| Splunk Observability Studio UI and REST API | `http://127.0.0.1:17900` |
| MCP | `http://127.0.0.1:17900/mcp` |
| OTLP/HTTP | `http://127.0.0.1:4318` |
| OTLP/gRPC | `127.0.0.1:4317` |

These are the ports obstudio expects, and the bundled skills all pin the default
UI port `17900`. If `17900` is taken, the preferred fix is to **free it** (stop
whatever is holding it) rather than move obstudio. As a last-resort break-glass
option — knowing it breaks every bundled skill — you can move the UI, REST, and
MCP listener with `OBSTUDIO_PORT=41234 ./obstudio` (or `./obstudio --port=41234`);
the OTLP receiver ports move independently with `OTLP_HTTP_PORT` / `OTLP_GRPC_PORT`.

## Sending telemetry

Install your application's OpenTelemetry SDK or auto-instrumentation first.
Then run these commands in the shell that starts your application:

```bash
export OTEL_EXPORTER_OTLP_ENDPOINT="http://127.0.0.1:4318"
export OTEL_EXPORTER_OTLP_PROTOCOL="http/protobuf"
export OTEL_TRACES_EXPORTER=otlp
export OTEL_METRICS_EXPORTER=otlp
export OTEL_LOGS_EXPORTER=otlp
export OTEL_SERVICE_NAME=my-service
```

Exporter packages and environment-variable support vary by language. The
Splunk Observability Studio skills can audit and configure a service when you
do not already have an OpenTelemetry setup.

Start the application, exercise a real request, and open
`http://127.0.0.1:17900`. Use **Live** or press `P` while the UI is focused
to pause and resume updates.

## Explore and validate

| View | Use it to... |
|---|---|
| **Overview** | Review the latest audit score, findings, and next workflow step. |
| **Services** | Compare request volume, errors, and duration by service. |
| **Traces** | Follow request waterfalls, dependencies, attributes, and errors. |
| **Metrics** | Inspect metric types, dimensions, resources, and retained points. |
| **Logs** | Filter structured messages and follow trace correlations. |
| **Validation** | Find OpenTelemetry semantic-convention problems. |
| **Dashboards** | Preview generated dashboard Terraform against local data. |
| **Cloud** | Configure optional Splunk Observability Cloud export. |

Dashboard previews are approximate because SignalFlow runs in Splunk
Observability Cloud. Missing local series are shown as empty panels rather than
fabricated data.

### Validation

Open **Validation** and run an analysis after telemetry arrives. Splunk
Observability Studio uses the bundled `weaver` runtime and retains the latest
result. New telemetry marks that result stale until validation is refreshed.

### MCP tools

Developers normally ask the connected agent a question instead of sending
JSON-RPC to `/mcp` directly. The core tools let an agent:

- list and inspect traces with `observer_traces_overview` and
  `observer_trace_detail`;
- list and inspect metrics with `observer_metrics_overview` and
  `observer_metric_detail`;
- search logs with `observer_logs_overview`;
- inspect, analyze, or refresh validation with `observer_validation_status`,
  `observer_validation_analyze`, and `observer_validation_refresh`;
- answer task-level token questions with `observer_token_usage_overview`;
- inspect endpoints and counts with `observer_status`; and
- delete retained telemetry with `observer_clear`.

`observer_validation_analyze` runs validation when no result exists. When its
retained result is stale, it returns that analysis with a freshness notice.
Use `observer_validation_refresh` only when you explicitly want a new run.

## Coding-agent token telemetry

Token telemetry supports **Codex and Claude Code only** and is configured
through the standalone `obstudio` CLI. Installation does not change provider
routing; enablement is explicit.

Enable providers and inspect the same targets:

```bash
./obstudio token-telemetry enable --target=codex,claude-code
./obstudio token-telemetry status --target=codex,claude-code
```

Running `enable` replaces recognized provider OTLP routes; there is no separate
force flag. Splunk Observability Studio does not save the replaced destinations.
`disable` removes only unchanged values managed by Splunk Observability Studio
and leaves later edits alone.

The default sends logs to `http://127.0.0.1:4318/v1/logs` and derives the
matching trace and metric endpoints.

If Splunk Observability Studio uses a custom OTLP/HTTP port, pass its full logs
endpoint:

```bash
./obstudio token-telemetry enable --target=codex,claude-code --endpoint=http://127.0.0.1:14318/v1/logs
```

### Choose repository correlation

New targets default to `path`. For an existing target, omitting
`--repository-correlation` preserves its recorded setting.

| Mode | Data added by Splunk Observability Studio |
|---|---|
| `path` | Repository name plus canonical repository and workspace paths; supports exact-path queries. |
| `name` | Repository name without filesystem paths. |
| `off` | No normalized repository correlation. |

Claude Code repository correlation requires the Splunk Observability Studio
plugin's SessionStart hook to emit a session association event. That hook is
the only one the plugin registers in each host, and it never downloads or starts
anything. Codex can also derive repository context from working-directory data
in its task spans.

For example:

```bash
./obstudio token-telemetry enable --target=claude-code --repository-correlation=name
```

These modes do not rewrite raw provider telemetry, which can still include a
provider-supplied working directory.

### Verify token accounting

1. Start Splunk Observability Studio, enable the provider, and fully restart
   every affected Codex or Claude process. Start a new task or session.
2. Run `$otel-audit` as the only work in a fresh Codex task, or run
   `/otel-audit` in a fresh Claude Code session. Plugin users can use the
   namespaced `/obstudio:otel-audit` form.
3. Keep the provider process running while you inspect its live Logs, Traces,
   Metrics, and Services views.
4. In an MCP-enabled task, ask one of these questions:

   - “How many tokens did the latest audit use? Include coverage and accounting
     status.”
   - “Break the latest audit down into input, cache, output, and reasoning
     tokens. Show unknown values as unknown.”
   - “How many tokens did conversation `<conversation-id>` use?”
   - “How many tokens did the latest audit in repository
     `<repository-name-or-path>` use?”

The agent calls `observer_token_usage_overview` for you. Read its result as
follows:

- **Measurement:** `status` says whether Splunk Observability Studio retained
  usable token data. Unknown values remain unknown rather than being treated as
  zero.
- **Accounting:** `accountingStatus` describes completeness. Splunk
  Observability Studio reconciles overlapping logs, spans, and metrics instead
  of adding duplicate measurements.
- **Repository attribution:** `repositoryCorrelationStatus` describes whether
  Splunk Observability Studio could associate the task with a repository.
  Repository filters exclude tasks whose association cannot be proven.
- **Live views:** Services lists telemetry producers, not operating-system
  processes. Keep the provider process running while demonstrating its traces,
  logs, metrics, and service entry; those signals leave the UI when it
  disconnects.
- **Completed usage:** Token accounting is retained separately after a process
  disconnects. It remains queryable until Splunk Observability Studio is
  cleared, exits, or overwrites that bounded history.
- **Trace retention:** Splunk Observability Studio protects recent provider
  traces from unrelated telemetry while the producer is connected. A compacted
  trace shows a lower-bound span count such as `8+` without changing service
  aggregates or validation results.

When finished, remove unchanged routes managed by Splunk Observability Studio:

```bash
./obstudio token-telemetry disable --target=codex,claude-code
```

`disable` also removes each target's saved repository-correlation setting. To
keep token telemetry enabled without normalized repository attribution, use
`enable` with `--repository-correlation=off` instead.

### Codex

By default, Codex CLI, IDE, and Desktop processes share
`~/.codex/config.toml`; when `CODEX_HOME` is set, token setup uses
`$CODEX_HOME/config.toml`. Restart each process after an exporter change.

| Existing Codex configuration | What `enable` does |
|---|---|
| No exporter | Adds a Splunk Observability Studio-managed local exporter. |
| Recognized inline assignment | Replaces and manages the complete exporter assignment. |
| Canonical OTLP/HTTP table with an endpoint | Redirects and manages its endpoint and protocol entries while preserving headers and unrelated settings. |
| Compatible canonical table without an endpoint | Completes the route and manages its endpoint and protocol entries. |
| Unsupported, malformed, or multiply defined exporter | Stops without editing the configuration. |

While enabled, Codex's exporters for logs, traces, and metrics point to Splunk
Observability Studio. `disable` removes unchanged managed routes and does not
recover previous destinations. Codex token histograms remain visible in
Metrics, but their current points do not have stable task or turn identifiers.
Correlated totals therefore use the richer Codex logs and task spans.

### Claude Code

- An active `ENABLE_BETA_TRACING_DETAILED` and `BETA_TRACING_ENDPOINT` pair
  overrides the standard log and trace exporters. `enable` manages and
  normalizes that active pair to Splunk Observability Studio.
- Existing generic OTLP endpoint and protocol values are redirected and
  managed. Required signal-specific routes are written locally even when
  matching values are inherited.
- A local override re-enables an OTel SDK disabled by inherited or configured
  settings. Existing interval, temporality, TLS, header, and unrelated settings
  remain unchanged.
- Removing a managed local override can expose an unchanged inherited or
  higher-precedence route. Splunk Observability Studio does not restore that route.

## Optional Splunk Observability Cloud forwarding

Use **Cloud** to forward metrics and traces to Observability Cloud and
[logs to Splunk Platform through HEC](../docs/USER.md#splunk-platform-logs-hec)
while keeping received telemetry available locally.

## REST API

The REST API uses the Splunk Observability Studio UI base URL. Common routes are:

- health and endpoint status: `GET /api/health`;
- traces: `GET /api/query/traces` and
  `GET /api/query/traces/{traceId}`;
- metrics, logs, and counts: `GET /api/query/metrics`,
  `GET /api/query/logs`, and `GET /api/query/stats`;
- validation: `GET /api/query/validation/summary`,
  `POST /api/validation/analyze`, and `POST /api/validation/refresh`;
- live updates: `GET /api/ws` (WebSocket);
- audit and dashboard data: `GET /api/audit/score` and
  `GET /api/dashboards/preview`; and
- retained telemetry deletion: `DELETE /api/data`.

## Environment variables

`OBSTUDIO_PORT`, `OTLP_HTTP_PORT`, and `OTLP_GRPC_PORT` move the three listeners
independently (the UI/REST/MCP port defaults to `17900`; `--port` also sets it
and takes precedence over `OBSTUDIO_PORT`). Note that the bundled skills pin the
default UI port `17900`, so moving it is a last-resort break-glass action that
breaks those skills — if `17900` is occupied, free it in preference to moving
obstudio. `OBSTUDIO_WORKSPACE_ROOT` selects the workspace used for audit and
dashboard files, while `OBSTUDIO_AUDIT_REPORT` selects the audit shown in
Overview. Use `./obstudio --env-file <path>` for another startup env file.

`OBSTUDIO_IDLE_TIMEOUT` sets how long a runtime started for an agent session
(by `obstudio start` or by the Claude Code or Codex plugin's setup) waits with
no agent activity before it stops itself. It takes a duration such as `90m`,
defaults to `4h`, and `off` or `0` disables it. MCP calls, OTLP ingest on
`4317` and `4318`, and requests that change state count as activity. UI
polling, health checks, and open websockets do not. A standalone run, and a
runtime owned by the VS Code extension, never stop this way.

### Adoption and usage telemetry

This is telemetry about Splunk Observability Studio itself, not about your
application. It is separate from the OpenTelemetry settings you use to send your
own telemetry, which is why its variables carry `AU` in their names. It is sent
only when both of these hold:

- `telemetry.enabled` is `true` in `~/.obstudio/config.yaml` (see
  `./obstudio telemetry status`). The setting is read on every record and again
  before each export, so turning it off takes effect without a restart and
  discards anything not yet sent.
- `OBSTUDIO_AU_TELEMETRY_ENDPOINT` is set to the base URL of the ingest proxy, for
  example `https://ingest.example.com`, with no path. There
  is no default, so a build sends nothing until it is pointed somewhere.

`OBSTUDIO_AU_TELEMETRY_INTERVAL` overrides the 60 second export interval with a
duration such as `10s`.

The startup banner has an `A&U telemetry:` line that shows the proxy URL, or says
that reporting is off or paused by `telemetry.enabled`.

Today it sends two counters over OTLP/HTTP with delta temporality:
`obstudio.observer.start.count` (`status`) and `obstudio.observer.stop.count`
(`reason`). Every data point carries these resource attributes: `service.name`,
`service.version`, `os.type`, `host.arch`, `obstudio.launcher`, and, when it can
be worked out, `obstudio.user_hash`. The stop count is exported when the observer
shuts down cleanly, so a crash or a kill loses it.

`obstudio.user_hash` is a consistent identifier for one user on one machine, used
only to count distinct installs and users. It is the first 16 hex characters of
the SHA-256 of `<host.id>:<user name>`, where `host.id` is the OpenTelemetry host
ID (the machine ID on Linux, the platform UUID on macOS, the machine GUID on
Windows) and the user name is the effective user from Go's `os/user.Current()`.
Neither input is sent, and the hash is not meant to be reversed. If either input
cannot be determined, for example in a container whose user has no account entry,
the attribute is left out and the observer logs that.

No signal identifies a repository yet. When one does, it will carry an optional
`obstudio.repo_hash`: the first 16 hex characters of the SHA-256 of the git
`origin` remote URL, normalized to lower case `host/path` with no scheme,
credentials, port, or `.git`, so everyone working on the same repository gets the
same value. It is left out when the folder is not in a git repository or has no
`origin` remote.

The proxy drops, without any error to the sender, a build whose `service.version`
is not a semantic version, so the observer refuses to send in that case and logs
why. Build with `make build`, which sets the version. A runtime started with
`obstudio start` does not receive these variables; run the binary directly to
test. Local setup and the dev proxy are described in the ingest proxy's notes,
not in this repository.

## Troubleshooting

- **Splunk Observability Studio will not start:** check `17900`, `4318`, and
  `4317` separately. The preferred fix is to **free** whichever port is busy so
  obstudio can use its defaults — the bundled skills pin `17900`, so freeing it
  beats moving obstudio. A foreign process on `17900` makes the binary fail loud
  with the same guidance. Only as a last resort (and knowing it breaks the
  bundled skills), move the busy listener with `OBSTUDIO_PORT` (or `--port`),
  `OTLP_HTTP_PORT`, or `OTLP_GRPC_PORT`.
- **Upgrading from a pre-cutover build (transitional):** an OLD obstudio may
  still be running on `:3000`. It does NOT hold `17900`, but it DOES still hold
  the shared OTLP ports `4317`/`4318`. An unpinned new launch therefore defers to
  it (exits 0) and the UI appears "missing" (still on `:3000`); a pinned launch
  fails loud on the OTLP ports. Fix: **stop the stale `:3000` instance** so the
  new one can take over. (This note is transitional and can be pruned a few
  releases after the cutover.)
- **No telemetry appears:** confirm that the SDK has OTLP exporters enabled,
  uses the expected protocol, sends to this instance's receiver ports, and
  reports the service name you expect.
- **Validation cannot run:** keep the bundled `weaver` binary beside
  `obstudio`, or make `weaver` available on `PATH`.
- **Agent telemetry is missing:** run
  `./obstudio token-telemetry status --target=<provider>`, restart the provider,
  and confirm that provider telemetry and MCP both reach the same instance.
- **Data disappeared:** Splunk Observability Studio storage is bounded and in
  memory. Clear, process exit, overwrite, and provider disconnect affect the
  views described above.

### Claude Desktop telemetry

Claude Desktop's active Setup profile takes precedence over user-level Claude
Code settings. `--target=claude-code` neither inspects nor edits that profile.
If the profile disables trace export or routes OTLP elsewhere, the running
Desktop process will not appear in Splunk Observability Studio even when
user-level status is enabled. A routed session appears in Services under its
reported resource name, commonly `claude-code` or `claude-code-desktop`.

For a non-destructive test while keeping any required organization profile:

1. Select an editable local Setup profile.
2. Enable Claude telemetry and enhanced traces, use OTLP/HTTP protobuf, and
   send logs, traces, and metrics to `http://127.0.0.1:4318`.
3. Fully restart the Desktop Code session after switching profiles.

If the profile is organization-locked or must retain a corporate destination,
use a separate Claude Code CLI process or ask the profile administrator to
route through Splunk Observability Studio. Only that administrator can change a
locked destination; Splunk Observability Studio cannot override or silently
replace it.

## Developing Splunk Observability Studio

OTLP/HTTP and OTLP/gRPC feed the bounded in-memory store. The Splunk
Observability Studio UI, REST API, and MCP tools query that same data.

| Path | Responsibility |
|---|---|
| `cmd/obstudio/` | CLI, installer, lifecycle, and process startup. |
| `internal/otlp/` | OTLP/HTTP and OTLP/gRPC receivers. |
| `internal/store/` | Bounded telemetry storage and subscriptions. |
| `internal/api/` | REST query and mutation handlers. |
| `internal/mcp/` | HTTP and stdio MCP tools. |
| `internal/web/` | Embedded UI, SPA fallback, and live updates. |
| `client/` | React UI built with esbuild. |

Run `make test` for Go tests and `make test-client` for the UI. See
[`CONTRIBUTING.md`](../CONTRIBUTING.md) for the full build, test, and pull
request workflow.
