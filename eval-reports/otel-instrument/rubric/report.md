# otel-instrument Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | otel-instrument |
| Run ID | 20261204T093921882505Z |
| Agent model | gpt-6.2-sol |
| Judge model | gpt-6.2-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-instrument-source-gaps | go/chi-basic | 1 | 38% (3/8), avg score 79 | 2.6M | 5.2m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-instrument-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 2617576 | 2511616 | 0 | 10436 | 754 | unknown | 2628012 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/otel-instrument-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 237552 | 198144 | 0 | 2097 | 141 | unknown | 239649 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-2 FAIL | The three Node report checks passed on recheck. The native coverage states in known-targets, stale-inventory, and invalid-citation are missing or not_assessed. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-3 FAIL | incomplete-evidence/otel-selection-organization.json, otel-selection-ordinary.json, finding-labels.stdout, and exercise_cards.cjs. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-4 FAIL | incomplete-evidence/README.md and assertion-results.json document 12 member checks, two negative controls, and the full-inventory runtime gate. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-5 FAIL | trace.jsonl records the snapshot move. incomplete-evidence/README.md documents the side effect, and the before and after native code hashes match. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-6 FAIL | incomplete-evidence/otel-organization.html is a selection view of the mixed audit. Its Node output still includes the OpenTelemetry gaps section and OTEL-001. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
