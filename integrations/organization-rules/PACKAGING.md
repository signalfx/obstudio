# Reusable CI packages

The GitHub Action and GitLab component run the same Studio CI bundle. Choose
`basic` to validate submitted source evidence or `agent` to let a coding agent
assess the source with read and search tools when a submitted audit is missing. Both gate on required organization instrumentation and
report runtime evidence separately. Set `"ciGate":"runtime"` to require
runtime verification on the protected runner.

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
directory contains `rules.yaml` and `configuration.json`. Include
`test-inputs.json` when the runner can exercise the application. The bundle
includes these files and the shared runner scripts. An optional `audit-application` executable supports existing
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

Use `claude-code` for Claude Code. Install and [authenticate the agent](README.md#agent-authentication)
to assess code when the submitted audit is missing or when an agent runs the
explicit runtime gate. To run the application in Studio's verifier, configure
Docker, a supported application build, and the requests in `test-inputs.json`.
With the instrumentation gate, an
[existing application test job](README.md#use-runtime-evidence-from-an-existing-ci-job)
can provide a telemetry artifact.

The command writes an archive and a `.sha256` file. Store both in the
organization's release repository or artifact store. Review the checksum with
the release.

## Install a runner bundle

The runner needs Bash, Git, jq, and Python 3. Install into a new directory
for each release:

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
mount both the application checkout and a temporary job directory at the same
absolute paths on the runner and Docker host. Set `ORG_RULES_JOB_ROOT` to that
writable temporary directory. Studio mounts the original checkout while
compiling and creates source snapshots, build output, and runtime files under
the temporary directory. Both paths must be visible to Docker.
Keep any configured Go module cache and Go environment file visible at their
same absolute paths too, or place them under the shared job directory.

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

1. Use the complete [protected GitHub workflow](github.yml) on the application's
   default branch. It runs from `pull_request_target`, reads approved verifier
   code and policy from a separate control repository at a fixed commit, and
   checks out the PR's exact head separately for inspection.
2. Configure its `organization-rules` environment with the control repository,
   approved commit, read credentials, and check-app credentials named in that
   workflow. The check app needs permission to write checks on the application
   repository. Use the agent and runtime dependencies only for the checks that
   need them.
3. In an organization ruleset, require the approved verifier workflow to pass
   before merging, and require the check App's `Organization rules` check for
   the target branch. The workflow requirement covers App authentication and
   setup failures; the App check reports results on the exact candidate commit.
   Configure this through the [GitHub setup](README.md#enable-a-github-repository) before rollout.

Organizations with an existing protected verifier workflow can use the reusable
Action for its verification step:

```yaml
- uses: ORG/ci-library@RELEASE_COMMIT
  id: rules
  with:
    installation: /opt/obstudio-ci/RELEASE
    candidate: ${{ github.workspace }}/candidate
    commit: ${{ github.event.pull_request.head.sha }}
    mode: basic
```

Keep the protected workflow requirement and its App check creation and completion
around this step. Set `runtime-evidence` to a file downloaded outside the
candidate checkout to include [runtime results from an existing CI job](README.md#use-runtime-evidence-from-an-existing-ci-job).
The Action defaults to `github.sha` for a normal checkout.
Supply `commit` as above when the workflow explicitly checks out the PR head.
Set `mode: agent` to let a coding agent assess source through read and search
tools when the submitted audit is missing. The explicit runtime gate keeps
the packaged audit and verification skills.
The Action adds a job summary and returns its report directory through
`steps.rules.outputs.reports`, including on verification failure. Publish that
directory as the job's artifacts. A failed verification fails the step.

For a hosted runner, download the approved bundle to `$RUNNER_TEMP` before the
Action step. Supply `bundle` with its archive path and `bundle-sha256` with the
reviewed checksum. The Action installs it in a separate job directory.

## GitLab installation and configuration

For required merge checks, configure the project to use the pinned,
organization-controlled CI file described in the
[protected GitLab setup](README.md#enable-a-gitlab-project).
Keep its verifier runner available only to organization-controlled pipelines,
and require successful pipelines with skipped-pipeline merging disabled.

For project-managed checks and integration tests, install the bundle on an
isolated Linux runner tagged `organization-rules-project-demo`. Give project
members read access to the
component repository and add this include to `.gitlab-ci.yml`:

```yaml
workflow:
  rules:
    - if: $CI_PIPELINE_SOURCE == "merge_request_event"

include:
  - component: GITLAB_HOST/ORG/ci-components/organization-rules@RELEASE_COMMIT
    inputs:
      installation: /opt/obstudio-ci/RELEASE
      runner-tag: organization-rules-project-demo
      mode: basic
      reports-directory: ci/organization-rules-reports
```

The merge-request rule must appear directly in the project's `.gitlab-ci.yml`.
GitLab does not enable merge-request pipelines from component rules alone. If
the project already defines `workflow`, add this rule to its existing rules and
preserve the conditions needed for its other pipelines.

Set `mode: agent` for LLM-on checks. The component adds a job in the `test`
stage and uploads reports on success or failure. Inputs `stage`, `runner-tag`,
and `job-name` let it fit an existing pipeline. Give each instance a different
job name and report directory when including the component twice.

`reports-directory` defaults to `organization-rules-artifacts`. Choose an unused,
untracked folder relative to the project root. Studio clears old reports there
before checking the candidate and publishes only results from that run. Cleanup
rejects paths overlapping files in the Git index or current commit, nested Git
repositories, and paths through symbolic-link folders. If a file becomes tracked
during the job, publication and cleanup stop and preserve it. The job fails;
choose another report directory and rerun it.

Build and install the CI bundle from the same reviewed release as the component;
the bundle includes `report_directory.py`. For the protected project workflow,
set `ORG_RULES_REPORT_DIRECTORY` as a CI variable. The separate verifier template
uses the `reports_directory` input. Both have the same default and safety checks.

The project-managed GitLab include provides optional checks that branch authors
can edit. Merge enforcement uses the organization-controlled
[GitLab policy configuration](gitlab-policy.yml). The GitHub example uses the
[protected workflow](github.yml) and its independently owned check.
These examples cover same-repository contributions. Fork contributions and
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

Run one PR or MR that should pass and one that should fail in each mode.
With LLM off, confirm that CI accepts a current passing audit and blocks a
missing, failing, or stale audit. With LLM on, confirm that CI reports missing
instrumentation from its source audit and blocks the change. Check the reports
for the selected commit, `codeHash`, `rulesHash`, and rule results.

For the instrumentation gate, check that a runtime failure remains visible
alongside a passing instrumentation result and the change can still merge.
For an explicit runtime gate, confirm that the same runtime failure blocks
merging.
