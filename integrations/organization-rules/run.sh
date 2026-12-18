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
runtime_options=()
if [[ -n "${ORG_RULES_RUNTIME_EVIDENCE:-}" ]]; then
  runtime_options+=(--runtime-evidence "$ORG_RULES_RUNTIME_EVIDENCE")
fi
"$OBSTUDIO_BIN" rules ci --candidate "$CANDIDATE" "$revision_flag" "$revision" --protected-root "$PROTECTED_ROOT" ${runtime_options[@]+"${runtime_options[@]}"}
