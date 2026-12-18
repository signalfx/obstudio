# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261217T230205849671Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.logging.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 653.6K | 4.3m | - | - | - |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | 1 | 100% (6/6), avg score 100 | 880.2K | 8.1m | - | - | - |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | 1 | 100% (3/3), avg score 100 | 3.5M | 8.6m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 642822 | 559360 | 0 | 10759 | 847 | unknown | 653581 |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 860979 | 784768 | 0 | 19257 | 2553 | unknown | 880236 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 3455049 | 3315584 | 0 | 21517 | 3252 | unknown | 3476566 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 291179 | 228736 | 0 | 2677 | 222 | unknown | 293856 |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 666904 | 580736 | 0 | 2868 | 472 | unknown | 669772 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 207047 | 159616 | 0 | 1751 | 231 | unknown | 208798 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
