# splunk-dashboard-publish Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | splunk-dashboard-publish |
| Run ID | 20261209T022047473459Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.publisher-options.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | dashboards/checkout-sync/qual/chart-option-matching | dashboards/checkout-sync | 1 | 6/6 criteria passed; strict: 0 fail, 0 not proven, 0 N/A, 0 ungraded; 0/1 strict runs incomplete, 0 all-N/A, avg score 100 | 198.2K | 1.8m | - | - | - |
| with_skill | dashboards/checkout-sync/qual/dashboard-publish | dashboards/checkout-sync | 1 | 8/8 criteria passed; strict: 0 fail, 0 not proven, 0 N/A, 0 ungraded; 0/1 strict runs incomplete, 0 all-N/A, avg score 100 | 169.5K | 2.3m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | dashboards/checkout-sync/qual/chart-option-matching | dashboards/checkout-sync | with_skill | codex | cumulative | measured | 1/1 recognized | 194541 | 162944 | 0 | 3649 | 403 | unknown | 198190 |
| with_skill | dashboards/checkout-sync/qual/dashboard-publish | dashboards/checkout-sync | with_skill | codex | cumulative | measured | 1/1 recognized | 164306 | 131200 | 0 | 5150 | 1043 | unknown | 169456 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | dashboards/checkout-sync/qual/chart-option-matching | dashboards/checkout-sync | with_skill | codex | cumulative | measured | 1/1 recognized | 114896 | 85376 | 0 | 1450 | 53 | unknown | 116346 |
| with_skill | dashboards/checkout-sync/qual/dashboard-publish | dashboards/checkout-sync | with_skill | codex | cumulative | measured | 1/1 recognized | 132312 | 84352 | 0 | 2097 | 185 | unknown | 134409 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
