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

The supplied jobs gate merges on the instrumentation required by the
organization's `rules.yaml`. They check every applicable application, route,
and case. Missing instrumentation fails the gate. An incomplete source
inventory, stale evidence, or an unassessed required rule blocks it.

Runtime verification appears separately in the report. When the runner can
start the application, Studio records the checks it executed and the telemetry
it received. Missing runtime inputs, a failed assertion, or an application
that cannot start does not change the instrumentation gate. Jobs with both
checks and blockers show the two outcomes separately in the PR or MR.

Use `"ciGate":"runtime"` in the protected configuration for an installation
that deliberately requires runtime results. That setting keeps the older
runtime gate, including its submitted-evidence contract for basic mode. An
existing `"ciMode":"runtime"` configuration keeps that gate unless the
organization explicitly chooses `"ciGate":"instrumentation"`.

## Select a CI mode

Set `ciMode` in protected `policy/configuration.json`:

| Mode | Instrumentation evidence | Runtime evidence |
|---|---|---|
| `basic` | Revalidates a submitted source audit against the candidate and approved rules | Evaluates an external capture or shows current submitted results |
| `agent` | Validates submitted source evidence or uses an agent with read and search tools to assess current source | Evaluates an external capture when supplied. Otherwise runs native checks when configured |
| `auto` | Chooses agent mode when a reviewer is configured and basic mode otherwise | Uses the selected mode |
| `runtime` | Uses a submitted source audit when the instrumentation gate is explicitly selected | Runs native checks when supported; an explicitly configured agent selects agent mode |

### Report validation with LLM off

Submit `.observe/otel-audit.json` from the Studio audit with its source
assessments. If instrumentation changed the code, refresh the audit or its
current-source section after the changes. CI checks the exact revision,
`codeHash`, `rulesHash`, complete rule coverage, and the cited source lines.
Committing generated reports does not change `codeHash`. A submitted
`.observe/otel-instrumentation.json` can supply current runtime results for
the report.

Use `{"ciMode":"basic"}`. Installations that explicitly require runtime
verification in basic mode still submit the instrumentation report and
`.observe/organization-rules-evidence.json` created by `obstudio rules evidence create`.

### Audit with LLM on

Use `{"ciMode":"agent","reviewAgent":"codex"}` or select `claude-code`.
Studio validates a submitted source audit with the same checks as basic mode.
If the audit file is missing, the coding agent uses Studio's read and search
tools to assess the current source. Studio validates the returned evidence
before deciding whether the gate passes. A job with a current submitted audit
can run without an LLM, including when CI fetches approved rules YAML from a
remote repository.

To collect optional runtime evidence, supply the Linux container settings
and reviewed `test-inputs.json` described in the runner setup. Studio limits
that runtime phase to two minutes after the source check.

A protected `skillCommand` adapter reads the `obstudio.ci-skill/v2` manifest
and returns JSON. For a tool-assisted instrumentation assessment, the request includes
`sourceRulesHash` and omits `skillPath`. Its response contains `report`, `inventory`, and
`sourceReview`. The latter records the input code and rules hashes and the
per-rule source evidence using the ordinary Studio audit shape. The
explicit runtime gate keeps the audit response with `report` and `inventory`,
then invokes `otel-verify` with the native runtime results. Replace the older
prompt-only `reviewCommand` with a structured adapter or a supported coding
agent.

### Use runtime evidence from an existing CI job

Use the existing Windows, macOS, or Linux test job to build and start the
candidate application with its usual tools. Start a dedicated OTLP receiver
before starting the application for each approved test request. Use a fresh
process for each request so cumulative metrics from earlier requests do not
carry over. Flush the application's telemetry before closing the capture. Use the same checkout and exact rules and test input file on the
producer and verifier. Configure Git to keep repository line endings on both
runners, for example by checking out with `core.autocrlf=false` on Windows.

Keep the approved files and generated artifacts outside the source checkout
or in its ignored `.observe/` directory. Write a UTF-8 JSON array with one
entry per captured target and case. The entries contain:

- `target` and `case` from the approved test inputs, the actual HTTP `method`
  and `path`, and the numeric `responseStatus`.
- UTC timestamps in RFC 3339 for `started` (receiver startup),
  `requestStarted`, and `finished` (capture closed). All clocks are from
  the runner that captured the request.
