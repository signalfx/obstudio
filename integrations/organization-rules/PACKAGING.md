# Reusable CI packages

The GitHub Action and GitLab component run the same Studio CI bundle. Choose
`basic` for report validation with LLM off or `agent` for audit, runtime checks,
and verification with LLM on. Both check organization rules only.

An omitted `mode` input keeps the bundle's `configuration.json` unchanged.
Set `mode` to `basic`, `agent`, `auto`, or `runtime` to override it for a job.
The runner guide describes how `auto` and the existing `runtime` mode work.

## Build a runner bundle

On Linux, build Studio from its reviewed checkout:

```sh
make build
python3 integrations/organization-rules/package.py \
  --binary build/obstudio \
  --policy /path/to/approved-policy \
  --output build/obstudio-ci-linux.tar.gz
```

Use a binary built for the runner's operating system and CPU. The policy
directory contains `rules.yaml` and `configuration.json`. For agent mode, also
include `test-inputs.json`. The bundle includes these files and the shared
runner scripts. An optional `audit-application` executable supports existing
runtime-only installations. Other files, including local credentials, stay out
of the bundle.

For LLM-off jobs, use this configuration:

```json
{"ciMode":"basic"}
```

For LLM-on jobs, use:

```json
{"ciMode":"agent","reviewAgent":"codex","isolation":"container","sampling":"always_on","timeoutSeconds":120}
```

