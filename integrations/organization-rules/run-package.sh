#!/usr/bin/env bash
set -euo pipefail
: "${OBSTUDIO_CI_ROOT:?Set the CI bundle installation directory}"
: "${CANDIDATE:?Set the application checkout directory}"
: "${CANDIDATE_SHA:?Set the application commit SHA}"
: "${ORG_RULES_ARTIFACTS:?Set the report directory}"
mode="${ORG_RULES_MODE:-}"
case "$mode" in
  ""|basic|agent|auto|runtime) ;;
  *) printf 'Mode must be basic, agent, auto, or runtime\n' >&2; exit 1 ;;
esac
[[ "$OBSTUDIO_CI_ROOT" = /* && "$CANDIDATE" = /* && "$ORG_RULES_ARTIFACTS" = /* && "$ORG_RULES_ARTIFACTS" != / ]] || exit 1
if [[ -n "${ORG_RULES_JOB_ROOT:-}" ]]; then
  [[ "$ORG_RULES_JOB_ROOT" = /* && -d "$ORG_RULES_JOB_ROOT" ]] || exit 1
  export TMPDIR="$ORG_RULES_JOB_ROOT"
fi
[[ ! -e "$ORG_RULES_ARTIFACTS" ]] || { printf 'Report directory already exists; choose a new directory\n' >&2; exit 1; }
mkdir -p "$ORG_RULES_ARTIFACTS"
PROTECTED_ROOT=$(mktemp -d "${ORG_RULES_JOB_ROOT:-${TMPDIR:-/tmp}}/obstudio-policy.XXXXXXXX")
export PROTECTED_ROOT
trap 'rm -rf "$PROTECTED_ROOT"' EXIT
cp -R "$OBSTUDIO_CI_ROOT/policy/." "$PROTECTED_ROOT/"
if [[ -n "$mode" ]]; then
  jq --arg mode "$mode" '.ciMode = $mode' "$PROTECTED_ROOT/configuration.json" > "$PROTECTED_ROOT/configuration.new"
  mv "$PROTECTED_ROOT/configuration.new" "$PROTECTED_ROOT/configuration.json"
fi
export OBSTUDIO_BIN="$OBSTUDIO_CI_ROOT/bin/obstudio"
result=0
bash "$OBSTUDIO_CI_ROOT/run.sh" > "$ORG_RULES_ARTIFACTS/console.txt" 2>&1 || result=$?
for file in "$PROTECTED_ROOT"/organization-rules-ci.{json,md} "$PROTECTED_ROOT"/otel-*.{json,md,html} "$PROTECTED_ROOT"/skill-workspace*/*-agent.{jsonl,txt}; do
  [[ ! -f "$file" ]] || cp "$file" "$ORG_RULES_ARTIFACTS/"
done
if [[ -f "$ORG_RULES_ARTIFACTS/organization-rules-ci.md" ]]; then
  cat "$ORG_RULES_ARTIFACTS/organization-rules-ci.md"
else
  cat "$ORG_RULES_ARTIFACTS/console.txt"
fi
exit "$result"
