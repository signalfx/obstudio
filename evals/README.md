# Skill Evals

Skill evals are pytest-collected JSON files. Each fixture keeps its eval
definitions under a service-local `eval/` folder:

```text
evals/<language>/<service>/eval/qual/audit.json
evals/<language>/<service>/eval/qual/instrument.json
evals/<language>/<service>/eval/runtime/instrument.json
evals/<language>/<service>/eval/sanity/audit.json
```

Only create the kind folders a service actually needs. The make targets select
these directories with global-style path patterns such as `*/*/eval/qual`,
`*/*/eval/runtime`, and `*/*/eval/sanity`.

Each eval defines `prompts[]` task variants. The harness separates the eval
kind from the baseline decision:

- `validation` validates JSON and skill source availability without Codex.
- `sanity` runs quick loaded-skill guards such as final output and skill
  visibility.
- `rubric` runs the task and a schema-constrained judge pass.
- `runtime` runs Docker/Splunk Observability Studio telemetry checks.
- `AB=1` adds the no-skill baseline side to any live eval kind.

| Eval Type | What Runs | What It Proves | Output |
|---|---|---|---|
| Validation | Pytest collection only | JSON shape, eval directory, skill source | Validation report |
| Sanity | Codex with `.agents/skills/<skill>` visible | Skill loads and the task completes | Sanity report |
| Rubric | Codex task plus schema-constrained judge | Semantic quality and workflow fit | Rubric report |
| Runtime Checks | Docker Compose plus Splunk Observability Studio API queries | Live spans, metrics, and logs are emitted after traffic | Runtime report |
| A/B | Adds the no-skill baseline side to sanity, rubric, or runtime | Skill lift over baseline | Same report shape with baseline columns populated |

Validation is the fast gate for CI: it proves the eval JSONs are collectable and
the referenced skill source exists. Live evals run the loaded-skill side by
default. Pass `AB=1`, `WITH=ab`, or use the `*-ab` target to add the baseline.

Each eval JSON keeps the human-facing tasks at the top, then only the checks for
that eval kind:

```json
{
  "skill": "otel-audit",
  "prompts": [
    {
      "id": "direct",
      "task": "Scan the service in ./service for observability gaps."
    }
  ],
  "rubric": [
    "Identifies the relevant entrypoint and current telemetry state."
  ]
}
```

Mode-specific JSON files are grouped by role:

```text
eval/sanity/*.json     # quick skill-loading checks
eval/runtime/*.json    # Docker/Splunk Observability Studio runtime checks
eval/qual/*.json       # schema-constrained rubric checks
```

The default sanity pattern picks `evals/sanity/skill-smoke/eval/sanity/`, a
dummy fixture used only to prove that the selected skill loads and the prompt
returns quickly.

Rubric evals may set `judge_inputs` or `judge_prompt` when the judge should
inspect artifacts other than a service directory.

Use model-based evals to assess skill decisions, planning and application
workflows. Test report-state transitions, generated command arguments and
launcher branches with ordinary automated tests. Those checks have exact
expected results and do not need an agent to write and run another test script.
The report CLI checks live in `test_evidence_reports.py`; Python launcher checks
live in `test_default_local_log_export_guidance.py`. Selection and generated
command checks live in `skills/references/tests/test_observe_report_selection.py`.

### Logging workflows

The Go, Java and Python basic service fixtures define bare `$otel-audit ./service`,
`$otel-instrument ./service` and `$otel-verify ./service` tasks. Run the stages
on the same workspace with the eval environment active:

```sh
uv run python run_logging_workflow.py --language python --trial 1 \
  --studio-binary /path/to/obstudio \
  --codex-home ../.workspace/codex-evals/codex-home \
  --output ../.workspace/logging-workflow/python-trial-1
```

For basic regression, select `go` or `java` or `python` and run trial 1
once per enabled language. Trials 2 and 3 repeat the same task to measure reliability;
run them explicitly when measuring variation, rather than counting them as new
scenarios. Each invocation runs only its selected trial. The runner needs
a POSIX host and the language toolchain on `PATH`, including Java 21 and Go 1.24 for the enabled fixtures. It creates an isolated local receiver without cloud credentials,
retains source and execution evidence, and preserves application reports for
stage handoff. Judge feedback stays outside later actor inputs. Actor and judge
execution must use the `codex-evals.logging.toml` configuration's
`gpt-6.1-sol` with high reasoning effort.

