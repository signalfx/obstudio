# Splunk Observability Studio plugin security

This document describes the current security model for the `obstudio` plugin
when used with Codex or Claude Code. It is a behavior contract for this plugin
package, not a guarantee about either host, model providers, package managers,
operating system services, or user-invoked third-party tools.

## Trust boundary

The plugin contains instructions, skills, assets, materialized skill
references, local Splunk Observability Studio MCP configuration, and a
bootstrap script that only the `$observer-setup` skill runs, after the user
agrees. Each bundle also registers one SessionStart hook that only reports
repository correlation for users who opted in, and never downloads or starts
anything. The active host decides
which skills to load, which tools to call, and which shell commands require
approval according to its configuration and product policy.

## Trust levels

| Capability | Access |
|---|---|
| Core workflow skills: `$otel-audit`, `$otel-instrument`, `$otel-verify`, `$splunk-configure`, and `$splunk-dashboard` | Can read or edit repository files, run project verification commands, and generate local reports or Terraform. These skills do not manage a background Splunk Observability Studio instance or create live Splunk resources. |
| Splunk Observability Studio and MCP controls: the bundled MCP configuration, `$observer-setup`, `$observer-open`, `$observer-status`, `$observer-restart`, and `$observer-stop` | Can connect to local endpoints. Only `$observer-setup`, after the user agrees, downloads or starts Splunk Observability Studio. Local health and control checks may require narrow elevated access. The command skills use the default Splunk Observability Studio endpoint and do not follow, probe, or control custom MCP endpoints automatically. |
| Splunk publishers: `$splunk-detector-publish` and `$splunk-dashboard-publish` | Can call Splunk Observability Cloud APIs and create confirmed detector or dashboard gaps when explicitly invoked with credentials that have the required permissions. `$splunk-dashboard-publish` can also delete leftover charts, but its skill text tells the agent to list each one in the confirmation diff and delete only the ones the user confirms. That is an instruction to the agent, not a technical enforcement. |

Configured OTLP exporters can send telemetry to their configured destinations.
Repository edits, project commands, process control, and Splunk publishing
require explicit user intent and remain subject to the active host's approval
policy. Process control should require ownership evidence, and local listener
checks should use only the documented Splunk Observability Studio health
endpoint and ports.

## Local listener exposure

The managed Splunk Observability Studio instance is intended to bind
loopback-local endpoints, including `127.0.0.1:17900`, `127.0.0.1:4317`, and
`127.0.0.1:4318`. The UI, REST API, MCP endpoint, and OTLP receivers should not
be exposed on public interfaces by default.

The bundled MCP server config points to `http://127.0.0.1:17900/mcp`. Splunk
Observability Studio command skills do not automatically follow non-default MCP
endpoints; they verify or control only the default loopback instance at
`127.0.0.1:17900`.

Health checks use `http://127.0.0.1:17900/api/health`, not the MCP endpoint.
When either host needs a shell-based host-local health or control check, it
should request the narrow permission required by that host before probing. If
permission is denied or the endpoint cannot be verified from the available
context, report `sandbox-unverified`, not unhealthy.

## Managed bootstrap boundary

The `$observer-setup` skill runs the bootstrap script with Python 3 on `PATH`
(`python3`, `python`, or Windows `py -3`). If no supported interpreter is
available, setup cannot run and the managed runtime is not prepared.

Nothing is downloaded or started until the user agrees when `$observer-setup`
asks. The script refuses to run without `--consent`, and it needs `--host claude`
or `--host codex` so that state and ownership are recorded for the right host.
The question is a prompt-level control: the agent is instructed to ask first,
and the flag records nothing and cannot prove that a person answered. Treat it
as a guardrail on a cooperative agent, not as enforcement against a hostile one.
The skill asks again whenever the runtime is not running.

After the user agrees, the bootstrap may:

- download the Splunk Observability Studio release binary whose version matches
  `plugin.json`, and only that version;
- verify its SHA-256 against the manifest shipped inside the plugin
  (`hooks/runtime-manifest.json`) and refuse to extract or run it on any
  mismatch;
- extract the release into plugin data;
- use the bundled plugin `.mcp.json` endpoint policy;
- start or reuse a local Splunk Observability Studio process unless the active
  host's bootstrap controls opt out of managed local startup.

Decline setup if you do not want plugin-managed binary download, checksum
validation, or local process startup.

