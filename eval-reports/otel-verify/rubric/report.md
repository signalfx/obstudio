# otel-verify Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-verify |
| Run ID | 20261204T093812840650Z |
| Agent model | gpt-6.2-sol |
| Judge model | gpt-6.2-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-source-gaps | go/chi-basic | 1 | 50% (4/8), avg score 82 | 2.6M | 4.6m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 2568058 | 2482304 | 0 | 11038 | 1002 | unknown | 2579096 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-verify-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 214225 | 164224 | 0 | 2377 | 303 | unknown | 216602 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-2 FAIL | check-render.cjs, renderCards.log, and audit-assertions.log. The native coverage artifacts contain missing and not_assessed results only. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-3 FAIL | check-render.cjs stubs addEventListener. The two selection JSON files and validate-flow logs confirm the scope boundaries. finding-labels.json maps ORG-37b7e488a944df99 to org-1. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-4 FAIL | README.md, otel-audit.raw.json, and native-audit.stdout.json. The two negative controls mutate the inventory hash and the source quotes. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-6 FAIL | The main normalized audit and both rendered selection states retain OTEL-001. The two negative-control audits contain only the ordinary finding. Trace item 31 records helper validation and rendering. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
