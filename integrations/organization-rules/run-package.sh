#!/usr/bin/env bash
set -euo pipefail
: "${OBSTUDIO_CI_ROOT:?Set the CI bundle installation directory}"
: "${CANDIDATE:?Set the application checkout directory}"
: "${CANDIDATE_SHA:?Set the application commit SHA}"
: "${ORG_RULES_ARTIFACTS:?Set the report directory}"
mode="${ORG_RULES_MODE:-}"
case "$mode" in
  ""|basic|agent) ;;
  *) printf 'Mode must be basic or agent\n' >&2; exit 1 ;;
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
bash "$OBSTUDIO_CI_ROOT/run.sh" > "$PROTECTED_ROOT/console.txt" 2>&1 || result=$?
for file in "$PROTECTED_ROOT"/organization-rules-ci.{json,md} "$PROTECTED_ROOT"/otel-{verify,instrumentation}.{json,md,html}; do
  [[ ! -f "$file" ]] || cp "$file" "$ORG_RULES_ARTIFACTS/"
done
if [[ -f "$ORG_RULES_ARTIFACTS/organization-rules-ci.md" ]]; then
  printf 'Organization rules verification exit: %s. See the CI report.\n' "$result"
else
  printf 'Organization rules verification did not produce a report. See the protected verifier setup.\n' >&2
fi
exit "$result"
