# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261203T042658487251Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.logging.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 636.6K | 4.4m | - | - | - |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | 1 | 100% (3/3), avg score 100 | 4.8M | 12.7m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 627517 | 559488 | 0 | 9066 | 911 | unknown | 636583 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 4773779 | 4629376 | 0 | 28412 | 5790 | unknown | 4802191 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 492096 | 426752 | 0 | 2859 | 459 | unknown | 494955 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 209023 | 161792 | 0 | 1805 | 147 | unknown | 210828 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
