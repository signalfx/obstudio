# otel-audit Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | otel-audit |
| Run ID | 20261218T184002274254Z |
| Workers | 1 |
| Config | evals/codex-evals.validation.toml |

## Eval Summary

| Eval | Service | Prompts | Eval File | Sanity Checks | Rubric Checks | Runtime Checks |
|---|---|---:|---|---:|---:|---:|
| go/chi-basic/qual/audit | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/audit.json | 0 | 11 | 0 |
| go/chi-basic/qual/logging-audit-contract | go/chi-basic | 3 | evals/go/chi-basic/eval/qual/logging-audit-contract.json | 0 | 63 | 0 |
| go/chi-basic/qual/otel-audit-ci | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-ci.json | 0 | 4 | 0 |
| go/chi-basic/qual/otel-audit-organization-report-rendering | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-organization-report-rendering.json | 0 | 11 | 0 |
| go/chi-basic/qual/otel-audit-organization-selection-preservation | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-organization-selection-preservation.json | 0 | 5 | 0 |
| go/chi-basic/qual/otel-audit-remote-rules-unavailable | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-remote-rules-unavailable.json | 0 | 3 | 0 |
| go/chi-basic/qual/otel-audit-report-fields | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-report-fields.json | 0 | 7 | 0 |
| go/chi-basic/qual/otel-audit-selection-adoption-directory-binding | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-selection-adoption-directory-binding.json | 0 | 3 | 0 |
| go/chi-basic/qual/otel-audit-setup-resume | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-setup-resume.json | 0 | 5 | 0 |
| go/chi-basic/qual/otel-audit-source-assessment | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-source-assessment.json | 0 | 11 | 0 |
| go/chi-basic/qual/otel-audit-source-gaps | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/otel-audit-source-gaps.json | 0 | 12 | 0 |
| go/chi-basic/qual/otel-audit-written-review | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-written-review.json | 0 | 4 | 0 |
