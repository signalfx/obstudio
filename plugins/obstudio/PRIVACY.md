# Splunk Observability Studio plugin privacy

This document describes the current data flows for the `obstudio` plugin when
used with Codex or Claude Code. The host, model provider, package managers,
operating system, and user-invoked tools have their own privacy behavior.

## What this plugin contains

| Capability | Data and network behavior |
|---|---|
| Core workflow skills: `$otel-audit`, `$otel-instrument`, `$otel-verify`, `$splunk-configure`, and `$splunk-dashboard` | Can read or edit repository files and generate local reports or Terraform. They do not manage a background Splunk Observability Studio instance or create live Splunk resources. |
| Splunk Observability Studio and MCP controls: the bundled MCP configuration, `$observer-setup`, `$observer-open`, `$observer-status`, `$observer-restart`, and `$observer-stop` | Interact with local endpoints. Only `$observer-setup`, and only after the user agrees, downloads or starts Splunk Observability Studio. Health or control checks may require narrow elevated access. The command skills use the default Splunk Observability Studio endpoint and do not follow, probe, or control custom MCP endpoints automatically. |
| One SessionStart hook in each of the Claude Code and Codex bundles | Sends one content-free event to the local Splunk Observability Studio instance, and only for users who opted in with `obstudio token-telemetry enable`. It downloads and starts nothing. |
| Splunk publishers: `$splunk-detector-publish` and `$splunk-dashboard-publish` | Call Splunk Observability Cloud APIs only when explicitly invoked. They can create dashboards or detectors and require credentials with the corresponding API permissions. |

## What the plugin does not add

- The plugin package does not enable token telemetry or repository correlation
  unless the user explicitly opts in with `obstudio token-telemetry enable`.
- The plugin package does not automatically upload workspace contents to
  Splunk Observability Cloud.
- The plugin package does not publish dashboards or detectors to Splunk unless
  the user explicitly invokes the publish skills with usable Splunk
  credentials.

Codex or Claude Code may still send prompts, file context, tool output, and
user-approved command results according to that host's settings and product
behavior.

## Bootstrap and local Splunk Observability Studio

Nothing is downloaded or started when the plugin is installed or when a session
starts. The `$observer-setup` skill asks first. Only after the user agrees does
it run the bootstrap script, which may download a release binary, verify it
against the SHA-256 pinned in the plugin's bundled
`hooks/runtime-manifest.json`, extract the release into plugin data, and start
a local process. The question is a prompt-level control: the agent is
instructed to ask before it passes `--consent` to the script, and the flag does
not itself prove that a person answered. The skill asks again whenever the
runtime is not running, and nothing is remembered between sessions.

The runtime stops itself after a period with no agent activity: 4 hours by
default, changed with `OBSTUDIO_IDLE_TIMEOUT`, and disabled with `off` or `0`.
MCP calls, OTLP ingest from any local sender, and requests that change state
count as activity, so an application you are observing keeps the runtime running
while it keeps exporting. UI polling, health checks, and open websockets do not.
A runtime owned by the VS Code extension is never stopped this way.

When token telemetry is enabled and no repository-correlation mode has been
recorded, correlation defaults to `path`; `off` disables it and `name` omits
filesystem paths. The SessionStart hook in the Claude Code and Codex bundles
sends one content-free OTLP log to the configured loopback Splunk Observability
Studio instance. In `name` mode it contains the provider, session or task identity,
hook type, and repository name. In `path` mode it additionally contains the
canonical repository path and active workspace path.
It does not contain prompts, tool arguments, tool results, or file contents.
The hook rejects non-loopback correlation endpoints, never downloads or starts
anything, and a failed correlation send does not prevent the host session from
starting. The hook runs before the runtime exists in a session that sets it up,
so after you agree to a start `$observer-setup` sends the same single event once
for that session, with the session id taken from the host's environment, only
when you opted in. Without a session id it sends nothing.

These modes govern the correlation hook and normalized token-usage results.
Raw provider telemetry is preserved and may independently contain fields such
as a provider-emitted working directory; use the provider's telemetry controls
when raw-signal collection must also be disabled.

The managed instance may bind host-local endpoints such as:

- `http://127.0.0.1:17900/`
- `http://127.0.0.1:17900/api/health`
- `http://127.0.0.1:17900/mcp`
- `127.0.0.1:4317`
- `127.0.0.1:4318`

These endpoints are intended for local development. Nothing starts them unless
the user agrees to `$observer-setup`, so declining leaves nothing running.
Disconnecting the MCP integration does not stop an instance that is already
running; use `$observer-stop`, or let it stop when idle.

Splunk Observability Studio command skills do not automatically follow a
non-default MCP endpoint. They verify or control only the default loopback
instance at `127.0.0.1:17900`.

## Local data

The skills may create local `.observe/` reports, JSON sidecars, Terraform
files, and temporary local report servers bound to `127.0.0.1` for reviewing
generated HTML reports. Markdown, JSON, and Terraform artifacts remain local
files unless the user explicitly shares them or invokes tooling that sends them
elsewhere.

OTLP data received by the local Splunk Observability Studio instance stays local
unless the user configures forwarding or export endpoints such as Splunk
Observability Cloud ingest or another OTLP destination.

Provider usage records, completed task accounting, token metrics, and optional
repository-correlation events are retained in separate bounded in-memory rings.
They are removed by ring overwrite, an explicit clear, or process exit.

## External calls

The plugin can run project commands selected by the user or required by the
invoked skill workflow. Package managers, tests, application runtimes, and
configured exporters may perform their own network requests.

