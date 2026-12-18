# splunk-configure Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | splunk-configure |
| Run ID | 20261218T091445775484Z |
| Workers | 1 |
| Config | evals/codex-evals.validation.toml |

## Eval Summary

| Eval | Service | Prompts | Eval File | Sanity Checks | Rubric Checks | Runtime Checks |
|---|---|---:|---|---:|---:|---:|
| dashboards/checkout-configure/qual/configure | dashboards/checkout-configure | 1 | evals/dashboards/checkout-configure/eval/qual/configure.json | 0 | 11 | 0 |
| dashboards/checkout-configure/qual/organization-source-gaps | dashboards/checkout-configure | 1 | evals/dashboards/checkout-configure/eval/qual/organization-source-gaps.json | 0 | 8 | 0 |
| dashboards/checkout-configure/qual/splunk-configure-report-fields | dashboards/checkout-configure | 1 | evals/dashboards/checkout-configure/eval/qual/splunk-configure-report-fields.json | 0 | 7 | 0 |
| dashboards/checkout-configure/qual/splunk-configure-source-assessment | dashboards/checkout-configure | 1 | evals/dashboards/checkout-configure/eval/qual/splunk-configure-source-assessment.json | 0 | 11 | 0 |
| go/chi-basic/qual/splunk-configure-organization-report-rendering | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/splunk-configure-organization-report-rendering.json | 0 | 11 | 0 |
| go/chi-basic/qual/splunk-configure-organization-selection-preservation | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/splunk-configure-organization-selection-preservation.json | 0 | 5 | 0 |
| go/chi-basic/qual/splunk-configure-written-review | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/splunk-configure-written-review.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/ao-target-handoff-configure | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/ao-target-handoff-configure.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/finding-group-configure | python/ai-assistant-demo | 2 | evals/python/ai-assistant-demo/eval/qual/finding-group-configure.json | 0 | 8 | 0 |
| sanity/skill-smoke/sanity/configure | sanity/skill-smoke | 2 | evals/sanity/skill-smoke/eval/sanity/configure.json | 0 | 0 | 0 |
