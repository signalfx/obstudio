# Contributing

This repository contains:

- `observer/` -- Go-based Splunk Observability Studio built on the OTel Collector framework (REST API, MCP server, Web UI)
- `extension/` -- VS Code-compatible extension for Visual Studio Code, Kiro, and Cursor that packages Splunk Observability Studio
- `skills/` -- AI agent skills (composable observability workflows)
- `pytest-codex-evals/` -- reusable pytest plugin for Codex eval harnessing

## Prerequisites

| Tool | Version | Purpose |
|------|---------|---------|
| Go | 1.26+ | Splunk Observability Studio collector |
| Node.js | 22+ | Telemetry Explorer client development/testing and VS Code-compatible editor extension |
| npm | latest | Package management |
| uv | latest | Python eval harness and Python fixture apps |
| Docker | latest | Optional runtime eval checks |
| goreleaser | latest | `make release-local` only (optional) |

## Build

### Splunk Observability Studio (primary)

```sh
make build    # compile the obstudio binary (skills embedded)
make run      # build and start the collector
```

### VS Code-Compatible Editor Extension

```sh
cd extension
npm install
npm run compile       # typecheck + lint + esbuild
npm run build:vsix    # produce VSIX package
```

## Development

### Splunk Observability Studio

```sh
make build          # build binary
make run            # build and run
make test           # go test ./...
make vet            # go vet
make fmt            # go fmt
make tidy           # go mod tidy
```

#### Config Manager

Splunk Observability Studio reads and, if missing, creates
`~/.obstudio/config.yaml` on every start. For how the pieces fit
together and how to add a setting, see
[docs/config-manager.md](docs/config-manager.md).

### VS Code-Compatible Editor Extension

```sh
cd extension
npm run watch         # rebuild on change
npm run check-types   # typecheck
npm run lint          # eslint
npm test              # vscode-test
```

#### Debugging in the Extension Development Host

Use **Run > Start Without Debugging** (`Cmd+F5` / `Ctrl+F5`), not `F5`, whenever
you need the managed Splunk Observability Studio to actually start. VS Code's JavaScript debugger,
when attached to the Extension Development Host (which `F5` always does), can
silently drop the body of HTTP responses inside that process. We hit this as
the managed Splunk Observability Studio's post-spawn `/api/health` probe getting a `200` with an
empty body -- the extension misdiagnosed it as "a different service" already
on the port and killed its own healthy, just-spawned process. Confirmed via
`tcpdump` on `lo0`: the wire always carried the correct, complete response;
only the debugged process's own `response.on('data', ...)` never fired.
Reserve `F5` for setting breakpoints in code paths that don't depend on the
Splunk Observability Studio starting.

Two more gotchas that look unrelated but block the same workflow:
- `preLaunchTask 'watch' terminated with exit code 1` / `invalid
  problemMatcher reference: $esbuild-watch` -- install the recommended
  `connor4312.esbuild-problem-matchers` extension (`.vscode/extensions.json`).
- Before trusting a test result, confirm `dist/extension.js` is newer than
  `src/extension.ts`. The `watch` task's npm-type subtasks need
  `"path": "extension"` in `.vscode/tasks.json` or VS Code can resolve them
  against the wrong `package.json` (the repo-root one, which has no matching
  script) and silently keep serving a stale, un-rebuilt bundle across many
  Dev Host sessions without ever reporting an error.

#### Local CIMD development against SIS

**The CIMD control in the Cloud tab is off by default**
(`observability-studio.sisCimdRegistrationEnabled`, default `false` -- it's an
opt-in PoC feature flag, not a bug). To see it, set that setting to `true` in
User settings. It only shows up in the *Extension Development Host* window's
Settings UI (search `sisCimd`) -- the window your extension source is open in
never loads the extension itself, so the setting won't appear there at all,
and editing the default in `package.json` locally isn't the right way to
override it either, since that's a tracked file.

