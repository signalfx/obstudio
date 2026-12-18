# otel-verify Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | otel-verify |
| Run ID | 20261218T091445775509Z |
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
| go/chi-basic/qual/otel-verify-source-assessment | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-source-assessment.json | 0 | 11 | 0 |
| go/chi-basic/qual/otel-verify-source-gaps | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/otel-verify-source-gaps.json | 0 | 12 | 0 |
| go/chi-basic/qual/otel-verify-written-review | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-verify-written-review.json | 0 | 4 | 0 |
| go/chi-basic/qual/verify | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/verify.json | 0 | 6 | 0 |
| go/native-genai-demo/qual/verify | go/native-genai-demo | 1 | evals/go/native-genai-demo/eval/qual/verify.json | 0 | 7 | 0 |
| java/springboot-basic/qual/logging-verify-contract | java/springboot-basic | 3 | evals/java/springboot-basic/eval/qual/logging-verify-contract.json | 0 | 63 | 0 |
| node/express-basic/qual/logging-verify-contract | node/express-basic | 3 | evals/node/express-basic/eval/qual/logging-verify-contract.json | 0 | 63 | 0 |
| python/ai-assistant-demo/qual/ao-root-compatibility-verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/ao-root-compatibility-verify.json | 0 | 8 | 0 |
| python/ai-assistant-demo/qual/ao-target-handoff-verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/ao-target-handoff-verify.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/finding-group-verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/finding-group-verify.json | 0 | 7 | 0 |
| python/ai-assistant-demo/qual/gateway-env-verification | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/gateway-env-verification.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/genai-sdk-required-verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/genai-sdk-required-verify.json | 0 | 14 | 0 |
| python/ai-assistant-demo/qual/per-function-decorator-verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/per-function-decorator-verify.json | 0 | 6 | 0 |
| python/ai-assistant-demo/qual/resource-selector-failures | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/resource-selector-failures.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/resource-selector-length-verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/resource-selector-length-verify.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/reuse-env-policy-verification | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/reuse-env-policy-verification.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/tool-message-mapping-verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/tool-message-mapping-verify.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/verify | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/verify.json | 0 | 7 | 0 |
| python/existing-otel-agent-demo/qual/route-recovery-verify | python/existing-otel-agent-demo | 1 | evals/python/existing-otel-agent-demo/eval/qual/route-recovery-verify.json | 0 | 5 | 0 |
| python/existing-otel-agent-demo/qual/verify | python/existing-otel-agent-demo | 1 | evals/python/existing-otel-agent-demo/eval/qual/verify.json | 0 | 7 | 0 |
| python/flask-basic/qual/logging-verify-contract | python/flask-basic | 3 | evals/python/flask-basic/eval/qual/logging-verify-contract.json | 0 | 63 | 0 |
| python/model-directed-agent/qual/connection-modes-verify | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/connection-modes-verify.json | 0 | 6 | 0 |
| python/model-directed-agent/qual/resource-table-verify | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/resource-table-verify.json | 0 | 6 | 0 |
| python/model-directed-agent/qual/verify | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/verify.json | 0 | 4 | 0 |
