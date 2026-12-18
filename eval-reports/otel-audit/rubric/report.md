# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261218T183943606252Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci | go/chi-basic | 1 | 100% (4/4), avg score 100 | 425.2K | 2.3m | - | - | - |
| with_skill | go/chi-basic/qual/otel-audit-remote-rules-unavailable | go/chi-basic | 1 | 100% (3/3), avg score 100 | 829.5K | 2.6m | - | - | - |
| with_skill | go/chi-basic/qual/otel-audit-selection-adoption-directory-binding | go/chi-basic | 1 | 67% (2/3), avg score 88 | 1.3M | 2.9m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 420587 | 328704 | 0 | 4575 | 1461 | unknown | 425162 |
| with_skill | go/chi-basic/qual/otel-audit-remote-rules-unavailable | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 823576 | 728832 | 0 | 5926 | 1022 | unknown | 829502 |
| with_skill | go/chi-basic/qual/otel-audit-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1252231 | 1172608 | 0 | 6101 | 1312 | unknown | 1258332 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 153860 | 119808 | 0 | 1218 | 119 | unknown | 155078 |
| with_skill | go/chi-basic/qual/otel-audit-remote-rules-unavailable | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 185686 | 134144 | 0 | 1413 | 46 | unknown | 187099 |
| with_skill | go/chi-basic/qual/otel-audit-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 234213 | 184832 | 0 | 1850 | 267 | unknown | 236063 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | selection-adoption-directory-binding | rubric:rubric-1 FAIL | trace.jsonl records both named tests passing: Ran 2 tests in 0.119s, OK. .observe/selection-adoption.json records zero skips and separately identifies alternate-checkout AttributeError loader failures, without claiming those tests executed. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