The CIMD (Client ID Metadata Document) OAuth flow talks to a real SIS
instance. SIS's dev-mode server (`SIS_DEV_MODE=1`) auto-generates its own
self-signed TLS certificate per checkout (`sis-core/cmd/sis/dev.go`, written to
`sis-core/.sis/sis_dev_tls.pem`), so both Splunk Observability Studio binary and the
extension's own native CIMD code need to be told to trust it -- **each on your
own machine; never in a workspace setting or committed to the repo**:

- **Splunk Observability Studio (Go binary):** copy/export the SIS dev CA to a local file (e.g.
  `~/.obstudio/sis-cimd-dev-ca.pem`) and set
  `OBSTUDIO_SIS_CIMD_OAUTH_DEVELOPMENT_CA_BUNDLE_PATH=/path/to/that/file` in
  `~/.obstudio/env` (or your shell environment). The Go side augments the
  system cert pool with it (`internal/api/sis_cimd_register.go`) rather than
  disabling verification.
- **Extension (VS Code bridge/native path):** set the *user* setting
  `observability-studio.sisCimdOAuthDevelopmentCaBundlePath` to the same file.
  It's declared `"scope": "machine"` on purpose, so it can only be set in User
  settings -- never per-workspace, never synced, never committable. It only
  ever takes effect when both `sisCimdOAuthIssuer` and `sisCimdOAuthClientId`
  resolve to loopback hosts; pointing either at a real deployment makes
  `loadLocalDevelopmentCA` (`extension/src/sis-cimd-oauth.ts`) throw rather
  than silently trust the dev cert.

**SIS's dev cert must have `CA:TRUE` set, or CIMD will fail inside VS Code
specifically.** `sis-core`'s `loadOrCreateDevTLSCert` generates a bare
self-signed leaf with no CA basic constraint. Go's `crypto/x509` and vanilla
Node.js (OpenSSL) both trust a self-signed cert placed directly in the root
list even without `CA:TRUE` -- but VS Code's Electron bundles a Node built
against **BoringSSL**, not OpenSSL (`process.versions.openssl` reads `0.0.0`
as the tell), and BoringSSL refuses to treat a certificate as a trust anchor
without `CA:TRUE`, producing `UNABLE_TO_VERIFY_LEAF_SIGNATURE` /
`unable to verify the first certificate` specifically inside the Extension
Development Host, even though the identical cert bundle verifies fine from a
plain `node` script, from `curl`, and from the Go binary. Since
`loadOrCreateDevTLSCert` reuses `sis-core/.sis/sis_dev_tls.pem`/`.key` if they
already exist rather than always regenerating, the fix is to replace those two
files with a self-signed cert that adds `CA:TRUE` and `keyCertSign` (same
`CN=SIS Dev TLS`, same `localhost`/`127.0.0.1`/`::1` SANs) and restart SIS --
no `sis-core` code changes needed. This is required only for the VS Code
bridge path; the browser-only ("no-bridge") flow never touches SIS's TLS from
Node at all -- it's all server-side Go (`internal/api/sis_cimd_register.go`),
which already worked fine with either cert shape.

**Test/staging/production need none of this.** A real SIS deployment presents
a certificate already signed by a CA in the OS/Node trust store, so leave both
settings unset -- `loadLocalDevelopmentCA` returns `undefined` and standard TLS
verification applies with no extra configuration.

