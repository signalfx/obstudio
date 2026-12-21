# otel-instrument Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | otel-instrument |
| Run ID | 20261218T184321911908Z |
| Workers | 1 |
| Config | evals/codex-evals.validation.toml |

## Eval Summary

| Eval | Service | Prompts | Eval File | Sanity Checks | Rubric Checks | Runtime Checks |
|---|---|---:|---|---:|---:|---:|
| go/chi-basic/qual/benchmark-instrument | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/benchmark-instrument.json | 0 | 3 | 0 |
| go/chi-basic/qual/instrument | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/instrument.json | 0 | 9 | 0 |
| go/chi-basic/qual/instrument-decision-gated | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/instrument-decision-gated.json | 0 | 4 | 0 |
| go/chi-basic/qual/logging-instrument-contract | go/chi-basic | 3 | evals/go/chi-basic/eval/qual/logging-instrument-contract.json | 0 | 63 | 0 |
| go/chi-basic/qual/otel-instrument-audit-snapshot | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-instrument-audit-snapshot.json | 0 | 5 | 0 |
| go/chi-basic/qual/otel-instrument-organization-report-rendering | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-instrument-organization-report-rendering.json | 0 | 14 | 0 |
| go/chi-basic/qual/otel-instrument-organization-selection-preservation | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-instrument-organization-selection-preservation.json | 0 | 5 | 0 |
| go/chi-basic/qual/otel-instrument-report-fields | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-instrument-report-fields.json | 0 | 7 | 0 |
| go/chi-basic/qual/otel-instrument-selection-adoption-directory-binding | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-instrument-selection-adoption-directory-binding.json | 0 | 3 | 0 |
| go/chi-basic/qual/otel-instrument-source-assessment | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-instrument-source-assessment.json | 0 | 11 | 0 |
| go/chi-basic/qual/otel-instrument-source-gaps | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/otel-instrument-source-gaps.json | 0 | 12 | 0 |
| go/chi-basic/qual/otel-instrument-written-review | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-instrument-written-review.json | 0 | 4 | 0 |
| go/chi-basic/runtime/instrument | go/chi-basic | 1 | evals/go/chi-basic/eval/runtime/instrument.json | 0 | 0 | 1 |