After instrumentation and verification, the host checker launches the generated
service through `make dev` and checks concurrent synchronous/asynchronous log
joins to real SDK spans, original native output and operator Resource identity.
Identity profiles cover Resource-only service name, an explicit name overriding
a conflicting Resource name, and SDK-supported whitespace, checking name,
version and an unrelated attribute on logs and spans. They do not establish
metrics Resources, absent/default identity, percent encoding or header behavior.
Receipts are captured while the producer is alive, before bounded cleanup;
this check does not establish final-record drain or post-exit persistence.
A standalone verify task lacking audit/selection prerequisites is a negative
control and supplies no instrumented runtime coverage.

The 9 enabled role definitions extend one [logging rubric](rubrics/logging-common.json)
and share one additions file per language. Role-specific checks stay in their
own definitions. Eight focused judges inspect the same completed
task, covering 63 checklist items in total. Each item receives its own result,
explanation and evidence. Judges run in separate temporary folders and share
one 2400-second budget per stage, configured by `agent.judge_timeout` in
`codex-evals.logging.toml`. The paired runner's `--judge-timeout` explicitly
overrides that value and records the resolved budget and its source. The general
eval configuration keeps its existing budget. Raw judge answers, diagnostics and
combined result are retained under `<role>.rubric/`. Successful judge calls
must bind the actual configured model, effort and working directory before
their temporary folders are removed. Required runtime and evidence-receipt gates remain independent of
semantic grades. The receipt gate checks declared controls, derived statuses
and final report hashes; semantic review still assesses contract completeness
and whether the controls prove it. See the
[shared-rubric and strict-output options](../pytest-codex-evals/README.md)
for definition and output formats. Bare tasks are sent unchanged, with the
loading guard requiring source-bound full skill input or a complete skill read
before application work.

To run one logging eval through Make, select this configuration explicitly. From the
repository root:

```sh
make eval-rubric SKILL=skills/otel-audit CASE=python/flask-basic \
  PROMPT=logging-trial-1 EVAL_CONFIG=codex-evals.logging.toml
```

Use this configuration for logging-contract rubric runs and the paired logging
workflow. Other rubric, validation and sanity runs keep their selected
configurations, which remain recorded in their reports. Publish each skill's
report for a given eval kind from one configuration; do not combine runs from
different configurations.

The FastAPI/Celery instrumentation case runs a web server, worker and Redis,
then writes verification and evidence reports. Give that work a bounded
30-minute actor budget with the existing per-run option:

```sh
PYTEST_ADDOPTS=--agent-timeout=1800 make eval-rubric \
  SKILL=skills/otel-instrument \
  CASE=python/fastapi-celery/eval/qual/instrument.json \
  PROMPT=runtime-preserving EVAL_CONFIG=codex-evals.logging.toml
```

This changes only that invocation's execution limit. It preserves the task,
checklist, models and judge budget; `run.json` records the effective
`agent_timeout`. A timeout remains a failed run, so inspect its progress and
retain the result before deciding whether another run is justified.

The 2400-second judge budget covers all eight judges together. If it expires, remaining items stay
ungraded and the required result is incomplete.

Use the paired runner for bare logging instrumentation and verification tasks
that need live evidence. Native Make instrumentation runs should select the
compatibility cases with `CASE` and `PROMPT`; standalone verification remains a
prerequisite-negative control. Only the paired runner configures the host checker
and isolated receiver. An ordinary `make eval-rubric` run does not provision them
automatically;
missing required runtime proof remains unproven. For one standalone
missing-prerequisite negative control, use:

```sh
make eval-rubric SKILL=skills/otel-verify CASE=python/flask-basic \
  PROMPT=logging-trial-1 EVAL_CONFIG=codex-evals.logging.toml
```

That command checks whether verification reports the missing audit/selection
honestly. Repeating it across languages or trials does not add positive runtime
coverage. Avoid unfiltered logging selections: they also collect the repeated
trials and standalone cases without the paired prerequisites.

Checker filenames alone do
not establish independent proof. The paired runner passes its current receipt
validation and exact checker-returned capture paths to judges, with hashes.

A failed stage stops the workflow. `--collect-semantic-failures` permits later
diagnostic stages after a valid failing semantic grade or receipt-gate failure
when execution, guards, bindings, prerequisites and required runtime checks remain
valid. It retains the failure and unsuccessful workflow status. Broken,
incomplete or all-inapplicable grading always stops later actors, as do execution
or required runtime failures.

## A/B Sides

| Side | Skill visibility |
|---|---|
| `with_skill` | Copied fixture plus temporary `.agents/skills` entries |
| `with_baseline` | Same copied fixture with no repo skills visible |