Use `claude-code` for Claude Code. Install and authenticate the selected agent
under the runner account. Runtime checks also need Docker, an application image
or supported startup configuration, and requests in `test-inputs.json`.
The [runner guide](README.md#prepare-the-runner-files) explains these inputs.

The command writes an archive and a `.sha256` file. Store both in the
organization's release repository or artifact store. Review the checksum with
the release.

## Install a runner bundle

The runner needs Bash, Git, jq, and Python 3. Agent mode also needs the runtime
dependencies described above. Install into a new directory for each release:

```sh
sudo python3 integrations/organization-rules/install.py \
  --archive build/obstudio-ci-linux.tar.gz \
  --sha256 "$(cut -d ' ' -f 1 build/obstudio-ci-linux.tar.gz.sha256)" \
  --destination /opt/obstudio-ci/RELEASE
```

The installer verifies the checksum before extracting files. It rejects unsafe
archive paths and links. Existing installations stay in place. Change the CI
installation setting to the new directory after testing it; choose the previous
directory to roll back. Keep tokens in CI secrets or runner credentials.

When the runner itself runs in a container and uses the host's Docker socket,
mount its job directory at the same absolute path on both sides. Set
`ORG_RULES_JOB_ROOT` to a writable directory within that mount. This lets Docker
read the checked-out application and temporary verification files.

## Publish the reusable packages

Use a dedicated CI library repository for the Action and component. Prepare
its files from the Studio checkout:

```sh
mkdir -p build/ci-library/templates
cp integrations/organization-rules/action.yml build/ci-library/
cp integrations/organization-rules/install.py build/ci-library/
cp templates/organization-rules.yml build/ci-library/templates/
```

Add a README describing the runner bundle and configuration, then commit these
files to the organization's package repository. Push a reviewed release tag or
record the full commit. In a dedicated repository, the Action reference is
`ORG/ci-library@RELEASE_COMMIT`. The same repository can be mirrored to GitLab
for its component.

GitLab reads the component from `templates/organization-rules.yml`. Mirror that
file into a component repository on the same GitLab instance as its consumers.
Include a README with installation instructions. Consumers can use its exact
commit immediately; a Catalog listing is optional. GitLab documents this
[component layout and version selection](https://docs.gitlab.com/ci/components/).
GitHub documents the corresponding
[composite Action format](https://docs.github.com/en/actions/tutorials/create-actions/create-a-composite-action).

Publish the runner bundle separately from these small package definitions.
Use the same reviewed release for both. Publishing a new package leaves
consumers on their selected commit until they choose to update.

## GitHub installation and configuration

1. Install the bundle on a Linux runner. Register it with the
   `organization-rules-verifier` label. For agent mode, authenticate the agent
   on that runner and test its tool execution.
2. Add this workflow to the application's default branch. Replace `ORG`, the
   library repository, the release commit, and the installation directory with your
   published values.
3. Open a same-repository PR. After its first run, require the `Organization
   rules` job in the target branch's ruleset.

```yaml
name: Organization rules
on: [pull_request]
permissions:
  contents: read
jobs:
  organization-rules:
    name: Organization rules
    if: github.event.pull_request.head.repo.full_name == github.repository
    runs-on: [self-hosted, Linux, organization-rules-verifier]
    steps:
      - uses: actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683
        with:
          ref: ${{ github.event.pull_request.head.sha }}
          persist-credentials: false
      - uses: ORG/ci-library@RELEASE_COMMIT
        id: rules
        with:
          installation: /opt/obstudio-ci/RELEASE
          mode: basic
      - uses: actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02
        if: always()
        with:
          name: organization-rules
          path: ${{ steps.rules.outputs.reports }}
          overwrite: true
```

Set `mode: agent` to run the packaged audit and verification skills. The Action
adds a job summary and returns the report directory even when verification
fails. A failed check fails the job.

For a hosted runner, download the approved bundle to `$RUNNER_TEMP` before the
Action step. Supply `bundle` with its archive path and `bundle-sha256` with the
reviewed checksum. The Action installs it in a separate job directory. Agent
mode still needs the agent, authentication, Docker, and application inputs on
that runner.

## GitLab installation and configuration

1. Install the bundle on a Linux project runner tagged
   `organization-rules-verifier`. Register a Shell executor and prepare the
   agent when using agent mode.
2. Give project members read access to the private component repository. Add
   this include to `.gitlab-ci.yml`, replacing the server, project path, and
   release commit.
3. In project merge settings, require successful pipelines and leave merging
   with skipped pipelines disabled.

```yaml
include:
  - component: GITLAB_HOST/ORG/ci-components/organization-rules@RELEASE_COMMIT
    inputs:
      installation: /opt/obstudio-ci/RELEASE
      mode: basic
```

Set `mode: agent` for LLM-on checks. The component adds a job in the `test`
stage and uploads reports on success or failure. Inputs `stage`, `runner-tag`,
and `job-name` let it fit an existing pipeline. Give each instance a different
job name when including the component twice.

Both examples run same-repository PRs or MRs. They use the project's workflow
and CI settings, which its maintainers control. The existing
[protected GitHub workflow](github.yml) and
[GitLab policy configuration](gitlab-policy.yml) remain available for
organizations requiring separately controlled checks. Fork contributions and
GitHub merge queues need separate workflow configuration and validation.

## Remote rules and credentials

Leave `rules-url` empty to use the installed rules. Supply it in either package
to fetch remote rules once at the start of each run:

```yaml
# GitHub Action: with
rules-url: https://github.com/ORG/policies/blob/main/rules.yaml

# GitLab component: inputs
rules-url: https://gitlab.example.com/ORG/policies/-/blob/main/rules.yaml
```

For private rules, set `OBSTUDIO_RULES_PROVIDER`,
`OBSTUDIO_RULES_SERVER_URL`, `OBSTUDIO_RULES_TOKEN_TYPE`, and
`OBSTUDIO_RULES_TOKEN` through the job's environment or CI variables. Use the
provider's PAT as a masked secret. These are the same connection settings used
by Studio commands. Keep the downloaded bundle, credentials, and verification
output outside the application checkout so they do not change `codeHash`.

## Validate a rollout

Use the [deployment checklist](TESTING.md) to check both modes on the target
GitHub or GitLab runner.

Run a passing and failing PR or MR in each enabled mode. With LLM off, confirm
that current passing reports succeed and missing, failed, or stale reports
fail. With LLM on, confirm that healthy telemetry succeeds and a real telemetry
gap fails. Inspect uploaded reports for the selected commit, `codeHash`,
`rulesHash`, and rule results. Confirm that required CI settings prevent merging
the failing change.
