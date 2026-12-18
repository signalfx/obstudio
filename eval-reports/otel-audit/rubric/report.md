# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261218T183101363817Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-selection-adoption-directory-binding | go/chi-basic | 1 | 67% (2/3), avg score 88 | 1.1M | 3.4m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1138620 | 976000 | 0 | 7529 | 1361 | unknown | 1146149 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 250666 | 201344 | 0 | 1956 | 314 | unknown | 252622 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | selection-adoption-directory-binding | rubric:rubric-1 FAIL | trace.jsonl item_19: replacement regression and organization-value adoption control both report ok; Ran 2 tests, OK, exit 0. Item_20: source-checkout precondition exits 2. selection-adoption.json separately records both outcomes. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
