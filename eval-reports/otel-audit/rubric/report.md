# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261208T044304078032Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.logging.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 659.7K | 3.3m | - | - | - |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | 1 | 100% (3/3), avg score 100 | 2.7M | 6.8m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 651428 | 578176 | 0 | 8223 | 1008 | unknown | 659651 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 2669972 | 2544000 | 0 | 18612 | 3479 | unknown | 2688584 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 334218 | 247168 | 0 | 2852 | 276 | unknown | 337070 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 213427 | 164096 | 0 | 1770 | 207 | unknown | 215197 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