The runtime stops itself after a period with no agent activity: 4 hours by
default, set with `OBSTUDIO_IDLE_TIMEOUT`, and disabled with `off` or `0`. MCP
calls, OTLP ingest, and requests that change state count as activity. UI
polling, health checks, and open websockets do not, so a forgotten browser tab
cannot keep it running. OTLP counts from any sender on this machine, because
the receiver cannot tell agent telemetry from the telemetry of an application
you are observing. An instrumented app or collector that keeps exporting
therefore keeps the runtime running, and the countdown starts once the traffic
stops. This is intentional: stopping the runtime under a live exporter would
drop that data without warning. A runtime owned by the VS Code extension is never
stopped this way. `$observer-stop` stops the runtime sooner.

### Pinned runtime

The runtime hashes are part of the reviewed plugin, not something fetched at
run time. `hooks/runtime-manifest.json` lists the SHA-256 of the archive for
each supported platform at the plugin's exact version. The setup script:

- downloads only `releases/download/v<plugin version>` and has no
  `releases/latest` path or fallback to another version;
- does not read `checksums.txt` from the release, so replacing release assets
  cannot change what the hook accepts;
- fails closed when the manifest is missing, malformed, does not match the
  plugin version, or has no entry for the platform, and when a downloaded
  archive does not match its pinned hash;
- has no setting that skips verification.

A new runtime reaches users only through a new plugin version whose manifest
was reviewed with it.

### Build provenance

The runtime archives are built by GitHub Actions from this public repository at
the release tag. The build is deterministic (pinned Go, Node, npm, GoReleaser
and Weaver, `-trimpath`, no VCS stamping, fixed file timestamps and modes). The
Prepare Release workflow builds the archives and commits their hashes into the
manifest. The Release workflow rebuilds them at the tag and refuses to publish
unless every hash matches the committed manifest. A weekly CI job also builds
twice and compares, to catch toolchain drift early.

The editor extension also owns the Splunk Observability Studio version on its
configured managed port. If that port contains a verified `obstudio` running
another version, the extension may stop it and start the bundled version. It
revalidates the listener PID and executable before graceful or forced
termination; ambiguous owners or processes other than `obstudio` are left
running and reported as requiring recovery.

## Reviewer summary: what runs, what is downloaded, which credentials are read

This section answers directory-review findings (`MCP_FORWARDS_CREDENTIAL_ENV`
and `RUNTIME_FETCH_EXEC`) from the repository alone. Without a user action,
every network call the plugin code makes goes to loopback, except the one-time
release download from GitHub described below, which happens only after the user
agrees to `$observer-setup`. Calls to Splunk happen only when
you invoke a tool that needs them: Free Edition region detection and signup
(see `PRIVACY.md`), the publisher skills, and export to your own Splunk
Observability Cloud organization once you configure it.

### What runs locally

| Component | What it does |
|---|---|
| `hooks/bootstrap_obstudio.py` | Prepares and starts the local Studio process, then exits. Run only by `$observer-setup`, after the user agrees. |
| `hooks/emit_repository_correlation.py`, launched by `hooks/emit_claude.cjs` (Claude Code) or directly by `hooks/codex-hooks.json` (Codex), on SessionStart | Send one content-free event to a loopback endpoint when the user opted in with `obstudio token-telemetry enable`, then exit. They download and start nothing. |
| Studio binary (`obstudio`) | Started by the setup script with `HOST=127.0.0.1`. Serves the UI, REST API, MCP, and OTLP receivers on loopback only. |
| `.mcp.json` | One HTTP MCP server at `http://127.0.0.1:17900/mcp`. It has no `env`, no `headers`, and no `${...}` expansion, so it forwards no credential. |
| `.claude-plugin/plugin.json` | Points at the correlation hook and `.mcp.json`. `.codex-plugin/plugin.json` points at the Codex correlation hook. It declares no `env` or `userConfig` and carries no secrets. |
| `skills/**` | Markdown instructions that the host agent reads. Any command they mention runs only if the user approves it under the host's own policy. |
| `skills/otel-instrument/scripts/resolve_ao_resources.py` | Resolves or creates an AO project and agent stream through the installed `splunk_ao` SDK or a loopback-only Studio API origin. It downloads nothing and executes nothing: it imports no `subprocess`, never calls `urlopen`, and never uses `exec`, `eval`, or `__import__`. Its only write is an evidence JSON file named by `--output`. |

### What is downloaded, and how it is verified

