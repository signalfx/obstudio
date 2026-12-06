# CI package testing

Run the integration contract tests from the repository root:

```sh
python3 -m unittest discover -s integrations/organization-rules -p 'test_*.py'
```

These tests execute the shell runners, package builder, installer, and provider
result scripts with temporary files and stubbed provider APIs. They cover mode
selection, source revision arguments, checksum rejection, unsafe archives,
installation permissions, preservation of existing installations, report
isolation, and cleanup after failures. They also check that agent mode leaves
fresh discovery to the Studio audit skill.

## Deployment checks

Build and install a bundle using [PACKAGING.md](PACKAGING.md). Use a test
application and a separate protected policy directory, then exercise both modes:

| Mode | Passing case | Failing cases |
|---|---|---|
| `basic` | Current reports cover every applicable requirement and match the application revision, `codeHash`, and `rulesHash` | Change application code or rules while keeping old reports; omit a required result |
| `agent` | Audit, runtime checks, and verification finish with the required telemetry | Emit a wrong metric unit; omit a required attribute; interrupt a skill; remove runtime inputs |

Inspect each job's report, exit result, and published status. A failed run must
remove results left by an earlier run. Reuse a job directory to check that cleanup
path, and run two jobs together to check that their temporary files and reports
stay separate.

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
