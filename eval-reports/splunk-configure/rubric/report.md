# splunk-configure Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | splunk-configure |
| Run ID | 20261218T183713303196Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/splunk-configure-selection-adoption-directory-binding | go/chi-basic | 1 | 100% (3/3), avg score 96 | 1.2M | 3.0m | - | - | - |
| with_skill | go/chi-basic/qual/splunk-configure-standalone-configure-rules-preflight | go/chi-basic | 1 | 100% (4/4), avg score 100 | 515.4K | 3.3m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/splunk-configure-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1150610 | 1072000 | 0 | 6336 | 1652 | unknown | 1156946 |
| with_skill | go/chi-basic/qual/splunk-configure-standalone-configure-rules-preflight | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 506363 | 455296 | 0 | 9029 | 860 | unknown | 515392 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/splunk-configure-selection-adoption-directory-binding | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 257924 | 194048 | 0 | 1698 | 314 | unknown | 259622 |
| with_skill | go/chi-basic/qual/splunk-configure-standalone-configure-rules-preflight | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 173459 | 130048 | 0 | 1381 | 58 | unknown | 174840 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
