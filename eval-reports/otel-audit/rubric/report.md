# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261206T081449776794Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci-assessments | go/chi-basic | 1 | 100% (5/5), avg score 100 | 482.7K | 3.1m | - | - | - |
| with_skill | go/chi-basic/qual/otel-audit-setup-resume | go/chi-basic | 1 | 100% (5/5), avg score 100 | 771.6K | 2.7m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci-assessments | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 474647 | 424448 | 0 | 8080 | 1715 | unknown | 482727 |
| with_skill | go/chi-basic/qual/otel-audit-setup-resume | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 765843 | 713600 | 0 | 5781 | 783 | unknown | 771624 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-ci-assessments | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 202494 | 171648 | 0 | 2390 | 128 | unknown | 204884 |
| with_skill | go/chi-basic/qual/otel-audit-setup-resume | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 256917 | 223872 | 0 | 2245 | 143 | unknown | 259162 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
