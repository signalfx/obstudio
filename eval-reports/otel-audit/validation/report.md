# otel-audit Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | otel-audit |
| Run ID | 20261218T174001484889Z |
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
| go/chi-basic/qual/otel-audit-setup-resume | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-setup-resume.json | 0 | 5 | 0 |
| go/chi-basic/qual/otel-audit-source-assessment | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-source-assessment.json | 0 | 11 | 0 |
| go/chi-basic/qual/otel-audit-source-gaps | go/chi-basic | 2 | evals/go/chi-basic/eval/qual/otel-audit-source-gaps.json | 0 | 12 | 0 |
| go/chi-basic/qual/otel-audit-written-review | go/chi-basic | 1 | evals/go/chi-basic/eval/qual/otel-audit-written-review.json | 0 | 4 | 0 |
| go/chi-partial/qual/audit | go/chi-partial | 2 | evals/go/chi-partial/eval/qual/audit.json | 0 | 6 | 0 |
| go/kvstore/qual/audit | go/kvstore | 2 | evals/go/kvstore/eval/qual/audit.json | 0 | 7 | 0 |
| go/native-genai-demo/qual/audit | go/native-genai-demo | 1 | evals/go/native-genai-demo/eval/qual/audit.json | 0 | 6 | 0 |
| java/kafka-batch-consumer/qual/audit | java/kafka-batch-consumer | 2 | evals/java/kafka-batch-consumer/eval/qual/audit.json | 0 | 6 | 0 |
| java/kafka-listener-container/qual/audit | java/kafka-listener-container | 2 | evals/java/kafka-listener-container/eval/qual/audit.json | 0 | 6 | 0 |
| java/kafka-producer-consumer/qual/audit | java/kafka-producer-consumer | 2 | evals/java/kafka-producer-consumer/eval/qual/audit.json | 0 | 6 | 0 |
| java/kafka-streams/qual/audit | java/kafka-streams | 2 | evals/java/kafka-streams/eval/qual/audit.json | 0 | 7 | 0 |
| java/springboot-basic/qual/audit | java/springboot-basic | 2 | evals/java/springboot-basic/eval/qual/audit.json | 0 | 6 | 0 |
| java/springboot-basic/qual/logging-audit-contract | java/springboot-basic | 3 | evals/java/springboot-basic/eval/qual/logging-audit-contract.json | 0 | 63 | 0 |
| node/express-basic/qual/audit | node/express-basic | 2 | evals/node/express-basic/eval/qual/audit.json | 0 | 6 | 0 |
| node/express-basic/qual/logging-audit-contract | node/express-basic | 3 | evals/node/express-basic/eval/qual/logging-audit-contract.json | 0 | 63 | 0 |
| python/ai-assistant-demo/qual/ao-root-compatibility-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/ao-root-compatibility-audit.json | 0 | 8 | 0 |
| python/ai-assistant-demo/qual/ao-target-handoff-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/ao-target-handoff-audit.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/audit | python/ai-assistant-demo | 2 | evals/python/ai-assistant-demo/eval/qual/audit.json | 0 | 14 | 0 |
| python/ai-assistant-demo/qual/audit-focused-decorator-logs | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/audit-focused-decorator-logs.json | 0 | 3 | 0 |
| python/ai-assistant-demo/qual/audit-focused-metadata | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/audit-focused-metadata.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/content-coverage-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/content-coverage-audit.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/env-resource-plan | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/env-resource-plan.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/finding-group-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/finding-group-audit.json | 0 | 7 | 0 |
| python/ai-assistant-demo/qual/gateway-env-plan | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/gateway-env-plan.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/genai-sdk-default-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/genai-sdk-default-audit.json | 0 | 9 | 0 |
| python/ai-assistant-demo/qual/per-function-decorator-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/per-function-decorator-audit.json | 0 | 6 | 0 |
| python/ai-assistant-demo/qual/resource-selector-length-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/resource-selector-length-audit.json | 0 | 3 | 0 |
| python/ai-assistant-demo/qual/tool-message-mapping-audit | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/tool-message-mapping-audit.json | 0 | 4 | 0 |
| python/assistant-v3-framework-bridge-demo/qual/audit | python/assistant-v3-framework-bridge-demo | 1 | evals/python/assistant-v3-framework-bridge-demo/eval/qual/audit.json | 0 | 6 | 0 |
| python/checkout-red-demo/qual/audit | python/checkout-red-demo | 1 | evals/python/checkout-red-demo/eval/qual/audit.json | 0 | 5 | 0 |
| python/existing-otel-agent-demo/qual/audit | python/existing-otel-agent-demo | 1 | evals/python/existing-otel-agent-demo/eval/qual/audit.json | 0 | 7 | 0 |
| python/existing-otel-agent-demo/qual/route-recovery-audit | python/existing-otel-agent-demo | 1 | evals/python/existing-otel-agent-demo/eval/qual/route-recovery-audit.json | 0 | 5 | 0 |
| python/fastapi-celery/qual/audit | python/fastapi-celery | 2 | evals/python/fastapi-celery/eval/qual/audit.json | 0 | 5 | 0 |
| python/flask-basic/qual/audit | python/flask-basic | 2 | evals/python/flask-basic/eval/qual/audit.json | 0 | 6 | 0 |
| python/flask-basic/qual/logging-audit-contract | python/flask-basic | 3 | evals/python/flask-basic/eval/qual/logging-audit-contract.json | 0 | 63 | 0 |
| python/galileo-agent-demo/qual/audit | python/galileo-agent-demo | 2 | evals/python/galileo-agent-demo/eval/qual/audit.json | 0 | 7 | 0 |
| python/mcp-ai-tool-demo/qual/audit | python/mcp-ai-tool-demo | 2 | evals/python/mcp-ai-tool-demo/eval/qual/audit.json | 0 | 6 | 0 |
| python/model-directed-agent/qual/audit | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/audit.json | 0 | 5 | 0 |
| python/model-directed-agent/qual/connection-modes-audit | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/connection-modes-audit.json | 0 | 6 | 0 |
| python/model-directed-agent/qual/resource-table-audit | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/resource-table-audit.json | 0 | 7 | 0 |
| python/retrieval-tool-demo/qual/audit | python/retrieval-tool-demo | 1 | evals/python/retrieval-tool-demo/eval/qual/audit.json | 0 | 3 | 0 |
| python/splunk-ao-integration-demo/qual/audit | python/splunk-ao-integration-demo | 1 | evals/python/splunk-ao-integration-demo/eval/qual/audit.json | 0 | 6 | 0 |
| python/splunk-ao-langchain-demo/qual/audit | python/splunk-ao-langchain-demo | 1 | evals/python/splunk-ao-langchain-demo/eval/qual/audit.json | 0 | 6 | 0 |
| sanity/skill-smoke/sanity/audit | sanity/skill-smoke | 2 | evals/sanity/skill-smoke/eval/sanity/audit.json | 0 | 0 | 0 |
