# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261218T173304883910Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci | go/chi-basic | 1 | 100% (4/4), avg score 100 | 440.5K | 1.8m | - | - | - |
| with_skill | go/chi-basic/qual/otel-audit-remote-rules-unavailable | go/chi-basic | 1 | 100% (3/3), avg score 100 | 931.3K | 2.5m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 436445 | 364416 | 0 | 4044 | 857 | unknown | 440489 |
| with_skill | go/chi-basic/qual/otel-audit-remote-rules-unavailable | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 926519 | 858752 | 0 | 4745 | 1086 | unknown | 931264 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 158599 | 113152 | 0 | 1217 | 112 | unknown | 159816 |
| with_skill | go/chi-basic/qual/otel-audit-remote-rules-unavailable | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 206738 | 137600 | 0 | 1922 | 179 | unknown | 208660 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
