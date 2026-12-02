# otel-instrument Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-instrument |
| Run ID | 20261203T024228642535Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 5 + 1 in separate rubric cohorts |
| Config | evals/codex-evals.toml |

Execution note: Actor/grader results using inputs that match this report’s source manifest: five cases from 20261203T015224506542Z (1200-second actor budget, 5-worker pool); model-directed case from 20261203T015224506539Z (1800-second actor budget, 1-worker pool). All measured checks pass.

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | 1 | 100% (9/9), avg score 100 | 3.4M | 9.8m | - | - | - |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | 1 | 100% (7/7), avg score 100 | 1.4M | 4.4m | - | - | - |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | 1 | 100% (8/8), avg score 100 | 3.9M | 14.0m | - | - | - |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | 1 | 100% (8/8), avg score 98 | 5.7M | 15.5m | - | - | - |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | 1 | 100% (8/8), avg score 97 | 3.9M | 13.6m | - | - | - |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | 1 | 100% (7/7), avg score 100 | 5.8M | 18.6m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 3399027 | 3284736 | 0 | 27018 | 5625 | unknown | 3426045 |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 1422216 | 1312896 | 0 | 8863 | 1430 | unknown | 1431079 |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 3810316 | 3690240 | 0 | 40409 | 11857 | unknown | 3850725 |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 5666943 | 5538944 | 0 | 41117 | 12815 | unknown | 5708060 |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 3875819 | 3747072 | 0 | 40663 | 8670 | unknown | 3916482 |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 5790425 | 5641344 | 0 | 50673 | 16826 | unknown | 5841098 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/instrument | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 612806 | 534912 | 0 | 3577 | 635 | unknown | 616383 |
| with_skill | python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 1071137 | 984960 | 0 | 2712 | 242 | unknown | 1073849 |
| with_skill | python/checkout-red-demo/qual/instrument | python/checkout-red-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 263852 | 221440 | 0 | 2360 | 349 | unknown | 266212 |
| with_skill | python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 843890 | 744960 | 0 | 6950 | 1995 | unknown | 850840 |
| with_skill | python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | with_skill | codex | cumulative | measured | 1/1 recognized | 951701 | 850176 | 0 | 4311 | 1193 | unknown | 956012 |
| with_skill | python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | with_skill | codex | cumulative | measured | 1/1 recognized | 837219 | 745216 | 0 | 4813 | 1494 | unknown | 842032 |

## Rubric Failures

No rubric failures.

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