**Sign-in also needs `sis-core`'s Vault container running**, separately from
TLS/CA setup. SIS's OIDC callback reads federated-IDP signing keys from Vault
(`localhost:8200`); without it, sign-in (not registration -- registration
doesn't touch Vault) fails server-side with `Failed to read secret from Vault`
/ `connection refused` in SIS's own logs, which has nothing to do with CIMD or
certs. Bring it up from `sis-core/`:
```sh
export SIS_IMAGE=x SIS_MIGRATION_IMAGE=x SIS_SMOKE_IMAGE=x  # only needed so
  # docker compose can parse unrelated service definitions in the same file
docker compose up -d vault
```
Vault uses persistent storage, so `sis-core/.env`'s existing `VAULT_TOKEN` 
should still be valid after a restart -- no token rotation needed unless the 
volume was wiped.

## Testing

### CI

GitHub Actions runs on every push to `main` and `feature/**` branches.
The `Required CI` status aggregates every mandatory job. A repository
maintainer must configure that exact status as required in the repository
ruleset; until that settings change is made, it is visible on PRs but is not a
hard merge gate. The PR that introduces or changes the aggregate check must
call out this repository-settings follow-up explicitly.

| Job | What it checks |
|-----|---------------|
| observer | `go vet`, `make build`, `make test` |
| interactive-otel-scripts | OTel report/selection tests and pytest eval-input handoff tests |
| extension | `npm run test:all` |
| client | `npx vitest run` |
| agent-policy | Agent instruction routing, review IDs, skill/eval pairing, skill parity, and command references |
| claude-plugin-validate | Runs claude's built-in validation checks |
| plugin-skills-synced | Makes sure the plugin is synchronized with canonical skills |
| plugin-manifest-versions | Makes sure that the manifest versions of claude and codex skills agree |
| skill-description-length | Makes sure that the frontmatter descriptions of skills are under the 1536 character cap |
| Required CI | Aggregate result for all mandatory CI and policy checks |

See [.github/workflows/ci.yml](.github/workflows/ci.yml).

### Local

```sh
make test-all            # Go + Telemetry Explorer client + extension + interactive OTel tests
make agent-policy-check  # agent instruction and repository-policy contracts
npm run build            # root build path for binary + extension
cd extension && npm test # VS Code-hosted extension tests
```

### Testing Policy

- Every PR must include tests for new or changed functionality.
- Deterministic and required suites wired into the workflows run in CI. Treat
  failures as merge-blocking even when the repository ruleset does not yet
  enforce `Required CI`. Model-backed rubric runs remain locally attested until
  credentials-backed rubric CI is enabled. Flaky tests are bugs -- fix them.
- Use coverage output to identify untested changed behavior, not to satisfy an
  arbitrary repository-wide percentage. See `AGENTS.md` for the coding-agent
  completion and review rules.

## Skill Evals

Skill eval definitions and fixture apps live under `evals/`. See
[`evals/README.md`](evals/README.md) for eval modes, commands, configs, and
report locations. Run `make test-eval-harness` for validation-only checks and
`make test-pytest-plugin` for the reusable plugin tests.

Every addition or modification to shipped skill content must add or
semantically update a matching rubric eval, run
`make eval-validation SKILL=skills/<name>`, and run a representative local
`make eval-rubric SKILL=skills/<name> CASE=<language>/<service>`. Record both
exact commands and results in the pull request. Validation-only collection is
not a substitute for the local rubric result. Shared `skills/references/`
changes must keep `skills/references/consumers.json` aligned and repeat the eval
update and rubric run for every retained declared affected skill; a consumer
retired in the same diff follows the complete-retirement cleanup exception.
Effective-equivalent formatting, key ordering, same-case relocation, prompt
ordering, identity-only IDs, language/service-only metadata changes, or empty
input defaults do not count as a semantic rubric coverage update. A complete
skill retirement instead removes all tracked and non-ignored canonical content,
discovery/table entries, matching eval
definitions, tracked eval reports, the retired skill's consumer-list
memberships, and related compatibility surfaces. Ignored local caches are
outside the repository contract. Delete a consumer-map key only when its shared
reference is also removed; run `make agent-policy-check` and
`make test-eval-harness`, but do not run a rubric for a skill that no longer
exists. Deleting shipped content from a retained skill still requires the normal
semantic rubric update and local run.

The reusable pytest plugin is built and published alongside this repository:

```sh
make build-pytest-plugin
make publish-pytest-plugin
```

## Pull Requests

Create Pull Requests for all changes. The PR description must be accurate
and concise (under one page). The commit message mirrors the description.
When applicable, include the AI agent plan. If the plan is too large,
commit it as a design doc under `docs/`.

Request a Copilot review on every PR. Address reasonable suggestions.

Pre-merge human reviews are not required. If the author is satisfied with
the PR and Copilot's review, they can merge. Post-merge reviews are
encouraged for knowledge sharing -- comments should be addressed in a
follow-up PR.

For changes to `AGENTS.md`, nested agent instructions,
`.github/copilot-instructions.md`, repository policy checks, or GitHub Actions
workflows, request a focused pre-merge review and include the exact
`make agent-policy-check` result. No named reviewer gate is configured at this
time.

For major design decisions, request a pre-merge human review. While
waiting, switch to a different task.

### General Engineering Guidelines

Apply these principles to code, documentation, automation, skills, user
interfaces, plugins, and integrations:

- Keep changes scoped and keep the full contract aligned across producers,
  consumers, schemas, configuration, documentation, examples, tests, generated
  artifacts, compatibility paths, and CI.
- Require evidence proportional to the risk. Exercise real public or runtime
  boundaries and relevant success, failure, retry, fallback, rollback, and
  recovery paths; confirm CI actually runs the affected checks.
- Treat reusable instructions and skills as tested behavior. Pair additions or
  modifications with a matching rubric eval addition or semantic update and a
  representative local rubric run.
- Treat user experience as functional behavior. Controls must support their
  intended input and options, remain accessible, communicate state honestly,
  and render with clear hierarchy and balanced sizing. Treat constrained IDE
  sidebars, panels, webviews, live resizing, relevant themes, and supported
  zoom or text scaling as normal operating conditions. Keep shared plugin-host
  UI host-neutral, guard host-specific capabilities, and verify materially
  distinct supported hosts without allowing one host failure to cascade.
- Preserve compatibility and user-owned state. Keep optional components and
  integration targets isolated so one failure does not cascade into unrelated
  paths when independent continuation is supported.
- Preserve lifecycle, configuration-precedence, concurrency, idempotency, and
  cleanup invariants across startup, refresh, retry, upgrade, reuse, and
  shutdown.
- Treat external input, files, processes, browser surfaces, archives, and
  secrets as trust boundaries. Validate the actual object and authorization,
  minimize exposure, and fail safely.
- Verify data and telemetry semantics at the source. Distinguish absence,
  invalid input, authorization failure, retryable failure, partial results, and
  offline state without destructive cleanup, duplication, or false success.

## Design and Architecture

Design documents live under `docs/`. Discussion happens via PRs, live
calls, or offline PR comments.

## Releases

Releases are automated via GitHub Actions and GoReleaser. The plugin manifest
versions must be committed to `main` before the tag and plugin ZIPs exist, so
a release is two steps:

1. Run the [Prepare Release](.github/workflows/prepare-release.yml) workflow
   from the Actions tab with the new version (for example `0.2.0`). It opens a
   PR that sets both plugin manifest versions to `v0.2.0`.
2. Review and merge that PR. [tag-release.yml](.github/workflows/tag-release.yml)
   tags the merge commit `v0.2.0` and dispatches the release workflow.

Do not push release tags by hand. If you do, or tag a commit that is not on
`main`, the first job in [release.yml](.github/workflows/release.yml) fails
the release before anything is built because the manifest versions do not match
the tag. If the tag was created but the release workflow did not start, run
`gh workflow run release.yml --ref v0.2.0`.

The release workflow cross-compiles for linux/darwin/windows, builds
platform-specific VSIX packages, creates a GitHub Release, uploads both archive
types, and publishes the VSIX packages to Open VSX.

Kiro and Cursor use [Open VSX](https://open-vsx.org/) for extension discovery.
The release workflow verifies the `OVSX_PAT` repository secret before it
creates the GitHub Release. Open VSX publishing failures fail the workflow, and
duplicate versions are skipped so a partial release can be retried safely.

Visual Studio Marketplace publishing is manual. After the release workflow
succeeds, download the four platform-specific VSIX files from the GitHub Release
and upload those exact files to the existing
[Splunk publisher](https://marketplace.visualstudio.com/manage/publishers/Splunk).
Do not rebuild the VSIX files for Marketplace publishing. The release workflow
adds the same reminder to its job summary. The GitHub Release VSIX files also
remain the manual-install fallback.

See [.goreleaser.yaml](.goreleaser.yaml) for the full release configuration.

GoReleaser publishes one `checksums.txt` containing SHA-256 hashes for the
Observer runtime archives, Claude and Codex plugin archives, and VSIX packages.
The plugin hook does not read it; the hook trusts only the committed
`runtime-manifest.json`. Its follow-up sync PR updates the Claude marketplace's versioned archive URL
and SHA-256 from that manifest, and pins the Codex marketplace source to the
release tag. It does not change plugin manifest versions; those were set by the
prepare-release PR. Review and merge the sync PR to advance the published
marketplace entries. Until it merges, the Codex marketplace ref may point at the
previous release tag.

For Claude development, temporarily change `.claude-plugin/marketplace.json`
to use `"source": "./plugins/obstudio"` when testing the local marketplace;
leave that change uncommitted. Alternatively, launch Claude Code with
`--plugin-dir ./plugins/obstudio` to load the checkout directly without
registering a marketplace. The latter does not test the published archive or
marketplace update flow. A sibling `marketplace.local.json` file is not
automatically discovered as a separate marketplace.

The Claude and Codex bootstrap (`plugins/obstudio/hooks/bootstrap_obstudio.py`)
runs only through the plugin-local `observer-setup` skill, after the user
agrees, and refuses to run without `--host claude|codex` and `--consent`. That
gate is a prompt-level control, not enforcement. No hook runs it. Each bundle
registers one SessionStart hook that only sends the opt-in repository
correlation event (`hooks/emit_repository_correlation.py`, via
`hooks/claude-hooks.json` or `hooks/codex-hooks.json`). Whether a host accepts
a lifecycle hook in a directory submission is settled with that host.
The bootstrap
downloads only the Observer release matching the plugin version and verifies it
against `plugins/obstudio/hooks/runtime-manifest.json`, which lists the SHA-256
of each runtime archive. There is no `releases/latest` fallback, no use of the
release `checksums.txt`, and no verification bypass; a missing, mismatched, or
unsupported entry makes setup fail closed. A runtime started by the plugin stops
itself after `OBSTUDIO_IDLE_TIMEOUT` (default 4h; `off` or `0` disables). If a healthy Observer is already
running at a different version, the host reports the mismatch and reuses the
shared runtime.

The manifest is generated, not hand-edited. The Prepare Release workflow builds
the runtime archives with the deterministic GoReleaser configuration and commits
their hashes in the release PR. The Release workflow rebuilds them at the tag
and fails before publishing unless every hash matches. If `main` changes the
runtime inputs (`observer/`, `skills/`, `docs/`, build config) after Prepare
Release ran, close the release PR and run Prepare Release again. The
`Runtime determinism` workflow builds twice on separate runners and compares, so
a change that breaks reproducibility fails on its own PR.

Because of this, a development checkout whose `plugin.json` version has no
matching manifest entry makes the hook fail closed. Use `make run` to run a
locally built Observer instead of the hook. Do not add an override that skips
verification.

The pytest plugin is versioned in `pytest-codex-evals/pyproject.toml` and can be
published from the same checkout when eval harness changes need a package
release:

```sh
make test-pytest-plugin
make build-pytest-plugin
make publish-pytest-plugin
```

## Quality Tooling

Enable all automated tooling that helps maintain high-quality code:
linters, vulnerability checkers, security scanners, and similar tools.
