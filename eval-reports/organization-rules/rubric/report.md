# organization-rules Rubric Codex Eval Report

## Environment

| Field | Value |
|---|---|
| Mode | with_skill |
| Eval kind | rubric |
| Skill | organization-rules |
| Run ID | 20261204T094711779206Z |
| Agent model | gpt-6.2-sol |
| Judge model | gpt-6.2-sol |
| Rubric enabled | True |
| Workers | 1 |
| Config | evals/codex-evals.organization-rules.toml |

## Rubric Summary

| Mode | Eval | Service | Prompts | With Skill | With Skill Tokens | With Skill Time | Baseline | Baseline Tokens | Baseline Time |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-source-gaps | go/chi-basic | 1 | 50% (4/8), avg score 83 | 1.7M | 4.1m | - | - | - |

## Agent Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 1727585 | 1641984 | 0 | 11550 | 624 | unknown | 1739135 |

## Judge Token Usage

| Mode | Eval | Service | Side | Provider | Source | Status | Coverage | Input | Cached Input | Cache Creation Input | Output | Reasoning Output | Provider Total | Derived Total |
|---|---|---|---|---|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| with_skill | go/chi-basic/qual/organization-rules-source-gaps | go/chi-basic | with_skill | codex | cumulative | measured | 1/1 recognized | 201556 | 169728 | 0 | 2087 | 180 | unknown | 203643 |

## Rubric Failures

| Mode | Service | Side | Prompt | Result | Evidence |
|---|---|---|---|---|---|
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-2 FAIL | incomplete-evidence/check-render.cjs, render-cards-proof.jsonl, and compiler-proof.json. The recorded coverage states are missing and not_assessed. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-3 FAIL | incomplete-evidence/check-render.cjs, otel-selection.organization.json, otel-selection.ordinary-only.json, and helper-validate-*.log. finding-labels.json maps ORG-254b7783e0e957c6 to org-1. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-4 FAIL | incomplete-evidence/README.md, check-compiler.py, and compiler-proof.json. The negative inputs cover a stale inventory hash and an invalid citation. |
| with_skill | go/chi-basic | with_skill | incomplete-known-targets | rubric:rubric-6 FAIL | trace.jsonl items 26 and 29. incomplete-evidence/otel-audit.json retains OTEL-001, and helper-render-organization.log records two rendered findings. |

## Result JSON

File-level JSON results are stored under `results/<language>/<service>/<eval>/` in this run directory.