- Studio release zip (setup script, after the user agrees). Fetched only from
  `https://github.com/signalfx/obstudio/releases/download/v<plugin version>`,
  the release matching the plugin version. Before anything is extracted or
  executed, the script checks the zip entries for path traversal and verifies the
  archive SHA-256 against `hooks/runtime-manifest.json`, which ships inside the
  reviewed plugin (see "Pinned runtime"). It does not fetch `checksums.txt` and
  does not fall back to another release. A missing or invalid manifest, a missing
  platform entry, or a hash mismatch stops setup before extraction.
- OpenTelemetry Java agent (documentation only). `java.md` shows a template for
  the user's build or setup step. It requires an explicit pinned version from
  Maven Central and a SHA-256 the user records for that version, checked before
  the JVM loads the jar, and it forbids `latest` URLs. The plugin ships no
  version or hash of its own and never runs this command.
- No other plugin code downloads anything. Skill text that mentions package
  installation (`pip`, `npm`, Maven, Gradle) describes dependency changes made
  in the user's own project under the host's approval flow.

### Which credentials are read, and where they go

- The setup script and the correlation hook read no credentials. The setup
  script reads these environment variables: `OBSTUDIO_HEALTH_URL`,
  `OBSTUDIO_PLUGIN_HOST`, `PLUGIN_ROOT`, `CLAUDE_PLUGIN_ROOT`,
  `CLAUDE_PLUGIN_DATA`, `PLUGIN_DATA`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, and
  `OBSTUDIO_HOOK_EXECUTION_DEADLINE_SECONDS`. The correlation hook reads only
  `OBSTUDIO_PLUGIN_HOST` and `OBSTUDIO_TOKEN_TELEMETRY_STATE_PATH`.
- `CLAUDE_CONFIG_DIR` and `CODEX_HOME` are used only to locate a plugin data
  directory (`<config dir>/plugins/data/<plugin>-<marketplace>`, default
  `~/.claude` or `~/.codex`). Neither script reads a file from that directory
  for configuration or secrets.
- Files read: the plugin manifest, `.mcp.json`, `~/.obstudio/token-telemetry.json`
  (repository-correlation settings, no credentials, read by the correlation
  hook), and for Codex only `$CODEX_HOME/config.toml` (default
  `~/.codex/config.toml`).
- The repository-correlation event is POSTed only to a loopback
  `/v1/logs` endpoint. The hook rejects any other host or path.
- After the user agrees to a start, the setup script runs the same emitter once
  (`--current-session`) in a separate process, so the session that started the
  runtime is also correlated. It reads the session id from `CLAUDE_CODE_SESSION_ID`
  or `CODEX_SESSION_ID` (`CODEX_THREAD_ID` as a fallback), sends nothing without
  one or without the opt-in record, and its failure never affects setup.
- The Studio child process receives an allowlisted environment (`PATH`, `HOME`,
  temp and locale variables, proxy and CA-bundle variables, `WEAVER_PATH`,
  `MAX_FLOW_NODE_SPAN_LIST_SIZE`, the Linux session-bus address, and Studio
  runtime, `OTLP_*`, and XDG settings). The child does not inherit unrelated
  variables such as `ANTHROPIC_*`, `AWS_*`, `OPENAI_*`, or `GITHUB_TOKEN`.
- Observability Cloud access tokens. By default, the user pastes an
  organization access token into Cloud, and Studio saves it in the OS
  credential store (the macOS Keychain, the Windows Credential Manager, or the
  Linux Secret Service). Only a reference to the token is written to
  `~/.obstudio/connections.json`. If no credential store is available, Studio
  reports an error and does not fall back to a file. A token passed as the
  `accessToken` argument of an MCP tool call is held in memory only and is not
  saved. A Splunk Platform HEC logs token entered in Cloud is stored the same
  way, as a separate reference in the same file. Studio can also read
  `SPLUNK_ACCESS_TOKEN` from a `~/.obstudio/env` file that the user writes;
  Studio never writes that file. When
  `OBSTUDIO_REGISTRATION_AND_AUTH_PROTOCOL=O11Y_OAUTH` is set, the user can sign in with O11y OAuth instead. Studio exchanges the
  authorization code (PKCE, plus the registered client ID and secret) for an
  O11y access token, and that token replaces the pasted one for metrics and
  traces export. It is held only in the Studio process's memory, is never
  written to disk or the credential store, is never returned to the browser,
  and is lost on restart. Disconnecting the sign-in stops export from using
  it (export is off until the user signs in again or pastes a token); a token
  saved before sign-in is not restored until restart. The intermediate SIS token is
  discarded immediately. With the flag off, only the pasted token is used.
  Metrics and traces export with either token goes only to
  `https://ingest.<realm>.observability.splunkcloud.com`, built from a
  validated realm; the MCP export tool accepts a realm but no custom endpoint.
  The OAuth sign-in itself contacts the realm's `api` and
  `internal-identity-api` SignalFx hosts. The person running Studio can replace
  those two URLs with the `OBSTUDIO_O11Y_OAUTH_ISSUER_URL` and
  `OBSTUDIO_O11Y_OAUTH_EXCHANGE_URL` environment variables; MCP tools cannot. A saved token is bound to the
  realm and endpoint it was saved with, so hand-editing
  `~/.obstudio/connections.json` to point at another endpoint leaves the token
  locked. The one exception is the Splunk Platform HEC logs token, which goes
  to the HEC endpoint the user configures for that destination.
  The OAuth client ID and secret can be saved in `~/.obstudio/config.yaml`; the
  secret is stored in plain text in that user-private file.