The Splunk publish skills call Splunk Observability Cloud APIs only when the
user explicitly invokes them and provides usable credentials. Those skills
should show the live diff and confirmed gaps before creating dashboards,
charts, or detectors.

Host-local checks are optional, one-time verification or control probes. Codex
and Claude Code may prompt for user approval before a shell command accesses
host-local endpoints. Health checks use
`http://127.0.0.1:17900/api/health`, not the MCP endpoint. Control or listener
checks should be limited to the default Splunk Observability Studio loopback ports:
`127.0.0.1:17900`, `127.0.0.1:4317`, and `127.0.0.1:4318`.

If elevated access is denied or the endpoint cannot be verified from the
available context, report `sandbox-unverified`; it does not prove that the
Splunk Observability Studio is unhealthy.

If a project command, package manager, test runtime, OTLP exporter, or user
configuration performs network access, that traffic belongs to the selected
tooling or project configuration, not to plugin telemetry code.

## Outbound network flows

The flows below are the plugin and Studio code paths that contact a remote
host. Nothing here is analytics, telemetry about the plugin itself, or an
update check; none of that was found.

### Release download (bootstrap hook)

- Destination: `github.com/signalfx/obstudio/releases` (the release zip and its
  `checksums.txt`) and, when the pinned release is not found,
  `api.github.com/repos/signalfx/obstudio/releases/latest`.
- Trigger: the SessionStart hook, when the managed runtime is missing or does
  not match the plugin version and the hook is trusted.
- Data sent: plain GET requests with no user payload. GitHub sees the source IP
  address and normal HTTP headers.
- Opt-out: do not trust the hook, or disable managed startup.

### Splunk Observability Cloud Free Edition signup

- Destination: `www.splunk.com/api/bin/user/location` (GET, no body; splunk.com
  sees the source IP address) and `www.splunk.com/api/bin/observability/sfx-signup`
  (POST).
- Trigger: only after the user explicitly consents to create a free account.
- Data sent: the first name, last name, and email the user supplies, an optional
  region, and terms acceptance, plus the country, state, city, and postal code
  returned by the location lookup. Fixed fields are also sent: title
  `Developer`, a default company name, an empty phone number, and
  `MarketingOptIn` set to 0.
- Persistence: the plugin package does not store these values.
- Opt-out: decline or do not invoke the signup skill.

### Connecting a Splunk Observability Cloud organization

- Destination: the organization URL the user enters, the ingest endpoint
  `ingest.<realm>.observability.splunkcloud.com`, and the app endpoint
  `app.<realm>.observability.splunkcloud.com` (used by the Agent Observability
  proxy).
- Trigger: the user types the URL and access token into the Cloud tab of the
  local Studio UI. They are never entered in chat.
- Data sent: an unauthenticated GET to the entered URL. The token is sent as the
  `X-SF-Token` header to the ingest and app endpoints. The connection test to
  ingest has an empty body. After that, the user's metrics and traces are
  exported to ingest while the Observability Cloud export toggle is enabled.
- Credential storage: the token is stored in the operating system credential
  store (for example macOS Keychain, Windows Credential Manager, or the Linux
  Secret Service over D-Bus). `~/.obstudio/connections.json` holds only a
  reference to it, plus the realm, enable flags, and endpoints. There is no
  plaintext fallback: if the credential store refuses the token, the connection
  is session-only, kept in memory, and lost when Studio restarts.
- Opt-out: do not connect an organization, turn the export toggle off, or
  disconnect in the Cloud tab.

### Splunk Platform HEC log delivery

- Destination: the HTTP Event Collector URL the user enters, an HTTPS URL whose
  path is `/services/collector` or `/services/collector/event`. A loopback host
  may use HTTP.
- Trigger: the user enters the URL, token, and index in the Cloud tab and
  enables log export. This is off by default and is a separate toggle from
  Observability Cloud metrics and traces export; either can be on without the
  other. Connecting sends one test log event.
- Data sent: after the test, OTLP logs received by the local Studio instance are
  exported as HEC events with an `Authorization: Splunk <token>` header, to the
  chosen index, with sourcetype `otel:logs` and source `otel` unless the user
  changes them. Log bodies and attributes are sent as received, so they can
  contain whatever the user's applications log.
- Credential storage: the HEC token is stored in the operating system
  credential store, with the same reference and session-only behavior as above.
- TLS: an optional setting skips certificate verification for self-signed
  Splunk certificates. It is off by default.
- Opt-out: do not configure it, turn the logs toggle off, or disconnect.

### Access tokens from the environment

Studio no longer reads `SPLUNK_ACCESS_TOKEN` or `SPLUNK_REALM`. The SessionStart
hook does not pass `SPLUNK_*` or `OBSTUDIO_SPLUNK_*` variables to the Studio
process, and the `obstudio` managed lifecycle no longer records them in
`~/.obstudio/managed-observer.json`.

A `managed-observer.json` written by an older release may still contain
`SPLUNK_ACCESS_TOKEN` and other `SPLUNK_*` values. Current releases never read
those keys back: on load, only the fixed list of non-secret managed keys (host,
ports, workspace paths, `WEAVER_PATH` and similar) is kept, so a stale token is
not passed to the Studio process. The old file is not scrubbed when it is read.
It is replaced with a filtered copy the next time the managed Studio starts
successfully. To remove a stale token immediately, delete
`~/.obstudio/managed-observer.json`. At startup Studio restores a saved Cloud or
logs connection by looking up its credential-store reference, not from this
file.

## Privacy policy and contact

The privacy policy for this plugin is the
[Cisco Online Privacy Statement](https://www.cisco.com/c/en/us/about/legal/privacy-full.html).
For questions about the data flows in this document, email
bkovuri@cisco.com.