- The injected W3C trace context, split into `traceId` (32 hexadecimal
  characters) and `parentId` (16 hexadecimal characters). Use a fresh
  trace context for each request. For named spans or logs on a templated route,
  also capture a matching entry span with `http.route` and
  `http.request.method` so Studio can confirm which route handled the request.
- The configured `sampling` value, `isolated` for a dedicated capture, and
  `complete` only after the exporter flush and capture finish. Include
  `dropped` and `rejected` counts if the capture reports either condition.
- `traces`, `metrics`, and `logs`, as arrays of OTLP JSON export request
  objects for each signal. For instance, a trace request has a
  `resourceSpans` field. An NDJSON export can be read one JSON object per
  line and assembled into the corresponding array. Include the captured
  payloads, including their OTLP types.

Package the captures on the same job that ran the application. This command
works with the Windows and macOS Studio binaries and does not start the app:

```sh
obstudio rules runtime-evidence --project . --rules .observe/rules.yaml --test-inputs .observe/test-inputs.json --cases .observe/captured-cases.json --output .observe/runtime-evidence.json
```

Upload `.observe/runtime-evidence.json` as a CI artifact. The artifact contains telemetry
from the test, so use test data and your normal CI artifact access controls.
The command limits the packaged artifact to 16 MiB and binds it to the
commit, `codeHash`, `rulesHash`, and approved test inputs.

Download the artifact into a separate directory outside the candidate
checkout in the verifier job. Put the approved `test-inputs.json` alongside
`configuration.json` in the protected policy directory. Use
`obstudio rules ci --gate instrumentation --runtime-evidence /path/runtime-evidence.json`
with the normal candidate and policy arguments, or pass the path as:

- For GitHub Actions, use `actions/download-artifact` in the verifier job
  with the name from the producer job and a path under `runner.temp`.
  Pass the downloaded file's absolute path to the Action's
  `runtime-evidence` input.
- For GitLab, use the same artifact path in an earlier-stage producer job and
  add that job to the verifier's `dependencies` list. For an included
  component, override `dependencies` and add a `before_script` on the
  configured verifier job name. GitLab extracts the artifact into the project
  directory. Use an ignored artifact path, stage the downloaded file outside
  the project directory, and export its absolute path as
  `ORG_RULES_RUNTIME_EVIDENCE`. Use `runtime-evidence` instead when a
  deployment already stages artifacts at a known path outside the checkout.
- For a separately provisioned protected verifier workflow, configure its
  artifact download step and set `ORG_RULES_RUNTIME_EVIDENCE` in the verifier
  job. Select the source pipeline by the verified revision. Studio checks
  the artifact against the same revision before using it.

Both `basic` and `agent` independently evaluate the OTLP against the
current rules and the cases required by the source audit. Stale artifacts,
ambiguous or missing captures, and unfinished exporter flushes appear as
blocked runtime checks. A confirmed runtime failure stays visible beside
blocked checks. The instrumentation result still decides whether the PR or
MR can merge. Omit the input to keep the existing runtime behavior.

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
protected policy directory and use `obstudio rules ci --gate instrumentation`. The provider supplies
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
PR or MR description. The Markdown report shows the instrumentation gate and
runtime verification separately, with failed and blocked checks visible.
Expand the details for other checks, or open the full report in GitHub Actions
or the GitLab job log. The job result controls merging. The explicit runtime
gate clears its description section on a pass.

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

For the instrumentation gate, submit a complete `.observe/otel-audit.json`
with current source coverage. An agent can use read and search tools to obtain
the inventory and coverage when this file is missing. Agent mode with the
explicit runtime gate obtains fresh inventory through `otel-audit`. Studio
validates the audit's code binding before runtime checks.

Local process verification starts a fresh application process and gives it a
dedicated telemetry receiver. The process has the developer's filesystem and
network access. CI jobs that execute the application require container
isolation.

Local Go builds keep dependency settings such as `GOPROXY` and `GOPRIVATE`,
plus standard proxy, certificate, Git, and SSH configuration. Use these
settings for private modules. Studio excludes unrelated shell environment
variables from the build.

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

The source audit assesses each written instruction against its scope and
cites source evidence. Basic mode validates the assessment in the submitted
audit. Agent mode can assess source through read and search tools when a
submitted audit is missing. Legacy `review: human` items stay
blocked until a supported owner approval record is available.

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
