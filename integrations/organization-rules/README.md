# Run organization rules on pull requests and merge requests

Use the [reusable package guide](PACKAGING.md) to build and install a runner
bundle, add the GitHub Action or GitLab CI component, and configure either
LLM-off report validation or LLM-on skill execution. The existing deployment
options below remain supported.

The shared runner handles rules and verification. Provider-specific scripts
handle authentication, checkout, and result publishing.

CI needs the Studio command-line binary, the organization's rules, and
protected configuration. Editors, extensions, and the Studio UI run on
developer machines. CI runs `obstudio rules ci` on its dedicated runner.

Start with the project-level GitLab setup below. It works with Community
Edition and lets an organization control the check for a project whose
Maintainers it trusts. The existing GitLab Ultimate policy files cover a
separate deployment option for centrally required jobs across projects.

## Choose what blocks a merge

The supplied jobs run `obstudio rules ci`, which checks only the organization's
`rules.yaml`. Put required telemetry checks in `rules` and written organization
instructions in `guidance`. LLM-enabled jobs invoke the audit and verification skills in organization-only mode. Application code stays read-only; Studio default recommendations remain outside the required checks.

For example, a file that requires `service.name` can pass while Studio's audit
still recommends different metrics. Adding a metric requirement to the file
makes that metric part of this job. Missing evidence for an organization rule
keeps the job unfinished.

Runtime verification uses a current application inventory and reviewed test inputs. Agent mode creates that inventory with `otel-audit`. Runtime-only mode uses an installed audit adapter or a prepared `.observe/otel-audit.json` tied to current code. Incomplete discovery keeps affected checks unfinished. Developers repair organization gaps locally and push another commit.

## Select a CI mode

Set `ciMode` in protected `policy/configuration.json`:

| Mode | What CI does | Runner inputs |
|---|---|---|
| `basic` | Validates submitted reports with LLM off | Studio binary, approved rules, and configuration |
| `agent` | Runs audit skill, native runtime checks, and verification skill | Runtime setup and an authenticated coding agent |
| `auto` | Selects agent mode when a reviewer is configured and basic mode otherwise | Inputs for the selected mode |
| `runtime` | Runs native telemetry checks; a configured agent selects the skill workflow | Linux Docker, inventory, test inputs, and application startup support |

An omitted mode uses `auto`: a configured coding agent selects the skill workflow; otherwise CI validates submitted reports. A failed coding agent leaves agent mode unfinished. Use [TESTING.md](TESTING.md) to check both modes in the target CI installation.

### Report validation with LLM off

After generating successful instrumentation results, record their source and rules:

```sh
obstudio rules evidence create --project ./application --rules ./approved/rules.yaml
```

Submit `.observe/otel-instrumentation.json` and `.observe/organization-rules-evidence.json` with the application change. Evidence records `codeHash`, `rulesHash`, the rules format version, and source files with their paths and content hashes. Generated `.observe` files and `.obstudio` configuration are excluded from `codeHash`, so committing reports keeps the application hash stable. Studio hashes each included file with SHA-256, sorts the paths and hashes, then hashes that list in a consistent JSON format. Executable permission changes leave `codeHash` unchanged.

The runner fetches the source revision selected for the job and creates a local checkout. Studio compares its revision with the requested revision, recalculates `codeHash` and `rulesHash`, checks the format version, and validates report results. Each application and route identified in the report needs a passing result for every test case required by its approved rules. Each written instruction needs a completed review result. Missing or unfinished results and changed inputs block merging. If a required test case is missing, rerun verification and create new evidence. A report formatting change preserves valid results. New evidence files omit `reportHash`; the reader accepts and ignores that field in older evidence files. Older report/evidence pairs with `reportCodeHash` also remain readable. Generate fresh runtime reports and evidence together when moving to the shared `codeHash` format.

New evidence uses `obstudio.evidence/v2` for the calculation based on paths and contents. CI also reads existing `v1` report and evidence pairs. When returning to an older Studio build, regenerate reports and evidence with that build.

Use this configuration:

```json
{"ciMode":"basic"}
```

### Audit and verification skills with LLM on

