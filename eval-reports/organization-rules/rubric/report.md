# organization-rules Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | organization-rules |
| Run ID | 20261206T015701451111Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | 1 | 67% (4/6), avg score 78 | 528.8K | 4.2m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 517100 | 477056 | 0 | 11699 | 2673 | unknown | 528799 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 226150 | 178816 | 0 | 2845 | 583 | unknown | 228995 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | prepare-structured-documents-with-resolved-references | rubric:rubric-2 FAIL | policy/stdout.json contains empty YAML, agent_failed:permission during document_intent, and 34 not_processed outcomes. Duration source unit u-19487e0ec5eb exactly matches bytes [63,205). |
| with_skill | go/chi-basic | with_skill | prepare-structured-documents-with-resolved-references | rubric:rubric-3 FAIL | policy/stdout.json unit u-a41ae88402b5 preserves the complete ownership passage at [228,479). review.md explicitly distinguishes its complete ownership interpretation from native guidance. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