- `resolve_ao_resources.py` reads `SPLUNK_AO_PROJECT`, `SPLUNK_AO_PROJECT_ID`,
  `SPLUNK_AO_AGENT_STREAM`, and `SPLUNK_AO_AGENT_STREAM_ID` (resource names, not
  secrets). The `splunk_ao` SDK reads its own `SPLUNK_AO_*` settings and sends
  them only to the user's Splunk organization. The Studio API path sends the
  public marker header `X-SF-Token: local-gateway`, not a real secret, and only
  to loopback.
- `OTEL_EXPORTER_OTLP_HEADERS` and `OTEL_EXPORTER_OTLP_LOGS_HEADERS` appear in
  the Python instrumentation guidance. The generated code only checks whether
  they are set so it can refuse to export logs to the local receiver. It never
  copies, logs, or forwards their values.
- The Splunk publisher skills use the user's own Splunk Observability Cloud
  credentials, supplied by the user, and send them only to that organization's
  API.

## User controls

Use your agent's plugin and MCP settings to disable the integration. Nothing
starts Studio unless the user agrees to `$observer-setup`, so declining leaves
nothing running. To stop a running instance, use the `$observer-stop` skill (it
records the stop so setup does not restart it until the user agrees again),
the `obstudio stop` command, or a `POST` to `/api/runtime/stop` on the loopback
endpoint. A runtime started by the plugin or the CLI also stops itself when
idle, as described above. `$observer-restart` restarts it.

## Local API access controls

Studio refuses to start on a non-loopback address. Every route on the main port
(17900: the UI, REST API, MCP endpoint, `/otel/` routes, and the WebSocket)
sits behind one check:

- The `Host` header must name a loopback host (`127.0.0.1`, `localhost`, or
  `[::1]`) on any port. This blocks DNS rebinding.
- A browser `Origin` header must equal Studio's own origin. A foreign web page
  cannot read telemetry or open the WebSocket.
- Studio sends no `Access-Control-Allow-Origin` or other CORS headers.
- Requests a browser marks as cross-site are refused, except a plain link
  that opens a Studio UI page (a top-level `GET` that is not under `/api/`,
  `/mcp`, `/otel/`, or `/v2/`). The `/mcp` route skips this one check, and the
  Host and Origin checks still apply to it.
- Requests with no `Origin`, such as MCP clients, `curl`, and OTLP exporters,
  pass if the Host check passes. Any local process can therefore still reach
  Studio.
- The OTLP receivers on ports 4317 (gRPC) and 4318 (HTTP) are separate
  loopback listeners and are not behind this check.
- The only exception to the loopback requirement is the Docker runtime eval
  mode, which needs `OBSTUDIO_MODE=docker-runtime-eval` and
  `OBSTUDIO_DOCKER_RUNTIME_EVAL_ALLOW_NON_LOOPBACK`. There the Host requirement
  is skipped, and Origin must still match the request's own Host. The plugin
  starts Studio with `OBSTUDIO_MODE=managed` and never sets this mode.

## Reporting a security concern

The plugin is maintained by the Splunk Observability Studio team at Cisco.
Report suspected vulnerabilities or other security concerns by email to
bkovuri@cisco.com. Include the plugin version, the host (Codex or Claude Code),
and steps to reproduce. Please do not open a public issue for a vulnerability
that has not been fixed.
