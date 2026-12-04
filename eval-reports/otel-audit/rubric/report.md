# otel-audit Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-audit |
| Run ID | 20261204T094035068887Z |
| Agent model | gpt-6.2-sol |
| Judge model | gpt-6.2-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-source-gaps | go/chi-basic | 1 | 50% (4/8), avg score 80 | 2.8M | 6.2m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 2769383 | 2657920 | 0 | 12057 | 984 | unknown | 2781440 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-audit-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 239800 | 197248 | 0 | 2716 | 257 | unknown | 242516 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-2 FAIL | incomplete-evidence/check-render.cjs, evidence/rendered-cards-default.html, and evidence/native-audit-{stale-inventory,invalid-citation}.stdout.json. The native coverage outcomes exercise missing and not_assessed. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-3 FAIL | incomplete-evidence/check-render.cjs stubs document.addEventListener without invoking callbacks. See also otel-selection-organization.json, otel-selection-ordinary-only.json, and evidence/helper-flow-*.txt. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-4 FAIL | incomplete-evidence/README.md, evidence/compiler-and-render-checks.json, the two native rejection receipts, and last_message.md. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-6 FAIL | incomplete-evidence/otel-audit.json, stale-inventory/otel-audit.json, invalid-citation/otel-audit.json, and trace.jsonl items 33 and 35–37. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
