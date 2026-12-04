# CI package validation

All eight PR and MR checks produced the expected result. Tests used real GitHub
PRs with self-hosted Linux runners and a running local GitLab instance.

| Provider | LLM | Healthy application | Wrong metric unit |
|---|---|---|---|
| GitHub | Off | [PASS](https://github.com/tilakchowdary/obstudio-ci-demo-20261130/actions/runs/46384442348/job/141731998198) | [BLOCKED](https://github.com/tilakchowdary/obstudio-ci-demo-20261130/actions/runs/46384449681/job/141731980021) |
| GitHub | On | [REVIEWED](https://github.com/tilakchowdary/obstudio-ci-demo-20261130/actions/runs/46384442348/job/141731994964) | [FAIL](https://github.com/tilakchowdary/obstudio-ci-demo-20261130/actions/runs/46384449681/job/141731980609) |
| Local GitLab | Off | [PASS](http://gitlab.localhost:18949/root/obstudio-ci-demo-20261130/-/jobs/120) | [BLOCKED](http://gitlab.localhost:18949/root/obstudio-ci-demo-20261130/-/jobs/122) |
| Local GitLab | On | [REVIEWED](http://gitlab.localhost:18949/root/obstudio-ci-demo-20261130/-/jobs/125) | [FAIL](http://gitlab.localhost:18949/root/obstudio-ci-demo-20261130/-/jobs/124) |

With LLM off, CI accepted current passing reports. Changing the application
from metric unit `s` to `ms` while retaining those reports produced a
`source_mismatch` and blocked the check.

Each LLM-on job ran the embedded `otel-audit` and `otel-verify` skills
through Codex, with native runtime checks between them. Both skills completed
in each final run. Healthy telemetry passed all seven native checks and the
written privacy requirement. The changed application emitted the wrong metric
unit, which failed the runtime checks and the CI job.

Every final report identifies the selected application commit and approved
`rulesHash`. Result assertions also checked that basic mode performed report
validation and that agent mode completed both skills. GitLab marked the healthy
MR as mergeable. A Developer with merge permission attempted to merge the failing
MR; GitLab rejected it with HTTP 405.

## Installation and configuration

A separate [GitHub run](https://github.com/tilakchowdary/obstudio-ci-demo-20261130/actions/runs/46386139637)
verified the reusable Action's `bundle` and `bundle-sha256` inputs. It installed
the archive in a fresh job directory and passed report validation for the
selected application commit.

The [package PR](https://github.com/tilakchowdary/obstudio-ci-packages-20261130/pull/1)
also passed its four bundle tests on a GitHub-hosted Ubuntu runner. Copilot
review was requested for the package PR and both demonstration PRs.

GitLab's CI validator accepted the published component through an actual
`include: component` reference. An unsupported `mode` value failed validation.
An installed bundle also ran successfully as Linux user `65534:65534`.

The live setup used Linux ARM64, GitHub Runner 2.338.2, GitLab 19.5.6, GitLab
Runner 19.5.3, and Codex CLI 0.163.0. The Studio binary was built from this
checkout with version `0.0.21-ci`.

## Local checks

```sh
python3 -m unittest discover -s integrations/organization-rules -p 'test_*.py'
```

18 tests passed on macOS. The same suite passed in Linux with:

```sh
docker run --rm \
  -v "$PWD/integrations/organization-rules:/package:ro" \
  --entrypoint python3 obstudio-ci-skills:20261123 \
  -m unittest discover -s /package -p 'test_*.py'
```

Tests cover both CI modes, successful and failed checks, checksum rejection,
unsafe archive entries, installation permissions, existing-install preservation,
and separate report directories. They also retain the earlier runner and
provider contract tests.

```sh
uv run --project evals make agent-policy-check
```

49 policy tests and eight guideline contract tests passed. The policy checker
also passed. Bash syntax checks, Python compilation, and whitespace checks
passed for the changed files. The main CI workflow now includes the package
unit test command.

## Scope and remaining validation

GitHub rejected enabling required branch checks on the private test repository
because this account needs a different plan for that feature. Its PR job
execution, reports, artifacts, and automatic bundle installation were tested.
GitLab's merge gate was tested through a real merge attempt.

Full skill execution used self-hosted Linux runners and Codex. Full skill runs
on GitHub-hosted runners, Claude Code, fork contributions, merge queues, and
GitLab Ultimate policy injection need separate deployment tests. Full Go,
editor, and UI suites were outside this packaging change. Canonical skill
content stayed unchanged.

Initial agent attempts stopped because the earlier test credential had
expired. The test sign-in was refreshed before the final runs. Earlier failure
artifacts were retained locally, and final artifacts were checked against the
current run results.

Raw evidence is under `.workspace/ci-packages-20261130/`, including
`live-results.json`, `final-proof.json`, `action-install-proof.json`,
`gitlab-merge-gate.json`, component validation responses, job artifacts,
and test logs. Existing ERD files and Confluence content stayed unchanged.
