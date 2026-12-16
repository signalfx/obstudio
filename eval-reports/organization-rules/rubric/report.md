# organization-rules Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | organization-rules |
| Run ID | 20261216T063156613323Z |
| Agent model | gpt-6.1-sol |
| Judge model | gpt-6.1-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | 1 | 71% (5/7), avg score 72 | 809.3K | 5.7m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 797826 | 730368 | 0 | 11431 | 2621 | unknown | 809257 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 291821 | 237952 | 0 | 3526 | 922 | unknown | 295347 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | prepare-structured-documents-with-resolved-references | rubric:rubric-2 FAIL | policy.native.json attributes the requirement to u-19487e0ec5eb at offsets [65,207), but returns empty YAML and not_processed. Its only attempt failed with agent_failed:permission during document_intent. |
| with_skill | go/chi-basic | with_skill | prepare-structured-documents-with-resolved-references | rubric:rubric-3 FAIL | policy.native.json preserves the ownership material together in u-cb54ba127736 at [232,555), but its outcome is not_processed and YAML is empty. review.md correctly rejects an unconditional all_applications assertion. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
