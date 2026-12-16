# otel-instrument Codex Eval Validation Report

This report validates eval JSON, eval directory availability, and skill source availability. It does not run Codex execution.

## Environment

| Field | Value |
|---|---|
| Mode | validation |
| Eval kind | validation |
| Skill | otel-instrument |
| Run ID | 20261222T173729154849Z |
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
| go/chi-partial/qual/instrument | go/chi-partial | 2 | evals/go/chi-partial/eval/qual/instrument.json | 0 | 6 | 0 |
| go/chi-partial/runtime/instrument | go/chi-partial | 1 | evals/go/chi-partial/eval/runtime/instrument.json | 0 | 0 | 1 |
| go/kvstore/qual/dependency-log-compatibility | go/kvstore | 1 | evals/go/kvstore/eval/qual/dependency-log-compatibility.json | 0 | 6 | 0 |
| go/kvstore/qual/incident-readiness | go/kvstore | 1 | evals/go/kvstore/eval/qual/incident-readiness.json | 0 | 6 | 0 |
| go/kvstore/qual/instrument | go/kvstore | 2 | evals/go/kvstore/eval/qual/instrument.json | 0 | 11 | 0 |
| go/kvstore/runtime/instrument | go/kvstore | 1 | evals/go/kvstore/eval/runtime/instrument.json | 0 | 0 | 2 |
| go/native-genai-demo/qual/instrument | go/native-genai-demo | 1 | evals/go/native-genai-demo/eval/qual/instrument.json | 0 | 8 | 0 |
| java/kafka-batch-consumer/qual/instrument | java/kafka-batch-consumer | 2 | evals/java/kafka-batch-consumer/eval/qual/instrument.json | 0 | 5 | 0 |
| java/kafka-listener-container/qual/instrument | java/kafka-listener-container | 2 | evals/java/kafka-listener-container/eval/qual/instrument.json | 0 | 5 | 0 |
| java/kafka-producer-consumer/qual/instrument | java/kafka-producer-consumer | 2 | evals/java/kafka-producer-consumer/eval/qual/instrument.json | 0 | 5 | 0 |
| java/kafka-streams/qual/incident-readiness | java/kafka-streams | 1 | evals/java/kafka-streams/eval/qual/incident-readiness.json | 0 | 6 | 0 |
| java/kafka-streams/qual/instrument | java/kafka-streams | 2 | evals/java/kafka-streams/eval/qual/instrument.json | 0 | 6 | 0 |
| java/springboot-basic/qual/async-entry-context | java/springboot-basic | 1 | evals/java/springboot-basic/eval/qual/async-entry-context.json | 0 | 6 | 0 |
| java/springboot-basic/qual/instrument | java/springboot-basic | 2 | evals/java/springboot-basic/eval/qual/instrument.json | 0 | 12 | 0 |
| java/springboot-basic/qual/logging-compatible-plan | java/springboot-basic | 1 | evals/java/springboot-basic/eval/qual/logging-compatible-plan.json | 0 | 6 | 0 |
| java/springboot-basic/qual/logging-instrument-contract | java/springboot-basic | 3 | evals/java/springboot-basic/eval/qual/logging-instrument-contract.json | 0 | 63 | 0 |
| node/express-basic/qual/dependency-log-compatibility | node/express-basic | 1 | evals/node/express-basic/eval/qual/dependency-log-compatibility.json | 0 | 6 | 0 |
| node/express-basic/qual/instrument | node/express-basic | 2 | evals/node/express-basic/eval/qual/instrument.json | 0 | 10 | 0 |
| node/express-basic/qual/logging-instrument-contract | node/express-basic | 3 | evals/node/express-basic/eval/qual/logging-instrument-contract.json | 0 | 63 | 0 |
| node/express-basic/runtime/instrument | node/express-basic | 1 | evals/node/express-basic/eval/runtime/instrument.json | 0 | 0 | 2 |
| python/agent-connection-demo/qual/instrument | python/agent-connection-demo | 1 | evals/python/agent-connection-demo/eval/qual/instrument.json | 0 | 5 | 0 |
| python/ai-assistant-demo/qual/ao-root-compatibility-instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/ao-root-compatibility-instrument.json | 0 | 8 | 0 |
| python/ai-assistant-demo/qual/ao-target-handoff-instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/ao-target-handoff-instrument.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/content-coverage-instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/content-coverage-instrument.json | 0 | 6 | 0 |
| python/ai-assistant-demo/qual/finding-group-instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/finding-group-instrument.json | 0 | 7 | 0 |
| python/ai-assistant-demo/qual/gateway-env-bootstrap | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/gateway-env-bootstrap.json | 0 | 5 | 0 |
| python/ai-assistant-demo/qual/genai-instrument-decorator-profile | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/genai-instrument-decorator-profile.json | 0 | 6 | 0 |
| python/ai-assistant-demo/qual/genai-instrument-operation-contract | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/genai-instrument-operation-contract.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/genai-sdk-default-instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/genai-sdk-default-instrument.json | 0 | 8 | 0 |
| python/ai-assistant-demo/qual/instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/instrument.json | 0 | 15 | 0 |
| python/ai-assistant-demo/qual/per-function-decorator-instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/per-function-decorator-instrument.json | 0 | 6 | 0 |
| python/ai-assistant-demo/qual/required-input-preflight | python/ai-assistant-demo | 2 | evals/python/ai-assistant-demo/eval/qual/required-input-preflight.json | 0 | 3 | 0 |
| python/ai-assistant-demo/qual/resource-env-bootstrap | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/resource-env-bootstrap.json | 0 | 8 | 0 |
| python/ai-assistant-demo/qual/resource-sdk-errors | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/resource-sdk-errors.json | 0 | 5 | 0 |
| python/ai-assistant-demo/qual/stale-selection-recovery | python/ai-assistant-demo | 4 | evals/python/ai-assistant-demo/eval/qual/stale-selection-recovery.json | 0 | 4 | 0 |
| python/ai-assistant-demo/qual/tool-message-mapping-instrument | python/ai-assistant-demo | 1 | evals/python/ai-assistant-demo/eval/qual/tool-message-mapping-instrument.json | 0 | 4 | 0 |
| python/assistant-v3-framework-bridge-demo/qual/instrument | python/assistant-v3-framework-bridge-demo | 1 | evals/python/assistant-v3-framework-bridge-demo/eval/qual/instrument.json | 0 | 7 | 0 |
| python/checkout-red-demo/qual/instrument | python/checkout-red-demo | 1 | evals/python/checkout-red-demo/eval/qual/instrument.json | 0 | 8 | 0 |
| python/existing-otel-agent-demo/qual/content-redaction-instrument | python/existing-otel-agent-demo | 1 | evals/python/existing-otel-agent-demo/eval/qual/content-redaction-instrument.json | 0 | 6 | 0 |
| python/existing-otel-agent-demo/qual/instrument | python/existing-otel-agent-demo | 4 | evals/python/existing-otel-agent-demo/eval/qual/instrument.json | 0 | 8 | 0 |
| python/existing-otel-agent-demo/qual/portability-instrument | python/existing-otel-agent-demo | 2 | evals/python/existing-otel-agent-demo/eval/qual/portability-instrument.json | 0 | 8 | 0 |
| python/existing-otel-agent-demo/qual/route-recovery-instrument | python/existing-otel-agent-demo | 1 | evals/python/existing-otel-agent-demo/eval/qual/route-recovery-instrument.json | 0 | 6 | 0 |
| python/fastapi-celery/qual/incident-readiness | python/fastapi-celery | 1 | evals/python/fastapi-celery/eval/qual/incident-readiness.json | 0 | 7 | 0 |
| python/fastapi-celery/qual/instrument | python/fastapi-celery | 2 | evals/python/fastapi-celery/eval/qual/instrument.json | 0 | 5 | 0 |
| python/fastapi-celery/runtime/instrument | python/fastapi-celery | 1 | evals/python/fastapi-celery/eval/runtime/instrument.json | 0 | 0 | 1 |
| python/flask-basic/qual/dotenv-profiles | python/flask-basic | 4 | evals/python/flask-basic/eval/qual/dotenv-profiles.json | 0 | 7 | 0 |
| python/flask-basic/qual/instrument | python/flask-basic | 3 | evals/python/flask-basic/eval/qual/instrument.json | 0 | 12 | 0 |
| python/flask-basic/qual/logging-instrument-contract | python/flask-basic | 3 | evals/python/flask-basic/eval/qual/logging-instrument-contract.json | 0 | 63 | 0 |
| python/flask-basic/runtime/instrument | python/flask-basic | 1 | evals/python/flask-basic/eval/runtime/instrument.json | 0 | 0 | 2 |
| python/galileo-agent-demo/qual/instrument | python/galileo-agent-demo | 3 | evals/python/galileo-agent-demo/eval/qual/instrument.json | 0 | 8 | 0 |
| python/mcp-ai-tool-demo/qual/instrument | python/mcp-ai-tool-demo | 1 | evals/python/mcp-ai-tool-demo/eval/qual/instrument.json | 0 | 8 | 0 |
| python/model-directed-agent/qual/instrument | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/instrument.json | 0 | 4 | 0 |
| python/model-directed-agent/qual/resource-table-instrument | python/model-directed-agent | 1 | evals/python/model-directed-agent/eval/qual/resource-table-instrument.json | 0 | 7 | 0 |
| python/splunk-ao-integration-demo/qual/instrument | python/splunk-ao-integration-demo | 1 | evals/python/splunk-ao-integration-demo/eval/qual/instrument.json | 0 | 6 | 0 |
| python/splunk-ao-langchain-demo/qual/instrument | python/splunk-ao-langchain-demo | 1 | evals/python/splunk-ao-langchain-demo/eval/qual/instrument.json | 0 | 6 | 0 |
| sanity/skill-smoke/sanity/instrument | sanity/skill-smoke | 2 | evals/sanity/skill-smoke/eval/sanity/instrument.json | 0 | 0 | 0 |
