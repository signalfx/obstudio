# otel-verify Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-verify |
| Run ID | 20261218T183101363787Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-selection-adoption-directory-binding | go/chi-basic | 1 | 67% (2/3), avg score 90 | 1.1M | 3.9m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1138450 | 952064 | 0 | 8794 | 2435 | unknown | 1147244 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 242970 | 195712 | 0 | 2186 | 403 | unknown | 245156 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | selection-adoption-directory-binding | rubric:rubric-1 FAIL | trace.jsonl entries 51–52 show the directory-replacement regression and organization-preserving adoption control each exiting 0 with OK. selection-adoption.json records their commands, working directory, outputs, and source limitation. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
