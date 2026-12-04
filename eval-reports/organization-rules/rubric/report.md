# organization-rules Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | organization-rules |
| Run ID | 20261204T110143277481Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-conversion | go/chi-basic | 1 | 100% (6/6), avg score 100 | 174.8K | 2.7m | - | - | - |
| with_skill | go/chi-basic/qual/organization-rules-source-gaps | go/chi-basic | 1 | 100% (8/8), avg score 100 | 1.5M | 6.1m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-conversion | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 167628 | 140544 | 0 | 7172 | 519 | unknown | 174800 |
| with_skill | go/chi-basic/qual/organization-rules-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1447974 | 1385216 | 0 | 12957 | 2149 | unknown | 1460931 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-conversion | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 144827 | 114688 | 0 | 1217 | 140 | unknown | 146044 |
| with_skill | go/chi-basic/qual/organization-rules-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 539168 | 469504 | 0 | 4747 | 1139 | unknown | 543915 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
