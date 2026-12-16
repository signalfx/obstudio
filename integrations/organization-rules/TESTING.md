# CI package testing

Run the integration contract tests from the repository root:

```sh
python3 -m unittest discover -s integrations/organization-rules -p 'test_*.py'
```

These tests execute the shell runners, package builder, installer, and provider
result scripts with temporary files and stubbed provider APIs. They cover mode
selection, source revision arguments, checksum rejection, unsafe archives,
installation permissions, preservation of existing installations, report
isolation, custom report directories, and cleanup after failures. Real temporary
Git repositories prove cleanup preserves tracked files, staged additions and
deletions, linked worktrees, and nested repositories. The component tests also
track a file after setup and confirm both publication and exit cleanup preserve
it. Direct shared-runner tests reject policy/application directory overlaps,
including symbolic-link aliases, before cleanup. A policy checkout with tracked
report files is rejected while its files remain intact. Agent mode can assess
source through read and search tools when a submitted audit is unavailable.

## Deployment checks

Build and install a bundle using [PACKAGING.md](PACKAGING.md). Use a test
application and a separate protected policy directory, then exercise both modes:

| Mode | Passing case | Failing cases |
|---|---|---|
| `basic` | CI checks out the requested revision and validates the submitted audit against `codeHash` and `rulesHash` | Change code or rules while keeping an old audit, or omit a required assessment |
| `agent` | A submitted audit passes without a model, and a missing audit triggers assessment through read and search tools | Omit required instrumentation or interrupt the audit |

For either mode, confirm that runtime failures and blockers stay visible in
their own section. A missing runtime input should leave a passing
instrumentation gate green. With `ciGate` set to `runtime`, verify that the
same missing input blocks the job.

`TestCIExternalRuntimeEvidence` runs on Windows, macOS, and Linux. In both
LLM modes, the test packages a telemetry fixture and reads it in the verifier.
It checks a missing span, incomplete or stale evidence, and a passing runtime
result when the instrumentation gate fails.

To test an application in your CI, run its existing test job, upload its
telemetry capture, and check the verifier's results in both modes.

Inspect each job's report, exit result, and published status. A failed run must
remove results left by an earlier run. Reuse a job directory to check that cleanup
path, and run two jobs together to check that their temporary files and reports
stay separate.

Set the component's `reports-directory` input to a custom untracked path and
check its uploaded artifacts on passing and failing jobs. Repeat with a tracked
file under that path: the job must fail before running checks and preserve the
file. For the protected project job use `ORG_RULES_REPORT_DIRECTORY`; for the
separate verifier template use `reports_directory`.

Validate the GitLab component through an actual `include: component` reference
on the target GitLab installation. Confirm an unsupported mode is rejected.
For GitHub, exercise both a preinstalled bundle and the Action's `bundle` plus
`bundle-sha256` inputs. Confirm that a failed job prevents a merge under the
organization's required-check settings.

## Validation scope

Local contract tests prove runner behavior with their supplied fixtures. Live
provider jobs additionally prove checkout, authentication, component loading,
artifact publishing, and merge settings for that installation. Record the tested
Studio commit, runner version, agent, application commit, rules, job URLs, and
results with each deployment test.

Earlier GitHub and local GitLab runs used a pre-split Studio build. Repeat the
matrix for the final installed bundle. Fork contributions, merge queues,
GitLab Ultimate policy injection, and each coding agent need their own deployment
checks before an organization relies on those paths.