Baseline checks stay intentionally simple: final output, `skills-not-loaded`,
and baseline contamination checks.
Detailed sanity artifact checks default to the `with_skill` side, which
also gets a `skills-loaded` guard.

Use command-backed checks when an ecosystem tool can prove behavior more
reliably than text search. Examples in this repo use `go list -mod=readonly -m
all`, `npm pkg get`, `node -e`, and Python `tomllib` against the generated
service workspace.

Runtime checks are top-level `checks[]` entries in `eval/runtime/*.json`.
`eval-runtime` enables them automatically. The eval JSON points at a Compose
file and declares telemetry expectations. The Compose file owns service
topology, Splunk Observability Studio startup, app startup, and a profiled `traffic` service that
generates requests with tools such as `siege`. The harness runs Compose,
discovers Splunk Observability Studio host port with `docker compose port observer 17900`,
invokes `traffic`, queries that isolated Splunk Observability Studio instance, then tears the stack
down. Compose can use `${CODEX_EVAL_SERVICE_DIR}` when it must build the
instrumented temp service workspace rather than the source fixture. Shared
runtime image definitions live in `evals/runtime/`; service-specific runtime
files stay beside each eval under `eval/runtime/`.

For JSON-list endpoints such as `/api/query/logs`, use `record_checks` instead
of response-wide substrings when fields must belong to the same record. A
record check can select records with `match` or `match_contains`, assert
`field_equals`, `field_contains`, and `non_empty` paths, require an
`exact_count`, and reject duplicates with `unique_by`. Dotted paths address
nested fields such as `resource.serviceName`. Set `correlates_with_trace` when
a log must carry nonzero 32/16-hex trace/span IDs that identify the same span in
Splunk Observability Studio trace-detail endpoint. Use a nonempty `service_logs` substring or
occurrence check when the runtime must also prove that the original
stdout/stderr sink is preserved; failure to retrieve Compose logs fails the
check. Per-check `environment` values can drive isolated scenarios such as
`OTEL_LOGS_EXPORTER=none`; harness-owned service paths and Compose project names
remain protected. `stop_services_before_validation` can stop only the app after
traffic while leaving Splunk Observability Studio available, so endpoint assertions include
shutdown-flushed telemetry and preserved container logs.
The Python, Node.js, and Go fixtures emit `runtime shutdown completed` once at
WARN after their graceful server stop. Default checks require that record in
both Splunk Observability Studio and the original service sink; `OTEL_LOGS_EXPORTER=none` checks
require it only in the preserved sink and require zero service records in
Splunk Observability Studio.

The standard Python, Node.js, and Go runtime topologies use an isolated local
Splunk Observability Studio. Shared OTLP receiver integration tests ingest all
three signals and verify remote metrics and traces. Logs remain locally
queryable while independent HEC forwarding is enabled, paused, or failing.
This supplies live receiver-side proof of local and remote delivery without
duplicating a fake cloud service in every language topology.

## Isolated Codex Home for Live Evals

Live evals use a dedicated Codex home at
`.workspace/codex-evals/codex-home`, rather than your normal personal Codex
home. This keeps personal skills, plugins, and configuration from affecting
eval results. The fixture still injects the skill being evaluated through its
workspace-local `.agents/skills` directory.

Authenticate the dedicated home once before your first local live eval:

```bash
make eval-codex-login
```

When prompted, sign in with the same account/email you normally use for Codex.
The login applies only to this ignored, eval-specific home; it does not change
or sign out your normal Codex app, IDE, or CLI sessions. You only need to log
in again if you use a different machine or change `EVAL_CODEX_HOME`. Live eval
targets check this authentication before starting and tell you to run
`make eval-codex-login` if it is missing.

For a direct `uv run pytest` live invocation rather than a Make target, export
the same isolated home first and verify its authentication:

```bash
export CODEX_EVAL_HOME="$PWD/.workspace/codex-evals/codex-home"
make eval-codex-auth
cd evals && uv run pytest go/kvstore/eval/qual --skill ../skills/otel-instrument --codex-eval-kind rubric
```

This direct example uses the default Codex backend. A config using Cursor or
Claude does not use `CODEX_EVAL_HOME`, and `make eval-codex-auth` skips the
Codex login check for those backends.

## Commands

The default `dev` dependency group supplies the model-directed fixture's Flask,
OpenAI client and OTel instrumentors for deterministic regression tests.
`test_agent_review_regressions.py` executes its real startup, stdlib-to-OTLP
logging, header isolation and conversation rollback checks using loopback
receivers and stub model responses.

