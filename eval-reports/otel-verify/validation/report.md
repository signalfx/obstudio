# otel-verify Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | otel-verify |
| Run ID | 20261218T183720642706Z |
| Workers | 1 |
| Config | evals/codex-evals.validation.toml |

## Eval Summary

| Eval | Service | Prompts | Eval File | Sanity Checks | Rubric Checks | Runtime Checks |
|---|---|---:|---|---:|---:|---:|
| go/chi-basic/qual/logging-verify-contract | go/chi-basic | 3 | evals/go/chi-basic/eval/qual/logging-verify-contract.json | 0 | 63 | 0 |
| go/chi-basic/qual/otel-verify-ci | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-ci.json | 0 | 4 | 0 |
| go/chi-basic/qual/otel-verify-organization-report-rendering | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-organization-report-rendering.json | 0 | 11 | 0 |
| go/chi-basic/qual/otel-verify-organization-selection-preservation | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-organization-selection-preservation.json | 0 | 5 | 0 |
| go/chi-basic/qual/otel-verify-report-fields | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-report-fields.json | 0 | 7 | 0 |
| go/chi-basic/qual/otel-verify-selection-adoption-directory-binding | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-selection-adoption-directory-binding.json | 0 | 3 | 0 |
| go/chi-basic/qual/otel-verify-source-assessment | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-source-assessment.json | 0 | 11 | 0 |
| go/chi-basic/qual/otel-verify-source-gaps | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/otel-verify-source-gaps.json | 0 | 12 | 0 |
| go/chi-basic/qual/otel-verify-written-review | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-written-review.json | 0 | 4 | 0 |
| go/chi-basic/qual/verify | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/verify.json | 0 | 6 | 0 |
