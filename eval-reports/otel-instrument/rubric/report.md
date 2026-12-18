# otel-instrument Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-instrument |
| Run ID | 20261218T185331273734Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.logging.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | 1 | 100% (9/9), avg score 100 | 3.1M | 10.6m | - | - | - |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 1.0M | 4.4m | - | - | - |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | 1 | 100% (8/8), avg score 100 | 3.9M | 13.7m | - | - | - |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | 1 | 100% (8/8), avg score 100 | 8.1M | 20.6m | - | - | - |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | 1 | 100% (8/8), avg score 100 | 7.6M | 19.7m | - | - | - |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | 1 | 100% (7/7), avg score 100 | 6.3M | 20.0m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 3063430 | 2949248 | 0 | 29702 | 5667 | unknown | 3093132 |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 1024482 | 914688 | 0 | 5140 | 369 | unknown | 1029622 |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 3884519 | 3774208 | 0 | 34308 | 6890 | unknown | 3918827 |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 8067383 | 7932672 | 0 | 47201 | 11193 | unknown | 8114584 |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 7506434 | 7258496 | 0 | 52301 | 15531 | unknown | 7558735 |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 6247117 | 6093824 | 0 | 48987 | 16968 | unknown | 6296104 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 754581 | 655104 | 0 | 3386 | 388 | unknown | 757967 |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 909024 | 813184 | 0 | 3046 | 289 | unknown | 912070 |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 263314 | 217088 | 0 | 3028 | 431 | unknown | 266342 |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 799401 | 708736 | 0 | 5506 | 1066 | unknown | 804907 |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 917960 | 811904 | 0 | 4136 | 946 | unknown | 922096 |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 951254 | 840832 | 0 | 3823 | 1068 | unknown | 955077 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
