# otel-instrument Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-instrument |
| Run ID | 20261208T055329104328Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.logging.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | 1 | 100% (9/9), avg score 100 | 4.2M | 12.6m | - | - | - |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 1.4M | 4.1m | - | - | - |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | 1 | 100% (8/8), avg score 100 | 3.3M | 14.2m | - | - | - |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | 1 | 100% (8/8), avg score 100 | 7.4M | 22.5m | - | - | - |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | 1 | 100% (8/8), avg score 100 | 4.1M | 14.6m | - | - | - |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | 1 | 100% (7/7), avg score 100 | 5.6M | 17.5m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 4158220 | 4041600 | 0 | 38000 | 9311 | unknown | 4196220 |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 1374390 | 1237632 | 0 | 7656 | 1045 | unknown | 1382046 |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 3241778 | 3117056 | 0 | 41043 | 11025 | unknown | 3282821 |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 7369484 | 7219968 | 0 | 60893 | 19207 | unknown | 7430377 |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 4023192 | 3880704 | 0 | 43788 | 12616 | unknown | 4066980 |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 5520955 | 5384704 | 0 | 47245 | 12533 | unknown | 5568200 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 635447 | 557568 | 0 | 3035 | 279 | unknown | 638482 |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 1385013 | 1284480 | 0 | 3742 | 718 | unknown | 1388755 |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 280039 | 219136 | 0 | 2607 | 314 | unknown | 282646 |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 1137909 | 1033344 | 0 | 6386 | 2103 | unknown | 1144295 |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 997235 | 884992 | 0 | 3770 | 711 | unknown | 1001005 |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 1321689 | 1209984 | 0 | 5080 | 1365 | unknown | 1326769 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
