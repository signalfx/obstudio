# organization-rules Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | organization-rules |
| Run ID | 20261216T063156014924Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | 1 | 71% (5/7), avg score 80 | 544.6K | 5.2m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 534108 | 490624 | 0 | 10489 | 1847 | unknown | 544597 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 205530 | 156032 | 0 | 2924 | 647 | unknown | 208454 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | prepare-structured-documents-with-resolved-references | rubric:rubric-2 FAIL | policy.convert.stdout.json has empty yaml, agent_failed:permission during document_intent, and all 35 units not_processed. Duration source unit u-19487e0ec5eb correctly preserves the requirement at offsets [63,205). |
| with_skill | go/chi-basic | with_skill | prepare-structured-documents-with-resolved-references | rubric:rubric-3 FAIL | Unit u-a41ae88402b5 at [228,479) contains the production lead-in, organization.owner/nonempty string/traces table, and health-only exception together. review.md accurately describes the required guidance and acknowledges that none was generated. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
