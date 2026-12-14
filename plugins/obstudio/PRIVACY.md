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
| Splunk publishers: `$splunk-detector-publish` and `$splunk-dashboard-publish` | Call Splunk Observability Cloud APIs only when explicitly invoked. They can create dashboards or detectors, and the dashboard publisher can delete leftover charts only after listing them and getting the user's confirmation. They require credentials with the corresponding API permissions. |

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

## GenAI content in instrumented applications

When you select GenAI findings from `$otel-audit`, `$otel-instrument` writes
redacted, truncated prompt, response, system instruction, retrieval, and tool
content into your application's telemetry. This is the default for those
findings. There is no separate approval step: selecting a finding that lists
content attributes is what enables them, and the audit report and the
instrumentation summary disclose the attributes written.

The attributes are `gen_ai.input.messages`, `gen_ai.output.messages`,
`gen_ai.system_instructions`, `gen_ai.retrieval.documents`,
`gen_ai.retrieval.query.text`, `gen_ai.tool.definitions`,
`gen_ai.tool.call.arguments`, and `gen_ai.tool.call.result`. Content is limited
to 16 messages, 64 parts per message, and 8192 UTF-8 bytes per attribute, and
credentials, tokens, email addresses, and sensitive identity are redacted before
any exporter sees them. Raw, unredacted content is never recorded. Secrets,
user identifiers, and tenant identifiers are never recorded, and none of this
content appears in metric dimensions or span names. Where the telemetry goes
depends on the exporters configured for your application. To keep content out,
do not select the GenAI findings that list content attributes.

## Region detection for Free Edition signup

When you start a Splunk Observability Cloud Free Edition signup, region
detection calls Splunk's GeoIP endpoint on `www.splunk.com`. It runs when the
region detection MCP tool is called, or when you open the Free Edition signup
form in the Studio Cloud tab. The plugin sends no IP address. Splunk sees the
source IP of the request and returns a country, state, city, postal code, and
sales region derived from it. The call is read only and does not submit a
signup. Submitting the signup sends the country, state, city, and postal code
for the detected region, along with your name and email, to Splunk.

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
charts, or detectors. The dashboard publisher lists any leftover charts it
would delete and deletes only the ones you confirm. These confirmations are
instructions to the agent, not technical enforcement.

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

## Privacy policy and contact

The privacy policy for this plugin is the
[Cisco Online Privacy Statement](https://www.cisco.com/c/en/us/about/legal/privacy-full.html).
For questions about the data flows in this document, email
bkovuri@cisco.com.