Use a Linux runner with the approved Studio binary, Docker, application startup support, and reviewed test inputs. The binary contains the canonical skills and references. CI extracts them for each job. Install the selected coding agent on the runner and follow [Agent authentication](#agent-authentication). Check that the runner meets the agent's sandbox requirements.

```json
{"ciMode":"agent","reviewAgent":"codex","isolation":"container","sampling":"always_on","timeoutSeconds":120}
```

Use `claude-code` for Claude Code. Studio invokes `otel-audit` first. That skill inspects source, creates current inventory, and writes organization findings. Studio then builds and runs the app, sends reviewed requests, and captures telemetry. Finally, `otel-verify` inspects source and the native results and writes its rule assessments and report. CI uploads the skill reports and execution transcripts with the combined result. A failed audit, unavailable agent, missing artifact, invalid assessment, or runtime failure blocks the check.

Another coding agent can use a tool-enabled command adapter:

```json
{"ciMode":"agent","reviewAgent":"command","skillCommand":["/approved/bin/run-studio-skill"],"isolation":"container","sampling":"always_on","timeoutSeconds":120}
```

The command reads an `obstudio.ci-skill/v2` request from stdin, loads the skill and references, and returns structured JSON on stdout. Audit responses contain `report` and `inventory`; verification responses contain `report` and `reviews`. Studio validates the response and writes report files. Update adapters that wrote output files directly. Native Codex and Claude Code runs receive only Studio's approved read/search tools; Studio computes code identity and runs the verifier. Follow `skills/references/organization-rules-ci.md` in the extracted package for stage behavior and output fields.

The earlier `reviewCommand` adapter accepted only a review prompt. Migrate it to `skillCommand` with actual skill execution, or select a native agent. Agent CI rejects the old contract instead of silently using the separate reviewer. An older runtime configuration containing an agent also selects the skill workflow.

### Agent authentication

Set `ciMode` to `agent` and choose `reviewAgent` in the runner's
`policy/configuration.json`. Supply the selected agent's API key through the
CI secret store. Keep credentials and login files outside the application
checkout and report artifacts.

**Codex.** Set `reviewAgent` to `codex`. Expose `OPENAI_API_KEY` during job
setup and sign in before starting Studio.

```sh
printenv OPENAI_API_KEY | codex login --with-api-key
```

On a fresh runner, give each job its own private `CODEX_HOME`. Use that
directory for both login and verification, and remove it when the job ends.
See [Codex API-key authentication](https://learn.chatgpt.com/docs/auth#sign-in-with-an-api-key).

**Claude Code.** Set `reviewAgent` to `claude-code` and expose
`ANTHROPIC_API_KEY` to the verifier job. Studio starts Claude Code in
non-interactive mode, where the CLI reads the key directly.
See [Claude Code environment variables](https://code.claude.com/docs/en/env-vars#authentication).

- **GitHub.** Add the key to the `organization-rules` environment secrets. Map
  it to an environment variable of the same name in the **Verify with protected
  code and policy** step of the [protected workflow](github.yml). For Codex, run
  the login command in that step before `run.sh`.
- **GitLab.** Add the key as a masked CI/CD variable in the application project
  where the verifier job runs. To use a protected variable, enable access to
  protected resources in merge request pipelines and protect both branches.
  The user starting the pipeline needs permission to push to or merge into the
  target branch. For MRs from unprotected feature branches, supply the key
  through the dedicated verifier runner's secret store. For Codex, add the login
  command to the controlled verifier job's `before_script`. See
  [GitLab merge request access to protected variables](https://docs.gitlab.com/ci/pipelines/merge_request_pipelines/#control-access-to-protected-variables-and-runners).

### Approved repository rules

CI supports installed local rules or a remote rules-file link. For GitLab, set
`APPROVED_RULES_MODE=local` to use the installed file. Set
`APPROVED_RULES_MODE=remote` and `APPROVED_RULES_URL` to download from a link.
The wrapper passes its read token only to retrieval and reuses that copy for
the whole job. Other providers can save the same URL profile in their
protected policy directory and use `obstudio rules ci`. The provider supplies
Git checkout and result publishing. Earlier repository/branch/path and fixed
commit settings remain readable for compatibility.


GitHub checks out the configured control repository at its approved commit on
each run. Its `policy/rules.yaml` supplies the expected rules.

For project-level GitLab jobs, set these organization-controlled project
variables:

| Variable | Value |
|---|---|
| `APPROVED_RULES_REPOSITORY_URL` | Credential-free Git URL of the approved rules repository |
| `APPROVED_RULES_COMMIT` | Full approved repository commit SHA |
| `APPROVED_RULES_PATH` | Rules file path within that repository |

The source-read credential needs read access to both repositories. Every job
fetches the exact approved rules commit into a separate temporary directory and
reads the rule file from that commit. The candidate cannot select this revision.
Updating `APPROVED_RULES_COMMIT` after approving new rules makes later checks
compare submitted results with the new version. A failed fetch blocks the job.
The temporary rules repository and source credentials are removed before agent
review or application execution.

Organizations distributing a complete approved runner package can keep using
its installed rules file by leaving these three variables unset. Configure all
three when CI must compare results with a repository release.

### Results

Basic and agent modes write `organization-rules-ci.json` and
`organization-rules-ci.md` into the protected job directory. GitLab includes
the Markdown in its job output and uploads both files. GitHub includes the
report in the job summary and required check and uploads the files as artifacts.
Reports identify the exact source revision, approved rules checksum and format
version, mismatched files, and agent decisions when applicable.

### Organization standards on PRs and MRs

The protected workflows can add an **Organization standards** section to the
PR or MR description. The Markdown report shows runtime totals when available,
with failed and blocked checks visible in a table. Expand the details to see
other checks from this run. For long reports, the description shows a limited
number of rows and links to the full report in GitHub Actions or the GitLab
job log. When the checks pass, Studio removes its section. The job result
still controls the merge check.

- In the protected GitHub workflow, set `ORG_RULES_PUBLISH_SUMMARY` to `true`.
  Give the existing GitHub App Pull requests write access in addition to its
  check permissions. Include `ci_summary.py` in the protected control checkout.
- In the protected GitLab project job, set `ORG_RULES_SUMMARY_TOKEN` to a
  masked project credential with API access that can edit the application's
  merge requests. Make it available to the dedicated MR job in the
  organization-controlled pipeline. The runner bundle includes `ci_summary.py`.
  The script removes this credential from the environment before starting verification.

If a write fails, the job logs where to find the report. The verifier still
returns its original result. The publisher skips a closed change, a changed
commit, or a GitLab pipeline superseded by a newer MR pipeline. GitLab 19.7
and later also rejects a concurrent description edit. GitHub and older GitLab
versions can replace an edit saved between the publisher's read and write.
Keep publishing disabled if the description must support simultaneous edits.

## Prepare the runner files

Build Studio from a reviewed checkout on a trusted Linux build machine:

```sh
make build
./build/obstudio rules --help
```

These commands are part of the current checkout. Use an approved build of this
code; the examples do not assume an older public release includes these rules
commands. Distribute the binary through the organization's artifact store or
CI image. Keep its version and checksum with the policy release.

Prepare this directory:

```text
organization-rules/
  bin/obstudio
  run.sh
  gitlab-project.sh
  git-askpass
  report_directory.py
  ci_summary.py
  policy/
    rules.yaml
    audit-application
    test-inputs.json
    configuration.json
```

The shell and Python files come from this directory. `rules.yaml` and
`configuration.json` are required for every mode. Set `OBSTUDIO_CI_ROOT` in the
protected runner configuration when the installed directory differs from
`/opt/organization-rules`. The GitLab job uses this path to locate the scripts,
binary, and policy files.

For runtime checks, the organization supplies these application-specific
inputs:

- In runtime-only mode, `audit-application`, when installed, is an executable that receives the candidate directory
  and exact commit SHA. It prints the current audit report as JSON, including
  complete application and route inventory and the native code identity. It
  must stop when discovery is incomplete. Updating an old report's code hash
  alone is insufficient.
- `test-inputs.json` names the application targets and requests to exercise.
  Its optional `applications[id].service` declares the service identity Studio
  supplies during verification. Use it when source expects an externally
  configured service name. The audit inventory must use that same identity.
  Its application image is pinned by SHA-256 digest and includes a Go compiler.
  Set `applications[id].goPackage` to the main package, such as `.` or
  `./cmd/server`. Studio builds that package from the inventoried candidate
  source and runs the resulting executable.
- `configuration.json` selects container isolation, capture timeout, sampling,
  and the coding agent for written-rule review when needed.

Agent mode obtains fresh inventory from `otel-audit`. For runtime-only mode without an audit adapter, submit a complete `.observe/otel-audit.json` inventory for current `codeHash`. Studio validates that binding before runtime checks. The current verifier requires at least one planned telemetry check; a guidance-only file stays blocked in runtime CI until executable checks are available.

Application discovery and test inputs need to be prepared for each supported
application. The current local demo discovers literal Go/chi routes in its
fixture application. Additional application patterns need their own adapter
coverage. See the
[verification workflow](../../skills/organization-rules/SKILL.md#verify-and-resume).

For telemetry checks, configuration starts with:

```json
{"sampling":"always_on","timeoutSeconds":60,"isolation":"container"}
```

Studio invokes the approved image's Go compiler to build `goPackage` from a
source snapshot. It then mounts the compiled binary as `/obstudio/application`
and launches it with a read-only container root, user 65534, and private runtime
storage. Provision the compiler and the dependencies needed for an offline
build. A vendored dependency tree can travel with the inventoried source;
configured module caches are mounted read-only during compilation.

The application must listen on the supplied `PORT`, accept the configured test
requests, and flush telemetry during the configured shutdown. Set
`applications[id].shutdownPath` to a test-only HTTP endpoint that flushes the
OpenTelemetry providers and exits. Supply any required application arguments
through `applications[id].command`; Studio uses arguments after its first
element when launching the compiled application.

For a GitLab shell runner, install the prepared files on its dedicated Linux
machine. The following variables name the organization's reviewed input files:
`RULES_FILE`, `AUDIT_ADAPTER`, `TEST_INPUTS_FILE`, and `CONFIGURATION_FILE`.

```sh
sudo install -d /opt/organization-rules/bin /opt/organization-rules/policy
sudo install -m 755 build/obstudio /opt/organization-rules/bin/obstudio
sudo install -m 755 integrations/organization-rules/run.sh \
  integrations/organization-rules/gitlab-project.sh \
  integrations/organization-rules/git-askpass /opt/organization-rules/
sudo install -m 644 integrations/organization-rules/{report_directory,ci_summary}.py /opt/organization-rules/
sudo install -m 755 "$AUDIT_ADAPTER" /opt/organization-rules/policy/audit-application
sudo install -m 644 "$RULES_FILE" /opt/organization-rules/policy/rules.yaml
sudo install -m 644 "$TEST_INPUTS_FILE" /opt/organization-rules/policy/test-inputs.json
sudo install -m 644 "$CONFIGURATION_FILE" /opt/organization-rules/policy/configuration.json
/opt/organization-rules/bin/obstudio rules validate /opt/organization-rules/policy/rules.yaml
```

The trusted runner needs Bash, Git, curl, jq, Docker, Python 3 for bundled skill helpers, and any dependencies of
`audit-application` when that adapter is used. Create a working directory owned by the runner account,
such as `/srv/obstudio/jobs`, and set `ORG_RULES_JOB_ROOT` to that path. When
the runner itself is containerized, mount this directory at the same absolute
path on the Docker host and runner. Studio starts sibling application
containers that read the candidate at this path.

On a Linux host with the `gitlab-runner` account:

```sh
sudo install -d -o gitlab-runner -g gitlab-runner -m 700 /srv/obstudio/jobs
sudo -u gitlab-runner docker info
```

Configure Docker access for this dedicated account before continuing. Docker
access gives the runner control over its host. Organization-owned scripts run
on this machine; application builds and requests run inside the verifier's
application container. Run unrelated CI jobs on other runners. GitLab explains
these boundaries in [runner security](https://docs.gitlab.com/runner/security/).

## Enable a GitLab project

1. Create an organization-controlled configuration project. Give application
   Developers read access and give write access only to the people maintaining
   CI checks. Commit [gitlab-project.yml](gitlab-project.yml) there and record
   its full commit SHA.
2. Install and register a dedicated project runner with the Shell executor.
   Give it the tag `organization-rules-verifier`, disable untagged jobs, and
   lock it to the application project. Ordinary feature-branch MRs need a
   runner allowed to run those branches. Use this runner only with the
   organization-controlled configuration.
3. In the application project, open Settings → CI/CD → General pipelines.
   Set CI/CD configuration file to
   `gitlab-project.yml@<configuration-project-path>:<full-commit-SHA>`.
   This chooses the project's CI entry file; keep any other required jobs in
   this controlled configuration as well. Developer-edited `.gitlab-ci.yml`
   files are outside this setup's execution path.
4. Provide the variables in the table below. Disable pipeline-variable
   overrides and parent-project execution of fork pipelines for this setup.
5. Open Settings → Merge requests → Merge checks. Enable Pipelines must
   succeed and leave Skipped pipelines are considered successful disabled.
6. Protect the target branch. Require changes through MRs and set direct push
   access to No one. Choose who may merge through the organization's roles.
7. Open an MR from a branch in the same project. Push another commit to verify
   that a new MR pipeline starts. Check both a passing change and a deliberate
   rule failure before enabling this for normal development.

After creating the project runner in Settings → CI/CD → Runners, register it
on the prepared Linux machine. Set `GITLAB_URL` to the organization's GitLab
URL. Enter the new runner's authentication token when prompted:

```sh
sudo gitlab-runner register --url "$GITLAB_URL" --executor shell
sudo gitlab-runner verify
```

Keep the runner's token in its private runner configuration. Choose tags and
project access when creating the runner; GitLab's current registration flow
uses a runner authentication token. See [runner registration](https://docs.gitlab.com/runner/register/).

GitLab supports a CI configuration file in another project and a selected
revision. Its merge settings can require a pipeline and reject skipped
pipelines. See [pipeline configuration](https://docs.gitlab.com/ci/pipelines/settings/#specify-a-custom-cicd-configuration-file)
and [merge checks](https://docs.gitlab.com/user/project/merge_requests/auto_merge/#require-a-successful-pipeline-for-merge).

| Variable | Value |
|---|---|
| `APPROVED_PROJECT_ID` | Numeric application project ID |
| `APPROVED_REPOSITORY_URL` | Application Git URL, with credentials supplied separately |
| `ORG_RULES_JOB_ROOT` | Existing absolute working directory on the runner |
| `SOURCE_READ_TOKEN` | Masked credential with `read_api` and `read_repository` access to the application |

The read credential must be available to the MR job. In this project-level
setup, that means an unprotected variable on the dedicated project. Only the
controlled pipeline may run there. The script uses the credential for the API
and Git fetch, then removes it from its environment before verification.

The job checks the project and pipeline through GitLab's API, fetches the exact
commit, and runs the installed verifier and policy. Application source runs in
the verifier's separate application container. JSON reports and `console.txt`
appear under the job's `organization-rules-artifacts` artifact. Set
`ORG_RULES_REPORT_DIRECTORY` to use another untracked folder relative to the job
directory, such as `ci/organization-rules-reports`. Reserve that folder for
reports. Cleanup preserves tracked files, including staged additions and files
removed from the index but still present in the current commit. It also rejects
nested repositories and paths through symbolic-link folders. A collision stops
the job; choose another report directory and rerun it. The workflow and installed
bundle must come from the same reviewed release so the cleanup helper is present.

This setup trusts project Maintainers, who can change CI settings. For
organization enforcement over project Maintainers, evaluate the Ultimate
[pipeline execution policy](https://docs.gitlab.com/user/application_security/policies/pipeline_execution_policies/)
deployment using [gitlab-policy.yml](gitlab-policy.yml),
[gitlab.yml](gitlab.yml), and [gitlab-verifier.yml](gitlab-verifier.yml).
That separate-project policy deployment needs its own licensed integration
test. Validate the project-level setup separately on its target GitLab installation.

## Enable a GitHub repository

1. Put the prepared bundle in an organization-controlled private repository.
   Its root contains `bin/obstudio`, `run.sh`, and `policy/` as shown above.
   Record the reviewed commit SHA. For this workflow, the bundle's binary must
   run on Linux x86-64, matching the hosted Ubuntu runner.
2. Create a GitHub App for the required check. Give it Checks write access and
   install it for the application repository. Create a separate read-only
   credential for fetching the private configuration repository.
3. Create the repository environment `organization-rules`. Configure the
   variables and secrets below and restrict environment deployments to the
   approved protected branch.
4. Copy [github.yml](github.yml) to
   `.github/workflows/organization-rules.yml` on the application's default
   branch. Review the official action versions against the organization's
   dependency policy before rollout.
   For public repositories, configure an applicable Actions event policy that
   allows `pull_request_target`. GitHub's default event policy blocks this event
   in affected public repositories. See [GitHub's event-policy setup](https://docs.github.com/en/actions/reference/security/securely-using-pull_request_target#default-policy-for-pull_request_target).
5. Open a same-repository PR. The workflow starts an `Organization rules`
   check on the exact PR head SHA, runs the verifier, and completes that check
   through the GitHub App. A verification failure or missing result reports a
   failed check.
6. In the organization's ruleset for the target repositories and branches,
   enable **Require workflows to pass before merging** and select the approved
   `.github/workflows/organization-rules.yml` workflow. This requirement covers
   the whole run, including App authentication and checkout. Use the required
   workflow rule rather than a status check named after its `verify` job:
   `pull_request_target` runs in the base branch context.
7. Also require the `Organization rules` check and select the dedicated GitHub
   App as its expected source. Configure bypass roles through the organization's
   existing approval process.

The required workflow prevents a failed App-token request from leaving an older
passing App check as the only merge requirement. Required workflows must be
available in the organization's GitHub plan and configured by its administrator.
Keep this workflow requirement active when rotating App credentials or rerunning
the same commit. This repository supplies the workflow; installing it does not
change a customer's ruleset.

| Setting | Kind | Purpose |
|---|---|---|
| `ORG_RULES_CONTROL_REPOSITORY` | Variable | Configuration repository in `owner/repository` form |
| `ORG_RULES_CONTROL_COMMIT` | Variable | Full reviewed configuration commit SHA |
| `ORG_RULES_CONTROL_READ_TOKEN` | Secret | Read access to the private configuration repository |
| `ORG_RULES_CHECK_APP_ID` | Variable | GitHub App ID |
| `ORG_RULES_CHECK_APP_PRIVATE_KEY` | Secret | Private key used to publish the App's check |

The workflow uses `pull_request_target` so GitHub reads the workflow from the
base repository. Candidate files are fetched as data; the installed verifier
executes the application only inside its application container. Keep candidate
build scripts and local actions out of the privileged host steps. See
[workflow events](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#pull_request_target),
[required workflows](https://docs.github.com/en/enterprise-cloud@latest/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets#require-workflows-to-pass-before-merging), and [required check sources](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets#require-status-checks-to-pass-before-merging).

The hosted runner receives the binary by checking out the bundle on each run;
it needs no editor extension. A self-hosted Linux runner can use the same
installed layout as GitLab. Fork PRs and merge-queue events require additional
workflow validation before they are advertised as supported. GitHub provider
enforcement has not been exercised by the local GitLab test.

## Written instructions in CI

In agent mode, `otel-audit` includes written requirements in its source inspection, and `otel-verify` assesses them using current source and available runtime evidence. Missing evidence or an unavailable skill runner keeps the requirement unfinished. External approval requirements need actual approval evidence. Legacy `review: human` items remain unfinished until a supported approval record is available.

LLM-off CI validates the completed written-rule results in the submitted instrumentation report along with code and rules bindings. It performs no fresh agent review.

## Roll out updated rules

A push to an application branch starts a new check. Updating a runner's rules
file alone does not rerun every open PR or MR. The organization must include
that step in its policy release procedure:

1. Pause merges while changing the required-check setup.
2. Pause the verifier runner, install the complete reviewed rules and verifier
   bundle, and update the configuration reference where needed.
3. Start a new required pipeline or workflow for every open PR or MR head.
4. Confirm that each head has a new pending or completed required check before
   restoring merge permissions. Resume the runner to process pending jobs.

Keep results from earlier rule versions as history. A continuous organization
rollout service would automate this procedure; it is additional work.

## Validate the installation

Open a passing MR, introduce a failing telemetry value, and repair it. Keep the
native report's rule ID, code SHA, rules hash, and captured telemetry with the
pipeline result. Also test missing policy, a skipped pipeline, a new head after
an earlier pass, and a candidate-supplied fake verifier or report.

Use the [deployment checklist](TESTING.md) to record the tested versions,
passing and failing jobs, and merge-gate results.