| Target | Purpose |
|---|---|
| `make test-eval-harness` | Validate every eval JSON and fixture |
| `make eval-report-freshness` | Verify tracked report source manifests still match canonical skill and eval inputs |
| `make skill-eval-list SKILL=skills/otel-audit` | List collected eval items for a skill path |
| `make eval-validation SKILL=skills/otel-audit` | Validate eval JSONs without running Codex |
| `make eval-validation-test SKILL=skills/otel-audit` | Validate evals and write raw JSON only |
| `make eval-validation-report SKILL=skills/otel-audit` | Render the latest validation Markdown and benchmark |
| `make eval-sanity SKILL=skills/otel-audit` | Run quick loaded-skill sanity checks |
| `make eval-sanity-test SKILL=skills/otel-audit` | Run sanity checks and write raw JSON only |
| `make eval-sanity-report SKILL=skills/otel-audit` | Render the latest sanity Markdown and benchmark |
| `make eval-sanity-ab SKILL=skills/otel-audit` | Run sanity checks with baseline |
| `make eval-rubric SKILL=skills/otel-instrument CASE=go/kvstore` | Run rubric judge checks |
| `make eval-rubric-test SKILL=skills/otel-instrument CASE=go/kvstore` | Run rubric checks and write raw JSON only |
| `make eval-rubric-report SKILL=skills/otel-instrument` | Render the latest rubric Markdown and benchmark |
| `make eval-rubric-ab SKILL=skills/otel-instrument CASE=go/kvstore` | Run rubric judge checks with baseline |
| `make eval-runtime SKILL=skills/otel-instrument` | Run Docker/Splunk Observability Studio runtime checks |
| `make eval-runtime-test SKILL=skills/otel-instrument` | Run runtime checks and write raw JSON only |
| `make eval-runtime-report SKILL=skills/otel-instrument` | Render the latest runtime Markdown and benchmark |
| `make eval-runtime-ab SKILL=skills/otel-instrument` | Run Docker/Splunk Observability Studio runtime checks with baseline |
| `make eval-all SKILL=skills/otel-audit` | Run validation, sanity, rubric, and runtime |
| `make eval-all-ab SKILL=skills/otel-audit` | Run validation plus A/B sanity, rubric, and runtime |
| `make eval-with-skill SKILL=skills/otel-instrument CASE=go/kvstore` | Run only the loaded-skill side |
| `make eval-with-baseline SKILL=skills/otel-instrument CASE=go/kvstore` | Run only the no-skill baseline side |
| `make eval-ab SKILL=skills/otel-audit CASE=go/chi-basic PROMPT=direct` | Run both sides in one A/B comparison |
| `make skill-eval` / `make skill-eval-ab` | Compatibility aliases for `eval-with-skill` / `eval-ab` |

Parallelize pytest items with `EVAL_WORKERS`:

```bash
make eval-all SKILL=skills/otel-audit EVAL_WORKERS=4
make eval-all-ab SKILL=skills/otel-audit EVAL_WORKERS=4
make eval-sanity SKILL=skills/otel-instrument WITH=ab
make eval-runtime SKILL=skills/otel-instrument CASE=python/fastapi-celery
make eval-rubric SKILL=skills/otel-audit EVAL_PATTERN='go/*/eval/qual'
```

Each worker writes per-item result JSON under `.workspace/codex-evals/_worker-results/`;
the controller merges those into raw run JSON. Report targets then render
Markdown and benchmark files from the merged JSON.

Progress logging is enabled by default for Make targets and prints item start
and completion lines:

```text
[codex-eval] START rubric:ab go/chi-basic/eval/qual/audit.json::otel-audit::go/chi-basic::direct
[codex-eval] PASSED rubric:ab go/chi-basic/eval/qual/audit.json::otel-audit::go/chi-basic::direct (142.3s)
```

Disable it with `EVAL_PROGRESS=0`.

## Config

| File | Purpose |
|---|---|
| `evals/codex-evals.validation.toml` | Validation-only config |
| `evals/codex-evals.toml` | Default live config and model settings |
| `evals/codex-evals.baseline.toml` | Compatibility with-baseline config |
| `evals/codex-evals.ab.toml` | Compatibility A/B config |

Set the judge model with:

```toml
[models]
agent = "gpt-6.1-sol"
judge = "gpt-6.1-sol"

[runtime]
enabled = false
```

## Reports

