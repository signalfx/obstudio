# otel-verify Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-verify |
| Run ID | 20261218T183943606258Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-ci | go/chi-basic | 1 | 100% (4/4), avg score 100 | 1.1M | 3.0m | - | - | - |
| with_skill | go/chi-basic/qual/otel-verify-selection-adoption-directory-binding | go/chi-basic | 1 | 67% (2/3), avg score 90 | 1.6M | 3.8m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-ci | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1125186 | 1025536 | 0 | 6668 | 1193 | unknown | 1131854 |
| with_skill | go/chi-basic/qual/otel-verify-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1620330 | 1524352 | 0 | 9396 | 2539 | unknown | 1629726 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-ci | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 151320 | 121984 | 0 | 1346 | 132 | unknown | 152666 |
| with_skill | go/chi-basic/qual/otel-verify-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 240127 | 192512 | 0 | 1461 | 242 | unknown | 241588 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | selection-adoption-directory-binding | rubric:rubric-1 FAIL | trace.jsonl items item_25 and item_26 each show one test passing with exit 0. selection-adoption.json records both receipts and designated_source_run=false. Environment probes returned no value for OBSTUDIO_EVAL_REPO_ROOT. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
