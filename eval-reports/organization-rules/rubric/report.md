# organization-rules Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | organization-rules |
| Run ID | 20261206T075417113917Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-accuracy | go/chi-basic | 1 | 100% (5/5), avg score 100 | 274.7K | 2.3m | - | - | - |
| with_skill | go/chi-basic/qual/organization-rules-conversion-meaning | go/chi-basic | 1 | 100% (5/5), avg score 100 | 371.8K | 2.4m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-accuracy | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 268942 | 234368 | 0 | 5785 | 831 | unknown | 274727 |
| with_skill | go/chi-basic/qual/organization-rules-conversion-meaning | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 365941 | 323328 | 0 | 5822 | 889 | unknown | 371763 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-accuracy | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 207178 | 169856 | 0 | 1685 | 58 | unknown | 208863 |
| with_skill | go/chi-basic/qual/organization-rules-conversion-meaning | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 162638 | 134912 | 0 | 1575 | 46 | unknown | 164213 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
