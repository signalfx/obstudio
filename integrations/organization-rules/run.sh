#!/usr/bin/env bash
# Install this script with the protected verifier, outside candidate checkouts.
set -euo pipefail
: "${OBSTUDIO_BIN:?Set the absolute protected Studio binary path}"
: "${CANDIDATE:?Set the candidate checkout path}"
: "${PROTECTED_ROOT:?Set the protected policy directory}"
[[ "$OBSTUDIO_BIN" = /* && "$CANDIDATE" = /* && "$PROTECTED_ROOT" = /* && "$PROTECTED_ROOT" != / && -d "$PROTECTED_ROOT" ]] || exit 1
python3 "$(dirname "${BASH_SOURCE[0]}")/report_directory.py" clear-policy \
  --project "$PROTECTED_ROOT" --candidate "$CANDIDATE" >/dev/null
if [[ -n "${CANDIDATE_REVISION:-}" ]]; then
  [[ -z "${CANDIDATE_SHA:-}" ]] || exit 1
  revision="$CANDIDATE_REVISION"
  revision_flag=--revision
else
  : "${CANDIDATE_SHA:?Set CANDIDATE_REVISION or CANDIDATE_SHA}"
  [[ "$CANDIDATE_SHA" =~ ^[0-9a-f]{40,64}$ ]] || exit 1
  revision="$CANDIDATE_SHA"
  revision_flag=--commit
fi

[[ -s "$PROTECTED_ROOT/configuration.json" ]] || exit 1
# The protected audit adapter uses the maintained audit workflow; the candidate
# supplies source only and cannot choose this executable or its configuration.
if [[ -n "${APPROVED_RULES_URL:-}" ]]; then
  [[ "${APPROVED_RULES_MODE:-remote}" != local ]] || { printf 'Choose local rules or a remote link\n' >&2; exit 1; }
  "$OBSTUDIO_BIN" rules source --project "$PROTECTED_ROOT" --mode remote --url "$APPROVED_RULES_URL" >/dev/null
elif [[ "${APPROVED_RULES_MODE:-}" = local ]]; then
  "$OBSTUDIO_BIN" rules source --project "$PROTECTED_ROOT" --mode local --file "$PROTECTED_ROOT/rules.yaml" >/dev/null
fi
source_mode=local
if [[ -f "$PROTECTED_ROOT/.obstudio/rules-source.json" ]]; then
  source_mode=$(jq -er '.mode | select(. == "local" or . == "remote")' "$PROTECTED_ROOT/.obstudio/rules-source.json")
fi
if [[ "$source_mode" = local ]]; then
  [[ -s "$PROTECTED_ROOT/rules.yaml" ]] || exit 1
  "$OBSTUDIO_BIN" rules validate "$PROTECTED_ROOT/rules.yaml"
fi
gate=$(jq -er '.ciGate // (if .ciMode == "runtime" then "runtime" else "instrumentation" end) | select(type == "string")' "$PROTECTED_ROOT/configuration.json")
case "$gate" in
  instrumentation|runtime) ;;
  *) printf 'Unsupported CI gate: %s\n' "$gate" >&2; exit 1 ;;
esac
mode=$(jq -er '.ciMode // "auto" | select(type == "string")' "$PROTECTED_ROOT/configuration.json")
case "$mode" in
  basic|agent|auto|runtime) ;;
  *) printf 'Unsupported CI mode: %s\n' "$mode" >&2; exit 1 ;;
esac
if [[ "$mode" = auto ]]; then
  mode=$(jq -r 'if (.reviewAgent // "") != "" or ((.reviewCommand // []) | length) > 0 or ((.skillCommand // []) | length) > 0 then "agent" else "basic" end' "$PROTECTED_ROOT/configuration.json")
fi
if [[ "$mode" = runtime ]] && jq -e '(.reviewAgent // "") != "" or ((.reviewCommand // []) | length) > 0 or ((.skillCommand // []) | length) > 0' "$PROTECTED_ROOT/configuration.json" >/dev/null; then
  mode=agent
fi

if [[ "$gate" = runtime && "$mode" != basic && ! -s "$PROTECTED_ROOT/test-inputs.json" ]]; then
  printf 'Runtime test inputs are required for runtime verification\n' >&2
  exit 1
fi
if [[ "$mode" = runtime && "$gate" = runtime ]]; then
  audit="$CANDIDATE/.observe/otel-audit.json"
  if [[ -x "$PROTECTED_ROOT/audit-application" ]]; then
    env -u OBSTUDIO_RULES_TOKEN -u CI_JOB_TOKEN -u RULES_READ_TOKEN "$PROTECTED_ROOT/audit-application" "$CANDIDATE" "$revision" > "$PROTECTED_ROOT/audit.json"
  elif [[ -f "$audit" && ! -L "$audit" && ! -L "$CANDIDATE/.observe" ]]; then
    cp "$audit" "$PROTECTED_ROOT/audit.json"
  else
    printf 'Provide an application audit adapter or the current .observe/otel-audit.json inventory\n' >&2
    exit 1
  fi
fi
runtime_options=()
if [[ -n "${ORG_RULES_RUNTIME_EVIDENCE:-}" ]]; then
  runtime_options+=(--runtime-evidence "$ORG_RULES_RUNTIME_EVIDENCE")
fi
"$OBSTUDIO_BIN" rules ci --candidate "$CANDIDATE" "$revision_flag" "$revision" --protected-root "$PROTECTED_ROOT" --gate "$gate" ${runtime_options[@]+"${runtime_options[@]}"}
