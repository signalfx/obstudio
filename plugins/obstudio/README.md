# Splunk Observability Studio plugin for Codex and Claude Code

This directory is the portable Splunk Observability Studio plugin bundle for Codex and
Claude Code.

It packages the canonical skill sources from `../../skills/`, points both hosts
at the local Splunk Observability Studio MCP endpoint via [`.mcp.json`](./.mcp.json), and includes
the `observer-setup` skill, which downloads and starts the local runtime only
after you agree. Each bundle also registers one SessionStart hook that only
reports repository correlation for users who opted in, and it downloads and
starts nothing.

## Prerequisites

Python 3 is required for `observer-setup`. It must be available on
`PATH` as `python3`, `python`, or Windows `py -3`. If none of these interpreters
is available, the setup script cannot run and the managed Splunk Observability
Studio runtime cannot be set up.

Installing from the published Claude marketplace requires Claude Code v2.1.224
or later because the marketplace uses the `archive` plugin source. This minimum
does not apply to Codex.

## How to get started

1. Install the **Splunk Observability Studio** plugin.
2. Run the setup skill. It asks for your permission before anything is
   downloaded or started, and it asks again whenever the runtime is not running.
3. Try a workflow or Splunk Observability Studio command.

| Purpose | Codex | Claude Code |
| --- | --- | --- |
| Set up Splunk Observability Studio | `$observer-setup` | `/obstudio:observer-setup` |
| Open Splunk Observability Studio | `$observer-open` | `/obstudio:observer-open` |
| Check Splunk Observability Studio status | `$observer-status` | `/obstudio:observer-status` |
| Restart Splunk Observability Studio | `$observer-restart` | `/obstudio:observer-restart` |
| Stop Splunk Observability Studio | `$observer-stop` | `/obstudio:observer-stop` |
| Find telemetry gaps | `$otel-audit` | `/obstudio:otel-audit` |
| Implement selected telemetry improvements | `$otel-instrument` | `/obstudio:otel-instrument` |
| Verify instrumentation | `$otel-verify` | `/obstudio:otel-verify` |
| Generate detectors and dashboards | `$splunk-configure` | `/obstudio:splunk-configure` |
| Generate dashboards only | `$splunk-dashboard` | `/obstudio:splunk-dashboard` |
| Publish detector gaps | `$splunk-detector-publish` | `/obstudio:splunk-detector-publish` |
| Publish dashboard gaps | `$splunk-dashboard-publish` | `/obstudio:splunk-dashboard-publish` |
| Connect an existing Splunk organization | `$connect-splunk-observability-cloud` | `/obstudio:connect-splunk-observability-cloud` |
| Request a Free Edition organization | `$create-splunk-free-account` | `/obstudio:create-splunk-free-account` |

## Plugin contents

The bundle includes the audit, instrumentation, verification, Cloud, and
Splunk publish skills, plus `observer-setup`, `observer-open`, `observer-status`,
`observer-restart`, and `observer-stop`. It also contains:

- host marketplace entries under [`.agents/plugins/marketplace.json`](../../.agents/plugins/marketplace.json)
  and [`.claude-plugin/marketplace.json`](../../.claude-plugin/marketplace.json);
- the Splunk Observability Studio MCP configuration in [`.mcp.json`](./.mcp.json);
- the bootstrap script [`hooks/bootstrap_obstudio.py`](./hooks/bootstrap_obstudio.py)
  and its pinned runtime manifest, run only by `observer-setup`; and
- a SessionStart hook in [`hooks/claude-hooks.json`](./hooks/claude-hooks.json)
  (Claude Code) and [`hooks/codex-hooks.json`](./hooks/codex-hooks.json) (Codex)
  that runs
  [`hooks/emit_repository_correlation.py`](./hooks/emit_repository_correlation.py)
  to send one content-free loopback event when you have opted in with
  `obstudio token-telemetry enable`. It downloads and starts nothing.

The script downloads the release when needed, verifies it against the SHA-256
pinned in [`hooks/runtime-manifest.json`](./hooks/runtime-manifest.json), and
starts or reuses Splunk Observability Studio when the host permits managed
startup. It refuses to do anything unless it is run with `--consent`, which the
setup skill passes only after you agree. That is a prompt-level control: the
agent is instructed to ask first, and the flag records nothing, so it is not
enforcement. The managed runtime stops itself after 4 hours with no agent
activity (`OBSTUDIO_IDLE_TIMEOUT` changes this, and `off` disables it). OTLP
from a running instrumented app counts as activity, so it stays up while the app
keeps exporting.
Claude and Codex download only the Observer release matching their plugin
version. If it is unavailable or does not match the pinned hash, the script fails
closed instead of using another version. When a healthy shared Observer is
already running at another version, the host reports the mismatch and reuses it
rather than interrupting another host.

## Security