Run artifacts are written under `.workspace/codex-evals/<skill>/<run-id>/`.
Pytest writes raw JSON; report targets parse that JSON and create Markdown plus
role-specific benchmarks.

```text
.workspace/codex-evals/<skill>/<run-id>/
  run.json
  runs/
    validation.json
    sanity-with_skill.json
    sanity-ab.json
    rubric-with_skill.json
    runtime-with_skill.json
  results/<language>/<service>/<eval>/
    eval.json
    with_skill.json
    with_baseline.json
  <kind>/
    report.md
    benchmark.json
```

Latest summaries are copied by eval kind:

```text
eval-reports/<skill>/validation/report.md
eval-reports/<skill>/validation/benchmark.json
eval-reports/<skill>/sanity/report.md
eval-reports/<skill>/sanity/benchmark.json
eval-reports/<skill>/rubric/report.md
eval-reports/<skill>/rubric/benchmark.json
eval-reports/<skill>/runtime/report.md
eval-reports/<skill>/runtime/benchmark.json
```

Each `benchmark.json` is kind-specific. Sanity contains sanity checks only,
rubric contains judge/rubric fields only, and runtime contains runtime check
fields only. Baseline columns are `-` when the run mode did not execute a
baseline side.

New reports also record a SHA-256 source manifest for the canonical skill tree,
the shared skill references exposed to with-skill runs, each collected eval
definition, its staged non-generated fixture and prompt-selected eval inputs,
runtime support assets when applicable, and eval configuration. Filtered runs
exclude uncollected definitions and unused prompt inputs; full validation still
detects newly added matching definitions.

Shared evaluator behavior is tracked separately by the integer in
`evals/evaluator-semantics.toml`. Bump it only when a harness, dependency, or
shared eval-environment change can alter a published live-eval result or how it
is interpreted (for example, a grader or agent-execution behavior change). Do
not bump it for comments, tests, docs, or report-only formatting. `make eval-report-freshness` recomputes manifests
without running a model and fails when a tracked input or the evaluator
semantics version no longer matches; after a semantics bump, rerun the affected
live evals and render their reports.

This repository opts into that explicit policy with
`evals/evaluator-semantics.toml`. The reusable harness remains compatible with
repositories that do not have the file: they use the baseline semantics version
`1`, and existing v1/v2 manifests remain verifiable. For a repository adopting
the policy, add the file at `version = 1`, then rerun only reports being
migrated to v3. To roll back a migration before publishing, remove the file and
keep verifying the existing v1/v2 manifests; malformed configured files always
fail verification.

## Fixture Apps

| App | Stack | Run |
|---|---|---|
| `evals/python/flask-basic/` | Flask | `make dev` |
| `evals/python/fastapi-celery/` | FastAPI + Celery | `make dev` |
| `evals/node/express-basic/` | Express | `npm run dev` |
| `evals/go/chi-basic/` | Chi | `go run .` |
| `evals/go/chi-partial/` | Chi with partial OTel | `go run .` |
| `evals/go/kvstore/` | Chi + package tests | `make test` |
| `evals/java/springboot-basic/` | Spring Boot | `mvn spring-boot:run` |
| `evals/java/kafka-producer-consumer/` | Plain Kafka producer + consumer | `mvn test` |
| `evals/java/kafka-batch-consumer/` | Plain Kafka batch consumer | `mvn test` |
| `evals/java/kafka-listener-container/` | Kafka listener container | `mvn test` |
| `evals/java/kafka-streams/` | Kafka Streams with Guice wiring | `mvn test` |

The Java Kafka fixtures use broker-free unit or topology tests as eval commands.
Running the services with `mvn exec:java` or `mvn spring-boot:run` requires a
Kafka broker and is documented in each fixture README. See those fixture READMEs
for eval intent, required environment variables, and the Java-agent versus
manual-SDK boundary.

The Spring Boot fixture currently has no live Java runtime eval because the
repository does not provide a checked-in OpenTelemetry Java agent, a pinned
agent image, or an established Java Compose launch contract. An evaluator that
downloads and injects its own agent could pass independently of the files
produced by the instrumentation task. Until pinned infrastructure is available,
the fixture supplies a request-context log and grades Java's record fields,
single bridge, preserved appenders, opt-out, cloud configuration, and
agent-owned shutdown path as independent semantic rubric requirements; the
shared Splunk Observability Studio integration test supplies the live receiver-side cloud-boundary
proof.

Kafka coverage is organized by processing pattern rather than by every
framework combination: direct producer/consumer, batch consumer, listener
container, and Kafka Streams.
