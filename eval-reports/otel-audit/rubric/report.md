# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261203T051510901096Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.toml |

Execution note: The two retained rubric results come from a four-task audit/sanity run; the retrieval result comes from a separate one-task run. Original actor and judge artifact paths are preserved.

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 658.2K | 4.5m | - | - | - |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | 1 | 100% (6/6), avg score 100 | 839.2K | 9.7m | - | - | - |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | 1 | 100% (3/3), avg score 100 | 3.3M | 9.3m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 646896 | 577280 | 0 | 11343 | 1348 | unknown | 658239 |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 807648 | 731648 | 0 | 31543 | 3022 | unknown | 839191 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 3250334 | 3100672 | 0 | 25588 | 5220 | unknown | 3275922 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 348773 | 308352 | 0 | 3042 | 467 | unknown | 351815 |
| with_skill | python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 598048 | 516352 | 0 | 3145 | 583 | unknown | 601193 |
| with_skill | python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 205852 | 158208 | 0 | 1730 | 105 | unknown | 207582 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