Nothing is downloaded or started until you agree when `observer-setup` asks.
If you agree, the setup script downloads a Splunk Observability Studio release
binary from the `signalfx/obstudio` GitHub releases, verifies it against the
SHA-256 shipped inside the plugin (`hooks/runtime-manifest.json`), and starts a
local process bound to loopback
addresses (`127.0.0.1` ports 17900, 4317, and 4318). Say no if
you do not want managed binary download or local process startup. Skills that
edit files or run project commands remain subject to your host's approval
policy. See [`SECURITY.md`](./SECURITY.md) for the full trust model, and its
[reviewer summary](./SECURITY.md#reviewer-summary-what-runs-what-is-downloaded-which-credentials-are-read)
for what runs locally, what is downloaded, and which credentials are read.

## Privacy

The plugin does not upload workspace contents to Splunk Observability Cloud.

Token telemetry and repository correlation are separate and stay off unless
you opt in with `obstudio token-telemetry enable`.

The Splunk publish skills call Splunk Observability Cloud APIs only when you
invoke them with credentials you provide. OTLP data received by the local
instance stays local unless you configure forwarding. Your host and model provider have their own privacy
behavior. See [`PRIVACY.md`](./PRIVACY.md) for the data flows.

## Support and security contact

The plugin is maintained by the Splunk Observability Studio team at Cisco. For
support, or to report a security concern, email bkovuri@cisco.com. For
non-security bugs, you can also open an issue in the
[repository](https://github.com/signalfx/obstudio).

## Maintainer workflow

Shared workflow skill sources are canonical in the top-level `skills/`
directory. Their copies under `plugins/obstudio/skills/` are materialized so a
repo-local marketplace install works from a fresh checkout without
cross-directory symlinks. Plugin-only observer-control skills are authoritative
under `plugins/obstudio/skills/observer-control/`.

The published Claude marketplace entry uses a SHA-256-pinned release archive.
GoReleaser's release `checksums.txt` includes the runtime archives, Claude and
Codex plugin archives, and VSIX packages. The release workflow uses the Claude
plugin ZIP hash from this manifest when it updates the marketplace archive URL.
The Codex marketplace uses a Git-backed `git-subdir` source pinned to the same
release tag, which the release sync workflow updates. Both plugin manifest
versions are set earlier, by the prepare-release PR, so the release tag and
plugin ZIPs are created from manifests that already carry the release version.
This relies on release tags remaining stable; moving a tag changes the Codex
marketplace source for that version.

### Release ordering: before and after

Before, the tag and plugin ZIPs were created while `main` still held the
previous release's manifest versions. The sync PR bumped the versions only
afterward, so the tag (which Codex installs from) kept reporting the old
version, and the Observer runtime soft pin followed that stale version.

```text
Before
  1. Maintainer tags vX.Y.Z by hand         (plugin.json still says the previous version)
  2. release.yml builds and uploads         (tag and ZIPs snapshot the stale manifests)
  3. Sync PR bumps manifests + marketplaces (lands on main, cannot change the tag)
  Result: marketplace -> vX.Y.Z, plugin.json inside the tag -> previous version
```

Now the manifests are bumped and merged first, and the tag is created from that
commit automatically.

```text
After
  1. Run Prepare Release (version X.Y.Z)    -> PR bumps both plugin.json files
  2. Merge the PR                           -> tag-release.yml tags vX.Y.Z on the merge commit
  3. release.yml verifies, builds, uploads  (fails if not on main or manifests != tag)
  4. Sync PR updates marketplaces only      (Claude ZIP URL + SHA-256, Codex ref)
  Result: marketplace, plugin.json, and the Observer soft pin all match vX.Y.Z
```

For Claude development, choose one of these local workflows:

- For marketplace-flow testing, temporarily change the source in
  `.claude-plugin/marketplace.json` to `./plugins/obstudio`. Do not commit that
  source change. This exercises local marketplace installation and live edits.
- To load the checkout directly without marketplace registration, run Claude
  Code with `--plugin-dir ./plugins/obstudio`. This is useful for testing plugin
  contents, but does not test archive installation or marketplace updates.

A sibling file named `marketplace.local.json` is not discovered automatically
by Claude Code as a second marketplace. Claude expects the marketplace manifest
at `.claude-plugin/marketplace.json` within a registered marketplace directory.
Refresh the materialized shared copies after editing canonical skills:

```bash
make sync-obstudio-plugin-skills
```

Before publishing, build the staged plugin with materialized skill trees:

```bash
make stage-obstudio-plugin
```

The staged directories are `.release/plugins/obstudio-codex` and
`.release/plugins/obstudio-claude`. To also write the corresponding
versioned `obstudio_codex_<version>.zip` and
`obstudio_claude_<version>.zip` archives, pass the release tag:

```bash
make package-obstudio-plugin RELEASE_TAG=v0.0.20
```

The archives are written to `.release/plugins/` with the leading `v` removed
from the filename, for example `obstudio_codex_0.0.20.zip` and
`obstudio_claude_0.0.20.zip`.

Each staged plugin is intentionally self-contained for its host:

- Both hosts can see the bundled skills immediately after installation.
- Published staged bundles omit skill test suites and local tool caches; those
  files remain in the repository for development and CI.
- The plugin’s bootstrap script can bootstrap the release archive and managed
  local Splunk Observability Studio runtime, but only when `observer-setup`
  runs it after you agree.
- The only hook in each bundle sends the opt-in repository correlation event and
  never downloads or starts anything.
