# organization-rules Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | organization-rules |
| Run ID | 20261206T025224863090Z |
| Workers | 1 |
| Config | evals/codex-evals.validation.toml |

## Eval Summary

| Eval | Service | Prompts | Eval File | Sanity Checks | Rubric Checks | Runtime Checks |
|---|---|---:|---|---:|---:|---:|
| go/chi-basic/qual/organization-rules-accuracy | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/organization-rules-accuracy.json | 0 | 5 | 0 |
| go/chi-basic/qual/organization-rules-ci-assessments | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/organization-rules-ci-assessments.json | 0 | 4 | 0 |
| go/chi-basic/qual/organization-rules-document-preparation | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/organization-rules-document-preparation.json | 0 | 6 | 0 |
| go/chi-basic/qual/organization-rules-source-gaps | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/organization-rules-source-gaps.json | 0 | 13 | 0 |
