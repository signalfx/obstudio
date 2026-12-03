# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261203T064231764836Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 672.3K | 3.4m | - | - | - |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | 1 | 100% (6/6), avg score 100 | 1.3M | 8.4m | - | - | - |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | 1 | 100% (3/3), avg score 100 | 3.4M | 8.7m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 663750 | 590976 | 0 | 8573 | 1061 | unknown | 672323 |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 1312960 | 1241216 | 0 | 22264 | 3309 | unknown | 1335224 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 3365614 | 3235584 | 0 | 25048 | 4759 | unknown | 3390662 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 305266 | 245504 | 0 | 2514 | 247 | unknown | 307780 |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 600753 | 517120 | 0 | 3112 | 426 | unknown | 603865 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 191208 | 143744 | 0 | 1630 | 186 | unknown | 192838 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
